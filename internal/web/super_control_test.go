package web

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testSuperConfigAPIPath = "/api/super/config"
	testSuperSwitchAPIPath = "/api/super/switch"
)

func offlineHerdrHook(context.Context, []string) ([]byte, error) {
	return nil, errors.New("herdr daemon not running")
}

func applyOfflineDiscovery(t *testing.T, cfg *Config) {
	t.Helper()
	off := offlineDiscoveryConfig(t)
	cfg.ClaudeHome = off.ClaudeHome
	cfg.ClaudeBinaryPath = off.ClaudeBinaryPath
	cfg.ClaudeConfigJSONPath = off.ClaudeConfigJSONPath
	cfg.AgyModelsExec = off.AgyModelsExec
	cfg.ClaudeHelpExec = off.ClaudeHelpExec
}

func liveHerdrHook(kind, status, paneID string) func(context.Context, []string) ([]byte, error) {
	return func(_ context.Context, args []string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "agent" && args[1] == "get" {
			return json.Marshal(map[string]any{
				"result": map[string]any{
					"agent": map[string]any{
						"name":         args[2],
						"agent":        kind,
						"agent_status": status,
						"pane_id":      paneID,
					},
				},
			})
		}
		return nil, errors.New("unexpected herdr args")
	}
}

func writeTestSuperJSON(t *testing.T, superHome string, content string) string {
	t.Helper()
	path := filepath.Join(superHome, "super.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeTestSuperSession(t *testing.T, superHome string, content string) string {
	t.Helper()
	path := filepath.Join(superHome, "state", "super-session.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func newSuperControlRequest(method, path, body string, cookie *http.Cookie) *http.Request {
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, testOrigin+path, strings.NewReader(body))
	} else {
		req = httptest.NewRequest(method, testOrigin+path, nil)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", testOrigin)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return req
}

func TestSuperControlConfigParsingAndUsage(t *testing.T) {
	tmp := t.TempDir()
	superHome := filepath.Join(tmp, "super")
	if err := os.MkdirAll(filepath.Join(superHome, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	autoTeam := filepath.Join(superHome, "bin", "team")
	if err := os.WriteFile(autoTeam, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestSuperJSON(t, superHome, `{"super_agent_name":"router-main"}`)

	t.Run("super_agent_name from super.json and auto-detected team bin", func(t *testing.T) {
		cfg, err := ParseConfig([]string{"--super-home", superHome, "--auth", "none"}, func(string) string { return "" })
		if err != nil {
			t.Fatalf("ParseConfig: %v", err)
		}
		if cfg.SuperAgentName != "router-main" {
			t.Fatalf("SuperAgentName=%q, want router-main", cfg.SuperAgentName)
		}
		if cfg.TeamBin != autoTeam {
			t.Fatalf("TeamBin=%q, want %q", cfg.TeamBin, autoTeam)
		}
	})

	t.Run("SUPER_TEAM_BIN env and --team-bin flag precedence", func(t *testing.T) {
		envTeam := filepath.Join(tmp, "env-team")
		flagTeam := filepath.Join(tmp, "flag-team")
		env := func(k string) string {
			if k == superTeamBinEnv {
				return envTeam
			}
			return ""
		}
		cfg, err := ParseConfig([]string{"--super-home", superHome, "--auth", "none"}, env)
		if err != nil {
			t.Fatalf("ParseConfig env: %v", err)
		}
		if cfg.TeamBin != envTeam {
			t.Fatalf("TeamBin=%q, want %q", cfg.TeamBin, envTeam)
		}

		cfg, err = ParseConfig([]string{"--super-home", superHome, "--auth", "none", "--team-bin", flagTeam}, env)
		if err != nil {
			t.Fatalf("ParseConfig flag: %v", err)
		}
		if cfg.TeamBin != flagTeam {
			t.Fatalf("TeamBin=%q, want %q", cfg.TeamBin, flagTeam)
		}
	})

	t.Run("default super_agent_name when omitted and UsageText documents --team-bin", func(t *testing.T) {
		emptyHome := filepath.Join(tmp, "empty-super")
		cfg, err := ParseConfig([]string{"--super-home", emptyHome, "--auth", "none"}, func(string) string { return "" })
		if err != nil {
			t.Fatalf("ParseConfig empty: %v", err)
		}
		if cfg.SuperAgentName != "super" {
			t.Fatalf("default SuperAgentName=%q, want super", cfg.SuperAgentName)
		}
		usage := UsageText()
		if !strings.Contains(usage, "--team-bin") || !strings.Contains(usage, superTeamBinEnv) {
			t.Fatalf("UsageText missing --team-bin / %s", superTeamBinEnv)
		}
	})
}

func TestSuperControlResolveHerdrEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix socket test requires unix")
	}

	sockRoot, err := os.MkdirTemp("", "hs-sock-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockRoot) })

	makeSocket := func(rel string) string {
		p := filepath.Join(sockRoot, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("unix", p)
		if err != nil {
			t.Fatalf("listen unix %s: %v", p, err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		return p
	}

	envToMap := func(env []string) map[string]string {
		out := make(map[string]string, len(env))
		for _, item := range env {
			if k, v, ok := strings.Cut(item, "="); ok {
				out[k] = v
			}
		}
		return out
	}

	xdg := filepath.Join(sockRoot, "xdg")
	home := filepath.Join(sockRoot, "home")
	prefSock := makeSocket("xdg/herdr/sessions/my-sess/herdr.sock")
	defaultSock := makeSocket("home/.config/herdr/herdr.sock")
	olderSessSock := makeSocket("home/.config/herdr/sessions/old/herdr.sock")
	newerSessSock := makeSocket("home/.config/herdr/sessions/new/herdr.sock")
	now := time.Now()
	_ = os.Chtimes(olderSessSock, now.Add(-2*time.Minute), now.Add(-2*time.Minute))
	_ = os.Chtimes(newerSessSock, now.Add(-5*time.Second), now.Add(-5*time.Second))

	cfg := Config{
		SuperHome:    filepath.Join(sockRoot, "workspace"),
		Herdr:        "/opt/bin/herdr",
		HerdrSession: "my-sess",
	}

	// 1. Existing live HERDR_SOCKET_PATH wins.
	existingSock := makeSocket("custom.sock")
	got := envToMap(resolveHerdrEnvFrom([]string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + xdg,
		"HERDR_SOCKET_PATH=" + existingSock,
	}, cfg))
	if got["HERDR_SOCKET_PATH"] != existingSock {
		t.Fatalf("existing socket=%q, want %q", got["HERDR_SOCKET_PATH"], existingSock)
	}
	if got["SUPER_HOME"] != cfg.SuperHome || got["HERDR_BIN"] != cfg.Herdr {
		t.Fatalf("SUPER_HOME/HERDR_BIN mismatch: %+v", got)
	}

	// 2. Preferred session wins over default socket when HERDR_SOCKET_PATH is missing or stale.
	got = envToMap(resolveHerdrEnvFrom([]string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + xdg,
		"HERDR_SOCKET_PATH=" + filepath.Join(sockRoot, "stale.sock"),
	}, cfg))
	if got["HERDR_SOCKET_PATH"] != prefSock || got["HERDR_SESSION"] != "my-sess" {
		t.Fatalf("preferred session got sock=%q sess=%q, want %q / my-sess", got["HERDR_SOCKET_PATH"], got["HERDR_SESSION"], prefSock)
	}

	// 3. Default herdr.sock wins over newest sessions/*/herdr.sock when preferred session doesn't exist.
	cfgNoPref := cfg
	cfgNoPref.HerdrSession = "nonexistent"
	got = envToMap(resolveHerdrEnvFrom([]string{"HOME=" + home, "XDG_CONFIG_HOME=" + xdg}, cfgNoPref))
	if got["HERDR_SOCKET_PATH"] != defaultSock {
		t.Fatalf("default socket got %q, want %q", got["HERDR_SOCKET_PATH"], defaultSock)
	}

	// 4. Newest sessions/*/herdr.sock wins when neither preferred nor default exists.
	_ = os.Remove(defaultSock)
	// Non-socket regular file in a "fake" session must be ignored.
	fakeFile := filepath.Join(home, ".config", "herdr", "sessions", "fake", "herdr.sock")
	if err := os.MkdirAll(filepath.Dir(fakeFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fakeFile, []byte("not a socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	got = envToMap(resolveHerdrEnvFrom([]string{"HOME=" + home}, cfgNoPref))
	if got["HERDR_SOCKET_PATH"] != newerSessSock || got["HERDR_SESSION"] != "new" {
		t.Fatalf("newest session got sock=%q sess=%q, want %q / new", got["HERDR_SOCKET_PATH"], got["HERDR_SESSION"], newerSessSock)
	}
}

func TestSuperControlResolveHerdrEnvIsolation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix socket test requires unix")
	}

	sockRoot, err := os.MkdirTemp("", "hs-iso-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockRoot) })

	makeSocket := func(rel string) string {
		p := filepath.Join(sockRoot, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("unix", p)
		if err != nil {
			t.Fatalf("listen unix %s: %v", p, err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		return p
	}

	envToMap := func(env []string) map[string]string {
		out := make(map[string]string, len(env))
		for _, item := range env {
			if k, v, ok := strings.Cut(item, "="); ok {
				out[k] = v
			}
		}
		return out
	}

	fakeHome := filepath.Join(sockRoot, "home")
	xdg := filepath.Join(sockRoot, "xdg")
	homeSock := makeSocket("home/.config/herdr/sessions/live/herdr.sock")
	xdgSock := makeSocket("xdg/herdr/sessions/live/herdr.sock")

	cfg := Config{
		SuperHome: filepath.Join(sockRoot, "workspace"),
		Herdr:     "herdr",
	}

	// Warm the cache first to confirm disabled modes do not leak cached host sockets.
	if warmSock, _ := discoverHerdrSocket(xdg, fakeHome, ""); warmSock == "" {
		t.Fatalf("expected baseline discovery to find socket (home=%q xdg=%q)", homeSock, xdgSock)
	}

	// 1. HERDR_NO_HOST_DISCOVERY and SUPER_TEST_MODE skip host socket discovery.
	for _, tc := range []struct {
		name string
		env  []string
	}{
		{"HERDR_NO_HOST_DISCOVERY=1", []string{"HOME=" + fakeHome, "XDG_CONFIG_HOME=" + xdg, "HERDR_NO_HOST_DISCOVERY=1"}},
		{"HERDR_NO_HOST_DISCOVERY=true", []string{"HOME=" + fakeHome, "XDG_CONFIG_HOME=" + xdg, "HERDR_NO_HOST_DISCOVERY=true"}},
		{"SUPER_TEST_MODE=1", []string{"HOME=" + fakeHome, "XDG_CONFIG_HOME=" + xdg, "SUPER_TEST_MODE=1"}},
		{"SUPER_TEST_MODE=true", []string{"HOME=" + fakeHome, "XDG_CONFIG_HOME=" + xdg, "SUPER_TEST_MODE=true"}},
		{"HERDR_SOCKET_PATH=none", []string{"HOME=" + fakeHome, "XDG_CONFIG_HOME=" + xdg, "HERDR_SOCKET_PATH=none"}},
		{"HERDR_SOCKET_PATH=DISABLED", []string{"HOME=" + fakeHome, "XDG_CONFIG_HOME=" + xdg, "HERDR_SOCKET_PATH=DISABLED"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := envToMap(resolveHerdrEnvFrom(tc.env, cfg))
			if got["HERDR_SOCKET_PATH"] != "" {
				t.Fatalf("%s leaked HERDR_SOCKET_PATH=%q", tc.name, got["HERDR_SOCKET_PATH"])
			}
		})
	}

	// 2. Direct discoverHerdrSocket also honors process env guards.
	t.Run("discoverHerdrSocket respects env guards", func(t *testing.T) {
		t.Setenv("HERDR_NO_HOST_DISCOVERY", "1")
		if sock, sess := discoverHerdrSocket(xdg, fakeHome, ""); sock != "" || sess != "" {
			t.Fatalf("HERDR_NO_HOST_DISCOVERY=1 returned sock=%q sess=%q", sock, sess)
		}
	})
	t.Run("discoverHerdrSocket respects SUPER_TEST_MODE", func(t *testing.T) {
		t.Setenv("SUPER_TEST_MODE", "true")
		if sock, sess := discoverHerdrSocket(xdg, fakeHome, ""); sock != "" || sess != "" {
			t.Fatalf("SUPER_TEST_MODE=true returned sock=%q sess=%q", sock, sess)
		}
	})
	t.Run("discoverHerdrSocket respects HERDR_SOCKET_PATH=none", func(t *testing.T) {
		t.Setenv("HERDR_SOCKET_PATH", "none")
		if sock, sess := discoverHerdrSocket(xdg, fakeHome, ""); sock != "" || sess != "" {
			t.Fatalf("HERDR_SOCKET_PATH=none returned sock=%q sess=%q", sock, sess)
		}
	})

	// 3. Temp workspace under non-tmp HOME skips host socket discovery unless opted in.
	nonTmpHome := "/home/alice"
	t.Run("temp workspace with non-tmp HOME skips host discovery", func(t *testing.T) {
		got := envToMap(resolveHerdrEnvFrom([]string{
			"HOME=" + nonTmpHome,
			"XDG_CONFIG_HOME=" + xdg,
		}, cfg))
		if got["HERDR_SOCKET_PATH"] != "" {
			t.Fatalf("temp workspace leaked HERDR_SOCKET_PATH=%q", got["HERDR_SOCKET_PATH"])
		}

		// SUPER_ALLOW_TMP_HOST_HERDR=1 opts back in.
		gotAllowed := envToMap(resolveHerdrEnvFrom([]string{
			"HOME=" + nonTmpHome,
			"XDG_CONFIG_HOME=" + xdg,
			"SUPER_ALLOW_TMP_HOST_HERDR=1",
		}, cfg))
		if gotAllowed["HERDR_SOCKET_PATH"] != xdgSock {
			t.Fatalf("SUPER_ALLOW_TMP_HOST_HERDR=1 got %q, want %q", gotAllowed["HERDR_SOCKET_PATH"], xdgSock)
		}

		// Explicit HerdrSession also opts back in.
		cfgWithSess := cfg
		cfgWithSess.HerdrSession = "live"
		gotSess := envToMap(resolveHerdrEnvFrom([]string{
			"HOME=" + nonTmpHome,
			"XDG_CONFIG_HOME=" + xdg,
		}, cfgWithSess))
		if gotSess["HERDR_SOCKET_PATH"] != xdgSock {
			t.Fatalf("explicit HerdrSession got %q, want %q", gotSess["HERDR_SOCKET_PATH"], xdgSock)
		}
	})
}

func TestSuperRuntimeConfigEndpoint(t *testing.T) {
	t.Run("unauthenticated returns 401 under auth=form", func(t *testing.T) {
		env := newSuperTestEnv(t, func(cfg *Config) {
			applyOfflineDiscovery(t, cfg)
			cfg.SuperHerdrExec = offlineHerdrHook
		})
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, newSuperControlRequest(http.MethodGet, testSuperConfigAPIPath, "", nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated GET /api/super/config status=%d, want 401", rec.Code)
		}
	})

	t.Run("authenticated merges levels + super.models, reads legacy session as agy, handles live and offline herdr", func(t *testing.T) {
		herdrAlive := true
		env := newSuperTestEnv(t, func(cfg *Config) {
			applyOfflineDiscovery(t, cfg)
			cfg.SuperHerdrExec = func(ctx context.Context, args []string) ([]byte, error) {
				if !herdrAlive {
					return nil, errors.New("daemon offline")
				}
				return liveHerdrHook("agy", "working", "w2:p1")(ctx, args)
			}
			cfg.SuperSwitchExec = func(context.Context, []string) ([]byte, error) {
				return []byte(`{"ok":true}`), nil
			}
		})

		writeTestSuperJSON(t, env.superHome, `{
			"super_agent_name": "super",
			"super": {
				"kind": "agy",
				"model": "gemini-2.5-pro",
				"effort": "high",
				"models": {
					"agy": ["gemini-2.5-pro", "custom-agy-1"],
					"claude": ["opus"]
				}
			},
			"levels": {
				"deep": {
					"agy": ["gemini-2.5-pro", null],
					"claude": ["opus", "max"]
				},
				"fast": {
					"agy": ["gemini-2.5-flash", null],
					"claude": ["sonnet", "high"]
				}
			}
		}`)
		// Legacy super-session.json with only conversation_id (no session_id, no kind).
		legacySID := "11111111-2222-3333-4444-555555555555"
		writeTestSuperSession(t, env.superHome, `{"conversation_id":"`+legacySID+`","pane_id":"w2:p1","via":"up"}`)

		// Live response.
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, newSuperControlRequest(http.MethodGet, testSuperConfigAPIPath, "", env.cookie))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/super/config status=%d body=%s", rec.Code, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "private, no-cache" {
			t.Fatalf("Cache-Control=%q, want private, no-cache", cc)
		}
		if etag := rec.Header().Get("ETag"); etag == "" {
			t.Fatalf("expected non-empty ETag on GET /api/super/config")
		}
		if vary := rec.Header().Get("Vary"); vary != "Accept-Encoding" {
			t.Fatalf("Vary=%q, want Accept-Encoding", vary)
		}
		var got superRuntimeConfigResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if got.AgentName != "super" {
			t.Fatalf("agent_name=%q, want super", got.AgentName)
		}
		if got.Configured != (superProfile{Kind: "agy", Model: "gemini-2.5-pro", Effort: "high"}) {
			t.Fatalf("configured=%+v", got.Configured)
		}
		if !got.Runtime.Alive || got.Runtime.Status != "working" || got.Runtime.Kind != "agy" ||
			got.Runtime.Model != "gemini-2.5-pro" || got.Runtime.Effort != "high" ||
			got.Runtime.PaneID != "w2:p1" || got.Runtime.SessionID != legacySID {
			t.Fatalf("runtime=%+v", got.Runtime)
		}
		// Worker levels.fast.agy ("gemini-2.5-flash") is lightweight and pruned from Super;
		// levels.fast.claude ("sonnet") is flagship and merged cleanly.
		wantAgy := []string{"gemini-2.5-pro", "custom-agy-1"}
		wantClaude := []string{"opus", "sonnet"}
		if !reflect.DeepEqual(got.Options.Kinds, []string{"agy", "claude"}) {
			t.Fatalf("kinds=%v", got.Options.Kinds)
		}
		if !reflect.DeepEqual(got.Options.ModelsByKind["agy"], wantAgy) {
			t.Fatalf("agy models=%v, want %v", got.Options.ModelsByKind["agy"], wantAgy)
		}
		if !reflect.DeepEqual(got.Options.ModelsByKind["claude"], wantClaude) {
			t.Fatalf("claude models=%v, want %v", got.Options.ModelsByKind["claude"], wantClaude)
		}
		if !reflect.DeepEqual(got.Options.EffortsByKind["agy"], superDefaultEfforts) ||
			!reflect.DeepEqual(got.Options.EffortsByKind["claude"], superDefaultEfforts) {
			t.Fatalf("efforts=%+v", got.Options.EffortsByKind)
		}
		if !got.Capabilities.CanSwitch || got.Capabilities.Switching {
			t.Fatalf("capabilities=%+v, want can_switch=true switching=false", got.Capabilities)
		}

		// Offline herdr: use ?refresh=1 to bypass the 5s live runtime TTL cache;
		// still reads legacy super-session.json as kind="agy".
		herdrAlive = false
		recOff := httptest.NewRecorder()
		env.srv.ServeHTTP(recOff, newSuperControlRequest(http.MethodGet, testSuperConfigAPIPath+"?refresh=1", "", env.cookie))
		if recOff.Code != http.StatusOK {
			t.Fatalf("offline GET /api/super/config status=%d", recOff.Code)
		}
		var gotOff superRuntimeConfigResponse
		if err := json.Unmarshal(recOff.Body.Bytes(), &gotOff); err != nil {
			t.Fatal(err)
		}
		if gotOff.Runtime.Alive || gotOff.Runtime.Status != "offline" ||
			gotOff.Runtime.Kind != "agy" || gotOff.Runtime.SessionID != legacySID || gotOff.Runtime.PaneID != "w2:p1" {
			t.Fatalf("offline runtime=%+v", gotOff.Runtime)
		}

		// Offline herdr without session file: runtime.kind == "".
		_ = os.Remove(filepath.Join(env.superHome, "state", "super-session.json"))
		recEmpty := httptest.NewRecorder()
		env.srv.ServeHTTP(recEmpty, newSuperControlRequest(http.MethodGet, testSuperConfigAPIPath, "", env.cookie))
		if recEmpty.Code != http.StatusOK {
			t.Fatalf("offline empty GET /api/super/config status=%d", recEmpty.Code)
		}
		var gotEmpty superRuntimeConfigResponse
		if err := json.Unmarshal(recEmpty.Body.Bytes(), &gotEmpty); err != nil {
			t.Fatal(err)
		}
		if gotEmpty.Runtime.Alive || gotEmpty.Runtime.Status != "offline" || gotEmpty.Runtime.Kind != "" {
			t.Fatalf("offline empty runtime=%+v", gotEmpty.Runtime)
		}

		// HEAD works and POST returns 405.
		recHead := httptest.NewRecorder()
		env.srv.ServeHTTP(recHead, newSuperControlRequest(http.MethodHead, testSuperConfigAPIPath, "", env.cookie))
		if recHead.Code != http.StatusOK || recHead.Body.Len() != 0 {
			t.Fatalf("HEAD status=%d bodyLen=%d", recHead.Code, recHead.Body.Len())
		}
		recPost := httptest.NewRecorder()
		env.srv.ServeHTTP(recPost, newSuperControlRequest(http.MethodPost, testSuperConfigAPIPath, `{}`, env.cookie))
		if recPost.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST /api/super/config status=%d, want 405", recPost.Code)
		}
	})

	t.Run("can_switch false when TeamBin missing and no SuperSwitchExec", func(t *testing.T) {
		env := newSuperTestEnv(t, func(cfg *Config) {
			applyOfflineDiscovery(t, cfg)
			cfg.TeamBin = filepath.Join(t.TempDir(), "missing-team")
			cfg.SuperHerdrExec = offlineHerdrHook
		})
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, newSuperControlRequest(http.MethodGet, testSuperConfigAPIPath, "", env.cookie))
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d", rec.Code)
		}
		var got superRuntimeConfigResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Capabilities.CanSwitch {
			t.Fatalf("expected can_switch=false when TeamBin does not exist")
		}
	})
}

func TestSuperThreadsReturnsSuperProfileWithoutHerdr(t *testing.T) {
	herdrCalled := false
	env := newSuperTestEnv(t, func(cfg *Config) {
		applyOfflineDiscovery(t, cfg)
		cfg.SuperHerdrExec = func(context.Context, []string) ([]byte, error) {
			herdrCalled = true
			return nil, errors.New("must not be called")
		}
		cfg.SuperSwitchExec = func(context.Context, []string) ([]byte, error) {
			t.Fatal("SuperSwitchExec must not be called by GET /api/threads")
			return nil, nil
		}
	})

	// When neither super.json nor super-session.json exists, super_profile is omitted.
	recEmpty := httptest.NewRecorder()
	env.srv.ServeHTTP(recEmpty, newSuperControlRequest(http.MethodGet, testThreadsAPIPath, "", env.cookie))
	if recEmpty.Code != http.StatusOK {
		t.Fatalf("empty GET /api/threads status=%d", recEmpty.Code)
	}
	var payloadEmpty struct {
		SuperProfile *superProfile `json:"super_profile"`
	}
	if err := json.Unmarshal(recEmpty.Body.Bytes(), &payloadEmpty); err != nil {
		t.Fatal(err)
	}
	if payloadEmpty.SuperProfile != nil {
		t.Fatalf("expected omitted super_profile when no files exist, got %+v", payloadEmpty.SuperProfile)
	}

	writeTestSuperJSON(t, env.superHome, `{
		"super": {
			"kind": "agy",
			"model": "gemini-2.5-pro",
			"effort": "medium"
		}
	}`)

	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, newSuperControlRequest(http.MethodGet, testThreadsAPIPath, "", env.cookie))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/threads status=%d body=%s", rec.Code, rec.Body.String())
	}
	if herdrCalled {
		t.Fatal("GET /api/threads must not invoke herdr")
	}
	var payload struct {
		SuperProfile *superProfile `json:"super_profile"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.SuperProfile == nil || *payload.SuperProfile != (superProfile{Kind: "agy", Model: "gemini-2.5-pro", Effort: "medium"}) {
		t.Fatalf("super_profile=%+v, want agy/gemini-2.5-pro/medium", payload.SuperProfile)
	}

	// Session override from super-session.json is picked up cleanly without subprocesses.
	writeTestSuperSession(t, env.superHome, `{"session_id":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee","kind":"claude","model":"opus","effort":"max"}`)
	rec2 := httptest.NewRecorder()
	env.srv.ServeHTTP(rec2, newSuperControlRequest(http.MethodGet, testThreadsAPIPath, "", env.cookie))
	if rec2.Code != http.StatusOK {
		t.Fatalf("second GET /api/threads status=%d", rec2.Code)
	}
	if herdrCalled {
		t.Fatal("second GET /api/threads must not invoke herdr")
	}
	var payload2 struct {
		SuperProfile *superProfile `json:"super_profile"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &payload2); err != nil {
		t.Fatal(err)
	}
	if payload2.SuperProfile == nil || *payload2.SuperProfile != (superProfile{Kind: "claude", Model: "opus", Effort: "max"}) {
		t.Fatalf("super_profile with session=%+v, want claude/opus/max", payload2.SuperProfile)
	}
}

func TestSuperSwitchSecurityAndValidation(t *testing.T) {
	called := false
	env := newSuperTestEnv(t, func(cfg *Config) {
		applyOfflineDiscovery(t, cfg)
		cfg.SuperHerdrExec = offlineHerdrHook
		cfg.SuperSwitchExec = func(context.Context, []string) ([]byte, error) {
			called = true
			return []byte(`{"ok":true}`), nil
		}
	})

	// Unauthenticated -> 401.
	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, newSuperControlRequest(http.MethodPost, testSuperSwitchAPIPath, `{"kind":"agy","model":"gemini-2.5-pro","effort":"","fresh":false}`, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status=%d, want 401", rec.Code)
	}

	// Cross-origin -> 403 JSON.
	reqCrossOrigin := newSuperControlRequest(http.MethodPost, testSuperSwitchAPIPath, `{"kind":"agy","model":"gemini-2.5-pro","effort":"","fresh":false}`, env.cookie)
	reqCrossOrigin.Header.Set("Origin", "http://evil.example.com")
	reqCrossOrigin.Header.Del("Sec-Fetch-Site")
	rec = httptest.NewRecorder()
	env.srv.ServeHTTP(rec, reqCrossOrigin)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin status=%d, want 403", rec.Code)
	}
	var errResp superControlErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil || errResp.OK || errResp.Error == "" {
		t.Fatalf("cross-origin body=%q, want JSON error", rec.Body.String())
	}

	// Wrong method -> 405 JSON.
	recMethod := httptest.NewRecorder()
	env.srv.ServeHTTP(recMethod, newSuperControlRequest(http.MethodGet, testSuperSwitchAPIPath, "", env.cookie))
	if recMethod.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/super/switch status=%d, want 405", recMethod.Code)
	}

	// Bad Sec-Fetch-Site (cross-site and same-site) -> 403 JSON.
	for _, badSite := range []string{"cross-site", "same-site"} {
		reqBadSite := newSuperControlRequest(http.MethodPost, testSuperSwitchAPIPath, `{"kind":"agy","model":"gemini-2.5-pro","effort":"","fresh":false}`, env.cookie)
		reqBadSite.Header.Set("Sec-Fetch-Site", badSite)
		rec = httptest.NewRecorder()
		env.srv.ServeHTTP(rec, reqBadSite)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("bad Sec-Fetch-Site=%q status=%d, want 403", badSite, rec.Code)
		}
	}

	// Non-JSON Content-Type -> 415 JSON.
	reqBadCT := newSuperControlRequest(http.MethodPost, testSuperSwitchAPIPath, `{"kind":"agy","model":"gemini-2.5-pro","effort":"","fresh":false}`, env.cookie)
	reqBadCT.Header.Set("Content-Type", "text/plain")
	rec = httptest.NewRecorder()
	env.srv.ServeHTTP(rec, reqBadCT)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("bad Content-Type status=%d, want 415", rec.Code)
	}

	// Validation rejections -> 400 JSON.
	invalidBodies := []struct {
		name string
		body string
	}{
		{"invalid kind", `{"kind":"codex","model":"gemini-2.5-pro","effort":"","fresh":false}`},
		{"empty kind", `{"kind":"","model":"gemini-2.5-pro","effort":"","fresh":false}`},
		{"empty model", `{"kind":"agy","model":"","effort":"","fresh":false}`},
		{"model with spaces", `{"kind":"agy","model":"gemini 2.5 pro","effort":"","fresh":false}`},
		{"model with leading space", `{"kind":"agy","model":" gemini-2.5-pro","effort":"","fresh":false}`},
		{"model with leading dash", `{"kind":"agy","model":"-bad-flag","effort":"","fresh":false}`},
		{"model with shell chars semicolon", `{"kind":"agy","model":"opus;rm","effort":"","fresh":false}`},
		{"model with shell chars subshell", `{"kind":"agy","model":"opus$(id)","effort":"","fresh":false}`},
		{"model with shell chars pipe", `{"kind":"agy","model":"opus|cat","effort":"","fresh":false}`},
		{"model too long", `{"kind":"agy","model":"` + strings.Repeat("a", 129) + `","effort":"","fresh":false}`},
		{"invalid effort", `{"kind":"claude","model":"opus","effort":"ultra","fresh":false}`},
		{"unknown json field", `{"kind":"agy","model":"gemini-2.5-pro","effort":"","fresh":false,"unknown":true}`},
		{"malformed json", `{bad`},
	}
	for _, tc := range invalidBodies {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			env.srv.ServeHTTP(rec, newSuperControlRequest(http.MethodPost, testSuperSwitchAPIPath, tc.body, env.cookie))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s status=%d body=%s, want 400", tc.name, rec.Code, rec.Body.String())
			}
			var eResp superControlErrorResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &eResp); err != nil || eResp.OK || eResp.Error == "" {
				t.Fatalf("%s body=%q, want JSON {ok:false, error:...}", tc.name, rec.Body.String())
			}
		})
	}
	if called {
		t.Fatal("SuperSwitchExec must not be invoked on rejected requests")
	}
}

func TestSuperSwitchSameCLIAndAtomicUpdate(t *testing.T) {
	var gotArgs []string
	liveKind := "agy"
	livePane := "w1:p0"
	sid := "11111111-2222-3333-4444-555555555555"

	env := newSuperTestEnv(t, func(cfg *Config) {
		applyOfflineDiscovery(t, cfg)
		cfg.SuperHerdrExec = func(ctx context.Context, args []string) ([]byte, error) {
			return liveHerdrHook(liveKind, "idle", livePane)(ctx, args)
		}
		cfg.SuperSwitchExec = func(_ context.Context, args []string) ([]byte, error) {
			gotArgs = append([]string(nil), args...)
			return json.Marshal(map[string]any{
				"ok":           true,
				"action":       "resumed",
				"forced_fresh": false,
				"fresh":        false,
				"resumed":      true,
				"previous": map[string]any{
					"kind":       "agy",
					"model":      "gemini-2.5-pro",
					"effort":     "",
					"pane_id":    "w1:p0",
					"session_id": sid,
				},
				"current": map[string]any{
					"kind":       "agy",
					"model":      "gemini-2.5-flash",
					"effort":     "high",
					"pane_id":    "w1:p1",
					"session_id": sid,
				},
				"message": "Super 已切换到 gemini-2.5-flash（续接会话）",
			})
		}
	})

	superJSONPath := writeTestSuperJSON(t, env.superHome, `{
  "local_machine": "workstation",
  "super_agent_name": "super",
  "super": {
    "kind": "agy",
    "model": "gemini-2.5-pro",
    "extra_args": ["--dangerously-skip-permissions"],
    "models": {
      "agy": ["gemini-2.5-pro", "gemini-2.5-flash"]
    }
  },
  "levels": {
    "deep": {
      "agy": ["gemini-2.5-pro", null],
      "claude": ["opus", "max"]
    }
  },
  "board": {
    "title": "My Custom Board",
    "timezone": "Asia/Shanghai"
  },
  "lark_gateway": {
    "enabled": true,
    "media_dir": "state/media"
  }
}
`)
	// Start with 0644 to verify updateSuperJSONAtomic enforces 0600 perms.
	if err := os.Chmod(superJSONPath, 0o644); err != nil {
		t.Fatal(err)
	}
	writeTestSuperSession(t, env.superHome, `{"conversation_id":"`+sid+`","session_id":"`+sid+`","kind":"agy","model":"gemini-2.5-pro","effort":"","pane_id":"w1:p0"}`)

	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, newSuperControlRequest(
		http.MethodPost,
		testSuperSwitchAPIPath,
		`{"kind":"agy","model":"gemini-2.5-flash","effort":"high","fresh":false}`,
		env.cookie,
	))
	if rec.Code != http.StatusOK {
		t.Fatalf("same-CLI switch status=%d body=%s", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control=%q, want no-store", cc)
	}

	wantArgs := []string{"up", "--replace", "--kind", "agy", "--model", "gemini-2.5-flash", "--effort", "high", "--json"}
	if !reflect.DeepEqual(gotArgs, wantArgs) {
		t.Fatalf("team args=%v, want %v (no --fresh)", gotArgs, wantArgs)
	}

	var resp superSwitchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode switch response: %v", err)
	}
	if !resp.OK || resp.ForcedFresh || resp.Fresh || !resp.Resumed {
		t.Fatalf("unexpected flags: %+v", resp)
	}
	if resp.Current.Kind != "agy" || resp.Current.Model != "gemini-2.5-flash" || resp.Current.Effort != "high" || resp.Current.SessionID != sid {
		t.Fatalf("unexpected current: %+v", resp.Current)
	}
	if resp.Config.Capabilities.Switching {
		t.Fatalf("post-switch config.capabilities.switching must be false")
	}
	if resp.Config.Configured != (superProfile{Kind: "agy", Model: "gemini-2.5-flash", Effort: "high"}) {
		t.Fatalf("post-switch configured=%+v", resp.Config.Configured)
	}

	// Verify super.json updated atomically with 0600 perms and preserved unrelated keys.
	info, err := os.Stat(superJSONPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("super.json perms=%o, want 0600", perm)
	}
	doc, err := readSuperJSONRaw(superJSONPath)
	if err != nil {
		t.Fatal(err)
	}
	if doc["local_machine"] != "workstation" {
		t.Fatalf("local_machine lost: %v", doc["local_machine"])
	}
	board, _ := doc["board"].(map[string]any)
	if board == nil || board["title"] != "My Custom Board" {
		t.Fatalf("board lost: %v", doc["board"])
	}
	lark, _ := doc["lark_gateway"].(map[string]any)
	if lark == nil || lark["enabled"] != true {
		t.Fatalf("lark_gateway lost: %v", doc["lark_gateway"])
	}
	levels, _ := doc["levels"].(map[string]any)
	if levels == nil || levels["deep"] == nil {
		t.Fatalf("levels lost: %v", doc["levels"])
	}
	superObj, _ := doc["super"].(map[string]any)
	if superObj["kind"] != "agy" || superObj["model"] != "gemini-2.5-flash" || superObj["effort"] != "high" {
		t.Fatalf("super object not updated: %+v", superObj)
	}
	if extraArgs, ok := superObj["extra_args"].([]any); !ok || len(extraArgs) != 1 || extraArgs[0] != "--dangerously-skip-permissions" {
		t.Fatalf("super.extra_args lost: %v", superObj["extra_args"])
	}

	// Clearing effort to "" explicitly passes "--effort", "" and persists "".
	recClear := httptest.NewRecorder()
	env.srv.ServeHTTP(recClear, newSuperControlRequest(
		http.MethodPost,
		testSuperSwitchAPIPath,
		`{"kind":"agy","model":"gemini-2.5-pro","effort":"","fresh":false}`,
		env.cookie,
	))
	if recClear.Code != http.StatusOK {
		t.Fatalf("clear effort status=%d body=%s", recClear.Code, recClear.Body.String())
	}
	wantClearArgs := []string{"up", "--replace", "--kind", "agy", "--model", "gemini-2.5-pro", "--effort", "", "--json"}
	if !reflect.DeepEqual(gotArgs, wantClearArgs) {
		t.Fatalf("clear effort args=%v, want %v", gotArgs, wantClearArgs)
	}
	docAfterClear, err := readSuperJSONRaw(superJSONPath)
	if err != nil {
		t.Fatal(err)
	}
	if superAfterClear := docAfterClear["super"].(map[string]any); superAfterClear["effort"] != "" {
		t.Fatalf("expected effort=\"\" in super.json, got %#v", superAfterClear["effort"])
	}
}

func TestSuperSwitchCrossCLIForcesFresh(t *testing.T) {
	cases := []struct {
		name       string
		prevKind   string
		prevModel  string
		liveHerdr  bool
		legacySess bool
		reqKind    string
		reqModel   string
		reqEffort  string
	}{
		{
			name:      "agy to claude forces fresh",
			prevKind:  "agy",
			prevModel: "gemini-2.5-pro",
			liveHerdr: true,
			reqKind:   "claude",
			reqModel:  "opus",
			reqEffort: "max",
		},
		{
			name:      "claude to agy forces fresh",
			prevKind:  "claude",
			prevModel: "opus",
			liveHerdr: true,
			reqKind:   "agy",
			reqModel:  "gemini-2.5-pro",
			reqEffort: "",
		},
		{
			name:       "offline legacy agy session to claude forces fresh",
			prevKind:   "agy",
			prevModel:  "gemini-2.5-pro",
			liveHerdr:  false,
			legacySess: true,
			reqKind:    "claude",
			reqModel:   "sonnet",
			reqEffort:  "high",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotArgs []string
			env := newSuperTestEnv(t, func(cfg *Config) {
				applyOfflineDiscovery(t, cfg)
				if tc.liveHerdr {
					cfg.SuperHerdrExec = liveHerdrHook(tc.prevKind, "idle", "w1:p0")
				} else {
					cfg.SuperHerdrExec = offlineHerdrHook
				}
				cfg.SuperSwitchExec = func(_ context.Context, args []string) ([]byte, error) {
					gotArgs = append([]string(nil), args...)
					return json.Marshal(map[string]any{
						"ok":           true,
						"action":       "switched",
						"forced_fresh": true,
						"fresh":        true,
						"resumed":      false,
						"current": map[string]any{
							"kind":       tc.reqKind,
							"model":      tc.reqModel,
							"effort":     tc.reqEffort,
							"pane_id":    "w1:p9",
							"session_id": "99999999-8888-7777-6666-555555555555",
						},
						"message": "switched",
					})
				}
			})

			writeTestSuperJSON(t, env.superHome, `{"super":{"kind":"`+tc.prevKind+`","model":"`+tc.prevModel+`"}}`)
			if tc.legacySess {
				writeTestSuperSession(t, env.superHome, `{"conversation_id":"11111111-2222-3333-4444-555555555555","pane_id":"w1:p0"}`)
			}

			body, err := json.Marshal(superSwitchRequest{
				Kind:   tc.reqKind,
				Model:  tc.reqModel,
				Effort: tc.reqEffort,
				Fresh:  false,
			})
			if err != nil {
				t.Fatal(err)
			}

			rec := httptest.NewRecorder()
			env.srv.ServeHTTP(rec, newSuperControlRequest(http.MethodPost, testSuperSwitchAPIPath, string(body), env.cookie))
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}

			wantArgs := []string{"up", "--replace", "--kind", tc.reqKind, "--model", tc.reqModel, "--effort", tc.reqEffort, "--json", "--fresh"}
			if !reflect.DeepEqual(gotArgs, wantArgs) {
				t.Fatalf("team args=%v, want %v", gotArgs, wantArgs)
			}

			var resp superSwitchResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if !resp.OK || !resp.ForcedFresh || !resp.Fresh || resp.Resumed {
				t.Fatalf("expected forced_fresh=true fresh=true resumed=false, got %+v", resp)
			}

			doc, err := readSuperJSONRaw(filepath.Join(env.superHome, "super.json"))
			if err != nil {
				t.Fatal(err)
			}
			superObj := doc["super"].(map[string]any)
			if superObj["kind"] != tc.reqKind || superObj["model"] != tc.reqModel || superObj["effort"] != tc.reqEffort {
				t.Fatalf("super.json=%+v, want %s/%s/%s", superObj, tc.reqKind, tc.reqModel, tc.reqEffort)
			}
		})
	}
}

func TestSuperSwitchRollbackOnTeamFailure(t *testing.T) {
	t.Run("restores exact previous super.json bytes on exec error", func(t *testing.T) {
		env := newSuperTestEnv(t, func(cfg *Config) {
			applyOfflineDiscovery(t, cfg)
			cfg.SuperHerdrExec = liveHerdrHook("agy", "idle", "w1:p0")
			cfg.SuperSwitchExec = func(context.Context, []string) ([]byte, error) {
				return []byte("herdr unavailable"), errors.New("exit status 1")
			}
		})

		original := "{\n  \"board\": {\"title\": \"Keep Me\"},\n  \"super\": {\"kind\": \"agy\", \"model\": \"gemini-2.5-pro\"}\n}\n"
		superJSONPath := writeTestSuperJSON(t, env.superHome, original)

		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, newSuperControlRequest(
			http.MethodPost,
			testSuperSwitchAPIPath,
			`{"kind":"claude","model":"opus","effort":"max","fresh":false}`,
			env.cookie,
		))
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status=%d body=%s, want 502", rec.Code, rec.Body.String())
		}
		var errResp superControlErrorResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil || errResp.OK || !strings.Contains(errResp.Error, "herdr unavailable") {
			t.Fatalf("error response=%q, want JSON error with detail", rec.Body.String())
		}
		after, err := os.ReadFile(superJSONPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != original {
			t.Fatalf("super.json not restored:\ngot:  %q\nwant: %q", string(after), original)
		}
	})

	t.Run("restores previous super.json when team returns ok=false JSON", func(t *testing.T) {
		env := newSuperTestEnv(t, func(cfg *Config) {
			applyOfflineDiscovery(t, cfg)
			cfg.SuperHerdrExec = offlineHerdrHook
			cfg.SuperSwitchExec = func(context.Context, []string) ([]byte, error) {
				return []byte(`{"ok":false,"message":"claude binary not found"}`), nil
			}
		})
		original := `{"super":{"kind":"agy","model":"gemini-2.5-pro"}}` + "\n"
		superJSONPath := writeTestSuperJSON(t, env.superHome, original)

		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, newSuperControlRequest(
			http.MethodPost,
			testSuperSwitchAPIPath,
			`{"kind":"claude","model":"opus","effort":"high","fresh":false}`,
			env.cookie,
		))
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status=%d, want 502", rec.Code)
		}
		var errResp superControlErrorResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil || errResp.OK || errResp.Error != "claude binary not found" {
			t.Fatalf("error response=%+v", errResp)
		}
		after, err := os.ReadFile(superJSONPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != original {
			t.Fatalf("super.json not restored after ok=false")
		}
	})

	t.Run("removes newly created super.json on rollback if none existed before", func(t *testing.T) {
		env := newSuperTestEnv(t, func(cfg *Config) {
			applyOfflineDiscovery(t, cfg)
			cfg.SuperHerdrExec = offlineHerdrHook
			cfg.SuperSwitchExec = func(context.Context, []string) ([]byte, error) {
				return nil, errors.New("boom")
			}
		})
		superJSONPath := filepath.Join(env.superHome, "super.json")

		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, newSuperControlRequest(
			http.MethodPost,
			testSuperSwitchAPIPath,
			`{"kind":"claude","model":"opus","effort":"","fresh":true}`,
			env.cookie,
		))
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status=%d, want 502", rec.Code)
		}
		if _, err := os.Stat(superJSONPath); !os.IsNotExist(err) {
			t.Fatalf("expected super.json to be removed on rollback, stat err=%v", err)
		}
	})
}

func TestSuperSwitchConcurrentReturns409(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce sync.Once

	env := newSuperTestEnv(t, func(cfg *Config) {
		applyOfflineDiscovery(t, cfg)
		cfg.SuperHerdrExec = liveHerdrHook("agy", "idle", "w1:p0")
		cfg.SuperSwitchExec = func(context.Context, []string) ([]byte, error) {
			startOnce.Do(func() { close(started) })
			<-release
			return []byte(`{"ok":true,"action":"resumed","forced_fresh":false,"fresh":false,"resumed":true,"message":"done"}`), nil
		}
	})
	writeTestSuperJSON(t, env.superHome, `{"super":{"kind":"agy","model":"gemini-2.5-pro"}}`)

	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, newSuperControlRequest(
			http.MethodPost,
			testSuperSwitchAPIPath,
			`{"kind":"agy","model":"gemini-2.5-flash","effort":"low","fresh":false}`,
			env.cookie,
		))
		firstDone <- rec
	}()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first switch to enter exec")
	}

	// While first switch is running, GET /api/super/config must report switching=true.
	cfgRec := httptest.NewRecorder()
	env.srv.ServeHTTP(cfgRec, newSuperControlRequest(http.MethodGet, testSuperConfigAPIPath, "", env.cookie))
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("config while switching status=%d", cfgRec.Code)
	}
	var cfgWhile superRuntimeConfigResponse
	if err := json.Unmarshal(cfgRec.Body.Bytes(), &cfgWhile); err != nil {
		t.Fatal(err)
	}
	if !cfgWhile.Capabilities.Switching {
		t.Fatalf("expected capabilities.switching=true while switch is in flight")
	}

	// Second concurrent POST must receive 409 Conflict immediately.
	secondRec := httptest.NewRecorder()
	env.srv.ServeHTTP(secondRec, newSuperControlRequest(
		http.MethodPost,
		testSuperSwitchAPIPath,
		`{"kind":"claude","model":"opus","effort":"max","fresh":false}`,
		env.cookie,
	))
	if secondRec.Code != http.StatusConflict {
		t.Fatalf("concurrent switch status=%d body=%s, want 409", secondRec.Code, secondRec.Body.String())
	}
	var conflictResp superControlErrorResponse
	if err := json.Unmarshal(secondRec.Body.Bytes(), &conflictResp); err != nil || conflictResp.OK || conflictResp.Error == "" {
		t.Fatalf("conflict response=%q, want JSON error", secondRec.Body.String())
	}

	close(release)
	firstRec := <-firstDone
	if firstRec.Code != http.StatusOK {
		t.Fatalf("first switch status=%d body=%s, want 200", firstRec.Code, firstRec.Body.String())
	}

	// After completion, switching=false again.
	cfgAfterRec := httptest.NewRecorder()
	env.srv.ServeHTTP(cfgAfterRec, newSuperControlRequest(http.MethodGet, testSuperConfigAPIPath, "", env.cookie))
	var cfgAfter superRuntimeConfigResponse
	if err := json.Unmarshal(cfgAfterRec.Body.Bytes(), &cfgAfter); err != nil {
		t.Fatal(err)
	}
	if cfgAfter.Capabilities.Switching {
		t.Fatalf("expected capabilities.switching=false after switch finishes")
	}
}

func TestSuperSwitchRealTeamBinSeparatesStderrFromJSONStdout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test requires unix")
	}
	scriptDir := t.TempDir()
	fakeTeam := filepath.Join(scriptDir, "team")
	argsLog := filepath.Join(scriptDir, "args.txt")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$@\" > \"" + argsLog + "\"\n" +
		"echo 'diagnostic warning on stderr' >&2\n" +
		"echo '{\"ok\":true,\"action\":\"switched\",\"forced_fresh\":true,\"fresh\":true,\"resumed\":false,\"current\":{\"kind\":\"claude\",\"model\":\"opus\",\"effort\":\"max\",\"pane_id\":\"w3:p0\",\"session_id\":\"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee\"},\"message\":\"ok from script\"}'\n"
	if err := os.WriteFile(fakeTeam, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	env := newSuperTestEnv(t, func(cfg *Config) {
		applyOfflineDiscovery(t, cfg)
		cfg.TeamBin = fakeTeam
		cfg.SuperHerdrExec = liveHerdrHook("agy", "idle", "w1:p0")
	})
	writeTestSuperJSON(t, env.superHome, `{"super":{"kind":"agy","model":"gemini-2.5-pro"}}`)

	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, newSuperControlRequest(
		http.MethodPost,
		testSuperSwitchAPIPath,
		`{"kind":"claude","model":"opus","effort":"max","fresh":false}`,
		env.cookie,
	))
	if rec.Code != http.StatusOK {
		t.Fatalf("real script switch status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp superSwitchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.OK || !resp.ForcedFresh || resp.Message != "ok from script" || resp.Current.PaneID != "w3:p0" {
		t.Fatalf("unexpected response from real script: %+v", resp)
	}
	rawArgs, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	gotArgs := strings.Split(strings.TrimSpace(string(rawArgs)), "\n")
	wantArgs := []string{"up", "--replace", "--kind", "claude", "--model", "opus", "--effort", "max", "--json", "--fresh"}
	if !reflect.DeepEqual(gotArgs, wantArgs) {
		t.Fatalf("script args=%v, want %v", gotArgs, wantArgs)
	}
}

func TestParseConfigDiscoverySettings(t *testing.T) {
	tmp := t.TempDir()
	superHome := filepath.Join(tmp, "super")
	fakeHome := filepath.Join(tmp, "home")

	t.Run("defaults without env", func(t *testing.T) {
		cfg, err := ParseConfig([]string{"--super-home", superHome, "--auth", "none"}, func(k string) string {
			if k == "HOME" {
				return fakeHome
			}
			return ""
		})
		if err != nil {
			t.Fatalf("ParseConfig: %v", err)
		}
		if cfg.AgyBin != "agy" {
			t.Fatalf("AgyBin=%q, want agy", cfg.AgyBin)
		}
		if cfg.ClaudeBin != "claude" {
			t.Fatalf("ClaudeBin=%q, want claude", cfg.ClaudeBin)
		}
		wantClaudeHome := filepath.Join(fakeHome, ".claude")
		if cfg.ClaudeHome != wantClaudeHome {
			t.Fatalf("ClaudeHome=%q, want %q", cfg.ClaudeHome, wantClaudeHome)
		}
	})

	t.Run("env overrides SUPER_AGY_BIN, SUPER_CLAUDE_BIN, CLAUDE_HOME", func(t *testing.T) {
		customAgy := filepath.Join(tmp, "bin", "agy-custom")
		customClaude := filepath.Join(tmp, "bin", "claude-custom")
		customClaudeHome := filepath.Join(tmp, "claude-home")
		env := map[string]string{
			"HOME":               fakeHome,
			superAgyBinEnvVar:    customAgy,
			superClaudeBinEnvVar: customClaude,
			claudeHomeEnvVar:     customClaudeHome,
		}
		cfg, err := ParseConfig([]string{"--super-home", superHome, "--auth", "none"}, func(k string) string {
			return env[k]
		})
		if err != nil {
			t.Fatalf("ParseConfig env: %v", err)
		}
		if cfg.AgyBin != customAgy || cfg.ClaudeBin != customClaude || cfg.ClaudeHome != customClaudeHome {
			t.Fatalf("got AgyBin=%q ClaudeBin=%q ClaudeHome=%q", cfg.AgyBin, cfg.ClaudeBin, cfg.ClaudeHome)
		}
	})
}

func TestSuperRuntimeConfigCatalogAndForceRefresh(t *testing.T) {
	var agyCalls atomic.Int32
	var agyVersion atomic.Int32
	agyVersion.Store(1)

	binPath := filepath.Join(t.TempDir(), "claude-embedded")
	if err := os.WriteFile(binPath, []byte(makeSyntheticEmbeddedCatalogJS(7500)), 0o600); err != nil {
		t.Fatal(err)
	}

	env := newSuperTestEnv(t, func(cfg *Config) {
		applyOfflineDiscovery(t, cfg)
		cfg.SuperHerdrExec = offlineHerdrHook
		cfg.ClaudeBinaryPath = binPath
		cfg.AgyModelsExec = func(context.Context) ([]byte, error) {
			agyCalls.Add(1)
			if agyVersion.Load() == 1 {
				return []byte(
					"alpha-pro-high\tAlpha Pro (High)\n" +
						"alpha-pro-xhigh\tAlpha Pro (XHigh)\n" +
						"alpha-pro-low\tAlpha Pro (Low)\n" +
						"router-alpha\tRouter (Alpha)\n",
				), nil
			}
			return []byte(
				"beta-core-medium\tBeta Core (Medium)\n" +
					"beta-core-high\tBeta Core (High)\n",
			), nil
		}
	})

	// 1. First GET /api/super/config triggers discovery and returns catalog_by_kind.
	rec1 := httptest.NewRecorder()
	env.srv.ServeHTTP(rec1, newSuperControlRequest(http.MethodGet, testSuperConfigAPIPath, "", env.cookie))
	if rec1.Code != http.StatusOK {
		t.Fatalf("GET /api/super/config status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	var got1 superRuntimeConfigResponse
	if err := json.Unmarshal(rec1.Body.Bytes(), &got1); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if agyCalls.Load() != 1 {
		t.Fatalf("agyCalls=%d, want 1", agyCalls.Load())
	}
	agyCat := got1.Options.CatalogByKind["agy"]
	if agyCat.Source != "cli" || agyCat.DiscoveredAt == "" || len(agyCat.Models) != 1 {
		t.Fatalf("agy catalog=%+v (want 1 flagship model with router-alpha pruned)", agyCat)
	}
	if agyCat.Models[0].ID != "alpha-pro" || agyCat.Models[0].EffortMode != "model_suffix" ||
		agyCat.Models[0].DefaultEffort != "high" || agyCat.Models[0].Variants["xhigh"] != "alpha-pro-xhigh" {
		t.Fatalf("agy model[0]=%+v", agyCat.Models[0])
	}

	claudeCat := got1.Options.CatalogByKind["claude"]
	if claudeCat.Source != "cli" || claudeCat.CatalogVersion != 7500 || len(claudeCat.Models) != 2 {
		t.Fatalf("claude catalog=%+v (want 2 main flagship models with overflow pruned)", claudeCat)
	}

	// 2. Second GET without ?refresh=1 uses TTL cache (no new AGY CLI call).
	agyVersion.Store(2)
	rec2 := httptest.NewRecorder()
	env.srv.ServeHTTP(rec2, newSuperControlRequest(http.MethodGet, testSuperConfigAPIPath, "", env.cookie))
	if rec2.Code != http.StatusOK {
		t.Fatalf("cached GET status=%d", rec2.Code)
	}
	if agyCalls.Load() != 1 {
		t.Fatalf("expected cache hit without ?refresh=1, got agyCalls=%d", agyCalls.Load())
	}
	var got2 superRuntimeConfigResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &got2); err != nil {
		t.Fatal(err)
	}
	if got2.Options.CatalogByKind["agy"].Source != "cache" || got2.Options.CatalogByKind["agy"].Models[0].ID != "alpha-pro" {
		t.Fatalf("expected cached alpha-pro, got %+v", got2.Options.CatalogByKind["agy"])
	}

	// 3. GET /api/super/config?refresh=1 forces immediate CLI re-discovery.
	rec3 := httptest.NewRecorder()
	env.srv.ServeHTTP(rec3, newSuperControlRequest(http.MethodGet, testSuperConfigAPIPath+"?refresh=1", "", env.cookie))
	if rec3.Code != http.StatusOK {
		t.Fatalf("refresh GET status=%d", rec3.Code)
	}
	if agyCalls.Load() != 2 {
		t.Fatalf("expected forced refresh AGY call, got agyCalls=%d", agyCalls.Load())
	}
	var got3 superRuntimeConfigResponse
	if err := json.Unmarshal(rec3.Body.Bytes(), &got3); err != nil {
		t.Fatal(err)
	}
	if got3.Options.CatalogByKind["agy"].Source != "cli" ||
		len(got3.Options.CatalogByKind["agy"].Models) != 1 ||
		got3.Options.CatalogByKind["agy"].Models[0].ID != "beta-core" {
		t.Fatalf("expected refreshed beta-core, got %+v", got3.Options.CatalogByKind["agy"])
	}
}

func TestSuperSwitchCatalogEffortValidationAndBracketSuffix(t *testing.T) {
	binPath := filepath.Join(t.TempDir(), "claude-embedded")
	if err := os.WriteFile(binPath, []byte(makeSyntheticEmbeddedCatalogJS(7600)), 0o600); err != nil {
		t.Fatal(err)
	}

	var (
		mu       sync.Mutex
		lastArgs []string
		execCnt  int
	)
	env := newSuperTestEnv(t, func(cfg *Config) {
		applyOfflineDiscovery(t, cfg)
		cfg.SuperHerdrExec = offlineHerdrHook
		cfg.ClaudeBinaryPath = binPath
		cfg.AgyModelsExec = func(context.Context) ([]byte, error) {
			return []byte(
				"alpha-pro-high\tAlpha Pro (High)\n" +
					"alpha-pro-xhigh\tAlpha Pro (XHigh)\n" +
					"alpha-pro-low\tAlpha Pro (Low)\n" +
					"router-alpha\tRouter (Alpha)\n",
			), nil
		}
		cfg.SuperSwitchExec = func(_ context.Context, args []string) ([]byte, error) {
			mu.Lock()
			execCnt++
			lastArgs = append([]string(nil), args...)
			mu.Unlock()
			return []byte(`{"ok":true,"action":"switched","fresh":true,"resumed":false,"message":"ok"}`), nil
		}
	})

	// Rejections -> 400 Bad Request, SuperSwitchExec must NOT be invoked.
	rejectCases := []struct {
		name       string
		body       string
		wantSubstr string
	}{
		{
			name:       "agy effort_mode=none rejects non-empty effort",
			body:       `{"kind":"agy","model":"router-alpha","effort":"high","fresh":false}`,
			wantSubstr: "该模型不支持独立 Effort 档位",
		},
		{
			name:       "claude effort_mode=none rejects non-empty effort",
			body:       `{"kind":"claude","model":"claude-legacy-a","effort":"low","fresh":false}`,
			wantSubstr: "该模型不支持独立 Effort 档位",
		},
		{
			name:       "claude 4-level model rejects xhigh",
			body:       `{"kind":"claude","model":"claude-tier-b","effort":"xhigh","fresh":false}`,
			wantSubstr: "不支持 Effort 档位 xhigh",
		},
		{
			name:       "claude 4-level alias rejects xhigh",
			body:       `{"kind":"claude","model":"tier-b","effort":"xhigh","fresh":false}`,
			wantSubstr: "不支持 Effort 档位 xhigh",
		},
		{
			name:       "claude 4-level bracket suffix [1m] rejects xhigh",
			body:       `{"kind":"claude","model":"claude-tier-b[1m]","effort":"xhigh","fresh":false}`,
			wantSubstr: "不支持 Effort 档位 xhigh",
		},
		{
			name:       "agy model_suffix rejects conflicting effort",
			body:       `{"kind":"agy","model":"alpha-pro-high","effort":"low","fresh":false}`,
			wantSubstr: "已编码在模型名中",
		},
		{
			name:       "empty bracket suffix rejected by model regex",
			body:       `{"kind":"claude","model":"claude-tier-a[]","effort":"","fresh":false}`,
			wantSubstr: "model 参数不合法",
		},
		{
			name:       "malicious bracket suffix rejected by model regex",
			body:       `{"kind":"claude","model":"claude-tier-a[1m;rm]","effort":"","fresh":false}`,
			wantSubstr: "model 参数不合法",
		},
		{
			name:       "double bracket suffix rejected by model regex",
			body:       `{"kind":"claude","model":"claude-tier-a[1m][2m]","effort":"","fresh":false}`,
			wantSubstr: "model 参数不合法",
		},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			env.srv.ServeHTTP(rec, newSuperControlRequest(http.MethodPost, testSuperSwitchAPIPath, tc.body, env.cookie))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s status=%d body=%s, want 400", tc.name, rec.Code, rec.Body.String())
			}
			var errResp superControlErrorResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil || errResp.OK || !strings.Contains(errResp.Error, tc.wantSubstr) {
				t.Fatalf("%s error=%q, want substring %q", tc.name, errResp.Error, tc.wantSubstr)
			}
		})
	}
	if execCnt != 0 {
		t.Fatalf("SuperSwitchExec called %d times on rejected requests, want 0", execCnt)
	}

	// Accepted cases -> 200 OK.
	acceptCases := []struct {
		name          string
		body          string
		wantModel     string
		wantEffortArg string
	}{
		{
			name:          "agy model_suffix with matching effort normalizes effort to empty string",
			body:          `{"kind":"agy","model":"alpha-pro-high","effort":"high","fresh":false}`,
			wantModel:     "alpha-pro-high",
			wantEffortArg: "",
		},
		{
			name:          "agy model_suffix with empty effort succeeds",
			body:          `{"kind":"agy","model":"alpha-pro-xhigh","effort":"","fresh":false}`,
			wantModel:     "alpha-pro-xhigh",
			wantEffortArg: "",
		},
		{
			name:          "agy effort_mode=none with empty effort succeeds",
			body:          `{"kind":"agy","model":"router-alpha","effort":"","fresh":false}`,
			wantModel:     "router-alpha",
			wantEffortArg: "",
		},
		{
			name:          "claude 5-level model with [1m] suffix and xhigh succeeds",
			body:          `{"kind":"claude","model":"claude-tier-a[1m]","effort":"xhigh","fresh":false}`,
			wantModel:     "claude-tier-a[1m]",
			wantEffortArg: "xhigh",
		},
		{
			name:          "claude 4-level model with [1m] suffix and max succeeds",
			body:          `{"kind":"claude","model":"claude-tier-b[1m]","effort":"max","fresh":false}`,
			wantModel:     "claude-tier-b[1m]",
			wantEffortArg: "max",
		},
		{
			name:          "claude effort_mode=none with empty effort succeeds",
			body:          `{"kind":"claude","model":"claude-legacy-a","effort":"","fresh":false}`,
			wantModel:     "claude-legacy-a",
			wantEffortArg: "",
		},
		{
			name:          "custom unrecognized model with [1m] suffix and effort succeeds",
			body:          `{"kind":"claude","model":"custom-preview-v2[1m]","effort":"xhigh","fresh":false}`,
			wantModel:     "custom-preview-v2[1m]",
			wantEffortArg: "xhigh",
		},
	}

	for _, tc := range acceptCases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			env.srv.ServeHTTP(rec, newSuperControlRequest(http.MethodPost, testSuperSwitchAPIPath, tc.body, env.cookie))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s status=%d body=%s, want 200", tc.name, rec.Code, rec.Body.String())
			}
			mu.Lock()
			argsCopy := append([]string(nil), lastArgs...)
			mu.Unlock()

			gotModel := ""
			gotEffort := ""
			for i := 0; i+1 < len(argsCopy); i++ {
				if argsCopy[i] == "--model" {
					gotModel = argsCopy[i+1]
				}
				if argsCopy[i] == "--effort" {
					gotEffort = argsCopy[i+1]
				}
			}
			if gotModel != tc.wantModel || gotEffort != tc.wantEffortArg {
				t.Fatalf("%s args=%v (model=%q effort=%q), want model=%q effort=%q", tc.name, argsCopy, gotModel, gotEffort, tc.wantModel, tc.wantEffortArg)
			}

			doc, err := readSuperJSONRaw(filepath.Join(env.superHome, "super.json"))
			if err != nil {
				t.Fatal(err)
			}
			superObj := doc["super"].(map[string]any)
			if superObj["model"] != tc.wantModel || superObj["effort"] != tc.wantEffortArg {
				t.Fatalf("%s super.json=%+v, want model=%q effort=%q", tc.name, superObj, tc.wantModel, tc.wantEffortArg)
			}
		})
	}
}

func TestSuperLiveRuntimeTTLCacheRefreshAndSwitchInvalidation(t *testing.T) {
	var (
		herdrCalls atomic.Int32
		stateMu    sync.RWMutex
		liveKind   = "agy"
		liveStatus = "idle"
		livePane   = "w1:p0"
	)

	env := newSuperTestEnv(t, func(cfg *Config) {
		applyOfflineDiscovery(t, cfg)
		cfg.SuperHerdrExec = func(ctx context.Context, args []string) ([]byte, error) {
			herdrCalls.Add(1)
			stateMu.RLock()
			k, st, p := liveKind, liveStatus, livePane
			stateMu.RUnlock()
			return liveHerdrHook(k, st, p)(ctx, args)
		}
		cfg.SuperSwitchExec = func(_ context.Context, _ []string) ([]byte, error) {
			// Simulate team up switching live runtime to claude on w2:p0.
			stateMu.Lock()
			liveKind = "claude"
			liveStatus = "working"
			livePane = "w2:p0"
			stateMu.Unlock()
			return []byte(`{"ok":true,"action":"switched","forced_fresh":true,"fresh":true,"resumed":false,"current":{"kind":"claude","model":"opus","effort":"max","pane_id":"w2:p0","session_id":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"},"message":"switched"}`), nil
		}
	})
	writeTestSuperJSON(t, env.superHome, `{"super":{"kind":"agy","model":"gemini-2.5-pro","effort":"high"}}`)

	var clockMu sync.Mutex
	curTime := time.Date(2026, 12, 4, 19, 0, 0, 0, time.UTC)
	env.srv.discovery.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curTime = curTime.Add(d)
		clockMu.Unlock()
	}

	// 1. Concurrent cold requests coalesce into a single herdr agent get call.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			env.srv.ServeHTTP(rec, newSuperControlRequest(http.MethodGet, testSuperConfigAPIPath, "", env.cookie))
			if rec.Code != http.StatusOK {
				t.Errorf("concurrent GET status=%d", rec.Code)
				return
			}
			var got superRuntimeConfigResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Errorf("decode: %v", err)
				return
			}
			if !got.Runtime.Alive || got.Runtime.PaneID != "w1:p0" {
				t.Errorf("unexpected runtime=%+v", got.Runtime)
			}
		}()
	}
	wg.Wait()
	if calls := herdrCalls.Load(); calls != 1 {
		t.Fatalf("concurrent cold GET /api/super/config invoked herdr %d times, want 1", calls)
	}

	// 2. Within 5s TTL, mutating fake herdr does not trigger another subprocess; cached runtime is returned.
	stateMu.Lock()
	liveStatus = "working"
	livePane = "w1:p1"
	stateMu.Unlock()
	advance(2 * time.Second)

	recCached := httptest.NewRecorder()
	env.srv.ServeHTTP(recCached, newSuperControlRequest(http.MethodGet, testSuperConfigAPIPath, "", env.cookie))
	if recCached.Code != http.StatusOK {
		t.Fatalf("cached GET status=%d", recCached.Code)
	}
	if calls := herdrCalls.Load(); calls != 1 {
		t.Fatalf("expected TTL cache hit, got herdrCalls=%d", calls)
	}
	var gotCached superRuntimeConfigResponse
	if err := json.Unmarshal(recCached.Body.Bytes(), &gotCached); err != nil {
		t.Fatal(err)
	}
	if gotCached.Runtime.PaneID != "w1:p0" || gotCached.Runtime.Status != "idle" {
		t.Fatalf("expected cached runtime w1:p0/idle, got %+v", gotCached.Runtime)
	}

	// 3. ?refresh=1 bypasses the 5s TTL cache and observes updated herdr state.
	recRefresh := httptest.NewRecorder()
	env.srv.ServeHTTP(recRefresh, newSuperControlRequest(http.MethodGet, testSuperConfigAPIPath+"?refresh=1", "", env.cookie))
	if recRefresh.Code != http.StatusOK {
		t.Fatalf("refresh GET status=%d", recRefresh.Code)
	}
	if calls := herdrCalls.Load(); calls != 2 {
		t.Fatalf("expected ?refresh=1 to call herdr, got herdrCalls=%d", calls)
	}
	var gotRefresh superRuntimeConfigResponse
	if err := json.Unmarshal(recRefresh.Body.Bytes(), &gotRefresh); err != nil {
		t.Fatal(err)
	}
	if gotRefresh.Runtime.PaneID != "w1:p1" || gotRefresh.Runtime.Status != "working" {
		t.Fatalf("expected refreshed runtime w1:p1/working, got %+v", gotRefresh.Runtime)
	}

	// 4. After TTL expires (>5s), cache refreshes automatically.
	stateMu.Lock()
	livePane = "w1:p2"
	stateMu.Unlock()
	advance(superLiveRuntimeTTL + time.Second)

	recExpired := httptest.NewRecorder()
	env.srv.ServeHTTP(recExpired, newSuperControlRequest(http.MethodGet, testSuperConfigAPIPath, "", env.cookie))
	if recExpired.Code != http.StatusOK {
		t.Fatalf("expired GET status=%d", recExpired.Code)
	}
	if calls := herdrCalls.Load(); calls != 3 {
		t.Fatalf("expected TTL expiry refresh, got herdrCalls=%d", calls)
	}
	var gotExpired superRuntimeConfigResponse
	if err := json.Unmarshal(recExpired.Body.Bytes(), &gotExpired); err != nil {
		t.Fatal(err)
	}
	if gotExpired.Runtime.PaneID != "w1:p2" {
		t.Fatalf("expected expired runtime w1:p2, got %+v", gotExpired.Runtime)
	}

	// 5. POST /api/super/switch immediately invalidates the live runtime cache.
	recSwitch := httptest.NewRecorder()
	env.srv.ServeHTTP(recSwitch, newSuperControlRequest(
		http.MethodPost,
		testSuperSwitchAPIPath,
		`{"kind":"claude","model":"opus","effort":"max","fresh":false}`,
		env.cookie,
	))
	if recSwitch.Code != http.StatusOK {
		t.Fatalf("POST /api/super/switch status=%d body=%s", recSwitch.Code, recSwitch.Body.String())
	}
	var switchResp superSwitchResponse
	if err := json.Unmarshal(recSwitch.Body.Bytes(), &switchResp); err != nil {
		t.Fatal(err)
	}
	if switchResp.Config.Runtime.Kind != "claude" || switchResp.Config.Runtime.PaneID != "w2:p0" {
		t.Fatalf("post-switch config runtime=%+v, want claude/w2:p0", switchResp.Config.Runtime)
	}
	callsAfterSwitch := herdrCalls.Load()

	// Immediate GET /api/super/config sees the post-switch runtime without re-calling herdr.
	recAfter := httptest.NewRecorder()
	env.srv.ServeHTTP(recAfter, newSuperControlRequest(http.MethodGet, testSuperConfigAPIPath, "", env.cookie))
	if recAfter.Code != http.StatusOK {
		t.Fatalf("post-switch GET status=%d", recAfter.Code)
	}
	if herdrCalls.Load() != callsAfterSwitch {
		t.Fatalf("expected post-switch GET to hit refreshed live cache: calls=%d want %d", herdrCalls.Load(), callsAfterSwitch)
	}
	var gotAfter superRuntimeConfigResponse
	if err := json.Unmarshal(recAfter.Body.Bytes(), &gotAfter); err != nil {
		t.Fatal(err)
	}
	if gotAfter.Runtime.Kind != "claude" || gotAfter.Runtime.PaneID != "w2:p0" {
		t.Fatalf("post-switch GET runtime=%+v, want claude/w2:p0", gotAfter.Runtime)
	}

	// 6. Verify readSuperJSONRaw stat-cache returns isolated clones (caller mutation does not corrupt cache).
	superJSONPath := filepath.Join(env.superHome, "super.json")
	doc1, err := readSuperJSONRaw(superJSONPath)
	if err != nil {
		t.Fatal(err)
	}
	doc1["super"].(map[string]any)["model"] = "mutated-in-memory"
	doc2, err := readSuperJSONRaw(superJSONPath)
	if err != nil {
		t.Fatal(err)
	}
	if doc2["super"].(map[string]any)["model"] != "opus" {
		t.Fatalf("stat-cached super.json corrupted by caller mutation: %+v", doc2["super"])
	}
}

func TestSuperRuntimeConfigETag304AndGzip(t *testing.T) {
	env := newSuperTestEnv(t, func(cfg *Config) {
		applyOfflineDiscovery(t, cfg)
		cfg.SuperHerdrExec = liveHerdrHook("agy", "idle", "w1:p0")
	})
	writeTestSuperJSON(t, env.superHome, `{"super":{"kind":"agy","model":"gemini-2.5-pro","effort":"high"}}`)

	// 1. Plain GET returns 200 with Cache-Control: private, no-cache, Vary, and ETag.
	rec1 := httptest.NewRecorder()
	env.srv.ServeHTTP(rec1, newSuperControlRequest(http.MethodGet, testSuperConfigAPIPath, "", env.cookie))
	if rec1.Code != http.StatusOK {
		t.Fatalf("GET status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	if cc := rec1.Header().Get("Cache-Control"); cc != "private, no-cache" {
		t.Fatalf("Cache-Control=%q, want private, no-cache", cc)
	}
	if vary := rec1.Header().Get("Vary"); vary != "Accept-Encoding" {
		t.Fatalf("Vary=%q, want Accept-Encoding", vary)
	}
	etag := rec1.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("expected non-empty ETag header")
	}

	// 2. Conditional GET with matching If-None-Match returns 304 Not Modified with empty body.
	req304 := newSuperControlRequest(http.MethodGet, testSuperConfigAPIPath, "", env.cookie)
	req304.Header.Set("If-None-Match", etag)
	rec304 := httptest.NewRecorder()
	env.srv.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("conditional GET status=%d, want 304", rec304.Code)
	}
	if rec304.Body.Len() != 0 {
		t.Fatalf("304 body len=%d, want 0", rec304.Body.Len())
	}
	if rec304.Header().Get("ETag") != etag {
		t.Fatalf("304 ETag=%q, want %q", rec304.Header().Get("ETag"), etag)
	}

	// 3. GET with Accept-Encoding: gzip returns valid gzip-compressed JSON matching the plain response.
	reqGzip := newSuperControlRequest(http.MethodGet, testSuperConfigAPIPath, "", env.cookie)
	reqGzip.Header.Set("Accept-Encoding", "gzip")
	recGzip := httptest.NewRecorder()
	env.srv.ServeHTTP(recGzip, reqGzip)
	if recGzip.Code != http.StatusOK {
		t.Fatalf("gzip GET status=%d", recGzip.Code)
	}
	if ce := recGzip.Header().Get("Content-Encoding"); ce != "gzip" {
		t.Fatalf("Content-Encoding=%q, want gzip", ce)
	}
	if recGzip.Header().Get("ETag") != etag {
		t.Fatalf("gzip ETag=%q, want %q", recGzip.Header().Get("ETag"), etag)
	}
	gr, err := gzip.NewReader(recGzip.Body)
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	unzipped, err := io.ReadAll(gr)
	if err != nil {
		t.Fatalf("read gzip body: %v", err)
	}
	if err := gr.Close(); err != nil {
		t.Fatalf("close gzip reader: %v", err)
	}
	var got superRuntimeConfigResponse
	if err := json.Unmarshal(unzipped, &got); err != nil {
		t.Fatalf("decode gunzipped body: %v", err)
	}
	if got.Configured.Model != "gemini-2.5-pro" || !got.Runtime.Alive || got.Runtime.PaneID != "w1:p0" {
		t.Fatalf("unexpected gunzipped payload: %+v", got)
	}

	// 4. Conditional GET with both Accept-Encoding: gzip and matching If-None-Match returns 304.
	reqGzip304 := newSuperControlRequest(http.MethodGet, testSuperConfigAPIPath, "", env.cookie)
	reqGzip304.Header.Set("Accept-Encoding", "gzip")
	reqGzip304.Header.Set("If-None-Match", etag)
	recGzip304 := httptest.NewRecorder()
	env.srv.ServeHTTP(recGzip304, reqGzip304)
	if recGzip304.Code != http.StatusNotModified || recGzip304.Body.Len() != 0 {
		t.Fatalf("gzip 304 status=%d bodyLen=%d, want 304/0", recGzip304.Code, recGzip304.Body.Len())
	}
}

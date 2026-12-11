package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testAGYUsageJSON = `{"status":"SUCCESS","command":{"data":{"groups":[
	{"name":"Gemini Models","buckets":[
		{"id":"gemini-5h","window":"5h","remaining_fraction":0.99,"reset_time":"2026-12-11T05:36:47Z"},
		{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.013,"reset_time":"2026-12-13T00:30:28Z"}]},
	{"name":"Claude and GPT models","buckets":[
		{"id":"3p-5h","window":"5h","remaining_fraction":1},
		{"id":"3p-weekly","window":"weekly","remaining_fraction":0.5}]}
]}}}`

func setupAGYTestServer(t *testing.T) (*Server, string, string) {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	cliDir := filepath.Join(home, ".gemini", "antigravity-cli")
	accounts := filepath.Join(cliDir, "accounts")
	if err := os.MkdirAll(accounts, 0o700); err != nil {
		t.Fatal(err)
	}
	writeAGYTestFile(t, filepath.Join(cliDir, "antigravity-oauth-token"), "active-alpha-token")
	writeAGYTestFile(t, filepath.Join(accounts, "alpha.token"), "alpha-token")
	writeAGYTestFile(t, filepath.Join(accounts, "beta.token"), "beta-token")
	writeAGYTestFile(t, filepath.Join(accounts, ".current"), "alpha\n")

	fakeAgy := filepath.Join(root, "fake-agy")
	script := "#!/bin/sh\ncat <<'JSON'\n" + testAGYUsageJSON + "\nJSON\n"
	if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	superHome := filepath.Join(root, "super")
	env := map[string]string{
		"HOME":                 home,
		"SUPER_AGY_CLI_DIR":    cliDir,
		"SUPER_AGY_BIN":        fakeAgy,
		"SUPER_QUOTA_CACHE_FILE": filepath.Join(superHome, "state", "quota-cache.json"),
	}
	cfg, err := ParseConfig([]string{
		"--super-home", superHome,
		"--auth", "none",
		"--agy-bin", fakeAgy,
	}, func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	return srv, cliDir, cfg.QuotaCacheFile
}

func writeAGYTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func doAGYJSON(t *testing.T, srv *Server, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, testOrigin+path, strings.NewReader(body))
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", testOrigin)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestAGYAccountsListEndpoint(t *testing.T) {
	srv, _, _ := setupAGYTestServer(t)
	rec := doAGYJSON(t, srv, http.MethodGet, "/api/agy/accounts", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		OK       bool `json:"ok"`
		Current  string `json:"current"`
		Slots    []struct {
			Name   string `json:"name"`
			Active bool   `json:"active"`
		} `json:"slots"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.OK || resp.Current != "alpha" || len(resp.Slots) != 2 {
		t.Fatalf("resp=%+v", resp)
	}
}

func TestAGYSwitchAndRemoveEndpoints(t *testing.T) {
	srv, cliDir, _ := setupAGYTestServer(t)
	accounts := filepath.Join(cliDir, "accounts")

	rec := doAGYJSON(t, srv, http.MethodPost, "/api/agy/switch", `{"slot":"beta"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("switch status=%d body=%s", rec.Code, rec.Body.String())
	}
	current, _ := os.ReadFile(filepath.Join(accounts, ".current"))
	if strings.TrimSpace(string(current)) != "beta" {
		t.Fatalf("current=%q", current)
	}
	active, _ := os.ReadFile(filepath.Join(cliDir, "antigravity-oauth-token"))
	if string(active) != "beta-token" {
		t.Fatalf("active=%q", active)
	}
	// Previous slot synced back.
	alphaSaved, _ := os.ReadFile(filepath.Join(accounts, "alpha.token"))
	if string(alphaSaved) != "active-alpha-token" {
		t.Fatalf("alpha not synced: %q", alphaSaved)
	}

	// Invalid and missing slots.
	if rec := doAGYJSON(t, srv, http.MethodPost, "/api/agy/switch", `{"slot":"../x"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid status=%d", rec.Code)
	}
	if rec := doAGYJSON(t, srv, http.MethodPost, "/api/agy/switch", `{"slot":"ghost"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("missing status=%d", rec.Code)
	}

	// Cannot remove active beta.
	if rec := doAGYJSON(t, srv, http.MethodPost, "/api/agy/remove", `{"slot":"beta"}`); rec.Code != http.StatusConflict {
		t.Fatalf("remove active status=%d body=%s", rec.Code, rec.Body.String())
	}
	// Remove inactive alpha.
	if rec := doAGYJSON(t, srv, http.MethodPost, "/api/agy/remove", `{"slot":"alpha"}`); rec.Code != http.StatusOK {
		t.Fatalf("remove alpha status=%d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(accounts, "alpha.token")); !os.IsNotExist(err) {
		t.Fatal("alpha token still present")
	}
}

func TestAGYUsageRefreshWritesQuotaCacheAndServesIt(t *testing.T) {
	srv, _, cachePath := setupAGYTestServer(t)
	rec := doAGYJSON(t, srv, http.MethodPost, "/api/agy/usage/refresh", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		OK    bool `json:"ok"`
		Cache struct {
			UpdatedAt string `json:"updated_at"`
			Slots     []struct {
				Slot           string   `json:"slot"`
				Gemini5hPct    *float64 `json:"gemini_5h_pct"`
				GeminiWeekPct  *float64 `json:"gemini_week_pct"`
				GeminiWeekReset string `json:"gemini_week_reset"`
				TpWeekPct       *float64 `json:"tp_week_pct"`
			} `json:"slots"`
		} `json:"cache"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.OK || len(resp.Cache.Slots) != 2 {
		t.Fatalf("refresh resp=%+v", resp)
	}

	raw, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatalf("cache file not written: %v", err)
	}
	var fileCache map[string]any
	if err := json.Unmarshal(raw, &fileCache); err != nil {
		t.Fatal(err)
	}

	// The existing /api/quota endpoint must expose the freshly written cache.
	qRec := doAGYJSON(t, srv, http.MethodGet, "/api/quota", "")
	if qRec.Code != http.StatusOK {
		t.Fatalf("quota status=%d", qRec.Code)
	}
	var quota map[string]any
	if err := json.Unmarshal(qRec.Body.Bytes(), &quota); err != nil {
		t.Fatal(err)
	}
	qc, ok := quota["quota_cache"].(map[string]any)
	if !ok {
		body := qRec.Body.String()
		if len(body) > 400 {
			body = body[:400]
		}
		t.Fatalf("quota_cache missing from /api/quota: %s", body)
	}
	slots, _ := qc["slots"].([]any)
	if len(slots) != 2 {
		t.Fatalf("quota_cache slots=%d", len(slots))
	}
}

func TestAGYPostRequiresSameSite(t *testing.T) {
	srv, _, _ := setupAGYTestServer(t)
	req := httptest.NewRequest(http.MethodPost, testOrigin+"/api/agy/switch", strings.NewReader(`{"slot":"beta"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://evil.example.com")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin status=%d want 403", rec.Code)
	}
}

func TestAGYRefreshSingleSlot(t *testing.T) {
	srv, _, cachePath := setupAGYTestServer(t)
	rec := doAGYJSON(t, srv, http.MethodPost, "/api/agy/usage/refresh", `{"slot":"beta"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh status=%d body=%s", rec.Code, rec.Body.String())
	}
	raw, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	var cache struct {
		Slots []struct {
			Slot string `json:"slot"`
		} `json:"slots"`
	}
	if err := json.Unmarshal(raw, &cache); err != nil {
		t.Fatal(err)
	}
	if len(cache.Slots) != 1 || cache.Slots[0].Slot != "beta" {
		t.Fatalf("single-slot cache=%+v", cache.Slots)
	}
}

func TestSuperControlEndpointsRemoved(t *testing.T) {
	srv, _, _ := setupAGYTestServer(t)
	if rec := doAGYJSON(t, srv, http.MethodGet, "/api/super/config", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("GET /api/super/config status=%d want 404", rec.Code)
	}
	if rec := doAGYJSON(t, srv, http.MethodPost, "/api/super/switch", `{"kind":"agy"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("POST /api/super/switch status=%d want 404", rec.Code)
	}
}

func TestAGYAccountsGracefulWithoutInstallOrSlots(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "fresh-home")
	superHome := filepath.Join(root, "super")
	env := map[string]string{
		"HOME":          home,
		"SUPER_AGY_BIN": filepath.Join(root, "nonexistent-agy-bin"),
	}
	cfg, err := ParseConfig([]string{"--super-home", superHome, "--auth", "none"}, func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)

	rec := doAGYJSON(t, srv, http.MethodGet, "/api/agy/accounts", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		OK         bool `json:"ok"`
		Configured bool `json:"configured"`
		Slots      []any `json:"slots"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.OK || resp.Configured || len(resp.Slots) != 0 {
		t.Fatalf("unexpected fresh-env response: %+v", resp)
	}

	// Removed --agy-usage-interval flag must fail flag parsing.
	if _, err := ParseConfig([]string{"--super-home", superHome, "--auth", "none", "--agy-usage-interval", "30m"}, func(k string) string { return env[k] }); err == nil {
		t.Fatal("expected --agy-usage-interval to be rejected after removal")
	}
}



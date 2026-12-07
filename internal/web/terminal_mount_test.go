package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"herdr-super/internal/terminal"
)

func newFormAuthTerminalServer(t *testing.T, withTerminal bool) (*Server, *bytes.Buffer, string) {
	t.Helper()
	tmp := t.TempDir()
	superHome := filepath.Join(tmp, "super")
	credFile := filepath.Join(tmp, "creds")
	keyFile := filepath.Join(tmp, "session.key")
	if err := os.WriteFile(credFile, []byte("alice:secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	args := []string{
		"--super-home", superHome,
		"--auth", "form",
		"--credential-file", credFile,
		"--session-key-file", keyFile,
	}
	if withTerminal {
		args = append(args, "--terminal", "--cwd", tmp)
	}
	cfg, err := ParseConfig(args, func(string) string { return "" })
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	srv, err := NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	logBuf := &bytes.Buffer{}
	if withTerminal {
		// Stand-in ttyd upstream that returns raw HTML and handles /terminal/ws.
		fakeTtyd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/terminal/token" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"token":""}`))
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<!doctype html><html><head><title>ttyd</title></head><body>terminal:" + r.URL.Path + "</body></html>"))
		}))
		t.Cleanup(fakeTtyd.Close)

		target, _ := url.Parse(fakeTtyd.URL)
		proxy := httputil.NewSingleHostReverseProxy(target)
		director := proxy.Director
		proxy.Director = func(req *http.Request) {
			director(req)
			req.Header.Set("Accept-Encoding", "identity")
			req.Header.Del("If-None-Match")
			req.Header.Del("If-Modified-Since")
		}
		proxy.ModifyResponse = terminal.InjectMobileAssets

		upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isWebSocket(r) {
				w.WriteHeader(http.StatusSwitchingProtocols)
				return
			}
			proxy.ServeHTTP(w, r)
		})
		tCfg := cfg.TerminalConfig()
		tCfg.Stderr = logBuf
		srv.SetTerminalHandler(terminal.NewHandler(upstream, tCfg))
	}
	return srv, logBuf, tmp
}

func TestUnifiedBoardAndTerminalMount(t *testing.T) {
	srv, logBuf, workDir := newFormAuthTerminalServer(t, true)
	sessionCookie := &http.Cookie{Name: sessionCookieName, Value: srv.auth.token()}

	// 1. Public assets served WITHOUT auth:
	//    - Super manifest & icons (including /apple-touch-icon.png)
	//    - Terminal manifest & icons (/_herdr/manifest.webmanifest, /_herdr/icon-*.png)
	//    - /_herdr/fonts/jbmono-2.304/*.woff2
	for _, pub := range []struct {
		path   string
		wantCT string
		sub    string
		noGzip bool
	}{
		{"/manifest.webmanifest", "application/manifest+json", `"start_url":"/"`, false},
		{"/_herdr/manifest.webmanifest", "application/manifest+json", `"start_url":"/terminal/"`, false},
		{"/icon-180.png", "image/png", "\x89PNG", false},
		{"/apple-touch-icon.png", "image/png", "\x89PNG", false},
		{"/_herdr/icon-180.png", "image/png", "\x89PNG", false},
		{"/_herdr/icon-512.png", "image/png", "\x89PNG", false},
		{"/_herdr/fonts/jbmono-2.304/JetBrainsMono-Regular.woff2", "font/woff2", "wOF2", true},
		{"/_herdr/fonts/jbmono-2.304/JetBrainsMono-Bold.woff2", "font/woff2", "wOF2", true},
		{"/_herdr/fonts/jbmono-2.304/JetBrainsMono-Italic.woff2", "font/woff2", "wOF2", true},
		{"/_herdr/fonts/jbmono-2.304/JetBrainsMono-BoldItalic.woff2", "font/woff2", "wOF2", true},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, testOrigin+pub.path, nil)
		if pub.noGzip {
			req.Header.Set("Accept-Encoding", "gzip")
		}
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), pub.wantCT) || !strings.Contains(rec.Body.String(), pub.sub) {
			t.Fatalf("public GET %s status=%d ct=%q bodyPrefix=%q", pub.path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()[:min(32, rec.Body.Len())])
		}
		if pub.noGzip && rec.Header().Get("Content-Encoding") != "" {
			t.Fatalf("public GET %s unexpectedly gzipped woff2", pub.path)
		}
	}

	// Verify /apple-touch-icon.png belongs to Super (not overridden by terminal's >_ icon).
	superIconRec := httptest.NewRecorder()
	srv.ServeHTTP(superIconRec, httptest.NewRequest(http.MethodGet, testOrigin+"/icon-180.png", nil))
	appleIconRec := httptest.NewRecorder()
	srv.ServeHTTP(appleIconRec, httptest.NewRequest(http.MethodGet, testOrigin+"/apple-touch-icon.png", nil))
	termIconRec := httptest.NewRecorder()
	srv.ServeHTTP(termIconRec, httptest.NewRequest(http.MethodGet, testOrigin+"/_herdr/icon-180.png", nil))
	if !bytes.Equal(appleIconRec.Body.Bytes(), superIconRec.Body.Bytes()) {
		t.Fatal("/apple-touch-icon.png did not match Super icon")
	}
	if bytes.Equal(appleIconRec.Body.Bytes(), termIconRec.Body.Bytes()) {
		t.Fatal("/apple-touch-icon.png unexpectedly matched terminal icon")
	}

	// 2. Unauthenticated requests:
	//    - / redirects to /login
	//    - /terminal and /terminal/?geometry=1 redirect to /login?next=...
	//    - /api/*, /_herdr/* (assets & helpers), and WebSocket return 401
	rootUnauth := httptest.NewRecorder()
	srv.ServeHTTP(rootUnauth, httptest.NewRequest(http.MethodGet, testOrigin+"/", nil))
	if rootUnauth.Code != http.StatusSeeOther || rootUnauth.Header().Get("Location") != "/login" {
		t.Fatalf("unauth / status=%d loc=%q", rootUnauth.Code, rootUnauth.Header().Get("Location"))
	}

	termUnauth := httptest.NewRecorder()
	srv.ServeHTTP(termUnauth, httptest.NewRequest(http.MethodGet, testOrigin+"/terminal/?geometry=1", nil))
	wantNext := "/login?next=" + url.QueryEscape("/terminal/?geometry=1")
	if termUnauth.Code != http.StatusSeeOther || termUnauth.Header().Get("Location") != wantNext {
		t.Fatalf("unauth /terminal/?geometry=1 status=%d loc=%q, want 303 %q", termUnauth.Code, termUnauth.Header().Get("Location"), wantNext)
	}

	for _, unauthPath := range []string{
		"/api/config",
		"/_herdr/mobile.js",
		"/_herdr/mobile.css",
		"/_herdr/files.js",
		"/_herdr/super-entry.js",
		"/_herdr/cwd",
		"/_herdr/files",
		"/_herdr/download",
		"/_herdr/file",
		"/_herdr/geometry",
		"/_herdr/client-event",
	} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, testOrigin+unauthPath, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauth %s status=%d, want 401", unauthPath, rec.Code)
		}
	}

	wsUnauth := httptest.NewRequest(http.MethodGet, testOrigin+"/terminal/ws", nil)
	wsUnauth.Header.Set("Connection", "Upgrade")
	wsUnauth.Header.Set("Upgrade", "websocket")
	wsUnauth.Header.Set("Origin", testOrigin)
	wsUnauthRec := httptest.NewRecorder()
	srv.ServeHTTP(wsUnauthRec, wsUnauth)
	if wsUnauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth WS status=%d, want 401", wsUnauthRec.Code)
	}

	// 3. Authenticated unified / + /api/config + /terminal + /terminal/ + /_herdr/*:
	cfgReq := httptest.NewRequest(http.MethodGet, testOrigin+"/api/config", nil)
	cfgReq.AddCookie(sessionCookie)
	cfgRec := httptest.NewRecorder()
	srv.ServeHTTP(cfgRec, cfgReq)
	var pub PublicConfig
	if cfgRec.Code != http.StatusOK || json.Unmarshal(cfgRec.Body.Bytes(), &pub) != nil || pub.TerminalURL != "/terminal" {
		t.Fatalf("GET /api/config status=%d pub=%+v, want terminal_url=/terminal", cfgRec.Code, pub)
	}

	// /terminal redirects 302 to /terminal/ preserving query string.
	redirReq := httptest.NewRequest(http.MethodGet, testOrigin+"/terminal?geometry=1", nil)
	redirReq.AddCookie(sessionCookie)
	redirRec := httptest.NewRecorder()
	srv.ServeHTTP(redirRec, redirReq)
	if redirRec.Code != http.StatusFound || redirRec.Header().Get("Location") != "/terminal/?geometry=1" {
		t.Fatalf("GET /terminal?geometry=1 status=%d loc=%q", redirRec.Code, redirRec.Header().Get("Location"))
	}

	// /terminal/ proxies ttyd HTML with mobile + PWA + font + super-entry injection.
	termReq := httptest.NewRequest(http.MethodGet, testOrigin+"/terminal/", nil)
	termReq.AddCookie(sessionCookie)
	termRec := httptest.NewRecorder()
	srv.ServeHTTP(termRec, termReq)
	if termRec.Code != http.StatusOK {
		t.Fatalf("GET /terminal/ status=%d", termRec.Code)
	}
	termHTML := termRec.Body.String()
	for _, want := range []string{
		"terminal:/terminal/",
		"data-herdr-tty-mobile",
		terminal.ManifestPath,
		terminal.FontRegularPath,
		terminal.MobileCSSPath,
		terminal.MobileJavaScriptPath,
		terminal.FilesJavaScriptPath,
		terminal.SuperEntryJSPath,
	} {
		if !strings.Contains(termHTML, want) {
			t.Fatalf("GET /terminal/ HTML missing %q", want)
		}
	}

	// /_herdr/* assets served cleanly when authenticated.
	for _, assetPath := range []string{
		terminal.MobileJavaScriptPath,
		terminal.MobileCSSPath,
		terminal.FilesJavaScriptPath,
		terminal.GeometryJavaScriptPath,
		terminal.SuperEntryJSPath,
	} {
		req := httptest.NewRequest(http.MethodGet, testOrigin+assetPath, nil)
		req.AddCookie(sessionCookie)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d, want 200", assetPath, rec.Code)
		}
	}

	// /_herdr/files and /_herdr/client-event helpers work when authenticated.
	filesReq := httptest.NewRequest(http.MethodGet, testOrigin+"/_herdr/files?path="+url.QueryEscape(workDir), nil)
	filesReq.AddCookie(sessionCookie)
	filesRec := httptest.NewRecorder()
	srv.ServeHTTP(filesRec, filesReq)
	if filesRec.Code != http.StatusOK || !strings.Contains(filesRec.Body.String(), `"directory":true`) {
		t.Fatalf("GET /_herdr/files status=%d body=%s", filesRec.Code, filesRec.Body.String())
	}

	evReq := httptest.NewRequest(http.MethodPost, testOrigin+terminal.ClientEventPath, strings.NewReader(`{"event":"terminal-reload","detail":"button"}`))
	evReq.Header.Set("Origin", testOrigin)
	evReq.AddCookie(sessionCookie)
	evRec := httptest.NewRecorder()
	srv.ServeHTTP(evRec, evReq)
	if evRec.Code != http.StatusNoContent || !strings.Contains(logBuf.String(), `client-event {"event":"terminal-reload","detail":"button"}`) {
		t.Fatalf("POST /_herdr/client-event status=%d log=%q", evRec.Code, logBuf.String())
	}

	// 4. WebSocket origin guard: missing Origin or cross-origin -> 403; same-origin -> 101.
	for _, tc := range []struct {
		name   string
		origin string
		want   int
	}{
		{"missing origin", "", http.StatusForbidden},
		{"cross origin", "http://evil.test", http.StatusForbidden},
		{"same origin", testOrigin, http.StatusSwitchingProtocols},
	} {
		req := httptest.NewRequest(http.MethodGet, testOrigin+"/terminal/ws", nil)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		req.AddCookie(sessionCookie)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("WS %s status=%d, want %d", tc.name, rec.Code, tc.want)
		}
	}
}

func TestLegacyCookieAndLoginAliasesAndSafeNext(t *testing.T) {
	srv, _, _ := newFormAuthTerminalServer(t, true)

	// Legacy herdr_tty_session cookie signed with the same session key is accepted seamlessly.
	legacyCookie := &http.Cookie{Name: legacyTerminalCookieName, Value: srv.auth.token()}
	for _, p := range []string{"/", "/api/config", "/terminal/", "/_herdr/mobile.js"} {
		req := httptest.NewRequest(http.MethodGet, testOrigin+p, nil)
		req.AddCookie(legacyCookie)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("legacy herdr_tty_session cookie on %s: status=%d, want 200", p, rec.Code)
		}
	}

	// Invalid legacy cookie is rejected.
	badLegacy := &http.Cookie{Name: legacyTerminalCookieName, Value: "9999999999.invalid"}
	badRec := httptest.NewRecorder()
	badReq := httptest.NewRequest(http.MethodGet, testOrigin+"/api/config", nil)
	badReq.AddCookie(badLegacy)
	srv.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("invalid legacy cookie status=%d, want 401", badRec.Code)
	}

	// Both /login and /_herdr/login render the login form with safe ?next= hidden input,
	// and POST redirects to safe relative next (or falls back to / for unsafe next).
	for _, loginEndpoint := range []string{"/login", "/_herdr/login"} {
		getRec := httptest.NewRecorder()
		srv.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, testOrigin+loginEndpoint+"?next=%2Fterminal%2F", nil))
		if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), `<input type="hidden" name="next" value="/terminal/">`) {
			t.Fatalf("GET %s?next=/terminal/ status=%d missing hidden next input", loginEndpoint, getRec.Code)
		}

		// Valid safe next -> redirects to /terminal/.
		form := url.Values{"username": {"alice"}, "password": {"secret"}, "next": {"/terminal/"}}.Encode()
		postReq := httptest.NewRequest(http.MethodPost, testOrigin+loginEndpoint, strings.NewReader(form))
		postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		postReq.Header.Set("Origin", testOrigin)
		postRec := httptest.NewRecorder()
		srv.ServeHTTP(postRec, postReq)
		if postRec.Code != http.StatusSeeOther || postRec.Header().Get("Location") != "/terminal/" {
			t.Fatalf("POST %s status=%d loc=%q, want 303 /terminal/", loginEndpoint, postRec.Code, postRec.Header().Get("Location"))
		}

		// Unsafe next targets fall back to /.
		for _, unsafeNext := range []string{"//evil.test/pwn", "https://evil.test/", `/\evil.test`, "javascript:alert(1)", "/ok\r\nX-Injected: 1"} {
			uForm := url.Values{"username": {"alice"}, "password": {"secret"}, "next": {unsafeNext}}.Encode()
			uReq := httptest.NewRequest(http.MethodPost, testOrigin+loginEndpoint, strings.NewReader(uForm))
			uReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			uReq.Header.Set("Origin", testOrigin)
			uRec := httptest.NewRecorder()
			srv.ServeHTTP(uRec, uReq)
			if uRec.Code != http.StatusSeeOther || uRec.Header().Get("Location") != "/" {
				t.Fatalf("POST %s unsafe next=%q status=%d loc=%q, want 303 /", loginEndpoint, unsafeNext, uRec.Code, uRec.Header().Get("Location"))
			}
		}
	}

	// Both /logout and /_herdr/logout clear BOTH super_web_session and herdr_tty_session.
	for _, logoutEndpoint := range []string{"/logout", "/_herdr/logout"} {
		req := httptest.NewRequest(http.MethodPost, testOrigin+logoutEndpoint, nil)
		req.Header.Set("Origin", testOrigin)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
			t.Fatalf("POST %s status=%d loc=%q", logoutEndpoint, rec.Code, rec.Header().Get("Location"))
		}
		cleared := map[string]int{}
		for _, c := range rec.Result().Cookies() {
			cleared[c.Name] = c.MaxAge
		}
		if cleared[sessionCookieName] != -1 || cleared[legacyTerminalCookieName] != -1 {
			t.Fatalf("POST %s cleared=%v", logoutEndpoint, cleared)
		}
	}
}

func TestLocalModeStillChecksWebSocketOrigin(t *testing.T) {
	superHome := filepath.Join(t.TempDir(), "super")
	cfg, err := ParseConfig([]string{"--super-home", superHome, "--auth", "local", "--terminal"}, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv.SetTerminalHandler(terminal.NewHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusSwitchingProtocols)
	}), cfg.TerminalConfig()))

	badWS := httptest.NewRequest(http.MethodGet, testOrigin+"/terminal/ws", nil)
	badWS.RemoteAddr = "127.0.0.1:54321"
	badWS.Header.Set("Connection", "Upgrade")
	badWS.Header.Set("Upgrade", "websocket")
	badWS.Header.Set("Origin", "http://evil.test")
	badRec := httptest.NewRecorder()
	srv.ServeHTTP(badRec, badWS)
	if badRec.Code != http.StatusForbidden {
		t.Fatalf("local mode cross-origin WS status=%d, want 403", badRec.Code)
	}

	okWS := httptest.NewRequest(http.MethodGet, testOrigin+"/terminal/ws", nil)
	okWS.RemoteAddr = "127.0.0.1:54321"
	okWS.Header.Set("Connection", "Upgrade")
	okWS.Header.Set("Upgrade", "websocket")
	okWS.Header.Set("Origin", testOrigin)
	okRec := httptest.NewRecorder()
	srv.ServeHTTP(okRec, okWS)
	if okRec.Code != http.StatusSwitchingProtocols {
		t.Fatalf("local mode same-origin WS status=%d, want 101", okRec.Code)
	}
}

func TestTerminalDisabledReturns404(t *testing.T) {
	srv, _, _ := newFormAuthTerminalServer(t, false)
	cookie := &http.Cookie{Name: sessionCookieName, Value: srv.auth.token()}

	for _, p := range []string{
		"/terminal",
		"/terminal/",
		"/terminal/ws",
		"/_herdr/mobile.js",
		"/_herdr/mobile.css",
		"/_herdr/files.js",
		"/_herdr/super-entry.js",
		"/_herdr/cwd",
		"/_herdr/files",
		"/_herdr/download",
		"/_herdr/file",
		"/_herdr/geometry",
		"/_herdr/client-event",
		"/_herdr/manifest.webmanifest",
		"/_herdr/icon-180.png",
		"/_herdr/icon-512.png",
	} {
		req := httptest.NewRequest(http.MethodGet, testOrigin+p, nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("terminal disabled GET %s status=%d, want 404", p, rec.Code)
		}
	}

	// Board / and /api/config still work normally with empty terminal_url.
	cfgReq := httptest.NewRequest(http.MethodGet, testOrigin+"/api/config", nil)
	cfgReq.AddCookie(cookie)
	cfgRec := httptest.NewRecorder()
	srv.ServeHTTP(cfgRec, cfgReq)
	var pub PublicConfig
	if cfgRec.Code != http.StatusOK || json.Unmarshal(cfgRec.Body.Bytes(), &pub) != nil || pub.TerminalURL != "" {
		t.Fatalf("terminal disabled /api/config status=%d pub=%+v", cfgRec.Code, pub)
	}
}

func TestTerminalConfigGuardAndSuperJSONPrecedence(t *testing.T) {
	tmp := t.TempDir()
	superHome := filepath.Join(tmp, "super")
	if err := os.MkdirAll(superHome, 0o700); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(tmp, "session.key")
	cwdJSON := filepath.Join(tmp, "json-cwd")
	superJSON := `{
		"herdr_bin": "/opt/bin/herdr-json",
		"herdr_session": "json-session",
		"web": {
			"listen": "127.0.0.1:8111",
			"auth": "form",
			"session_key_file": "` + keyFile + `",
			"terminal": {
				"enabled": true,
				"cwd": "` + cwdJSON + `",
				"ttyd": "/opt/bin/ttyd-json",
				"max_clients": 5,
				"font_family": "Menlo, monospace",
				"font_size": 15,
				"font_weight": "400",
				"font_weight_bold": "bold",
				"herdr_args": ["--handoff"]
			}
		}
	}`
	if err := os.WriteFile(filepath.Join(superHome, "super.json"), []byte(superJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. HERDR_ENV guard refuses startup when terminal is enabled.
	_, err := ParseConfig([]string{"--super-home", superHome}, func(k string) string {
		switch k {
		case "HERDR_ENV":
			return "1"
		case "HERDR_TTY_USERNAME":
			return "alice"
		case "HERDR_TTY_PASSWORD":
			return "secret"
		default:
			return ""
		}
	})
	if err == nil || !strings.Contains(err.Error(), "HERDR_ENV") {
		t.Fatalf("expected HERDR_ENV error when terminal enabled, got %v", err)
	}

	// 2. HERDR_ENV does NOT block startup when terminal is disabled.
	if _, err := ParseConfig([]string{"--super-home", superHome, "--terminal=false", "--auth", "none"}, func(k string) string {
		if k == "HERDR_ENV" {
			return "1"
		}
		return ""
	}); err != nil {
		t.Fatalf("unexpected error with HERDR_ENV when terminal disabled: %v", err)
	}

	// 3. super.json web.terminal + HERDR_TTY_USERNAME/PASSWORD fallback + precedence (CLI > env > super.json).
	envMap := map[string]string{
		"SUPER_HOME":         superHome,
		"HERDR_TTY_USERNAME": "legacy-user",
		"HERDR_TTY_PASSWORD": "legacy-pass",
		"TTYD_BIN":           "/env/bin/ttyd",
		"HERDR_SESSION":      "env-session",
	}
	cfg, err := ParseConfig(
		[]string{"--session", "cli-session", "--max-clients", "7", "--", "--extra"},
		func(k string) string { return envMap[k] },
	)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if !cfg.TerminalEnabled {
		t.Fatal("expected TerminalEnabled=true from super.json")
	}
	if cfg.Listen != "127.0.0.1:8111" || cfg.AuthMode != "form" || cfg.Username != "legacy-user" || cfg.Password != "legacy-pass" {
		t.Fatalf("unexpected web auth/listen config: %+v", cfg)
	}
	if cfg.Ttyd != "/env/bin/ttyd" || cfg.Herdr != "/opt/bin/herdr-json" || cfg.HerdrSession != "cli-session" {
		t.Fatalf("precedence mismatch: ttyd=%q herdr=%q session=%q", cfg.Ttyd, cfg.Herdr, cfg.HerdrSession)
	}
	if cfg.CWD != cwdJSON || cfg.MaxClients != 7 || cfg.FontSize != 15 || cfg.FontWeight != "400" || cfg.FontWeightBold != "bold" {
		t.Fatalf("unexpected terminal config: %+v", cfg)
	}
	if !reflect.DeepEqual(cfg.HerdrArgs, []string{"--extra"}) {
		t.Fatalf("HerdrArgs=%#v, want [--extra]", cfg.HerdrArgs)
	}
	if cfg.TerminalURL != "/terminal" {
		t.Fatalf("TerminalURL=%q, want /terminal", cfg.TerminalURL)
	}

	// 4. --auth local with --terminal rejects non-loopback --listen.
	if _, err := ParseConfig([]string{
		"--super-home", filepath.Join(tmp, "empty-super"),
		"--terminal",
		"--auth", "local",
		"--listen", "0.0.0.0:7682",
	}, func(string) string { return "" }); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("expected loopback error for --auth local --terminal on 0.0.0.0, got %v", err)
	}
}

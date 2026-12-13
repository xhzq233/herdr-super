package web

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestServerBasePathRootAndSubpath(t *testing.T) {
	for _, tc := range []struct {
		name           string
		basePathFlag   string
		wantBasePath   string
		wantAPIBase    string
		wantStartURL   string
		wantPagePath    string
		wantFontRegular string
		wantCSSPath     string
		wantJSPath      string
		wantManifest    string
		wantIcon        string
		wantConfigPath  string
	}{
		{
			name:            "root",
			basePathFlag:    "/",
			wantBasePath:    "/",
			wantAPIBase:     "/api",
			wantStartURL:    "/",
			wantPagePath:    "/",
			wantFontRegular: "/assets/fonts/JetBrainsMono-Regular.woff2",
			wantCSSPath:     "/assets/super.css",
			wantJSPath:      "/assets/super.js",
			wantManifest:    "/manifest.webmanifest",
			wantIcon:        "/icon-180.png",
			wantConfigPath:  "/api/config",
		},
		{
			name:            "subpath without trailing slash",
			basePathFlag:    "/_super",
			wantBasePath:    "/_super",
			wantAPIBase:     "/_super/api",
			wantStartURL:    "/_super/",
			wantPagePath:    "/_super/",
			wantFontRegular: "/_super/assets/fonts/JetBrainsMono-Regular.woff2",
			wantCSSPath:     "/_super/assets/super.css",
			wantJSPath:      "/_super/assets/super.js",
			wantManifest:    "/_super/manifest.webmanifest",
			wantIcon:        "/_super/icon-180.png",
			wantConfigPath:  "/_super/api/config",
		},
		{
			name:            "subpath with trailing slash",
			basePathFlag:    "/_super/",
			wantBasePath:    "/_super",
			wantAPIBase:     "/_super/api",
			wantStartURL:    "/_super/",
			wantPagePath:    "/_super/",
			wantFontRegular: "/_super/assets/fonts/JetBrainsMono-Regular.woff2",
			wantCSSPath:     "/_super/assets/super.css",
			wantJSPath:      "/_super/assets/super.js",
			wantManifest:    "/_super/manifest.webmanifest",
			wantIcon:        "/_super/icon-180.png",
			wantConfigPath:  "/_super/api/config",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			superHome := filepath.Join(t.TempDir(), "super")
			cfg, err := ParseConfig([]string{
				"--super-home", superHome,
				"--base-path", tc.basePathFlag,
				"--auth", "none",
			}, func(string) string { return "" })
			if err != nil {
				t.Fatalf("ParseConfig: %v", err)
			}
			srv, err := NewServer(cfg)
			if err != nil {
				t.Fatalf("NewServer: %v", err)
			}

			// Subpath without trailing slash redirects 301 -> <prefix>/.
			if tc.wantBasePath != "/" {
				rec := httptest.NewRecorder()
				srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, testOrigin+tc.wantBasePath, nil))
				if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != tc.wantPagePath {
					t.Fatalf("GET %s status=%d loc=%q, want 301 %q", tc.wantBasePath, rec.Code, rec.Header().Get("Location"), tc.wantPagePath)
				}
			}

			// HTML page replaces all template placeholders cleanly.
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, testOrigin+tc.wantPagePath, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s status=%d", tc.wantPagePath, rec.Code)
			}
			html := rec.Body.String()
			for _, placeholder := range []string{"__BASE_PATH__", "__FONT_REGULAR__", "__ASSET_CSS__", "__ASSET_JS__", "__MANIFEST__", "__ICON__", "__SUPER_CONFIG_JSON__", "__TITLE__"} {
				if strings.Contains(html, placeholder) {
					t.Fatalf("unreplaced placeholder %s in HTML", placeholder)
				}
			}
			for _, want := range []string{
				`<link rel="preload" as="font" type="font/woff2" href="` + tc.wantFontRegular + `" crossorigin>`,
				`href="` + tc.wantCSSPath + `?v=` + superCSSAsset.hashToken + `"`,
				`src="` + tc.wantJSPath + `?v=` + superJSAsset.hashToken + `"`,
				`href="` + tc.wantManifest + `"`,
				`href="` + tc.wantIcon + `"`,
				`"api_base":"` + tc.wantAPIBase + `"`,
			} {
				if !strings.Contains(html, want) {
					t.Fatalf("HTML missing %q", want)
				}
			}

			// CSS & JS bundles served cleanly (bare URL uses no-cache, versioned URL uses immutable cache).
			for _, asset := range []struct {
				path      string
				hashToken string
				ct        string
			}{
				{tc.wantCSSPath, superCSSAsset.hashToken, "text/css"},
				{tc.wantJSPath, superJSAsset.hashToken, "text/javascript"},
			} {
				r := httptest.NewRecorder()
				srv.ServeHTTP(r, httptest.NewRequest(http.MethodGet, testOrigin+asset.path, nil))
				if r.Code != http.StatusOK || !strings.HasPrefix(r.Header().Get("Content-Type"), asset.ct) {
					t.Fatalf("GET %s status=%d ct=%q", asset.path, r.Code, r.Header().Get("Content-Type"))
				}
				if cc := r.Header().Get("Cache-Control"); cc != "no-cache" {
					t.Fatalf("GET %s Cache-Control=%q, want no-cache", asset.path, cc)
				}

				vr := httptest.NewRecorder()
				srv.ServeHTTP(vr, httptest.NewRequest(http.MethodGet, testOrigin+asset.path+"?v="+asset.hashToken, nil))
				if vr.Code != http.StatusOK || !strings.HasPrefix(vr.Header().Get("Content-Type"), asset.ct) {
					t.Fatalf("GET %s?v=%s status=%d ct=%q", asset.path, asset.hashToken, vr.Code, vr.Header().Get("Content-Type"))
				}
				if cc := vr.Header().Get("Cache-Control"); cc != immutableAssetCacheControl {
					t.Fatalf("GET %s?v=%s Cache-Control=%q, want %q", asset.path, asset.hashToken, cc, immutableAssetCacheControl)
				}
			}

			// Manifest has dynamic start_url and icon URLs.
			mRec := httptest.NewRecorder()
			srv.ServeHTTP(mRec, httptest.NewRequest(http.MethodGet, testOrigin+tc.wantManifest, nil))
			if mRec.Code != http.StatusOK || !strings.Contains(mRec.Header().Get("Content-Type"), "application/manifest+json") {
				t.Fatalf("manifest status=%d ct=%q", mRec.Code, mRec.Header().Get("Content-Type"))
			}
			var manifest map[string]any
			if err := json.Unmarshal(mRec.Body.Bytes(), &manifest); err != nil {
				t.Fatal(err)
			}
			if manifest["start_url"] != tc.wantStartURL {
				t.Fatalf("manifest start_url=%v, want %q", manifest["start_url"], tc.wantStartURL)
			}

			// Generated icon PNG is valid PNG bytes.
			iRec := httptest.NewRecorder()
			srv.ServeHTTP(iRec, httptest.NewRequest(http.MethodGet, testOrigin+tc.wantIcon, nil))
			if iRec.Code != http.StatusOK || iRec.Header().Get("Content-Type") != "image/png" || !bytes.HasPrefix(iRec.Body.Bytes(), []byte("\x89PNG\r\n\x1a\n")) {
				t.Fatalf("icon status=%d ct=%q len=%d", iRec.Code, iRec.Header().Get("Content-Type"), iRec.Body.Len())
			}

			// GET <prefix>/api/config returns accurate JSON contract.
			cRec := httptest.NewRecorder()
			srv.ServeHTTP(cRec, httptest.NewRequest(http.MethodGet, testOrigin+tc.wantConfigPath, nil))
			if cRec.Code != http.StatusOK {
				t.Fatalf("GET %s status=%d", tc.wantConfigPath, cRec.Code)
			}
			var pub PublicConfig
			if err := json.Unmarshal(cRec.Body.Bytes(), &pub); err != nil {
				t.Fatal(err)
			}
			if pub.BasePath != tc.wantBasePath || pub.APIBase != tc.wantAPIBase || pub.AuthMode != "none" || pub.Title != "Herdr Super" {
				t.Fatalf("unexpected /api/config: %+v", pub)
			}

			// Compat /_herdr/super/config alias also works by default.
			compatRec := httptest.NewRecorder()
			srv.ServeHTTP(compatRec, httptest.NewRequest(http.MethodGet, testOrigin+"/_herdr/super/config", nil))
			if compatRec.Code != http.StatusOK {
				t.Fatalf("compat /_herdr/super/config status=%d", compatRec.Code)
			}
		})
	}
}

func TestServerCompatHerdrRoutesToggle(t *testing.T) {
	superHome := filepath.Join(t.TempDir(), "super")
	cfg, err := ParseConfig([]string{
		"--super-home", superHome,
		"--auth", "none",
		"--compat-herdr-routes=false",
	}, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, testOrigin+"/_herdr/super/threads", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("compat disabled: /_herdr/super/threads status=%d, want 404", rec.Code)
	}
	apiRec := httptest.NewRecorder()
	srv.ServeHTTP(apiRec, httptest.NewRequest(http.MethodGet, testOrigin+"/api/threads", nil))
	if apiRec.Code != http.StatusOK {
		t.Fatalf("primary /api/threads status=%d, want 200", apiRec.Code)
	}
}

func TestServerAuthModesLocalFormAndNone(t *testing.T) {
	t.Run("local allows loopback and rejects remote with 403", func(t *testing.T) {
		superHome := filepath.Join(t.TempDir(), "super")
		cfg, err := ParseConfig([]string{"--super-home", superHome, "--auth", "local"}, func(string) string { return "" })
		if err != nil {
			t.Fatal(err)
		}
		srv, err := NewServer(cfg)
		if err != nil {
			t.Fatal(err)
		}
		for _, addr := range []string{"127.0.0.1:45678", "[::1]:45678"} {
			req := httptest.NewRequest(http.MethodGet, testOrigin+"/api/config", nil)
			req.RemoteAddr = addr
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("loopback %s status=%d, want 200", addr, rec.Code)
			}
		}
		for _, addr := range []string{"198.51.100.25:45678", "[2001:db8::1]:45678"} {
			req := httptest.NewRequest(http.MethodGet, testOrigin+"/", nil)
			req.RemoteAddr = addr
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("non-loopback %s status=%d, want 403", addr, rec.Code)
			}
		}
	})

	t.Run("none allows any remote address without login", func(t *testing.T) {
		superHome := filepath.Join(t.TempDir(), "super")
		cfg, err := ParseConfig([]string{"--super-home", superHome, "--auth", "none"}, func(string) string { return "" })
		if err != nil {
			t.Fatal(err)
		}
		srv, err := NewServer(cfg)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, testOrigin+"/api/config", nil)
		req.RemoteAddr = "198.51.100.25:45678"
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("--auth none status=%d, want 200", rec.Code)
		}
	})

	t.Run("form auth supports plaintext, sha256, pbkdf2-sha256, base-path redirects, and logout", func(t *testing.T) {
		tmp := t.TempDir()
		superHome := filepath.Join(tmp, "super")
		credFile := filepath.Join(tmp, "creds")
		keyFile := filepath.Join(tmp, "session.key")

		shaSum := sha256.Sum256([]byte("sha-pass"))
		salt := []byte("0123456789abcdef")
		dk := pbkdf2HMACSHA256([]byte("pbkdf2-pass"), salt, 1000, 32)
		credsContent := strings.Join([]string{
			"# comment line",
			"alice:plain:with:colon",
			"bob:sha256$" + hex.EncodeToString(shaSum[:]),
			"carol:pbkdf2-sha256$1000$" + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(dk),
		}, "\n") + "\n"
		if err := os.WriteFile(credFile, []byte(credsContent), 0o600); err != nil {
			t.Fatal(err)
		}

		cfg, err := ParseConfig([]string{
			"--super-home", superHome,
			"--base-path", "/_super",
			"--auth", "form",
			"--credential-file", credFile,
			"--session-key-file", keyFile,
		}, func(string) string { return "" })
		if err != nil {
			t.Fatal(err)
		}
		srv, err := NewServer(cfg)
		if err != nil {
			t.Fatal(err)
		}

		// Session key file persisted with 32 bytes.
		keyBytes, err := os.ReadFile(keyFile)
		if err != nil || len(keyBytes) != 32 {
			t.Fatalf("session key file err=%v len=%d", err, len(keyBytes))
		}

		// Unauthenticated HTML redirects 303 to /_super/login; API returns 401; manifest is public.
		loginPage := httptest.NewRecorder()
		srv.ServeHTTP(loginPage, httptest.NewRequest(http.MethodGet, testOrigin+"/_super/login", nil))
		if loginPage.Code != http.StatusOK || !strings.Contains(loginPage.Body.String(), `class="sv-edge" aria-hidden="true"`) {
			t.Fatal("login page is missing the fixed PWA top edge")
		}

		pageRec := httptest.NewRecorder()
		srv.ServeHTTP(pageRec, httptest.NewRequest(http.MethodGet, testOrigin+"/_super/", nil))
		if pageRec.Code != http.StatusSeeOther || pageRec.Header().Get("Location") != "/_super/login" {
			t.Fatalf("unauth HTML status=%d loc=%q", pageRec.Code, pageRec.Header().Get("Location"))
		}
		apiRec := httptest.NewRecorder()
		srv.ServeHTTP(apiRec, httptest.NewRequest(http.MethodGet, testOrigin+"/_super/api/config", nil))
		if apiRec.Code != http.StatusUnauthorized {
			t.Fatalf("unauth API status=%d, want 401", apiRec.Code)
		}
		manifestRec := httptest.NewRecorder()
		srv.ServeHTTP(manifestRec, httptest.NewRequest(http.MethodGet, testOrigin+"/_super/manifest.webmanifest", nil))
		if manifestRec.Code != http.StatusOK {
			t.Fatalf("manifest unauth status=%d, want 200", manifestRec.Code)
		}

		// Wrong password -> 401.
		badForm := url.Values{"username": {"alice"}, "password": {"wrong"}}.Encode()
		badReq := httptest.NewRequest(http.MethodPost, testOrigin+"/_super/login", strings.NewReader(badForm))
		badReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		badReq.Header.Set("Origin", testOrigin)
		badRec := httptest.NewRecorder()
		srv.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusUnauthorized {
			t.Fatalf("wrong password status=%d, want 401", badRec.Code)
		}

		// Every valid user format signs in, sets cookie, and redirects 303 -> /_super/.
		for _, cred := range []struct{ user, pass string }{
			{"alice", "plain:with:colon"},
			{"bob", "sha-pass"},
			{"carol", "pbkdf2-pass"},
		} {
			form := url.Values{"username": {cred.user}, "password": {cred.pass}}.Encode()
			loginReq := httptest.NewRequest(http.MethodPost, testOrigin+"/_super/login", strings.NewReader(form))
			loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			loginReq.Header.Set("Origin", testOrigin)
			loginRec := httptest.NewRecorder()
			srv.ServeHTTP(loginRec, loginReq)
			if loginRec.Code != http.StatusSeeOther || loginRec.Header().Get("Location") != "/_super/" {
				t.Fatalf("%s login status=%d loc=%q", cred.user, loginRec.Code, loginRec.Header().Get("Location"))
			}
			cookies := loginRec.Result().Cookies()
			if len(cookies) != 1 || cookies[0].Name != sessionCookieName || !cookies[0].HttpOnly {
				t.Fatalf("%s login cookies=%v", cred.user, cookies)
			}

			// Authenticated API call succeeds; persists across a restarted Server reading same keyFile.
			srv2, err := NewServer(cfg)
			if err != nil {
				t.Fatal(err)
			}
			okReq := httptest.NewRequest(http.MethodGet, testOrigin+"/_super/api/config", nil)
			okReq.AddCookie(cookies[0])
			okRec := httptest.NewRecorder()
			srv2.ServeHTTP(okRec, okReq)
			if okRec.Code != http.StatusOK {
				t.Fatalf("%s authed after restart status=%d", cred.user, okRec.Code)
			}
		}

		// Logout clears cookie and redirects to /_super/login.
		logoutReq := httptest.NewRequest(http.MethodPost, testOrigin+"/_super/logout", nil)
		logoutReq.Header.Set("Origin", testOrigin)
		logoutRec := httptest.NewRecorder()
		srv.ServeHTTP(logoutRec, logoutReq)
		if logoutRec.Code != http.StatusSeeOther || logoutRec.Header().Get("Location") != "/_super/login" {
			t.Fatalf("logout status=%d loc=%q", logoutRec.Code, logoutRec.Header().Get("Location"))
		}
		cs := logoutRec.Result().Cookies()
		cleared := map[string]int{}
		for _, c := range cs {
			cleared[c.Name] = c.MaxAge
		}
		if len(cs) != 2 || cleared[sessionCookieName] != -1 || cleared[legacyTerminalCookieName] != -1 {
			t.Fatalf("logout did not clear both cookies: %v", cs)
		}
	})
}

func TestServerTerminalURLConfig(t *testing.T) {
	superHome := filepath.Join(t.TempDir(), "super")

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"empty hides terminal link", []string{"--super-home", superHome, "--auth", "none"}, ""},
		{"explicit terminal url", []string{"--super-home", superHome, "--auth", "none", "--terminal-url", "/"}, "/"},
		{"custom terminal url", []string{"--super-home", superHome, "--auth", "none", "--terminal-url", "https://term.example.com/"}, "https://term.example.com/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := ParseConfig(tc.args, func(string) string { return "" })
			if err != nil {
				t.Fatal(err)
			}
			srv, err := NewServer(cfg)
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, testOrigin+"/api/config", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("/api/config status=%d", rec.Code)
			}
			var pub PublicConfig
			if err := json.Unmarshal(rec.Body.Bytes(), &pub); err != nil {
				t.Fatal(err)
			}
			if pub.TerminalURL != tc.want {
				t.Fatalf("terminal_url=%q, want %q", pub.TerminalURL, tc.want)
			}
		})
	}
}

func TestConfigLoadsSuperJSONAndPrecedence(t *testing.T) {
	tmp := t.TempDir()
	superHome := filepath.Join(tmp, "super")
	if err := os.MkdirAll(superHome, 0o700); err != nil {
		t.Fatal(err)
	}
	absExtra := filepath.Join(tmp, "shared-shots")
	superJSON := `{
		"local_machine": "dev-box",
		"herdr_session": "super",
		"board": {
			"title": "Team Super Board",
			"timezone": "UTC",
			"extra_image_roots": ["state/media", "custom/media", "` + absExtra + `"]
		}
	}`
	if err := os.WriteFile(filepath.Join(superHome, "super.json"), []byte(superJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	envMap := map[string]string{
		"SUPER_HOME":        superHome,
		"SUPER_WEB_LISTEN":  "127.0.0.1:8899",
		"SUPER_WEB_AUTH":    "none",
		"SUPER_TERMINAL_URL": "/term/",
	}
	cfg, err := ParseConfig([]string{"--listen", "127.0.0.1:9900"}, func(k string) string { return envMap[k] })
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.Listen != "127.0.0.1:9900" {
		t.Fatalf("flag should override env: listen=%q", cfg.Listen)
	}
	if cfg.AuthMode != "none" || cfg.TerminalURL != "/term/" {
		t.Fatalf("env values not applied: auth=%q terminal=%q", cfg.AuthMode, cfg.TerminalURL)
	}
	if cfg.LocalMachine != "dev-box" || cfg.Title != "Team Super Board" || cfg.Timezone != "UTC" {
		t.Fatalf("super.json fields not loaded: %+v", cfg)
	}
	wantImageRoots := []string{
		filepath.Join(superHome, "threads"),
		filepath.Join(superHome, "context"),
		filepath.Join(superHome, "state", "media"),
		filepath.Join(superHome, "custom", "media"),
		absExtra,
	}
	if !reflect.DeepEqual(cfg.AllowedImageRoots, wantImageRoots) {
		t.Fatalf("AllowedImageRoots=%v, want %v", cfg.AllowedImageRoots, wantImageRoots)
	}

	srv, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, testOrigin+"/api/config", nil))
	var pub PublicConfig
	if err := json.Unmarshal(rec.Body.Bytes(), &pub); err != nil {
		t.Fatal(err)
	}
	if pub.Title != "Team Super Board" || pub.LocalMachine != "dev-box" || pub.Timezone != "UTC" || !reflect.DeepEqual(pub.ImageRoots, wantImageRoots) {
		t.Fatalf("unexpected /api/config: %+v", pub)
	}
}

func TestUploadWorksWhenSuperReportRootsOverridden(t *testing.T) {
	tmp := t.TempDir()
	superHome := filepath.Join(tmp, "super")
	customReports := filepath.Join(tmp, "custom-reports")
	if err := os.MkdirAll(customReports, 0o700); err != nil {
		t.Fatal(err)
	}
	envMap := map[string]string{
		"SUPER_HOME":         superHome,
		"SUPER_REPORT_ROOTS": customReports,
	}
	cfg, err := ParseConfig([]string{"--auth", "none"}, func(k string) string { return envMap[k] })
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	srv, err := NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	pngData := encodeTestImage(t, "png")
	req := httptest.NewRequest(http.MethodPost, testOrigin+"/api/upload", bytes.NewReader(pngData))
	req.Header.Set("Content-Type", "image/png")
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload with custom SUPER_REPORT_ROOTS failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		OK   bool   `json:"ok"`
		Path string `json:"path"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.OK || filepath.Dir(resp.Path) != cfg.UploadDir {
		t.Fatalf("unexpected upload response: %+v", resp)
	}

	// Uploaded image is immediately previewable via /api/image.
	imgRec := httptest.NewRecorder()
	srv.ServeHTTP(imgRec, httptest.NewRequest(http.MethodGet, testOrigin+"/api/image?path="+url.QueryEscape(resp.Path), nil))
	if imgRec.Code != http.StatusOK || !bytes.Equal(imgRec.Body.Bytes(), pngData) {
		t.Fatalf("preview uploaded image status=%d len=%d", imgRec.Code, imgRec.Body.Len())
	}
}

func TestDeliverPropagatesSuperHomeAndThreadsFile(t *testing.T) {
	tmp := t.TempDir()
	outFile := filepath.Join(tmp, "env.txt")
	bin := filepath.Join(tmp, "fake-deliver")
	script := "#!/bin/sh\nprintf '%s|%s|%s|%s\\n' \"$SUPER_HOME\" \"$SUPER_THREADS_FILE\" \"$1\" \"$2\" > " + outFile + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	superHome := filepath.Join(tmp, "workspace-super")
	threadsFile := filepath.Join(superHome, "state", "threads.json")
	cfg := Config{
		SuperHome:   superHome,
		ThreadsFile: threadsFile,
		DeliverBin:  bin,
		LogWriter:   &bytes.Buffer{},
	}
	launchSuperDeliver(cfg, "t001", "m-001")
	waitFor(t, func() bool {
		b, err := os.ReadFile(outFile)
		return err == nil && len(bytes.TrimSpace(b)) > 0
	})
	got := strings.TrimSpace(string(mustReadFile(t, outFile)))
	want := superHome + "|" + threadsFile + "|t001|m-001"
	if got != want {
		t.Fatalf("panel-deliver env = %q, want %q", got, want)
	}
}

func TestConfigDeliveryIsolationAndFlags(t *testing.T) {
	tmp := t.TempDir()
	tmpSuper := filepath.Join(tmp, "e2e-super")
	nonTmpHome := "/home/alice"
	nonTmpSuper := "/home/alice/super"
	mockBin := filepath.Join(tmp, "mock-deliver")

	// UsageText documents --no-deliver and SUPER_NO_DELIVER.
	usage := UsageText()
	if !strings.Contains(usage, "--no-deliver") || !strings.Contains(usage, superNoDeliverEnv) {
		t.Fatalf("UsageText missing --no-deliver / %s", superNoDeliverEnv)
	}

	// isIsolatedTempWorkspace boundary checks.
	if !isIsolatedTempWorkspace(tmpSuper, nonTmpHome) {
		t.Fatalf("expected temp workspace under non-tmp HOME to be isolated")
	}
	if isIsolatedTempWorkspace(tmpSuper, filepath.Join(tmp, "fake-home")) {
		t.Fatalf("expected temp workspace under temp HOME NOT to be isolated")
	}
	if isIsolatedTempWorkspace(nonTmpSuper, nonTmpHome) {
		t.Fatalf("expected non-tmp workspace under non-tmp HOME NOT to be isolated")
	}
	if isIsolatedTempWorkspace("/tmp2/super", nonTmpHome) {
		t.Fatalf("expected /tmp2/super NOT to be treated as /tmp")
	}

	envWith := func(extra map[string]string) func(string) string {
		return func(k string) string {
			if v, ok := extra[k]; ok {
				return v
			}
			if k == "HOME" {
				return nonTmpHome
			}
			return ""
		}
	}

	t.Run("tmp super-home under real HOME auto-disables delivery", func(t *testing.T) {
		cfg, err := ParseConfig([]string{"--super-home", tmpSuper, "--auth", "none"}, envWith(nil))
		if err != nil {
			t.Fatalf("ParseConfig: %v", err)
		}
		if !cfg.NoDeliver || cfg.DeliverBin != "" {
			t.Fatalf("tmp workspace got NoDeliver=%v DeliverBin=%q, want true and empty", cfg.NoDeliver, cfg.DeliverBin)
		}
	})

	t.Run("tmp super-home with explicit --deliver-bin still works", func(t *testing.T) {
		cfg, err := ParseConfig([]string{"--super-home", tmpSuper, "--deliver-bin", mockBin, "--auth", "none"}, envWith(nil))
		if err != nil {
			t.Fatalf("ParseConfig: %v", err)
		}
		if cfg.NoDeliver || cfg.DeliverBin != mockBin {
			t.Fatalf("explicit --deliver-bin got NoDeliver=%v DeliverBin=%q, want false and %q", cfg.NoDeliver, cfg.DeliverBin, mockBin)
		}

		cfgEnv, err := ParseConfig([]string{"--super-home", tmpSuper, "--auth", "none"}, envWith(map[string]string{
			superDeliverBinEnv: mockBin,
		}))
		if err != nil {
			t.Fatalf("ParseConfig env: %v", err)
		}
		if cfgEnv.NoDeliver || cfgEnv.DeliverBin != mockBin {
			t.Fatalf("explicit SUPER_DELIVER_BIN got NoDeliver=%v DeliverBin=%q, want false and %q", cfgEnv.NoDeliver, cfgEnv.DeliverBin, mockBin)
		}
	})

	t.Run("SUPER_ALLOW_TMP_DELIVER=1 opts out of tmp auto-disable", func(t *testing.T) {
		cfg, err := ParseConfig([]string{"--super-home", tmpSuper, "--auth", "none"}, envWith(map[string]string{
			superAllowTmpDeliverEnv: "1",
		}))
		if err != nil {
			t.Fatalf("ParseConfig: %v", err)
		}
		if cfg.NoDeliver || cfg.DeliverBin == "" {
			t.Fatalf("SUPER_ALLOW_TMP_DELIVER=1 got NoDeliver=%v DeliverBin=%q, want false and non-empty", cfg.NoDeliver, cfg.DeliverBin)
		}
	})

	t.Run("non-tmp production workspace keeps auto-detected deliver bin by default", func(t *testing.T) {
		cfg, err := ParseConfig([]string{"--super-home", nonTmpSuper, "--auth", "none"}, envWith(nil))
		if err != nil {
			t.Fatalf("ParseConfig: %v", err)
		}
		if cfg.NoDeliver || cfg.DeliverBin == "" {
			t.Fatalf("production workspace got NoDeliver=%v DeliverBin=%q, want false and non-empty", cfg.NoDeliver, cfg.DeliverBin)
		}
	})

	t.Run("--no-deliver, SUPER_NO_DELIVER, and --deliver-bin=none/disabled disable delivery", func(t *testing.T) {
		cases := []struct {
			name string
			args []string
			env  map[string]string
		}{
			{"cli --no-deliver", []string{"--super-home", nonTmpSuper, "--no-deliver", "--auth", "none"}, nil},
			{"env SUPER_NO_DELIVER=1", []string{"--super-home", nonTmpSuper, "--auth", "none"}, map[string]string{superNoDeliverEnv: "1"}},
			{"env SUPER_NO_DELIVER=true", []string{"--super-home", nonTmpSuper, "--auth", "none"}, map[string]string{superNoDeliverEnv: "true"}},
			{"cli --deliver-bin=none", []string{"--super-home", nonTmpSuper, "--deliver-bin=none", "--auth", "none"}, nil},
			{"cli --deliver-bin=DISABLED", []string{"--super-home", nonTmpSuper, "--deliver-bin=DISABLED", "--auth", "none"}, nil},
			{"env SUPER_DELIVER_BIN=none", []string{"--super-home", nonTmpSuper, "--auth", "none"}, map[string]string{superDeliverBinEnv: "none"}},
			{"env SUPER_DELIVER_BIN=Disabled", []string{"--super-home", nonTmpSuper, "--auth", "none"}, map[string]string{superDeliverBinEnv: "Disabled"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				cfg, err := ParseConfig(tc.args, envWith(tc.env))
				if err != nil {
					t.Fatalf("ParseConfig: %v", err)
				}
				if !cfg.NoDeliver || cfg.DeliverBin != "" {
					t.Fatalf("got NoDeliver=%v DeliverBin=%q, want true and empty", cfg.NoDeliver, cfg.DeliverBin)
				}
			})
		}

		// CLI --deliver-bin overrides SUPER_DELIVER_BIN=none.
		cfgOverride, err := ParseConfig([]string{"--super-home", nonTmpSuper, "--deliver-bin", mockBin, "--auth", "none"}, envWith(map[string]string{
			superDeliverBinEnv: "none",
		}))
		if err != nil {
			t.Fatalf("ParseConfig override: %v", err)
		}
		if cfgOverride.NoDeliver || cfgOverride.DeliverBin != mockBin {
			t.Fatalf("CLI override got NoDeliver=%v DeliverBin=%q, want false and %q", cfgOverride.NoDeliver, cfgOverride.DeliverBin, mockBin)
		}

		// Invalid SUPER_NO_DELIVER returns parse error.
		if _, err := ParseConfig([]string{"--super-home", nonTmpSuper, "--auth", "none"}, envWith(map[string]string{
			superNoDeliverEnv: "not-a-bool",
		})); err == nil {
			t.Fatal("expected error for invalid SUPER_NO_DELIVER")
		}
	})

	t.Run("launchSuperDeliver never executes script when NoDeliver=true", func(t *testing.T) {
		marker := filepath.Join(tmp, "canary-ran.txt")
		canary := filepath.Join(tmp, "canary-deliver")
		if err := os.WriteFile(canary, []byte("#!/bin/sh\necho ran > "+marker+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		launchSuperDeliver(Config{
			SuperHome:   tmpSuper,
			ThreadsFile: filepath.Join(tmpSuper, "state", "threads.json"),
			NoDeliver:   true,
			DeliverBin:  canary,
			LogWriter:   &bytes.Buffer{},
		}, "t001", "m-001")
		launchSuperDeliver(Config{
			SuperHome:   tmpSuper,
			ThreadsFile: filepath.Join(tmpSuper, "state", "threads.json"),
			DeliverBin:  "none",
			LogWriter:   &bytes.Buffer{},
		}, "t001", "m-002")
		time.Sleep(150 * time.Millisecond)
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("canary deliver script was unexpectedly executed (err=%v)", err)
		}

		// Explicit Deliver callback still fires even when NoDeliver=true.
		called := make(chan string, 1)
		launchSuperDeliver(Config{
			NoDeliver: true,
			Deliver: func(tid, mid string) {
				called <- tid + "/" + mid
			},
		}, "t001", "m-003")
		select {
		case got := <-called:
			if got != "t001/m-003" {
				t.Fatalf("Deliver callback got %q, want t001/m-003", got)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Deliver callback did not run when NoDeliver=true")
		}
	})
}

func mustReadFile(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func writeTestCertificate(t *testing.T, certPath, keyPath, name string, modified time.Time) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: name},
		DNSNames:     []string{name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{certPath, keyPath} {
		if err := os.Chtimes(p, modified, modified); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCertificateReloaderAndTLSValidation(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	start := time.Now().Add(-time.Hour)
	writeTestCertificate(t, certPath, keyPath, "board.example.com", start)

	reloader, err := newCertificateReloader(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	getCert := reloader.tlsConfig().GetCertificate

	if cert, err := getCert(&tls.ClientHelloInfo{ServerName: "board.example.com"}); err != nil || cert.Leaf.Subject.CommonName != "board.example.com" {
		t.Fatalf("initial cert failed: %v", err)
	}
	for _, bad := range []string{"", "198.51.100.10", "other.example.com"} {
		if _, err := getCert(&tls.ClientHelloInfo{ServerName: bad}); err == nil {
			t.Fatalf("unexpectedly served cert for %q", bad)
		}
	}

	writeTestCertificate(t, certPath, keyPath, "renewed.example.com", start.Add(time.Minute))
	if cert, err := getCert(&tls.ClientHelloInfo{ServerName: "renewed.example.com"}); err != nil || cert.Leaf.Subject.CommonName != "renewed.example.com" {
		t.Fatalf("renewed cert not loaded: %v", err)
	}

	// Mid-write partial cert preserves last good pair.
	if err := os.WriteFile(certPath, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cert, err := getCert(&tls.ClientHelloInfo{ServerName: "renewed.example.com"}); err != nil || cert.Leaf.Subject.CommonName != "renewed.example.com" {
		t.Fatalf("broken renewal broke last good cert: %v", err)
	}

	// Paired TLS flags check.
	if _, err := ParseConfig([]string{"--tls-cert", certPath}, func(string) string { return "" }); err == nil {
		t.Fatal("expected error when --tls-cert set without --tls-key")
	}
}

func TestServerEmbeddedFontAssets(t *testing.T) {
	fonts := []string{
		"JetBrainsMono-Regular.woff2",
		"JetBrainsMono-Bold.woff2",
		"JetBrainsMono-Italic.woff2",
		"JetBrainsMono-BoldItalic.woff2",
	}

	assertFontRoute := func(t *testing.T, srv *Server, urlPath string) {
		t.Helper()

		req := httptest.NewRequest(http.MethodGet, testOrigin+urlPath, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d loc=%q, want 200", urlPath, rec.Code, rec.Header().Get("Location"))
		}
		if got := rec.Header().Get("Content-Type"); got != "font/woff2" {
			t.Fatalf("GET %s Content-Type=%q, want font/woff2", urlPath, got)
		}
		if got := rec.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
			t.Fatalf("GET %s Cache-Control=%q, want immutable 1y", urlPath, got)
		}
		if got := rec.Header().Get("Content-Encoding"); got != "" {
			t.Fatalf("GET %s Content-Encoding=%q, want empty (never double-compress woff2)", urlPath, got)
		}
		if !bytes.HasPrefix(rec.Body.Bytes(), []byte("wOF2")) {
			t.Fatalf("GET %s body does not start with wOF2 signature (len=%d)", urlPath, rec.Body.Len())
		}
		if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(rec.Body.Len()) {
			t.Fatalf("GET %s Content-Length=%q, want %d", urlPath, got, rec.Body.Len())
		}
		etag := rec.Header().Get("ETag")
		if etag == "" {
			t.Fatalf("GET %s missing ETag", urlPath)
		}

		// Conditional GET with matching ETag -> 304 Not Modified.
		condReq := httptest.NewRequest(http.MethodGet, testOrigin+urlPath, nil)
		condReq.Header.Set("If-None-Match", etag)
		condRec := httptest.NewRecorder()
		srv.ServeHTTP(condRec, condReq)
		if condRec.Code != http.StatusNotModified || condRec.Body.Len() != 0 {
			t.Fatalf("GET %s If-None-Match status=%d bodyLen=%d, want 304 empty", urlPath, condRec.Code, condRec.Body.Len())
		}

		// HEAD -> 200 with empty body.
		headRec := httptest.NewRecorder()
		srv.ServeHTTP(headRec, httptest.NewRequest(http.MethodHead, testOrigin+urlPath, nil))
		if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 || headRec.Header().Get("Content-Type") != "font/woff2" {
			t.Fatalf("HEAD %s status=%d bodyLen=%d ct=%q, want 200 empty font/woff2", urlPath, headRec.Code, headRec.Body.Len(), headRec.Header().Get("Content-Type"))
		}

		// POST -> 405 Method Not Allowed.
		postRec := httptest.NewRecorder()
		srv.ServeHTTP(postRec, httptest.NewRequest(http.MethodPost, testOrigin+urlPath, nil))
		if postRec.Code != http.StatusMethodNotAllowed || postRec.Header().Get("Allow") != "GET, HEAD" {
			t.Fatalf("POST %s status=%d allow=%q, want 405 GET, HEAD", urlPath, postRec.Code, postRec.Header().Get("Allow"))
		}
	}

	t.Run("root base path serves all 4 fonts and 404s unknown", func(t *testing.T) {
		cfg, err := ParseConfig([]string{
			"--super-home", filepath.Join(t.TempDir(), "super"),
			"--base-path", "/",
			"--auth", "none",
		}, func(string) string { return "" })
		if err != nil {
			t.Fatal(err)
		}
		srv, err := NewServer(cfg)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range fonts {
			assertFontRoute(t, srv, "/assets/fonts/"+name)
		}
		for _, missing := range []string{"/assets/fonts/DoesNotExist.woff2", "/fonts/JetBrainsMono-Regular.woff2"} {
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, testOrigin+missing, nil))
			if rec.Code != http.StatusNotFound {
				t.Fatalf("GET %s status=%d, want 404", missing, rec.Code)
			}
		}
	})

	t.Run("subpath serves primary and compat font routes and 404s unknown", func(t *testing.T) {
		cfg, err := ParseConfig([]string{
			"--super-home", filepath.Join(t.TempDir(), "super"),
			"--base-path", "/_super",
			"--auth", "none",
		}, func(string) string { return "" })
		if err != nil {
			t.Fatal(err)
		}
		srv, err := NewServer(cfg)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range fonts {
			assertFontRoute(t, srv, "/_super/assets/fonts/"+name)
			assertFontRoute(t, srv, "/_super/fonts/"+name)
		}
		for _, missing := range []string{"/_super/assets/fonts/DoesNotExist.woff2", "/_super/fonts/DoesNotExist.woff2"} {
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, testOrigin+missing, nil))
			if rec.Code != http.StatusNotFound {
				t.Fatalf("GET %s status=%d, want 404", missing, rec.Code)
			}
		}
	})

	t.Run("compat disabled hides compat font route while keeping primary", func(t *testing.T) {
		cfg, err := ParseConfig([]string{
			"--super-home", filepath.Join(t.TempDir(), "super"),
			"--base-path", "/_super",
			"--auth", "none",
			"--compat-herdr-routes=false",
		}, func(string) string { return "" })
		if err != nil {
			t.Fatal(err)
		}
		srv, err := NewServer(cfg)
		if err != nil {
			t.Fatal(err)
		}
		assertFontRoute(t, srv, "/_super/assets/fonts/JetBrainsMono-Regular.woff2")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, testOrigin+"/_super/fonts/JetBrainsMono-Regular.woff2", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("compat disabled /_super/fonts/ status=%d, want 404", rec.Code)
		}
	})

	t.Run("form auth bypasses login for all font routes without session cookie", func(t *testing.T) {
		for _, tc := range []struct {
			name         string
			basePath     string
			pagePath     string
			wantLoginLoc string
			prefixes     []string
		}{
			{
				name:         "root",
				basePath:     "/",
				pagePath:     "/",
				wantLoginLoc: "/login",
				prefixes:     []string{"/assets/fonts/"},
			},
			{
				name:         "subpath with compat",
				basePath:     "/_super",
				pagePath:     "/_super/",
				wantLoginLoc: "/_super/login",
				prefixes:     []string{"/_super/assets/fonts/", "/_super/fonts/"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				tmp := t.TempDir()
				credFile := filepath.Join(tmp, "creds")
				if err := os.WriteFile(credFile, []byte("alice:secret\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				cfg, err := ParseConfig([]string{
					"--super-home", filepath.Join(tmp, "super"),
					"--base-path", tc.basePath,
					"--auth", "form",
					"--credential-file", credFile,
					"--session-key-file", filepath.Join(tmp, "session.key"),
				}, func(string) string { return "" })
				if err != nil {
					t.Fatal(err)
				}
				srv, err := NewServer(cfg)
				if err != nil {
					t.Fatal(err)
				}

				// Confirm auth is active on the HTML page.
				pageRec := httptest.NewRecorder()
				srv.ServeHTTP(pageRec, httptest.NewRequest(http.MethodGet, testOrigin+tc.pagePath, nil))
				if pageRec.Code != http.StatusSeeOther || pageRec.Header().Get("Location") != tc.wantLoginLoc {
					t.Fatalf("unauth %s status=%d loc=%q, want 303 %q", tc.pagePath, pageRec.Code, pageRec.Header().Get("Location"), tc.wantLoginLoc)
				}

				// All 4 font files succeed with 200 font/woff2 without any cookie.
				for _, pfx := range tc.prefixes {
					for _, name := range fonts {
						assertFontRoute(t, srv, pfx+name)
					}
				}
			})
		}
	})
}

func TestStaticAssetPackagingAndImmutableHashing(t *testing.T) {
	// Test suite file must never be embedded into the production binary.
	if _, err := assetsFS.ReadFile("assets/super.test.js"); err == nil {
		t.Fatal("assets/super.test.js must not be embedded in assetsFS")
	}

	if len(superCSSAsset.hashToken) != 12 || len(superJSAsset.hashToken) != 12 {
		t.Fatalf("unexpected asset hashToken lengths: css=%q js=%q", superCSSAsset.hashToken, superJSAsset.hashToken)
	}
	if _, err := hex.DecodeString(superCSSAsset.hashToken); err != nil {
		t.Fatalf("css hashToken not valid hex: %q (%v)", superCSSAsset.hashToken, err)
	}
	if _, err := hex.DecodeString(superJSAsset.hashToken); err != nil {
		t.Fatalf("js hashToken not valid hex: %q (%v)", superJSAsset.hashToken, err)
	}

	for _, tc := range []struct {
		name      string
		basePath  string
		pagePath  string
		cssPaths  []string
		jsPaths   []string
		wantCSSIn string
		wantJSIn  string
	}{
		{
			name:      "root",
			basePath:  "/",
			pagePath:  "/",
			cssPaths:  []string{"/assets/super.css"},
			jsPaths:   []string{"/assets/super.js"},
			wantCSSIn: `href="/assets/super.css?v=` + superCSSAsset.hashToken + `"`,
			wantJSIn:  `src="/assets/super.js?v=` + superJSAsset.hashToken + `"`,
		},
		{
			name:      "subpath with compat routes",
			basePath:  "/_super",
			pagePath:  "/_super/",
			cssPaths:  []string{"/_super/assets/super.css", "/_super/super.css"},
			jsPaths:   []string{"/_super/assets/super.js", "/_super/super.js"},
			wantCSSIn: `href="/_super/assets/super.css?v=` + superCSSAsset.hashToken + `"`,
			wantJSIn:  `src="/_super/assets/super.js?v=` + superJSAsset.hashToken + `"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := ParseConfig([]string{
				"--super-home", filepath.Join(t.TempDir(), "super"),
				"--base-path", tc.basePath,
				"--auth", "none",
			}, func(string) string { return "" })
			if err != nil {
				t.Fatal(err)
			}
			srv, err := NewServer(cfg)
			if err != nil {
				t.Fatal(err)
			}

			pageRec := httptest.NewRecorder()
			srv.ServeHTTP(pageRec, httptest.NewRequest(http.MethodGet, testOrigin+tc.pagePath, nil))
			if pageRec.Code != http.StatusOK {
				t.Fatalf("GET %s status=%d", tc.pagePath, pageRec.Code)
			}
			body := pageRec.Body.String()
			if !strings.Contains(body, tc.wantCSSIn) {
				t.Fatalf("HTML missing %q", tc.wantCSSIn)
			}
			if !strings.Contains(body, tc.wantJSIn) {
				t.Fatalf("HTML missing %q", tc.wantJSIn)
			}

			checkAsset := func(path, hashToken string) {
				t.Helper()
				// Matching ?v=<hash> -> immutable cache.
				immRec := httptest.NewRecorder()
				srv.ServeHTTP(immRec, httptest.NewRequest(http.MethodGet, testOrigin+path+"?v="+hashToken, nil))
				if immRec.Code != http.StatusOK {
					t.Fatalf("GET %s?v=%s status=%d", path, hashToken, immRec.Code)
				}
				if cc := immRec.Header().Get("Cache-Control"); cc != immutableAssetCacheControl {
					t.Fatalf("GET %s?v=%s Cache-Control=%q, want %q", path, hashToken, cc, immutableAssetCacheControl)
				}
				etag := immRec.Header().Get("ETag")
				if etag == "" {
					t.Fatalf("GET %s?v=%s missing ETag", path, hashToken)
				}

				// Conditional GET still returns 304.
				condReq := httptest.NewRequest(http.MethodGet, testOrigin+path+"?v="+hashToken, nil)
				condReq.Header.Set("If-None-Match", etag)
				condRec := httptest.NewRecorder()
				srv.ServeHTTP(condRec, condReq)
				if condRec.Code != http.StatusNotModified {
					t.Fatalf("conditional GET %s?v=%s status=%d, want 304", path, hashToken, condRec.Code)
				}

				// Bare URL -> no-cache (backward compatible).
				bareRec := httptest.NewRecorder()
				srv.ServeHTTP(bareRec, httptest.NewRequest(http.MethodGet, testOrigin+path, nil))
				if bareRec.Code != http.StatusOK || bareRec.Header().Get("Cache-Control") != "no-cache" {
					t.Fatalf("bare GET %s status=%d Cache-Control=%q, want 200 no-cache", path, bareRec.Code, bareRec.Header().Get("Cache-Control"))
				}

				// Mismatched ?v= -> no-cache (never caches stale version immutably).
				staleRec := httptest.NewRecorder()
				srv.ServeHTTP(staleRec, httptest.NewRequest(http.MethodGet, testOrigin+path+"?v=000000000000", nil))
				if staleRec.Code != http.StatusOK || staleRec.Header().Get("Cache-Control") != "no-cache" {
					t.Fatalf("stale GET %s status=%d Cache-Control=%q, want 200 no-cache", path, staleRec.Code, staleRec.Header().Get("Cache-Control"))
				}
			}

			for _, p := range tc.cssPaths {
				checkAsset(p, superCSSAsset.hashToken)
			}
			for _, p := range tc.jsPaths {
				checkAsset(p, superJSAsset.hashToken)
			}
		})
	}
}

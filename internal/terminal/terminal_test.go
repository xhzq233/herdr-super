package terminal

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestConfigValidateAndBackendArgs(t *testing.T) {
	cfg := Config{
		Ttyd:           "ttyd",
		Herdr:          "herdr",
		Session:        "work",
		CWD:            "/workspace",
		MaxClients:     3,
		FontFamily:     DefaultFontFamily,
		FontWeightBold: DefaultFontWeightBold,
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() unexpected error: %v", err)
	}
	if got := cfg.EffectiveMountPath(); got != "/terminal" {
		t.Fatalf("EffectiveMountPath() = %q, want /terminal", got)
	}

	args := cfg.BackendArgs(17682)
	joined := strings.Join(args, "\x00")
	for _, want := range []string{
		"--base-path\x00/terminal",
		"--client-option\x00fontFamily=\"\\\"JetBrains Mono\\\", \\\"Symbols Nerd Font Mono\\\", Menlo, Consolas, \\\"Liberation Mono\\\", monospace\"",
		"--client-option\x00fontWeightBold=normal",
		"--signal\x009",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("BackendArgs missing %q in %#v", want, args)
		}
	}
	wantSuffix := []string{"herdr", "--session", "work"}
	if !reflect.DeepEqual(args[len(args)-len(wantSuffix):], wantSuffix) {
		t.Fatalf("BackendArgs suffix = %#v, want %#v", args[len(args)-len(wantSuffix):], wantSuffix)
	}

	// With attach relay command, ttyd invokes attach command instead of Herdr directly.
	attachArgs := cfg.BackendArgs(17682, "/bin/herdr-super-web", AttachClientCommand, "/tmp/h/client.sock")
	wantAttachSuffix := []string{"--signal", "9", "/bin/herdr-super-web", "__herdr_attach", "/tmp/h/client.sock"}
	if !reflect.DeepEqual(attachArgs[len(attachArgs)-len(wantAttachSuffix):], wantAttachSuffix) {
		t.Fatalf("attach BackendArgs suffix = %#v, want %#v", attachArgs[len(attachArgs)-len(wantAttachSuffix):], wantAttachSuffix)
	}
	if want := []string{"herdr", "--session", "work"}; !reflect.DeepEqual(cfg.HerdrCommand(), want) {
		t.Fatalf("HerdrCommand() = %#v, want %#v", cfg.HerdrCommand(), want)
	}

	// Custom font options.
	custom := Config{
		Ttyd:           "ttyd",
		Herdr:          "herdr",
		CWD:            "/workspace",
		MaxClients:     2,
		FontFamily:     `"JetBrains Mono", Menlo, monospace`,
		FontSize:       14,
		FontWeight:     "400",
		FontWeightBold: "bold",
	}
	wantOpts := []string{
		"--client-option", `fontFamily="\"JetBrains Mono\", Menlo, monospace"`,
		"--client-option", "fontSize=14",
		"--client-option", "fontWeight=400",
		"--client-option", "fontWeightBold=bold",
	}
	if got := custom.ttydClientOptions(); !reflect.DeepEqual(got, wantOpts) {
		t.Fatalf("ttydClientOptions() = %#v, want %#v", got, wantOpts)
	}

	// Validation error cases.
	for _, tc := range []struct {
		name string
		bad  Config
	}{
		{"empty ttyd", Config{Herdr: "herdr", CWD: "/w", MaxClients: 1}},
		{"empty herdr", Config{Ttyd: "ttyd", CWD: "/w", MaxClients: 1}},
		{"empty cwd", Config{Ttyd: "ttyd", Herdr: "herdr", MaxClients: 1}},
		{"zero max clients", Config{Ttyd: "ttyd", Herdr: "herdr", CWD: "/w", MaxClients: 0}},
		{"duplicate session", Config{Ttyd: "ttyd", Herdr: "herdr", CWD: "/w", MaxClients: 1, Session: "a", HerdrArgs: []string{"--session", "b"}}},
		{"newline font family", Config{Ttyd: "ttyd", Herdr: "herdr", CWD: "/w", MaxClients: 1, FontFamily: "a\nb"}},
		{"font size too small", Config{Ttyd: "ttyd", Herdr: "herdr", CWD: "/w", MaxClients: 1, FontSize: 4}},
		{"font size too large", Config{Ttyd: "ttyd", Herdr: "herdr", CWD: "/w", MaxClients: 1, FontSize: 80}},
		{"bad font weight", Config{Ttyd: "ttyd", Herdr: "herdr", CWD: "/w", MaxClients: 1, FontWeight: "heavy"}},
		{"bad font weight bold", Config{Ttyd: "ttyd", Herdr: "herdr", CWD: "/w", MaxClients: 1, FontWeightBold: "1200"}},
		{"bad mount path", Config{Ttyd: "ttyd", Herdr: "herdr", CWD: "/w", MaxClients: 1, MountPath: "terminal"}},
		{"relative mount path", Config{Ttyd: "ttyd", Herdr: "herdr", CWD: "/w", MaxClients: 1, MountPath: "/terminal/../x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.bad.Validate(); err == nil {
				t.Fatalf("%s: expected validation error", tc.name)
			}
		})
	}
}

func TestHandlerServeTerminalAndUploadHelper(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheDir)
	t.Setenv("HOME", cacheDir)

	var seenPath string
	h := NewHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("upstream-ok"))
	}), Config{})

	// ServeTerminal delegates to upstream.
	termRec := httptest.NewRecorder()
	h.ServeTerminal(termRec, httptest.NewRequest(http.MethodGet, "http://terminal.test/terminal/", nil))
	if termRec.Code != http.StatusOK || termRec.Body.String() != "upstream-ok" || seenPath != "/terminal/" {
		t.Fatalf("ServeTerminal status=%d body=%q seenPath=%q", termRec.Code, termRec.Body.String(), seenPath)
	}

	// Upload helper saves file cleanly and rejects cross-origin.
	badReq := httptest.NewRequest(http.MethodPost, "http://terminal.test/_herdr/file?name=note.txt", strings.NewReader("hi"))
	badReq.Header.Set("Origin", "http://evil.test")
	badRec := httptest.NewRecorder()
	if !h.ServeHelper(badRec, badReq) || badRec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin upload status=%d, want 403", badRec.Code)
	}

	okReq := httptest.NewRequest(http.MethodPost, "http://terminal.test/_herdr/file?name=sub/note.txt", strings.NewReader("hello upload"))
	okReq.Header.Set("Origin", "http://terminal.test")
	okRec := httptest.NewRecorder()
	if !h.ServeHelper(okRec, okReq) || okRec.Code != http.StatusOK {
		t.Fatalf("upload status=%d body=%q", okRec.Code, okRec.Body.String())
	}
	var uploaded struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(okRec.Body.Bytes(), &uploaded); err != nil {
		t.Fatal(err)
	}
	if filepath.Base(uploaded.Path) != "note.txt" {
		t.Fatalf("uploaded path = %q", uploaded.Path)
	}
	gotBytes, err := os.ReadFile(uploaded.Path)
	if err != nil || !bytes.Equal(gotBytes, []byte("hello upload")) {
		t.Fatalf("uploaded content = %q err=%v", string(gotBytes), err)
	}
}

func TestSameOrigin(t *testing.T) {
	tests := []struct {
		name          string
		origin        string
		forwardedHost string
		fetchSite     string
		want          bool
	}{
		{name: "missing origin", want: true},
		{name: "direct", origin: "http://terminal.test", want: true},
		{name: "forwarded host", origin: "https://terminal.example", forwardedHost: "terminal.example", want: true},
		{name: "forwarded host chain", origin: "https://terminal.example", forwardedHost: "terminal.example, proxy.internal", want: true},
		{name: "browser same origin through proxy", origin: "https://terminal.example", fetchSite: "same-origin", want: true},
		{name: "cross site", origin: "https://evil.test", fetchSite: "cross-site", want: false},
		{name: "opaque origin", origin: "null", want: false},
		{name: "untrusted forwarded host", origin: "https://evil.test", forwardedHost: "terminal.example", want: false},
		{name: "malformed origin", origin: "http://%", fetchSite: "same-origin", want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "http://terminal.test/_herdr/file", nil)
			if test.origin != "" {
				request.Header.Set("Origin", test.origin)
			}
			if test.forwardedHost != "" {
				request.Header.Set("X-Forwarded-Host", test.forwardedHost)
			}
			if test.fetchSite != "" {
				request.Header.Set("Sec-Fetch-Site", test.fetchSite)
			}
			if got := sameOrigin(request); got != test.want {
				t.Fatalf("sameOrigin() = %v, want %v", got, test.want)
			}
		})
	}
}

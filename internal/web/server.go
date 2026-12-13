package web

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"herdr-super/internal/terminal"
)

const (
	compatHerdrAPIPrefix = "/_herdr/super"
	legacyLoginPath      = "/_herdr/login"
	legacyLogoutPath     = "/_herdr/logout"
)

// Server is the unified HTTP handler for the Herdr Super web board and
// optional embedded web terminal.
type Server struct {
	cfg           Config
	basePrefix    string
	auth          *authenticator
	events        *superEventHub
	htmlAsset     cachedAsset
	manifestAsset cachedAsset
	term          atomic.Pointer[terminal.Handler]

	// agyUsageMu serializes live AGY usage refreshes (single-flight) and
	// agyRefreshStateMu guards the last-refresh status exposed to the UI.
	agyUsageMu        sync.Mutex
	agyUsageRunning   atomic.Bool
	agyRefreshStateMu sync.RWMutex
	agyLastRefresh    *agyRefreshStatus
}

// NewServer builds a standalone Super board server from cfg.
func NewServer(cfg Config) (*Server, error) {
	prefix, err := normalizeBasePath(cfg.BasePath)
	if err != nil {
		return nil, err
	}
	cfg.BasePath = prefix
	if strings.TrimSpace(cfg.AuthMode) == "" {
		cfg.AuthMode = "local"
	} else {
		cfg.AuthMode = strings.ToLower(strings.TrimSpace(cfg.AuthMode))
	}
	if strings.TrimSpace(cfg.Title) == "" {
		cfg.Title = "Herdr Super"
	}
	if strings.TrimSpace(cfg.LocalMachine) == "" {
		cfg.LocalMachine = "local"
	}
	if strings.TrimSpace(cfg.Timezone) == "" {
		cfg.Timezone = "Asia/Shanghai"
	}
	if cfg.LogWriter == nil {
		cfg.LogWriter = os.Stderr
	}

	var auth *authenticator
	switch cfg.AuthMode {
	case "local", "none":
	case "form":
		auth, err = newAuthenticator(cfg)
		if err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unsupported auth mode %q", cfg.AuthMode)
	}

	return &Server{
		cfg:           cfg,
		basePrefix:    prefix,
		auth:          auth,
		events:        newSuperEventHub(cfg),
		htmlAsset:     buildSuperHTMLAsset(cfg),
		manifestAsset: buildManifestAsset(cfg),
	}, nil
}

// Close releases background resources owned by the server, including closing
// any active SSE streams and stopping the event watcher goroutine.
func (s *Server) Close() {
	if s == nil {
		return
	}
	if s.events != nil {
		s.events.Close()
	}
}

// Handler returns the http.Handler for this server.
func (s *Server) Handler() http.Handler {
	return s
}

// SetTerminalHandler mounts (or clears) the embedded web terminal handler.
func (s *Server) SetTerminalHandler(h *terminal.Handler) {
	s.term.Store(h)
}

func (s *Server) isAPIPath(path string) bool {
	apiPrefix := s.basePrefix + "/api"
	if path == apiPrefix || strings.HasPrefix(path, apiPrefix+"/") {
		return true
	}
	if s.cfg.CompatHerdrRoutes && (path == compatHerdrAPIPrefix || strings.HasPrefix(path, compatHerdrAPIPrefix+"/")) {
		return true
	}
	return false
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "same-origin")

	if s.cfg.AuthMode == "local" && !isLoopbackRemoteAddr(r.RemoteAddr) {
		http.Error(w, "loopback access only", http.StatusForbidden)
		return
	}

	prefix := s.basePrefix
	path := r.URL.Path

	// PWA install metadata is served without form login: iOS fetches manifest
	// and touch icons outside the page's authenticated requests.
	if s.servePWAAsset(w, r, prefix, path) {
		return
	}
	term := s.term.Load()
	if term != nil && terminal.ServePWAAsset(w, r) {
		return
	}

	// Embedded web fonts bypass form auth: Safari/iOS standalone PWAs and
	// CORS @font-face / preload fetches send font requests without session
	// cookies, so redirecting to /login or returning 401 breaks font loading.
	if s.serveFontAsset(w, r, prefix, path) {
		return
	}

	if s.handleAuth(w, r, prefix, path) {
		return
	}

	if isWebSocket(r) && (!sameOrigin(r) || r.Header.Get("Origin") == "") {
		http.Error(w, "cross-origin WebSocket denied", http.StatusForbidden)
		return
	}

	if term != nil {
		if term.ServeAsset(w, r) {
			return
		}
		if term.ServeHelper(w, r) {
			return
		}
		mount := term.MountPath()
		if path == mount {
			target := mount + "/"
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
		if strings.HasPrefix(path, mount+"/") {
			term.ServeTerminal(w, r)
			return
		}
	}

	if s.serveBoardPageAndAssets(w, r, prefix, path) {
		return
	}

	apiPrefix := prefix + "/api"
	if path == apiPrefix || strings.HasPrefix(path, apiPrefix+"/") {
		rel := strings.TrimPrefix(path, apiPrefix)
		s.serveAPI(w, r, rel)
		return
	}
	if s.cfg.CompatHerdrRoutes && (path == compatHerdrAPIPrefix || strings.HasPrefix(path, compatHerdrAPIPrefix+"/")) {
		rel := strings.TrimPrefix(path, compatHerdrAPIPrefix)
		s.serveAPI(w, r, rel)
		return
	}

	http.NotFound(w, r)
}

func (s *Server) servePWAAsset(w http.ResponseWriter, r *http.Request, prefix, path string) bool {
	switch path {
	case prefix + "/manifest.webmanifest":
		writeAssetWithCache(w, r, &s.manifestAsset, "application/manifest+json", "public, max-age=86400")
		return true
	case prefix + "/icon-180.png", "/apple-touch-icon.png", "/apple-touch-icon-precomposed.png":
		writeAssetWithCache(w, r, &icon180Asset, "image/png", "public, max-age=86400")
		return true
	case prefix + "/icon-512.png":
		writeAssetWithCache(w, r, &icon512Asset, "image/png", "public, max-age=86400")
		return true
	default:
		return false
	}
}

func lookupEmbeddedFont(name string) []byte {
	asset := embeddedFontAssets[name]
	if asset == nil {
		return nil
	}
	return asset.raw
}

func (s *Server) serveFontAsset(w http.ResponseWriter, r *http.Request, prefix, path string) bool {
	if terminal.ServeFontAsset(w, r, lookupEmbeddedFont) {
		return true
	}
	filename, ok := strings.CutPrefix(path, prefix+"/assets/fonts/")
	if !ok && s.cfg.CompatHerdrRoutes && prefix != "" {
		filename, ok = strings.CutPrefix(path, prefix+"/fonts/")
	}
	if !ok {
		return false
	}
	asset := embeddedFontAssets[filename]
	if asset == nil {
		return false
	}
	writeAssetWithCache(w, r, asset, "font/woff2", immutableAssetCacheControl)
	return true
}

func (s *Server) handleAuth(w http.ResponseWriter, r *http.Request, prefix, path string) bool {
	loginURL := prefix + "/login"
	logoutURL := prefix + "/logout"
	homeURL := prefix + "/"
	isLogin := path == loginURL || path == legacyLoginPath
	isLogout := path == logoutURL || path == legacyLogoutPath

	if s.auth == nil {
		if isLogin || isLogout {
			http.Redirect(w, r, safeNextPath(r.URL.Query().Get("next"), homeURL), http.StatusSeeOther)
			return true
		}
		return false
	}

	if isLogin {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			next := safeNextPath(r.URL.Query().Get("next"), "")
			if s.auth.authenticated(r) {
				dest := homeURL
				if next != "" {
					dest = next
				}
				http.Redirect(w, r, dest, http.StatusSeeOther)
				return true
			}
			serveLoginPage(w, http.StatusOK, s.cfg, path, next, "")
			return true
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "GET, HEAD, POST")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return true
		}
		if !sameOrigin(r) {
			http.Error(w, "cross-origin request denied", http.StatusForbidden)
			return true
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := r.ParseForm(); err != nil {
			serveLoginPage(w, http.StatusBadRequest, s.cfg, path, "", "Invalid request")
			return true
		}
		next := safeNextPath(r.FormValue("next"), "")
		if !s.auth.credentialsMatch(r.FormValue("username"), r.FormValue("password")) {
			serveLoginPage(w, http.StatusUnauthorized, s.cfg, path, next, "Invalid username or password")
			return true
		}
		s.auth.setCookie(w, r)
		dest := homeURL
		if next != "" {
			dest = next
		}
		http.Redirect(w, r, dest, http.StatusSeeOther)
		return true
	}

	if isLogout {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return true
		}
		if !sameOrigin(r) {
			http.Error(w, "cross-origin request denied", http.StatusForbidden)
			return true
		}
		clearSessionCookie(w, r)
		http.Redirect(w, r, loginURL, http.StatusSeeOther)
		return true
	}

	if s.auth.authenticated(r) {
		return false
	}
	if isWebSocket(r) || s.isAPIPath(path) || strings.HasPrefix(path, "/_herdr/") {
		http.Error(w, "authentication required", http.StatusUnauthorized)
	} else {
		target := loginURL
		if path == terminal.DefaultMountPath || strings.HasPrefix(path, terminal.DefaultMountPath+"/") {
			if next := safeNextPath(r.URL.RequestURI(), ""); next != "" {
				target = loginURL + "?next=" + url.QueryEscape(next)
			}
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
	}
	return true
}

func (s *Server) serveBoardPageAndAssets(w http.ResponseWriter, r *http.Request, prefix, path string) bool {
	if prefix != "" && path == prefix {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return true
		}
		target := prefix + "/"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusMovedPermanently)
		return true
	}

	switch path {
	case prefix + "/":
		writeAsset(w, r, &s.htmlAsset, "text/html; charset=utf-8")
		return true
	case prefix + "/assets/super.css":
		writeVersionedAsset(w, r, &superCSSAsset, "text/css; charset=utf-8")
		return true
	case prefix + "/assets/mermaid-frame":
		w.Header().Set("Content-Security-Policy", mermaidFrameCSP)
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		writeAsset(w, r, &mermaidFrameAsset, "text/html; charset=utf-8")
		return true
	case prefix + "/assets/super.js":
		writeVersionedAsset(w, r, &superJSAsset, "text/javascript; charset=utf-8")
		return true
	}

	if s.cfg.CompatHerdrRoutes && prefix != "" {
		switch path {
		case prefix + "/super.css":
			writeVersionedAsset(w, r, &superCSSAsset, "text/css; charset=utf-8")
			return true
		case prefix + "/super.js":
			writeVersionedAsset(w, r, &superJSAsset, "text/javascript; charset=utf-8")
			return true
		}
	}
	return false
}

func (s *Server) serveSuperEvents(w http.ResponseWriter, r *http.Request) {
	if s.events == nil {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "event stream unavailable", http.StatusServiceUnavailable)
		return
	}
	s.events.ServeHTTP(w, r)
}

func (s *Server) serveAPI(w http.ResponseWriter, r *http.Request, rel string) {
	switch {
	case rel == "/config":
		serveSuperConfig(w, r, s.cfg)
	case rel == "/diagnostics/top-edge":
		serveTopEdgeDiagnostic(w, r, s.cfg)
	case rel == "/counts":
		serveSuperCounts(w, r, s.cfg)
	case rel == "/quota":
		serveSuperQuota(w, r, s.cfg)
	case rel == "/agy/accounts":
		s.serveAGYAccounts(w, r)
	case rel == "/agy/usage/refresh":
		s.serveAGYUsageRefresh(w, r)
	case rel == "/agy/switch":
		s.serveAGYSwitch(w, r)
	case rel == "/agy/save":
		s.serveAGYSave(w, r)
	case rel == "/agy/remove":
		s.serveAGYRemove(w, r)
	case rel == "/events":
		s.serveSuperEvents(w, r)
	case rel == "/threads":
		if r.Method == http.MethodPost {
			serveSuperCreateThread(w, r, s.cfg)
			s.events.Notify()
		} else {
			serveSuperThreads(w, r, s.cfg)
		}
	case rel == "/report":
		serveSuperReport(w, r, s.cfg)
	case rel == "/image":
		serveSuperImage(w, r, s.cfg)
	case rel == "/file":
		serveSuperFile(w, r, s.cfg)
	case rel == "/upload":
		serveSuperUpload(w, r, s.cfg)
	case strings.HasPrefix(rel, "/threads/"):
		rest := strings.TrimPrefix(rel, "/threads/")
		if !strings.Contains(rest, "/") {
			serveSuperThreadDetail(w, r, s.cfg, rest)
		} else {
			threadID, action, _ := strings.Cut(rest, "/")
			switch action {
			case "files":
				serveSuperThreadFiles(w, r, s.cfg, threadID)
			case "file":
				serveSuperThreadFileRead(w, r, s.cfg, threadID)
			case "raw":
				serveSuperThreadFileRaw(w, r, s.cfg, threadID)
			case "export":
				serveSuperThreadExport(w, r, s.cfg, threadID)
			default:
				serveSuperThreadAction(w, r, s.cfg, threadID, action)
				if r.Method == http.MethodPost && superThreadActions[action] {
					s.events.Notify()
				}
			}
		}
	default:
		http.NotFound(w, r)
	}
}

// Run starts the standalone super-web HTTP(S) server until ctx is cancelled.
func Run(ctx context.Context, cfg Config, stdout, stderr io.Writer) error {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if cfg.LogWriter == nil {
		cfg.LogWriter = stderr
	}

	srv, err := NewServer(cfg)
	if err != nil {
		return err
	}
	defer srv.Close()

	var termDone <-chan error
	if cfg.TerminalEnabled {
		rt, startErr := terminal.Start(ctx, cfg.TerminalConfig())
		if startErr != nil {
			return startErr
		}
		defer rt.Close()
		srv.SetTerminalHandler(rt.Handler())
		termDone = rt.Done()
	}

	listener, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.Listen, err)
	}
	defer listener.Close()

	if cfg.TLSCert != "" {
		reloader, err := newCertificateReloader(cfg.TLSCert, cfg.TLSKey)
		if err != nil {
			return err
		}
		listener = tls.NewListener(listener, reloader.tlsConfig())
	}

	httpServer := &http.Server{
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
	}

	serverExit := make(chan error, 1)
	go func() {
		serverExit <- httpServer.Serve(listener)
	}()

	browserURL := cfg.browserURL()
	fmt.Fprintf(stdout, "super-web listening on %s\n", browserURL)
	if cfg.OpenBrowser {
		if err := terminal.OpenBrowserURL(browserURL); err != nil {
			fmt.Fprintf(stderr, "open browser: %v\n", err)
		}
	}

	select {
	case <-ctx.Done():
		// Close active SSE streams first so httpServer.Shutdown returns
		// promptly instead of blocking until the shutdown timeout expires.
		srv.Close()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
		return nil
	case err := <-termDone:
		srv.Close()
		_ = httpServer.Close()
		if ctx.Err() != nil {
			return nil
		}
		if err == nil {
			return errors.New("ttyd exited unexpectedly")
		}
		return fmt.Errorf("ttyd exited: %w", err)
	case err := <-serverExit:
		if ctx.Err() != nil || errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("serve super-web: %w", err)
	}
}

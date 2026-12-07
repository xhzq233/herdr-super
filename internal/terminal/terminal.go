package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultFontFamily is the xterm.js font stack configured on ttyd.
	DefaultFontFamily = `"JetBrains Mono", "Symbols Nerd Font Mono", Menlo, Consolas, "Liberation Mono", monospace`
	// DefaultFontWeightBold disables synthetic heavy bold strokes in xterm.js.
	DefaultFontWeightBold = "normal"
	// DefaultMountPath is the URL subpath where ttyd is mounted inside herdr-super-web.
	DefaultMountPath = "/terminal"
)

// Config holds the runtime settings for the embedded web terminal backend.
type Config struct {
	Ttyd           string
	Herdr          string
	Session        string
	HerdrArgs      []string
	CWD            string
	MaxClients     int
	FontFamily     string
	FontSize       int
	FontWeight     string
	FontWeightBold string
	MountPath      string
	Stderr         io.Writer
}

// EffectiveMountPath returns the normalized mount path, defaulting to "/terminal".
func (cfg Config) EffectiveMountPath() string {
	mount := strings.TrimSpace(cfg.MountPath)
	if mount == "" {
		return DefaultMountPath
	}
	if mount == "/" {
		return "/"
	}
	mount = strings.TrimRight(mount, "/")
	if mount == "" {
		return "/"
	}
	return mount
}

// HasHerdrSessionArgument reports whether args already contains --session.
func HasHerdrSessionArgument(args []string) bool {
	for _, argument := range args {
		if argument == "--session" || strings.HasPrefix(argument, "--session=") {
			return true
		}
	}
	return false
}

// ValidFontWeight reports whether weight is empty, "normal", "bold", or 1..1000.
func ValidFontWeight(weight string) bool {
	weight = strings.TrimSpace(weight)
	if weight == "" || weight == "normal" || weight == "bold" {
		return true
	}
	value, err := strconv.Atoi(weight)
	return err == nil && value >= 1 && value <= 1000
}

// Validate checks that Config is coherent before spawning ttyd and Herdr.
func (cfg Config) Validate() error {
	if strings.TrimSpace(cfg.Ttyd) == "" || strings.TrimSpace(cfg.Herdr) == "" {
		return errors.New("--ttyd and --herdr cannot be empty")
	}
	if strings.TrimSpace(cfg.CWD) == "" {
		return errors.New("--cwd cannot be empty")
	}
	if cfg.MaxClients < 1 {
		return errors.New("--max-clients must be at least 1")
	}
	if cfg.Session != "" && HasHerdrSessionArgument(cfg.HerdrArgs) {
		return errors.New("--session cannot be combined with a Herdr --session argument after --")
	}
	if strings.ContainsAny(cfg.FontFamily, "\r\n") {
		return errors.New("--font-family cannot contain a newline")
	}
	if cfg.FontSize < 0 || (cfg.FontSize > 0 && (cfg.FontSize < 6 || cfg.FontSize > 72)) {
		return errors.New("--font-size must be 0 or between 6 and 72")
	}
	if !ValidFontWeight(cfg.FontWeight) {
		return fmt.Errorf("invalid --font-weight %q", cfg.FontWeight)
	}
	if !ValidFontWeight(cfg.FontWeightBold) {
		return fmt.Errorf("invalid --font-weight-bold %q", cfg.FontWeightBold)
	}
	if mount := strings.TrimSpace(cfg.MountPath); mount != "" {
		if !strings.HasPrefix(mount, "/") {
			return fmt.Errorf("terminal mount path must start with '/': %q", cfg.MountPath)
		}
		if strings.ContainsAny(mount, "?#\x00\r\n") {
			return fmt.Errorf("invalid terminal mount path %q", cfg.MountPath)
		}
		for _, seg := range strings.Split(mount, "/") {
			if seg == "." || seg == ".." {
				return fmt.Errorf("terminal mount path cannot contain relative segments: %q", cfg.MountPath)
			}
		}
	}
	return nil
}

func (cfg Config) ttydClientOptions() []string {
	var args []string
	if family := strings.TrimSpace(cfg.FontFamily); family != "" {
		// ttyd parses each -t value via json_tokener_parse. Wrapping the value
		// as a JSON string keeps quotes and multi-family fallbacks intact
		// instead of truncating at the first quoted family.
		encoded, _ := json.Marshal(family)
		args = append(args, "--client-option", "fontFamily="+string(encoded))
	}
	if cfg.FontSize > 0 {
		args = append(args, "--client-option", "fontSize="+strconv.Itoa(cfg.FontSize))
	}
	if weight := strings.TrimSpace(cfg.FontWeight); weight != "" {
		args = append(args, "--client-option", "fontWeight="+weight)
	}
	if weightBold := strings.TrimSpace(cfg.FontWeightBold); weightBold != "" {
		args = append(args, "--client-option", "fontWeightBold="+weightBold)
	}
	return args
}

// BackendArgs builds the ttyd argument vector for loopback proxying. When
// attach is set, each browser connection runs that relay command instead of
// spawning a fresh Herdr client.
func (cfg Config) BackendArgs(port int, attach ...string) []string {
	args := []string{
		"--debug", "3",
		"--interface", "127.0.0.1",
		"--port", strconv.Itoa(port),
		"--writable",
		"--max-clients", strconv.Itoa(cfg.MaxClients),
		"--cwd", cfg.CWD,
		"--terminal-type", "xterm-256color",
	}
	if mount := cfg.EffectiveMountPath(); mount != "" && mount != "/" {
		args = append(args, "--base-path", mount)
	}
	args = append(args, cfg.ttydClientOptions()...)
	args = append(args,
		// Herdr clients can hang in their SIGHUP shutdown path after a browser
		// disconnect. They are disposable UI clients; force-reap them so each
		// reconnect does not leave an exiting process behind.
		"--signal", "9",
	)
	if len(attach) > 0 {
		return append(args, attach...)
	}
	// Herdr 0.9 uses this remote-terminal marker to send OSC 52 to the
	// browser instead of writing to the server's local clipboard.
	args = append(args, "env", "SSH_TTY=/dev/tty")
	return cfg.appendHerdrCommand(args)
}

// HerdrCommand returns the Herdr client command line, executable first.
func (cfg Config) HerdrCommand() []string {
	return cfg.appendHerdrCommand(nil)
}

func (cfg Config) appendHerdrCommand(args []string) []string {
	args = append(args, cfg.Herdr)
	if cfg.Session != "" {
		args = append(args, "--session", cfg.Session)
	}
	return append(args, cfg.HerdrArgs...)
}

// Handler serves mounted terminal traffic, injected assets, and /_herdr/* helpers.
// It can be constructed directly via NewHandler for unit tests without spawning ttyd.
type Handler struct {
	upstream http.Handler
	cfg      Config
	stderr   io.Writer
}

// NewHandler creates a Handler wrapping upstream (typically ttyd's reverse proxy).
func NewHandler(upstream http.Handler, cfg Config) *Handler {
	stderr := cfg.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	return &Handler{
		upstream: upstream,
		cfg:      cfg,
		stderr:   stderr,
	}
}

// MountPath returns the normalized mount path (default "/terminal").
func (h *Handler) MountPath() string {
	return h.cfg.EffectiveMountPath()
}

// ServeTerminal proxies a terminal HTTP or WebSocket request to the ttyd upstream.
func (h *Handler) ServeTerminal(w http.ResponseWriter, r *http.Request) {
	if h.upstream == nil {
		http.Error(w, "terminal backend unavailable", http.StatusServiceUnavailable)
		return
	}
	h.upstream.ServeHTTP(w, WithHTMLDelivery(r))
}

// ServeHelper dispatches terminal helper routes under /_herdr/*.
func (h *Handler) ServeHelper(w http.ResponseWriter, r *http.Request) bool {
	switch r.URL.Path {
	case "/_herdr/cwd":
		ServeTabDirectory(w, r, h.cfg)
		return true
	case "/_herdr/files", "/_herdr/download":
		ServeFileBrowser(w, r)
		return true
	case "/_herdr/file", "/_herdr/image":
		ServeFileUpload(w, r)
		return true
	case GeometryReportPath:
		ServeGeometryReport(w, r, h.stderr)
		return true
	case ClientEventPath:
		ServeClientEvent(w, r, h.stderr)
		return true
	default:
		return false
	}
}

// ServeAsset dispatches /_herdr/{mobile.js,mobile.css,files.js,geometry.js,super-entry.js}.
func (h *Handler) ServeAsset(w http.ResponseWriter, r *http.Request) bool {
	return ServeAsset(w, r)
}

// Runtime manages the live ttyd child process, persistent Herdr client holder,
// and reverse proxy handler.
type Runtime struct {
	handler     *Handler
	process     *os.Process
	stopExit    <-chan error
	done        <-chan error
	closeHolder func()
	closeOnce   sync.Once
}

// Start launches the persistent Herdr client holder and loopback ttyd process,
// waits for ttyd to accept TCP connections, and returns a ready Runtime.
func Start(ctx context.Context, cfg Config) (*Runtime, error) {
	if cfg.Stderr == nil {
		cfg.Stderr = os.Stderr
	}
	if cfg.Ttyd == "" {
		cfg.Ttyd = "ttyd"
	}
	if cfg.Herdr == "" {
		cfg.Herdr = "herdr"
	}
	if cfg.MaxClients == 0 {
		cfg.MaxClients = 3
	}
	if cfg.MountPath == "" {
		cfg.MountPath = DefaultMountPath
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	ttydPath, err := exec.LookPath(cfg.Ttyd)
	if err != nil {
		return nil, fmt.Errorf("find ttyd: %w", err)
	}
	if _, err := exec.LookPath(cfg.Herdr); err != nil {
		return nil, fmt.Errorf("find Herdr: %w", err)
	}

	backendPort, err := availablePort()
	if err != nil {
		return nil, err
	}
	backendAddress := net.JoinHostPort("127.0.0.1", strconv.Itoa(backendPort))

	attach, closeHolder, err := startClientHolder(cfg, cfg.Stderr)
	if err != nil {
		return nil, err
	}

	command := NewTtydCommand(ctx, ttydPath, cfg.BackendArgs(backendPort, attach...), os.Environ())
	command.Stdout = io.Discard
	command.Stderr = cfg.Stderr
	if err := command.Start(); err != nil {
		closeHolder()
		return nil, fmt.Errorf("start ttyd: %w", err)
	}

	stopExit := make(chan error, 1)
	doneExit := make(chan error, 1)
	go func() {
		waitErr := command.Wait()
		stopExit <- waitErr
		doneExit <- waitErr
	}()

	if err := waitForBackend(ctx, backendAddress, stopExit); err != nil {
		StopProcess(command.Process, stopExit)
		closeHolder()
		return nil, err
	}

	target := &url.URL{Scheme: "http", Host: backendAddress}
	proxy := httputil.NewSingleHostReverseProxy(target)
	director := proxy.Director
	proxy.Director = func(request *http.Request) {
		director(request)
		request.Header.Set("Accept-Encoding", "identity")
		request.Header.Del("If-None-Match")
		request.Header.Del("If-Modified-Since")
	}
	proxy.ModifyResponse = InjectMobileAssets
	stderr := cfg.Stderr
	proxy.ErrorHandler = func(writer http.ResponseWriter, _ *http.Request, proxyErr error) {
		http.Error(writer, "terminal backend unavailable", http.StatusBadGateway)
		fmt.Fprintf(stderr, "proxy ttyd: %v\n", proxyErr)
	}

	return &Runtime{
		handler:     NewHandler(proxy, cfg),
		process:     command.Process,
		stopExit:    stopExit,
		done:        doneExit,
		closeHolder: closeHolder,
	}, nil
}

// Handler returns the underlying HTTP Handler for mounting in a web server.
func (rt *Runtime) Handler() *Handler {
	return rt.handler
}

// Done returns a channel that receives the exit error if ttyd exits.
func (rt *Runtime) Done() <-chan error {
	return rt.done
}

// ServeTerminal proxies a terminal request to ttyd.
func (rt *Runtime) ServeTerminal(w http.ResponseWriter, r *http.Request) {
	rt.handler.ServeTerminal(w, r)
}

// ServeHelper dispatches /_herdr/* helper endpoints.
func (rt *Runtime) ServeHelper(w http.ResponseWriter, r *http.Request) bool {
	return rt.handler.ServeHelper(w, r)
}

// ServeAsset dispatches /_herdr/{mobile.js,mobile.css,files.js,geometry.js,super-entry.js}.
func (rt *Runtime) ServeAsset(w http.ResponseWriter, r *http.Request) bool {
	return rt.handler.ServeAsset(w, r)
}

// Close stops ttyd and closes the persistent Herdr client holder.
func (rt *Runtime) Close() {
	rt.closeOnce.Do(func() {
		StopProcess(rt.process, rt.stopExit)
		if rt.closeHolder != nil {
			rt.closeHolder()
		}
	})
}

func availablePort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("reserve backend port: %w", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		return 0, fmt.Errorf("release backend port: %w", err)
	}
	return port, nil
}

func waitForBackend(ctx context.Context, address string, childExit <-chan error) error {
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-childExit:
			if err == nil {
				return errors.New("ttyd exited before becoming ready")
			}
			return fmt.Errorf("ttyd exited before becoming ready: %w", err)
		case <-timer.C:
			return errors.New("timed out waiting for ttyd")
		case <-ticker.C:
			connection, err := net.DialTimeout("tcp", address, 100*time.Millisecond)
			if err == nil {
				_ = connection.Close()
				return nil
			}
		}
	}
}

func sameOrigin(request *http.Request) bool {
	origin := request.Header.Get("Origin")
	if origin == "" {
		return true
	}
	parsed, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if strings.EqualFold(parsed.Host, request.Host) {
		return true
	}

	forwardedHost := request.Header.Get("X-Forwarded-Host")
	if first, _, found := strings.Cut(forwardedHost, ","); found {
		forwardedHost = first
	}
	if forwardedHost = strings.TrimSpace(forwardedHost); forwardedHost != "" && strings.EqualFold(parsed.Host, forwardedHost) {
		return true
	}

	return strings.EqualFold(strings.TrimSpace(request.Header.Get("Sec-Fetch-Site")), "same-origin")
}

package web

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"herdr-super/internal/terminal"
)

const (
	superHomeEnvVar             = "SUPER_HOME"
	superDirEnvVar              = "SUPER_DIR"
	superWebListenEnvVar        = "SUPER_WEB_LISTEN"
	superWebBasePathEnvVar      = "SUPER_WEB_BASE_PATH"
	superWebAuthEnvVar          = "SUPER_WEB_AUTH"
	superWebCredFileEnvVar      = "SUPER_WEB_CREDENTIAL_FILE"
	superWebSessionKeyEnvVar    = "SUPER_WEB_SESSION_KEY_FILE"
	superWebSessionTTLEnvVar    = "SUPER_WEB_SESSION_TTL"
	superWebUsernameEnvVar      = "SUPER_WEB_USERNAME"
	superWebPasswordEnvVar      = "SUPER_WEB_PASSWORD"
	superWebTLSCertEnvVar       = "SUPER_WEB_TLS_CERT"
	superWebTLSKeyEnvVar        = "SUPER_WEB_TLS_KEY"
	superWebCompatHerdrEnvVar   = "SUPER_WEB_COMPAT_HERDR_ROUTES"
	superTerminalURLEnvVar      = "SUPER_TERMINAL_URL"
	superThreadsEnvVar          = "SUPER_THREADS_FILE"
	superDeliverBinEnv          = "SUPER_DELIVER_BIN"
	superNoDeliverEnv           = "SUPER_NO_DELIVER"
	superAllowTmpDeliverEnv     = "SUPER_ALLOW_TMP_DELIVER"
	superTeamBinEnv             = "SUPER_TEAM_BIN"
	herdrNoHostDiscoveryEnv     = "HERDR_NO_HOST_DISCOVERY"
	superTestModeEnv            = "SUPER_TEST_MODE"
	superAllowTmpHostHerdrEnv   = "SUPER_ALLOW_TMP_HOST_HERDR"
	superReportRootsEnv         = "SUPER_REPORT_ROOTS"
	superImageRootsEnv          = "SUPER_IMAGE_ROOTS"
	superUploadDirEnv           = "SUPER_UPLOAD_DIR"
	superStatuslineEnvVar       = "SUPER_STATUSLINE_FILE"
	superClaudeStatuslineEnvVar = "SUPER_CLAUDE_STATUSLINE_FILE"
	superQuotaCacheEnvVar       = "SUPER_QUOTA_CACHE_FILE"
	superWebTerminalEnvVar      = "SUPER_WEB_TERMINAL"
	ttydBinEnvVar               = "TTYD_BIN"
	herdrBinEnvVar              = "HERDR_BIN"
	herdrSessionEnvVar          = "HERDR_SESSION"
	superWebCWDEnvVar           = "SUPER_WEB_CWD"
	herdrTTYUsernameEnvVar      = "HERDR_TTY_USERNAME"
	herdrTTYPasswordEnvVar      = "HERDR_TTY_PASSWORD"
	herdrEnvVar                 = "HERDR_ENV"
	superFileBrowserRootEnvVar  = "SUPER_FILE_BROWSER_ROOT"
	superAgyBinEnvVar           = "SUPER_AGY_BIN"
	superClaudeBinEnvVar        = "SUPER_CLAUDE_BIN"
	claudeHomeEnvVar            = "CLAUDE_HOME"
)

// Config holds all runtime settings for the standalone super-web server.
// Precedence: CLI flags > environment variables > $SUPER_HOME/super.json > defaults.
type Config struct {
	SuperHome         string
	Listen            string
	BasePath          string // Normalized prefix: "" for "/", or "/_super"
	AuthMode          string // "local" | "form" | "none"
	CredentialFile    string
	SessionKeyFile    string
	SessionTTL        time.Duration
	Username          string
	Password          string
	TLSCert           string
	TLSKey            string
	TerminalURL       string
	DeliverBin        string
	NoDeliver         bool
	TeamBin           string
	AgyBin            string
	ClaudeBin         string
	ClaudeHome        string
	SuperAgentName    string
	CompatHerdrRoutes bool

	TerminalEnabled bool
	Ttyd            string
	Herdr           string
	HerdrSession    string
	HerdrArgs       []string
	CWD             string
	MaxClients      int
	FontFamily      string
	FontSize        int
	FontWeight      string
	FontWeightBold  string
	OpenBrowser     bool

	LocalMachine    string
	Title           string
	Timezone        string
	ExtraImageRoots []string

	ThreadsFile          string
	StatuslineFile       string
	ClaudeStatuslineFile string
	QuotaCacheFile       string
	UploadDir            string
	AllowedReportRoots   []string
	AllowedImageRoots    []string
	FileBrowserRoot      string

	Deliver              func(threadID, msgID string)
	SuperSwitchExec      func(ctx context.Context, args []string) ([]byte, error)
	SuperHerdrExec       func(ctx context.Context, args []string) ([]byte, error)
	AgyModelsExec        func(ctx context.Context) ([]byte, error)
	ClaudeHelpExec       func(ctx context.Context) ([]byte, error)
	ClaudeBinaryPath     string
	ClaudeConfigJSONPath string
	LogWriter            io.Writer
}

// PublicConfig is the JSON contract served at GET <prefix>/api/config and
// embedded into super.html as window.__SUPER_CONFIG__.
type PublicConfig struct {
	BasePath     string   `json:"base_path"`
	APIBase      string   `json:"api_base"`
	TerminalURL  string   `json:"terminal_url"`
	LocalMachine string   `json:"local_machine"`
	Title        string   `json:"title"`
	Timezone     string   `json:"timezone"`
	ImageRoots   []string `json:"image_roots"`
	ReportRoots  []string `json:"report_roots"`
	AuthMode     string   `json:"auth_mode"`
}

type superJSONConfig struct {
	LocalMachine   string `json:"local_machine"`
	HerdrBin       string `json:"herdr_bin"`
	HerdrSession   string `json:"herdr_session"`
	SuperAgentName string `json:"super_agent_name"`
	Board          struct {
		Title           string    `json:"title"`
		Timezone        string    `json:"timezone"`
		ExtraImageRoots *[]string `json:"extra_image_roots"`
	} `json:"board"`
	Web struct {
		Listen         *string `json:"listen"`
		BasePath       *string `json:"base_path"`
		Auth           *string `json:"auth"`
		CredentialFile *string `json:"credential_file"`
		SessionKeyFile *string `json:"session_key_file"`
		SessionTTL     *string `json:"session_ttl"`
		TLSCert        *string `json:"tls_cert"`
		TLSKey         *string `json:"tls_key"`
		TerminalURL    *string `json:"terminal_url"`
		OpenBrowser    *bool   `json:"open_browser"`
		Terminal       struct {
			Enabled        *bool    `json:"enabled"`
			CWD            *string  `json:"cwd"`
			Ttyd           *string  `json:"ttyd"`
			MaxClients     *int     `json:"max_clients"`
			FontFamily     *string  `json:"font_family"`
			FontSize       *int     `json:"font_size"`
			FontWeight     *string  `json:"font_weight"`
			FontWeightBold *string  `json:"font_weight_bold"`
			HerdrArgs      []string `json:"herdr_args"`
		} `json:"terminal"`
	} `json:"web"`
}

// BasePrefix returns "" for root "/" or "/_super" (leading slash, no trailing slash).
func (c Config) BasePrefix() string {
	prefix, err := normalizeBasePath(c.BasePath)
	if err != nil {
		return ""
	}
	return prefix
}

// PublicConfig returns the sanitized public configuration object exposed to the UI.
func (c Config) PublicConfig() PublicConfig {
	prefix := c.BasePrefix()
	basePath := "/"
	if prefix != "" {
		basePath = prefix
	}
	localMachine := strings.TrimSpace(c.LocalMachine)
	if localMachine == "" {
		localMachine = "local"
	}
	title := strings.TrimSpace(c.Title)
	if title == "" {
		title = "Herdr Super"
	}
	timezone := strings.TrimSpace(c.Timezone)
	if timezone == "" {
		timezone = "Asia/Shanghai"
	}
	authMode := strings.TrimSpace(c.AuthMode)
	if authMode == "" {
		authMode = "local"
	}
	return PublicConfig{
		BasePath:     basePath,
		APIBase:      prefix + "/api",
		TerminalURL:  strings.TrimSpace(c.TerminalURL),
		LocalMachine: localMachine,
		Title:        title,
		Timezone:     timezone,
		ImageRoots:   superImageRoots(c.imageRoots()),
		ReportRoots:  superImageRoots(c.AllowedReportRoots),
		AuthMode:     authMode,
	}
}

func (c Config) imageRoots() []string {
	if len(c.AllowedImageRoots) > 0 {
		return c.AllowedImageRoots
	}
	return c.AllowedReportRoots
}

// TerminalConfig returns the embedded terminal backend configuration.
func (c Config) TerminalConfig() terminal.Config {
	return terminal.Config{
		Ttyd:           c.Ttyd,
		Herdr:          c.Herdr,
		Session:        c.HerdrSession,
		HerdrArgs:      append([]string(nil), c.HerdrArgs...),
		CWD:            c.CWD,
		MaxClients:     c.MaxClients,
		FontFamily:     c.FontFamily,
		FontSize:       c.FontSize,
		FontWeight:     c.FontWeight,
		FontWeightBold: c.FontWeightBold,
		MountPath:      terminal.DefaultMountPath,
		Stderr:         c.LogWriter,
	}
}

func (c Config) browserURL() string {
	addr := c.Listen
	if host, port, err := net.SplitHostPort(c.Listen); err == nil {
		if host == "0.0.0.0" || host == "::" {
			host = "127.0.0.1"
		}
		addr = net.JoinHostPort(host, port)
	}
	scheme := "http"
	if c.TLSCert != "" {
		scheme = "https"
	}
	return scheme + "://" + addr + c.BasePrefix() + "/"
}

// ParseConfig loads Config with strict priority:
// flags > environment variables > $SUPER_HOME/super.json > defaults.
func ParseConfig(args []string, getenv func(string) string) (Config, error) {
	if getenv == nil {
		getenv = os.Getenv
	}

	// Step 1: resolve SuperHome early so we can read $SUPER_HOME/super.json.
	flagSuperHome, err := superHomeFromArgs(args)
	if err != nil {
		return Config{}, err
	}
	superHome := resolveSuperHome(flagSuperHome, getenv)

	// Step 2: start from defaults and layer $SUPER_HOME/super.json (if present).
	cfg := Config{
		SuperHome:         superHome,
		Listen:            "127.0.0.1:7682",
		BasePath:          "",
		AuthMode:          "local",
		SessionTTL:        30 * 24 * time.Hour,
		SuperAgentName:    "super",
		AgyBin:            "agy",
		ClaudeBin:         "claude",
		CompatHerdrRoutes: true,
		LocalMachine:      "local",
		Title:             "Herdr Super",
		Timezone:          "Asia/Shanghai",
		ExtraImageRoots:   []string{"state/media"},
		TerminalEnabled:   false,
		Ttyd:              "ttyd",
		Herdr:             "herdr",
		CWD:               resolveDefaultCWD(getenv),
		MaxClients:        3,
		FontFamily:        terminal.DefaultFontFamily,
		FontSize:          0,
		FontWeight:        "",
		FontWeightBold:    terminal.DefaultFontWeightBold,
		OpenBrowser:       false,
		LogWriter:         os.Stderr,
	}

	if err := applySuperJSON(&cfg, filepath.Join(superHome, "super.json")); err != nil {
		return Config{}, err
	}

	// Step 3: apply environment variables over super.json and defaults.
	if v := strings.TrimSpace(getenv(superWebListenEnvVar)); v != "" {
		cfg.Listen = v
	}
	if v := strings.TrimSpace(getenv(superWebBasePathEnvVar)); v != "" {
		cfg.BasePath = v
	}
	if v := strings.TrimSpace(getenv(superWebAuthEnvVar)); v != "" {
		cfg.AuthMode = v
	}
	if v := strings.TrimSpace(getenv(superWebCredFileEnvVar)); v != "" {
		cfg.CredentialFile = v
	}
	if v := strings.TrimSpace(getenv(superWebSessionKeyEnvVar)); v != "" {
		cfg.SessionKeyFile = v
	}
	if v := strings.TrimSpace(getenv(superWebSessionTTLEnvVar)); v != "" {
		d, parseErr := time.ParseDuration(v)
		if parseErr != nil {
			return Config{}, fmt.Errorf("invalid %s %q: %w", superWebSessionTTLEnvVar, v, parseErr)
		}
		cfg.SessionTTL = d
	}
	cfg.Username = getenv(superWebUsernameEnvVar)
	cfg.Password = getenv(superWebPasswordEnvVar)
	if cfg.Username == "" && cfg.Password == "" {
		cfg.Username = getenv(herdrTTYUsernameEnvVar)
		cfg.Password = getenv(herdrTTYPasswordEnvVar)
	}
	if v := strings.TrimSpace(getenv(superWebTLSCertEnvVar)); v != "" {
		cfg.TLSCert = v
	}
	if v := strings.TrimSpace(getenv(superWebTLSKeyEnvVar)); v != "" {
		cfg.TLSKey = v
	}
	if v := strings.TrimSpace(getenv(superTerminalURLEnvVar)); v != "" {
		cfg.TerminalURL = v
	}
	deliverBinExplicit := false
	if v := strings.TrimSpace(getenv(superDeliverBinEnv)); v != "" {
		deliverBinExplicit = true
		cfg.DeliverBin = v
	}
	if v := strings.TrimSpace(getenv(superNoDeliverEnv)); v != "" {
		parsed, parseErr := strconv.ParseBool(v)
		if parseErr != nil {
			return Config{}, fmt.Errorf("invalid %s %q: %w", superNoDeliverEnv, v, parseErr)
		}
		cfg.NoDeliver = parsed
	}
	if v := strings.TrimSpace(getenv(superTeamBinEnv)); v != "" {
		cfg.TeamBin = v
	}
	if v := strings.TrimSpace(getenv(superAgyBinEnvVar)); v != "" {
		cfg.AgyBin = v
	}
	if v := strings.TrimSpace(getenv(superClaudeBinEnvVar)); v != "" {
		cfg.ClaudeBin = v
	}
	if v := strings.TrimSpace(getenv(claudeHomeEnvVar)); v != "" {
		cfg.ClaudeHome = expandHomeDir(v)
	}
	if v := strings.TrimSpace(getenv(superWebCompatHerdrEnvVar)); v != "" {
		parsed, parseErr := strconv.ParseBool(v)
		if parseErr != nil {
			return Config{}, fmt.Errorf("invalid %s %q: %w", superWebCompatHerdrEnvVar, v, parseErr)
		}
		cfg.CompatHerdrRoutes = parsed
	}
	if v := strings.TrimSpace(getenv(superWebTerminalEnvVar)); v != "" {
		parsed, parseErr := strconv.ParseBool(v)
		if parseErr != nil {
			return Config{}, fmt.Errorf("invalid %s %q: %w", superWebTerminalEnvVar, v, parseErr)
		}
		cfg.TerminalEnabled = parsed
	}
	if v := strings.TrimSpace(getenv(ttydBinEnvVar)); v != "" {
		cfg.Ttyd = v
	}
	if v := strings.TrimSpace(getenv(herdrBinEnvVar)); v != "" {
		cfg.Herdr = v
	}
	if v := strings.TrimSpace(getenv(herdrSessionEnvVar)); v != "" {
		cfg.HerdrSession = v
	}
	if v := strings.TrimSpace(getenv(superWebCWDEnvVar)); v != "" {
		cfg.CWD = v
	}
	if v := strings.TrimSpace(getenv(superFileBrowserRootEnvVar)); v != "" {
		cfg.FileBrowserRoot = expandHomeDir(v)
	}

	// Step 4: parse CLI flags (highest precedence).
	fs := flag.NewFlagSet("super-web", flag.ContinueOnError)
	fs.SetOutput(new(strings.Builder))
	basePathFlag := cfg.BasePath
	if basePathFlag == "" {
		basePathFlag = "/"
	}
	openBrowser := false
	noOpenBrowser := false
	fs.StringVar(&cfg.SuperHome, "super-home", cfg.SuperHome, "Super workspace directory (default $SUPER_HOME or $HOME/super)")
	fs.StringVar(&cfg.Listen, "listen", cfg.Listen, "TCP address to listen on")
	fs.StringVar(&basePathFlag, "base-path", basePathFlag, "URL base path prefix (e.g. / or /_super)")
	fs.StringVar(&cfg.AuthMode, "auth", cfg.AuthMode, "authentication mode: local, form, or none")
	fs.StringVar(&cfg.CredentialFile, "credential-file", cfg.CredentialFile, "path to user:secret credentials file for --auth form")
	fs.StringVar(&cfg.SessionKeyFile, "session-key-file", cfg.SessionKeyFile, "path to 32-byte session signing key file for --auth form")
	fs.DurationVar(&cfg.SessionTTL, "session-ttl", cfg.SessionTTL, "login session cookie lifetime")
	fs.StringVar(&cfg.TLSCert, "tls-cert", cfg.TLSCert, "PEM certificate chain; enables HTTPS with auto-reload")
	fs.StringVar(&cfg.TLSKey, "tls-key", cfg.TLSKey, "PEM private key for --tls-cert")
	fs.StringVar(&cfg.TerminalURL, "terminal-url", cfg.TerminalURL, "URL for the optional Terminal link in the topbar (empty hides link)")
	fs.StringVar(&cfg.DeliverBin, "deliver-bin", cfg.DeliverBin, "path to panel-deliver executable (or none/disabled)")
	fs.BoolVar(&cfg.NoDeliver, "no-deliver", cfg.NoDeliver, "disable panel-deliver execution (for tests/sandboxes)")
	fs.StringVar(&cfg.TeamBin, "team-bin", cfg.TeamBin, "path to team executable")
	fs.StringVar(&cfg.FileBrowserRoot, "file-browser-root", cfg.FileBrowserRoot, "safe upper boundary root for File Browser '..' navigation (default $HOME)")
	fs.BoolVar(&cfg.CompatHerdrRoutes, "compat-herdr-routes", cfg.CompatHerdrRoutes, "also serve legacy /_herdr/super/* API aliases")
	fs.BoolVar(&cfg.TerminalEnabled, "terminal", cfg.TerminalEnabled, "enable embedded ttyd + Herdr web terminal at /terminal")
	fs.StringVar(&cfg.Ttyd, "ttyd", cfg.Ttyd, "ttyd executable")
	fs.StringVar(&cfg.Herdr, "herdr", cfg.Herdr, "Herdr executable")
	fs.StringVar(&cfg.HerdrSession, "herdr-session", cfg.HerdrSession, "named Herdr session")
	fs.StringVar(&cfg.HerdrSession, "session", cfg.HerdrSession, "alias for --herdr-session")
	fs.StringVar(&cfg.CWD, "cwd", cfg.CWD, "working directory for embedded terminal")
	fs.IntVar(&cfg.MaxClients, "max-clients", cfg.MaxClients, "maximum concurrent terminal clients")
	fs.StringVar(&cfg.FontFamily, "font-family", cfg.FontFamily, "terminal font family")
	fs.IntVar(&cfg.FontSize, "font-size", cfg.FontSize, "default terminal font size (0 uses ttyd default)")
	fs.StringVar(&cfg.FontWeight, "font-weight", cfg.FontWeight, "terminal font weight (e.g. normal, 400)")
	fs.StringVar(&cfg.FontWeightBold, "font-weight-bold", cfg.FontWeightBold, "terminal bold font weight (e.g. normal, bold, 700)")
	fs.BoolVar(&openBrowser, "open", false, "open the web UI in a browser on startup")
	fs.BoolVar(&noOpenBrowser, "no-open", false, "do not open a browser on startup")

	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	deliverBinFlagSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "deliver-bin" {
			deliverBinFlagSet = true
		}
	})
	if deliverBinFlagSet {
		deliverBinExplicit = strings.TrimSpace(cfg.DeliverBin) != ""
	}
	if openBrowser && noOpenBrowser {
		return Config{}, errors.New("--open and --no-open cannot be used together")
	}
	switch {
	case openBrowser:
		cfg.OpenBrowser = true
	case noOpenBrowser:
		cfg.OpenBrowser = false
	}
	if fs.NArg() > 0 {
		if cfg.TerminalEnabled || hasDoubleDash(args) {
			cfg.HerdrArgs = append([]string(nil), fs.Args()...)
		} else {
			return Config{}, fmt.Errorf("unexpected positional arguments: %v", fs.Args())
		}
	}

	cfg.SuperHome = expandHomeDir(cfg.SuperHome)
	if strings.TrimSpace(cfg.DeliverBin) != "" {
		if isDisabledSentinel(cfg.DeliverBin) {
			cfg.DeliverBin = ""
			cfg.NoDeliver = true
		} else {
			cfg.DeliverBin = expandHomeDir(cfg.DeliverBin)
		}
	}
	if strings.TrimSpace(cfg.TeamBin) != "" {
		cfg.TeamBin = expandHomeDir(cfg.TeamBin)
	}
	if strings.TrimSpace(cfg.AgyBin) != "" {
		cfg.AgyBin = expandHomeDir(cfg.AgyBin)
	}
	if strings.TrimSpace(cfg.ClaudeBin) != "" {
		cfg.ClaudeBin = expandHomeDir(cfg.ClaudeBin)
	}
	if strings.TrimSpace(cfg.ClaudeHome) != "" {
		cfg.ClaudeHome = expandHomeDir(cfg.ClaudeHome)
	}
	if strings.TrimSpace(cfg.FileBrowserRoot) != "" {
		cfg.FileBrowserRoot = expandHomeDir(cfg.FileBrowserRoot)
	}
	if strings.TrimSpace(cfg.CWD) != "" {
		cfg.CWD = expandHomeDir(cfg.CWD)
	}
	if strings.TrimSpace(cfg.CredentialFile) != "" {
		cfg.CredentialFile = expandHomeDir(cfg.CredentialFile)
	}
	if strings.TrimSpace(cfg.SessionKeyFile) != "" {
		cfg.SessionKeyFile = expandHomeDir(cfg.SessionKeyFile)
	}
	if strings.TrimSpace(cfg.TLSCert) != "" {
		cfg.TLSCert = expandHomeDir(cfg.TLSCert)
	}
	if strings.TrimSpace(cfg.TLSKey) != "" {
		cfg.TLSKey = expandHomeDir(cfg.TLSKey)
	}
	prefix, err := normalizeBasePath(basePathFlag)
	if err != nil {
		return Config{}, err
	}
	cfg.BasePath = prefix
	cfg.AuthMode = strings.ToLower(strings.TrimSpace(cfg.AuthMode))

	if cfg.TerminalEnabled {
		if strings.TrimSpace(getenv(herdrEnvVar)) != "" {
			return Config{}, errors.New("refusing to start terminal inside Herdr: HERDR_ENV is set; launch from a regular shell or service")
		}
		if strings.TrimSpace(cfg.TerminalURL) == "" {
			cfg.TerminalURL = prefix + terminal.DefaultMountPath
		}
	}

	// Step 5: resolve derived store, upload, report, image, and deliver paths.
	resolveDerivedPaths(&cfg, getenv, deliverBinExplicit)

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// UsageText returns the CLI flag help text.
func UsageText() string {
	return strings.TrimSpace(`
Usage: herdr-super-web [flags] [-- herdr-args...]

Flags:
  --super-home string        Super workspace directory (env: SUPER_HOME, SUPER_DIR; default: $HOME/super)
  --listen string            Address to listen on (env: SUPER_WEB_LISTEN; default: 127.0.0.1:7682)
  --base-path string         URL base path prefix (env: SUPER_WEB_BASE_PATH; default: /)
  --auth string              Auth mode: local, form, or none (env: SUPER_WEB_AUTH; default: local)
  --credential-file string   Credentials file for --auth form (env: SUPER_WEB_CREDENTIAL_FILE)
  --session-key-file string  Session key file for --auth form (env: SUPER_WEB_SESSION_KEY_FILE)
  --session-ttl duration     Session cookie TTL (env: SUPER_WEB_SESSION_TTL; default: 720h)
  --tls-cert string          TLS PEM certificate path (env: SUPER_WEB_TLS_CERT)
  --tls-key string           TLS PEM private key path (env: SUPER_WEB_TLS_KEY)
  --terminal-url string      Optional terminal link URL; defaults to /terminal when --terminal is set (env: SUPER_TERMINAL_URL)
  --deliver-bin string       Path to panel-deliver executable, or "none"/"disabled" (env: SUPER_DELIVER_BIN)
  --no-deliver               Disable panel-deliver execution for tests/sandboxes (env: SUPER_NO_DELIVER)
  --team-bin string          Path to team executable (env: SUPER_TEAM_BIN)
  --file-browser-root string Safe upper boundary root for File Browser '..' (env: SUPER_FILE_BROWSER_ROOT; default: $HOME)
  --compat-herdr-routes      Serve legacy /_herdr/super/* API aliases (default: true)
  --terminal                 Enable embedded ttyd + Herdr web terminal at /terminal (env: SUPER_WEB_TERMINAL)
  --ttyd string              ttyd executable (env: TTYD_BIN; default: ttyd)
  --herdr string             Herdr executable (env: HERDR_BIN; default: herdr)
  --herdr-session string     Named Herdr session; alias: --session (env: HERDR_SESSION)
  --cwd string               Working directory for embedded terminal (env: SUPER_WEB_CWD; default: $HOME)
  --max-clients int          Maximum concurrent terminal clients (default: 3)
  --font-family string       Terminal font family
  --font-size int            Default terminal font size; 0 uses ttyd default
  --font-weight string       Terminal font weight (e.g. normal, 400)
  --font-weight-bold string  Terminal bold font weight (default: normal)
  --open / --no-open         Open or suppress opening the web UI in a browser on startup
`) + "\n"
}

func hasDoubleDash(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			return true
		}
	}
	return false
}

func resolveDefaultCWD(getenv func(string) string) string {
	if home := strings.TrimSpace(getenv("HOME")); home != "" {
		return filepath.Clean(home)
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Clean(home)
	}
	if wd, err := os.Getwd(); err == nil && strings.TrimSpace(wd) != "" {
		return filepath.Clean(wd)
	}
	return "."
}

func superHomeFromArgs(args []string) (string, error) {
	val := ""
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		switch {
		case arg == "--super-home" || arg == "-super-home":
			i++
			if i >= len(args) {
				return "", errors.New("missing value for --super-home")
			}
			val = args[i]
		case strings.HasPrefix(arg, "--super-home="):
			val = strings.TrimPrefix(arg, "--super-home=")
		case strings.HasPrefix(arg, "-super-home="):
			val = strings.TrimPrefix(arg, "-super-home=")
		}
	}
	return strings.TrimSpace(val), nil
}

func resolveSuperHome(flagVal string, getenv func(string) string) string {
	for _, candidate := range []string{
		flagVal,
		strings.TrimSpace(getenv(superHomeEnvVar)),
		strings.TrimSpace(getenv(superDirEnvVar)),
	} {
		if candidate != "" {
			return expandHomeDir(candidate)
		}
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "."
	}
	return filepath.Join(filepath.Clean(home), "super")
}

func expandHomeDir(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "."
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				p = home
			} else {
				p = filepath.Join(home, p[2:])
			}
		}
	}
	return filepath.Clean(p)
}

func applySuperJSON(cfg *Config, path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read %s: %w", path, err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	var parsed superJSONConfig
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	if v := strings.TrimSpace(parsed.LocalMachine); v != "" {
		cfg.LocalMachine = v
	}
	if v := strings.TrimSpace(parsed.HerdrBin); v != "" {
		cfg.Herdr = v
	}
	if v := strings.TrimSpace(parsed.HerdrSession); v != "" {
		cfg.HerdrSession = v
	}
	if v := strings.TrimSpace(parsed.SuperAgentName); v != "" {
		cfg.SuperAgentName = v
	}
	if v := strings.TrimSpace(parsed.Board.Title); v != "" {
		cfg.Title = v
	}
	if v := strings.TrimSpace(parsed.Board.Timezone); v != "" {
		cfg.Timezone = v
	}
	if parsed.Board.ExtraImageRoots != nil {
		cfg.ExtraImageRoots = append([]string(nil), (*parsed.Board.ExtraImageRoots)...)
	}
	if parsed.Web.Listen != nil && strings.TrimSpace(*parsed.Web.Listen) != "" {
		cfg.Listen = strings.TrimSpace(*parsed.Web.Listen)
	}
	if parsed.Web.BasePath != nil && strings.TrimSpace(*parsed.Web.BasePath) != "" {
		cfg.BasePath = strings.TrimSpace(*parsed.Web.BasePath)
	}
	if parsed.Web.Auth != nil && strings.TrimSpace(*parsed.Web.Auth) != "" {
		cfg.AuthMode = strings.TrimSpace(*parsed.Web.Auth)
	}
	if parsed.Web.CredentialFile != nil && strings.TrimSpace(*parsed.Web.CredentialFile) != "" {
		cfg.CredentialFile = strings.TrimSpace(*parsed.Web.CredentialFile)
	}
	if parsed.Web.SessionKeyFile != nil && strings.TrimSpace(*parsed.Web.SessionKeyFile) != "" {
		cfg.SessionKeyFile = strings.TrimSpace(*parsed.Web.SessionKeyFile)
	}
	if parsed.Web.SessionTTL != nil && strings.TrimSpace(*parsed.Web.SessionTTL) != "" {
		d, parseErr := time.ParseDuration(strings.TrimSpace(*parsed.Web.SessionTTL))
		if parseErr != nil {
			return fmt.Errorf("parse %s web.session_ttl: %w", path, parseErr)
		}
		cfg.SessionTTL = d
	}
	if parsed.Web.TLSCert != nil && strings.TrimSpace(*parsed.Web.TLSCert) != "" {
		cfg.TLSCert = strings.TrimSpace(*parsed.Web.TLSCert)
	}
	if parsed.Web.TLSKey != nil && strings.TrimSpace(*parsed.Web.TLSKey) != "" {
		cfg.TLSKey = strings.TrimSpace(*parsed.Web.TLSKey)
	}
	if parsed.Web.TerminalURL != nil {
		cfg.TerminalURL = strings.TrimSpace(*parsed.Web.TerminalURL)
	}
	if parsed.Web.OpenBrowser != nil {
		cfg.OpenBrowser = *parsed.Web.OpenBrowser
	}
	if parsed.Web.Terminal.Enabled != nil {
		cfg.TerminalEnabled = *parsed.Web.Terminal.Enabled
	}
	if parsed.Web.Terminal.CWD != nil && strings.TrimSpace(*parsed.Web.Terminal.CWD) != "" {
		cfg.CWD = strings.TrimSpace(*parsed.Web.Terminal.CWD)
	}
	if parsed.Web.Terminal.Ttyd != nil && strings.TrimSpace(*parsed.Web.Terminal.Ttyd) != "" {
		cfg.Ttyd = strings.TrimSpace(*parsed.Web.Terminal.Ttyd)
	}
	if parsed.Web.Terminal.MaxClients != nil {
		cfg.MaxClients = *parsed.Web.Terminal.MaxClients
	}
	if parsed.Web.Terminal.FontFamily != nil {
		cfg.FontFamily = *parsed.Web.Terminal.FontFamily
	}
	if parsed.Web.Terminal.FontSize != nil {
		cfg.FontSize = *parsed.Web.Terminal.FontSize
	}
	if parsed.Web.Terminal.FontWeight != nil {
		cfg.FontWeight = *parsed.Web.Terminal.FontWeight
	}
	if parsed.Web.Terminal.FontWeightBold != nil {
		cfg.FontWeightBold = *parsed.Web.Terminal.FontWeightBold
	}
	if parsed.Web.Terminal.HerdrArgs != nil {
		cfg.HerdrArgs = append([]string(nil), parsed.Web.Terminal.HerdrArgs...)
	}
	return nil
}

func resolveDerivedPaths(cfg *Config, getenv func(string) string, deliverBinExplicit bool) {
	superDir := cfg.SuperHome
	if abs, err := filepath.Abs(superDir); err == nil {
		superDir = abs
		cfg.SuperHome = abs
	}

	if v := strings.TrimSpace(getenv(superThreadsEnvVar)); v != "" {
		cfg.ThreadsFile = filepath.Clean(v)
	} else if cfg.ThreadsFile == "" {
		cfg.ThreadsFile = filepath.Join(superDir, "state", "threads.json")
	}

	if v := strings.TrimSpace(getenv(superStatuslineEnvVar)); v != "" {
		cfg.StatuslineFile = filepath.Clean(v)
	} else if cfg.StatuslineFile == "" {
		cfg.StatuslineFile = filepath.Join(superDir, "state", "super-statusline.json")
	}

	if v := strings.TrimSpace(getenv(superClaudeStatuslineEnvVar)); v != "" {
		cfg.ClaudeStatuslineFile = filepath.Clean(v)
	} else if cfg.ClaudeStatuslineFile == "" {
		cfg.ClaudeStatuslineFile = filepath.Join(superDir, "state", "claude-statusline.json")
	}

	if v := strings.TrimSpace(getenv(superQuotaCacheEnvVar)); v != "" {
		cfg.QuotaCacheFile = filepath.Clean(v)
	} else if cfg.QuotaCacheFile == "" {
		cfg.QuotaCacheFile = filepath.Join(superDir, "state", "quota-cache.json")
	}

	homeDir := resolveHomeDir(getenv)
	if !cfg.NoDeliver && !deliverBinExplicit &&
		strings.TrimSpace(getenv(superAllowTmpDeliverEnv)) != "1" &&
		isIsolatedTempWorkspace(superDir, homeDir) {
		cfg.NoDeliver = true
		cfg.DeliverBin = ""
	}
	if cfg.NoDeliver {
		cfg.DeliverBin = ""
	} else if cfg.DeliverBin == "" {
		cfg.DeliverBin = detectDeliverBin(superDir)
	}
	if cfg.TeamBin == "" {
		cfg.TeamBin = detectTeamBin(superDir)
	}
	if strings.TrimSpace(cfg.AgyBin) == "" {
		cfg.AgyBin = "agy"
	}
	if strings.TrimSpace(cfg.ClaudeBin) == "" {
		cfg.ClaudeBin = "claude"
	}
	if strings.TrimSpace(cfg.ClaudeHome) == "" {
		if home := strings.TrimSpace(getenv("HOME")); home != "" {
			cfg.ClaudeHome = filepath.Join(filepath.Clean(home), ".claude")
		} else if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
			cfg.ClaudeHome = filepath.Join(filepath.Clean(home), ".claude")
		}
	}

	if v := strings.TrimSpace(getenv(superUploadDirEnv)); v != "" {
		cfg.UploadDir = filepath.Clean(v)
	} else if cfg.UploadDir == "" {
		cfg.UploadDir = filepath.Join(superDir, "threads", "uploads")
	}

	// Report roots.
	var reportRoots []string
	if envRoots := strings.TrimSpace(getenv(superReportRootsEnv)); envRoots != "" {
		for _, part := range filepath.SplitList(envRoots) {
			if p := strings.TrimSpace(part); p != "" {
				reportRoots = append(reportRoots, filepath.Clean(p))
			}
		}
	}
	if len(reportRoots) == 0 {
		reportRoots = []string{
			filepath.Join(superDir, "threads"),
			filepath.Join(superDir, "context"),
		}
	}
	cfg.AllowedReportRoots = dedupePaths(reportRoots)

	// Image roots: explicit SUPER_IMAGE_ROOTS, else reportRoots + ExtraImageRoots.
	var imageRoots []string
	if envImageRoots := strings.TrimSpace(getenv(superImageRootsEnv)); envImageRoots != "" {
		for _, part := range filepath.SplitList(envImageRoots) {
			if p := strings.TrimSpace(part); p != "" {
				imageRoots = append(imageRoots, filepath.Clean(p))
			}
		}
	} else {
		imageRoots = append(imageRoots, cfg.AllowedReportRoots...)
		for _, extra := range cfg.ExtraImageRoots {
			extra = strings.TrimSpace(extra)
			if extra == "" {
				continue
			}
			if !filepath.IsAbs(extra) {
				extra = filepath.Join(superDir, extra)
			}
			imageRoots = append(imageRoots, filepath.Clean(extra))
		}
	}

	// Always ensure UploadDir is covered by AllowedImageRoots so overriding
	// SUPER_REPORT_ROOTS never breaks image uploads with HTTP 500.
	imageRoots = ensureUploadDirAllowed(imageRoots, cfg.UploadDir)
	cfg.AllowedImageRoots = dedupePaths(imageRoots)
}

func isDisabledSentinel(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "none", "disabled":
		return true
	default:
		return false
	}
}

func isTruthyEnvValue(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

func resolveHomeDir(getenv func(string) string) string {
	if getenv != nil {
		if home := strings.TrimSpace(getenv("HOME")); home != "" {
			return filepath.Clean(home)
		}
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Clean(home)
	}
	return ""
}

func resolvePathBestEffort(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	p = filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(resolved)
	}
	var tail []string
	cur := p
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, resolved)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Clean(filepath.Join(parts...))
		}
	}
}

func tempRootDirs() []string {
	var raw []string
	if td := strings.TrimSpace(os.TempDir()); td != "" {
		raw = append(raw, td)
	}
	raw = append(raw, "/tmp")
	var roots []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		p = filepath.Clean(p)
		if p == "/" || p == "." {
			return
		}
		for _, existing := range roots {
			if existing == p {
				return
			}
		}
		roots = append(roots, p)
	}
	for _, r := range raw {
		add(r)
		if resolved := resolvePathBestEffort(r); resolved != "" {
			add(resolved)
		}
	}
	return roots
}

func isPathInTempDir(p string) bool {
	p = strings.TrimSpace(p)
	if p == "" {
		return false
	}
	abs := p
	if a, err := filepath.Abs(p); err == nil {
		abs = a
	}
	abs = filepath.Clean(abs)
	resolved := resolvePathBestEffort(abs)

	for _, root := range tempRootDirs() {
		if abs == root || isPathWithinRoot(root, abs) {
			return true
		}
		if resolved != "" && (resolved == root || isPathWithinRoot(root, resolved)) {
			return true
		}
	}
	return false
}

// isIsolatedTempWorkspace reports whether superDir resolves inside the system temp
// directory (or /tmp) while homeDir does not. Such workspaces are isolated test/E2E
// sandboxes and must not implicitly invoke host panel-deliver or scan host Herdr sockets.
func isIsolatedTempWorkspace(superDir, homeDir string) bool {
	if !isPathInTempDir(superDir) {
		return false
	}
	if strings.TrimSpace(homeDir) != "" && isPathInTempDir(homeDir) {
		return false
	}
	return true
}

func detectDeliverBin(superDir string) string {
	if exe, err := os.Executable(); err == nil && exe != "" {
		sibling := filepath.Join(filepath.Dir(exe), "panel-deliver")
		if info, statErr := os.Stat(sibling); statErr == nil && !info.IsDir() {
			return sibling
		}
	}
	return filepath.Join(superDir, "bin", "panel-deliver")
}

func detectTeamBin(superDir string) string {
	if exe, err := os.Executable(); err == nil && exe != "" {
		candidates := []string{exe}
		if realExe, err := filepath.EvalSymlinks(exe); err == nil && realExe != "" && realExe != exe {
			candidates = append(candidates, realExe)
		}
		for _, exePath := range candidates {
			sibling := filepath.Join(filepath.Dir(exePath), "team")
			if info, statErr := os.Stat(sibling); statErr == nil && !info.IsDir() {
				return sibling
			}
		}
	}
	superTeam := filepath.Join(superDir, "bin", "team")
	if info, statErr := os.Stat(superTeam); statErr == nil && !info.IsDir() {
		return superTeam
	}
	if wd, err := os.Getwd(); err == nil && wd != "" {
		repoTeam := filepath.Join(wd, "bin", "team")
		if info, statErr := os.Stat(repoTeam); statErr == nil && !info.IsDir() {
			return repoTeam
		}
	}
	return superTeam
}

func ensureUploadDirAllowed(roots []string, uploadDir string) []string {
	cleanUpload := filepath.Clean(strings.TrimSpace(uploadDir))
	if uploadDir == "" || !filepath.IsAbs(cleanUpload) || cleanUpload == "/" {
		return roots
	}
	for _, root := range roots {
		cleanRoot := filepath.Clean(root)
		if cleanRoot == cleanUpload || isPathWithinRoot(cleanRoot, cleanUpload) {
			return roots
		}
	}
	return append(roots, cleanUpload)
}

func dedupePaths(paths []string) []string {
	seen := make(map[string]bool, len(paths))
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		clean := filepath.Clean(p)
		if !seen[clean] {
			seen[clean] = true
			out = append(out, clean)
		}
	}
	return out
}

func normalizeBasePath(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "/" {
		return "", nil
	}
	if !strings.HasPrefix(s, "/") {
		return "", fmt.Errorf("--base-path must start with '/': %q", raw)
	}
	if strings.ContainsAny(s, "?#\x00\r\n") {
		return "", fmt.Errorf("invalid --base-path %q", raw)
	}
	for _, seg := range strings.Split(s, "/") {
		if seg == "." || seg == ".." {
			return "", fmt.Errorf("--base-path cannot contain relative segments: %q", raw)
		}
	}
	s = strings.TrimRight(s, "/")
	if s == "" {
		return "", nil
	}
	return s, nil
}

// Validate checks that the configuration is coherent and safe to run.
func (c Config) Validate() error {
	host, portText, err := net.SplitHostPort(c.Listen)
	if err != nil {
		return fmt.Errorf("invalid --listen %q: %w", c.Listen, err)
	}
	if host == "" {
		return errors.New("--listen must include an explicit host")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 0 || port > 65535 {
		return fmt.Errorf("invalid port in --listen %q", c.Listen)
	}
	if _, err := normalizeBasePath(c.BasePath); err != nil {
		return err
	}
	switch c.AuthMode {
	case "local", "none":
	case "form":
		hasFile := strings.TrimSpace(c.CredentialFile) != ""
		hasEnvCreds := c.Username != "" && c.Password != ""
		if !hasFile && !hasEnvCreds {
			return errors.New("--credential-file (or SUPER_WEB_USERNAME/SUPER_WEB_PASSWORD or HERDR_TTY_USERNAME/HERDR_TTY_PASSWORD) is required for --auth form")
		}
		if strings.TrimSpace(c.SessionKeyFile) == "" {
			return errors.New("--session-key-file is required for --auth form")
		}
	default:
		return fmt.Errorf("--auth must be local, form, or none (got %q)", c.AuthMode)
	}
	if c.SessionTTL <= 0 {
		return errors.New("--session-ttl must be positive")
	}
	if (c.TLSCert == "") != (c.TLSKey == "") {
		return errors.New("--tls-cert and --tls-key must be set together")
	}
	if c.TerminalEnabled {
		if c.AuthMode == "local" && !isLoopbackRemoteAddr(host) {
			return errors.New("--auth local with --terminal requires a loopback --listen address")
		}
		if err := c.TerminalConfig().Validate(); err != nil {
			return err
		}
	}
	return nil
}

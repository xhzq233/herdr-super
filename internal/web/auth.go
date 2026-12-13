package web

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	sessionCookieName        = "super_web_session"
	legacyTerminalCookieName = "herdr_tty_session"
)

var loginTemplate = template.Must(template.New("login").Parse(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width,initial-scale=1,viewport-fit=cover">
  <meta name="color-scheme" content="dark">
  <meta name="theme-color" content="#111419">
  <link rel="manifest" href="{{.ManifestPath}}">
  <link rel="apple-touch-icon" href="{{.IconPath}}">
  <meta name="apple-mobile-web-app-capable" content="yes">
  <meta name="mobile-web-app-capable" content="yes">
  <meta name="apple-mobile-web-app-status-bar-style" content="black">
  <title>{{.Title}} · Sign in</title>
  <style>
    :root { color-scheme: dark; background: #111419; font: 16px/1.5 ui-sans-serif,-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif; }
    * { box-sizing: border-box; }
    body { min-height: 100dvh; margin: 0; display: grid; place-items: center; padding: 24px; background: #111419; color: #e6e9ef; }
    .sv-edge { position: fixed; top: 0; left: 0; right: 0; height: 12px; pointer-events: none; background-color: #111419; }
    main { width: min(100%, 360px); }
    h1 { margin: 0 0 6px; font-size: 24px; letter-spacing: -.02em; }
    p { margin: 0 0 22px; color: #9399a8; }
    label { display: block; margin: 14px 0 6px; font-size: 13px; color: #b5bac8; }
    input,button { width: 100%; min-height: 44px; border-radius: 8px; font: inherit; }
    input { border: 1px solid #303544; padding: 10px 12px; background: #161b24; color: inherit; outline: none; }
    input:focus { border-color: #60a5fa; box-shadow: 0 0 0 3px #60a5fa22; }
    button { margin-top: 20px; border: 0; background: #60a5fa; color: #0b1020; font-weight: 700; cursor: pointer; }
    .error { margin: 0 0 14px; padding: 10px 12px; border: 1px solid #f8717155; border-radius: 8px; color: #fca5a5; background: #f8717111; }
  </style>
</head>
<body>
  <div class="sv-edge" aria-hidden="true"></div>
  <main>
    <h1>{{.Title}}</h1>
    <p>Sign in to open the Super board.</p>
    {{if .Error}}<div class="error" role="alert">{{.Error}}</div>{{end}}
    <form id="login-form" method="post" action="{{.LoginPath}}">
      {{if .Next}}<input type="hidden" name="next" value="{{.Next}}">{{end}}
      <label for="username">Username</label>
      <input id="username" name="username" autocomplete="username" autocapitalize="none" required autofocus>
      <label for="password">Password</label>
      <input id="password" name="password" type="password" autocomplete="current-password" required>
      <button type="submit">Sign in</button>
    </form>
  </main>
  <script>
    (() => {
      const isTouch =
        navigator.maxTouchPoints > 0 ||
        window.matchMedia?.("(pointer: coarse)").matches === true;
      if (!isTouch) return;

      const form = document.getElementById("login-form");
      form.addEventListener("submit", (event) => {
        event.preventDefault();
        if (form.dataset.submitting === "true") return;
        form.dataset.submitting = "true";
        form.querySelector('button[type="submit"]').disabled = true;
        document.activeElement?.blur();
        window.scrollTo(0, 0);
        window.setTimeout(() => HTMLFormElement.prototype.submit.call(form), 250);
      });
    })();
  </script>
</body>
</html>`))

type credentialEntry struct {
	usernameHash [sha256.Size]byte
	secret       string
}

type authenticator struct {
	entries []credentialEntry
	secret  []byte
	ttl     time.Duration
	now     func() time.Time
}

func newAuthenticator(cfg Config) (*authenticator, error) {
	entries, err := loadCredentials(cfg)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, errors.New("no credentials configured for --auth form")
	}

	secret, err := loadOrCreateSessionKey(cfg.SessionKeyFile)
	if err != nil {
		return nil, err
	}
	ttl := cfg.SessionTTL
	if ttl <= 0 {
		ttl = 30 * 24 * time.Hour
	}
	return &authenticator{
		entries: entries,
		secret:  secret,
		ttl:     ttl,
		now:     time.Now,
	}, nil
}

func loadCredentials(cfg Config) ([]credentialEntry, error) {
	if path := strings.TrimSpace(cfg.CredentialFile); path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read credential file: %w", err)
		}
		var entries []credentialEntry
		for lineNum, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			user, secret, ok := strings.Cut(line, ":")
			if !ok || user == "" || secret == "" {
				return nil, fmt.Errorf("credential file line %d: expected user:secret", lineNum+1)
			}
			entries = append(entries, credentialEntry{
				usernameHash: sha256.Sum256([]byte(user)),
				secret:       secret,
			})
		}
		if len(entries) == 0 {
			return nil, fmt.Errorf("credential file %s contains no entries", path)
		}
		return entries, nil
	}
	if cfg.Username != "" && cfg.Password != "" {
		return []credentialEntry{{
			usernameHash: sha256.Sum256([]byte(cfg.Username)),
			secret:       cfg.Password,
		}}, nil
	}
	return nil, nil
}

func loadOrCreateSessionKey(path string) ([]byte, error) {
	secret := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, secret); err != nil {
		return nil, fmt.Errorf("generate session secret: %w", err)
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return secret, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create session key directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		_, err = file.Write(secret)
		closeErr := file.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			return nil, fmt.Errorf("write session key file: %w", err)
		}
		return secret, nil
	}
	if !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("session key file: %w", err)
	}
	existing, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read session key file: %w", err)
	}
	if len(existing) == 32 {
		return existing, nil
	}
	trimmed := strings.TrimSpace(string(existing))
	if len(trimmed) == 64 {
		decoded, decErr := hex.DecodeString(trimmed)
		if decErr == nil && len(decoded) == 32 {
			return decoded, nil
		}
	}
	return nil, fmt.Errorf("session key file must contain 32 raw bytes or 64 hex characters")
}

func (auth *authenticator) credentialsMatch(username, password string) bool {
	gotUser := sha256.Sum256([]byte(username))
	matched := 0
	for _, entry := range auth.entries {
		userOK := subtle.ConstantTimeCompare(gotUser[:], entry.usernameHash[:])
		passOK := 0
		if verifySecret(entry.secret, password) {
			passOK = 1
		}
		matched |= userOK & passOK
	}
	return matched == 1
}

// verifySecret checks plaintext ("user:password"), "sha256$<hex>",
// "pbkdf2-sha256$<iter>$<salt>$<hash>", and "pbkdf2:sha256:<iter>$<salt>$<hash>".
func verifySecret(stored, password string) bool {
	if strings.HasPrefix(stored, "sha256$") {
		wantHex := strings.TrimPrefix(stored, "sha256$")
		want, err := hex.DecodeString(wantHex)
		if err != nil || len(want) != sha256.Size {
			return false
		}
		got := sha256.Sum256([]byte(password))
		return subtle.ConstantTimeCompare(got[:], want) == 1
	}
	if strings.HasPrefix(stored, "pbkdf2-sha256$") {
		parts := strings.Split(stored, "$")
		if len(parts) != 4 {
			return false
		}
		return verifyPBKDF2SHA256(parts[1], parts[2], parts[3], password)
	}
	if strings.HasPrefix(stored, "pbkdf2:sha256:") {
		rest := strings.TrimPrefix(stored, "pbkdf2:sha256:")
		parts := strings.Split(rest, "$")
		if len(parts) != 3 {
			return false
		}
		return verifyPBKDF2SHA256(parts[0], parts[1], parts[2], password)
	}
	want := sha256.Sum256([]byte(stored))
	got := sha256.Sum256([]byte(password))
	return subtle.ConstantTimeCompare(got[:], want[:]) == 1
}

func verifyPBKDF2SHA256(iterStr, saltStr, hashStr, password string) bool {
	iter, err := strconv.Atoi(iterStr)
	if err != nil || iter < 1 || iter > 5_000_000 {
		return false
	}
	want, err := decodeFlexibleBytes(hashStr)
	if err != nil || len(want) == 0 || len(want) > 128 {
		return false
	}
	salt, err := decodeFlexibleBytes(saltStr)
	if err != nil {
		salt = []byte(saltStr)
	}
	got := pbkdf2HMACSHA256([]byte(password), salt, iter, len(want))
	return subtle.ConstantTimeCompare(got, want) == 1
}

func decodeFlexibleBytes(s string) ([]byte, error) {
	if len(s)%2 == 0 {
		if b, err := hex.DecodeString(s); err == nil {
			return b, nil
		}
	}
	for _, enc := range []*base64.Encoding{
		base64.RawStdEncoding,
		base64.StdEncoding,
		base64.RawURLEncoding,
		base64.URLEncoding,
	} {
		if b, err := enc.DecodeString(s); err == nil {
			return b, nil
		}
	}
	return nil, errors.New("invalid encoding")
}

// pbkdf2HMACSHA256 implements RFC 2898 PBKDF2 with HMAC-SHA256 using Go stdlib only.
func pbkdf2HMACSHA256(password, salt []byte, iter, keyLen int) []byte {
	const hashLen = sha256.Size
	numBlocks := (keyLen + hashLen - 1) / hashLen
	dk := make([]byte, 0, numBlocks*hashLen)
	var blockIdx [4]byte
	for block := 1; block <= numBlocks; block++ {
		binary.BigEndian.PutUint32(blockIdx[:], uint32(block))
		prf := hmac.New(sha256.New, password)
		_, _ = prf.Write(salt)
		_, _ = prf.Write(blockIdx[:])
		u := prf.Sum(nil)
		out := append([]byte(nil), u...)
		for i := 1; i < iter; i++ {
			prf.Reset()
			_, _ = prf.Write(u)
			u = prf.Sum(u[:0])
			for j := range out {
				out[j] ^= u[j]
			}
		}
		dk = append(dk, out...)
	}
	return dk[:keyLen]
}

func (auth *authenticator) token() string {
	expires := auth.now().Add(auth.ttl).Unix()
	payload := strconv.FormatInt(expires, 10)
	mac := hmac.New(sha256.New, auth.secret)
	_, _ = mac.Write([]byte(payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (auth *authenticator) validToken(token string) bool {
	payload, encodedSignature, ok := strings.Cut(token, ".")
	if !ok {
		return false
	}
	expires, err := strconv.ParseInt(payload, 10, 64)
	if err != nil || !auth.now().Before(time.Unix(expires, 0)) {
		return false
	}
	signature, err := base64.RawURLEncoding.DecodeString(encodedSignature)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, auth.secret)
	_, _ = mac.Write([]byte(payload))
	return hmac.Equal(signature, mac.Sum(nil))
}

func (auth *authenticator) authenticated(request *http.Request) bool {
	if cookie, err := request.Cookie(sessionCookieName); err == nil && auth.validToken(cookie.Value) {
		return true
	}
	if cookie, err := request.Cookie(legacyTerminalCookieName); err == nil && auth.validToken(cookie.Value) {
		return true
	}
	return false
}

func (auth *authenticator) setCookie(writer http.ResponseWriter, request *http.Request) {
	expires := auth.now().Add(auth.ttl)
	http.SetCookie(writer, &http.Cookie{
		Name:     sessionCookieName,
		Value:    auth.token(),
		Path:     "/",
		Expires:  expires,
		MaxAge:   int(auth.ttl.Seconds()),
		HttpOnly: true,
		Secure:   request.TLS != nil || strings.EqualFold(request.Header.Get("X-Forwarded-Proto"), "https"),
		SameSite: http.SameSiteLaxMode,
	})
}

func clearSessionCookie(writer http.ResponseWriter, request *http.Request) {
	secure := request.TLS != nil || strings.EqualFold(request.Header.Get("X-Forwarded-Proto"), "https")
	for _, name := range []string{sessionCookieName, legacyTerminalCookieName} {
		http.SetCookie(writer, &http.Cookie{
			Name:     name,
			Path:     "/",
			MaxAge:   -1,
			HttpOnly: true,
			Secure:   secure,
			SameSite: http.SameSiteLaxMode,
		})
	}
}

type loginPageData struct {
	Title        string
	LoginPath    string
	ManifestPath string
	IconPath     string
	Next         string
	Error        string
}

func serveLoginPage(writer http.ResponseWriter, status int, cfg Config, loginPath, next, message string) {
	prefix := cfg.BasePrefix()
	if strings.TrimSpace(loginPath) == "" {
		loginPath = prefix + "/login"
	}
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.WriteHeader(status)
	_ = loginTemplate.Execute(writer, loginPageData{
		Title:        cfg.Title,
		LoginPath:    loginPath,
		ManifestPath: prefix + "/manifest.webmanifest",
		IconPath:     prefix + "/icon-180.png",
		Next:         next,
		Error:        message,
	})
}

// safeNextPath validates a relative redirect target (must start with a single
// "/", not "//", and contain no control characters, backslashes, scheme, or host).
func safeNextPath(raw, fallback string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return fallback
	}
	if strings.ContainsAny(raw, "\r\n\x00\\") {
		return fallback
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" || !strings.HasPrefix(parsed.Path, "/") {
		return fallback
	}
	return raw
}

func isWebSocket(request *http.Request) bool {
	return strings.EqualFold(request.Header.Get("Upgrade"), "websocket") &&
		headerContainsToken(request.Header.Get("Connection"), "upgrade")
}

func headerContainsToken(header, token string) bool {
	for _, part := range strings.Split(header, ",") {
		if strings.EqualFold(strings.TrimSpace(part), token) {
			return true
		}
	}
	return false
}

func isLoopbackRemoteAddr(remoteAddr string) bool {
	host := strings.TrimSpace(remoteAddr)
	if host == "" {
		return false
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	if beforeZone, _, found := strings.Cut(host, "%"); found {
		host = beforeZone
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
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

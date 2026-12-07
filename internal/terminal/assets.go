package terminal

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
)

const (
	// MobileJavaScriptPath is the injected mobile terminal enhancement script.
	MobileJavaScriptPath = "/_herdr/mobile.js"
	// MobileCSSPath is the injected mobile terminal stylesheet.
	MobileCSSPath = "/_herdr/mobile.css"
	// FilesJavaScriptPath is the injected terminal file browser script.
	FilesJavaScriptPath = "/_herdr/files.js"
	// GeometryJavaScriptPath is the on-demand geometry diagnostics script.
	GeometryJavaScriptPath = "/_herdr/geometry.js"
	// SuperEntryJSPath is the Super board link & badge script on the terminal page.
	SuperEntryJSPath = "/_herdr/super-entry.js"
	// FontURLPrefix is the URL prefix for JetBrains Mono woff2 assets referenced by mobile.css.
	FontURLPrefix = "/_herdr/fonts/jbmono-2.304/"
	// FontRegularPath is the preloaded JetBrains Mono Regular woff2 asset path.
	FontRegularPath = FontURLPrefix + "JetBrainsMono-Regular.woff2"

	geometryEnvVar = "HERDR_TTY_GEOMETRY"
	maxHTMLSize    = 4 << 20

	mobileHeadPrefix = `<meta name="viewport" content="width=device-width,initial-scale=1,maximum-scale=1,viewport-fit=cover" data-herdr-tty-mobile><meta name="color-scheme" content="dark"><meta name="theme-color" content="#000000">` + pwaHead + `<link rel="preload" as="font" type="font/woff2" href="` + FontRegularPath + `" crossorigin><link rel="stylesheet" href="/_herdr/mobile.css">` + topEdgeScript
	// iOS 26 Home Screen apps blur the top edge, and the terminal rows under
	// it, unless a fixed, full-width, opaque bar sits there. This invisible
	// band (.herdr-edge in mobile.css) is that bar from the first frame. It
	// hangs off <html> because ttyd's renderer owns <body>.
	topEdgeScript     = `<script>document.documentElement.appendChild(Object.assign(document.createElement("div"),{className:"herdr-edge"})).setAttribute("aria-hidden","true")</script>`
	geometryScriptTag = `<script defer src="/_herdr/geometry.js"></script>`
	mobileHeadSuffix  = `<script defer src="/_herdr/mobile.js"></script><script defer src="/_herdr/files.js"></script><script defer src="/_herdr/super-entry.js"></script>`
)

// FontLookup resolves an embedded web font file (e.g. "JetBrainsMono-Regular.woff2")
// from the host package so font binaries are embedded only once per binary.
type FontLookup func(name string) []byte

//go:embed web/mobile.js
var mobileJavaScript []byte

//go:embed web/mobile.css
var mobileCSS []byte

//go:embed web/files.js
var filesJavaScript []byte

//go:embed web/geometry.js
var geometryJavaScript []byte

//go:embed web/super-entry.js
var superEntryJavaScript []byte

type cachedAsset struct {
	raw     []byte
	gzipped []byte
	etag    string
}

func newCachedAsset(raw []byte) cachedAsset {
	sum := sha256.Sum256(raw)
	return cachedAsset{
		raw:     raw,
		gzipped: gzipBytes(raw),
		etag:    fmt.Sprintf(`"%x"`, sum[:16]),
	}
}

func gzipBytes(raw []byte) []byte {
	var buf bytes.Buffer
	writer, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil
	}
	if _, err := writer.Write(raw); err != nil {
		return nil
	}
	if err := writer.Close(); err != nil {
		return nil
	}
	return buf.Bytes()
}

var (
	mobileJSAsset     = newCachedAsset(mobileJavaScript)
	mobileCSSAsset    = newCachedAsset(mobileCSS)
	filesJSAsset      = newCachedAsset(filesJavaScript)
	geometryJSAsset   = newCachedAsset(geometryJavaScript)
	superEntryJSAsset = newCachedAsset(superEntryJavaScript)
)

type htmlDeliveryKey struct{}

type htmlDelivery struct {
	acceptGzip      bool
	ifNoneMatch     string
	includeGeometry bool
}

// WithHTMLDelivery captures the original client Accept-Encoding, If-None-Match,
// and geometry toggle in the request context before ReverseProxy strips them.
func WithHTMLDelivery(request *http.Request) *http.Request {
	delivery := htmlDelivery{
		acceptGzip:      acceptsGzip(request.Header.Get("Accept-Encoding")),
		ifNoneMatch:     request.Header.Get("If-None-Match"),
		includeGeometry: geometryEnabled(request),
	}
	return request.WithContext(context.WithValue(request.Context(), htmlDeliveryKey{}, delivery))
}

func geometryEnabled(request *http.Request) bool {
	if request != nil && request.URL != nil {
		switch strings.ToLower(strings.TrimSpace(request.URL.Query().Get("geometry"))) {
		case "1", "true", "on":
			return true
		case "0", "false", "off":
			return false
		}
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv(geometryEnvVar))) {
	case "1", "true", "on":
		return true
	default:
		return false
	}
}

func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		encoding, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(encoding), "gzip") {
			continue
		}
		if params == "" {
			return true
		}
		rejected := false
		for _, param := range strings.Split(params, ";") {
			key, val, ok := strings.Cut(strings.TrimSpace(param), "=")
			if ok && strings.EqualFold(strings.TrimSpace(key), "q") {
				q, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
				if err == nil && q <= 0 {
					rejected = true
				}
			}
		}
		if !rejected {
			return true
		}
	}
	return false
}

func etagMatches(ifNoneMatch, etag string) bool {
	if ifNoneMatch == "" || etag == "" {
		return false
	}
	target := strings.TrimPrefix(etag, "W/")
	for _, candidate := range strings.Split(ifNoneMatch, ",") {
		candidate = strings.TrimSpace(candidate)
		if candidate == "*" || strings.TrimPrefix(candidate, "W/") == target {
			return true
		}
	}
	return false
}

// ServeFontAsset serves /_herdr/fonts/jbmono-2.304/*.woff2 using lookup so web
// fonts are embedded only once in internal/web without binary duplication.
// Call this before form auth: Safari/iOS standalone PWAs fetch CORS font
// preloads and @font-face assets without session cookies.
func ServeFontAsset(writer http.ResponseWriter, request *http.Request, lookup FontLookup) bool {
	name, ok := strings.CutPrefix(request.URL.Path, FontURLPrefix)
	if !ok || name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." || lookup == nil {
		return false
	}
	data := lookup(name)
	if len(data) == 0 {
		return false
	}
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		writer.Header().Set("Allow", "GET, HEAD")
		writer.WriteHeader(http.StatusMethodNotAllowed)
		return true
	}
	sum := sha256.Sum256(data)
	etag := fmt.Sprintf(`"%x"`, sum[:16])
	writer.Header().Set("Content-Type", "font/woff2")
	writer.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	writer.Header().Set("ETag", etag)
	if etagMatches(request.Header.Get("If-None-Match"), etag) {
		writer.WriteHeader(http.StatusNotModified)
		return true
	}
	writer.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if request.Method != http.MethodHead {
		_, _ = writer.Write(data)
	}
	return true
}

// ServeAsset serves /_herdr/{mobile.js,mobile.css,files.js,geometry.js,super-entry.js}.
func ServeAsset(writer http.ResponseWriter, request *http.Request) bool {
	var asset *cachedAsset
	var contentType string
	switch request.URL.Path {
	case MobileJavaScriptPath:
		contentType = "text/javascript; charset=utf-8"
		asset = &mobileJSAsset
	case MobileCSSPath:
		contentType = "text/css; charset=utf-8"
		asset = &mobileCSSAsset
	case FilesJavaScriptPath:
		contentType = "text/javascript; charset=utf-8"
		asset = &filesJSAsset
	case GeometryJavaScriptPath:
		contentType = "text/javascript; charset=utf-8"
		asset = &geometryJSAsset
	case SuperEntryJSPath:
		contentType = "text/javascript; charset=utf-8"
		asset = &superEntryJSAsset
	default:
		return false
	}
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		writer.Header().Set("Allow", "GET, HEAD")
		writer.WriteHeader(http.StatusMethodNotAllowed)
		return true
	}
	writer.Header().Set("Content-Type", contentType)
	writer.Header().Set("Cache-Control", "no-cache")
	writer.Header().Set("ETag", asset.etag)
	writer.Header().Set("Vary", "Accept-Encoding")
	if etagMatches(request.Header.Get("If-None-Match"), asset.etag) {
		writer.WriteHeader(http.StatusNotModified)
		return true
	}
	content := asset.raw
	if len(asset.gzipped) > 0 && acceptsGzip(request.Header.Get("Accept-Encoding")) {
		writer.Header().Set("Content-Encoding", "gzip")
		content = asset.gzipped
	}
	writer.Header().Set("Content-Length", strconv.Itoa(len(content)))
	if request.Method != http.MethodHead {
		_, _ = writer.Write(content)
	}
	return true
}

type htmlCacheKey struct {
	rawHash         [32]byte
	includeGeometry bool
}

var (
	htmlCacheMu sync.Mutex
	htmlCache   = map[htmlCacheKey]cachedAsset{}
)

func buildInjectedHTML(body []byte, includeGeometry bool) cachedAsset {
	key := htmlCacheKey{
		rawHash:         sha256.Sum256(body),
		includeGeometry: includeGeometry,
	}
	htmlCacheMu.Lock()
	if cached, ok := htmlCache[key]; ok {
		htmlCacheMu.Unlock()
		return cached
	}
	htmlCacheMu.Unlock()

	head := mobileHeadPrefix
	if includeGeometry {
		head += geometryScriptTag
	}
	head += mobileHeadSuffix

	out := body
	if !bytes.Contains(body, []byte("data-herdr-tty-mobile")) {
		marker := []byte("</head>")
		if position := bytes.LastIndex(bytes.ToLower(body), marker); position >= 0 {
			injected := make([]byte, 0, len(body)+len(head))
			injected = append(injected, body[:position]...)
			injected = append(injected, head...)
			injected = append(injected, body[position:]...)
			out = injected
		}
	}
	entry := newCachedAsset(out)

	htmlCacheMu.Lock()
	if len(htmlCache) >= 8 {
		clear(htmlCache)
	}
	htmlCache[key] = entry
	htmlCacheMu.Unlock()
	return entry
}

// InjectMobileAssets is a ReverseProxy ModifyResponse hook that injects the
// mobile viewport, PWA tags, font preload, CSS, and scripts into ttyd's HTML.
func InjectMobileAssets(response *http.Response) error {
	if response.StatusCode != http.StatusOK || !strings.HasPrefix(strings.ToLower(response.Header.Get("Content-Type")), "text/html") {
		return nil
	}
	if response.Header.Get("Content-Encoding") != "" {
		return fmt.Errorf("cannot inject mobile assets into encoded HTML")
	}

	body, err := io.ReadAll(io.LimitReader(response.Body, maxHTMLSize+1))
	if err != nil {
		return fmt.Errorf("read ttyd HTML: %w", err)
	}
	_ = response.Body.Close()
	if len(body) > maxHTMLSize {
		return fmt.Errorf("ttyd HTML exceeds %d bytes", maxHTMLSize)
	}

	delivery := htmlDelivery{includeGeometry: geometryEnabled(response.Request)}
	if response.Request != nil {
		if stored, ok := response.Request.Context().Value(htmlDeliveryKey{}).(htmlDelivery); ok {
			delivery = stored
		} else {
			delivery.acceptGzip = acceptsGzip(response.Request.Header.Get("Accept-Encoding"))
			delivery.ifNoneMatch = response.Request.Header.Get("If-None-Match")
		}
	}

	entry := buildInjectedHTML(body, delivery.includeGeometry)
	response.Header.Set("ETag", entry.etag)
	response.Header.Set("Cache-Control", "no-cache")
	response.Header.Set("Vary", "Accept-Encoding")
	response.Header.Del("Last-Modified")

	if etagMatches(delivery.ifNoneMatch, entry.etag) {
		response.StatusCode = http.StatusNotModified
		response.Status = "304 Not Modified"
		response.Body = http.NoBody
		response.ContentLength = 0
		response.Header.Del("Content-Length")
		response.Header.Del("Content-Type")
		response.Header.Del("Content-Encoding")
		return nil
	}

	content := entry.raw
	if delivery.acceptGzip && len(entry.gzipped) > 0 {
		response.Header.Set("Content-Encoding", "gzip")
		content = entry.gzipped
	}
	response.Body = io.NopCloser(bytes.NewReader(content))
	response.ContentLength = int64(len(content))
	response.Header.Set("Content-Length", strconv.Itoa(len(content)))
	return nil
}

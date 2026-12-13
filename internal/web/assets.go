package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"image"
	"image/color"
	"image/png"
	"math"
	"net/http"
	"strconv"
	"strings"
)

//go:embed assets/super.html assets/super.css assets/super-stream.css assets/super-core.js assets/super.js assets/super-mermaid.js assets/mermaid-frame.js assets/vendor/mermaid-12.4.1.min.js assets/fonts/*.woff2
var assetsFS embed.FS

const immutableAssetCacheControl = "public, max-age=31536000, immutable"

type cachedAsset struct {
	raw       []byte
	gzipped   []byte
	etag      string
	hashToken string
}

func newCachedAsset(raw []byte) cachedAsset {
	sum := sha256.Sum256(raw)
	return cachedAsset{
		raw:       raw,
		gzipped:   gzipBytes(raw),
		etag:      fmt.Sprintf(`"%x"`, sum[:16]),
		hashToken: fmt.Sprintf("%x", sum[:6]),
	}
}

func newBinaryAsset(raw []byte) cachedAsset {
	sum := sha256.Sum256(raw)
	return cachedAsset{
		raw:       raw,
		etag:      fmt.Sprintf(`"%x"`, sum[:16]),
		hashToken: fmt.Sprintf("%x", sum[:6]),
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

func writeAsset(w http.ResponseWriter, r *http.Request, asset *cachedAsset, contentType string) {
	writeAssetWithCache(w, r, asset, contentType, "no-cache")
}

func writeVersionedAsset(w http.ResponseWriter, r *http.Request, asset *cachedAsset, contentType string) {
	if asset.hashToken != "" && r.URL.Query().Get("v") == asset.hashToken {
		writeAssetWithCache(w, r, asset, contentType, immutableAssetCacheControl)
		return
	}
	writeAsset(w, r, asset, contentType)
}

func writeAssetWithCache(w http.ResponseWriter, r *http.Request, asset *cachedAsset, contentType, cacheControl string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", cacheControl)
	if asset.etag != "" {
		w.Header().Set("ETag", asset.etag)
	}
	if len(asset.gzipped) > 0 {
		w.Header().Set("Vary", "Accept-Encoding")
	}
	if etagMatches(r.Header.Get("If-None-Match"), asset.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	content := asset.raw
	if len(asset.gzipped) > 0 && acceptsGzip(r.Header.Get("Accept-Encoding")) {
		w.Header().Set("Content-Encoding", "gzip")
		content = asset.gzipped
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(content)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(content)
	}
}

// joinAssets concatenates embedded text assets, newline-separated.
func joinAssets(parts ...[]byte) []byte {
	var out []byte
	for _, part := range parts {
		out = append(out, part...)
		if len(part) > 0 && part[len(part)-1] != '\n' {
			out = append(out, '\n')
		}
	}
	return out
}

func mustReadAsset(path string) []byte {
	data, err := assetsFS.ReadFile(path)
	if err != nil {
		panic(fmt.Sprintf("embedded asset %q missing: %v", path, err))
	}
	return data
}

const fontRegularFilename = "JetBrainsMono-Regular.woff2"

var embeddedFontFilenames = []string{
	fontRegularFilename,
	"JetBrainsMono-Bold.woff2",
	"JetBrainsMono-Italic.woff2",
	"JetBrainsMono-BoldItalic.woff2",
}

var (
	superHTMLTemplate   []byte
	superStreamCSS      []byte
	superCSS            []byte
	superCoreJavaScript []byte
	superJavaScript     []byte

	superCSSAsset      cachedAsset
	superJSAsset       cachedAsset
	mermaidFrameAsset  cachedAsset
	mermaidFrameCSP    string
	icon180Asset       cachedAsset
	icon512Asset       cachedAsset
	embeddedFontAssets map[string]*cachedAsset
)

func init() {
	superHTMLTemplate = mustReadAsset("assets/super.html")
	superStreamCSS = mustReadAsset("assets/super-stream.css")
	superCSS = mustReadAsset("assets/super.css")
	superCoreJavaScript = mustReadAsset("assets/super-core.js")
	superJavaScript = mustReadAsset("assets/super.js")

	superCSSAsset = newCachedAsset(joinAssets(superStreamCSS, superCSS))
	superJSAsset = newCachedAsset(joinAssets(superCoreJavaScript, superJavaScript, mustReadAsset("assets/super-mermaid.js")))
	mermaidFrameAsset, mermaidFrameCSP = buildMermaidFrame()
	icon180Asset = newBinaryAsset(renderSuperIcon(180))
	icon512Asset = newBinaryAsset(renderSuperIcon(512))

	embeddedFontAssets = make(map[string]*cachedAsset, len(embeddedFontFilenames))
	for _, name := range embeddedFontFilenames {
		asset := newBinaryAsset(mustReadAsset("assets/fonts/" + name))
		embeddedFontAssets[name] = &asset
	}
}

// The frame can execute only the pinned Mermaid bundle and its renderer. The
// browser passes diagram source into the frame via postMessage.
func buildMermaidFrame() (cachedAsset, string) {
	var page bytes.Buffer
	page.WriteString(`<!doctype html><html><head><meta charset="utf-8"><title>Mermaid</title></head><body>`)
	hashes := make([]string, 0, 2)
	for _, name := range []string{"assets/vendor/mermaid-12.4.1.min.js", "assets/mermaid-frame.js"} {
		script := mustReadAsset(name)
		// HTML input normalizes newlines before checking inline script hashes.
		script = bytes.ReplaceAll(script, []byte("\r\n"), []byte("\n"))
		sum := sha256.Sum256(script)
		hashes = append(hashes, "'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'")
		page.WriteString("<script>")
		page.Write(script)
		page.WriteString("</script>")
	}
	page.WriteString("</body></html>")
	csp := "sandbox allow-scripts; default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'; " +
		"style-src 'unsafe-inline'; img-src data:; script-src " + strings.Join(hashes, " ")
	return newCachedAsset(page.Bytes()), csp
}

func buildSuperHTMLAsset(cfg Config) cachedAsset {
	prefix := cfg.BasePrefix()
	pub := cfg.PublicConfig()
	cfgJSON, _ := json.Marshal(pub)

	replacer := strings.NewReplacer(
		"__BASE_PATH__", pub.BasePath,
		"__BOARD_BUILD__", superJSAsset.hashToken+"-"+superCSSAsset.hashToken,
		"__FONT_REGULAR__", prefix+"/assets/fonts/"+fontRegularFilename,
		"__ASSET_CSS__", prefix+"/assets/super.css?v="+superCSSAsset.hashToken,
		"__ASSET_JS__", prefix+"/assets/super.js?v="+superJSAsset.hashToken,
		"__MANIFEST__", prefix+"/manifest.webmanifest",
		"__ICON__", prefix+"/icon-180.png",
		"__SUPER_CONFIG_JSON__", string(cfgJSON),
		"__TITLE__", html.EscapeString(cfg.Title),
	)
	rendered := replacer.Replace(string(superHTMLTemplate))
	return newCachedAsset([]byte(rendered))
}

func buildManifestAsset(cfg Config) cachedAsset {
	prefix := cfg.BasePrefix()
	startURL := prefix + "/"
	manifest := map[string]any{
		"name":             cfg.Title,
		"short_name":       cfg.Title,
		"start_url":        startURL,
		"scope":            startURL,
		"display":          "standalone",
		"background_color": "#111419",
		"theme_color":      "#111419",
		"icons": []map[string]any{
			{
				"src":   prefix + "/icon-180.png",
				"sizes": "180x180",
				"type":  "image/png",
			},
			{
				"src":     prefix + "/icon-512.png",
				"sizes":   "512x512",
				"type":    "image/png",
				"purpose": "any maskable",
			},
		},
	}
	raw, _ := json.Marshal(manifest)
	return newCachedAsset(raw)
}

// renderSuperIcon draws a clean gradient square with a bold "S" glyph inside
// the maskable safe zone so no binary icon blob needs to be checked into git.
func renderSuperIcon(size int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	bgTop := color.RGBA{0x14, 0x1a, 0x26, 0xff}
	bgBot := color.RGBA{0x1e, 0x2b, 0x45, 0xff}
	fgTop := color.RGBA{0x93, 0xc5, 0xfd, 0xff}
	fgBot := color.RGBA{0x60, 0xa5, 0xfa, 0xff}
	scale := float64(size) / 512.0

	// Construct a smooth S curve from polyline segments in a 512x512 canvas.
	points := [][2]float64{
		{336, 152},
		{294, 126},
		{234, 124},
		{186, 146},
		{170, 186},
		{188, 224},
		{242, 246},
		{298, 266},
		{338, 294},
		{344, 338},
		{318, 376},
		{262, 390},
		{202, 384},
		{166, 356},
	}
	radius := 26.0 * scale

	for y := 0; y < size; y++ {
		ty := float64(y) / float64(max(1, size-1))
		bg := blendRGBA(bgTop, bgBot, ty)
		fg := blendRGBA(fgTop, fgBot, ty)
		for x := 0; x < size; x++ {
			px := (float64(x) + 0.5) / scale
			py := (float64(y) + 0.5) / scale
			dist := math.Inf(1)
			for i := 0; i+1 < len(points); i++ {
				d := segmentDistance(px, py, points[i][0], points[i][1], points[i+1][0], points[i+1][1])
				if d < dist {
					dist = d
				}
			}
			coverage := math.Max(0, math.Min(1, radius-dist*scale+0.5))
			img.SetRGBA(x, y, blendRGBA(bg, fg, coverage))
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func segmentDistance(px, py, x1, y1, x2, y2 float64) float64 {
	dx, dy := x2-x1, y2-y1
	denom := dx*dx + dy*dy
	if denom == 0 {
		return math.Hypot(px-x1, py-y1)
	}
	t := math.Max(0, math.Min(1, ((px-x1)*dx+(py-y1)*dy)/denom))
	return math.Hypot(px-(x1+t*dx), py-(y1+t*dy))
}

func blendRGBA(from, to color.RGBA, amount float64) color.RGBA {
	mix := func(a, b uint8) uint8 {
		return uint8(math.Round(float64(a) + (float64(b)-float64(a))*amount))
	}
	return color.RGBA{mix(from.R, to.R), mix(from.G, to.G), mix(from.B, to.B), 0xff}
}

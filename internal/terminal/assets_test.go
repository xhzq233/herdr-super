package terminal

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestInjectMobileAssets(t *testing.T) {
	t.Setenv(geometryEnvVar, "")
	html := "<!doctype html><html><head><title>ttyd</title></head><body></body></html>"
	response := &http.Response{
		StatusCode:    http.StatusOK,
		Header:        http.Header{"Content-Type": {"text/html; charset=utf-8"}, "ETag": {"old"}},
		Body:          io.NopCloser(strings.NewReader(html)),
		ContentLength: int64(len(html)),
		Request:       httptest.NewRequest(http.MethodGet, "http://terminal.test/terminal/", nil),
	}
	if err := InjectMobileAssets(response); err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	for _, expected := range []string{
		"data-herdr-tty-mobile",
		ManifestPath,
		"apple-mobile-web-app-capable",
		`name="color-scheme"`,
		`name="theme-color"`,
		FontRegularPath,
		MobileCSSPath,
		MobileJavaScriptPath,
		FilesJavaScriptPath,
		SuperEntryJSPath,
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("injected HTML does not contain %q: %s", expected, text)
		}
	}
	if strings.Contains(text, GeometryJavaScriptPath) {
		t.Fatalf("geometry script should be off by default: %s", text)
	}
	headEnd := strings.Index(text, "</head>")
	if strings.Count(text, topEdgeScript) != 1 || strings.Index(text, topEdgeScript) > headEnd || strings.Index(text, topEdgeScript) > strings.Index(text, MobileJavaScriptPath) {
		t.Fatalf("top-edge band script missing or misplaced: %s", text)
	}
	if strings.Contains(text[strings.Index(text, "<body>"):], "herdr-edge") {
		t.Fatalf("band markup must not go into ttyd's body: %s", text)
	}
	if response.ContentLength != int64(len(body)) || response.Header.Get("Content-Length") != strconv.Itoa(len(body)) {
		t.Fatalf("wrong content length: %d %q", response.ContentLength, response.Header.Get("Content-Length"))
	}
	etag := response.Header.Get("ETag")
	if etag == "" || etag == "old" {
		t.Fatalf("expected fresh content ETag, got %q", etag)
	}

	// Matching If-None-Match returns 304 Not Modified without sending HTML.
	cachedReq := httptest.NewRequest(http.MethodGet, "http://terminal.test/terminal/", nil)
	cachedReq.Header.Set("If-None-Match", etag)
	cachedReq.Header.Set("Accept-Encoding", "gzip")
	cachedResp := &http.Response{
		StatusCode:    http.StatusOK,
		Header:        http.Header{"Content-Type": {"text/html; charset=utf-8"}},
		Body:          io.NopCloser(strings.NewReader(html)),
		ContentLength: int64(len(html)),
		Request:       WithHTMLDelivery(cachedReq),
	}
	if err := InjectMobileAssets(cachedResp); err != nil {
		t.Fatal(err)
	}
	if cachedResp.StatusCode != http.StatusNotModified {
		t.Fatalf("304 status = %d", cachedResp.StatusCode)
	}
	cachedBody, _ := io.ReadAll(cachedResp.Body)
	if len(cachedBody) != 0 {
		t.Fatalf("304 body length = %d", len(cachedBody))
	}

	// Clients accepting gzip receive compressed HTML.
	gzipReq := httptest.NewRequest(http.MethodGet, "http://terminal.test/terminal/", nil)
	gzipReq.Header.Set("Accept-Encoding", "gzip, deflate")
	gzipReq = WithHTMLDelivery(gzipReq)
	gzipReq.Header.Set("Accept-Encoding", "identity")
	gzipResp := &http.Response{
		StatusCode:    http.StatusOK,
		Header:        http.Header{"Content-Type": {"text/html; charset=utf-8"}},
		Body:          io.NopCloser(strings.NewReader(html)),
		ContentLength: int64(len(html)),
		Request:       gzipReq,
	}
	if err := InjectMobileAssets(gzipResp); err != nil {
		t.Fatal(err)
	}
	if gzipResp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip Content-Encoding, got %q", gzipResp.Header.Get("Content-Encoding"))
	}
	reader, err := gzip.NewReader(gzipResp.Body)
	if err != nil {
		t.Fatal(err)
	}
	decompressed, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	_ = reader.Close()
	if string(decompressed) != text {
		t.Fatalf("decompressed HTML mismatch")
	}
}

func TestGeometryScriptIsOnDemand(t *testing.T) {
	html := "<!doctype html><html><head><title>ttyd</title></head><body></body></html>"
	run := func(target string, env string) (string, string) {
		t.Helper()
		t.Setenv(geometryEnvVar, env)
		req := WithHTMLDelivery(httptest.NewRequest(http.MethodGet, target, nil))
		resp := &http.Response{
			StatusCode:    http.StatusOK,
			Header:        http.Header{"Content-Type": {"text/html; charset=utf-8"}},
			Body:          io.NopCloser(strings.NewReader(html)),
			ContentLength: int64(len(html)),
			Request:       req,
		}
		if err := InjectMobileAssets(resp); err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(body), resp.Header.Get("ETag")
	}

	offHTML, offETag := run("http://terminal.test/terminal/", "")
	if strings.Contains(offHTML, GeometryJavaScriptPath) {
		t.Fatal("geometry script enabled unexpectedly")
	}
	queryHTML, queryETag := run("http://terminal.test/terminal/?geometry=1", "")
	if !strings.Contains(queryHTML, GeometryJavaScriptPath) {
		t.Fatal("geometry=1 query did not enable geometry script")
	}
	if queryETag == offETag {
		t.Fatal("ETag must differ when geometry script is toggled")
	}
	envHTML, _ := run("http://terminal.test/terminal/", "1")
	if !strings.Contains(envHTML, GeometryJavaScriptPath) {
		t.Fatal("HERDR_TTY_GEOMETRY=1 did not enable geometry script")
	}
	overrideHTML, _ := run("http://terminal.test/terminal/?geometry=0", "1")
	if strings.Contains(overrideHTML, GeometryJavaScriptPath) {
		t.Fatal("geometry=0 query did not override HERDR_TTY_GEOMETRY=1")
	}
}

func TestServeAssetCachingAndGzip(t *testing.T) {
	for _, tc := range []struct {
		path string
		ct   string
		sub  string
	}{
		{MobileJavaScriptPath, "text/javascript; charset=utf-8", "WheelEvent"},
		{MobileCSSPath, "text/css; charset=utf-8", "JetBrains Mono"},
		{FilesJavaScriptPath, "text/javascript; charset=utf-8", "/_herdr/files"},
		{GeometryJavaScriptPath, "text/javascript; charset=utf-8", "/_herdr/geometry"},
		{SuperEntryJSPath, "text/javascript; charset=utf-8", "/api/counts"},
	} {
		req := httptest.NewRequest(http.MethodGet, "http://terminal.test"+tc.path, nil)
		rec := httptest.NewRecorder()
		if !ServeAsset(rec, req) {
			t.Fatalf("%s not handled", tc.path)
		}
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != tc.ct || !strings.Contains(rec.Body.String(), tc.sub) {
			t.Fatalf("%s status=%d ct=%q missing %q", tc.path, rec.Code, rec.Header().Get("Content-Type"), tc.sub)
		}
		if tc.path == SuperEntryJSPath && strings.Contains(rec.Body.String(), "/_super") {
			t.Fatalf("super-entry.js still contains stale /_super fallback")
		}
		etag := rec.Header().Get("ETag")
		if etag == "" {
			t.Fatalf("%s missing ETag", tc.path)
		}

		// 304 revalidation.
		revalReq := httptest.NewRequest(http.MethodGet, "http://terminal.test"+tc.path, nil)
		revalReq.Header.Set("If-None-Match", etag)
		revalRec := httptest.NewRecorder()
		ServeAsset(revalRec, revalReq)
		if revalRec.Code != http.StatusNotModified || revalRec.Body.Len() != 0 {
			t.Fatalf("%s 304 status=%d len=%d", tc.path, revalRec.Code, revalRec.Body.Len())
		}

		// Gzip support.
		gzReq := httptest.NewRequest(http.MethodGet, "http://terminal.test"+tc.path, nil)
		gzReq.Header.Set("Accept-Encoding", "gzip")
		gzRec := httptest.NewRecorder()
		ServeAsset(gzRec, gzReq)
		if gzRec.Code != http.StatusOK || gzRec.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("%s gzip status=%d enc=%q", tc.path, gzRec.Code, gzRec.Header().Get("Content-Encoding"))
		}

		// gzip;q=0 stays uncompressed.
		noGzReq := httptest.NewRequest(http.MethodGet, "http://terminal.test"+tc.path, nil)
		noGzReq.Header.Set("Accept-Encoding", "gzip;q=0")
		noGzRec := httptest.NewRecorder()
		ServeAsset(noGzRec, noGzReq)
		if noGzRec.Header().Get("Content-Encoding") != "" {
			t.Fatalf("%s gzip;q=0 got enc=%q", tc.path, noGzRec.Header().Get("Content-Encoding"))
		}
	}
}

func TestServeFontAssetUsesLookupWithoutDuplication(t *testing.T) {
	fakeWOFF2 := []byte("wOF2fake-font-payload")
	lookup := func(name string) []byte {
		if name == "JetBrainsMono-Regular.woff2" {
			return fakeWOFF2
		}
		return nil
	}

	// Served with immutable cache, ETag, and never gzipped.
	req := httptest.NewRequest(http.MethodGet, "http://terminal.test"+FontRegularPath, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	if !ServeFontAsset(rec, req, lookup) {
		t.Fatal("ServeFontAsset did not handle FontRegularPath")
	}
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "font/woff2" ||
		rec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" ||
		rec.Header().Get("Content-Encoding") != "" || rec.Body.String() != string(fakeWOFF2) {
		t.Fatalf("unexpected font response: status=%d ct=%q cc=%q ce=%q body=%q",
			rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("Cache-Control"), rec.Header().Get("Content-Encoding"), rec.Body.String())
	}

	// Matching ETag returns 304.
	revalReq := httptest.NewRequest(http.MethodGet, "http://terminal.test"+FontRegularPath, nil)
	revalReq.Header.Set("If-None-Match", rec.Header().Get("ETag"))
	revalRec := httptest.NewRecorder()
	ServeFontAsset(revalRec, revalReq, lookup)
	if revalRec.Code != http.StatusNotModified || revalRec.Body.Len() != 0 {
		t.Fatalf("font 304 status=%d len=%d", revalRec.Code, revalRec.Body.Len())
	}

	// Unknown or traversal paths return false.
	for _, missing := range []string{
		FontURLPrefix + "Unknown.woff2",
		FontURLPrefix + "../secret.woff2",
		"/other/JetBrainsMono-Regular.woff2",
	} {
		r := httptest.NewRecorder()
		if ServeFontAsset(r, httptest.NewRequest(http.MethodGet, "http://terminal.test"+missing, nil), lookup) {
			t.Fatalf("ServeFontAsset unexpectedly handled %s", missing)
		}
	}
}

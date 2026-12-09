package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func encodeTestImage(t *testing.T, format string) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 3, 2))
	img.Set(1, 1, color.RGBA{R: 200, G: 40, B: 90, A: 255})
	var buf bytes.Buffer
	var err error
	switch format {
	case "png":
		err = png.Encode(&buf, img)
	case "jpeg":
		err = jpeg.Encode(&buf, img, nil)
	case "gif":
		err = gif.Encode(&buf, img, nil)
	default:
		t.Fatalf("unknown format %q", format)
	}
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func writeTestFile(t *testing.T, path string, data []byte) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSuperImageServesWhitelistedRasterImages(t *testing.T) {
	env := newSuperTestEnv(t)

	pngData := encodeTestImage(t, "png")
	jpegData := encodeTestImage(t, "jpeg")
	gifData := encodeTestImage(t, "gif")
	webpData := append([]byte("RIFF\x24\x00\x00\x00WEBPVP8 \x18\x00\x00\x00"), bytes.Repeat([]byte{0}, 24)...)

	shotPNG := writeTestFile(t, filepath.Join(env.threadsDir, "th-1.d", "截图 1.png"), pngData)
	shotJPG := writeTestFile(t, filepath.Join(env.threadsDir, "th-1.d", "photo.JPG"), jpegData)
	shotJPEG := writeTestFile(t, filepath.Join(env.contextDir, "photo.jpeg"), jpegData)
	shotGIF := writeTestFile(t, filepath.Join(env.contextDir, "anim.gif"), gifData)
	shotWebP := writeTestFile(t, filepath.Join(env.contextDir, "pic.webp"), webpData)
	misnamed := writeTestFile(t, filepath.Join(env.threadsDir, "misnamed.jpg"), pngData)
	innerLink := filepath.Join(env.threadsDir, "latest.png")
	if err := os.Symlink(shotPNG, innerLink); err != nil {
		t.Fatal(err)
	}

	get := func(method, p string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, testOrigin+testImageAPIPath+"?path="+url.QueryEscape(p), nil)
		req.AddCookie(env.cookie)
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		return rec
	}

	for _, tc := range []struct {
		path string
		ct   string
		body []byte
	}{
		{shotPNG, "image/png", pngData},
		{shotJPG, "image/jpeg", jpegData},
		{shotJPEG, "image/jpeg", jpegData},
		{shotGIF, "image/gif", gifData},
		{shotWebP, "image/webp", webpData},
		{misnamed, "image/png", pngData},
		{innerLink, "image/png", pngData},
	} {
		rec := get(http.MethodGet, tc.path)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%q", tc.path, rec.Code, rec.Body.String())
		}
		h := rec.Header()
		if got := h.Get("Content-Type"); got != tc.ct {
			t.Fatalf("%s content-type=%q, want %q", tc.path, got, tc.ct)
		}
		if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("%s nosniff=%q", tc.path, got)
		}
		if got := h.Get("Cache-Control"); got != "private, no-cache" {
			t.Fatalf("%s cache-control=%q, want private, no-cache", tc.path, got)
		}
		if got := h.Get("Content-Security-Policy"); !strings.Contains(got, "default-src 'none'") || !strings.Contains(got, "sandbox") {
			t.Fatalf("%s csp=%q", tc.path, got)
		}
		if h.Get("ETag") == "" || h.Get("Last-Modified") == "" {
			t.Fatalf("%s missing validators: %v", tc.path, h)
		}
		if !bytes.Equal(rec.Body.Bytes(), tc.body) {
			t.Fatalf("%s body differs (%d bytes, want %d)", tc.path, rec.Body.Len(), len(tc.body))
		}
	}

	rec := get(http.MethodHead, shotPNG)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" || rec.Body.Len() != 0 {
		t.Fatalf("HEAD status=%d ct=%q len=%d", rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
	}

	etag := get(http.MethodGet, shotPNG).Header().Get("ETag")
	req := httptest.NewRequest(http.MethodGet, testOrigin+testImageAPIPath+"?path="+url.QueryEscape(shotPNG), nil)
	req.AddCookie(env.cookie)
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Fatalf("revalidation status=%d len=%d", rec.Code, rec.Body.Len())
	}

	req = httptest.NewRequest(http.MethodPost, testOrigin+testImageAPIPath+"?path="+url.QueryEscape(shotPNG), nil)
	req.AddCookie(env.cookie)
	rec = httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status=%d, want 405", rec.Code)
	}
}

func TestSuperImageRejectsUnauthenticatedEscapesAndNonImages(t *testing.T) {
	env := newSuperTestEnv(t)
	pngData := encodeTestImage(t, "png")

	valid := writeTestFile(t, filepath.Join(env.threadsDir, "th-2.d", "ok.png"), pngData)
	externalPNG := writeTestFile(t, filepath.Join(env.outsideDir, "external.png"), pngData)
	sshDir := filepath.Join(env.outsideDir, ".ssh")
	sshPNG := writeTestFile(t, filepath.Join(sshDir, "key.png"), pngData)
	escapeLink := filepath.Join(env.threadsDir, "escape.png")
	if err := os.Symlink(sshPNG, escapeLink); err != nil {
		t.Fatal(err)
	}
	escapeDir := filepath.Join(env.threadsDir, "linked.d")
	if err := os.Symlink(sshDir, escapeDir); err != nil {
		t.Fatal(err)
	}
	svgScript := []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(document.cookie)"><script>alert(1)</script></svg>`)
	svgFile := writeTestFile(t, filepath.Join(env.threadsDir, "th-2.d", "evil.svg"), svgScript)
	svgAsPNG := writeTestFile(t, filepath.Join(env.threadsDir, "th-2.d", "evil-svg.png"), svgScript)
	xmlSVGAsPNG := writeTestFile(t, filepath.Join(env.threadsDir, "th-2.d", "evil-xml.png"), append([]byte(`<?xml version="1.0"?>`), svgScript...))
	htmlAsPNG := writeTestFile(t, filepath.Join(env.threadsDir, "th-2.d", "page.png"), []byte("<!doctype html><script>alert(1)</script>"))
	textAsJPG := writeTestFile(t, filepath.Join(env.threadsDir, "th-2.d", "notes.jpg"), []byte("just some text"))
	emptyPNG := writeTestFile(t, filepath.Join(env.threadsDir, "th-2.d", "empty.png"), nil)
	pngAsMD := writeTestFile(t, filepath.Join(env.threadsDir, "th-2.d", "shot.md"), pngData)
	bmpLike := writeTestFile(t, filepath.Join(env.threadsDir, "th-2.d", "old.bmp"), append([]byte("BM"), bytes.Repeat([]byte{0}, 64)...))
	dirPNG := filepath.Join(env.threadsDir, "th-2.d", "folder.png")
	if err := os.MkdirAll(dirPNG, 0o700); err != nil {
		t.Fatal(err)
	}
	huge := writeTestFile(t, filepath.Join(env.threadsDir, "th-2.d", "huge.png"), pngData)
	if err := os.Truncate(huge, superImageMaxBytes+1); err != nil {
		t.Fatal(err)
	}
	atLimit := writeTestFile(t, filepath.Join(env.threadsDir, "th-2.d", "limit.png"), pngData)
	if err := os.Truncate(atLimit, superImageMaxBytes); err != nil {
		t.Fatal(err)
	}

	get := func(p string, withCookie bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, testOrigin+testImageAPIPath+"?path="+url.QueryEscape(p), nil)
		if withCookie {
			req.AddCookie(env.cookie)
		}
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		return rec
	}

	for _, p := range []string{valid, externalPNG, "/etc/passwd"} {
		if rec := get(p, false); rec.Code != http.StatusUnauthorized || rec.Header().Get("Content-Type") == "image/png" {
			t.Fatalf("unauthenticated %s status=%d ct=%q", p, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
	for _, p := range []string{valid, externalPNG} {
		if rec := get(p, true); rec.Code != http.StatusOK {
			t.Fatalf("valid image %s status=%d body=%q", p, rec.Code, rec.Body.String())
		}
	}

	expect := func(status int, paths ...string) {
		t.Helper()
		for _, p := range paths {
			rec := get(p, true)
			if rec.Code != status {
				t.Fatalf("%q status=%d, want %d (body=%q)", p, rec.Code, status, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); strings.HasPrefix(ct, "image/") {
				t.Fatalf("%q error response declared %q", p, ct)
			}
			if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatalf("%q error response without nosniff", p)
			}
			if rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("%q error response cache-control=%q", p, rec.Header().Get("Cache-Control"))
			}
		}
	}

	expect(http.StatusForbidden,
		sshPNG,
		escapeLink,
		filepath.Join(escapeDir, "key.png"),
		filepath.Join(sshDir, "nonexistent.png"),
		env.threadsDir+"/../secret/external.png",
		env.threadsDir+"/./th-2.d/ok.png",
		"/etc/passwd",
		"/etc/passwd.png",
		"/proc/self/environ",
		"threads/th-2.d/ok.png",
		"file://"+valid,
	)
	expect(http.StatusNotFound,
		filepath.Join(env.threadsDir, "th-2.d", "missing.png"),
		filepath.Join(env.outsideDir, "missing.png"),
	)
	expect(http.StatusBadRequest, "", env.threadsDir+"/th-2.d/", dirPNG)
	expect(http.StatusUnsupportedMediaType, svgFile, svgAsPNG, xmlSVGAsPNG, htmlAsPNG, textAsJPG, emptyPNG, pngAsMD, bmpLike)
	expect(http.StatusRequestEntityTooLarge, huge)
	if rec := get(atLimit, true); rec.Code != http.StatusOK || rec.Body.Len() != superImageMaxBytes {
		t.Fatalf("20 MB image status=%d len=%d", rec.Code, rec.Body.Len())
	}
}

func TestSuperThreadsAdvertiseImageRoots(t *testing.T) {
	env := newSuperTestEnv(t)
	seedSuperStore(t, env.cfg.ThreadsFile, nil)
	req := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath, nil)
	req.AddCookie(env.cookie)
	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("threads status=%d", rec.Code)
	}
	var resp struct {
		ImageRoots []string `json:"image_roots"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if want := []string{env.threadsDir, env.contextDir}; !reflect.DeepEqual(resp.ImageRoots, want) {
		t.Fatalf("image_roots=%v, want %v", resp.ImageRoots, want)
	}
	if got := superImageRoots([]string{"/srv/a/", "relative", "/", "/srv/b/../c"}); !reflect.DeepEqual(got, []string{"/srv/a", "/srv/c"}) {
		t.Fatalf("superImageRoots=%v", got)
	}
}

func TestSuperImageAllowsMediaRootWhileProtectingStateAndReports(t *testing.T) {
	var mediaDir string
	env := newSuperTestEnv(t, func(cfg *Config) {
		stateDir := filepath.Dir(cfg.ThreadsFile)
		mediaDir = filepath.Join(stateDir, "media")
		cfg.AllowedImageRoots = append(append([]string(nil), cfg.AllowedReportRoots...), mediaDir)
	})
	if err := os.MkdirAll(mediaDir, 0o700); err != nil {
		t.Fatal(err)
	}
	seedSuperStore(t, env.cfg.ThreadsFile, nil)
	stateDir := filepath.Dir(env.cfg.ThreadsFile)

	pngData := encodeTestImage(t, "png")
	jpegData := encodeTestImage(t, "jpeg")
	gifData := encodeTestImage(t, "gif")
	webpData := append([]byte("RIFF\x24\x00\x00\x00WEBPVP8 \x18\x00\x00\x00"), bytes.Repeat([]byte{0}, 24)...)

	mediaPNG := writeTestFile(t, filepath.Join(mediaDir, "img_v3_1.png"), pngData)
	mediaJPG := writeTestFile(t, filepath.Join(mediaDir, "img_v3_2.jpg"), jpegData)
	mediaWebP := writeTestFile(t, filepath.Join(mediaDir, "img_v3_3.webp"), webpData)
	mediaGIF := writeTestFile(t, filepath.Join(mediaDir, "img_v3_4.gif"), gifData)
	mediaReport := writeTestFile(t, filepath.Join(mediaDir, "notes.md"), []byte("# not a report\n"))
	mediaText := writeTestFile(t, filepath.Join(mediaDir, "secret.txt"), []byte("secret text\n"))
	threadReport := writeTestFile(t, filepath.Join(env.threadsDir, "th-031.d", "report.md"), []byte("# allowed report\n"))

	stateThreadsJSON := env.cfg.ThreadsFile
	stateThreadsPNG := writeTestFile(t, filepath.Join(stateDir, "threads.png"), pngData)
	escapeLink := filepath.Join(mediaDir, "escape.png")
	if err := os.Symlink(stateThreadsPNG, escapeLink); err != nil {
		t.Fatal(err)
	}

	get := func(endpoint, p string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, testOrigin+endpoint+"?path="+url.QueryEscape(p), nil)
		req.AddCookie(env.cookie)
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		return rec
	}

	threadsReq := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath, nil)
	threadsReq.AddCookie(env.cookie)
	threadsRec := httptest.NewRecorder()
	env.srv.ServeHTTP(threadsRec, threadsReq)
	if threadsRec.Code != http.StatusOK {
		t.Fatalf("threads status=%d", threadsRec.Code)
	}
	var threadsResp struct {
		ImageRoots []string `json:"image_roots"`
	}
	if err := json.Unmarshal(threadsRec.Body.Bytes(), &threadsResp); err != nil {
		t.Fatal(err)
	}
	if want := []string{env.threadsDir, env.contextDir, mediaDir}; !reflect.DeepEqual(threadsResp.ImageRoots, want) {
		t.Fatalf("image_roots=%v, want %v", threadsResp.ImageRoots, want)
	}

	for _, tc := range []struct {
		path string
		ct   string
		body []byte
	}{
		{mediaPNG, "image/png", pngData},
		{mediaJPG, "image/jpeg", jpegData},
		{mediaWebP, "image/webp", webpData},
		{mediaGIF, "image/gif", gifData},
	} {
		rec := get(testImageAPIPath, tc.path)
		if rec.Code != http.StatusOK {
			t.Fatalf("image %s status=%d body=%q", tc.path, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Content-Type"); got != tc.ct {
			t.Fatalf("image %s content-type=%q, want %q", tc.path, got, tc.ct)
		}
		if !bytes.Equal(rec.Body.Bytes(), tc.body) {
			t.Fatalf("image %s body differs (%d bytes, want %d)", tc.path, rec.Body.Len(), len(tc.body))
		}
	}

	// Media, state, and external readable images/reports are all previewable
	// without directory whitelisting, while non-image types, relative traversal,
	// and sensitive credential/system paths stay blocked.
	if rec := get(testImageAPIPath, stateThreadsPNG); rec.Code != http.StatusOK {
		t.Fatalf("image %q status=%d, want 200", stateThreadsPNG, rec.Code)
	}
	if rec := get(testImageAPIPath, escapeLink); rec.Code != http.StatusOK {
		t.Fatalf("non-sensitive symlink image %q status=%d, want 200", escapeLink, rec.Code)
	}
	if rec := get(testImageAPIPath, stateThreadsJSON); rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("non-image %q status=%d, want 415", stateThreadsJSON, rec.Code)
	}
	for _, forbidden := range []string{
		mediaDir + "/../threads.png",
		"/etc/passwd",
		filepath.Join(stateDir, ".ssh", "id.png"),
	} {
		rec := get(testImageAPIPath, forbidden)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("image %q status=%d, want 403 (body=%q)", forbidden, rec.Code, rec.Body.String())
		}
	}

	for _, readableReport := range []string{mediaReport, mediaText, threadReport} {
		if rec := get(testReportAPIPath, readableReport); rec.Code != http.StatusOK {
			t.Fatalf("report %q status=%d, want 200 (body=%q)", readableReport, rec.Code, rec.Body.String())
		}
	}
	if rec := get(testReportAPIPath, filepath.Join(stateDir, ".aws", "credentials")); rec.Code != http.StatusForbidden {
		t.Fatalf("sensitive report status=%d, want 403", rec.Code)
	}
}

func TestConfigDefaultRootsSeparateMediaImagesFromReportsAndIncludeUploadDir(t *testing.T) {
	fakeHome := t.TempDir()
	superDir := filepath.Join(fakeHome, "super")
	envMap := map[string]string{
		"SUPER_HOME": superDir,
	}
	getenv := func(k string) string { return envMap[k] }

	cfg, err := ParseConfig(nil, getenv)
	if err != nil {
		t.Fatalf("ParseConfig default: %v", err)
	}
	wantReportRoots := []string{
		filepath.Join(superDir, "threads"),
		filepath.Join(superDir, "context"),
	}
	wantImageRoots := []string{
		filepath.Join(superDir, "threads"),
		filepath.Join(superDir, "context"),
		filepath.Join(superDir, "state", "media"),
	}
	if !reflect.DeepEqual(cfg.AllowedReportRoots, wantReportRoots) {
		t.Fatalf("AllowedReportRoots=%v, want %v", cfg.AllowedReportRoots, wantReportRoots)
	}
	if !reflect.DeepEqual(cfg.AllowedImageRoots, wantImageRoots) {
		t.Fatalf("AllowedImageRoots=%v, want %v", cfg.AllowedImageRoots, wantImageRoots)
	}
	stateDir := filepath.Join(superDir, "state")
	for _, root := range cfg.AllowedImageRoots {
		if root == stateDir {
			t.Fatalf("AllowedImageRoots must not whitelist the whole state dir: %v", cfg.AllowedImageRoots)
		}
	}

	// Overriding SUPER_REPORT_ROOTS still preserves UploadDir in AllowedImageRoots!
	customA := filepath.Join(fakeHome, "custom-a")
	customB := filepath.Join(fakeHome, "custom-b")
	envMap[superReportRootsEnv] = customA + string(os.PathListSeparator) + customB
	customCfg, err := ParseConfig(nil, getenv)
	if err != nil {
		t.Fatalf("ParseConfig custom report roots: %v", err)
	}
	wantCustomReports := []string{customA, customB}
	if !reflect.DeepEqual(customCfg.AllowedReportRoots, wantCustomReports) {
		t.Fatalf("override AllowedReportRoots=%v, want %v", customCfg.AllowedReportRoots, wantCustomReports)
	}
	wantCustomImages := []string{
		customA,
		customB,
		filepath.Join(superDir, "state", "media"),
		filepath.Join(superDir, "threads", "uploads"),
	}
	if !reflect.DeepEqual(customCfg.AllowedImageRoots, wantCustomImages) {
		t.Fatalf("override AllowedImageRoots=%v, want %v", customCfg.AllowedImageRoots, wantCustomImages)
	}
}

func makePatternImage(w, h int, withAlpha bool) image.Image {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	var rng uint32 = 0x12345678
	for y := 0; y < h; y++ {
		gy := y * 255 / max(1, h-1)
		rowOff := y * img.Stride
		for x := 0; x < w; x++ {
			rng = rng*1664525 + 1013904223
			dither := int((rng >> 24) & 0x1f) // 0..31 subtle photo-like grain
			gx := x * 255 / max(1, w-1)
			r := min(255, (gx*200)/255+dither)
			g := min(255, (gy*200)/255+((dither*3)&0x1f))
			b := min(255, ((255-gx)*180)/255+((dither*5)&0x1f))
			a := uint8(255)
			if withAlpha && (x+y)%5 == 0 {
				a = 128
			}
			off := rowOff + x*4
			img.Pix[off+0] = uint8(r)
			img.Pix[off+1] = uint8(g)
			img.Pix[off+2] = uint8(b)
			img.Pix[off+3] = a
		}
	}
	return img
}

func TestSuperImageThumbnailsResizeCacheFallbackAndImmutableHeaders(t *testing.T) {
	env := newSuperTestEnv(t)

	fastPNG := png.Encoder{CompressionLevel: png.BestSpeed}
	opaque1600 := makePatternImage(1600, 1200, false)

	// 1. Large 1600x1200 opaque PNG -> ?w=640 resizes to 640x480 JPEG with smaller size & strong ETag.
	var largePNGBuf bytes.Buffer
	if err := fastPNG.Encode(&largePNGBuf, opaque1600); err != nil {
		t.Fatal(err)
	}
	largePNGBytes := largePNGBuf.Bytes()
	largePNG := writeTestFile(t, filepath.Join(env.threadsDir, "t010.d", "large.png"), largePNGBytes)

	// 2. Large 1600x800 transparent PNG -> ?w=640 resizes to 640x320 PNG preserving transparency.
	var alphaPNGBuf bytes.Buffer
	if err := fastPNG.Encode(&alphaPNGBuf, makePatternImage(1600, 800, true)); err != nil {
		t.Fatal(err)
	}
	alphaPNG := writeTestFile(t, filepath.Join(env.threadsDir, "t010.d", "alpha.png"), alphaPNGBuf.Bytes())

	// 3. Large 1600x1200 JPEG -> ?w=640 resizes to 640x480 JPEG.
	var largeJPEGBuf bytes.Buffer
	if err := jpeg.Encode(&largeJPEGBuf, opaque1600, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	largeJPEG := writeTestFile(t, filepath.Join(env.threadsDir, "t010.d", "photo.jpg"), largeJPEGBuf.Bytes())

	// 4. Small 200x200 PNG -> must NOT be upscaled when ?w=640 is requested.
	var smallPNGBuf bytes.Buffer
	if err := fastPNG.Encode(&smallPNGBuf, makePatternImage(200, 200, false)); err != nil {
		t.Fatal(err)
	}
	smallPNGBytes := smallPNGBuf.Bytes()
	smallPNG := writeTestFile(t, filepath.Join(env.threadsDir, "t010.d", "small.png"), smallPNGBytes)

	// 5. WebP -> clean fallback to original bytes.
	webpBytes := append([]byte("RIFF\x24\x00\x00\x00WEBPVP8 \x18\x00\x00\x00"), bytes.Repeat([]byte{0}, 24)...)
	webpFile := writeTestFile(t, filepath.Join(env.threadsDir, "t010.d", "pic.webp"), webpBytes)

	// 6. Single-frame large GIF (1200x600) vs multi-frame animated GIF (1200x600, 2 frames).
	pal := color.Palette{color.RGBA{20, 40, 80, 255}, color.RGBA{220, 180, 40, 255}}
	frame1 := image.NewPaletted(image.Rect(0, 0, 1200, 600), pal)
	frame2 := image.NewPaletted(image.Rect(0, 0, 1200, 600), pal)
	for y := 0; y < 600; y++ {
		for x := 0; x < 1200; x++ {
			if (x+y)%2 == 0 {
				frame1.SetColorIndex(x, y, 1)
			} else {
				frame2.SetColorIndex(x, y, 1)
			}
		}
	}
	var singleGIFBuf, animGIFBuf bytes.Buffer
	if err := gif.Encode(&singleGIFBuf, frame1, nil); err != nil {
		t.Fatal(err)
	}
	if err := gif.EncodeAll(&animGIFBuf, &gif.GIF{
		Image: []*image.Paletted{frame1, frame2},
		Delay: []int{10, 10},
	}); err != nil {
		t.Fatal(err)
	}
	singleGIF := writeTestFile(t, filepath.Join(env.threadsDir, "t010.d", "static.gif"), singleGIFBuf.Bytes())
	animGIFBytes := animGIFBuf.Bytes()
	animGIF := writeTestFile(t, filepath.Join(env.threadsDir, "t010.d", "anim.gif"), animGIFBytes)

	// 7. Image inside UploadDir -> immutable Cache-Control on both original & thumbnail.
	uploadedPNG := writeTestFile(t, filepath.Join(env.cfg.UploadDir, "20261206-000000-0123456789abcdef.png"), largePNGBytes)

	getImg := func(path, wParam, ifNoneMatch string) *httptest.ResponseRecorder {
		u := testOrigin + testImageAPIPath + "?path=" + url.QueryEscape(path)
		if wParam != "" {
			u += "&w=" + url.QueryEscape(wParam)
		}
		req := httptest.NewRequest(http.MethodGet, u, nil)
		req.AddCookie(env.cookie)
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		return rec
	}

	// Test 1600x1200 opaque PNG -> 640x480 JPEG thumbnail.
	recThumb := getImg(largePNG, "640", "")
	if recThumb.Code != http.StatusOK {
		t.Fatalf("thumb status=%d body=%q", recThumb.Code, recThumb.Body.String())
	}
	if ct := recThumb.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Fatalf("opaque PNG thumb content-type=%q, want image/jpeg", ct)
	}
	if cc := recThumb.Header().Get("Cache-Control"); cc != "private, no-cache" {
		t.Fatalf("thumb cache-control=%q, want private, no-cache", cc)
	}
	thumbETag := recThumb.Header().Get("ETag")
	if !strings.HasPrefix(thumbETag, `"thumb-`) {
		t.Fatalf("thumb ETag=%q, want \"thumb-...\"", thumbETag)
	}
	if recThumb.Body.Len() >= len(largePNGBytes) {
		t.Fatalf("expected thumbnail smaller than original: thumb=%d orig=%d", recThumb.Body.Len(), len(largePNGBytes))
	}
	cfg640, format640, err := image.DecodeConfig(bytes.NewReader(recThumb.Body.Bytes()))
	if err != nil || format640 != "jpeg" || cfg640.Width != 640 || cfg640.Height != 480 {
		t.Fatalf("thumb decode config=(%dx%d %s) err=%v, want 640x480 jpeg", cfg640.Width, cfg640.Height, format640, err)
	}

	// 304 Not Modified on matching thumbnail ETag.
	rec304 := getImg(largePNG, "640", thumbETag)
	if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
		t.Fatalf("thumb 304 status=%d len=%d", rec304.Code, rec304.Body.Len())
	}

	// Bucket snapping: w=300 -> 320, w=500 -> 640 (same cached ETag), w=800 -> 960.
	rec320 := getImg(largePNG, "300", "")
	cfg320, _, err := image.DecodeConfig(bytes.NewReader(rec320.Body.Bytes()))
	if rec320.Code != http.StatusOK || err != nil || cfg320.Width != 320 || cfg320.Height != 240 {
		t.Fatalf("w=300 got status=%d (%dx%d) err=%v, want 320x240", rec320.Code, cfg320.Width, cfg320.Height, err)
	}
	rec500 := getImg(largePNG, "500", "")
	if rec500.Code != http.StatusOK || rec500.Header().Get("ETag") != thumbETag {
		t.Fatalf("w=500 should snap to 640 bucket and hit cache: status=%d etag=%q want %q", rec500.Code, rec500.Header().Get("ETag"), thumbETag)
	}
	rec960 := getImg(largePNG, "800", "")
	cfg960, _, err := image.DecodeConfig(bytes.NewReader(rec960.Body.Bytes()))
	if rec960.Code != http.StatusOK || err != nil || cfg960.Width != 960 || cfg960.Height != 720 {
		t.Fatalf("w=800 got status=%d (%dx%d) err=%v, want 960x720", rec960.Code, cfg960.Width, cfg960.Height, err)
	}

	// Full-res original without w, or invalid/out-of-range w (0, -1, 1600, abc).
	for _, wParam := range []string{"", "0", "-5", "1600", "2400", "abc"} {
		recOrig := getImg(largePNG, wParam, "")
		if recOrig.Code != http.StatusOK || recOrig.Header().Get("Content-Type") != "image/png" || !bytes.Equal(recOrig.Body.Bytes(), largePNGBytes) {
			t.Fatalf("w=%q should serve original PNG: status=%d ct=%q len=%d", wParam, recOrig.Code, recOrig.Header().Get("Content-Type"), recOrig.Body.Len())
		}
	}

	// Transparent PNG -> PNG thumbnail preserving alpha.
	recAlpha := getImg(alphaPNG, "640", "")
	if recAlpha.Code != http.StatusOK || recAlpha.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("alpha thumb status=%d ct=%q, want 200 image/png", recAlpha.Code, recAlpha.Header().Get("Content-Type"))
	}
	cfgAlpha, formatAlpha, err := image.DecodeConfig(bytes.NewReader(recAlpha.Body.Bytes()))
	if err != nil || formatAlpha != "png" || cfgAlpha.Width != 640 || cfgAlpha.Height != 320 {
		t.Fatalf("alpha thumb decode=(%dx%d %s) err=%v, want 640x320 png", cfgAlpha.Width, cfgAlpha.Height, formatAlpha, err)
	}

	// Large JPEG -> 640x480 JPEG thumbnail.
	recJPG := getImg(largeJPEG, "640", "")
	cfgJPG, formatJPG, err := image.DecodeConfig(bytes.NewReader(recJPG.Body.Bytes()))
	if recJPG.Code != http.StatusOK || err != nil || formatJPG != "jpeg" || cfgJPG.Width != 640 || cfgJPG.Height != 480 {
		t.Fatalf("jpeg thumb status=%d (%dx%d %s) err=%v", recJPG.Code, cfgJPG.Width, cfgJPG.Height, formatJPG, err)
	}

	// Small 200x200 image must NOT be upscaled.
	recSmall := getImg(smallPNG, "640", "")
	if recSmall.Code != http.StatusOK || recSmall.Header().Get("Content-Type") != "image/png" || !bytes.Equal(recSmall.Body.Bytes(), smallPNGBytes) {
		t.Fatalf("small image should serve original unscaled: status=%d ct=%q len=%d", recSmall.Code, recSmall.Header().Get("Content-Type"), recSmall.Body.Len())
	}

	// WebP -> safe fallback to original.
	recWebP := getImg(webpFile, "640", "")
	if recWebP.Code != http.StatusOK || recWebP.Header().Get("Content-Type") != "image/webp" || !bytes.Equal(recWebP.Body.Bytes(), webpBytes) {
		t.Fatalf("webp fallback status=%d ct=%q len=%d", recWebP.Code, recWebP.Header().Get("Content-Type"), recWebP.Body.Len())
	}

	// Single-frame GIF -> resized to 640x320.
	recSingleGIF := getImg(singleGIF, "640", "")
	cfgGIF, _, err := image.DecodeConfig(bytes.NewReader(recSingleGIF.Body.Bytes()))
	if recSingleGIF.Code != http.StatusOK || err != nil || cfgGIF.Width != 640 || cfgGIF.Height != 320 {
		t.Fatalf("single-frame gif thumb status=%d (%dx%d) err=%v", recSingleGIF.Code, cfgGIF.Width, cfgGIF.Height, err)
	}

	// Multi-frame animated GIF -> safe fallback to original animated GIF.
	recAnimGIF := getImg(animGIF, "640", "")
	if recAnimGIF.Code != http.StatusOK || recAnimGIF.Header().Get("Content-Type") != "image/gif" || !bytes.Equal(recAnimGIF.Body.Bytes(), animGIFBytes) {
		t.Fatalf("animated gif fallback status=%d ct=%q len=%d", recAnimGIF.Code, recAnimGIF.Header().Get("Content-Type"), recAnimGIF.Body.Len())
	}

	// UploadDir images receive immutable Cache-Control on both original & thumbnail.
	recUpOrig := getImg(uploadedPNG, "", "")
	if recUpOrig.Code != http.StatusOK || recUpOrig.Header().Get("Cache-Control") != "private, max-age=86400, immutable" {
		t.Fatalf("upload orig status=%d cc=%q", recUpOrig.Code, recUpOrig.Header().Get("Cache-Control"))
	}
	recUpThumb := getImg(uploadedPNG, "640", "")
	if recUpThumb.Code != http.StatusOK || recUpThumb.Header().Get("Cache-Control") != "private, max-age=86400, immutable" {
		t.Fatalf("upload thumb status=%d cc=%q", recUpThumb.Code, recUpThumb.Header().Get("Cache-Control"))
	}
}

func TestSuperThumbLRUBudgetAndEviction(t *testing.T) {
	cache := newSuperThumbLRU(2, 100)
	k1 := superThumbCacheKey{path: "/a.png", modTimeNano: 1, size: 10, width: 640}
	k2 := superThumbCacheKey{path: "/b.png", modTimeNano: 1, size: 10, width: 640}
	k3 := superThumbCacheKey{path: "/c.png", modTimeNano: 1, size: 10, width: 640}

	cache.put(&superThumbCacheEntry{key: k1, data: make([]byte, 60)})
	cache.put(&superThumbCacheEntry{key: k2, data: make([]byte, 60)})
	// Exceeds 100 byte budget -> k1 evicted, k2 kept.
	if _, ok := cache.get(k1); ok {
		t.Fatalf("expected k1 evicted by byte budget")
	}
	if _, ok := cache.get(k2); !ok {
		t.Fatalf("expected k2 retained")
	}

	// Add smaller entries to test entry count cap & MRU promotion.
	cache.put(&superThumbCacheEntry{key: k1, data: make([]byte, 20)})
	// Order: k1 (MRU), k2 (LRU); promote k2 -> k1 becomes LRU.
	if _, ok := cache.get(k2); !ok {
		t.Fatalf("expected k2 hit")
	}
	cache.put(&superThumbCacheEntry{key: k3, data: make([]byte, 20)})
	if _, ok := cache.get(k1); ok {
		t.Fatalf("expected LRU k1 evicted by entry limit")
	}
	if _, ok := cache.get(k2); !ok {
		t.Fatalf("expected MRU k2 kept")
	}
	if _, ok := cache.get(k3); !ok {
		t.Fatalf("expected k3 kept")
	}

	// Oversized single entry must not evict working set.
	kBig := superThumbCacheKey{path: "/big.png", modTimeNano: 1, size: 10, width: 960}
	cache.put(&superThumbCacheEntry{key: kBig, data: make([]byte, 200)})
	if _, ok := cache.get(kBig); ok {
		t.Fatalf("oversized entry should not be cached")
	}
	if _, ok := cache.get(k2); !ok {
		t.Fatalf("working set entry k2 should survive oversized put")
	}
}

func makeSolidLargePNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		row := y * img.Stride
		for x := 0; x < w; x++ {
			off := row + x*4
			img.Pix[off+0] = c.R
			img.Pix[off+1] = c.G
			img.Pix[off+2] = c.B
			img.Pix[off+3] = c.A
		}
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSuperImageOverwriteInvalidatesThumbAndOriginalImmediately(t *testing.T) {
	env := newSuperTestEnv(t)

	redPNG := makeSolidLargePNG(t, 1200, 800, color.RGBA{R: 220, G: 30, B: 30, A: 255})
	bluePNG := makeSolidLargePNG(t, 1200, 800, color.RGBA{R: 25, G: 90, B: 235, A: 255})
	imgPath := writeTestFile(t, filepath.Join(env.threadsDir, "t100.d", "preview.png"), redPNG)
	t1 := time.Now().Add(-2 * time.Second).Truncate(time.Millisecond)
	if err := os.Chtimes(imgPath, t1, t1); err != nil {
		t.Fatal(err)
	}

	getImg := func(wParam, ifNoneMatch string) *httptest.ResponseRecorder {
		u := testOrigin + testImageAPIPath + "?path=" + url.QueryEscape(imgPath)
		if wParam != "" {
			u += "&w=" + wParam
		}
		req := httptest.NewRequest(http.MethodGet, u, nil)
		req.AddCookie(env.cookie)
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		return rec
	}

	// 1. Initial thumbnail request: 200, private, no-cache, strong ETag, red pixels.
	recThumbA := getImg("640", "")
	if recThumbA.Code != http.StatusOK {
		t.Fatalf("thumb A status=%d body=%q", recThumbA.Code, recThumbA.Body.String())
	}
	if cc := recThumbA.Header().Get("Cache-Control"); cc != "private, no-cache" {
		t.Fatalf("thumb A Cache-Control=%q, want private, no-cache", cc)
	}
	etagThumbA := recThumbA.Header().Get("ETag")
	if !strings.HasPrefix(etagThumbA, `"thumb-`) {
		t.Fatalf("thumb A ETag=%q", etagThumbA)
	}
	decA, _, err := image.Decode(bytes.NewReader(recThumbA.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode thumb A: %v", err)
	}
	rA, _, bA, _ := decA.At(320, 200).RGBA()
	if !(rA > bA*2) {
		t.Fatalf("expected red thumbnail A, got R=%d B=%d", rA>>8, bA>>8)
	}

	// 2. Unchanged revalidation returns 304 Not Modified with empty body.
	rec304 := getImg("640", etagThumbA)
	if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
		t.Fatalf("unchanged thumb revalidation status=%d len=%d, want 304", rec304.Code, rec304.Body.Len())
	}

	recOrigA := getImg("", "")
	if recOrigA.Code != http.StatusOK || recOrigA.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("orig A status=%d cc=%q", recOrigA.Code, recOrigA.Header().Get("Cache-Control"))
	}
	etagOrigA := recOrigA.Header().Get("ETag")

	// 3. Overwrite the exact same path in-place with blue image B (new content + mtime).
	writeTestFile(t, imgPath, bluePNG)
	t2 := t1.Add(1500 * time.Millisecond)
	if err := os.Chtimes(imgPath, t2, t2); err != nil {
		t.Fatal(err)
	}

	// 4. Same URL with stale If-None-Match MUST return 200 OK with fresh blue thumbnail & new ETag.
	recThumbB := getImg("640", etagThumbA)
	if recThumbB.Code != http.StatusOK {
		t.Fatalf("overwritten thumb B status=%d, want 200", recThumbB.Code)
	}
	if cc := recThumbB.Header().Get("Cache-Control"); cc != "private, no-cache" {
		t.Fatalf("thumb B Cache-Control=%q, want private, no-cache", cc)
	}
	etagThumbB := recThumbB.Header().Get("ETag")
	if etagThumbB == "" || etagThumbB == etagThumbA {
		t.Fatalf("expected new thumb ETag after overwrite: A=%q B=%q", etagThumbA, etagThumbB)
	}
	if bytes.Equal(recThumbA.Body.Bytes(), recThumbB.Body.Bytes()) {
		t.Fatalf("overwritten thumbnail returned stale bytes from A")
	}
	decB, _, err := image.Decode(bytes.NewReader(recThumbB.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode thumb B: %v", err)
	}
	rB, _, bB, _ := decB.At(320, 200).RGBA()
	if !(bB > rB*2) {
		t.Fatalf("expected blue thumbnail B after overwrite, got R=%d B=%d", rB>>8, bB>>8)
	}

	// 5. Same original URL with stale If-None-Match MUST also immediately serve image B.
	recOrigB := getImg("", etagOrigA)
	if recOrigB.Code != http.StatusOK || recOrigB.Header().Get("ETag") == etagOrigA || !bytes.Equal(recOrigB.Body.Bytes(), bluePNG) {
		t.Fatalf("overwritten orig B status=%d etag=%q (old %q) len=%d", recOrigB.Code, recOrigB.Header().Get("ETag"), etagOrigA, recOrigB.Body.Len())
	}
}

func TestSuperFileStreamingAndDownloadSecurity(t *testing.T) {
	env := newSuperTestEnv(t)
	threadsDir := filepath.Join(env.cfg.SuperHome, "threads", "t126.d")
	sshDir := filepath.Join(env.cfg.SuperHome, "threads", ".ssh")
	outsideDir := t.TempDir()
	for _, d := range []string{threadsDir, sshDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	mp4Bytes := append([]byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0x00, 0x00, 0x02, 0x00}, bytes.Repeat([]byte("V"), 64)...)
	mp3Bytes := append([]byte("ID3\x03\x00\x00\x00\x00\x00\x00"), bytes.Repeat([]byte("A"), 48)...)
	glbBytes := []byte("glTF\x02\x00\x00\x00model-bytes")
	htmlBytes := []byte("<html><script>alert(1)</script></html>")

	mp4Path := filepath.Join(threadsDir, "glb_explorer_actions.mp4")
	mp3Path := filepath.Join(threadsDir, "voice.mp3")
	glbPath := filepath.Join(threadsDir, "hero.glb")
	cnPDFPath := filepath.Join(threadsDir, "设计稿.pdf")
	htmlPath := filepath.Join(threadsDir, "evil.html")
	fakeMP4Path := filepath.Join(threadsDir, "fake.mp4")
	sshKeyPath := filepath.Join(sshDir, "id_ed25519")
	outsidePath := filepath.Join(outsideDir, "notes.txt")
	outsideMP4Path := filepath.Join(outsideDir, "compare_v1.mp4")
	escapeLink := filepath.Join(threadsDir, "escape.mp4")
	awsPath := filepath.Join(outsideDir, ".aws", "credentials")

	writeTestFile(t, mp4Path, mp4Bytes)
	writeTestFile(t, mp3Path, mp3Bytes)
	writeTestFile(t, glbPath, glbBytes)
	writeTestFile(t, cnPDFPath, []byte("%PDF-1.4\n"))
	writeTestFile(t, htmlPath, htmlBytes)
	writeTestFile(t, fakeMP4Path, htmlBytes)
	writeTestFile(t, sshKeyPath, []byte("PRIVATE KEY"))
	writeTestFile(t, awsPath, []byte("aws_secret_access_key=xxx"))
	writeTestFile(t, outsidePath, []byte("external-note"))
	writeTestFile(t, outsideMP4Path, mp4Bytes)
	if err := os.Symlink(sshKeyPath, escapeLink); err != nil {
		t.Fatal(err)
	}

	doReq := func(method, query string, authed bool, rangeHdr string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, testOrigin+"/api/file"+query, nil)
		if authed {
			req.AddCookie(env.cookie)
		}
		if rangeHdr != "" {
			req.Header.Set("Range", rangeHdr)
		}
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		return rec
	}

	// 1. Auth & method enforcement.
	if rec := doReq(http.MethodGet, "?path="+url.QueryEscape(mp4Path), false, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthed /api/file status=%d, want 401", rec.Code)
	}
	if rec := doReq(http.MethodPost, "?path="+url.QueryEscape(mp4Path), true, ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/file status=%d, want 405", rec.Code)
	}

	// 2. Inline MP4 playback: 200 OK, video/mp4, Accept-Ranges, no attachment, and 206 Partial Content.
	recFull := doReq(http.MethodGet, "?path="+url.QueryEscape(mp4Path), true, "")
	if recFull.Code != http.StatusOK {
		t.Fatalf("GET mp4 status=%d body=%s", recFull.Code, recFull.Body.String())
	}
	if ct := recFull.Header().Get("Content-Type"); ct != "video/mp4" {
		t.Fatalf("GET mp4 Content-Type=%q, want video/mp4", ct)
	}
	if cd := recFull.Header().Get("Content-Disposition"); cd != "" {
		t.Fatalf("inline mp4 should not set Content-Disposition, got %q", cd)
	}
	if ar := recFull.Header().Get("Accept-Ranges"); ar != "bytes" {
		t.Fatalf("GET mp4 Accept-Ranges=%q, want bytes", ar)
	}
	if !bytes.Equal(recFull.Body.Bytes(), mp4Bytes) {
		t.Fatalf("GET mp4 body mismatch: len=%d want=%d", recFull.Body.Len(), len(mp4Bytes))
	}

	recRange := doReq(http.MethodGet, "?path="+url.QueryEscape(mp4Path), true, "bytes=0-15")
	if recRange.Code != http.StatusPartialContent {
		t.Fatalf("Range GET mp4 status=%d, want 206", recRange.Code)
	}
	if cr := recRange.Header().Get("Content-Range"); cr != fmt.Sprintf("bytes 0-15/%d", len(mp4Bytes)) {
		t.Fatalf("Content-Range=%q", cr)
	}
	if !bytes.Equal(recRange.Body.Bytes(), mp4Bytes[:16]) {
		t.Fatalf("Range body mismatch")
	}

	// 3. MP4 with ?download=1 returns attachment Content-Disposition and separate ETag.
	recDL := doReq(http.MethodGet, "?path="+url.QueryEscape(mp4Path)+"&download=1", true, "")
	if recDL.Code != http.StatusOK {
		t.Fatalf("download mp4 status=%d", recDL.Code)
	}
	if cd := recDL.Header().Get("Content-Disposition"); !strings.Contains(cd, "attachment") || !strings.Contains(cd, "glb_explorer_actions.mp4") {
		t.Fatalf("download Content-Disposition=%q", cd)
	}
	if recDL.Header().Get("ETag") == recFull.Header().Get("ETag") {
		t.Fatalf("download ETag should differ from inline ETag")
	}

	// 4. Audio streaming supports audio/mpeg and Range.
	recMP3 := doReq(http.MethodGet, "?path="+url.QueryEscape(mp3Path), true, "bytes=0-9")
	if recMP3.Code != http.StatusPartialContent || recMP3.Header().Get("Content-Type") != "audio/mpeg" {
		t.Fatalf("Range mp3 status=%d ct=%q", recMP3.Code, recMP3.Header().Get("Content-Type"))
	}

	// 5. Non-media files (.glb, .pdf, .html) and fake .mp4 MUST always force attachment + octet-stream + nosniff + sandbox.
	for _, tc := range []struct {
		name string
		path string
	}{
		{"glb", glbPath},
		{"cn-pdf", cnPDFPath},
		{"html-xss", htmlPath},
		{"fake-mp4", fakeMP4Path},
	} {
		rec := doReq(http.MethodGet, "?path="+url.QueryEscape(tc.path), true, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", tc.name, rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/octet-stream" {
			t.Fatalf("%s Content-Type=%q, want application/octet-stream", tc.name, ct)
		}
		if cd := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") {
			t.Fatalf("%s Content-Disposition=%q, want attachment", tc.name, cd)
		}
		if nosniff := rec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
			t.Fatalf("%s X-Content-Type-Options=%q", tc.name, nosniff)
		}
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "sandbox") {
			t.Fatalf("%s CSP=%q", tc.name, csp)
		}
	}

	// 6. Arbitrary readable files outside super/threads/ stream and download cleanly.
	recOutMP4 := doReq(http.MethodGet, "?path="+url.QueryEscape(outsideMP4Path), true, "bytes=0-15")
	if recOutMP4.Code != http.StatusPartialContent || recOutMP4.Header().Get("Content-Type") != "video/mp4" {
		t.Fatalf("outside mp4 range status=%d ct=%q", recOutMP4.Code, recOutMP4.Header().Get("Content-Type"))
	}
	recOutTxt := doReq(http.MethodGet, "?path="+url.QueryEscape(outsidePath), true, "")
	if recOutTxt.Code != http.StatusOK || !strings.HasPrefix(recOutTxt.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("outside txt status=%d cd=%q", recOutTxt.Code, recOutTxt.Header().Get("Content-Disposition"))
	}

	// 7. Security rejections: sensitive creds/system paths, traversal, symlink to .ssh, directory, missing.
	for _, tc := range []struct {
		name   string
		path   string
		status int
	}{
		{"etc-passwd", "/etc/passwd", http.StatusForbidden},
		{"proc-environ", "/proc/self/environ", http.StatusForbidden},
		{"traversal", threadsDir + "/../../state/threads.json", http.StatusForbidden},
		{"symlink-to-ssh", escapeLink, http.StatusForbidden},
		{"ssh-secret", sshKeyPath, http.StatusForbidden},
		{"aws-secret", awsPath, http.StatusForbidden},
		{"dir", threadsDir, http.StatusBadRequest},
		{"missing", filepath.Join(threadsDir, "nope.mp4"), http.StatusNotFound},
	} {
		if rec := doReq(http.MethodGet, "?path="+url.QueryEscape(tc.path), true, ""); rec.Code != tc.status {
			t.Fatalf("%s status=%d, want %d (body=%s)", tc.name, rec.Code, tc.status, rec.Body.String())
		}
	}
}

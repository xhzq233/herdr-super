package terminal

import (
	"bytes"
	"encoding/json"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServePWAAssetsAndManifest(t *testing.T) {
	for path, size := range map[string]int{IconPath180: 180, IconPath512: 512} {
		recorder := httptest.NewRecorder()
		if !ServePWAAsset(recorder, httptest.NewRequest(http.MethodGet, path, nil)) {
			t.Fatalf("%s was not handled", path)
		}
		if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Type") != "image/png" {
			t.Fatalf("%s: status %d type %q", path, recorder.Code, recorder.Header().Get("Content-Type"))
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(recorder.Body.Bytes()))
		if err != nil || cfg.Width != size || cfg.Height != size {
			t.Fatalf("%s: bad PNG %v %+v", path, err, cfg)
		}
	}

	// Super owns /apple-touch-icon*.png; terminal ServePWAAsset must not claim them.
	for _, rootIcon := range []string{"/apple-touch-icon.png", "/apple-touch-icon-precomposed.png", "/manifest.webmanifest"} {
		recorder := httptest.NewRecorder()
		if ServePWAAsset(recorder, httptest.NewRequest(http.MethodGet, rootIcon, nil)) {
			t.Fatalf("ServePWAAsset unexpectedly claimed %s", rootIcon)
		}
	}

	// Manifest has start_url: "/terminal/", scope: "/", standalone, dark chrome.
	recorder := httptest.NewRecorder()
	if !ServePWAAsset(recorder, httptest.NewRequest(http.MethodGet, ManifestPath, nil)) {
		t.Fatal("manifest was not handled")
	}
	var manifest map[string]any
	if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &manifest) != nil {
		t.Fatalf("bad manifest: %d %s", recorder.Code, recorder.Body.String())
	}
	if manifest["display"] != "standalone" || manifest["start_url"] != "/terminal/" || manifest["scope"] != "/" {
		t.Fatalf("unexpected manifest routing: %+v", manifest)
	}
	if manifest["theme_color"] != "#000000" || manifest["background_color"] != "#000000" {
		t.Fatalf("unexpected manifest chrome: %+v", manifest)
	}

	// POST is rejected with 405.
	postRec := httptest.NewRecorder()
	if !ServePWAAsset(postRec, httptest.NewRequest(http.MethodPost, ManifestPath, nil)) {
		t.Fatal("POST manifest was not handled")
	}
	if postRec.Code != http.StatusMethodNotAllowed || postRec.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST manifest status=%d allow=%q", postRec.Code, postRec.Header().Get("Allow"))
	}

	// Head tags stay standalone with dark status bar.
	if !strings.Contains(pwaHead, `name="apple-mobile-web-app-status-bar-style" content="black"`) ||
		!strings.Contains(mobileHeadPrefix, "viewport-fit=cover") {
		t.Fatalf("pwaHead/mobileHeadPrefix missing expected iOS standalone tags")
	}
}

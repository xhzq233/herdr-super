package terminal

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

func TestFileBrowserBrowseAndDownload(t *testing.T) {
	dir := t.TempDir()
	name := "中文 file #1.html"
	content := []byte("<script>alert('must download, never execute')</script>")
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "folder"), 0o700); err != nil {
		t.Fatal(err)
	}

	h := NewHandler(http.NotFoundHandler(), Config{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !h.ServeHelper(w, r) {
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	request := func(route, target string) *http.Response {
		t.Helper()
		r, _ := http.NewRequest(http.MethodGet, server.URL+route+"?"+url.Values{"path": {target}}.Encode(), nil)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}

	response := request("/_herdr/files", dir)
	var listing struct {
		Path    string
		Entries []browserFile
	}
	if err := json.NewDecoder(response.Body).Decode(&listing); err != nil {
		t.Fatal(err)
	}
	if len(listing.Entries) != 2 || !listing.Entries[0].Directory || listing.Entries[1].Path != path {
		t.Fatalf("unexpected directory listing: %+v", listing)
	}

	response = request("/_herdr/download", path)
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || !bytes.Equal(body, content) {
		t.Fatalf("download failed: status %d", response.StatusCode)
	}
	if response.Header.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(response.Header.Get("Content-Disposition"), "attachment;") {
		t.Fatal("download could execute active content")
	}
	if response.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("file response allows caching")
	}

	response = request("/_herdr/files", filepath.Join(dir, "does-not-exist"))
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("missing file: %d", response.StatusCode)
	}
}

func TestFileBrowserBoundedPreviewAndBinary(t *testing.T) {
	dir := t.TempDir()
	text := strings.Repeat("中", filePreviewLimit)
	for _, item := range []struct {
		name    string
		content []byte
		binary  bool
	}{
		{"large.txt", []byte(text), false},
		{"binary.bin", []byte{0, 1, 255, 20}, true},
		{"doc.pdf", []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n"), true},
	} {
		path := filepath.Join(dir, item.name)
		if err := os.WriteFile(path, item.content, 0o600); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodGet, "/_herdr/files?"+url.Values{"path": {path}}.Encode(), nil)
		w := httptest.NewRecorder()
		ServeFileBrowser(w, r)
		var result map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		preview, exists := result["text"]
		var editable bool
		_ = json.Unmarshal(result["editable"], &editable)
		if editable {
			t.Fatalf("%s unexpectedly marked editable", item.name)
		}
		if item.binary {
			if exists {
				t.Fatalf("binary/non-text file %s offered as text", item.name)
			}
			continue
		}
		var decoded string
		if err := json.Unmarshal(preview, &decoded); err != nil {
			t.Fatal(err)
		}
		if !utf8.ValidString(decoded) || len(decoded) > filePreviewLimit || !strings.HasPrefix(text, decoded) {
			t.Fatal("preview corrupted multibyte text")
		}
		var truncated bool
		_ = json.Unmarshal(result["truncated"], &truncated)
		if !truncated {
			t.Fatal("large preview did not report truncation")
		}
	}
}

func TestFileBrowserHomePathsAndMethods(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, value := range []string{"", "~", "~/folder/.."} {
		got, err := fileBrowserPath(value)
		if err != nil || got != home {
			t.Fatalf("home expansion %q: %q %v", value, got, err)
		}
	}
	w := httptest.NewRecorder()
	ServeFileBrowser(w, httptest.NewRequest(http.MethodPost, "/_herdr/files", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatal("browser accepted POST operation")
	}
	w = httptest.NewRecorder()
	ServeFileBrowser(w, httptest.NewRequest(http.MethodPut, "/_herdr/download", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatal("download accepted PUT operation")
	}
}

func TestFileSaveRoundTripPermissionsAndConflict(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "script.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho v1\n"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o750); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(ServeFileBrowser))
	defer server.Close()

	putJSON := func(payload any, origin string) *http.Response {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPut, server.URL+"/_herdr/files", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}

	// Cross-origin PUT is rejected.
	if resp := putJSON(map[string]any{"path": path, "content": "hack", "version": "x"}, "https://evil.test"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin PUT status = %d, want 403", resp.StatusCode)
	}

	// Read file metadata + version.
	getResp, err := http.Get(server.URL + "/_herdr/files?" + url.Values{"path": {path}}.Encode())
	if err != nil {
		t.Fatal(err)
	}
	defer getResp.Body.Close()
	var fetched struct {
		Path     string `json:"path"`
		Text     string `json:"text"`
		Editable bool   `json:"editable"`
		Version  string `json:"version"`
	}
	if err := json.NewDecoder(getResp.Body).Decode(&fetched); err != nil {
		t.Fatal(err)
	}
	if !fetched.Editable || fetched.Version == "" || fetched.Text != "#!/bin/sh\necho v1\n" {
		t.Fatalf("unexpected GET payload: %+v", fetched)
	}

	// Missing version returns 428.
	if resp := putJSON(map[string]any{"path": path, "content": "v2"}, server.URL); resp.StatusCode != http.StatusPreconditionRequired {
		t.Fatalf("missing version status = %d, want 428", resp.StatusCode)
	}

	// Valid save updates file atomically and preserves 0750 mode.
	updated := "#!/bin/sh\necho 中文 v2\n"
	saveResp := putJSON(map[string]any{"path": path, "content": updated, "version": fetched.Version}, server.URL)
	if saveResp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(saveResp.Body)
		t.Fatalf("save failed: %d %s", saveResp.StatusCode, string(body))
	}
	var saved struct {
		Text     string `json:"text"`
		Size     int64  `json:"size"`
		Editable bool   `json:"editable"`
		Version  string `json:"version"`
	}
	if err := json.NewDecoder(saveResp.Body).Decode(&saved); err != nil {
		t.Fatal(err)
	}
	if !saved.Editable || saved.Text != updated || saved.Size != int64(len(updated)) || saved.Version == "" || saved.Version == fetched.Version {
		t.Fatalf("unexpected save response: %+v", saved)
	}
	diskBytes, err := os.ReadFile(path)
	if err != nil || string(diskBytes) != updated {
		t.Fatalf("disk content = %q, err = %v", string(diskBytes), err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o750 {
		t.Fatalf("mode = %o, want 0750 (err=%v)", info.Mode().Perm(), err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected no leftover temp files, got %d entries (err=%v)", len(entries), err)
	}

	// Stale version returns 409 Conflict without modifying file.
	if resp := putJSON(map[string]any{"path": path, "content": "stale overwrite", "version": fetched.Version}, server.URL); resp.StatusCode != http.StatusConflict {
		t.Fatalf("stale version status = %d, want 409", resp.StatusCode)
	}
	diskBytes, _ = os.ReadFile(path)
	if string(diskBytes) != updated {
		t.Fatalf("stale write clobbered file: %q", string(diskBytes))
	}

	// External modification detected via optimistic lock.
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho external\n"), 0o750); err != nil {
		t.Fatal(err)
	}
	if resp := putJSON(map[string]any{"path": path, "content": "v3", "version": saved.Version}, server.URL); resp.StatusCode != http.StatusConflict {
		t.Fatalf("external modification status = %d, want 409", resp.StatusCode)
	}
}

func TestFileSaveRejectsTraversalSymlinkBinarySizeAndReadOnly(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()

	normalPath := filepath.Join(dir, "notes.md")
	if err := os.WriteFile(normalPath, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	fileSymlink := filepath.Join(dir, "link.md")
	if err := os.Symlink(outsideFile, fileSymlink); err != nil {
		t.Fatal(err)
	}
	dirSymlink := filepath.Join(dir, "escape")
	if err := os.Symlink(outside, dirSymlink); err != nil {
		t.Fatal(err)
	}
	binaryPath := filepath.Join(dir, "data.bin")
	if err := os.WriteFile(binaryPath, []byte{0x00, 0x01, 0xff, 0x02}, 0o600); err != nil {
		t.Fatal(err)
	}
	pdfPath := filepath.Join(dir, "doc.pdf")
	if err := os.WriteFile(pdfPath, []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	largePath := filepath.Join(dir, "large.txt")
	if err := os.WriteFile(largePath, bytes.Repeat([]byte("a"), fileEditLimit+10), 0o600); err != nil {
		t.Fatal(err)
	}
	readonlyPath := filepath.Join(dir, "readonly.txt")
	if err := os.WriteFile(readonlyPath, []byte("locked"), 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(readonlyPath, 0o600) })

	roDir := filepath.Join(dir, "rodir")
	if err := os.Mkdir(roDir, 0o700); err != nil {
		t.Fatal(err)
	}
	roDirFile := filepath.Join(roDir, "file.txt")
	if err := os.WriteFile(roDirFile, []byte("inside rodir"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roDir, 0o700) })

	getMeta := func(p string) (editable bool, version string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/_herdr/files?"+url.Values{"path": {p}}.Encode(), nil)
		w := httptest.NewRecorder()
		ServeFileBrowser(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d", p, w.Code)
		}
		var m struct {
			Editable bool   `json:"editable"`
			Version  string `json:"version"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		return m.Editable, m.Version
	}

	for _, p := range []string{fileSymlink, filepath.Join(dirSymlink, "secret.txt"), readonlyPath, roDirFile, binaryPath, pdfPath, largePath} {
		if editable, _ := getMeta(p); editable {
			t.Fatalf("GET %s unexpectedly editable=true", p)
		}
	}

	_, normalVersion := getMeta(normalPath)

	doPut := func(path, content, version string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(map[string]any{"path": path, "content": content, "version": version})
		req := httptest.NewRequest(http.MethodPut, "http://terminal.test/_herdr/files", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://terminal.test")
		w := httptest.NewRecorder()
		ServeFileBrowser(w, req)
		return w
	}

	tests := []struct {
		name    string
		path    string
		content string
		version string
		want    int
	}{
		{"empty path", "", "x", "v", http.StatusBadRequest},
		{"relative path", "notes.md", "x", "v", http.StatusBadRequest},
		{"traversal dots", filepath.Join(dir, "sub") + "/../notes.md", "x", normalVersion, http.StatusBadRequest},
		{"home traversal", "~/../etc/passwd", "x", "v", http.StatusBadRequest},
		{"nul byte in path", normalPath + "\x00", "x", normalVersion, http.StatusBadRequest},
		{"missing file no create", filepath.Join(dir, "new.txt"), "x", "v", http.StatusNotFound},
		{"directory target", dir, "x", "v", http.StatusBadRequest},
		{"file symlink", fileSymlink, "pwn", "v", http.StatusForbidden},
		{"parent dir symlink", filepath.Join(dirSymlink, "secret.txt"), "pwn", "v", http.StatusForbidden},
		{"binary file", binaryPath, "text", "v", http.StatusUnsupportedMediaType},
		{"pdf file", pdfPath, "text", "v", http.StatusUnsupportedMediaType},
		{"oversized existing file", largePath, "small", "v", http.StatusRequestEntityTooLarge},
		{"oversized content", normalPath, strings.Repeat("x", fileEditLimit+1), normalVersion, http.StatusRequestEntityTooLarge},
		{"binary content into text file", normalPath, "abc\x00def", normalVersion, http.StatusBadRequest},
		{"readonly file", readonlyPath, "overwrite", "v", http.StatusForbidden},
		{"readonly dir", roDirFile, "overwrite", "v", http.StatusForbidden},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := doPut(tc.path, tc.content, tc.version)
			if w.Code != tc.want {
				t.Fatalf("%s: status = %d (%q), want %d", tc.name, w.Code, strings.TrimSpace(w.Body.String()), tc.want)
			}
		})
	}

	if got, _ := os.ReadFile(outsideFile); string(got) != "secret" {
		t.Fatalf("symlink target modified: %q", string(got))
	}
	if got, _ := os.ReadFile(readonlyPath); string(got) != "locked" {
		t.Fatalf("readonly file modified: %q", string(got))
	}
}

func TestFileSaveConcurrentOptimisticLock(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "race.txt")
	if err := os.WriteFile(path, []byte("initial"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/_herdr/files?"+url.Values{"path": {path}}.Encode(), nil)
	w := httptest.NewRecorder()
	ServeFileBrowser(w, r)
	var meta struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &meta); err != nil {
		t.Fatal(err)
	}

	const workers = 6
	results := make(chan int, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			raw, _ := json.Marshal(map[string]any{
				"path":    path,
				"content": strings.Repeat("x", id+1),
				"version": meta.Version,
			})
			req := httptest.NewRequest(http.MethodPut, "http://terminal.test/_herdr/files", bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", "http://terminal.test")
			rec := httptest.NewRecorder()
			ServeFileBrowser(rec, req)
			results <- rec.Code
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)

	okCount, conflictCount := 0, 0
	for code := range results {
		switch code {
		case http.StatusOK:
			okCount++
		case http.StatusConflict:
			conflictCount++
		default:
			t.Fatalf("unexpected concurrent status: %d", code)
		}
	}
	if okCount != 1 || conflictCount != workers-1 {
		t.Fatalf("concurrent saves: ok=%d conflict=%d, want ok=1 conflict=%d", okCount, conflictCount, workers-1)
	}
}

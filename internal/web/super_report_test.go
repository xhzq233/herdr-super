package web

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func putSuperReportJSON(t *testing.T, handler http.Handler, cookie *http.Cookie, payload any, origin, fetchSite, contentType string) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	switch v := payload.(type) {
	case string:
		body = strings.NewReader(v)
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(http.MethodPut, testOrigin+testReportAPIPath, body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if fetchSite != "" {
		req.Header.Set("Sec-Fetch-Site", fetchSite)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func getSuperReportJSON(t *testing.T, handler http.Handler, cookie *http.Cookie, targetPath string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, testOrigin+testReportAPIPath+"?path="+url.QueryEscape(targetPath), nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestSuperReportSaveAuthCSRFAndValidation(t *testing.T) {
	env := newSuperTestEnv(t)

	target := filepath.Join(env.threadsDir, "t088.d", "note.md")
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("initial\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	rec := putSuperReportJSON(t, env.srv, nil, map[string]any{"path": target, "content": "hacked", "version": "v1"}, testOrigin, "same-origin", "application/json")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated PUT status=%d, want 401", rec.Code)
	}

	rec = putSuperReportJSON(t, env.srv, env.cookie, map[string]any{"path": target, "content": "hacked", "version": "v1"}, "https://evil.example.com", "", "application/json")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin Origin PUT status=%d, want 403", rec.Code)
	}

	rec = putSuperReportJSON(t, env.srv, env.cookie, map[string]any{"path": target, "content": "hacked", "version": "v1"}, testOrigin, "cross-site", "application/json")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site Sec-Fetch-Site PUT status=%d, want 403", rec.Code)
	}

	rec = putSuperReportJSON(t, env.srv, env.cookie, `{"path":"`+target+`","content":"x","version":"v1"}`, testOrigin, "same-origin", "text/plain")
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("non-JSON Content-Type PUT status=%d, want 415", rec.Code)
	}

	for _, method := range []string{http.MethodPost, http.MethodDelete} {
		req := httptest.NewRequest(method, testOrigin+testReportAPIPath, nil)
		req.AddCookie(env.cookie)
		r := httptest.NewRecorder()
		env.srv.ServeHTTP(r, req)
		if r.Code != http.StatusMethodNotAllowed || r.Header().Get("Allow") != "GET, HEAD, PUT" {
			t.Fatalf("%s status=%d allow=%q, want 405 GET, HEAD, PUT", method, r.Code, r.Header().Get("Allow"))
		}
	}

	rec = putSuperReportJSON(t, env.srv, env.cookie, map[string]any{"path": target, "content": "x", "version": "v1", "extra": true}, testOrigin, "same-origin", "application/json")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field PUT status=%d, want 400", rec.Code)
	}

	rec = putSuperReportJSON(t, env.srv, env.cookie, `{"path":"`+target+`","content":"x","version":"v1"}{"x":1}`, testOrigin, "same-origin", "application/json")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("trailing JSON PUT status=%d, want 400", rec.Code)
	}

	rec = putSuperReportJSON(t, env.srv, env.cookie, map[string]any{"path": target, "version": "v1"}, testOrigin, "same-origin", "application/json")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing content PUT status=%d, want 400", rec.Code)
	}

	rec = putSuperReportJSON(t, env.srv, env.cookie, map[string]any{"path": target, "content": "x"}, testOrigin, "same-origin", "application/json")
	if rec.Code != http.StatusPreconditionRequired {
		t.Fatalf("missing version PUT status=%d, want 428", rec.Code)
	}

	got, err := os.ReadFile(target)
	if err != nil || string(got) != "initial\n" {
		t.Fatalf("target modified unexpectedly: %q (%v)", string(got), err)
	}
}

func TestSuperReportSaveRoundTripPermissionsConflictAndLegacyPath(t *testing.T) {
	env := newSuperTestEnv(t)

	txtPath := filepath.Join(env.threadsDir, "t088.d", "smoke.txt")
	if err := os.MkdirAll(filepath.Dir(txtPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(txtPath, []byte("line 1\n"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(txtPath, 0o750); err != nil {
		t.Fatal(err)
	}

	getRec := getSuperReportJSON(t, env.srv, env.cookie, txtPath)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET status=%d body=%s", getRec.Code, getRec.Body.String())
	}
	var fetched struct {
		Path           string `json:"path"`
		Content        string `json:"content"`
		Writable       bool   `json:"writable"`
		Version        string `json:"version"`
		ReadonlyReason string `json:"readonly_reason"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &fetched); err != nil {
		t.Fatal(err)
	}
	if !fetched.Writable || fetched.Version == "" || fetched.Content != "line 1\n" || fetched.ReadonlyReason != "" {
		t.Fatalf("unexpected GET payload: %+v", fetched)
	}

	updated := "第一行\n\t缩进第二行\n  two-space\n"
	putRec := putSuperReportJSON(t, env.srv, env.cookie, map[string]any{
		"path":    fetched.Path,
		"content": updated,
		"version": fetched.Version,
	}, testOrigin, "same-origin", "application/json; charset=utf-8")
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT status=%d body=%s", putRec.Code, putRec.Body.String())
	}
	var saved struct {
		OK       bool   `json:"ok"`
		Path     string `json:"path"`
		Content  string `json:"content"`
		Size     int64  `json:"size"`
		Writable bool   `json:"writable"`
		Version  string `json:"version"`
	}
	if err := json.Unmarshal(putRec.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	if !saved.OK || !saved.Writable || saved.Content != updated || saved.Size != int64(len(updated)) || saved.Version == "" || saved.Version == fetched.Version {
		t.Fatalf("unexpected PUT payload: %+v", saved)
	}
	diskBytes, err := os.ReadFile(txtPath)
	if err != nil || string(diskBytes) != updated {
		t.Fatalf("disk content=%q err=%v", string(diskBytes), err)
	}
	statAfter, err := os.Lstat(txtPath)
	if err != nil {
		t.Fatal(err)
	}
	if statAfter.Mode().Perm() != 0o750 {
		t.Fatalf("permissions=%o, want 0750", statAfter.Mode().Perm())
	}
	entries, err := os.ReadDir(filepath.Dir(txtPath))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".herdr-super-edit-") {
			t.Fatalf("leftover temp file: %s", e.Name())
		}
	}

	staleRec := putSuperReportJSON(t, env.srv, env.cookie, map[string]any{
		"path":    fetched.Path,
		"content": "stale overwrite",
		"version": fetched.Version,
	}, testOrigin, "same-origin", "application/json")
	if staleRec.Code != http.StatusConflict {
		t.Fatalf("stale version status=%d, want 409 (body=%s)", staleRec.Code, staleRec.Body.String())
	}
	diskBytes, _ = os.ReadFile(txtPath)
	if string(diskBytes) != updated {
		t.Fatalf("stale PUT modified disk: %q", string(diskBytes))
	}

	emptyRec := putSuperReportJSON(t, env.srv, env.cookie, map[string]any{
		"path":    saved.Path,
		"content": "",
		"version": saved.Version,
	}, testOrigin, "same-origin", "application/json")
	if emptyRec.Code != http.StatusOK {
		t.Fatalf("empty content PUT status=%d body=%s", emptyRec.Code, emptyRec.Body.String())
	}
	diskBytes, _ = os.ReadFile(txtPath)
	if len(diskBytes) != 0 {
		t.Fatalf("expected empty file, got %q", string(diskBytes))
	}
	statAfter, _ = os.Lstat(txtPath)
	if statAfter.Mode().Perm() != 0o750 {
		t.Fatalf("permissions after empty save=%o, want 0750", statAfter.Mode().Perm())
	}

	legacyPath := filepath.Join(env.threadsDir, "th-088.d", "smoke.txt")
	legacyRec := getSuperReportJSON(t, env.srv, env.cookie, legacyPath)
	if legacyRec.Code != http.StatusOK {
		t.Fatalf("legacy GET status=%d body=%s", legacyRec.Code, legacyRec.Body.String())
	}
	var legacyFetched struct {
		Path     string `json:"path"`
		Writable bool   `json:"writable"`
		Version  string `json:"version"`
	}
	if err := json.Unmarshal(legacyRec.Body.Bytes(), &legacyFetched); err != nil {
		t.Fatal(err)
	}
	if !legacyFetched.Writable || !strings.Contains(legacyFetched.Path, "/t088.d/smoke.txt") {
		t.Fatalf("unexpected legacy GET payload: %+v", legacyFetched)
	}
	saveCanonical := putSuperReportJSON(t, env.srv, env.cookie, map[string]any{
		"path":    legacyFetched.Path,
		"content": "saved via canonical\n",
		"version": legacyFetched.Version,
	}, testOrigin, "same-origin", "application/json")
	if saveCanonical.Code != http.StatusOK {
		t.Fatalf("canonical PUT status=%d body=%s", saveCanonical.Code, saveCanonical.Body.String())
	}

	ctxFile := filepath.Join(env.contextDir, "guide.md")
	if err := os.WriteFile(ctxFile, []byte("# Guide\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ctxFile, 0o644); err != nil {
		t.Fatal(err)
	}
	ctxGet := getSuperReportJSON(t, env.srv, env.cookie, ctxFile)
	var ctxFetched struct {
		Path     string `json:"path"`
		Writable bool   `json:"writable"`
		Version  string `json:"version"`
	}
	_ = json.Unmarshal(ctxGet.Body.Bytes(), &ctxFetched)
	ctxPut := putSuperReportJSON(t, env.srv, env.cookie, map[string]any{
		"path":    ctxFetched.Path,
		"content": "# Guide v2\n",
		"version": ctxFetched.Version,
	}, testOrigin, "same-origin", "application/json")
	if ctxPut.Code != http.StatusOK {
		t.Fatalf("context PUT status=%d body=%s", ctxPut.Code, ctxPut.Body.String())
	}
	if st, err := os.Lstat(ctxFile); err != nil || st.Mode().Perm() != 0o644 {
		t.Fatalf("context perms=%v err=%v, want 0644", st, err)
	}
}

func TestSuperReportSavePathSymlinkBinaryAndSizeSecurity(t *testing.T) {
	env := newSuperTestEnv(t)

	realDir := filepath.Join(env.threadsDir, "real.d")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	realFile := filepath.Join(realDir, "report.md")
	if err := os.WriteFile(realFile, []byte("real content\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(env.outsideDir, "workspace-note.md")
	if err := os.WriteFile(outsideFile, []byte("workspace note\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sshFile := writeTestFile(t, filepath.Join(env.outsideDir, ".ssh", "config"), []byte("Host demo\n"))
	escapeLink := filepath.Join(env.threadsDir, "escape.md")
	if err := os.Symlink(sshFile, escapeLink); err != nil {
		t.Fatal(err)
	}
	internalLink := filepath.Join(env.threadsDir, "internal-link.md")
	if err := os.Symlink(realFile, internalLink); err != nil {
		t.Fatal(err)
	}
	dirLink := filepath.Join(env.threadsDir, "dir-link")
	if err := os.Symlink(realDir, dirLink); err != nil {
		t.Fatal(err)
	}
	pngFile := filepath.Join(env.threadsDir, "pic.png")
	if err := os.WriteFile(pngFile, []byte("\x89PNG\r\n\x1a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	binFile := filepath.Join(env.threadsDir, "bin.md")
	if err := os.WriteFile(binFile, []byte{0x00, 0x01, 0x02, 0xff}, 0o600); err != nil {
		t.Fatal(err)
	}
	hugeFile := filepath.Join(env.threadsDir, "huge.md")
	if err := os.WriteFile(hugeFile, bytes.Repeat([]byte("a"), superReportMaxBytes+32), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, linkPath := range []string{internalLink, filepath.Join(dirLink, "report.md")} {
		g := getSuperReportJSON(t, env.srv, env.cookie, linkPath)
		if g.Code != http.StatusOK {
			t.Fatalf("GET symlink %q status=%d, want 200", linkPath, g.Code)
		}
		var payload struct {
			Writable       bool   `json:"writable"`
			Version        string `json:"version"`
			ReadonlyReason string `json:"readonly_reason"`
		}
		_ = json.Unmarshal(g.Body.Bytes(), &payload)
		if payload.Writable || payload.ReadonlyReason == "" {
			t.Fatalf("symlink %q unexpectedly writable: %+v", linkPath, payload)
		}
		p := putSuperReportJSON(t, env.srv, env.cookie, map[string]any{
			"path":    linkPath,
			"content": "symlink overwrite",
			"version": payload.Version,
		}, testOrigin, "same-origin", "application/json")
		if p.Code != http.StatusForbidden {
			t.Fatalf("PUT symlink %q status=%d, want 403 (body=%s)", linkPath, p.Code, p.Body.String())
		}
	}

	// Non-sensitive files outside super/threads/ are readable and editable directly.
	outGet := getSuperReportJSON(t, env.srv, env.cookie, outsideFile)
	if outGet.Code != http.StatusOK {
		t.Fatalf("GET outsideFile status=%d body=%s", outGet.Code, outGet.Body.String())
	}
	var outFetched struct {
		Path     string `json:"path"`
		Writable bool   `json:"writable"`
		Version  string `json:"version"`
	}
	_ = json.Unmarshal(outGet.Body.Bytes(), &outFetched)
	if !outFetched.Writable {
		t.Fatalf("outsideFile should be writable: %+v", outFetched)
	}
	outPut := putSuperReportJSON(t, env.srv, env.cookie, map[string]any{
		"path":    outFetched.Path,
		"content": "updated workspace note\n",
		"version": outFetched.Version,
	}, testOrigin, "same-origin", "application/json")
	if outPut.Code != http.StatusOK {
		t.Fatalf("PUT outsideFile status=%d body=%s", outPut.Code, outPut.Body.String())
	}

	for _, badPath := range []string{
		sshFile,
		escapeLink,
		env.threadsDir + "/../secret/workspace-note.md",
		env.threadsDir + "/./real.d/report.md",
		"/etc/passwd",
		"/proc/self/environ",
		"threads/real.d/report.md",
		filepath.Join(env.outsideDir, ".ssh", "nonexistent.md"),
	} {
		p := putSuperReportJSON(t, env.srv, env.cookie, map[string]any{
			"path":    badPath,
			"content": "bad",
			"version": "v1",
		}, testOrigin, "same-origin", "application/json")
		if p.Code != http.StatusForbidden {
			t.Fatalf("PUT badPath=%q status=%d, want 403 (body=%s)", badPath, p.Code, p.Body.String())
		}
	}

	p := putSuperReportJSON(t, env.srv, env.cookie, map[string]any{
		"path":    filepath.Join(env.threadsDir, "missing.md"),
		"content": "new",
		"version": "v1",
	}, testOrigin, "same-origin", "application/json")
	if p.Code != http.StatusNotFound {
		t.Fatalf("PUT missing status=%d, want 404", p.Code)
	}

	p = putSuperReportJSON(t, env.srv, env.cookie, map[string]any{
		"path":    realDir,
		"content": "dir",
		"version": "v1",
	}, testOrigin, "same-origin", "application/json")
	if p.Code != http.StatusBadRequest {
		t.Fatalf("PUT dir status=%d, want 400", p.Code)
	}

	for _, binPath := range []string{pngFile, binFile} {
		p := putSuperReportJSON(t, env.srv, env.cookie, map[string]any{
			"path":    binPath,
			"content": "text",
			"version": "v1",
		}, testOrigin, "same-origin", "application/json")
		if p.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("PUT binary %q status=%d, want 415 (body=%s)", binPath, p.Code, p.Body.String())
		}
	}

	p = putSuperReportJSON(t, env.srv, env.cookie, map[string]any{
		"path":    hugeFile,
		"content": "small",
		"version": "v1",
	}, testOrigin, "same-origin", "application/json")
	if p.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("PUT huge existing file status=%d, want 413", p.Code)
	}

	var realFetched struct {
		Path    string `json:"path"`
		Version string `json:"version"`
	}
	_ = json.Unmarshal(getSuperReportJSON(t, env.srv, env.cookie, realFile).Body.Bytes(), &realFetched)

	p = putSuperReportJSON(t, env.srv, env.cookie, map[string]any{
		"path":    realFetched.Path,
		"content": "bad\x00nul",
		"version": realFetched.Version,
	}, testOrigin, "same-origin", "application/json")
	if p.Code != http.StatusBadRequest {
		t.Fatalf("PUT NUL content status=%d, want 400", p.Code)
	}

	p = putSuperReportJSON(t, env.srv, env.cookie, map[string]any{
		"path":    realFetched.Path,
		"content": "bad\x07bell",
		"version": realFetched.Version,
	}, testOrigin, "same-origin", "application/json")
	if p.Code != http.StatusBadRequest {
		t.Fatalf("PUT control-byte content status=%d, want 400", p.Code)
	}

	p = putSuperReportJSON(t, env.srv, env.cookie, map[string]any{
		"path":    realFetched.Path,
		"content": strings.Repeat("x", superReportMaxBytes+1),
		"version": realFetched.Version,
	}, testOrigin, "same-origin", "application/json")
	if p.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("PUT >512KB payload status=%d, want 413", p.Code)
	}

	if b, _ := os.ReadFile(realFile); string(b) != "real content\n" {
		t.Fatalf("realFile altered: %q", string(b))
	}
	if b, _ := os.ReadFile(outsideFile); string(b) != "updated workspace note\n" {
		t.Fatalf("outsideFile unexpected content: %q", string(b))
	}
	if b, _ := os.ReadFile(sshFile); string(b) != "Host demo\n" {
		t.Fatalf("sshFile altered: %q", string(b))
	}
	if lst, err := os.Lstat(internalLink); err != nil || lst.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("internalLink no longer a symlink: %v %v", lst, err)
	}
}

func TestSuperReportSaveReadOnlyFileAndDirRejected(t *testing.T) {
	env := newSuperTestEnv(t)

	roFile := filepath.Join(env.threadsDir, "readonly.md")
	if err := os.WriteFile(roFile, []byte("readonly body\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roFile, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roFile, 0o600) })

	g := getSuperReportJSON(t, env.srv, env.cookie, roFile)
	if g.Code != http.StatusOK {
		t.Fatalf("GET roFile status=%d", g.Code)
	}
	var roResp struct {
		Path           string `json:"path"`
		Writable       bool   `json:"writable"`
		Version        string `json:"version"`
		ReadonlyReason string `json:"readonly_reason"`
	}
	_ = json.Unmarshal(g.Body.Bytes(), &roResp)
	if roResp.Writable || roResp.ReadonlyReason == "" {
		t.Fatalf("roFile GET should report writable=false: %+v", roResp)
	}
	p := putSuperReportJSON(t, env.srv, env.cookie, map[string]any{
		"path":    roResp.Path,
		"content": "modified",
		"version": roResp.Version,
	}, testOrigin, "same-origin", "application/json")
	if p.Code != http.StatusForbidden {
		t.Fatalf("PUT roFile status=%d, want 403 (body=%s)", p.Code, p.Body.String())
	}

	roDir := filepath.Join(env.threadsDir, "ro-dir")
	if err := os.MkdirAll(roDir, 0o700); err != nil {
		t.Fatal(err)
	}
	inRoDir := filepath.Join(roDir, "doc.md")
	if err := os.WriteFile(inRoDir, []byte("in ro dir\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roDir, 0o700) })

	g2 := getSuperReportJSON(t, env.srv, env.cookie, inRoDir)
	if g2.Code != http.StatusOK {
		t.Fatalf("GET inRoDir status=%d", g2.Code)
	}
	var roDirResp struct {
		Path           string `json:"path"`
		Writable       bool   `json:"writable"`
		Version        string `json:"version"`
		ReadonlyReason string `json:"readonly_reason"`
	}
	_ = json.Unmarshal(g2.Body.Bytes(), &roDirResp)
	if roDirResp.Writable || roDirResp.ReadonlyReason == "" {
		t.Fatalf("inRoDir GET should report writable=false: %+v", roDirResp)
	}
	p2 := putSuperReportJSON(t, env.srv, env.cookie, map[string]any{
		"path":    roDirResp.Path,
		"content": "modified",
		"version": roDirResp.Version,
	}, testOrigin, "same-origin", "application/json")
	if p2.Code != http.StatusForbidden {
		t.Fatalf("PUT inRoDir status=%d, want 403 (body=%s)", p2.Code, p2.Body.String())
	}
	if b, _ := os.ReadFile(inRoDir); string(b) != "in ro dir\n" {
		t.Fatalf("inRoDir altered: %q", string(b))
	}
}

func TestSuperReportGETETag304AndGzipCompression(t *testing.T) {
	env := newSuperTestEnv(t)

	reportPath := filepath.Join(env.threadsDir, "t091.d", "analysis.md")
	if err := os.MkdirAll(filepath.Dir(reportPath), 0o700); err != nil {
		t.Fatal(err)
	}
	bodyText := "# Performance Report\n\n" + strings.Repeat("Detailed metric row for compression test.\n", 40)
	if err := os.WriteFile(reportPath, []byte(bodyText), 0o600); err != nil {
		t.Fatal(err)
	}

	doGet := func(headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, testOrigin+testReportAPIPath+"?path="+url.QueryEscape(reportPath), nil)
		req.AddCookie(env.cookie)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		return rec
	}

	// 1. Plain GET returns strong ETag and private, no-cache.
	rec1 := doGet(nil)
	if rec1.Code != http.StatusOK {
		t.Fatalf("GET report status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	etag1 := rec1.Header().Get("ETag")
	if etag1 == "" {
		t.Fatalf("GET report missing ETag header")
	}
	if cc := rec1.Header().Get("Cache-Control"); cc != "private, no-cache" {
		t.Fatalf("GET report Cache-Control=%q, want private, no-cache", cc)
	}
	if vary := rec1.Header().Get("Vary"); vary != "Accept-Encoding" {
		t.Fatalf("GET report Vary=%q, want Accept-Encoding", vary)
	}

	// 2. Matching If-None-Match returns 304 Not Modified with empty body.
	rec304 := doGet(map[string]string{"If-None-Match": etag1})
	if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
		t.Fatalf("GET report 304 status=%d len=%d", rec304.Code, rec304.Body.Len())
	}
	if rec304.Header().Get("ETag") != etag1 {
		t.Fatalf("GET report 304 ETag=%q, want %q", rec304.Header().Get("ETag"), etag1)
	}

	// 3. Accept-Encoding: gzip compresses report JSON via pooled gzip writer.
	recGz := doGet(map[string]string{"Accept-Encoding": "gzip"})
	if recGz.Code != http.StatusOK {
		t.Fatalf("GET report gzip status=%d", recGz.Code)
	}
	if ce := recGz.Header().Get("Content-Encoding"); ce != "gzip" {
		t.Fatalf("GET report Content-Encoding=%q, want gzip", ce)
	}
	if cl := recGz.Header().Get("Content-Length"); cl != strconv.Itoa(recGz.Body.Len()) {
		t.Fatalf("GET report gzip Content-Length=%q, actual=%d", cl, recGz.Body.Len())
	}
	gzr, err := gzip.NewReader(bytes.NewReader(recGz.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	unzipped, err := io.ReadAll(gzr)
	_ = gzr.Close()
	if err != nil {
		t.Fatalf("gzip read: %v", err)
	}
	var payload struct {
		Content string `json:"content"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(unzipped, &payload); err != nil {
		t.Fatalf("decode unzipped report: %v", err)
	}
	if payload.Content != bodyText {
		t.Fatalf("unzipped report content mismatch")
	}

	// 4. PUT updates report (preserving Cache-Control: no-store) and invalidates ETag.
	putRec := putSuperReportJSON(t, env.srv, env.cookie, map[string]any{
		"path":    reportPath,
		"content": bodyText + "updated line\n",
		"version": payload.Version,
	}, testOrigin, "same-origin", "application/json")
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT report status=%d body=%s", putRec.Code, putRec.Body.String())
	}
	if cc := putRec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("PUT report Cache-Control=%q, want no-store", cc)
	}
	recAfter := doGet(map[string]string{"If-None-Match": etag1})
	if recAfter.Code != http.StatusOK || recAfter.Header().Get("ETag") == etag1 {
		t.Fatalf("expected 200 with fresh ETag after PUT: status=%d etag=%q old=%q", recAfter.Code, recAfter.Header().Get("ETag"), etag1)
	}
}

func TestSuperThreadExportGzipCompression(t *testing.T) {
	env := newSuperTestEnv(t)
	longText := strings.Repeat("Export compression verification line for thread history.\n", 25)
	seedSuperStoreV2(t, env.cfg.ThreadsFile, []superSeedThread{{
		Thread: superThread{
			ID:        "t092",
			Title:     "导出压缩测试",
			Source:    "本地",
			CreatedAt: "2026-12-06T01:00:00Z",
			UpdatedAt: "2026-12-06T01:05:00Z",
		},
		Messages: []superMessage{
			{ID: "m-001", Role: "user", Text: longText, TS: "2026-12-06T01:00:00Z"},
			{ID: "m-002", Role: "super_to_thread", Text: "internal task", TS: "2026-12-06T01:01:00Z"},
			{ID: "m-003", Role: "super", Text: longText, TS: "2026-12-06T01:02:00Z"},
		},
	}})

	for _, tc := range []struct {
		query  string
		expect string
		forbid string
	}{
		{"?format=md&scope=visible", "Export compression verification line", "internal task"},
		{"?format=json&scope=visible", `"scope": "visible"`, "internal task"},
		{"?format=md&scope=all", "internal task", ""},
	} {
		req := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath+"/t092/export"+tc.query, nil)
		req.AddCookie(env.cookie)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("export %s status=%d", tc.query, rec.Code)
		}
		if rec.Header().Get("Vary") != "Accept-Encoding" || rec.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("export %s headers vary=%q ce=%q", tc.query, rec.Header().Get("Vary"), rec.Header().Get("Content-Encoding"))
		}
		if rec.Header().Get("Content-Length") != strconv.Itoa(rec.Body.Len()) {
			t.Fatalf("export %s Content-Length=%q actual=%d", tc.query, rec.Header().Get("Content-Length"), rec.Body.Len())
		}
		gzr, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
		if err != nil {
			t.Fatalf("export %s gzip.NewReader: %v", tc.query, err)
		}
		plain, err := io.ReadAll(gzr)
		_ = gzr.Close()
		if err != nil {
			t.Fatalf("export %s gunzip: %v", tc.query, err)
		}
		if !strings.Contains(string(plain), tc.expect) {
			t.Fatalf("export %s missing %q", tc.query, tc.expect)
		}
		if tc.forbid != "" && strings.Contains(string(plain), tc.forbid) {
			t.Fatalf("export %s leaked %q", tc.query, tc.forbid)
		}
	}
}

package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeTinyPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(1, 1, color.RGBA{0x44, 0x88, 0xff, 0xff})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestSuperThreadFilesAuthAndSecurityBoundaries(t *testing.T) {
	env := newSuperTestEnv(t)

	workspace := filepath.Join(t.TempDir(), "project")
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(filepath.Join(workspace, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workspace, "node_modules", "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workspace, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workspace, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workspace, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(workspace, "README.md"), []byte("# Demo\n\nHello **world**"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "src", "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, ".env"), []byte("KEY=val\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, ".claude", "settings.json"), []byte(`{"model":"sonnet"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, ".ssh", "id_rsa"), []byte("SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, ".DS_Store"), []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "shot.png"), makeTinyPNGBytes(t), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "fake.png"), []byte("<html><script>alert(1)</script></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "icon.svg"), []byte("<svg><script>alert(1)</script></svg>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "blob.bin"), []byte{0x00, 0x01, 0x02, 0xff}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "big.txt"), bytes.Repeat([]byte("a"), superFilePreviewMaxBytes+1024), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("TOP_SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.png"), makeTinyPNGBytes(t), 0o644); err != nil {
		t.Fatal(err)
	}
	// Symlinks: one inside workspace (allowed), three escaping outside (forbidden).
	if err := os.Symlink(filepath.Join(workspace, "src", "main.go"), filepath.Join(workspace, "main-link.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(workspace, "escape.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.png"), filepath.Join(workspace, "escape.png")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(workspace, "escape-dir")); err != nil {
		t.Fatal(err)
	}

	artifactsDir := filepath.Join(env.cfg.SuperHome, "threads", "t001.d")
	if err := os.MkdirAll(artifactsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artifactsDir, "report.md"), []byte("# Artifact\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	metaBytes, _ := json.Marshal(map[string]any{"cwd": workspace, "machine": "local"})
	remoteMetaBytes, _ := json.Marshal(map[string]any{"cwd": "/Users/alice/dev/app", "machine": "remote-mac"})
	seedSuperStore(t, env.cfg.ThreadsFile, []superThread{
		{ID: "t001", Title: "主项目", Meta: metaBytes, UpdatedAt: "2026-12-04T10:00:00Z"},
		{ID: "t002", Title: "远端项目", Meta: remoteMetaBytes, UpdatedAt: "2026-12-04T09:00:00Z"},
		{ID: "t003", Title: "无工作目录", UpdatedAt: "2026-12-04T08:00:00Z"},
	})

	doReq := func(method, target string, auth bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, testOrigin+target, nil)
		if auth {
			req.AddCookie(env.cookie)
		}
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		return rec
	}

	// 1. Auth required on /files, /file, /raw.
	for _, ep := range []string{
		testThreadsAPIPath + "/t001/files",
		testThreadsAPIPath + "/t001/file?path=README.md",
		testThreadsAPIPath + "/t001/raw?path=shot.png",
	} {
		if rec := doReq(http.MethodGet, ep, false); rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauth GET %s = %d, want 401", ep, rec.Code)
		}
	}

	// 2. Write methods disallowed (read-only API).
	for _, ep := range []string{
		testThreadsAPIPath + "/t001/files",
		testThreadsAPIPath + "/t001/file?path=README.md",
		testThreadsAPIPath + "/t001/raw?path=shot.png",
	} {
		if rec := doReq(http.MethodPost, ep, true); rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST %s = %d, want 405", ep, rec.Code)
		}
	}

	// 3. Default listing reveals ordinary dotfiles (.git, .env, .claude) and node_modules,
	// while still filtering sensitive names (.ssh), .DS_Store, and escaping symlinks.
	rec := doReq(http.MethodGet, testThreadsAPIPath+"/t001/files", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /files = %d body=%s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Available   bool                         `json:"available"`
		Scope       string                       `json:"scope"`
		ShowHidden  bool                         `json:"show_hidden"`
		Entries     []superFileEntry             `json:"entries"`
		HiddenCount int                          `json:"hidden_count"`
		Roots       map[string]superFileRootInfo `json:"roots"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if !listResp.Available || listResp.Scope != "cwd" || !listResp.ShowHidden {
		t.Fatalf("unexpected list header: %+v", listResp)
	}
	if !listResp.Roots["cwd"].Available || !listResp.Roots["artifacts"].Available {
		t.Fatalf("expected both cwd and artifacts roots available: %+v", listResp.Roots)
	}
	if listResp.HiddenCount != 1 {
		t.Fatalf("expected hidden_count == 1 (.ssh), got %d", listResp.HiddenCount)
	}
	names := map[string]bool{}
	for _, e := range listResp.Entries {
		names[e.Name] = true
	}
	for _, want := range []string{"src", "README.md", "main-link.go", ".git", ".claude", ".env", "node_modules"} {
		if !names[want] {
			t.Fatalf("expected %q in default listing; got %v", want, names)
		}
	}
	for _, forbidden := range []string{".ssh", ".DS_Store", "escape.txt", "escape.png", "escape-dir"} {
		if names[forbidden] {
			t.Fatalf("default listing must not include %q; got %v", forbidden, names)
		}
	}
	if len(listResp.Entries) > 0 && !listResp.Entries[0].Directory {
		t.Fatalf("expected directories sorted before files; first entry = %+v", listResp.Entries[0])
	}
	// Ordinary workspace dotdir (.claude) is readable; sensitive (.ssh) is 403.
	if r := doReq(http.MethodGet, testThreadsAPIPath+"/t001/file?path=.claude/settings.json", true); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), "sonnet") {
		t.Fatalf("GET .claude/settings.json status=%d body=%s", r.Code, r.Body.String())
	}
	if r := doReq(http.MethodGet, testThreadsAPIPath+"/t001/files?path=.ssh", true); r.Code != http.StatusForbidden {
		t.Fatalf("GET .ssh status=%d, want 403", r.Code)
	}
	if r := doReq(http.MethodGet, testThreadsAPIPath+"/t001/file?path=.ssh/id_rsa", true); r.Code != http.StatusForbidden {
		t.Fatalf("GET .ssh/id_rsa status=%d, want 403", r.Code)
	}

	// 4. Explicit show_hidden=0 hides dotfiles/node_modules and still omits escaping symlinks.
	recHidden := doReq(http.MethodGet, testThreadsAPIPath+"/t001/files?show_hidden=0", true)
	if recHidden.Code != http.StatusOK {
		t.Fatalf("GET /files?show_hidden=0 = %d", recHidden.Code)
	}
	var hiddenResp struct {
		ShowHidden  bool             `json:"show_hidden"`
		HiddenCount int              `json:"hidden_count"`
		Entries     []superFileEntry `json:"entries"`
	}
	if err := json.Unmarshal(recHidden.Body.Bytes(), &hiddenResp); err != nil {
		t.Fatal(err)
	}
	if hiddenResp.ShowHidden || hiddenResp.HiddenCount < 4 {
		t.Fatalf("show_hidden=0 unexpected meta: %+v", hiddenResp)
	}
	hiddenNames := map[string]bool{}
	for _, e := range hiddenResp.Entries {
		hiddenNames[e.Name] = true
	}
	for _, hidden := range []string{".git", ".claude", ".env", "node_modules", ".ssh", "escape.txt", "escape-dir"} {
		if hiddenNames[hidden] {
			t.Fatalf("show_hidden=0 must omit %q; got %v", hidden, hiddenNames)
		}
	}

	// 5. Traversal & symlink escape attempts all return 403/400.
	badPaths := []string{
		"../outside/secret.txt",
		"src/../../outside/secret.txt",
		"/etc/passwd",
		"escape.txt",
		"escape-dir/secret.txt",
		"src/./main.go",
		"src\\main.go",
	}
	for _, p := range badPaths {
		q := url.QueryEscape(p)
		if r := doReq(http.MethodGet, testThreadsAPIPath+"/t001/file?path="+q, true); r.Code != http.StatusForbidden && r.Code != http.StatusBadRequest {
			t.Fatalf("GET /file?path=%q status=%d body=%s, want 403/400", p, r.Code, r.Body.String())
		}
	}
	if r := doReq(http.MethodGet, testThreadsAPIPath+"/t001/files?path=escape-dir", true); r.Code != http.StatusForbidden {
		t.Fatalf("GET /files?path=escape-dir status=%d, want 403", r.Code)
	}
	if r := doReq(http.MethodGet, testThreadsAPIPath+"/t001/raw?path=escape.png", true); r.Code != http.StatusForbidden {
		t.Fatalf("GET /raw?path=escape.png status=%d, want 403", r.Code)
	}

	// 6. Artifacts scope works cleanly.
	recArt := doReq(http.MethodGet, testThreadsAPIPath+"/t001/file?scope=artifacts&path=report.md", true)
	if recArt.Code != http.StatusOK {
		t.Fatalf("GET artifacts report.md = %d body=%s", recArt.Code, recArt.Body.String())
	}
	var artFile map[string]any
	if err := json.Unmarshal(recArt.Body.Bytes(), &artFile); err != nil {
		t.Fatal(err)
	}
	if artFile["kind"] != "markdown" || artFile["content"] != "# Artifact\n" {
		t.Fatalf("unexpected artifacts file response: %+v", artFile)
	}

	// 7. Code, internal symlink, binary, too_large, valid PNG, fake PNG, and SVG handling.
	recCode := doReq(http.MethodGet, testThreadsAPIPath+"/t001/file?path=main-link.go", true)
	if recCode.Code != http.StatusOK {
		t.Fatalf("internal symlink main-link.go status=%d", recCode.Code)
	}
	var codeResp map[string]any
	_ = json.Unmarshal(recCode.Body.Bytes(), &codeResp)
	if codeResp["kind"] != "code" || codeResp["lang"] != "go" {
		t.Fatalf("unexpected code response: %+v", codeResp)
	}

	recBin := doReq(http.MethodGet, testThreadsAPIPath+"/t001/file?path=blob.bin", true)
	var binResp map[string]any
	_ = json.Unmarshal(recBin.Body.Bytes(), &binResp)
	if recBin.Code != http.StatusOK || binResp["kind"] != "binary" || binResp["content"] != nil {
		t.Fatalf("expected safe binary degradation: status=%d resp=%+v", recBin.Code, binResp)
	}

	recBig := doReq(http.MethodGet, testThreadsAPIPath+"/t001/file?path=big.txt", true)
	var bigResp map[string]any
	_ = json.Unmarshal(recBig.Body.Bytes(), &bigResp)
	if recBig.Code != http.StatusOK || bigResp["kind"] != "too_large" || bigResp["content"] != nil {
		t.Fatalf("expected safe too_large degradation: status=%d resp=%+v", recBig.Code, bigResp)
	}

	recImg := doReq(http.MethodGet, testThreadsAPIPath+"/t001/file?path=shot.png", true)
	var imgResp map[string]any
	_ = json.Unmarshal(recImg.Body.Bytes(), &imgResp)
	if recImg.Code != http.StatusOK || imgResp["kind"] != "image" || !strings.Contains(fmt.Sprint(imgResp["raw_url"]), "/raw?") {
		t.Fatalf("expected image metadata with raw_url: %+v", imgResp)
	}

	recRaw := doReq(http.MethodGet, testThreadsAPIPath+"/t001/raw?path=shot.png", true)
	if recRaw.Code != http.StatusOK || recRaw.Header().Get("Content-Type") != "image/png" ||
		!strings.Contains(recRaw.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("GET /raw shot.png status=%d ct=%q csp=%q", recRaw.Code, recRaw.Header().Get("Content-Type"), recRaw.Header().Get("Content-Security-Policy"))
	}

	// Fake PNG and SVG must be rejected by /raw.
	if r := doReq(http.MethodGet, testThreadsAPIPath+"/t001/raw?path=fake.png", true); r.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("GET /raw fake.png status=%d, want 415", r.Code)
	}
	if r := doReq(http.MethodGet, testThreadsAPIPath+"/t001/raw?path=icon.svg", true); r.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("GET /raw icon.svg status=%d, want 415", r.Code)
	}

	// 8. Remote machine & missing cwd return structured unavailable states.
	recRemote := doReq(http.MethodGet, testThreadsAPIPath+"/t002/files", true)
	var remoteResp map[string]any
	_ = json.Unmarshal(recRemote.Body.Bytes(), &remoteResp)
	if recRemote.Code != http.StatusOK || remoteResp["available"] != false || remoteResp["reason"] != "remote_machine" {
		t.Fatalf("unexpected remote thread response: %+v", remoteResp)
	}
	recNoCwd := doReq(http.MethodGet, testThreadsAPIPath+"/t003/files", true)
	var noCwdResp map[string]any
	_ = json.Unmarshal(recNoCwd.Body.Bytes(), &noCwdResp)
	if recNoCwd.Code != http.StatusOK || noCwdResp["available"] != false || noCwdResp["reason"] != "no_cwd" {
		t.Fatalf("unexpected no_cwd response: %+v", noCwdResp)
	}
}

func TestSuperThreadFilesTruncatesLargeDirectory(t *testing.T) {
	env := newSuperTestEnv(t)
	bigDir := filepath.Join(t.TempDir(), "many")
	if err := os.MkdirAll(bigDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < superFilesMaxEntries+20; i++ {
		name := fmt.Sprintf("file-%04d.txt", i)
		if err := os.WriteFile(filepath.Join(bigDir, name), []byte("ok"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	metaBytes, _ := json.Marshal(map[string]any{"cwd": bigDir, "machine": "local"})
	seedSuperStore(t, env.cfg.ThreadsFile, []superThread{
		{ID: "t099", Title: "大目录", Meta: metaBytes, UpdatedAt: "2026-12-04T10:00:00Z"},
	})

	req := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath+"/t099/files", nil)
	req.AddCookie(env.cookie)
	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /files status=%d", rec.Code)
	}
	var resp struct {
		Entries      []superFileEntry `json:"entries"`
		TotalEntries int              `json:"total_entries"`
		Truncated    bool             `json:"truncated"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Entries) != superFilesMaxEntries || !resp.Truncated || resp.TotalEntries != superFilesMaxEntries+20 {
		t.Fatalf("unexpected truncation: len=%d total=%d truncated=%v", len(resp.Entries), resp.TotalEntries, resp.Truncated)
	}
}

func TestSuperThreadFilesBoundaryNavigationAndSensitivePathBlocking(t *testing.T) {
	env := newSuperTestEnv(t)
	fakeHome := t.TempDir()
	repoDir := filepath.Join(fakeHome, "myrepo")
	repoClaudeDir := filepath.Join(repoDir, ".claude")
	subDir := filepath.Join(repoDir, "src")
	siblingDir := filepath.Join(fakeHome, "other-project")
	homeClaudeDir := filepath.Join(fakeHome, ".claude")
	homeConfigDir := filepath.Join(fakeHome, ".config", "demo")
	sshDir := filepath.Join(fakeHome, ".ssh")
	credDir := filepath.Join(fakeHome, ".local", "share", "custom-webterminal")
	larkDir := filepath.Join(fakeHome, ".larkx")
	outsideDir := t.TempDir()
	for _, d := range []string{repoClaudeDir, subDir, siblingDir, homeClaudeDir, homeConfigDir, sshDir, credDir, larkDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repoClaudeDir, "CLAUDE.md"), []byte("# Repo Rules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(homeClaudeDir, "settings.json"), []byte(`{"home":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(homeConfigDir, "app.toml"), []byte("ok = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "app.go"), []byte("package app\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(siblingDir, "notes.md"), []byte("# Sibling\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sshDir, "id_rsa"), []byte("PRIVATE"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(credDir, "credential"), []byte("user:secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(larkDir, "cookies.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideDir, "secret.txt"), []byte("OUTSIDE"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(filepath.Join(sshDir, "id_rsa"), filepath.Join(repoDir, "leak-ssh.txt"))
	_ = os.Symlink(filepath.Join(outsideDir, "secret.txt"), filepath.Join(repoDir, "leak-out.txt"))

	// Configure FileBrowserRoot to fakeHome and rebuild server handler.
	env.cfg.FileBrowserRoot = fakeHome
	srv, err := NewServer(env.cfg)
	if err != nil {
		t.Fatal(err)
	}
	env.srv = srv

	artSub := filepath.Join(env.cfg.SuperHome, "threads", "t100.d", "shots")
	if err := os.MkdirAll(artSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artSub, "img.png"), makeTinyPNGBytes(t), 0o644); err != nil {
		t.Fatal(err)
	}
	metaBytes, _ := json.Marshal(map[string]any{"cwd": repoDir, "machine": "local"})
	seedSuperStore(t, env.cfg.ThreadsFile, []superThread{
		{ID: "t100", Title: "边界导航测试", Meta: metaBytes, UpdatedAt: "2026-12-04T10:00:00Z"},
	})

	doReq := func(target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, testOrigin+target, nil)
		req.AddCookie(env.cookie)
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		return rec
	}

	// 1. Initial load with base=boundary lands on thread cwd (myrepo) and allows going up (can_go_up=true, parent_path="").
	rec := doReq(testThreadsAPIPath + "/t100/files?scope=cwd&base=boundary")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET base=boundary status=%d body=%s", rec.Code, rec.Body.String())
	}
	var rootResp struct {
		Base        string           `json:"base"`
		Path        string           `json:"path"`
		ParentPath  string           `json:"parent_path"`
		DefaultPath string           `json:"default_path"`
		CanGoUp     bool             `json:"can_go_up"`
		Entries     []superFileEntry `json:"entries"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rootResp); err != nil {
		t.Fatal(err)
	}
	if rootResp.Base != "boundary" || rootResp.Path != "myrepo" || rootResp.ParentPath != "" || rootResp.DefaultPath != "myrepo" || !rootResp.CanGoUp {
		t.Fatalf("unexpected initial boundary listing: %+v", rootResp)
	}
	sawRepoClaude := false
	for _, e := range rootResp.Entries {
		if strings.HasPrefix(e.Name, "leak-") {
			t.Fatalf("sensitive or escaping symlink must not be listed: %+v", e)
		}
		if e.Name == ".claude" {
			sawRepoClaude = true
		}
	}
	if !sawRepoClaude {
		t.Fatalf("expected repo-level .claude dir in initial boundary listing: %+v", rootResp.Entries)
	}
	if r := doReq(testThreadsAPIPath + "/t100/file?scope=cwd&base=boundary&path=myrepo/.claude/CLAUDE.md"); r.Code != http.StatusOK {
		t.Fatalf("expected repo-level .claude/CLAUDE.md readable, got %d (%s)", r.Code, r.Body.String())
	}

	// 2. Navigate down into myrepo/src -> parent_path="myrepo", can_go_up=true.
	recSub := doReq(testThreadsAPIPath + "/t100/files?scope=cwd&base=boundary&path=myrepo/src")
	if recSub.Code != http.StatusOK {
		t.Fatalf("GET myrepo/src status=%d", recSub.Code)
	}
	var subResp struct {
		Path       string           `json:"path"`
		ParentPath string           `json:"parent_path"`
		CanGoUp    bool             `json:"can_go_up"`
		Entries    []superFileEntry `json:"entries"`
	}
	_ = json.Unmarshal(recSub.Body.Bytes(), &subResp)
	if subResp.Path != "myrepo/src" || subResp.ParentPath != "myrepo" || !subResp.CanGoUp || len(subResp.Entries) != 1 || subResp.Entries[0].Path != "myrepo/src/app.go" {
		t.Fatalf("unexpected subdir response: %+v", subResp)
	}

	// 3. Navigate UP to safe home boundary (path="") -> can_go_up=false, lists sibling dir and ordinary dotfiles (.claude/.config),
	// while still hiding .ssh.
	recHome := doReq(testThreadsAPIPath + "/t100/files?scope=cwd&base=boundary&path=")
	if recHome.Code != http.StatusOK {
		t.Fatalf("GET boundary root status=%d body=%s", recHome.Code, recHome.Body.String())
	}
	var homeResp struct {
		Path        string           `json:"path"`
		CanGoUp     bool             `json:"can_go_up"`
		HiddenCount int              `json:"hidden_count"`
		Entries     []superFileEntry `json:"entries"`
	}
	_ = json.Unmarshal(recHome.Body.Bytes(), &homeResp)
	if homeResp.Path != "" || homeResp.CanGoUp {
		t.Fatalf("expected can_go_up=false at safe home boundary: %+v", homeResp)
	}
	if homeResp.HiddenCount != 1 {
		t.Fatalf("expected hidden_count == 1 (.ssh) at home boundary, got %d", homeResp.HiddenCount)
	}
	homeNames := map[string]bool{}
	for _, e := range homeResp.Entries {
		homeNames[e.Name] = true
	}
	for _, want := range []string{"other-project", ".claude", ".config", ".local", ".larkx"} {
		if !homeNames[want] {
			t.Fatalf("expected %q at home boundary: %+v", want, homeResp.Entries)
		}
	}
	if homeNames[".ssh"] {
		t.Fatalf(".ssh must never appear at home boundary: %+v", homeResp.Entries)
	}

	// 4. Can read sibling files AND $HOME top-level config/dotfiles (.claude, .config) within safe home boundary.
	recSibFile := doReq(testThreadsAPIPath + "/t100/file?scope=cwd&base=boundary&path=other-project/notes.md")
	if recSibFile.Code != http.StatusOK || !strings.Contains(recSibFile.Body.String(), "# Sibling") {
		t.Fatalf("expected sibling file readable within safe boundary: status=%d body=%s", recSibFile.Code, recSibFile.Body.String())
	}
	if r := doReq(testThreadsAPIPath + "/t100/files?scope=cwd&base=boundary&path=.claude"); r.Code != http.StatusOK {
		t.Fatalf("expected ~/.claude dir listable at home boundary: status=%d body=%s", r.Code, r.Body.String())
	}
	if r := doReq(testThreadsAPIPath + "/t100/file?scope=cwd&base=boundary&path=.claude/settings.json"); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `\"home\":true`) {
		t.Fatalf("expected ~/.claude/settings.json readable at home boundary: status=%d body=%s", r.Code, r.Body.String())
	}
	if r := doReq(testThreadsAPIPath + "/t100/file?scope=cwd&base=boundary&path=.config/demo/app.toml"); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), "ok = true") {
		t.Fatalf("expected ~/.config/demo/app.toml readable at home boundary: status=%d body=%s", r.Code, r.Body.String())
	}

	// 5. Traversal above $HOME boundary, .ssh paths, & escaping/ssh symlinks MUST be 403!
	for _, blocked := range []string{
		testThreadsAPIPath + "/t100/files?scope=cwd&base=boundary&path=..",
		testThreadsAPIPath + "/t100/files?scope=cwd&base=boundary&path=../etc",
		testThreadsAPIPath + "/t100/files?scope=cwd&base=boundary&path=.ssh",
		testThreadsAPIPath + "/t100/file?scope=cwd&base=boundary&path=.ssh/id_rsa",
		testThreadsAPIPath + "/t100/file?scope=cwd&base=boundary&path=myrepo/leak-ssh.txt",
		testThreadsAPIPath + "/t100/file?scope=cwd&base=boundary&path=myrepo/leak-out.txt",
	} {
		if r := doReq(blocked); r.Code != http.StatusForbidden {
			t.Fatalf("GET %s status=%d, want 403 (body=%s)", blocked, r.Code, r.Body.String())
		}
	}

	// 6. Artifacts scope locks boundary strictly to threads/t100.d/.
	recArtRoot := doReq(testThreadsAPIPath + "/t100/files?scope=artifacts&base=boundary")
	var artRoot struct {
		CanGoUp bool `json:"can_go_up"`
	}
	_ = json.Unmarshal(recArtRoot.Body.Bytes(), &artRoot)
	if recArtRoot.Code != http.StatusOK || artRoot.CanGoUp {
		t.Fatalf("artifacts root must not allow going up: status=%d can_go_up=%v", recArtRoot.Code, artRoot.CanGoUp)
	}
	recArtSub := doReq(testThreadsAPIPath + "/t100/files?scope=artifacts&base=boundary&path=shots")
	var artSubResp struct {
		Path       string `json:"path"`
		ParentPath string `json:"parent_path"`
		CanGoUp    bool   `json:"can_go_up"`
	}
	_ = json.Unmarshal(recArtSub.Body.Bytes(), &artSubResp)
	if recArtSub.Code != http.StatusOK || !artSubResp.CanGoUp || artSubResp.ParentPath != "" {
		t.Fatalf("artifacts subdir should allow going up to artifacts root: %+v", artSubResp)
	}
}

func TestSuperThreadFilePreReadETag304AndSorting(t *testing.T) {
	env := newSuperTestEnv(t)
	workspace := filepath.Join(t.TempDir(), "proj")
	outside := filepath.Join(t.TempDir(), "outside")
	for _, d := range []string{
		filepath.Join(workspace, "bDir"),
		filepath.Join(workspace, "ADir"),
		filepath.Join(workspace, "cDir"),
		outside,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	targetFile := filepath.Join(workspace, "notes.md")
	if err := os.WriteFile(targetFile, []byte("# Version 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "Zeta.txt"), []byte("z"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "alpha.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "Beta.txt"), []byte("B"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "nope.txt"), []byte("nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(workspace, "alpha.txt"), filepath.Join(workspace, "link-ok.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "nope.txt"), filepath.Join(workspace, "link-escape.txt")); err != nil {
		t.Fatal(err)
	}

	artifactsDir := filepath.Join(env.cfg.SuperHome, "threads", "t102.d")
	if err := os.MkdirAll(artifactsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artifactsDir, "out.md"), []byte("artifact body\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	metaBytes, _ := json.Marshal(map[string]any{"cwd": workspace, "machine": "local"})
	remoteMetaBytes, _ := json.Marshal(map[string]any{"cwd": "/nonexistent/remote", "machine": "remote-host"})
	seedSuperStore(t, env.cfg.ThreadsFile, []superThread{
		{ID: "t101", Title: "文件浏览器优化", Meta: metaBytes, UpdatedAt: "2026-12-06T10:00:00Z"},
		{ID: "t102", Title: "远端产物测试", Meta: remoteMetaBytes, UpdatedAt: "2026-12-06T09:00:00Z"},
	})

	doReq := func(target, ifNoneMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, testOrigin+target, nil)
		req.AddCookie(env.cookie)
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		return rec
	}

	// 1. /file returns ETag and short-circuits to 304 Not Modified on matching If-None-Match.
	rec1 := doReq(testThreadsAPIPath+"/t101/file?path=notes.md", "")
	if rec1.Code != http.StatusOK {
		t.Fatalf("GET /file status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	etag1 := rec1.Header().Get("ETag")
	if etag1 == "" || rec1.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("GET /file headers etag=%q cc=%q", etag1, rec1.Header().Get("Cache-Control"))
	}
	rec304 := doReq(testThreadsAPIPath+"/t101/file?path=notes.md", etag1)
	if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
		t.Fatalf("GET /file 304 status=%d len=%d", rec304.Code, rec304.Body.Len())
	}
	if rec304.Header().Get("ETag") != etag1 {
		t.Fatalf("GET /file 304 ETag=%q, want %q", rec304.Header().Get("ETag"), etag1)
	}

	// After modifying the file, old ETag no longer matches and fresh content is served.
	if err := os.WriteFile(targetFile, []byte("# Version 2 updated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec2 := doReq(testThreadsAPIPath+"/t101/file?path=notes.md", etag1)
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), "Version 2 updated") || rec2.Header().Get("ETag") == etag1 {
		t.Fatalf("GET /file after write status=%d etag=%q old=%q body=%s", rec2.Code, rec2.Header().Get("ETag"), etag1, rec2.Body.String())
	}

	// 2. /files preserves directory-first, case-insensitive sorting with case tie-breaker and symlink filtering.
	recList := doReq(testThreadsAPIPath+"/t101/files", "")
	if recList.Code != http.StatusOK {
		t.Fatalf("GET /files status=%d body=%s", recList.Code, recList.Body.String())
	}
	var listResp struct {
		Entries []superFileEntry `json:"entries"`
	}
	if err := json.Unmarshal(recList.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	gotNames := make([]string, len(listResp.Entries))
	for i, e := range listResp.Entries {
		gotNames[i] = e.Name
	}
	wantNames := []string{"ADir", "bDir", "cDir", "alpha.txt", "Beta.txt", "link-ok.txt", "notes.md", "Zeta.txt"}
	if strings.Join(gotNames, ",") != strings.Join(wantNames, ",") {
		t.Fatalf("/files order=%v, want %v", gotNames, wantNames)
	}

	// 3. Single-scope resolution: scope=artifacts works cleanly even when cwd is on a remote host.
	recArt := doReq(testThreadsAPIPath+"/t102/file?scope=artifacts&path=out.md", "")
	if recArt.Code != http.StatusOK || !strings.Contains(recArt.Body.String(), "artifact body") {
		t.Fatalf("GET artifacts /file status=%d body=%s", recArt.Code, recArt.Body.String())
	}
}

func TestSuperFilesEditAndSaveSecurity(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(home, "work", "proj")
	roDir := filepath.Join(workspace, "rodir")
	sshDir := filepath.Join(home, ".ssh")
	for _, dir := range []string{workspace, roDir, sshDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	notesPath := filepath.Join(workspace, "notes.md")
	roPath := filepath.Join(workspace, "ro.txt")
	mainGoPath := filepath.Join(workspace, "main.go")
	lockedPath := filepath.Join(roDir, "locked.txt")
	sshKeyPath := filepath.Join(sshDir, "id_ed25519")
	binPath := filepath.Join(workspace, "blob.bin")
	bigPath := filepath.Join(workspace, "big.txt")

	if err := os.WriteFile(notesPath, []byte("# Hello\nLine 2\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(notesPath, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(roPath, []byte("read only\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainGoPath, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mainGoPath, filepath.Join(workspace, "main-link.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockedPath, []byte("in ro dir\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roDir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(roDir, 0o755) }()
	if err := os.WriteFile(sshKeyPath, []byte("PRIVATE KEY\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binPath, []byte{0x00, 0x01, 0x02, 0xff}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bigPath, bytes.Repeat([]byte("a"), superFilePreviewMaxBytes+64), 0o644); err != nil {
		t.Fatal(err)
	}

	env := newSuperTestEnv(t)
	env.cfg.FileBrowserRoot = home
	srv, err := NewServer(env.cfg)
	if err != nil {
		t.Fatal(err)
	}
	env.srv = srv
	artifactsDir := filepath.Join(env.cfg.SuperHome, "threads", "t103.d")
	if err := os.MkdirAll(artifactsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	artifactPath := filepath.Join(artifactsDir, "report.md")
	if err := os.WriteFile(artifactPath, []byte("# Report v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	metaBytes, _ := json.Marshal(map[string]any{"cwd": workspace, "machine": "local"})
	seedSuperStore(t, env.cfg.ThreadsFile, []superThread{
		{ID: "t103", Title: "文件浏览器可编辑测试", Meta: metaBytes, UpdatedAt: "2026-12-08T01:00:00Z"},
	})

	doGet := func(target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, testOrigin+target, nil)
		req.AddCookie(env.cookie)
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		return rec
	}
	doPut := func(body any, originHeader string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPut, testOrigin+testThreadsAPIPath+"/t103/file", bytes.NewReader(raw))
		req.AddCookie(env.cookie)
		req.Header.Set("Content-Type", "application/json")
		if originHeader != "" {
			req.Header.Set("Origin", originHeader)
		}
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		return rec
	}

	// 1. Editable markdown GET includes writable=true and non-empty version.
	recNotes := doGet(testThreadsAPIPath + "/t103/file?scope=cwd&path=notes.md")
	if recNotes.Code != http.StatusOK {
		t.Fatalf("GET notes.md status=%d body=%s", recNotes.Code, recNotes.Body.String())
	}
	var notesResp map[string]any
	if err := json.Unmarshal(recNotes.Body.Bytes(), &notesResp); err != nil {
		t.Fatal(err)
	}
	ver1, _ := notesResp["version"].(string)
	if notesResp["writable"] != true || ver1 == "" {
		t.Fatalf("GET notes.md want writable=true & version, got %+v", notesResp)
	}

	// 2. PUT saves content atomically, preserves mode 0640, updates version & line_count, and sets no-store.
	updated := "# Hello Updated\nLine 2\nLine 3\n"
	recSave := doPut(map[string]any{
		"scope":   "cwd",
		"path":    "notes.md",
		"content": updated,
		"version": ver1,
	}, testOrigin)
	if recSave.Code != http.StatusOK {
		t.Fatalf("PUT notes.md status=%d body=%s", recSave.Code, recSave.Body.String())
	}
	if cc := recSave.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("PUT Cache-Control=%q, want no-store", cc)
	}
	var saveResp map[string]any
	if err := json.Unmarshal(recSave.Body.Bytes(), &saveResp); err != nil {
		t.Fatal(err)
	}
	ver2, _ := saveResp["version"].(string)
	if saveResp["ok"] != true || saveResp["content"] != updated || ver2 == "" || ver2 == ver1 {
		t.Fatalf("unexpected PUT response: %+v", saveResp)
	}
	if int(saveResp["line_count"].(float64)) != 3 {
		t.Fatalf("line_count=%v, want 3", saveResp["line_count"])
	}
	diskBytes, err := os.ReadFile(notesPath)
	if err != nil || string(diskBytes) != updated {
		t.Fatalf("disk content=%q err=%v", string(diskBytes), err)
	}
	if st, err := os.Stat(notesPath); err != nil || st.Mode().Perm() != 0o640 {
		t.Fatalf("file mode=%v err=%v, want 0640", st.Mode().Perm(), err)
	}

	// 3. Stale version returns 409 Conflict without modifying disk; empty version returns 428.
	recConflict := doPut(map[string]any{
		"scope":   "cwd",
		"path":    "notes.md",
		"content": "stale overwrite\n",
		"version": ver1,
	}, testOrigin)
	if recConflict.Code != http.StatusConflict {
		t.Fatalf("stale PUT status=%d, want 409", recConflict.Code)
	}
	if got, _ := os.ReadFile(notesPath); string(got) != updated {
		t.Fatalf("stale PUT modified disk: %q", string(got))
	}
	recNoVer := doPut(map[string]any{
		"scope":   "cwd",
		"path":    "notes.md",
		"content": "missing ver\n",
		"version": "",
	}, testOrigin)
	if recNoVer.Code != http.StatusPreconditionRequired {
		t.Fatalf("empty version PUT status=%d, want 428", recNoVer.Code)
	}

	// 4. Cross-site Origin check blocks PUT.
	if recCross := doPut(map[string]any{
		"scope":   "cwd",
		"path":    "notes.md",
		"content": "evil\n",
		"version": ver2,
	}, "https://evil.example"); recCross.Code != http.StatusForbidden {
		t.Fatalf("cross-origin PUT status=%d, want 403", recCross.Code)
	}

	// 5. Symlink readable read-only on GET, blocked on PUT.
	recLink := doGet(testThreadsAPIPath + "/t103/file?scope=cwd&path=main-link.go")
	if recLink.Code != http.StatusOK {
		t.Fatalf("GET symlink main-link.go status=%d", recLink.Code)
	}
	var linkResp map[string]any
	_ = json.Unmarshal(recLink.Body.Bytes(), &linkResp)
	linkVer, _ := linkResp["version"].(string)
	if linkResp["kind"] != "code" || linkResp["writable"] != false || !strings.Contains(fmt.Sprint(linkResp["readonly_reason"]), "符号链接") {
		t.Fatalf("GET symlink expected writable=false, got %+v", linkResp)
	}
	recPutLink := doPut(map[string]any{
		"scope":   "cwd",
		"path":    "main-link.go",
		"content": "package hacked\n",
		"version": linkVer,
	}, testOrigin)
	if recPutLink.Code != http.StatusForbidden {
		t.Fatalf("PUT symlink status=%d, want 403", recPutLink.Code)
	}

	// 6. Read-only file & read-only directory report writable=false on GET and 403 on PUT.
	if os.Geteuid() != 0 {
		recRO := doGet(testThreadsAPIPath + "/t103/file?scope=cwd&path=ro.txt")
		var roResp map[string]any
		_ = json.Unmarshal(recRO.Body.Bytes(), &roResp)
		if roResp["writable"] != false {
			t.Fatalf("GET ro.txt want writable=false, got %+v", roResp)
		}
		if rec := doPut(map[string]any{
			"scope":   "cwd",
			"path":    "ro.txt",
			"content": "nope\n",
			"version": fmt.Sprint(roResp["version"]),
		}, testOrigin); rec.Code != http.StatusForbidden {
			t.Fatalf("PUT ro.txt status=%d, want 403", rec.Code)
		}

		recRODir := doGet(testThreadsAPIPath + "/t103/file?scope=cwd&path=rodir/locked.txt")
		var roDirResp map[string]any
		_ = json.Unmarshal(recRODir.Body.Bytes(), &roDirResp)
		if roDirResp["writable"] != false {
			t.Fatalf("GET rodir/locked.txt want writable=false, got %+v", roDirResp)
		}
		if rec := doPut(map[string]any{
			"scope":   "cwd",
			"path":    "rodir/locked.txt",
			"content": "nope\n",
			"version": fmt.Sprint(roDirResp["version"]),
		}, testOrigin); rec.Code != http.StatusForbidden {
			t.Fatalf("PUT rodir/locked.txt status=%d, want 403", rec.Code)
		}
	}

	// 7. Sensitive .ssh path under boundary root blocked on PUT, binary 415, too_large 413.
	if recSSH := doPut(map[string]any{
		"scope":   "cwd",
		"base":    "boundary",
		"path":    ".ssh/id_ed25519",
		"content": "owned\n",
		"version": "dummy",
	}, testOrigin); recSSH.Code != http.StatusForbidden {
		t.Fatalf("PUT .ssh status=%d, want 403", recSSH.Code)
	}
	if recBin := doPut(map[string]any{
		"scope":   "cwd",
		"path":    "blob.bin",
		"content": "text\n",
		"version": "dummy",
	}, testOrigin); recBin.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("PUT blob.bin status=%d, want 415", recBin.Code)
	}
	if recBig := doPut(map[string]any{
		"scope":   "cwd",
		"path":    "notes.md",
		"content": strings.Repeat("x", superFilePreviewMaxBytes+10),
		"version": ver2,
	}, testOrigin); recBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("PUT >256KB status=%d, want 413", recBig.Code)
	}

	// 8. Artifacts scope file is editable & saveable via PUT.
	recArtGet := doGet(testThreadsAPIPath + "/t103/file?scope=artifacts&base=boundary&path=report.md")
	var artResp map[string]any
	_ = json.Unmarshal(recArtGet.Body.Bytes(), &artResp)
	if artResp["writable"] != true {
		t.Fatalf("GET artifacts report.md want writable=true, got %+v", artResp)
	}
	recArtPut := doPut(map[string]any{
		"scope":   "artifacts",
		"base":    "boundary",
		"path":    "report.md",
		"content": "# Report v2\n",
		"version": fmt.Sprint(artResp["version"]),
	}, testOrigin)
	if recArtPut.Code != http.StatusOK {
		t.Fatalf("PUT artifacts report.md status=%d body=%s", recArtPut.Code, recArtPut.Body.String())
	}
	if got, _ := os.ReadFile(artifactPath); string(got) != "# Report v2\n" {
		t.Fatalf("artifact disk content=%q", string(got))
	}
}

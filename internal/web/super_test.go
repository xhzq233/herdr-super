package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testOrigin         = "http://board.example.com"
	testPagePath       = "/"
	testCSSPath        = "/assets/super.css"
	testJSPath         = "/assets/super.js"
	testLoginPath      = "/login"
	testConfigAPIPath  = "/api/config"
	testCountsAPIPath  = "/api/counts"
	testQuotaAPIPath   = "/api/quota"
	testThreadsAPIPath = "/api/threads"
	testReportAPIPath  = "/api/report"
	testImageAPIPath   = "/api/image"
	testUploadAPIPath  = "/api/upload"
)

type superTestEnv struct {
	srv        *Server
	cfg        Config
	cookie     *http.Cookie
	superHome  string
	threadsDir string
	contextDir string
	outsideDir string
}

func newSuperTestEnv(t *testing.T, opts ...func(*Config)) *superTestEnv {
	t.Helper()
	tmp := t.TempDir()
	superHome := filepath.Join(tmp, "super")
	threadsDir := filepath.Join(superHome, "threads")
	contextDir := filepath.Join(superHome, "context")
	outsideDir := filepath.Join(tmp, "secret")
	for _, d := range []string{threadsDir, contextDir, outsideDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	credFile := filepath.Join(tmp, "credentials")
	if err := os.WriteFile(credFile, []byte("alice:test-secret-pass\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(tmp, "session.key")

	cfg := Config{
		SuperHome:          superHome,
		Listen:             "127.0.0.1:7682",
		BasePath:           "",
		AuthMode:           "form",
		CredentialFile:     credFile,
		SessionKeyFile:     keyFile,
		SessionTTL:         24 * time.Hour,
		NoDeliver:          true,
		CompatHerdrRoutes:  true,
		LocalMachine:       "local",
		Title:              "Herdr Super",
		Timezone:           "Asia/Shanghai",
		ThreadsFile:        filepath.Join(superHome, "state", "threads.json"),
		AllowedReportRoots: []string{threadsDir, contextDir},
		UploadDir:          filepath.Join(threadsDir, "uploads"),
		LogWriter:          &bytes.Buffer{},
	}
	for _, fn := range opts {
		if fn != nil {
			fn(&cfg)
		}
	}
	srv, err := NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	var cookie *http.Cookie
	if srv.auth != nil {
		cookie = &http.Cookie{Name: sessionCookieName, Value: srv.auth.token()}
	}
	envCfg := srv.cfg
	// Legacy callers outside super_test.go (e.g. TestSuperDeliverBackstopRecordsFailures
	// in super_done_test.go) copy env.cfg and assign cfg.DeliverBin directly without
	// clearing NoDeliver. Keep srv.cfg.NoDeliver=true (and env.cfg.DeliverBin="")
	// so server handlers can never accidentally invoke real panel-deliver.
	if len(opts) == 0 && envCfg.DeliverBin == "" {
		envCfg.NoDeliver = false
	}
	return &superTestEnv{
		srv:        srv,
		cfg:        envCfg,
		cookie:     cookie,
		superHome:  superHome,
		threadsDir: threadsDir,
		contextDir: contextDir,
		outsideDir: outsideDir,
	}
}

type superSeedThread struct {
	Thread   superThread
	Messages []superMessage
}

func seedSuperStore(t *testing.T, threadsFile string, threads []superThread) {
	t.Helper()
	items := make([]superSeedThread, len(threads))
	for i, th := range threads {
		items[i] = superSeedThread{Thread: th}
	}
	seedSuperStoreV2(t, threadsFile, items)
}

func seedSuperStoreV2(t *testing.T, threadsFile string, items []superSeedThread) {
	t.Helper()
	threads := make([]superThread, len(items))
	err := withSuperStoreLock(threadsFile, true, func() error {
		for i, item := range items {
			th := item.Thread
			normalizeSuperThread(&th)
			if len(item.Messages) > 0 {
				msgPath := superThreadMessagesPath(threadsFile, th.ID)
				doc := superMessagesFile{
					Version:  superMessagesVersion,
					ThreadID: th.ID,
					NextSeq:  maxSuperMessageNum(item.Messages) + 1,
					Messages: item.Messages,
				}
				if err := withSuperMessagesLock(msgPath, true, func() error {
					return writeSuperMessagesAtomicUnlocked(msgPath, doc)
				}); err != nil {
					return err
				}
			}
			refreshSuperThreadIndex(&th, item.Messages)
			threads[i] = th
		}
		return writeSuperStoreAtomicUnlocked(threadsFile, superStore{
			Version: superStoreVersion,
			NextID:  len(threads) + 1,
			Threads: threads,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
}

func readSuperThreadMessagesForTest(t *testing.T, threadsFile, id string) []superMessage {
	t.Helper()
	doc, err := readSuperMessagesUnlocked(superThreadMessagesPath(threadsFile, id))
	if err != nil {
		t.Fatal(err)
	}
	return doc.Messages
}

func TestSuperRoutesRequireAuthentication(t *testing.T) {
	env := newSuperTestEnv(t)

	// HTML page redirects unauthenticated browser to login.
	req := httptest.NewRequest(http.MethodGet, testOrigin+testPagePath, nil)
	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != testLoginPath {
		t.Fatalf("unauthenticated / status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}

	// API routes (both /api/* and compat /_herdr/super/*) return 401 Unauthorized.
	for _, tc := range []struct {
		method string
		target string
	}{
		{http.MethodGet, testOrigin + testConfigAPIPath},
		{http.MethodGet, testOrigin + testQuotaAPIPath},
		{http.MethodGet, testOrigin + "/_herdr/super/quota"},
		{http.MethodGet, testOrigin + testThreadsAPIPath},
		{http.MethodGet, testOrigin + testReportAPIPath + "?path=/etc/passwd"},
		{http.MethodPut, testOrigin + testReportAPIPath},
		{http.MethodGet, testOrigin + testImageAPIPath + "?path=/etc/passwd"},
		{http.MethodHead, testOrigin + testImageAPIPath + "?path=/home/alice/super/threads/a.png"},
		{http.MethodPost, testOrigin + testThreadsAPIPath + "/th-001/reply"},
		{http.MethodGet, testOrigin + testThreadsAPIPath + "/th-001/export"},
		{http.MethodGet, testOrigin + "/_herdr/super/threads/th-001/export"},
		{http.MethodPost, testOrigin + testThreadsAPIPath},
		{http.MethodPost, testOrigin + testUploadAPIPath},
		{http.MethodGet, testOrigin + "/_herdr/super/threads"},
	} {
		req := httptest.NewRequest(tc.method, tc.target, nil)
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s %s status=%d, want 401", tc.method, tc.target, rec.Code)
		}
	}

	// Authenticated / returns 200 HTML with injected config.
	req = httptest.NewRequest(http.MethodGet, testOrigin+testPagePath, nil)
	req.AddCookie(env.cookie)
	rec = httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Super <span>Agent</span>") {
		t.Fatalf("authenticated / status=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestSuperThreadsListAndCounts(t *testing.T) {
	env := newSuperTestEnv(t)

	// Missing threads.json returns clean empty list.
	req := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath, nil)
	req.AddCookie(env.cookie)
	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty threads status=%d body=%s", rec.Code, rec.Body.String())
	}
	var emptyResp struct {
		Threads []superThread `json:"threads"`
		Counts  superCounts   `json:"counts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &emptyResp); err != nil {
		t.Fatal(err)
	}
	if len(emptyResp.Threads) != 0 || emptyResp.Counts.Total != 0 {
		t.Fatalf("unexpected empty response: %+v", emptyResp)
	}

	seedSuperStoreV2(t, env.cfg.ThreadsFile, []superSeedThread{
		{Thread: superThread{ID: "th-001", Title: "Done item", Done: true, UpdatedAt: "2026-11-27T01:30:00Z"}},
		{Thread: superThread{ID: "th-002", Title: "Working item", Working: true, UpdatedAt: "2026-11-27T01:20:00Z"}},
		{Thread: superThread{ID: "th-003", Title: "Action older", UpdatedAt: "2026-11-27T01:10:00Z"}},
		{
			Thread: superThread{
				ID:        "th-004",
				Title:     "Action newer",
				UpdatedAt: "2026-11-27T01:50:00Z",
			},
			Messages: []superMessage{
				{
					ID:     "m-001",
					Role:   "incoming",
					Sender: "Alice",
					Quote:  "前文引用",
					Text:   "原话正文",
					TS:     "2026-11-27T01:45:00Z",
				},
				{
					ID:      "m-002",
					Role:    "super",
					Text:    "Super 结论",
					Draft:   "本轮拟回复",
					Reports: []string{"/home/alice/super/threads/th-009.d/report.md"},
					TS:      "2026-11-27T01:50:00Z",
				},
			},
		},
	})

	req = httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath, nil)
	req.AddCookie(env.cookie)
	rec = httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("threads status=%d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), `"messages"`) {
		t.Fatalf("summary list should omit messages: %s", rec.Body.String())
	}
	var resp struct {
		Threads []superThreadSummaryView `json:"threads"`
		Counts  superCounts              `json:"counts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Counts != (superCounts{Active: 3, Working: 1, Done: 1, Total: 4, Unread: 1}) {
		t.Fatalf("counts = %+v", resp.Counts)
	}
	gotIDs := []string{resp.Threads[0].ID, resp.Threads[1].ID, resp.Threads[2].ID, resp.Threads[3].ID}
	wantIDs := []string{"th-004", "th-002", "th-003", "th-001"}
	for i := range wantIDs {
		if gotIDs[i] != wantIDs[i] {
			t.Fatalf("order = %v, want %v", gotIDs, wantIDs)
		}
	}
	if resp.Threads[0].MsgCount != 2 || resp.Threads[0].UnreadCount != 2 {
		t.Fatalf("summary stats on th-004: %+v", resp.Threads[0])
	}

	detailReq := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath+"/th-004", nil)
	detailReq.AddCookie(env.cookie)
	detailRec := httptest.NewRecorder()
	env.srv.ServeHTTP(detailRec, detailReq)
	if detailRec.Code != http.StatusOK {
		t.Fatalf("detail status=%d body=%s", detailRec.Code, detailRec.Body.String())
	}
	var detailResp struct {
		Thread superThreadView `json:"thread"`
	}
	if err := json.Unmarshal(detailRec.Body.Bytes(), &detailResp); err != nil {
		t.Fatal(err)
	}
	msgs := detailResp.Thread.Messages
	if len(msgs) != 2 || msgs[0].Role != "incoming" || msgs[0].Sender != "Alice" || msgs[0].Quote != "前文引用" {
		t.Fatalf("incoming message fields not preserved: %+v", msgs)
	}
	if msgs[1].Draft != "本轮拟回复" || len(msgs[1].Reports) != 1 || msgs[1].Reports[0] != "/home/alice/super/threads/th-009.d/report.md" {
		t.Fatalf("super message draft/reports not preserved: %+v", msgs[1])
	}

	fullReq := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath+"?full=1", nil)
	fullReq.AddCookie(env.cookie)
	fullRec := httptest.NewRecorder()
	env.srv.ServeHTTP(fullRec, fullReq)
	if fullRec.Code != http.StatusOK {
		t.Fatalf("full threads status=%d", fullRec.Code)
	}
	var fullResp struct {
		Threads []superThreadView `json:"threads"`
	}
	if err := json.Unmarshal(fullRec.Body.Bytes(), &fullResp); err != nil {
		t.Fatal(err)
	}
	if len(fullResp.Threads) != 4 || len(fullResp.Threads[0].Messages) != 2 {
		t.Fatalf("full=1 messages not returned: %+v", fullResp.Threads)
	}
}

func TestSuperReportSecurityAndReading(t *testing.T) {
	env := newSuperTestEnv(t)

	validThreadReport := filepath.Join(env.threadsDir, "th-009.d", "report.md")
	if err := os.MkdirAll(filepath.Dir(validThreadReport), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(validThreadReport, []byte("# Report\n\nOK\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	validContextReport := filepath.Join(env.contextDir, "note.md")
	if err := os.WriteFile(validContextReport, []byte("context body"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideReport := filepath.Join(env.outsideDir, "workspace-note.md")
	if err := os.WriteFile(outsideReport, []byte("WORKSPACE REPORT"), 0o600); err != nil {
		t.Fatal(err)
	}
	sshFile := writeTestFile(t, filepath.Join(env.outsideDir, ".ssh", "id_rsa"), []byte("TOP SECRET"))
	escapeLink := filepath.Join(env.threadsDir, "escape.md")
	if err := os.Symlink(sshFile, escapeLink); err != nil {
		t.Fatal(err)
	}
	binaryFile := filepath.Join(env.threadsDir, "bin.md")
	if err := os.WriteFile(binaryFile, []byte{0x00, 0x01, 0x02, 0xff}, 0o600); err != nil {
		t.Fatal(err)
	}
	hugeFile := filepath.Join(env.threadsDir, "huge.md")
	if err := os.WriteFile(hugeFile, bytes.Repeat([]byte("a"), superReportMaxBytes+10), 0o600); err != nil {
		t.Fatal(err)
	}

	getReport := func(p string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, testOrigin+testReportAPIPath+"?path="+url.QueryEscape(p), nil)
		req.AddCookie(env.cookie)
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		return rec
	}

	rec := getReport(validThreadReport)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "# Report") {
		t.Fatalf("valid thread report status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = getReport(validContextReport)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "context body") {
		t.Fatalf("valid context report status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = getReport(outsideReport)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "WORKSPACE REPORT") {
		t.Fatalf("valid outside workspace report status=%d body=%s", rec.Code, rec.Body.String())
	}

	for _, badPath := range []string{
		sshFile,
		escapeLink,
		env.threadsDir + "/../secret/workspace-note.md",
		"/etc/passwd",
		"/proc/self/environ",
		"relative/report.md",
		filepath.Join(env.outsideDir, ".ssh", "nonexistent.md"),
	} {
		rec := getReport(badPath)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("badPath=%q status=%d, want 403 (body=%s)", badPath, rec.Code, rec.Body.String())
		}
	}

	if rec := getReport(filepath.Join(env.threadsDir, "missing.md")); rec.Code != http.StatusNotFound {
		t.Fatalf("missing report status=%d, want 404", rec.Code)
	}
	if rec := getReport(binaryFile); rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("binary report status=%d, want 415", rec.Code)
	}
	if rec := getReport(hugeFile); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("huge report status=%d, want 413", rec.Code)
	}
}

func TestSuperReplySameOriginLockingAndAsyncDelivery(t *testing.T) {
	var (
		mu        sync.Mutex
		delivered []string
		wg        sync.WaitGroup
	)
	env := newSuperTestEnv(t, func(cfg *Config) {
		cfg.Deliver = func(threadID, msgID string) {
			mu.Lock()
			delivered = append(delivered, threadID+"/"+msgID)
			mu.Unlock()
			wg.Done()
		}
	})

	seedSuperStore(t, env.cfg.ThreadsFile, []superThread{
		{ID: "th-001", Title: "审批测试", Source: "本地", UpdatedAt: "2026-11-27T01:00:00Z"},
	})

	postReply := func(id, body, origin, fetchSite string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, testOrigin+testThreadsAPIPath+"/"+id+"/reply", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if fetchSite != "" {
			req.Header.Set("Sec-Fetch-Site", fetchSite)
		}
		req.AddCookie(env.cookie)
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		return rec
	}

	if rec := postReply("th-001", `{"text":"hi"}`, "http://evil.example.com", "cross-site"); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin status=%d, want 403", rec.Code)
	}
	if rec := postReply("th-001", `{"text":"hi"}`, testOrigin, "cross-site"); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site fetch header status=%d, want 403", rec.Code)
	}
	if rec := postReply("th-001", `{"text":"   "}`, testOrigin, "same-origin"); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty text status=%d, want 400", rec.Code)
	}
	if rec := postReply("th-999", `{"text":"hello"}`, testOrigin, "same-origin"); rec.Code != http.StatusNotFound {
		t.Fatalf("missing thread status=%d, want 404", rec.Code)
	}

	const n = 8
	wg.Add(n)
	var reqWG sync.WaitGroup
	reqWG.Add(n)
	for i := 0; i < n; i++ {
		go func(idx int) {
			defer reqWG.Done()
			rec := postReply("th-001", `{"text":"并发回复"}`, testOrigin, "same-origin")
			if rec.Code != http.StatusOK {
				t.Errorf("reply %d status=%d body=%s", idx, rec.Code, rec.Body.String())
			}
		}(i)
	}
	reqWG.Wait()

	doneCh := make(chan struct{})
	go func() {
		wg.Wait()
		close(doneCh)
	}()
	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for async delivery hooks")
	}

	store, err := readSuperStoreUnlocked(env.cfg.ThreadsFile)
	if err != nil {
		t.Fatal(err)
	}
	msgs := readSuperThreadMessagesForTest(t, env.cfg.ThreadsFile, "th-001")
	if len(msgs) != n || store.Threads[0].MsgCount != n || store.Threads[0].TotalMsgCount != n {
		t.Fatalf("messages count = %d (index msg=%d total=%d), want %d", len(msgs), store.Threads[0].MsgCount, store.Threads[0].TotalMsgCount, n)
	}
	if rawStore, _ := os.ReadFile(env.cfg.ThreadsFile); strings.Contains(string(rawStore), `"messages"`) {
		t.Fatalf("v2 threads.json must not embed messages: %s", rawStore)
	}
	seenIDs := map[string]bool{}
	for _, m := range msgs {
		if m.Role != "user" || m.Delivered == nil || *m.Delivered {
			t.Fatalf("unexpected message: %+v", m)
		}
		if seenIDs[m.ID] {
			t.Fatalf("duplicate message id %s", m.ID)
		}
		seenIDs[m.ID] = true
	}
	mu.Lock()
	defer mu.Unlock()
	if len(delivered) != n {
		t.Fatalf("delivered hook count = %d, want %d", len(delivered), n)
	}
}

func TestSuperBundlesShareCoreRendererAndStyles(t *testing.T) {
	env := newSuperTestEnv(t)

	for _, tc := range []struct {
		path        string
		contentType string
		want        []string
	}{
		{testJSPath, "text/javascript", []string{"HerdrSuperCore", "renderSafeMarkdown", "openImageViewer", "herdr-super-open"}},
		{testCSSPath, "text/css", []string{".sv-lb", ".sv-card", ".sv-topbar", ".sv-edge", ".sv-shell", "--sv-sat", "--sv-vt", "data-keyboard-open"}},
	} {
		req := httptest.NewRequest(http.MethodGet, testOrigin+tc.path, nil)
		req.AddCookie(env.cookie)
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d", tc.path, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, tc.contentType) {
			t.Fatalf("%s content-type=%q", tc.path, ct)
		}
		body := rec.Body.String()
		for _, want := range tc.want {
			if !strings.Contains(body, want) {
				t.Fatalf("%s missing %q", tc.path, want)
			}
		}
	}

	if !bytes.HasPrefix(superJSAsset.raw, superCoreJavaScript) || !bytes.Contains(superJSAsset.raw, superJavaScript) {
		t.Fatal("super.js must start with super-core.js followed by super.js")
	}
	if bytes.Index(superJSAsset.raw, superCoreJavaScript) > bytes.Index(superJSAsset.raw, superJavaScript) {
		t.Fatal("super-core.js must come before super.js")
	}
	if !bytes.HasPrefix(superCSSAsset.raw, superStreamCSS) || !bytes.Contains(superCSSAsset.raw, superCSS) {
		t.Fatal("super.css must start with super-stream.css followed by super.css")
	}
	if bytes.Index(superCSSAsset.raw, superStreamCSS) > bytes.Index(superCSSAsset.raw, superCSS) {
		t.Fatal("super-stream.css must come before super.css")
	}
}

func TestSuperMermaidFrameIsLocalAndSandboxed(t *testing.T) {
	env := newSuperTestEnv(t, func(cfg *Config) { cfg.BasePath = "/_super" })
	url := testOrigin + "/_super/assets/mermaid-frame"
	req := httptest.NewRequest(http.MethodGet, url, nil)
	req.AddCookie(env.cookie)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("Mermaid frame status=%d, encoding=%q", rec.Code, rec.Header().Get("Content-Encoding"))
	}
	csp := rec.Header().Get("Content-Security-Policy")
	for _, directive := range []string{"sandbox allow-scripts", "default-src 'none'", "frame-ancestors 'self'", "script-src 'sha256-"} {
		if !strings.Contains(csp, directive) {
			t.Errorf("Mermaid frame CSP missing %q: %s", directive, csp)
		}
	}
	if strings.Count(csp, "'sha256-") != 2 || rec.Header().Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Fatalf("unexpected Mermaid frame policy: %v", rec.Header())
	}
	check := httptest.NewRequest(http.MethodGet, url, nil)
	check.AddCookie(env.cookie)
	check.Header.Set("If-None-Match", rec.Header().Get("ETag"))
	rec = httptest.NewRecorder()
	env.srv.ServeHTTP(rec, check)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("cached frame status=%d", rec.Code)
	}
}

func TestSuperPageRefusesFraming(t *testing.T) {
	env := newSuperTestEnv(t)
	for _, tc := range []struct {
		path   string
		authed bool
	}{
		{testPagePath, true},
		{testPagePath + "?embed=1", true},
		{testJSPath, true},
		{testCSSPath, true},
		{testThreadsAPIPath, true},
		{testLoginPath, false},
		{testPagePath, false},
	} {
		req := httptest.NewRequest(http.MethodGet, testOrigin+tc.path, nil)
		if tc.authed {
			req.AddCookie(env.cookie)
		}
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
			t.Fatalf("%s (authed=%v) X-Frame-Options=%q, want DENY", tc.path, tc.authed, got)
		}
		if got := rec.Header().Get("Content-Security-Policy"); got != "" {
			t.Fatalf("%s (authed=%v) Content-Security-Policy=%q, want empty", tc.path, tc.authed, got)
		}
		if tc.path == testPagePath && !tc.authed && (rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != testLoginPath) {
			t.Fatalf("signed-out board: status=%d location=%q", rec.Code, rec.Header().Get("Location"))
		}
	}
}

func TestSuperReplyMarksWorkingAndReopens(t *testing.T) {
	env := newSuperTestEnv(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) {}
	})
	old := "2026-11-27T01:00:00Z"
	seedSuperStore(t, env.cfg.ThreadsFile, []superThread{
		{ID: "th-a", Title: "空闲", UpdatedAt: old},
		{ID: "th-b", Title: "已归档", Done: true, UpdatedAt: old},
		{ID: "th-c", Title: "进行中", Working: true, UpdatedAt: old},
		{ID: "th-d", Title: "另一个空闲", UpdatedAt: old},
		{ID: "th-e", Title: "归档里还在跑", Working: true, Done: true, UpdatedAt: old},
	})

	reply := func(id string) (superThread, superCounts) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, testOrigin+testThreadsAPIPath+"/"+id+"/reply", strings.NewReader(`{"text":"发吧"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", testOrigin)
		req.AddCookie(env.cookie)
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("reply %s status=%d body=%s", id, rec.Code, rec.Body.String())
		}
		var resp struct {
			Thread superThread `json:"thread"`
			Counts superCounts `json:"counts"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		return resp.Thread, resp.Counts
	}

	th, counts := reply("th-a")
	if !th.Working || th.Done || th.UpdatedAt == old {
		t.Fatalf("idle reply: working=%v done=%v updated_at=%q", th.Working, th.Done, th.UpdatedAt)
	}
	if counts != (superCounts{Active: 3, Working: 3, Done: 2, Total: 5}) {
		t.Fatalf("counts after idle reply = %+v", counts)
	}
	th, counts = reply("th-b")
	if !th.Working || th.Done {
		t.Fatalf("done reply: working=%v done=%v", th.Working, th.Done)
	}
	if counts != (superCounts{Active: 4, Working: 4, Done: 1, Total: 5}) {
		t.Fatalf("counts after done reply = %+v", counts)
	}
	th, counts = reply("th-c")
	if !th.Working || th.Done || counts.Working != 4 {
		t.Fatalf("working reply: working=%v done=%v counts=%+v", th.Working, th.Done, counts)
	}
	th, counts = reply("th-e")
	if !th.Working || th.Done || counts != (superCounts{Active: 5, Working: 4, Done: 0, Total: 5}) {
		t.Fatalf("working+done reply: working=%v done=%v counts=%+v", th.Working, th.Done, counts)
	}

	store, err := readSuperStoreUnlocked(env.cfg.ThreadsFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, th := range store.Threads {
		wantWorking := th.ID != "th-d"
		if th.Working != wantWorking || th.Done {
			t.Fatalf("persisted %s working=%v done=%v, want working=%v and not done", th.ID, th.Working, th.Done, wantWorking)
		}
	}
	raw, _ := os.ReadFile(env.cfg.ThreadsFile)
	if strings.Contains(string(raw), `"status"`) {
		t.Fatalf("a server write left a status field: %s", raw)
	}
}

func TestSuperReplyPreservesThreadMetaAndHidesIt(t *testing.T) {
	env := newSuperTestEnv(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) {}
	})
	meta := `{"chat_id":"chat_secret_1","root_id":"msg_1","cwd":"/tmp/p","level":"deep","pane_id":"w1:p2","nested":{"n":[1,2,{"x":null}]},"unicode":"中文"}`
	raw := `{"version":2,"next_id":3,"threads":[` +
		`{"id":"th-1","title":"有 meta","status":"action","source":"IM","summary":"","draft":"","reports":[],"created_at":"2026-11-27T01:00:00Z","updated_at":"2026-11-27T01:00:00Z","meta":` + meta + `},` +
		`{"id":"th-2","title":"无 meta","status":"working","source":"","summary":"","draft":"","reports":[],"created_at":"2026-11-27T01:00:00Z","updated_at":"2026-11-27T01:00:00Z"}]}`
	if err := os.MkdirAll(filepath.Dir(env.cfg.ThreadsFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(env.cfg.ThreadsFile, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"th-1", "th-2"} {
		req := httptest.NewRequest(http.MethodPost, testOrigin+testThreadsAPIPath+"/"+id+"/reply", strings.NewReader(`{"text":"收到"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", testOrigin)
		req.AddCookie(env.cookie)
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("reply %s status=%d body=%s", id, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), `"meta"`) || strings.Contains(rec.Body.String(), "chat_secret_1") {
			t.Fatalf("reply response leaks meta: %s", rec.Body.String())
		}
	}

	data, err := os.ReadFile(env.cfg.ThreadsFile)
	if err != nil {
		t.Fatal(err)
	}
	var disk struct {
		Threads []map[string]json.RawMessage `json:"threads"`
	}
	if err := json.Unmarshal(data, &disk); err != nil {
		t.Fatal(err)
	}
	var want, got any
	_ = json.Unmarshal([]byte(meta), &want)
	if err := json.Unmarshal(disk.Threads[0]["meta"], &got); err != nil {
		t.Fatalf("meta lost after reply writeback: %s", data)
	}
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("meta changed: got %s want %s", disk.Threads[0]["meta"], meta)
	}
	if _, ok := disk.Threads[1]["meta"]; ok {
		t.Fatalf("thread without meta gained one: %s", disk.Threads[1]["meta"])
	}

	req := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath, nil)
	req.AddCookie(env.cookie)
	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("threads status=%d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), `"meta"`) || strings.Contains(rec.Body.String(), "chat_secret_1") {
		t.Fatalf("threads API leaks meta: %s", rec.Body.String())
	}
}

func TestSuperRuntimeFromMetaWhitelist(t *testing.T) {
	for _, tc := range []struct {
		name string
		meta string
		want *superRuntime
	}{
		{"no meta", ``, nil},
		{"null meta", `null`, nil},
		{"not an object", `["cwd"]`, nil},
		{"broken json", `{"cwd":`, nil},
		{"empty object", `{}`, nil},
		{"only private keys", `{"chat_id":"chat_1","root_id":"msg_1","open_chat_id":"chat_2","report_dir":"/r","task_file":"/t"}`, nil},
		{
			"local thread with live pane",
			`{"chat_id":"chat_1","cwd":"/home/alice/demo-app","machine":"local","kind":"claude","level":"deep","model":"opus","effort":"max","pane":"th-010","pane_id":"w1:p2","report_dir":"/home/alice/super/threads/th-010.d"}`,
			&superRuntime{CWD: "/home/alice/demo-app", Machine: "local", Kind: "claude", Level: "deep", Model: "opus", Active: true},
		},
		{
			"mac thread after team close",
			`{"cwd":"/Users/bob/dev/sample-app","machine":"mac","kind":"agy","level":"fast","model":"gemini-2.5-flash"}`,
			&superRuntime{CWD: "/Users/bob/dev/sample-app", Machine: "mac", Kind: "agy", Level: "fast", Model: "gemini-2.5-flash"},
		},
		{"pane only", `{"pane_id":"w3:p1","chat_id":"chat_1"}`, &superRuntime{Active: true}},
		{"headless agy worker working without pane", `{"cwd":"/home/alice/demo-app","machine":"local","kind":"agy","level":"deep","model":"gemini-2.5-pro","run_state":"working"}`, &superRuntime{CWD: "/home/alice/demo-app", Machine: "local", Kind: "agy", Level: "deep", Model: "gemini-2.5-pro", Active: true, Running: true}},
		{"headless agy worker idle without pane", `{"kind":"agy","model":"gemini-2.5-pro","run_state":"idle"}`, &superRuntime{Kind: "agy", Model: "gemini-2.5-pro", Active: false}},
		{"run_state working only", `{"run_state":"working","chat_id":"chat_1"}`, &superRuntime{Active: true, Running: true}},
		{"run_state ended only", `{"run_state":"ended","chat_id":"chat_1"}`, nil},
		{"empty or null pane is not active", `{"cwd":"/srv/a","pane_id":"  "}`, &superRuntime{CWD: "/srv/a"}},
		{"null pane", `{"kind":"agy","pane_id":null}`, &superRuntime{Kind: "agy"}},
		{
			"non-string, control-char and oversized values are dropped",
			`{"cwd":42,"machine":{"x":1},"kind":["claude"],"level":"deep\nfast","model":"` + strings.Repeat("m", superRuntimeLabelMax+1) + `","pane_id":7}`,
			nil,
		},
		{"values are trimmed", `{"cwd":"  /home/u/x  ","level":" deep "}`, &superRuntime{CWD: "/home/u/x", Level: "deep"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := superRuntimeFromMeta(json.RawMessage(tc.meta))
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("superRuntimeFromMeta(%s) = %+v, want %+v", tc.meta, got, tc.want)
			}
		})
	}
}

func TestWorkerRuntimeExposesPanePresenceAndRunningState(t *testing.T) {
	rt := superRuntimeFromMeta(json.RawMessage(`{"run_state":"ended","workers":{
		"headless":{"kind":"agy","run_state":"working"},
		"history":{"kind":"agy","run_state":"idle","last_output_id":"m-001"},
		"terminal":{"kind":"codex","run_state":"idle","pane_id":"w1:p1"}
	}}`))
	if rt == nil || !rt.Running || len(rt.Workers) != 4 {
		t.Fatalf("unexpected worker runtime: %+v", rt)
	}
	if rt.Workers[1].HasPane || rt.Workers[1].State != "working" ||
		rt.Workers[2].HasPane || rt.Workers[2].Output != "m-001" ||
		!rt.Workers[3].HasPane || rt.Workers[3].State != "idle" {
		t.Fatalf("unexpected worker views: %+v", rt.Workers)
	}
}

func TestSuperAPIExposesRuntimeWhitelistOnly(t *testing.T) {
	env := newSuperTestEnv(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) {}
	})
	liveMeta := `{"chat_id":"chat_secret_1","root_id":"msg_secret_root","open_chat_id":"chat_secret_open","cwd":"/home/alice/demo-app","machine":"local","kind":"claude","level":"deep","model":"opus","effort":"max","pane":"th-a","pane_id":"w9:p7","report_dir":"/home/alice/super/threads/th-a.d","task_file":"/home/alice/super/threads/th-a.md"}`
	closedMeta := `{"chat_id":"chat_secret_2","cwd":"/Users/bob/dev/sample-app","machine":"mac","kind":"agy","level":"fast","model":"gemini-2.5-flash"}`
	privateOnlyMeta := `{"chat_id":"chat_secret_3","root_id":"msg_secret_root3"}`
	thread := func(id, status, meta string) string {
		s := `{"id":"` + id + `","title":"` + id + `","status":"` + status + `","source":"","summary":"","draft":"","reports":[],"created_at":"2026-11-27T01:00:00Z","updated_at":"2026-11-27T01:00:00Z"`
		if meta != "" {
			s += `,"meta":` + meta
		}
		return s + "}"
	}
	raw := `{"version":2,"next_id":5,"threads":[` +
		thread("th-a", "working", liveMeta) + "," +
		thread("th-b", "action", closedMeta) + "," +
		thread("th-c", "action", privateOnlyMeta) + "," +
		thread("th-d", "done", "") + "]}"
	if err := os.MkdirAll(filepath.Dir(env.cfg.ThreadsFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(env.cfg.ThreadsFile, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	assertNoPrivate := func(label, body string) {
		t.Helper()
		for _, leak := range []string{
			`"meta"`, `"chat_id"`, `"root_id"`, `"open_chat_id"`, `"pane_id"`, `"pane"`, `"report_dir"`, `"task_file"`, `"effort"`,
			"chat_secret", "msg_secret", "w9:p7", "/home/alice/super/threads",
		} {
			if strings.Contains(body, leak) {
				t.Fatalf("%s leaks %s: %s", label, leak, body)
			}
		}
	}
	allowed := map[string]bool{"cwd": true, "machine": true, "kind": true, "level": true, "model": true, "active": true}
	runtimes := func(label string, threads []map[string]json.RawMessage) map[string]map[string]any {
		t.Helper()
		out := map[string]map[string]any{}
		for _, th := range threads {
			var id string
			_ = json.Unmarshal(th["id"], &id)
			rawRT, ok := th["runtime"]
			if !ok {
				continue
			}
			var rt map[string]any
			if err := json.Unmarshal(rawRT, &rt); err != nil {
				t.Fatalf("%s %s runtime is not an object: %s", label, id, rawRT)
			}
			for key := range rt {
				if !allowed[key] {
					t.Fatalf("%s %s runtime has non-whitelisted key %q", label, id, key)
				}
			}
			out[id] = rt
		}
		return out
	}

	req := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath, nil)
	req.AddCookie(env.cookie)
	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("threads status=%d", rec.Code)
	}
	assertNoPrivate("threads API", rec.Body.String())
	var list struct {
		Threads []map[string]json.RawMessage `json:"threads"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	got := runtimes("threads API", list.Threads)
	want := map[string]map[string]any{
		"th-a": {"cwd": "/home/alice/demo-app", "machine": "local", "kind": "claude", "level": "deep", "model": "opus", "active": true},
		"th-b": {"cwd": "/Users/bob/dev/sample-app", "machine": "mac", "kind": "agy", "level": "fast", "model": "gemini-2.5-flash", "active": false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("runtime = %v, want %v", got, want)
	}

	for _, id := range []string{"th-a", "th-c"} {
		req := httptest.NewRequest(http.MethodPost, testOrigin+testThreadsAPIPath+"/"+id+"/reply", strings.NewReader(`{"text":"收到"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", testOrigin)
		req.AddCookie(env.cookie)
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("reply %s status=%d body=%s", id, rec.Code, rec.Body.String())
		}
		assertNoPrivate("reply "+id, rec.Body.String())
		var resp struct {
			Thread map[string]json.RawMessage `json:"thread"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		got := runtimes("reply "+id, []map[string]json.RawMessage{resp.Thread})
		if id == "th-a" && !reflect.DeepEqual(got["th-a"], want["th-a"]) {
			t.Fatalf("reply runtime = %v, want %v", got["th-a"], want["th-a"])
		}
		if id == "th-c" && len(got) != 0 {
			t.Fatalf("reply for private-only meta exposes runtime: %v", got)
		}
	}

	data, err := os.ReadFile(env.cfg.ThreadsFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"runtime"`) {
		t.Fatalf("derived runtime written to disk: %s", data)
	}
	var disk struct {
		Threads []map[string]json.RawMessage `json:"threads"`
	}
	if err := json.Unmarshal(data, &disk); err != nil {
		t.Fatal(err)
	}
	for i, meta := range []string{liveMeta, closedMeta, privateOnlyMeta} {
		var wantMeta, gotMeta any
		_ = json.Unmarshal([]byte(meta), &wantMeta)
		if err := json.Unmarshal(disk.Threads[i]["meta"], &gotMeta); err != nil || !reflect.DeepEqual(wantMeta, gotMeta) {
			t.Fatalf("thread %d meta changed on disk: %s", i, disk.Threads[i]["meta"])
		}
	}
}

func TestSuperThreadsStatuslineWhitelistAndDegradation(t *testing.T) {
	var slPath, clPath, qcPath string
	env := newSuperTestEnv(t, func(cfg *Config) {
		stateDir := filepath.Dir(cfg.ThreadsFile)
		slPath = filepath.Join(stateDir, "super-statusline.json")
		clPath = filepath.Join(stateDir, "claude-statusline.json")
		qcPath = filepath.Join(stateDir, "quota-cache.json")
		cfg.StatuslineFile = slPath
		cfg.ClaudeStatuslineFile = clPath
		cfg.QuotaCacheFile = qcPath
	})

	getThreads := func() (int, map[string]json.RawMessage, string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath, nil)
		req.AddCookie(env.cookie)
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		var out map[string]json.RawMessage
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		return rec.Code, out, rec.Body.String()
	}

	code, resp, _ := getThreads()
	if code != http.StatusOK {
		t.Fatalf("missing snapshots status=%d", code)
	}
	for _, key := range []string{"statusline", "claude_statusline", "quota_cache"} {
		if _, ok := resp[key]; ok {
			t.Fatalf("expected %s omitted when file missing, got %s", key, resp[key])
		}
	}

	if err := os.MkdirAll(filepath.Dir(slPath), 0o700); err != nil {
		t.Fatal(err)
	}
	rawValid := `{"slot":"slot-a","model":"Gemini 2.5 Pro","ctx_pct":12.44,"ctx_used":124400,"ctx_size":1000000,"quota_5h_pct":94,"quota_5h_reset_ms":1795892400000,"quota_week_pct":55,"quota_week_reset_ms":1796277600000,"quota_3p_5h_pct":100,"quota_3p_week_pct":62,"quota_3p_week_reset_ms":1796277600000,"updated_at":"2026-11-28T16:13:00.000Z","email":"secret@example.com","token":"tok.secret","cwd":"/home/alice/super","conversation_id":"conv-0001"}`
	if err := os.WriteFile(slPath, []byte(rawValid), 0o600); err != nil {
		t.Fatal(err)
	}
	rawClaude := `{"five_hour_pct":80,"five_hour_reset_ms":1795892400000,"seven_day_pct":60,"seven_day_reset_ms":1796277600000,"updated_at":"2026-11-28T16:12:00.000Z","oauth_token":"sk-test-secret","email":"cc@example.com"}`
	if err := os.WriteFile(clPath, []byte(rawClaude), 0o600); err != nil {
		t.Fatal(err)
	}
	rawCache := `{"updated_at":"2026-11-28T02:00:00Z","slots":[{"slot":"slot-a","active":true,"gemini_5h_pct":94.0,"gemini_5h_reset":"11-28 23:10","gemini_week_pct":88.5,"gemini_week_reset":"12-01 08:00","tp_5h_pct":100.0,"tp_week_pct":62.0,"email":"slot@example.com","source":"local"},{"slot":"slot-b","active":false,"gemini_5h_pct":98.0,"gemini_5h_reset":"-","gemini_week_pct":91.0,"gemini_week_reset":"12-02 08:00","tp_5h_pct":100.0,"tp_week_pct":75.0},{"slot":"bad slot!","active":false,"gemini_5h_pct":50}]}`
	if err := os.WriteFile(qcPath, []byte(rawCache), 0o600); err != nil {
		t.Fatal(err)
	}

	code, resp, body := getThreads()
	if code != http.StatusOK {
		t.Fatalf("valid snapshots status=%d", code)
	}
	for _, leak := range []string{"secret@example.com", "cc@example.com", "slot@example.com", "tok.secret", "sk-test-secret", "conversation_id", `"email"`, `"token"`, `"cwd"`, "bad slot!"} {
		if strings.Contains(body, leak) {
			t.Fatalf("threads API leaked %s: %s", leak, body)
		}
	}

	var sl map[string]any
	if err := json.Unmarshal(resp["statusline"], &sl); err != nil {
		t.Fatalf("decode statusline: %v", err)
	}
	if sl["slot"] != "slot-a" || sl["model"] != "Gemini 2.5 Pro" || sl["ctx_pct"] != 12.4 || sl["ctx_used"] != float64(124400) ||
		sl["ctx_size"] != float64(1000000) || sl["quota_5h_pct"] != float64(94) || sl["quota_week_pct"] != float64(55) ||
		sl["quota_3p_5h_pct"] != float64(100) || sl["quota_3p_week_pct"] != float64(62) ||
		sl["updated_at"] != "2026-11-28T16:13:00.000Z" {
		t.Fatalf("unexpected statusline: %#v", sl)
	}

	var cl map[string]any
	if err := json.Unmarshal(resp["claude_statusline"], &cl); err != nil {
		t.Fatalf("decode claude_statusline: %v", err)
	}
	if cl["five_hour_pct"] != float64(80) || cl["seven_day_pct"] != float64(60) || cl["updated_at"] != "2026-11-28T16:12:00.000Z" {
		t.Fatalf("unexpected claude_statusline: %#v", cl)
	}

	var qc superQuotaCache
	if err := json.Unmarshal(resp["quota_cache"], &qc); err != nil {
		t.Fatalf("decode quota_cache: %v", err)
	}
	if qc.UpdatedAt != "2026-11-28T02:00:00Z" || len(qc.Slots) != 2 || qc.Slots[0].Slot != "slot-a" || qc.Slots[1].Slot != "slot-b" {
		t.Fatalf("unexpected quota_cache: %#v", qc)
	}
	if qc.Slots[1].Gemini5hReset != "" || qc.Slots[1].GeminiWeekReset != "12-02 08:00" {
		t.Fatalf("unexpected slot reset cleaning: %#v", qc.Slots[1])
	}

	for _, bad := range []string{
		`{not-json`,
		strings.Repeat(" ", superQuotaCacheMaxBytes+10),
		`{"slot":"bad/slot","model":"bad\nctrl","ctx_pct":150,"quota_5h_pct":-5,"five_hour_pct":101,"slots":[{"slot":"x","gemini_5h_pct":120}],"updated_at":"not-a-date"}`,
	} {
		for _, p := range []string{slPath, clPath, qcPath} {
			if err := os.WriteFile(p, []byte(bad), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		code, resp, _ = getThreads()
		if code != http.StatusOK {
			t.Fatalf("bad snapshots broke threads API: status=%d", code)
		}
		for _, key := range []string{"statusline", "claude_statusline", "quota_cache"} {
			if _, ok := resp[key]; ok {
				t.Fatalf("expected bad %s omitted, got %s", key, resp[key])
			}
		}
	}
}

func TestSuperQuotaEndpointAndThreadsQuotaZeroIsolation(t *testing.T) {
	var slPath, clPath, qcPath string
	env := newSuperTestEnv(t, func(cfg *Config) {
		stateDir := filepath.Dir(cfg.ThreadsFile)
		slPath = filepath.Join(stateDir, "super-statusline.json")
		clPath = filepath.Join(stateDir, "claude-statusline.json")
		qcPath = filepath.Join(stateDir, "quota-cache.json")
		cfg.StatuslineFile = slPath
		cfg.ClaudeStatuslineFile = clPath
		cfg.QuotaCacheFile = qcPath
	})
	seedSuperStoreV2(t, env.cfg.ThreadsFile, []superSeedThread{{
		Thread:   superThread{ID: "t001", Title: "Quota 分离验收", UpdatedAt: "2026-12-04T10:00:00Z"},
		Messages: []superMessage{{ID: "m-001", Role: "super", Text: "进度正常", TS: "2026-12-04T10:00:00Z"}},
	}})

	doGet := func(path, acceptEncoding, ifNoneMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, testOrigin+path, nil)
		req.AddCookie(env.cookie)
		if acceptEncoding != "" {
			req.Header.Set("Accept-Encoding", acceptEncoding)
		}
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		return rec
	}

	// Method check (405).
	postReq := httptest.NewRequest(http.MethodPost, testOrigin+testQuotaAPIPath, nil)
	postReq.AddCookie(env.cookie)
	postRec := httptest.NewRecorder()
	env.srv.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusMethodNotAllowed || postRec.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST /api/quota status=%d allow=%q", postRec.Code, postRec.Header().Get("Allow"))
	}

	// Missing sidecars -> empty JSON {} + fast 304.
	recEmpty := doGet(testQuotaAPIPath, "gzip", "")
	if recEmpty.Code != http.StatusOK || recEmpty.Header().Get("Content-Encoding") != "" {
		t.Fatalf("empty /api/quota status=%d enc=%q body=%s", recEmpty.Code, recEmpty.Header().Get("Content-Encoding"), recEmpty.Body.String())
	}
	if strings.TrimSpace(recEmpty.Body.String()) != "{}" {
		t.Fatalf("empty /api/quota body=%q, want {}", recEmpty.Body.String())
	}
	emptyETag := recEmpty.Header().Get("ETag")
	if emptyETag == "" {
		t.Fatal("missing ETag on empty /api/quota")
	}
	if rec304 := doGet(testQuotaAPIPath, "gzip", emptyETag); rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
		t.Fatalf("empty /api/quota 304 got status=%d len=%d", rec304.Code, rec304.Body.Len())
	}

	// Populate statusline, claude_statusline, quota_cache, super.json, and super-session.json.
	if err := os.MkdirAll(filepath.Dir(slPath), 0o700); err != nil {
		t.Fatal(err)
	}
	writeAtomic := func(p, content string) {
		t.Helper()
		tmp := p + ".tmp"
		if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, p); err != nil {
			t.Fatal(err)
		}
	}
	writeAtomic(slPath, `{"slot":"slot-a","model":"gemini-2.5-pro","ctx_pct":18.5,"ctx_used":185000,"ctx_size":1000000,"quota_5h_pct":92,"quota_5h_reset_ms":1795892400000,"quota_week_pct":64,"quota_week_reset_ms":1796277600000,"updated_at":"2026-12-04T10:00:00Z","email":"alice@example.com","token":"tok.secret"}`)
	writeAtomic(clPath, `{"five_hour_pct":75,"five_hour_reset_ms":1795892400000,"seven_day_pct":50,"seven_day_reset_ms":1796277600000,"updated_at":"2026-12-04T10:00:00Z","oauth_token":"sk-secret"}`)
	writeAtomic(qcPath, `{"updated_at":"2026-12-04T10:00:00Z","slots":[{"slot":"slot-a","active":true,"gemini_5h_pct":92.0,"gemini_5h_reset":"12-04 15:00","gemini_week_pct":64.0,"gemini_week_reset":"12-09 08:00","tp_5h_pct":100.0,"tp_week_pct":80.0,"email":"slot@example.com"},{"slot":"slot-b","active":false,"gemini_5h_pct":99.0,"gemini_5h_reset":"12-04 16:00","gemini_week_pct":85.0,"gemini_week_reset":"12-09 09:00","tp_5h_pct":100.0,"tp_week_pct":90.0}]}`)
	writeAtomic(filepath.Join(env.superHome, "super.json"), `{"super":{"kind":"agy","model":"gemini-2.5-pro","effort":"high"}}`)
	writeAtomic(filepath.Join(env.superHome, "state", "super-session.json"), `{"session_id":"sess-1","kind":"agy","model":"gemini-2.5-pro","effort":"high"}`)

	// GET /api/quota returns whitelisted payload, gzips when >= 512 B, and supports fast 304.
	recQuota := doGet(testQuotaAPIPath, "gzip", "")
	if recQuota.Code != http.StatusOK {
		t.Fatalf("/api/quota status=%d body=%s", recQuota.Code, recQuota.Body.String())
	}
	if recQuota.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip on large /api/quota payload, got enc=%q", recQuota.Header().Get("Content-Encoding"))
	}
	quotaRaw := readMaybeGzipBody(t, recQuota)
	for _, secret := range []string{"alice@example.com", "slot@example.com", "tok.secret", "sk-secret"} {
		if strings.Contains(string(quotaRaw), secret) {
			t.Fatalf("/api/quota leaked %q: %s", secret, quotaRaw)
		}
	}
	var quotaResp map[string]json.RawMessage
	if err := json.Unmarshal(quotaRaw, &quotaResp); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"statusline", "claude_statusline", "quota_cache", "super_profile"} {
		if _, ok := quotaResp[key]; !ok {
			t.Fatalf("/api/quota missing %q: %s", key, quotaRaw)
		}
	}
	quotaETag := recQuota.Header().Get("ETag")
	if recQuota304 := doGet(testQuotaAPIPath, "gzip", quotaETag); recQuota304.Code != http.StatusNotModified || recQuota304.Body.Len() != 0 {
		t.Fatalf("/api/quota 304 got status=%d len=%d", recQuota304.Code, recQuota304.Body.Len())
	}

	// GET /api/threads?quota=0 omits quota sidecars while keeping super_profile.
	recThreadsQ0 := doGet(testThreadsAPIPath+"?quota=0", "", "")
	if recThreadsQ0.Code != http.StatusOK {
		t.Fatalf("/api/threads?quota=0 status=%d body=%s", recThreadsQ0.Code, recThreadsQ0.Body.String())
	}
	var q0Resp map[string]json.RawMessage
	if err := json.Unmarshal(recThreadsQ0.Body.Bytes(), &q0Resp); err != nil {
		t.Fatal(err)
	}
	for _, omitted := range []string{"statusline", "claude_statusline", "quota_cache"} {
		if _, ok := q0Resp[omitted]; ok {
			t.Fatalf("/api/threads?quota=0 must omit %q: %s", omitted, recThreadsQ0.Body.String())
		}
	}
	if _, ok := q0Resp["super_profile"]; !ok {
		t.Fatalf("/api/threads?quota=0 must keep super_profile: %s", recThreadsQ0.Body.String())
	}
	q0ETag := recThreadsQ0.Header().Get("ETag")
	if q0ETag == "" {
		t.Fatal("missing ETag on /api/threads?quota=0")
	}

	// Mutate super-statusline.json -> /api/quota invalidates & returns new data,
	// while /api/threads?quota=0 keeps the EXACT SAME ETag and returns 304!
	writeAtomic(slPath, `{"slot":"slot-b","model":"gemini-2.5-flash","ctx_pct":42.0,"ctx_used":420000,"ctx_size":1000000,"quota_5h_pct":81,"updated_at":"2026-12-04T10:05:00Z"}`)

	recQuotaAfter := doGet(testQuotaAPIPath, "", quotaETag)
	if recQuotaAfter.Code != http.StatusOK || recQuotaAfter.Header().Get("ETag") == quotaETag {
		t.Fatalf("/api/quota should invalidate after statusline mutation: status=%d etag=%q", recQuotaAfter.Code, recQuotaAfter.Header().Get("ETag"))
	}
	if !strings.Contains(recQuotaAfter.Body.String(), `"gemini-2.5-flash"`) {
		t.Fatalf("/api/quota did not pick up mutated statusline: %s", recQuotaAfter.Body.String())
	}

	recThreadsQ0After := doGet(testThreadsAPIPath+"?quota=0", "", q0ETag)
	if recThreadsQ0After.Code != http.StatusNotModified || recThreadsQ0After.Header().Get("ETag") != q0ETag || recThreadsQ0After.Body.Len() != 0 {
		t.Fatalf("/api/threads?quota=0 must keep exact ETag and return 304 after statusline mutation: status=%d etag=%q want=%q",
			recThreadsQ0After.Code, recThreadsQ0After.Header().Get("ETag"), q0ETag)
	}

	// Bare GET /api/threads (backward compat) still embeds updated statusline.
	recThreadsDefault := doGet(testThreadsAPIPath, "", "")
	if recThreadsDefault.Code != http.StatusOK || !strings.Contains(recThreadsDefault.Body.String(), `"gemini-2.5-flash"`) {
		t.Fatalf("default /api/threads should still embed statusline: status=%d body=%s", recThreadsDefault.Code, recThreadsDefault.Body.String())
	}

	// Removing statusline file clears stat cache and omits statusline on /api/quota.
	if err := os.Remove(slPath); err != nil {
		t.Fatal(err)
	}
	recQuotaRemoved := doGet(testQuotaAPIPath, "", "")
	if recQuotaRemoved.Code != http.StatusOK || strings.Contains(recQuotaRemoved.Body.String(), `"statusline"`) {
		t.Fatalf("/api/quota should omit removed statusline: status=%d body=%s", recQuotaRemoved.Code, recQuotaRemoved.Body.String())
	}
}

func TestSuperLegacyThreadIDRouteCompat(t *testing.T) {
	var (
		mu        sync.Mutex
		delivered []string
	)
	env := newSuperTestEnv(t, func(cfg *Config) {
		cfg.Deliver = func(threadID, msgID string) {
			mu.Lock()
			delivered = append(delivered, threadID+"/"+msgID)
			mu.Unlock()
		}
	})

	now := time.Now()
	seedSuperStoreV2(t, env.cfg.ThreadsFile, []superSeedThread{
		{
			Thread: superThread{
				ID:        "t007",
				Title:     "已迁移事项",
				Source:    "看板",
				CreatedAt: "2026-11-27T05:00:00Z",
				UpdatedAt: "2026-11-27T08:00:00Z",
				Meta:      json.RawMessage(`{"chat_id":"chat_secret_t007"}`),
			},
			Messages: []superMessage{
				{ID: "m-001", Role: "super", Text: "进展汇报", TS: "2026-11-27T08:00:00Z"},
				{
					ID:            "m-002",
					Role:          "user",
					Text:          "重试这条",
					TS:            now.Add(-time.Minute).Format(time.RFC3339),
					Delivered:     boolPtr(false),
					DeliveryError: "Super 一直在忙",
				},
			},
		},
		{
			Thread: superThread{
				ID:        "th-009",
				Title:     "尚未迁移的旧事项",
				Source:    "IM",
				CreatedAt: "2026-11-27T05:00:00Z",
				UpdatedAt: "2026-11-27T06:00:00Z",
			},
		},
	})

	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, testOrigin+path, nil)
		req.AddCookie(env.cookie)
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		return rec
	}
	post := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, testOrigin+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", testOrigin)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.AddCookie(env.cookie)
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		return rec
	}

	rec := get(testThreadsAPIPath + "/th-007")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET th-007 status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "chat_secret_t007") {
		t.Fatalf("detail leaked private meta: %s", rec.Body.String())
	}
	var detail struct {
		Thread superThreadView `json:"thread"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Thread.ID != "t007" || detail.Thread.Title != "已迁移事项" || len(detail.Thread.Messages) != 2 {
		t.Fatalf("detail resolved = %+v, want t007", detail.Thread)
	}

	pinResp := decodePin(t, post(pinPath("th-007"), `{"pinned":true}`))
	if !pinResp.OK || pinResp.ThreadID != "t007" || !pinResp.Pinned || string(pinResp.Thread["id"]) != `"t007"` {
		t.Fatalf("legacy pin response = %+v", pinResp)
	}
	stored := rawStoreThreads(t, env.cfg.ThreadsFile)
	if string(stored["t007"]["pinned"]) != "true" || stored["th-007"] != nil {
		t.Fatalf("store after legacy pin = %v", stored)
	}

	if doneResp := decodeAction(t, post(donePath("th-007"), `{"done":true}`)); doneResp.ThreadID != "t007" || !doneResp.Done {
		t.Fatalf("legacy done response = %+v", doneResp)
	}
	if readResp := decodeRead(t, post(readPath("th-007"), readBody("m-001"))); readResp.ThreadID != "t007" || readResp.ReadMsgID != "m-001" {
		t.Fatalf("legacy read response = %+v", readResp)
	}
	if retryResp := decodeAction(t, post(retryPath("th-007"), `{"message_id":"m-002"}`)); retryResp.ThreadID != "t007" || !retryResp.Retried {
		t.Fatalf("legacy retry response = %+v", retryResp)
	}
	replyRec := post(testThreadsAPIPath+"/th-007/reply", `{"text":"通过旧链接回复"}`)
	if replyRec.Code != http.StatusOK {
		t.Fatalf("legacy reply status=%d body=%s", replyRec.Code, replyRec.Body.String())
	}
	var replyResp struct {
		ThreadID string       `json:"thread_id"`
		Message  superMessage `json:"message"`
	}
	if err := json.Unmarshal(replyRec.Body.Bytes(), &replyResp); err != nil {
		t.Fatal(err)
	}
	if replyResp.ThreadID != "t007" || replyResp.Message.ID != "m-003" {
		t.Fatalf("legacy reply = %+v", replyResp)
	}
	if err := markSuperDeliveryError(env.cfg.ThreadsFile, "th-007", "m-003", "backstop via legacy id"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(delivered) == 2
	})
	mu.Lock()
	gotDelivered := append([]string(nil), delivered...)
	mu.Unlock()
	for _, want := range []string{"t007/m-002", "t007/m-003"} {
		if !strings.Contains(strings.Join(gotDelivered, ","), want) {
			t.Fatalf("deliveries=%v, want %s", gotDelivered, want)
		}
	}
	t007Msgs := readSuperThreadMessagesForTest(t, env.cfg.ThreadsFile, "t007")
	if len(t007Msgs) < 3 || t007Msgs[2].DeliveryError != "backstop via legacy id" {
		t.Fatalf("backstop delivery_error = %+v", t007Msgs)
	}

	revRec := get(testThreadsAPIPath + "/t009")
	if revRec.Code != http.StatusOK || !strings.Contains(revRec.Body.String(), `"id":"th-009"`) {
		t.Fatalf("GET t009 status=%d body=%s", revRec.Code, revRec.Body.String())
	}
	if rec := get(testThreadsAPIPath + "/th-404"); rec.Code != http.StatusNotFound {
		t.Fatalf("GET th-404 status=%d, want 404", rec.Code)
	}
	if rec := post(pinPath("th-404"), `{"pinned":true}`); rec.Code != http.StatusNotFound {
		t.Fatalf("POST th-404/pin status=%d, want 404", rec.Code)
	}

	both := []superThread{{ID: "t005"}, {ID: "th-005"}}
	if idx := findSuperThreadIndex(both, "th-005"); idx != 1 {
		t.Fatalf("exact th-005 idx=%d, want 1", idx)
	}
	if idx := findSuperThreadIndex(both, "t005"); idx != 0 {
		t.Fatalf("exact t005 idx=%d, want 0", idx)
	}
}

func TestSuperLegacyThreadPathFallback(t *testing.T) {
	env := newSuperTestEnv(t)

	pngData := encodeTestImage(t, "png")
	migratedReport := writeTestFile(t, filepath.Join(env.threadsDir, "t076.d", "report.md"), []byte("# Migrated Report\n\nOK\n"))
	_ = writeTestFile(t, filepath.Join(env.threadsDir, "t076.d", "sub", "notes.md"), []byte("nested note"))
	migratedImage := writeTestFile(t, filepath.Join(env.threadsDir, "t076.d", "shot.png"), pngData)

	_ = writeTestFile(t, filepath.Join(env.threadsDir, "th-076.d", "direct.md"), []byte("legacy direct"))
	_ = writeTestFile(t, filepath.Join(env.threadsDir, "t076.d", "direct.md"), []byte("migrated shadowed"))

	sshSecretReport := writeTestFile(t, filepath.Join(env.outsideDir, ".ssh", "threads", "t076.d", "report.md"), []byte("SSH SECRET"))
	sshSecretImage := writeTestFile(t, filepath.Join(env.outsideDir, ".ssh", "threads", "t076.d", "shot.png"), pngData)
	escapeReport := filepath.Join(env.threadsDir, "t076.d", "escape.md")
	if err := os.Symlink(sshSecretReport, escapeReport); err != nil {
		t.Fatal(err)
	}
	escapeImage := filepath.Join(env.threadsDir, "t076.d", "escape.png")
	if err := os.Symlink(sshSecretImage, escapeImage); err != nil {
		t.Fatal(err)
	}

	get := func(endpoint, p string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, testOrigin+endpoint+"?path="+url.QueryEscape(p), nil)
		req.AddCookie(env.cookie)
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		return rec
	}

	legacyReport := filepath.Join(env.threadsDir, "th-076.d", "report.md")
	if rec := get(testReportAPIPath, legacyReport); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "# Migrated Report") {
		t.Fatalf("legacy report fallback status=%d body=%q (migrated=%s)", rec.Code, rec.Body.String(), migratedReport)
	}
	legacyNested := filepath.Join(env.threadsDir, "th-076.d", "sub", "notes.md")
	if rec := get(testReportAPIPath, legacyNested); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "nested note") {
		t.Fatalf("legacy nested report fallback status=%d body=%q", rec.Code, rec.Body.String())
	}
	legacyDirect := filepath.Join(env.threadsDir, "th-076.d", "direct.md")
	if rec := get(testReportAPIPath, legacyDirect); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "legacy direct") {
		t.Fatalf("existing legacy report should win over fallback: status=%d body=%q", rec.Code, rec.Body.String())
	}

	legacyImage := filepath.Join(env.threadsDir, "th-076.d", "shot.png")
	if rec := get(testImageAPIPath, legacyImage); rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" || !bytes.Equal(rec.Body.Bytes(), pngData) {
		t.Fatalf("legacy image fallback status=%d ct=%q len=%d (migrated=%s)", rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len(), migratedImage)
	}

	if rec := get(testReportAPIPath, filepath.Join(env.threadsDir, "th-076.d", "missing.md")); rec.Code != http.StatusNotFound {
		t.Fatalf("missing fallback report status=%d, want 404", rec.Code)
	}
	if rec := get(testImageAPIPath, filepath.Join(env.threadsDir, "th-076.d", "missing.png")); rec.Code != http.StatusNotFound {
		t.Fatalf("missing fallback image status=%d, want 404", rec.Code)
	}

	for _, badReport := range []string{
		env.threadsDir + "/th-076.d/../../secret/threads/t076.d/report.md",
		env.threadsDir + "/th-076.d/../t076.d/report.md",
		filepath.Join(env.outsideDir, ".ssh", "threads", "th-076.d", "report.md"),
		filepath.Join(env.threadsDir, "th-076.d", "escape.md"),
		"threads/th-076.d/report.md",
	} {
		if rec := get(testReportAPIPath, badReport); rec.Code != http.StatusForbidden {
			t.Fatalf("bad legacy report %q status=%d, want 403 (body=%q)", badReport, rec.Code, rec.Body.String())
		}
	}
	for _, badImage := range []string{
		env.threadsDir + "/th-076.d/../../secret/threads/t076.d/shot.png",
		env.threadsDir + "/th-076.d/../t076.d/shot.png",
		filepath.Join(env.outsideDir, ".ssh", "threads", "th-076.d", "shot.png"),
		filepath.Join(env.threadsDir, "th-076.d", "escape.png"),
		"threads/th-076.d/shot.png",
	} {
		if rec := get(testImageAPIPath, badImage); rec.Code != http.StatusForbidden {
			t.Fatalf("bad legacy image %q status=%d, want 403 (body=%q)", badImage, rec.Code, rec.Body.String())
		}
	}
}

func TestNewSuperTestEnvDisablesDeliveryByDefault(t *testing.T) {
	defaultEnv := newSuperTestEnv(t)
	if !defaultEnv.srv.cfg.NoDeliver || defaultEnv.srv.cfg.DeliverBin != "" {
		t.Fatalf("newSuperTestEnv server cfg: NoDeliver=%v DeliverBin=%q, want true and empty", defaultEnv.srv.cfg.NoDeliver, defaultEnv.srv.cfg.DeliverBin)
	}

	tmp := t.TempDir()
	markerBlocked := filepath.Join(tmp, "blocked.txt")
	canaryBlocked := filepath.Join(tmp, "canary-blocked")
	if err := os.WriteFile(canaryBlocked, []byte("#!/bin/sh\necho ran > "+markerBlocked+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	envBlocked := newSuperTestEnv(t, func(cfg *Config) {
		cfg.DeliverBin = canaryBlocked
	})
	req := httptest.NewRequest(http.MethodPost, testOrigin+testThreadsAPIPath, strings.NewReader(`{"text":"should not execute real deliver"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.AddCookie(envBlocked.cookie)
	rec := httptest.NewRecorder()
	envBlocked.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}
	time.Sleep(150 * time.Millisecond)
	if _, err := os.Stat(markerBlocked); !os.IsNotExist(err) {
		t.Fatalf("DeliverBin ran despite default NoDeliver=true (err=%v)", err)
	}

	markerAllowed := filepath.Join(tmp, "allowed.txt")
	canaryAllowed := filepath.Join(tmp, "canary-allowed")
	if err := os.WriteFile(canaryAllowed, []byte("#!/bin/sh\necho \"$1/$2\" > "+markerAllowed+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	envAllowed := newSuperTestEnv(t, func(cfg *Config) {
		cfg.NoDeliver = false
		cfg.DeliverBin = canaryAllowed
	})
	req2 := httptest.NewRequest(http.MethodPost, testOrigin+testThreadsAPIPath, strings.NewReader(`{"text":"explicitly enabled deliver"}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Origin", testOrigin)
	req2.Header.Set("Sec-Fetch-Site", "same-origin")
	req2.AddCookie(envAllowed.cookie)
	rec2 := httptest.NewRecorder()
	envAllowed.srv.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusCreated {
		t.Fatalf("create allowed status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	waitFor(t, func() bool {
		b, err := os.ReadFile(markerAllowed)
		return err == nil && strings.TrimSpace(string(b)) == "t001/m-001"
	})
}

func TestKindsReloadAndSavedSession(t *testing.T) {
	cfg := Config{SuperHome: t.TempDir()}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(cfg.SuperHome, path), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("super.json", `{"super":{"kind":"codex"},"disabled_kinds":[" AGY ","claude"]}`)
	if kinds := cfg.PublicConfig().EnabledKinds; !reflect.DeepEqual(kinds, []string{"codex"}) {
		t.Fatal(kinds)
	}
	if p := readSuperProfileSummary(cfg); p.Kind != "codex" || p.Disabled {
		t.Fatal(p)
	}
	write("super.json", `{"super":{"kind":"codex"},"disabled_kinds":["codex"]}`)
	if p := readSuperProfileSummary(cfg); p.Kind != "" || !p.Disabled {
		t.Fatal(p)
	}
	if err := os.Mkdir(filepath.Join(cfg.SuperHome, "state"), 0700); err != nil {
		t.Fatal(err)
	}
	write("state/super-session.json", `{"kind":"codex","model":"gpt-test"}`)
	if p := readSuperProfileSummary(cfg); p.Kind != "codex" || !p.Disabled || p.Model != "gpt-test" {
		t.Fatal(p)
	}
	write("super.json", `{"disabled_kinds":"agy"}`)
	if kinds := cfg.PublicConfig().EnabledKinds; len(kinds) != 0 {
		t.Fatal(kinds)
	}
	write("super.json", `{"disabled_kinds":[]}`)
	if kinds := cfg.PublicConfig().EnabledKinds; len(kinds) != 3 {
		t.Fatal(kinds)
	}
}

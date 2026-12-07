package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

type superCreateResponse struct {
	OK       bool                       `json:"ok"`
	ThreadID string                     `json:"thread_id"`
	Message  superMessage               `json:"message"`
	Thread   map[string]json.RawMessage `json:"thread"`
	Counts   superCounts                `json:"counts"`
}

func newSuperCreateHarness(t *testing.T, opts ...func(*Config)) (*superTestEnv, func(body string, headers map[string]string) *httptest.ResponseRecorder) {
	t.Helper()
	env := newSuperTestEnv(t, opts...)
	post := func(body string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, testOrigin+testThreadsAPIPath, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", testOrigin)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		for k, v := range headers {
			if v == "" {
				req.Header.Del(k)
			} else {
				req.Header.Set(k, v)
			}
		}
		req.AddCookie(env.cookie)
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		return rec
	}
	return env, post
}

func decodeCreate(t *testing.T, rec *httptest.ResponseRecorder) superCreateResponse {
	t.Helper()
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp superCreateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode create response: %v (%s)", err, rec.Body.String())
	}
	return resp
}

func threadField[T any](t *testing.T, th map[string]json.RawMessage, key string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(th[key], &v); err != nil {
		t.Fatalf("thread.%s: %v (%s)", key, err, th[key])
	}
	return v
}

func TestSuperCreateThreadRequiresAuthentication(t *testing.T) {
	env := newSuperTestEnv(t)
	req := httptest.NewRequest(http.MethodPost, testOrigin+testThreadsAPIPath, strings.NewReader(`{"text":"hi"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", testOrigin)
	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous create status=%d, want 401", rec.Code)
	}
}

func TestSuperCreateThreadRejectsBadRequests(t *testing.T) {
	delivered := 0
	env, post := newSuperCreateHarness(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) { delivered++ }
	})

	for _, tc := range []struct {
		name    string
		body    string
		headers map[string]string
		want    int
	}{
		{"cross-origin", `{"text":"hi"}`, map[string]string{"Origin": "http://evil.example.com", "Sec-Fetch-Site": ""}, http.StatusForbidden},
		{"cross-site fetch metadata", `{"text":"hi"}`, map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"same-site fetch metadata", `{"text":"hi"}`, map[string]string{"Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		{"form body", `text=hi`, map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, http.StatusUnsupportedMediaType},
		{"no content type", `{"text":"hi"}`, map[string]string{"Content-Type": ""}, http.StatusUnsupportedMediaType},
		{"empty text", `{"text":""}`, nil, http.StatusBadRequest},
		{"blank text", `{"text":" \n\t "}`, nil, http.StatusBadRequest},
		{"missing text", `{"title":"只有标题"}`, nil, http.StatusBadRequest},
		{"unknown field", `{"text":"hi","status":"done"}`, nil, http.StatusBadRequest},
		{"trailing data", `{"text":"hi"}{"text":"again"}`, nil, http.StatusBadRequest},
		{"not an object", `["hi"]`, nil, http.StatusBadRequest},
		{"NUL in text", `{"text":"a\u0000b"}`, nil, http.StatusBadRequest},
		{"title too long", `{"text":"hi","title":"` + strings.Repeat("长", superTitleMaxRunes+1) + `"}`, nil, http.StatusBadRequest},
		{"text too long", `{"text":"` + strings.Repeat("a", superReplyMaxBytes+1) + `"}`, nil, http.StatusRequestEntityTooLarge},
		{"body over the cap", `{"text":"` + strings.Repeat("a", superReplyBodyLimit) + `"}`, nil, http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rec := post(tc.body, tc.headers); rec.Code != tc.want {
				t.Fatalf("status=%d, want %d (body=%s)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}

	if _, err := os.Stat(env.cfg.ThreadsFile); !os.IsNotExist(err) {
		t.Fatalf("rejected requests must not write the store (stat err=%v)", err)
	}
	if delivered != 0 {
		t.Fatalf("rejected requests triggered %d deliveries", delivered)
	}

	if rec := post(`{"text":"hi","title":"`+strings.Repeat("长", superTitleMaxRunes)+`"}`, nil); rec.Code != http.StatusCreated {
		t.Fatalf("120-rune title status=%d body=%s", rec.Code, rec.Body.String())
	}
	req := httptest.NewRequest(http.MethodPut, testOrigin+testThreadsAPIPath, strings.NewReader(`{}`))
	req.AddCookie(env.cookie)
	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD, POST" {
		t.Fatalf("PUT status=%d allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
}

func TestSuperCreateThreadPersistsAndDelivers(t *testing.T) {
	type call struct{ thread, msg string }
	calls := make(chan call, 4)
	env, post := newSuperCreateHarness(t, func(cfg *Config) {
		cfg.Deliver = func(threadID, msgID string) { calls <- call{threadID, msgID} }
	})

	meta := `{"chat_id":"chat_secret","pane_id":"w1:p1","cwd":"/srv/x"}`
	raw := `{"version":2,"next_id":4,"threads":[` +
		`{"id":"th-001","title":"旧事项","status":"action","source":"IM","summary":"","draft":"","reports":[],"created_at":"2026-11-27T01:00:00Z","updated_at":"2026-11-27T01:00:00Z","meta":` + meta + `},` +
		`{"id":"th-003","title":"已闭环","status":"done","source":"本地","summary":"","draft":"","reports":[],"created_at":"2026-11-27T01:00:00Z","updated_at":"2026-11-27T01:00:00Z"}]}`
	if err := os.MkdirAll(filepath.Dir(env.cfg.ThreadsFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(env.cfg.ThreadsFile, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	text := "## 帮我看下 **主网关**为什么 TLS 续期失败了，顺便检查一下证书定时器\n第二行细节"
	before := time.Now().Add(-time.Second)
	rec := post(`{"text":`+jsonString(text)+`}`, nil)
	resp := decodeCreate(t, rec)
	if strings.Contains(rec.Body.String(), `"meta"`) || strings.Contains(rec.Body.String(), "chat_secret") {
		t.Fatalf("create response leaks meta: %s", rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content-type=%q", ct)
	}
	if !resp.OK || resp.ThreadID != "t004" {
		t.Fatalf("thread_id=%q ok=%v", resp.ThreadID, resp.OK)
	}
	wantTitle := "帮我看下 主网关为什么 TLS 续期失败了，顺便检查一下…"
	if got := threadField[string](t, resp.Thread, "title"); got != wantTitle {
		t.Fatalf("default title=%q, want %q", got, wantTitle)
	}
	if utf8.RuneCountInString(strings.TrimSuffix(wantTitle, "…")) != superAutoTitleRunes {
		t.Fatalf("default title must keep %d runes before the ellipsis", superAutoTitleRunes)
	}
	if !threadField[bool](t, resp.Thread, "working") || threadField[bool](t, resp.Thread, "done") {
		t.Fatalf("a new thread must be working and not done: %s / %s", resp.Thread["working"], resp.Thread["done"])
	}
	if got := threadField[string](t, resp.Thread, "source"); got != superBoardSource {
		t.Fatalf("source=%q", got)
	}
	if _, ok := resp.Thread["runtime"]; ok {
		t.Fatalf("a fresh thread has no runtime: %s", resp.Thread["runtime"])
	}
	msgs := threadField[[]superMessage](t, resp.Thread, "messages")
	if len(msgs) != 1 || !reflect.DeepEqual(msgs[0], resp.Message) {
		t.Fatalf("messages=%+v message=%+v", msgs, resp.Message)
	}
	m := resp.Message
	if m.ID != "m-001" || m.Role != "user" || m.Text != text || m.Delivered == nil || *m.Delivered {
		t.Fatalf("first message=%+v", m)
	}
	ts, err := time.Parse(time.RFC3339, m.TS)
	if err != nil || ts.Before(before) || ts.After(time.Now().Add(time.Second)) {
		t.Fatalf("message ts=%q err=%v", m.TS, err)
	}
	if created := threadField[string](t, resp.Thread, "created_at"); created != m.TS || threadField[string](t, resp.Thread, "updated_at") != m.TS {
		t.Fatalf("created_at/updated_at must match the first message ts")
	}
	if resp.Counts != (superCounts{Active: 2, Working: 1, Done: 1, Total: 3}) {
		t.Fatalf("counts=%+v", resp.Counts)
	}

	select {
	case c := <-calls:
		if c != (call{"t004", "m-001"}) {
			t.Fatalf("delivered %+v", c)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no async delivery for the new thread")
	}

	resp = decodeCreate(t, post(`{"text":"第二件事","title":"  自定义\n标题\t\u202e反转  "}`, nil))
	if resp.ThreadID != "t005" || threadField[string](t, resp.Thread, "title") != "自定义 标题 反转" {
		t.Fatalf("custom title thread=%s title=%s", resp.ThreadID, resp.Thread["title"])
	}
	<-calls

	data, err := os.ReadFile(env.cfg.ThreadsFile)
	if err != nil {
		t.Fatal(err)
	}
	var disk struct {
		Version int                          `json:"version"`
		NextID  int                          `json:"next_id"`
		Threads []map[string]json.RawMessage `json:"threads"`
	}
	if err := json.Unmarshal(data, &disk); err != nil {
		t.Fatal(err)
	}
	if disk.Version != superStoreVersion || disk.NextID != 6 || len(disk.Threads) != 4 {
		t.Fatalf("disk version=%d next_id=%d threads=%d", disk.Version, disk.NextID, len(disk.Threads))
	}
	var wantMeta, gotMeta any
	_ = json.Unmarshal([]byte(meta), &wantMeta)
	_ = json.Unmarshal(disk.Threads[0]["meta"], &gotMeta)
	if !reflect.DeepEqual(wantMeta, gotMeta) {
		t.Fatalf("existing meta changed: %s", disk.Threads[0]["meta"])
	}
	created := disk.Threads[2]
	if string(created["meta"]) != "{}" {
		t.Fatalf("new thread meta=%s, want {}", created["meta"])
	}
	if threadField[string](t, created, "id") != "t004" || !threadField[bool](t, created, "working") || threadField[bool](t, created, "done") {
		t.Fatalf("persisted thread=%v", created)
	}
	if strings.Contains(string(data), `"status"`) || !threadField[bool](t, disk.Threads[1], "done") || threadField[bool](t, disk.Threads[0], "working") {
		t.Fatalf("legacy threads after the create: %s", data)
	}
	if _, hasEmbedded := created["messages"]; hasEmbedded {
		t.Fatalf("v2 threads.json must not embed messages: %v", created)
	}
	if threadField[int](t, created, "msg_count") != 1 || threadField[int](t, created, "total_msg_count") != 1 ||
		threadField[int](t, created, "pending_count") != 1 || threadField[string](t, created, "latest_msg_id") != "m-001" {
		t.Fatalf("persisted v2 index stats=%v", created)
	}
	diskDoc, err := readSuperMessagesUnlocked(superThreadMessagesPath(env.cfg.ThreadsFile, "t004"))
	if err != nil {
		t.Fatal(err)
	}
	if diskDoc.Version != superMessagesVersion || diskDoc.ThreadID != "t004" || diskDoc.NextSeq != 2 ||
		len(diskDoc.Messages) != 1 || diskDoc.Messages[0].Delivered == nil || *diskDoc.Messages[0].Delivered ||
		diskDoc.Messages[0].ID != "m-001" || diskDoc.Messages[0].Role != "user" {
		t.Fatalf("persisted messages.json=%+v", diskDoc)
	}
	for _, key := range []string{"summary", "draft", "reports", "created_at", "updated_at"} {
		if _, ok := created[key]; !ok {
			t.Fatalf("persisted thread lacks %q: %v", key, created)
		}
	}

	_, list := getSuperThreads(t, env)
	if list.Counts != (superCounts{Active: 3, Working: 2, Done: 1, Total: 4}) || list.Threads[1].ID != "t005" && list.Threads[1].ID != "t004" {
		t.Fatalf("list after create: counts=%+v first=%v", list.Counts, list.Threads)
	}
}

func getSuperThreads(t *testing.T, env *superTestEnv) (*httptest.ResponseRecorder, struct {
	Threads []superThread `json:"threads"`
	Counts  superCounts   `json:"counts"`
}) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath, nil)
	req.AddCookie(env.cookie)
	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	var out struct {
		Threads []superThread `json:"threads"`
		Counts  superCounts   `json:"counts"`
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("threads status=%d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return rec, out
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestDeriveSuperTitle(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"帮我看下网关", "帮我看下网关"},
		{"\n\n   首行有空白   \n第二行", "首行有空白"},
		{"# 标题：", "标题"},
		{"> 引用一句话", "引用一句话"},
		{"- [ ] 写测试", "写测试"},
		{"1. 第一步先排查", "第一步先排查"},
		{"1.5 倍速播放卡顿", "1.5 倍速播放卡顿"},
		{"#123 号问题", "#123 号问题"},
		{"**重要** 看下 `make check`", "重要 看下 make check"},
		{"看 [日志](https://example.com/a) 和 ![截图](threads/a.png)", "看 日志 和 截图"},
		{"![](threads/a.png)", "[图片]"},
		{"```\ncode line\n```", "code line"},
		{"---\n真正的第一句", "真正的第一句"},
		{"---", "---"},
		{"a\tb   c", "a b c"},
		{strings.Repeat("字", 28), strings.Repeat("字", 28)},
		{strings.Repeat("字", 29), strings.Repeat("字", 28) + "…"},
		{strings.Repeat("字", 27) + "，后面很长很长", strings.Repeat("字", 27) + "…"},
		{"emoji 😀 不会被截成半个字符" + strings.Repeat("😀", 30), "emoji 😀 不会被截成半个字符" + strings.Repeat("😀", 11) + "…"},
	} {
		got := deriveSuperTitle(tc.text)
		if got != tc.want {
			t.Errorf("deriveSuperTitle(%q) = %q, want %q", tc.text, got, tc.want)
		}
		if !utf8.ValidString(got) || utf8.RuneCountInString(got) > superAutoTitleRunes+1 {
			t.Errorf("deriveSuperTitle(%q) = %q is not a valid short title", tc.text, got)
		}
	}
}

func panelNextThreadID(store *superStore) string {
	nextID := store.NextID
	if nextID < 1 {
		nextID = 1
	}
	maxNum := max(0, nextID-1)
	for _, th := range store.Threads {
		if m := superThreadNumPattern.FindStringSubmatch(th.ID); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil {
				maxNum = max(maxNum, n)
			}
		}
	}
	num := maxNum + 1
	store.NextID = num + 1
	return fmt.Sprintf("t%03d", num)
}

func TestAllocateSuperThreadIDMatchesPanel(t *testing.T) {
	threads := func(ids ...string) []superThread {
		out := make([]superThread, len(ids))
		for i, id := range ids {
			out[i] = superThread{ID: id}
		}
		return out
	}
	for _, tc := range []struct {
		name     string
		nextID   int
		ids      []string
		want     string
		wantNext int
	}{
		{"empty store", 1, nil, "t001", 2},
		{"next_id zero", 0, nil, "t001", 2},
		{"next_id negative", -7, nil, "t001", 2},
		{"in sync", 15, []string{"t001", "t014"}, "t015", 16},
		{"in sync legacy", 15, []string{"th-001", "th-014"}, "t015", 16},
		{"next_id behind the highest id", 3, []string{"th-001", "th-009"}, "t010", 11},
		{"next_id ahead after deletions", 20, []string{"th-005"}, "t020", 21},
		{"next_id equals highest id", 9, []string{"t009"}, "t010", 11},
		{"mixed canonical and legacy highest legacy", 2, []string{"t004", "th-011", "t008"}, "t012", 13},
		{"mixed canonical and legacy highest canonical", 2, []string{"th-004", "t012", "th-009"}, "t013", 14},
		{"ignores foreign ids", 2, []string{"t-009", "T050", "w-099", "tx", "th-x", "th-", "t", "TH-050", "th-001", "t001"}, "t002", 3},
		{"mixed canonical legacy and foreign ids", 5, []string{"t003", "th-007", "t-009", "T050", "w-099", "tx"}, "t008", 9},
		{"leading zeros", 1, []string{"th-0042"}, "t043", 44},
		{"four digits from legacy", 999, []string{"th-999"}, "t1000", 1001},
		{"four digits from canonical", 999, []string{"t999"}, "t1000", 1001},
		{"after four digits", 1000, []string{"t1000"}, "t1001", 1002},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gateway := superStore{NextID: tc.nextID, Threads: threads(tc.ids...)}
			panel := superStore{NextID: tc.nextID, Threads: threads(tc.ids...)}
			got := allocateSuperThreadID(&gateway)
			if got != tc.want || gateway.NextID != tc.wantNext {
				t.Fatalf("allocate = %s next_id=%d, want %s next_id=%d", got, gateway.NextID, tc.want, tc.wantNext)
			}
			if mirror := panelNextThreadID(&panel); mirror != got || panel.NextID != gateway.NextID {
				t.Fatalf("panel formula = %s next_id=%d, server = %s next_id=%d", mirror, panel.NextID, got, gateway.NextID)
			}
		})
	}
}

func TestSuperCreateThreadConcurrentIDsNeverCollide(t *testing.T) {
	var (
		mu        sync.Mutex
		delivered = map[string]string{}
		wg        sync.WaitGroup
	)
	const n = 16
	wg.Add(n)
	env, post := newSuperCreateHarness(t, func(cfg *Config) {
		cfg.Deliver = func(threadID, msgID string) {
			mu.Lock()
			delivered[threadID] = msgID
			mu.Unlock()
			wg.Done()
		}
	})
	seedSuperStore(t, env.cfg.ThreadsFile, []superThread{{ID: "th-001", Title: "已有"}})

	ids := make(chan string, n)
	var reqs sync.WaitGroup
	for i := 0; i < n; i++ {
		reqs.Add(1)
		go func(i int) {
			defer reqs.Done()
			rec := post(fmt.Sprintf(`{"text":"并发新建 %d"}`, i), nil)
			if rec.Code != http.StatusCreated {
				t.Errorf("create %d status=%d body=%s", i, rec.Code, rec.Body.String())
				return
			}
			var resp superCreateResponse
			_ = json.Unmarshal(rec.Body.Bytes(), &resp)
			ids <- resp.ThreadID
		}(i)
	}
	reqs.Wait()
	close(ids)
	waitGroupWithin(t, &wg, 3*time.Second)

	var got []string
	for id := range ids {
		got = append(got, id)
	}
	sort.Strings(got)
	var want []string
	for i := 2; i <= n+1; i++ {
		want = append(want, fmt.Sprintf("t%03d", i))
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ids=%v, want %v", got, want)
	}
	store, err := readSuperStoreUnlocked(env.cfg.ThreadsFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(store.Threads) != n+1 || store.NextID != n+2 {
		t.Fatalf("store threads=%d next_id=%d", len(store.Threads), store.NextID)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(delivered) != n {
		t.Fatalf("delivered %d threads, want %d", len(delivered), n)
	}
	for _, id := range want {
		if delivered[id] != "m-001" {
			t.Fatalf("delivery for %s = %q", id, delivered[id])
		}
	}
}

func waitGroupWithin(t *testing.T, wg *sync.WaitGroup, d time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatal("timed out waiting for async delivery hooks")
	}
}

// superPanelCLI locates the repo-local Super board CLI (SUPER_PANEL_BIN, else
// ../../bin/panel); skips cleanly when not present yet.
func superPanelCLI(t *testing.T) string {
	t.Helper()
	bin := strings.TrimSpace(os.Getenv("SUPER_PANEL_BIN"))
	if bin == "" {
		bin = filepath.Join("..", "..", "bin", "panel")
	}
	if _, err := os.Stat(bin); err != nil {
		t.Skipf("bin/panel not available: %v", err)
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	if err := exec.Command("python3", bin, "working", "--help").Run(); err != nil {
		t.Skipf("bin/panel predates the working flag: %v", err)
	}
	probeDir := t.TempDir()
	probeThreads := filepath.Join(probeDir, "state", "threads.json")
	probeCmd := exec.Command("python3", bin, "new", "v2-probe", "--incoming", "hi")
	probeCmd.Env = append(os.Environ(), "SUPER_THREADS_FILE="+probeThreads, "SUPER_HOME="+probeDir, "SUPER_THREADS_DIR=")
	if err := probeCmd.Run(); err != nil {
		t.Skipf("bin/panel v2 probe failed: %v", err)
	}
	if _, err := os.Stat(superThreadMessagesPath(probeThreads, "t001")); err != nil {
		t.Skipf("bin/panel predates v2 split message storage: %v", err)
	}
	return bin
}

func TestSuperCreateThreadInterleavesWithPanelCLI(t *testing.T) {
	panelBin := superPanelCLI(t)
	env, post := newSuperCreateHarness(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) {}
	})
	runPanel := func(stdin string, args ...string) string {
		t.Helper()
		cmd := exec.Command("python3", append([]string{panelBin}, args...)...)
		cmd.Env = append(os.Environ(), "SUPER_THREADS_FILE="+env.cfg.ThreadsFile, "SUPER_HOME="+env.superHome, "SUPER_THREADS_DIR=")
		cmd.Stdin = strings.NewReader(stdin)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Errorf("panel %v: %v: %s", args, err, stderr.String())
		}
		return stdout.String()
	}

	runPanel("", "new", "CLI 先建", "--meta", "chat_id=chat_cli")
	if id := decodeCreate(t, post(`{"text":"网关接着建"}`, nil)).ThreadID; id != "t002" {
		t.Fatalf("server after CLI got %s, want t002", id)
	}
	if out := runPanel("", "new", "CLI 再建"); !strings.HasPrefix(out, "t003 ") {
		t.Fatalf("CLI after server printed %q, want t003", out)
	}

	const each = 6
	var wg sync.WaitGroup
	for i := 0; i < each; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			if rec := post(fmt.Sprintf(`{"text":"网关并发 %d"}`, i), nil); rec.Code != http.StatusCreated {
				t.Errorf("server create %d status=%d", i, rec.Code)
			}
		}(i)
		go func(i int) {
			defer wg.Done()
			runPanel("", "new", fmt.Sprintf("CLI 并发 %d", i))
		}(i)
	}
	wg.Wait()

	var ls struct {
		Threads []map[string]any `json:"threads"`
		Counts  map[string]int   `json:"counts"`
	}
	if err := json.Unmarshal([]byte(runPanel("", "ls", "--json")), &ls); err != nil {
		t.Fatalf("panel ls --json after server writes: %v", err)
	}
	seen := map[string]bool{}
	for _, th := range ls.Threads {
		id, _ := th["id"].(string)
		if seen[id] {
			t.Fatalf("duplicate id %s", id)
		}
		seen[id] = true
	}
	total := 3 + 2*each
	if len(seen) != total || ls.Counts["total"] != total {
		t.Fatalf("threads=%d counts=%v, want %d", len(seen), ls.Counts, total)
	}
	for i := 1; i <= total; i++ {
		if id := fmt.Sprintf("t%03d", i); !seen[id] {
			t.Fatalf("numbering has a gap at %s: %v", id, seen)
		}
	}
	store, err := readSuperStoreUnlocked(env.cfg.ThreadsFile)
	if err != nil {
		t.Fatal(err)
	}
	if store.NextID != total+1 {
		t.Fatalf("next_id=%d, want %d", store.NextID, total+1)
	}
	var show map[string]any
	if err := json.Unmarshal([]byte(runPanel("", "show", "t001", "--json")), &show); err != nil {
		t.Fatal(err)
	}
	if meta, _ := show["meta"].(map[string]any); meta["chat_id"] != "chat_cli" {
		t.Fatalf("CLI meta lost: %v", show["meta"])
	}
	if err := json.Unmarshal([]byte(runPanel("", "show", "t002", "--json")), &show); err != nil {
		t.Fatal(err)
	}
	msgs, _ := show["messages"].([]any)
	if _, seen := show["done"]; seen || show["source"] != superBoardSource || show["working"] != true || len(msgs) != 1 {
		t.Fatalf("server thread as seen by the CLI: %v", show)
	}
	if first, _ := msgs[0].(map[string]any); first["delivered"] != false || first["role"] != "user" {
		t.Fatalf("server first message as seen by the CLI: %v", first)
	}
}

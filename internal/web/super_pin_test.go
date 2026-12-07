package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"testing"
)

type superPinResponse struct {
	OK       bool                       `json:"ok"`
	ThreadID string                     `json:"thread_id"`
	Pinned   bool                       `json:"pinned"`
	Thread   map[string]json.RawMessage `json:"thread"`
	Counts   superCounts                `json:"counts"`
}

func newSuperWriteHarness(t *testing.T, opts ...func(*Config)) (*superTestEnv, func(path, body string, headers map[string]string) *httptest.ResponseRecorder) {
	t.Helper()
	env := newSuperTestEnv(t, opts...)
	post := func(path, body string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, testOrigin+path, strings.NewReader(body))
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

func pinPath(id string) string { return testThreadsAPIPath + "/" + id + "/pin" }

func seedPinBoard(t *testing.T, threadsFile string) {
	t.Helper()
	seedSuperStoreV2(t, threadsFile, []superSeedThread{
		{
			Thread: superThread{
				ID: "th-001", Title: "客户追问", Source: "IM私聊",
				CreatedAt: "2026-11-27T05:00:00-08:00", UpdatedAt: "2026-11-27T08:00:00-08:00",
				Reports: []string{},
				Meta:    json.RawMessage(`{"chat_id":"chat_secret","pane_id":"w1:p2","cwd":"/home/alice/super"}`),
			},
			Messages: []superMessage{{ID: "m-001", Role: "incoming", Sender: "Bob", Text: "在吗", TS: "2026-11-27T08:00:00-08:00"}},
		},
		{
			Thread: superThread{
				ID: "th-012", Title: "算力与机器每日巡检", Done: true, Source: "定时巡检",
				CreatedAt: "2026-11-20T09:00:00-08:00", UpdatedAt: "2026-11-27T06:00:00-08:00",
				Reports: []string{"/home/alice/super/threads/th-012.d/report.md"},
				Meta:    json.RawMessage(`{"chat_id":"chat_patrol","root_id":"msg_1"}`),
			},
		},
		{
			Thread: superThread{
				ID: "th-003", Title: "排查卡顿", Working: true, Source: "看板",
				CreatedAt: "2026-11-27T06:30:00-08:00", UpdatedAt: "2026-11-27T07:00:00-08:00",
				Reports: []string{}, Meta: json.RawMessage(`{}`),
			},
		},
	})
}

func rawStoreThreads(t *testing.T, threadsFile string) map[string]map[string]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(threadsFile)
	if err != nil {
		t.Fatal(err)
	}
	var store struct {
		Threads []map[string]json.RawMessage `json:"threads"`
	}
	if err := json.Unmarshal(raw, &store); err != nil {
		t.Fatalf("store is not valid JSON: %v", err)
	}
	out := map[string]map[string]json.RawMessage{}
	for _, th := range store.Threads {
		var id string
		_ = json.Unmarshal(th["id"], &id)
		out[id] = th
	}
	return out
}

func withoutKey(m map[string]json.RawMessage, key string) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for k, v := range m {
		if k != key {
			out[k] = v
		}
	}
	return out
}

func decodePin(t *testing.T, rec *httptest.ResponseRecorder) superPinResponse {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("pin status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp superPinResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode pin response: %v (%s)", err, rec.Body.String())
	}
	return resp
}

func TestSuperPinRequiresAuthentication(t *testing.T) {
	env := newSuperTestEnv(t)
	seedPinBoard(t, env.cfg.ThreadsFile)
	before, _ := os.ReadFile(env.cfg.ThreadsFile)
	req := httptest.NewRequest(http.MethodPost, testOrigin+pinPath("th-012"), strings.NewReader(`{"pinned":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", testOrigin)
	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous pin status=%d, want 401", rec.Code)
	}
	if after, _ := os.ReadFile(env.cfg.ThreadsFile); !bytes.Equal(before, after) {
		t.Fatal("anonymous pin changed the store")
	}
}

func TestSuperPinRejectsBadRequests(t *testing.T) {
	delivered := 0
	env, post := newSuperWriteHarness(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) { delivered++ }
	})
	seedPinBoard(t, env.cfg.ThreadsFile)
	before, _ := os.ReadFile(env.cfg.ThreadsFile)

	for _, tc := range []struct {
		name    string
		path    string
		body    string
		headers map[string]string
		want    int
	}{
		{"cross-origin", pinPath("th-012"), `{"pinned":true}`, map[string]string{"Origin": "http://evil.example.com", "Sec-Fetch-Site": ""}, http.StatusForbidden},
		{"cross-site fetch metadata", pinPath("th-012"), `{"pinned":true}`, map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"same-site fetch metadata", pinPath("th-012"), `{"pinned":true}`, map[string]string{"Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		{"form body", pinPath("th-012"), `pinned=true`, map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, http.StatusUnsupportedMediaType},
		{"no content type", pinPath("th-012"), `{"pinned":true}`, map[string]string{"Content-Type": ""}, http.StatusUnsupportedMediaType},
		{"missing flag", pinPath("th-012"), `{}`, nil, http.StatusBadRequest},
		{"null flag", pinPath("th-012"), `{"pinned":null}`, nil, http.StatusBadRequest},
		{"string flag", pinPath("th-012"), `{"pinned":"true"}`, nil, http.StatusBadRequest},
		{"number flag", pinPath("th-012"), `{"pinned":1}`, nil, http.StatusBadRequest},
		{"unknown field", pinPath("th-012"), `{"pinned":true,"status":"action"}`, nil, http.StatusBadRequest},
		{"trailing data", pinPath("th-012"), `{"pinned":true}{"pinned":false}`, nil, http.StatusBadRequest},
		{"not an object", pinPath("th-012"), `[true]`, nil, http.StatusBadRequest},
		{"body over the cap", pinPath("th-012"), `{"pinned":true,"pad":"` + strings.Repeat("a", superReplyBodyLimit) + `"}`, nil, http.StatusRequestEntityTooLarge},
		{"unknown thread", pinPath("th-999"), `{"pinned":true}`, nil, http.StatusNotFound},
		{"unknown action", testThreadsAPIPath + "/th-012/pinned", `{"pinned":true}`, nil, http.StatusNotFound},
		{"bad thread id", testThreadsAPIPath + "/th.012/pin", `{"pinned":true}`, nil, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rec := post(tc.path, tc.body, tc.headers); rec.Code != tc.want {
				t.Fatalf("status=%d, want %d (body=%s)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}

	req := httptest.NewRequest(http.MethodGet, testOrigin+pinPath("th-012"), nil)
	req.AddCookie(env.cookie)
	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "POST" {
		t.Fatalf("GET pin status=%d allow=%q", rec.Code, rec.Header().Get("Allow"))
	}

	if after, _ := os.ReadFile(env.cfg.ThreadsFile); !bytes.Equal(before, after) {
		t.Fatal("rejected requests changed the store")
	}
	if delivered != 0 {
		t.Fatalf("rejected requests triggered %d deliveries", delivered)
	}
}

func TestSuperPinIsSilentPlacement(t *testing.T) {
	delivered := 0
	env, post := newSuperWriteHarness(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) { delivered++ }
	})
	seedPinBoard(t, env.cfg.ThreadsFile)
	orig := rawStoreThreads(t, env.cfg.ThreadsFile)
	wantCounts := superCounts{Active: 2, Working: 1, Done: 1, Total: 3, Unread: 1}

	resp := decodePin(t, post(pinPath("th-012"), `{"pinned":true}`, nil))
	if !resp.OK || resp.ThreadID != "th-012" || !resp.Pinned || resp.Counts != wantCounts {
		t.Fatalf("pin response = %+v", resp)
	}
	if string(resp.Thread["pinned"]) != "true" || string(resp.Thread["done"]) != "true" ||
		string(resp.Thread["updated_at"]) != `"2026-11-27T06:00:00-08:00"` {
		t.Fatalf("pin response thread = %s / %s / %s", resp.Thread["pinned"], resp.Thread["done"], resp.Thread["updated_at"])
	}
	if _, leaked := resp.Thread["meta"]; leaked {
		t.Fatal("pin response leaked meta")
	}

	stored := rawStoreThreads(t, env.cfg.ThreadsFile)
	if string(stored["th-012"]["pinned"]) != "true" {
		t.Fatalf("store pinned=%s", stored["th-012"]["pinned"])
	}
	if !reflect.DeepEqual(withoutKey(stored["th-012"], "pinned"), orig["th-012"]) {
		t.Fatalf("pin changed more than the flag:\n got %v\nwant %v", stored["th-012"], orig["th-012"])
	}
	for _, id := range []string{"th-001", "th-003"} {
		if !reflect.DeepEqual(stored[id], orig[id]) {
			t.Fatalf("pin touched %s", id)
		}
	}

	rec := httptest.NewRecorder()
	serveSuperThreads(rec, httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath, nil), env.cfg)
	var list struct {
		Threads []map[string]json.RawMessage `json:"threads"`
		Counts  superCounts                  `json:"counts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, th := range list.Threads {
		var id string
		_ = json.Unmarshal(th["id"], &id)
		order = append(order, id+"="+string(th["pinned"]))
		if _, leaked := th["meta"]; leaked {
			t.Fatalf("list leaked meta for %s", id)
		}
	}
	if !reflect.DeepEqual(order, []string{"th-001=", "th-003=", "th-012=true"}) || list.Counts != wantCounts {
		t.Fatalf("list order/pins = %v counts=%+v", order, list.Counts)
	}

	st1, _ := os.Stat(env.cfg.ThreadsFile)
	decodePin(t, post(pinPath("th-012"), `{"pinned":true}`, nil))
	st2, _ := os.Stat(env.cfg.ThreadsFile)
	if !os.SameFile(st1, st2) || !st1.ModTime().Equal(st2.ModTime()) {
		t.Fatal("re-pinning rewrote the store")
	}

	resp = decodePin(t, post(pinPath("th-012"), `{"pinned":false}`, nil))
	if resp.Pinned || resp.Counts != wantCounts {
		t.Fatalf("unpin response = %+v", resp)
	}
	if _, has := resp.Thread["pinned"]; has {
		t.Fatal("an unpinned thread still carries the flag")
	}
	if got := rawStoreThreads(t, env.cfg.ThreadsFile); !reflect.DeepEqual(got, orig) {
		t.Fatal("unpin did not bring the store back to its original threads")
	}
	if delivered != 0 {
		t.Fatalf("pinning delivered %d messages", delivered)
	}
}

func TestSuperPinSurvivesRepliesAndCreates(t *testing.T) {
	env, post := newSuperWriteHarness(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) {}
	})
	seedPinBoard(t, env.cfg.ThreadsFile)
	decodePin(t, post(pinPath("th-012"), `{"pinned":true}`, nil))

	if rec := post(testThreadsAPIPath+"/th-001/reply", `{"text":"收到"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("reply status=%d", rec.Code)
	}
	if rec := post(testThreadsAPIPath, `{"text":"新事项"}`, nil); rec.Code != http.StatusCreated {
		t.Fatalf("create status=%d", rec.Code)
	}
	if got := string(rawStoreThreads(t, env.cfg.ThreadsFile)["th-012"]["pinned"]); got != "true" {
		t.Fatalf("other writes dropped the pin: %q", got)
	}

	rec := post(testThreadsAPIPath+"/th-012/reply", `{"text":"今天的巡检再看一眼"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("reply to pinned status=%d", rec.Code)
	}
	var reply struct {
		Thread map[string]json.RawMessage `json:"thread"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &reply)
	th := rawStoreThreads(t, env.cfg.ThreadsFile)["th-012"]
	if string(th["pinned"]) != "true" || string(th["working"]) != "true" || string(th["done"]) != "false" || string(th["updated_at"]) == `"2026-11-27T06:00:00-08:00"` ||
		string(reply.Thread["pinned"]) != "true" {
		t.Fatalf("pinned thread after reply: pinned=%s working=%s done=%s updated=%s view=%s", th["pinned"], th["working"], th["done"], th["updated_at"], reply.Thread["pinned"])
	}
}

func TestSuperPinConcurrentWithReplies(t *testing.T) {
	var mu sync.Mutex
	delivered := 0
	env, post := newSuperWriteHarness(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) {
			mu.Lock()
			delivered++
			mu.Unlock()
		}
	})
	seedPinBoard(t, env.cfg.ThreadsFile)
	decodePin(t, post(pinPath("th-003"), `{"pinned":true}`, nil))

	const n = 8
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(3)
		go func(i int) {
			defer wg.Done()
			if rec := post(testThreadsAPIPath+"/th-001/reply", fmt.Sprintf(`{"text":"并发回复 %d"}`, i), nil); rec.Code != http.StatusOK {
				t.Errorf("reply %d status=%d", i, rec.Code)
			}
		}(i)
		go func() {
			defer wg.Done()
			if rec := post(pinPath("th-012"), `{"pinned":true}`, nil); rec.Code != http.StatusOK {
				t.Errorf("pin status=%d", rec.Code)
			}
		}()
		go func() {
			defer wg.Done()
			if rec := post(pinPath("th-003"), `{"pinned":false}`, nil); rec.Code != http.StatusOK {
				t.Errorf("unpin status=%d", rec.Code)
			}
		}()
	}
	wg.Wait()

	store, err := readSuperStoreUnlocked(env.cfg.ThreadsFile)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]superThread{}
	for _, th := range store.Threads {
		byID[th.ID] = th
	}
	th001Msgs := readSuperThreadMessagesForTest(t, env.cfg.ThreadsFile, "th-001")
	if len(store.Threads) != 3 || len(th001Msgs) != 1+n || byID["th-001"].MsgCount != 1+n || !byID["th-012"].Pinned || byID["th-003"].Pinned {
		t.Fatalf("threads=%d th-001 msgs=%d (index=%d) th-012 pinned=%v th-003 pinned=%v",
			len(store.Threads), len(th001Msgs), byID["th-001"].MsgCount, byID["th-012"].Pinned, byID["th-003"].Pinned)
	}
	if !byID["th-012"].Done || byID["th-012"].UpdatedAt != "2026-11-27T06:00:00-08:00" {
		t.Fatalf("pin raced into done/time: %v %s", byID["th-012"].Done, byID["th-012"].UpdatedAt)
	}
	if !json.Valid(byID["th-001"].Meta) || string(byID["th-012"].Meta) == "" {
		t.Fatal("meta lost under concurrent writes")
	}
	mu.Lock()
	defer mu.Unlock()
	if delivered != n {
		t.Fatalf("delivered %d, want %d (pins must not deliver)", delivered, n)
	}
}

func TestSuperPinInterleavesWithPanelCLI(t *testing.T) {
	panelBin := superPanelCLI(t)
	env, post := newSuperWriteHarness(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) {}
	})
	runPanel := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("python3", append([]string{panelBin}, args...)...)
		cmd.Env = append(os.Environ(), "SUPER_THREADS_FILE="+env.cfg.ThreadsFile, "SUPER_HOME="+env.superHome, "SUPER_THREADS_DIR=")
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Errorf("panel %v: %v: %s", args, err, stderr.String())
		}
		return stdout.String()
	}
	if err := exec.Command("python3", panelBin, "pin", "--help").Run(); err != nil {
		t.Skipf("bin/panel has no pin command: %v", err)
	}
	pinnedOf := func(id string) string {
		return string(rawStoreThreads(t, env.cfg.ThreadsFile)[id]["pinned"])
	}

	runPanel("new", "算力与机器每日巡检", "--meta", "chat_id=chat_cli")
	runPanel("new", "空闲")

	decodePin(t, post(pinPath("t001"), `{"pinned":true}`, nil))
	if ls := runPanel("ls"); !strings.Contains(ls, "t001  [置顶]  (本地)") {
		t.Fatalf("panel ls does not mark the server's pin:\n%s", ls)
	}
	runPanel("note", "t001", "今日结论")
	runPanel("working", "t001", "on")
	if pinnedOf("t001") != "true" {
		t.Fatal("CLI writes dropped the server's pin")
	}

	runPanel("pin", "t002")
	if rec := post(testThreadsAPIPath+"/t002/reply", `{"text":"看看"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("reply status=%d", rec.Code)
	}
	if pinnedOf("t002") != "true" {
		t.Fatal("a server reply dropped the CLI's pin")
	}
	runPanel("unpin", "t002")
	if pinnedOf("t002") != "" {
		t.Fatal("panel unpin left the flag")
	}

	const each = 5
	var wg sync.WaitGroup
	for i := 0; i < each; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			if rec := post(testThreadsAPIPath+"/t001/reply", fmt.Sprintf(`{"text":"网关 %d"}`, i), nil); rec.Code != http.StatusOK {
				t.Errorf("reply %d status=%d", i, rec.Code)
			}
		}(i)
		go func(i int) {
			defer wg.Done()
			runPanel("note", "t002", fmt.Sprintf("CLI %d", i), "--pin")
		}(i)
	}
	wg.Wait()
	store, err := readSuperStoreUnlocked(env.cfg.ThreadsFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, th := range store.Threads {
		msgs := readSuperThreadMessagesForTest(t, env.cfg.ThreadsFile, th.ID)
		switch th.ID {
		case "t001":
			if !th.Pinned || len(msgs) != 1+each {
				t.Fatalf("t001 pinned=%v msgs=%d", th.Pinned, len(msgs))
			}
		case "t002":
			if !th.Pinned || len(msgs) != 1+each {
				t.Fatalf("t002 pinned=%v msgs=%d", th.Pinned, len(msgs))
			}
		}
	}
}

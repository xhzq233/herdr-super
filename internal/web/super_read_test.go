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

type superReadResponse struct {
	OK        bool                       `json:"ok"`
	ThreadID  string                     `json:"thread_id"`
	ReadMsgID string                     `json:"read_msg_id"`
	Thread    map[string]json.RawMessage `json:"thread"`
	Counts    superCounts                `json:"counts"`
}

func readPath(id string) string { return testThreadsAPIPath + "/" + id + "/read" }

func readBody(msgID string) string { return fmt.Sprintf(`{"message_id":%q}`, msgID) }

func seedReadBoard(t *testing.T, threadsFile string) {
	t.Helper()
	seedSuperStoreV2(t, threadsFile, []superSeedThread{
		{
			Thread: superThread{
				ID: "th-001", Title: "客户追问", Source: "IM私聊",
				CreatedAt: "2026-11-27T05:00:00-08:00", UpdatedAt: "2026-11-27T08:00:00-08:00",
				Reports: []string{},
				Meta:    json.RawMessage(`{"chat_id":"chat_secret","pane_id":"w1:p2"}`),
			},
			Messages: []superMessage{
				{ID: "m-001", Role: "incoming", Sender: "Bob", Text: "在吗", TS: "2026-11-27T07:00:00-08:00"},
				{ID: "m-002", Role: "super", Text: "拟回复已备好", TS: "2026-11-27T08:00:00-08:00"},
			},
		},
		{
			Thread: superThread{
				ID: "th-012", Title: "算力与机器每日巡检", Done: true, Source: "定时巡检", Pinned: true,
				CreatedAt: "2026-11-20T09:00:00-08:00", UpdatedAt: "2026-11-27T06:00:00-08:00",
				Reports: []string{},
				Meta:    json.RawMessage(`{"chat_id":"chat_patrol","patrol_key":"daily"}`),
			},
			Messages: []superMessage{
				{ID: "m-001", Role: "super", Text: "第一期", TS: "2026-11-25T06:00:00-08:00"},
				{ID: "m-002", Role: "user", Text: "收到", TS: "2026-11-25T07:00:00-08:00"},
				{ID: "m-003", Role: "super", Text: "第二期", TS: "2026-11-26T06:00:00-08:00"},
				{ID: "m-004", Role: "super", Text: "第三期", TS: "2026-11-27T06:00:00-08:00"},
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

func decodeRead(t *testing.T, rec *httptest.ResponseRecorder) superReadResponse {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("read status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp superReadResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode read response: %v (%s)", err, rec.Body.String())
	}
	return resp
}

func TestSuperUnreadCountRule(t *testing.T) {
	msgs := []superMessage{
		{ID: "m-001", Role: "incoming"},
		{ID: "m-002", Role: "super"},
		{ID: "m-003", Role: "user"},
		{ID: "m-004", Role: "super"},
	}
	for _, tc := range []struct {
		mark string
		msgs []superMessage
		want int
	}{
		{"", msgs, 3},
		{"m-001", msgs, 2},
		{"m-002", msgs, 1},
		{"m-003", msgs, 1},
		{"m-004", msgs, 0},
		{"m-404", msgs, 3},
		{"m-002", msgs[:3], 0},
		{"", nil, 0},
		{"m-001", msgs[:1], 0},
		{"m-003", msgs[2:3], 0},
	} {
		th := superThread{ReadMsgID: tc.mark}
		refreshSuperThreadIndex(&th, tc.msgs)
		if got := superUnreadCount(th); got != tc.want {
			t.Errorf("mark %q over %d messages: unread=%d, want %d", tc.mark, len(tc.msgs), got, tc.want)
		}
	}
	indexed := func(th superThread, m []superMessage) superThread {
		refreshSuperThreadIndex(&th, m)
		return th
	}
	counts := computeSuperCounts([]superThread{
		indexed(superThread{Done: true}, msgs),
		indexed(superThread{Done: true, ReadMsgID: "m-004"}, msgs),
		indexed(superThread{ReadMsgID: "m-002"}, msgs),
		{Working: true},
	})
	if counts != (superCounts{Active: 2, Working: 1, Done: 2, Total: 4, Unread: 2}) {
		t.Fatalf("counts = %+v", counts)
	}
}

func TestSuperReadRequiresAuthentication(t *testing.T) {
	env := newSuperTestEnv(t)
	seedReadBoard(t, env.cfg.ThreadsFile)
	before, _ := os.ReadFile(env.cfg.ThreadsFile)
	req := httptest.NewRequest(http.MethodPost, testOrigin+readPath("th-012"), strings.NewReader(readBody("m-004")))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", testOrigin)
	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous read status=%d, want 401", rec.Code)
	}
	if after, _ := os.ReadFile(env.cfg.ThreadsFile); !bytes.Equal(before, after) {
		t.Fatal("anonymous read changed the store")
	}
}

var readRefusals = map[string]string{
	"missing id":                "缺少 message_id",
	"null id":                   "缺少 message_id",
	"empty id":                  "缺少 message_id",
	"message of another thread": "该 Thread 中没有这条消息",
	"unknown message":           "该 Thread 中没有这条消息",
	"unknown thread":            "未找到对应的 Thread",
}

func TestSuperReadRejectsBadRequests(t *testing.T) {
	delivered := 0
	env, post := newSuperWriteHarness(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) { delivered++ }
	})
	seedReadBoard(t, env.cfg.ThreadsFile)
	before, _ := os.ReadFile(env.cfg.ThreadsFile)

	for _, tc := range []struct {
		name    string
		path    string
		body    string
		headers map[string]string
		want    int
	}{
		{"cross-origin", readPath("th-012"), readBody("m-004"), map[string]string{"Origin": "http://evil.example.com", "Sec-Fetch-Site": ""}, http.StatusForbidden},
		{"cross-site fetch metadata", readPath("th-012"), readBody("m-004"), map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"same-site fetch metadata", readPath("th-012"), readBody("m-004"), map[string]string{"Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		{"form body", readPath("th-012"), `message_id=m-004`, map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, http.StatusUnsupportedMediaType},
		{"text body", readPath("th-012"), readBody("m-004"), map[string]string{"Content-Type": "text/plain"}, http.StatusUnsupportedMediaType},
		{"missing id", readPath("th-012"), `{}`, nil, http.StatusBadRequest},
		{"null id", readPath("th-012"), `{"message_id":null}`, nil, http.StatusBadRequest},
		{"empty id", readPath("th-012"), `{"message_id":""}`, nil, http.StatusBadRequest},
		{"number id", readPath("th-012"), `{"message_id":4}`, nil, http.StatusBadRequest},
		{"unknown field", readPath("th-012"), `{"message_id":"m-004","status":"action"}`, nil, http.StatusBadRequest},
		{"trailing data", readPath("th-012"), readBody("m-004") + readBody("m-001"), nil, http.StatusBadRequest},
		{"not an object", readPath("th-012"), `["m-004"]`, nil, http.StatusBadRequest},
		{"body over the cap", readPath("th-012"), `{"message_id":"` + strings.Repeat("a", superReplyBodyLimit) + `"}`, nil, http.StatusRequestEntityTooLarge},
		{"message of another thread", readPath("th-003"), readBody("m-001"), nil, http.StatusBadRequest},
		{"unknown message", readPath("th-012"), readBody("m-005"), nil, http.StatusBadRequest},
		{"unknown thread", readPath("th-999"), readBody("m-001"), nil, http.StatusNotFound},
		{"unknown action", testThreadsAPIPath + "/th-012/seen", readBody("m-004"), nil, http.StatusNotFound},
		{"bad thread id", testThreadsAPIPath + "/th.012/read", readBody("m-004"), nil, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := post(tc.path, tc.body, tc.headers)
			if rec.Code != tc.want {
				t.Fatalf("status=%d, want %d (body=%s)", rec.Code, tc.want, rec.Body.String())
			}
			if why := readRefusals[tc.name]; why != "" && !strings.Contains(rec.Body.String(), why) {
				t.Fatalf("body=%q, want it to say %q", rec.Body.String(), why)
			}
		})
	}

	req := httptest.NewRequest(http.MethodGet, testOrigin+readPath("th-012"), nil)
	req.AddCookie(env.cookie)
	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "POST" {
		t.Fatalf("GET read status=%d allow=%q", rec.Code, rec.Header().Get("Allow"))
	}

	if after, _ := os.ReadFile(env.cfg.ThreadsFile); !bytes.Equal(before, after) {
		t.Fatal("rejected requests changed the store")
	}
	if delivered != 0 {
		t.Fatalf("rejected requests triggered %d deliveries", delivered)
	}
}

func TestSuperReadMovesOnlyForwardAndSilently(t *testing.T) {
	delivered := 0
	env, post := newSuperWriteHarness(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) { delivered++ }
	})
	seedReadBoard(t, env.cfg.ThreadsFile)
	orig := rawStoreThreads(t, env.cfg.ThreadsFile)
	base := superCounts{Active: 2, Working: 1, Done: 1, Total: 3}

	resp := decodeRead(t, post(readPath("th-012"), readBody("m-003"), nil))
	if want := (superCounts{Active: 2, Working: 1, Done: 1, Total: 3, Unread: 2}); !resp.OK || resp.ThreadID != "th-012" || resp.ReadMsgID != "m-003" || resp.Counts != want {
		t.Fatalf("read response = %+v", resp)
	}
	if string(resp.Thread["read_msg_id"]) != `"m-003"` || string(resp.Thread["done"]) != "true" ||
		string(resp.Thread["updated_at"]) != `"2026-11-27T06:00:00-08:00"` || string(resp.Thread["pinned"]) != "true" {
		t.Fatalf("read response thread = %s / %s / %s / %s", resp.Thread["read_msg_id"], resp.Thread["done"], resp.Thread["updated_at"], resp.Thread["pinned"])
	}
	if _, leaked := resp.Thread["meta"]; leaked {
		t.Fatal("read response leaked meta")
	}
	if _, hasMsgs := resp.Thread["messages"]; hasMsgs {
		t.Fatal("read response must omit full messages array")
	}

	stored := rawStoreThreads(t, env.cfg.ThreadsFile)
	stripReadIndex := func(m map[string]json.RawMessage) map[string]json.RawMessage {
		out := map[string]json.RawMessage{}
		for k, v := range m {
			if k == "read_msg_id" || k == "unread_count" || k == "first_unread_id" {
				continue
			}
			out[k] = v
		}
		return out
	}
	if string(stored["th-012"]["read_msg_id"]) != `"m-003"` || string(stored["th-012"]["unread_count"]) != "1" ||
		string(stored["th-012"]["first_unread_id"]) != `"m-004"` ||
		!reflect.DeepEqual(stripReadIndex(stored["th-012"]), stripReadIndex(orig["th-012"])) {
		t.Fatalf("read changed more than the mark/unread index:\n got %v\nwant %v", stored["th-012"], orig["th-012"])
	}
	for _, id := range []string{"th-001", "th-003"} {
		if !reflect.DeepEqual(stored[id], orig[id]) {
			t.Fatalf("read touched %s", id)
		}
	}

	st1, _ := os.Stat(env.cfg.ThreadsFile)
	for _, msgID := range []string{"m-003", "m-002", "m-001"} {
		if resp := decodeRead(t, post(readPath("th-012"), readBody(msgID), nil)); resp.ReadMsgID != "m-003" || string(resp.Thread["read_msg_id"]) != `"m-003"` {
			t.Fatalf("read %s moved the mark back: %+v", msgID, resp)
		}
	}
	st2, _ := os.Stat(env.cfg.ThreadsFile)
	if !os.SameFile(st1, st2) || !st1.ModTime().Equal(st2.ModTime()) {
		t.Fatal("a read that does not move the mark rewrote the store")
	}

	resp = decodeRead(t, post(readPath("th-012"), readBody("m-004"), nil))
	if want := (superCounts{Active: 2, Working: 1, Done: 1, Total: 3, Unread: 1}); resp.ReadMsgID != "m-004" || resp.Counts != want {
		t.Fatalf("caught-up response = %+v", resp)
	}
	resp = decodeRead(t, post(readPath("th-001"), readBody("m-002"), nil))
	if want := base; resp.Counts != want {
		t.Fatalf("all read: counts = %+v, want %+v", resp.Counts, want)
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
	var marks []string
	for _, th := range list.Threads {
		var id string
		_ = json.Unmarshal(th["id"], &id)
		marks = append(marks, id+"="+string(th["read_msg_id"]))
		if _, leaked := th["meta"]; leaked {
			t.Fatalf("list leaked meta for %s", id)
		}
	}
	if !reflect.DeepEqual(marks, []string{`th-001="m-002"`, "th-003=", `th-012="m-004"`}) || list.Counts != base {
		t.Fatalf("list marks = %v counts=%+v", marks, list.Counts)
	}

	store, _ := readSuperStoreUnlocked(env.cfg.ThreadsFile)
	for i := range store.Threads {
		if store.Threads[i].ID == "th-012" {
			mp := superThreadMessagesPath(env.cfg.ThreadsFile, "th-012")
			doc, _ := readSuperMessagesUnlocked(mp)
			doc.Messages = append(doc.Messages, superMessage{ID: "m-005", Role: "super", Text: "第四期", TS: "2026-11-28T06:00:00-08:00"})
			if err := writeSuperMessagesAtomicUnlocked(mp, doc); err != nil {
				t.Fatal(err)
			}
			refreshSuperThreadIndex(&store.Threads[i], doc.Messages)
		}
	}
	if err := writeSuperStoreAtomicUnlocked(env.cfg.ThreadsFile, store); err != nil {
		t.Fatal(err)
	}
	if counts := computeSuperCounts(store.Threads); counts.Unread != 1 {
		t.Fatalf("new issue after the mark: unread=%d", counts.Unread)
	}
	if delivered != 0 {
		t.Fatalf("reading delivered %d messages", delivered)
	}
}

func TestSuperRepliesAndCreatesMarkTheirThreadRead(t *testing.T) {
	env, post := newSuperWriteHarness(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) {}
	})
	seedReadBoard(t, env.cfg.ThreadsFile)

	rec := post(testThreadsAPIPath+"/th-001/reply", `{"text":"按拟回复发"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("reply status=%d body=%s", rec.Code, rec.Body.String())
	}
	var reply struct {
		Message superMessage               `json:"message"`
		Thread  map[string]json.RawMessage `json:"thread"`
		Counts  superCounts                `json:"counts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	if reply.Message.ID != "m-003" || string(reply.Thread["read_msg_id"]) != `"m-003"` || reply.Counts.Unread != 1 {
		t.Fatalf("reply: msg=%s mark=%s unread=%d", reply.Message.ID, reply.Thread["read_msg_id"], reply.Counts.Unread)
	}
	if got := string(rawStoreThreads(t, env.cfg.ThreadsFile)["th-001"]["read_msg_id"]); got != `"m-003"` {
		t.Fatalf("stored mark after reply = %s", got)
	}

	rec = post(testThreadsAPIPath, `{"text":"新事项"}`, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status=%d", rec.Code)
	}
	var created struct {
		ThreadID string                     `json:"thread_id"`
		Thread   map[string]json.RawMessage `json:"thread"`
		Counts   superCounts                `json:"counts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if string(created.Thread["read_msg_id"]) != `"m-001"` || created.Counts.Unread != 1 {
		t.Fatalf("create: mark=%s unread=%d", created.Thread["read_msg_id"], created.Counts.Unread)
	}

	decodeRead(t, post(readPath("th-012"), readBody("m-004"), nil))
	if rec := post(pinPath("th-012"), `{"pinned":false}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("unpin status=%d", rec.Code)
	}
	if rec := post(testThreadsAPIPath+"/th-003/reply", `{"text":"看看"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("reply status=%d", rec.Code)
	}
	stored := rawStoreThreads(t, env.cfg.ThreadsFile)
	if string(stored["th-012"]["read_msg_id"]) != `"m-004"` || string(stored["th-001"]["read_msg_id"]) != `"m-003"` ||
		string(stored[created.ThreadID]["read_msg_id"]) != `"m-001"` || string(stored["th-003"]["read_msg_id"]) != `"m-001"` {
		t.Fatalf("marks after mixed writes: %s %s %s %s", stored["th-012"]["read_msg_id"], stored["th-001"]["read_msg_id"],
			stored[created.ThreadID]["read_msg_id"], stored["th-003"]["read_msg_id"])
	}
	if _, pinned := stored["th-012"]["pinned"]; pinned {
		t.Fatal("unpin did not stick next to the mark")
	}
}

func TestSuperReadConcurrentWithReplies(t *testing.T) {
	var mu sync.Mutex
	delivered := 0
	env, post := newSuperWriteHarness(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) {
			mu.Lock()
			delivered++
			mu.Unlock()
		}
	})
	seedReadBoard(t, env.cfg.ThreadsFile)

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
			if rec := post(readPath("th-001"), readBody("m-001"), nil); rec.Code != http.StatusOK {
				t.Errorf("stale read status=%d", rec.Code)
			}
		}()
		go func(i int) {
			defer wg.Done()
			if rec := post(readPath("th-012"), readBody(fmt.Sprintf("m-%03d", 1+i%4)), nil); rec.Code != http.StatusOK {
				t.Errorf("read status=%d", rec.Code)
			}
		}(i)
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
	th001 := byID["th-001"]
	th001Msgs := readSuperThreadMessagesForTest(t, env.cfg.ThreadsFile, "th-001")
	if len(th001Msgs) != 2+n || th001.MsgCount != 2+n || th001.ReadMsgID != th001Msgs[len(th001Msgs)-1].ID {
		t.Fatalf("th-001 msgs=%d (index=%d) mark=%s (last %s)", len(th001Msgs), th001.MsgCount, th001.ReadMsgID, th001Msgs[len(th001Msgs)-1].ID)
	}
	if th := byID["th-012"]; th.ReadMsgID != "m-004" || !th.Done || th.UpdatedAt != "2026-11-27T06:00:00-08:00" || !th.Pinned {
		t.Fatalf("th-012 after concurrent reads: mark=%s done=%v updated=%s pinned=%v", th.ReadMsgID, th.Done, th.UpdatedAt, th.Pinned)
	}
	var patrolMeta map[string]string
	if err := json.Unmarshal(byID["th-012"].Meta, &patrolMeta); err != nil || !json.Valid(th001.Meta) ||
		!reflect.DeepEqual(patrolMeta, map[string]string{"chat_id": "chat_patrol", "patrol_key": "daily"}) {
		t.Fatalf("meta lost under concurrent writes: %s", byID["th-012"].Meta)
	}
	mu.Lock()
	defer mu.Unlock()
	if delivered != n {
		t.Fatalf("delivered %d, want %d (reads must not deliver)", delivered, n)
	}
}

func TestSuperReadInterleavesWithPanelCLI(t *testing.T) {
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
	markOf := func(id string) string {
		return string(rawStoreThreads(t, env.cfg.ThreadsFile)[id]["read_msg_id"])
	}
	lsLine := func(id string) string {
		for _, line := range strings.Split(runPanel("ls"), "\n") {
			if strings.HasPrefix(line, id+"  ") {
				return line
			}
		}
		t.Fatalf("panel ls has no %s", id)
		return ""
	}

	runPanel("new", "每日简报", "--pin", "--incoming", "开个简报")
	decodeAction(t, post(donePath("t001"), `{"done":true}`, nil))
	runPanel("note", "t001", "第一期")
	if !strings.Contains(lsLine("t001"), "[未读:2]") {
		t.Fatalf("panel ls does not count unread:\n%s", lsLine("t001"))
	}
	decodeRead(t, post(readPath("t001"), readBody("m-002"), nil))
	if strings.Contains(lsLine("t001"), "[未读") {
		t.Fatalf("panel ls still shows unread after the board read it:\n%s", lsLine("t001"))
	}

	runPanel("note", "t001", "第二期", "--hand-back")
	runPanel("update", "t001", "--summary", "第二期摘要", "--meta", "digest_key=agent-groups")
	runPanel("unpin", "t001")
	runPanel("pin", "t001")
	if markOf("t001") != `"m-002"` || !strings.Contains(lsLine("t001"), "[未读:1]") ||
		string(rawStoreThreads(t, env.cfg.ThreadsFile)["t001"]["done"]) != "true" {
		t.Fatalf("after non-reactivating CLI writes: mark=%s line=%s", markOf("t001"), lsLine("t001"))
	}
	runPanel("working", "t001", "on")
	if markOf("t001") != `"m-002"` || string(rawStoreThreads(t, env.cfg.ThreadsFile)["t001"]["done"]) != "false" {
		t.Fatalf("after CLI working on: mark=%s done=%s", markOf("t001"), rawStoreThreads(t, env.cfg.ThreadsFile)["t001"]["done"])
	}
	var list struct {
		Counts superCounts `json:"counts"`
	}
	rec := httptest.NewRecorder()
	serveSuperThreads(rec, httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath, nil), env.cfg)
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if list.Counts.Unread != 1 {
		t.Fatalf("server unread=%d, want 1 like panel ls", list.Counts.Unread)
	}

	const each = 5
	var wg sync.WaitGroup
	for i := 0; i < each; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			runPanel("note", "t001", fmt.Sprintf("第 %d 期", 3+i))
		}(i)
		go func() {
			defer wg.Done()
			if rec := post(readPath("t001"), readBody("m-003"), nil); rec.Code != http.StatusOK {
				t.Errorf("read status=%d body=%s", rec.Code, rec.Body.String())
			}
		}()
	}
	wg.Wait()
	store, err := readSuperStoreUnlocked(env.cfg.ThreadsFile)
	if err != nil {
		t.Fatal(err)
	}
	th := store.Threads[0]
	msgs := readSuperThreadMessagesForTest(t, env.cfg.ThreadsFile, th.ID)
	if len(msgs) != 3+each || th.ReadMsgID != "m-003" || !th.Pinned || superUnreadCount(th) != each {
		t.Fatalf("after racing: msgs=%d mark=%s pinned=%v unread=%d", len(msgs), th.ReadMsgID, th.Pinned, superUnreadCount(th))
	}
	if !strings.Contains(lsLine("t001"), fmt.Sprintf("[未读:%d]", each)) {
		t.Fatalf("panel ls disagrees with the server:\n%s", lsLine("t001"))
	}
}

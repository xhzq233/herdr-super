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
	"strings"
	"sync"
	"testing"
	"time"
)

func donePath(id string) string  { return testThreadsAPIPath + "/" + id + "/done" }
func retryPath(id string) string { return testThreadsAPIPath + "/" + id + "/retry" }

type superActionResponse struct {
	OK       bool                       `json:"ok"`
	ThreadID string                     `json:"thread_id"`
	Done     bool                       `json:"done"`
	Retried  bool                       `json:"retried"`
	Message  superMessage               `json:"message"`
	Thread   map[string]json.RawMessage `json:"thread"`
	Counts   superCounts                `json:"counts"`
}

func decodeAction(t *testing.T, rec *httptest.ResponseRecorder) superActionResponse {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp superActionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	return resp
}

func boolPtr(v bool) *bool { return &v }

func seedDeliveryBoard(t *testing.T, threadsFile string) {
	t.Helper()
	now := time.Now()
	seedSuperStoreV2(t, threadsFile, []superSeedThread{
		{
			Thread: superThread{
				ID: "th-001", Title: "客户追问", Done: true, Source: "IM私聊",
				CreatedAt: "2026-11-27T05:00:00-08:00", UpdatedAt: "2026-11-27T08:00:00-08:00",
				Reports:   []string{},
				ReadMsgID: "m-005",
				Meta:      json.RawMessage(`{"chat_id":"chat_secret","pane_id":"w1:p2"}`),
			},
			Messages: []superMessage{
				{ID: "m-001", Role: "user", Text: "已送达", TS: "2026-11-27T08:00:00-08:00", Delivered: boolPtr(true)},
				{ID: "m-002", Role: "user", Text: "没送到", TS: now.Add(-time.Minute).Format(time.RFC3339), Delivered: boolPtr(false),
					DeliveryError: "Super 一直在忙，等了 5 分钟没投出去"},
				{ID: "m-003", Role: "user", Text: "卡住了", TS: now.Add(-superDeliverStale - time.Minute).Format(time.RFC3339), Delivered: boolPtr(false)},
				{ID: "m-004", Role: "user", Text: "正在投", TS: now.Format(time.RFC3339), Delivered: boolPtr(false)},
				{ID: "m-005", Role: "super", Text: "Super 的话", TS: now.Format(time.RFC3339)},
			},
		},
		{
			Thread: superThread{
				ID: "th-003", Title: "排查卡顿", Working: true, Source: "看板",
				CreatedAt: "2026-11-27T06:30:00-08:00", UpdatedAt: "2026-11-27T07:00:00-08:00",
				Reports: []string{}, Meta: json.RawMessage(`{"pane_id":"w1:p3","run_state":"working"}`),
			},
		},
		{
			Thread: superThread{
				ID: "th-012", Title: "算力与机器每日巡检", Done: true, Source: "定时巡检",
				CreatedAt: "2026-11-20T09:00:00-08:00", UpdatedAt: "2026-11-27T06:00:00-08:00",
				Reports: []string{}, Meta: json.RawMessage(`{"root_id":"msg_1"}`),
			},
		},
	})
}

func TestSuperDoneAndRetryRequireAuthentication(t *testing.T) {
	delivered := 0
	env := newSuperTestEnv(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) { delivered++ }
	})
	seedDeliveryBoard(t, env.cfg.ThreadsFile)
	before, _ := os.ReadFile(env.cfg.ThreadsFile)
	for _, tc := range []struct{ path, body string }{
		{donePath("th-003"), `{"done":true}`},
		{retryPath("th-001"), `{"message_id":"m-002"}`},
	} {
		req := httptest.NewRequest(http.MethodPost, testOrigin+tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", testOrigin)
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous %s status=%d, want 401", tc.path, rec.Code)
		}
	}
	if after, _ := os.ReadFile(env.cfg.ThreadsFile); !bytes.Equal(before, after) {
		t.Fatal("anonymous writes changed the store")
	}
	if delivered != 0 {
		t.Fatalf("anonymous retry delivered %d", delivered)
	}
}

func TestSuperDoneAndRetryRejectBadRequests(t *testing.T) {
	delivered := 0
	env, post := newSuperWriteHarness(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) { delivered++ }
	})
	seedDeliveryBoard(t, env.cfg.ThreadsFile)
	before, _ := os.ReadFile(env.cfg.ThreadsFile)

	for _, tc := range []struct {
		name    string
		path    string
		body    string
		headers map[string]string
		want    int
	}{
		{"done cross-origin", donePath("th-003"), `{"done":true}`, map[string]string{"Origin": "http://evil.example.com", "Sec-Fetch-Site": ""}, http.StatusForbidden},
		{"done cross-site", donePath("th-003"), `{"done":true}`, map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"done same-site", donePath("th-003"), `{"done":true}`, map[string]string{"Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		{"done form body", donePath("th-003"), `done=true`, map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, http.StatusUnsupportedMediaType},
		{"done missing", donePath("th-003"), `{}`, nil, http.StatusBadRequest},
		{"done null", donePath("th-003"), `{"done":null}`, nil, http.StatusBadRequest},
		{"done as a string", donePath("th-003"), `{"done":"true"}`, nil, http.StatusBadRequest},
		{"done as a number", donePath("th-003"), `{"done":1}`, nil, http.StatusBadRequest},
		{"the old status body", donePath("th-003"), `{"status":"done"}`, nil, http.StatusBadRequest},
		{"done unknown field", donePath("th-003"), `{"done":true,"working":false}`, nil, http.StatusBadRequest},
		{"done trailing data", donePath("th-003"), `{"done":true}{}`, nil, http.StatusBadRequest},
		{"done over the cap", donePath("th-003"), `{"done":true,"pad":"` + strings.Repeat("a", superReplyBodyLimit) + `"}`, nil, http.StatusRequestEntityTooLarge},
		{"done unknown thread", donePath("th-999"), `{"done":true}`, nil, http.StatusNotFound},
		{"the old status endpoint is gone", testThreadsAPIPath + "/th-003/status", `{"status":"done"}`, nil, http.StatusNotFound},
		{"retry cross-origin", retryPath("th-001"), `{"message_id":"m-002"}`, map[string]string{"Origin": "http://evil.example.com", "Sec-Fetch-Site": ""}, http.StatusForbidden},
		{"retry cross-site", retryPath("th-001"), `{"message_id":"m-002"}`, map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"retry no content type", retryPath("th-001"), `{"message_id":"m-002"}`, map[string]string{"Content-Type": ""}, http.StatusUnsupportedMediaType},
		{"retry missing id", retryPath("th-001"), `{}`, nil, http.StatusBadRequest},
		{"retry empty id", retryPath("th-001"), `{"message_id":""}`, nil, http.StatusBadRequest},
		{"retry unknown field", retryPath("th-001"), `{"message_id":"m-002","force":true}`, nil, http.StatusBadRequest},
		{"retry unknown message", retryPath("th-001"), `{"message_id":"m-404"}`, nil, http.StatusBadRequest},
		{"retry Super's message", retryPath("th-001"), `{"message_id":"m-005"}`, nil, http.StatusUnprocessableEntity},
		{"retry while in flight", retryPath("th-001"), `{"message_id":"m-004"}`, nil, http.StatusConflict},
		{"retry unknown thread", retryPath("th-999"), `{"message_id":"m-002"}`, nil, http.StatusNotFound},
		{"unknown action", testThreadsAPIPath + "/th-001/working", `{"working":false}`, nil, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rec := post(tc.path, tc.body, tc.headers); rec.Code != tc.want {
				t.Fatalf("status=%d, want %d (body=%s)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
	for _, path := range []string{donePath("th-001"), retryPath("th-001")} {
		req := httptest.NewRequest(http.MethodGet, testOrigin+path, nil)
		req.AddCookie(env.cookie)
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "POST" {
			t.Fatalf("GET %s status=%d allow=%q", path, rec.Code, rec.Header().Get("Allow"))
		}
	}
	if after, _ := os.ReadFile(env.cfg.ThreadsFile); !bytes.Equal(before, after) {
		t.Fatal("rejected requests changed the store")
	}
	if delivered != 0 {
		t.Fatalf("rejected requests triggered %d deliveries", delivered)
	}
}

func TestSuperDoneWaitsForAllWorkers(t *testing.T) {
	env, post := newSuperWriteHarness(t)
	for _, tc := range []struct {
		meta string
		done bool
	}{
		{`{"run_state":"working"}`, false},
		{`{"run_state":"open","workers":{"a":{"run_state":"idle"}}}`, false},
		{`{"run_state":"ended","workers":{"a":{"run_state":"idle"},"b":{"run_state":"working"}}}`, false},
		{`{"workers":{"b":{"run_state":"open"}}}`, true},
	} {
		seedSuperStore(t, env.cfg.ThreadsFile, []superThread{{ID: "t001", Done: tc.done, Meta: json.RawMessage(tc.meta)}})
		before, err := os.ReadFile(env.cfg.ThreadsFile)
		if err != nil {
			t.Fatal(err)
		}
		rec := post(donePath("t001"), `{"done":true}`, nil)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "进行中") {
			t.Fatalf("%s: status=%d body=%s", tc.meta, rec.Code, rec.Body.String())
		}
		if after, err := os.ReadFile(env.cfg.ThreadsFile); err != nil || !bytes.Equal(before, after) {
			t.Fatalf("rejected Done changed store: %s", tc.meta)
		}
		if tc.done {
			if resp := decodeAction(t, post(donePath("t001"), `{"done":false}`, nil)); resp.Done {
				t.Fatal("could not reopen during work")
			}
		}
	}
}

func TestSuperDoneIsSilent(t *testing.T) {
	delivered := 0
	env, post := newSuperWriteHarness(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) { delivered++ }
	})
	seedDeliveryBoard(t, env.cfg.ThreadsFile)
	store, err := readSuperStoreUnlocked(env.cfg.ThreadsFile)
	if err != nil {
		t.Fatal(err)
	}
	th := &store.Threads[findSuperThreadIndex(store.Threads, "th-003")]
	th.Working = false
	th.Meta = json.RawMessage(`{"pane_id":"w1:p3","run_state":"idle","workers":{"a":{"run_state":"idle","pane_id":"w1:p4"},"b":{"run_state":"ended"}}}`)
	if err := writeSuperStoreAtomicUnlocked(env.cfg.ThreadsFile, store); err != nil {
		t.Fatal(err)
	}
	orig := rawStoreThreads(t, env.cfg.ThreadsFile)

	resp := decodeAction(t, post(donePath("th-003"), `{"done":true}`, nil))
	if !resp.OK || resp.ThreadID != "th-003" || !resp.Done ||
		resp.Counts != (superCounts{Active: 0, Working: 0, Done: 3, Total: 3, Unread: 0}) {
		t.Fatalf("done response = %+v", resp)
	}
	if string(resp.Thread["done"]) != "true" || string(resp.Thread["working"]) != "false" ||
		string(resp.Thread["updated_at"]) != `"2026-11-27T07:00:00-08:00"` {
		t.Fatalf("response thread done=%s working=%s updated=%s", resp.Thread["done"], resp.Thread["working"], resp.Thread["updated_at"])
	}
	if _, leaked := resp.Thread["meta"]; leaked {
		t.Fatal("done response leaked meta")
	}
	if _, leaked := resp.Thread["done_pane_id"]; leaked {
		t.Fatal("done response leaked the internal cleanup request")
	}
	stored := rawStoreThreads(t, env.cfg.ThreadsFile)
	if string(stored["th-003"]["done"]) != "true" {
		t.Fatalf("stored done=%s", stored["th-003"]["done"])
	}
	if string(stored["th-003"]["done_pane_id"]) != `"w1:p3"` {
		t.Fatalf("done cleanup target = %s", stored["th-003"]["done_pane_id"])
	}
	var targets map[string]string
	if err := json.Unmarshal(stored["th-003"]["done_worker_panes"], &targets); err != nil || !reflect.DeepEqual(targets, map[string]string{"a": "w1:p4"}) {
		t.Fatalf("named cleanup targets = %s", stored["th-003"]["done_worker_panes"])
	}
	if !reflect.DeepEqual(withoutKey(withoutKey(withoutKey(stored["th-003"], "done_worker_panes"), "done_pane_id"), "done"), withoutKey(orig["th-003"], "done")) {
		t.Fatalf("done changed more than the flag and cleanup request:\n got %v\nwant %v", stored["th-003"], orig["th-003"])
	}
	for _, id := range []string{"th-001", "th-012"} {
		if !reflect.DeepEqual(stored[id], orig[id]) {
			t.Fatalf("done write touched %s", id)
		}
	}

	st1, _ := os.Stat(env.cfg.ThreadsFile)
	decodeAction(t, post(donePath("th-003"), `{"done":true}`, nil))
	st2, _ := os.Stat(env.cfg.ThreadsFile)
	if !os.SameFile(st1, st2) || !st1.ModTime().Equal(st2.ModTime()) {
		t.Fatal("setting the same flag rewrote the store")
	}

	resp = decodeAction(t, post(donePath("th-003"), `{"done":false}`, nil))
	if resp.Done || resp.Counts != (superCounts{Active: 1, Working: 0, Done: 2, Total: 3}) || string(resp.Thread["working"]) != "false" {
		t.Fatalf("reopen response = %+v", resp)
	}
	if got := rawStoreThreads(t, env.cfg.ThreadsFile); !reflect.DeepEqual(got, orig) {
		t.Fatal("reopening did not restore the original store")
	}
	if delivered != 0 {
		t.Fatalf("Done changes delivered %d messages", delivered)
	}
}

func TestSuperLegacyStatusMigratesToFlags(t *testing.T) {
	env, post := newSuperWriteHarness(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) {}
	})
	meta := `{"chat_id":"chat_secret","pane_id":"w1:p2","cwd":"/home/alice/super","run_state":"idle","nested":{"n":[1,{"x":null}]}}`
	sampleMsgs := []superMessage{
		{ID: "m-001", Role: "incoming", Sender: "Bob", Text: "在吗", TS: "2026-11-27T08:00:00-08:00"},
		{ID: "m-002", Role: "user", Text: "没送到", TS: "2026-11-27T08:01:00-08:00", Delivered: boolPtr(false), DeliveryError: "Super 一直在忙", RetriedAt: "2026-11-27T08:02:00-08:00"},
		{ID: "m-003", Role: "super", Text: "结论", Reports: []string{"/home/alice/super/threads/th-001.d/report.md"}, TS: "2026-11-27T08:03:00-08:00"},
	}
	for _, id := range []string{"th-1", "th-2", "th-3", "th-4", "th-5"} {
		mp := superThreadMessagesPath(env.cfg.ThreadsFile, id)
		if err := writeSuperMessagesAtomicUnlocked(mp, superMessagesFile{
			Version:  superMessagesVersion,
			ThreadID: id,
			NextSeq:  4,
			Messages: sampleMsgs,
		}); err != nil {
			t.Fatal(err)
		}
	}
	thread := func(id, flags, extra string) string {
		return `{"id":"` + id + `","title":"` + id + `",` + flags + `,"source":"IM私聊","summary":"一句话","draft":"","reports":[],` +
			`"msg_count":3,"total_msg_count":3,"latest_msg_id":"m-003","failed_count":1,` +
			`"created_at":"2026-11-20T09:00:00-08:00","updated_at":"2026-11-27T0` + id[len(id)-1:] + `:00:00-08:00"` + extra + `}`
	}
	raw := `{"version":2,"next_id":6,"threads":[` +
		thread("th-1", `"status":"action"`, `,"pinned":true,"read_msg_id":"m-001","unread_count":1,"first_unread_id":"m-003","meta":`+meta) + "," +
		thread("th-2", `"status":"working"`, `,"read_msg_id":"m-003"`) + "," +
		thread("th-3", `"status":"done"`, `,"pinned":true,"unread_count":2,"first_unread_id":"m-001","meta":{}`) + "," +
		thread("th-4", `"status":"done","working":true,"done":false`, `,"unread_count":2,"first_unread_id":"m-001"`) + "," +
		thread("th-5", `"working":true,"done":true`, `,"read_msg_id":"m-002","unread_count":1,"first_unread_id":"m-003"`) + "]}"
	if err := os.MkdirAll(filepath.Dir(env.cfg.ThreadsFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(env.cfg.ThreadsFile, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	want := map[string][2]bool{
		"th-1": {false, false}, "th-2": {true, false}, "th-3": {false, true}, "th-4": {false, true}, "th-5": {true, true},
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
	if list.Counts != (superCounts{Active: 2, Working: 2, Done: 3, Total: 5, Unread: 4}) {
		t.Fatalf("legacy counts = %+v", list.Counts)
	}
	var order []string
	for _, th := range list.Threads {
		var id string
		_ = json.Unmarshal(th["id"], &id)
		order = append(order, id)
		if _, ok := th["status"]; ok {
			t.Fatalf("%s view still carries a status", id)
		}
		w := want[id]
		if string(th["working"]) != fmt.Sprint(w[0]) || string(th["done"]) != fmt.Sprint(w[1]) {
			t.Fatalf("%s view working=%s done=%s, want %v", id, th["working"], th["done"], w)
		}
	}
	if !reflect.DeepEqual(order, []string{"th-2", "th-1", "th-5", "th-4", "th-3"}) {
		t.Fatalf("legacy order = %v", order)
	}
	if after, _ := os.ReadFile(env.cfg.ThreadsFile); string(after) != raw {
		t.Fatal("reading a legacy store rewrote it")
	}

	before := rawStoreThreads(t, env.cfg.ThreadsFile)
	decodePin(t, post(pinPath("th-2"), `{"pinned":true}`, nil))
	after := rawStoreThreads(t, env.cfg.ThreadsFile)
	for id, w := range want {
		got := after[id]
		if _, ok := got["status"]; ok {
			t.Fatalf("%s kept its status after a server write", id)
		}
		if string(got["working"]) != fmt.Sprint(w[0]) || string(got["done"]) != fmt.Sprint(w[1]) {
			t.Fatalf("%s stored working=%s done=%s, want %v", id, got["working"], got["done"], w)
		}
		rest := func(m map[string]json.RawMessage) any {
			out := map[string]any{}
			for k, v := range m {
				if k == "status" || k == "working" || k == "done" || (id == "th-2" && k == "pinned") {
					continue
				}
				var val any
				if err := json.Unmarshal(v, &val); err != nil {
					t.Fatal(err)
				}
				out[k] = val
			}
			return out
		}
		if !reflect.DeepEqual(rest(got), rest(before[id])) {
			t.Fatalf("%s lost data in the migration:\n got %v\nwant %v", id, rest(got), rest(before[id]))
		}
	}
	if string(after["th-2"]["pinned"]) != "true" {
		t.Fatal("the pin itself was not written")
	}
}

func TestSuperRetryRedeliversFailedMessages(t *testing.T) {
	var mu sync.Mutex
	var deliveries []string
	env, post := newSuperWriteHarness(t, func(cfg *Config) {
		cfg.Deliver = func(tid, mid string) {
			mu.Lock()
			deliveries = append(deliveries, tid+"/"+mid)
			mu.Unlock()
		}
	})
	seedDeliveryBoard(t, env.cfg.ThreadsFile)

	rec := httptest.NewRecorder()
	serveSuperThreads(rec, httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath, nil), env.cfg)
	var sumList struct {
		Threads []superThreadSummaryView `json:"threads"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sumList); err != nil {
		t.Fatal(err)
	}
	var sumTh001 *superThreadSummaryView
	for i := range sumList.Threads {
		if sumList.Threads[i].ID == "th-001" {
			sumTh001 = &sumList.Threads[i]
			break
		}
	}
	if sumTh001 == nil || sumTh001.FailedCount != 2 || sumTh001.PendingCount != 1 {
		t.Fatalf("summary delivery counts = %+v", sumList.Threads)
	}

	detailRec := httptest.NewRecorder()
	serveSuperThreadDetail(detailRec, httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath+"/th-001", nil), env.cfg, "th-001")
	var detail struct {
		Thread superThreadView `json:"thread"`
	}
	if err := json.Unmarshal(detailRec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	var shown []string
	for _, m := range detail.Thread.Messages {
		shown = append(shown, m.ID+"="+m.DeliveryError)
	}
	want := []string{"m-001=", "m-002=Super 一直在忙，等了 5 分钟没投出去", "m-003=" + superStaleDeliveryError, "m-004=", "m-005="}
	if !reflect.DeepEqual(shown, want) {
		t.Fatalf("delivery errors shown = %v, want %v", shown, want)
	}
	if msgRaw, _ := os.ReadFile(superThreadMessagesPath(env.cfg.ThreadsFile, "th-001")); strings.Contains(string(msgRaw), superStaleDeliveryError) {
		t.Fatal("the stale reason was written into messages.json; it is a view only")
	}
	if storeRaw, _ := os.ReadFile(env.cfg.ThreadsFile); strings.Contains(string(storeRaw), superStaleDeliveryError) {
		t.Fatal("the stale reason was written into threads.json; it is a view only")
	}

	orig := rawStoreThreads(t, env.cfg.ThreadsFile)
	resp := decodeAction(t, post(retryPath("th-001"), `{"message_id":"m-002"}`, nil))
	if !resp.Retried || resp.Message.ID != "m-002" || resp.Message.DeliveryError != "" || resp.Message.RetriedAt == "" {
		t.Fatalf("retry response = %+v", resp)
	}
	if _, leaked := resp.Thread["meta"]; leaked {
		t.Fatal("retry response leaked meta")
	}
	if string(resp.Thread["working"]) != "true" || string(resp.Thread["done"]) != "false" ||
		string(resp.Thread["updated_at"]) != `"2026-11-27T08:00:00-08:00"` || string(resp.Thread["read_msg_id"]) != `"m-005"` {
		t.Fatalf("retry flags/time/read mark: working=%s done=%s %s %s", resp.Thread["working"], resp.Thread["done"], resp.Thread["updated_at"], resp.Thread["read_msg_id"])
	}
	if resp.Counts != (superCounts{Active: 2, Working: 2, Done: 1, Total: 3}) {
		t.Fatalf("retry counts = %+v", resp.Counts)
	}
	storedMsgs := readSuperThreadMessagesForTest(t, env.cfg.ThreadsFile, "th-001")
	m := storedMsgs[1]
	if m.DeliveryError != "" || m.RetriedAt == "" || m.Delivered == nil || *m.Delivered {
		t.Fatalf("stored message after retry = %+v", m)
	}
	stored, err := readSuperStoreUnlocked(env.cfg.ThreadsFile)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Threads[0].FailedCount != 0 || stored.Threads[0].PendingCount != 3 {
		t.Fatalf("v2 index counts after retry = failed:%d pending:%d", stored.Threads[0].FailedCount, stored.Threads[0].PendingCount)
	}
	if !reflect.DeepEqual(withoutKey(rawStoreThreads(t, env.cfg.ThreadsFile)["th-003"], ""), withoutKey(orig["th-003"], "")) {
		t.Fatal("retry touched another thread")
	}
	if rec := post(retryPath("th-001"), `{"message_id":"m-002"}`, nil); rec.Code != http.StatusConflict {
		t.Fatalf("second retry status=%d, want 409", rec.Code)
	}
	if resp := decodeAction(t, post(retryPath("th-001"), `{"message_id":"m-003"}`, nil)); !resp.Retried {
		t.Fatalf("stale retry = %+v", resp)
	}
	st1, _ := os.Stat(env.cfg.ThreadsFile)
	if resp := decodeAction(t, post(retryPath("th-001"), `{"message_id":"m-001"}`, nil)); resp.Retried {
		t.Fatalf("delivered retry = %+v", resp)
	}
	st2, _ := os.Stat(env.cfg.ThreadsFile)
	if !st1.ModTime().Equal(st2.ModTime()) {
		t.Fatal("retrying a delivered message rewrote the store")
	}
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(deliveries) == 2
	})
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(deliveries, []string{"th-001/m-002", "th-001/m-003"}) {
		t.Fatalf("deliveries = %v", deliveries)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSuperDeliveryFieldsSurviveServerWrites(t *testing.T) {
	env, post := newSuperWriteHarness(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) {}
	})
	seedDeliveryBoard(t, env.cfg.ThreadsFile)
	if err := withSuperStoreLock(env.cfg.ThreadsFile, true, func() error {
		store, err := readSuperStoreUnlocked(env.cfg.ThreadsFile)
		if err != nil {
			return err
		}
		mp := superThreadMessagesPath(env.cfg.ThreadsFile, "th-001")
		var allMsgs []superMessage
		if err := withSuperMessagesLock(mp, true, func() error {
			doc, err := readSuperMessagesUnlocked(mp)
			if err != nil {
				return err
			}
			doc.Messages[1].RetriedAt = "2026-11-28T00:40:00-08:00"
			allMsgs = doc.Messages
			return writeSuperMessagesAtomicUnlocked(mp, doc)
		}); err != nil {
			return err
		}
		refreshSuperThreadIndex(&store.Threads[0], allMsgs)
		return writeSuperStoreAtomicUnlocked(env.cfg.ThreadsFile, store)
	}); err != nil {
		t.Fatal(err)
	}
	for _, w := range []struct{ path, body string }{
		{donePath("th-001"), `{"done":false}`},
		{donePath("th-001"), `{"done":true}`},
		{testThreadsAPIPath + "/th-001/reply", `{"text":"再说一句"}`},
		{pinPath("th-001"), `{"pinned":true}`},
		{testThreadsAPIPath + "/th-001/read", `{"message_id":"m-006"}`},
		{testThreadsAPIPath, `{"text":"新的一条"}`},
	} {
		if rec := post(w.path, w.body, nil); rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
			t.Fatalf("%s status=%d body=%s", w.path, rec.Code, rec.Body.String())
		}
	}
	msgs := readSuperThreadMessagesForTest(t, env.cfg.ThreadsFile, "th-001")
	m := msgs[1]
	if m.DeliveryError != "Super 一直在忙，等了 5 分钟没投出去" || m.RetriedAt != "2026-11-28T00:40:00-08:00" {
		t.Fatalf("server writes dropped the delivery fields: %+v", m)
	}
}

func TestSuperDoneInterleavesWithPanelCLI(t *testing.T) {
	panelBin := superPanelCLI(t)
	env, post := newSuperWriteHarness(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) {}
	})
	runPanel := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("python3", append([]string{panelBin}, args...)...)
		cmd.Env = append(os.Environ(), "SUPER_THREADS_FILE="+env.cfg.ThreadsFile, "SUPER_HOME="+env.superHome, "SUPER_THREADS_DIR=")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("panel %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	stored := func() map[string]json.RawMessage { return rawStoreThreads(t, env.cfg.ThreadsFile)["t001"] }

	runPanel("new", "排查发布单", "--meta", "chat_id=chat_cli", "--meta", "run_state=ended")
	if out := runPanel("working", "t001", "on"); !strings.HasPrefix(out, "t001 [进行中] ") {
		t.Fatalf("panel working on = %q", out)
	}
	if rec := post(donePath("t001"), `{"done":true}`, nil); rec.Code != http.StatusConflict {
		t.Fatalf("working thread: status=%d", rec.Code)
	}

	if out := runPanel("note", "t001", "Super 的整条回复", "--hand-back"); out != "t001 已追加 m-001\n" {
		t.Fatalf("panel note receipt = %q", out)
	}
	decodeAction(t, post(donePath("t001"), `{"done":true}`, nil))
	th := stored()
	t001Msgs := readSuperThreadMessagesForTest(t, env.cfg.ThreadsFile, "t001")
	if string(th["done"]) != "true" || string(th["working"]) != "false" || !strings.Contains(string(th["meta"]), "chat_cli") ||
		len(t001Msgs) != 1 || t001Msgs[0].Text != "Super 的整条回复" {
		t.Fatalf("after CLI note: done=%s working=%s meta=%s msgs=%+v", th["done"], th["working"], th["meta"], t001Msgs)
	}
	runPanel("update", "t001", "--summary", "在查")
	if th := stored(); string(th["done"]) != "true" {
		t.Fatalf("after CLI update: done=%s, want true", th["done"])
	}
	runPanel("working", "t001", "on")
	if th := stored(); string(th["done"]) != "false" || string(th["working"]) != "true" {
		t.Fatalf("after CLI working on: done=%s working=%s, want false/true", th["done"], th["working"])
	}
	ls := runPanel("ls")
	if !strings.Contains(ls, "t001  [进行中]  (本地)  排查发布单") || strings.Contains(ls, "Done") {
		t.Fatalf("panel ls = %q", ls)
	}
	var show map[string]any
	if err := json.Unmarshal([]byte(runPanel("show", "t001", "--json")), &show); err != nil {
		t.Fatal(err)
	}
	if _, seen := show["done"]; seen || show["working"] != true {
		t.Fatalf("panel show --json = %v", show)
	}
	if _, has := stored()["status"]; has {
		t.Fatal("a CLI write brought back status")
	}

	if rec := post(testThreadsAPIPath+"/t001/reply", `{"text":"再看看"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("reply status=%d", rec.Code)
	}
	if th := stored(); string(th["done"]) != "false" || string(th["working"]) != "true" {
		t.Fatalf("after the user's reply: done=%s working=%s", th["done"], th["working"])
	}
	runPanel("update", "t001", "--meta", "run_state=working")
	runPanel("note", "t001", "派给执行窗了", "--hand-back")
	if th := stored(); string(th["working"]) != "true" {
		t.Fatalf("hand-back with a running pane cleared working: %s", th["working"])
	}
	runPanel("update", "t001", "--meta", "pane_id=w1:p1")
	runPanel("update", "t001", "--meta", "run_state=idle")
	runPanel("working", "t001", "off")
	runPanel("done", "t001")
	if th := stored(); string(th["done"]) != "true" || string(th["done_pane_id"]) != `"w1:p1"` || string(th["working"]) != "false" {
		t.Fatalf("CLI Done changed working or lost its cleanup target: %v", th)
	}
	decodeAction(t, post(donePath("t001"), `{"done":false}`, nil))
	if th := stored(); string(th["done"]) != "false" || th["done_pane_id"] != nil {
		t.Fatalf("web reopen did not cancel CLI cleanup: %v", th)
	}
	decodeAction(t, post(donePath("t001"), `{"done":true}`, nil))
	runPanel("reopen", "t001")
	if th := stored(); string(th["done"]) != "false" || th["done_pane_id"] != nil {
		t.Fatalf("CLI reopen did not cancel web cleanup: %v", th)
	}
}

func TestSuperDeliverBackstopRecordsFailures(t *testing.T) {
	prevTimeout, prevGrace := superDeliverTimeout, superDeliverGrace
	superDeliverTimeout, superDeliverGrace = 700*time.Millisecond, 400*time.Millisecond
	t.Cleanup(func() { superDeliverTimeout, superDeliverGrace = prevTimeout, prevGrace })

	cases := []struct {
		name, script, want string
	}{
		{"crash without a reason", "#!/bin/sh\necho boom >&2\nexit 3\n", "投递没完成（exit status 3）"},
		{"own reason kept", "#!/bin/sh\npython3 - \"$SUPER_HOME\" \"$1\" \"$2\" <<'PY'\nimport json, os, sys\nhome, tid, mid = sys.argv[1], sys.argv[2], sys.argv[3]\np = os.path.join(home, 'threads', f'{tid}.d', 'messages.json')\nd = json.load(open(p))\nfor m in d['messages']:\n    if m['id'] == mid:\n        m['delivery_error'] = 'Super 停在审批或提问框上'\njson.dump(d, open(p + '.tmp', 'w'))\nos.replace(p + '.tmp', p)\nPY\nexit 1\n", "Super 停在审批或提问框上"},
		{"overrun, stops on SIGTERM", "#!/bin/sh\nsleep 30 >/dev/null 2>&1 &\npid=$!\ntrap 'kill $pid; exit 1' TERM\nwait $pid\n", "投递超时，700ms 都没投出去"},
		{"overrun, ignores SIGTERM", "#!/bin/sh\ntrap '' TERM\nexec sleep 30\n", "投递超时，700ms 都没投出去"},
		{"delivered fine", "#!/bin/sh\nexit 0\n", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newSuperTestEnv(t)
			seedDeliveryBoard(t, env.cfg.ThreadsFile)
			bin := filepath.Join(t.TempDir(), "fake-deliver")
			if err := os.WriteFile(bin, []byte(tc.script), 0o755); err != nil {
				t.Fatal(err)
			}
			var log bytes.Buffer
			var logMu sync.Mutex
			cfg := env.cfg
			cfg.DeliverBin = bin
			cfg.LogWriter = writerFunc(func(p []byte) (int, error) {
				logMu.Lock()
				defer logMu.Unlock()
				return log.Write(p)
			})
			start := time.Now()
			launchSuperDeliver(cfg, "th-001", "m-004")
			reason := func() string {
				doc, err := readSuperMessagesUnlocked(superThreadMessagesPath(cfg.ThreadsFile, "th-001"))
				if err != nil || len(doc.Messages) < 4 {
					return ""
				}
				return doc.Messages[3].DeliveryError
			}
			if tc.want == "" {
				time.Sleep(300 * time.Millisecond)
				if got := reason(); got != "" {
					t.Fatalf("a clean exit recorded %q", got)
				}
				return
			}
			waitFor(t, func() bool { return reason() != "" })
			if got := reason(); got != tc.want {
				t.Fatalf("recorded %q, want %q", got, tc.want)
			}
			if took := time.Since(start); took > 5*time.Second {
				t.Fatalf("backstop took %v", took)
			}
			waitFor(t, func() bool {
				logMu.Lock()
				defer logMu.Unlock()
				return strings.Contains(log.String(), "super panel-deliver th-001/m-004")
			})
		})
	}
}

type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestMarkSuperDeliveryErrorOnlyFillsAGap(t *testing.T) {
	env := newSuperTestEnv(t)
	seedDeliveryBoard(t, env.cfg.ThreadsFile)
	msgPath := superThreadMessagesPath(env.cfg.ThreadsFile, "th-001")
	for _, mid := range []string{"m-001", "m-002", "m-005", "m-404"} {
		beforeStore, _ := os.ReadFile(env.cfg.ThreadsFile)
		beforeMsgs, _ := os.ReadFile(msgPath)
		if err := markSuperDeliveryError(env.cfg.ThreadsFile, "th-001", mid, "backstop"); err != nil {
			t.Fatal(err)
		}
		if afterStore, _ := os.ReadFile(env.cfg.ThreadsFile); !bytes.Equal(beforeStore, afterStore) {
			t.Fatalf("backstop on %s changed threads.json", mid)
		}
		if afterMsgs, _ := os.ReadFile(msgPath); !bytes.Equal(beforeMsgs, afterMsgs) {
			t.Fatalf("backstop on %s changed messages.json", mid)
		}
	}
	if err := markSuperDeliveryError(env.cfg.ThreadsFile, "th-001", "m-004", "backstop"); err != nil {
		t.Fatal(err)
	}
	msgs := readSuperThreadMessagesForTest(t, env.cfg.ThreadsFile, "th-001")
	if got := msgs[3].DeliveryError; got != "backstop" {
		t.Fatalf("m-004 = %q", got)
	}
	if fmt.Sprint(msgs[1].DeliveryError) != "Super 一直在忙，等了 5 分钟没投出去" {
		t.Fatal("backstop overwrote panel-deliver's own reason")
	}
	store, err := readSuperStoreUnlocked(env.cfg.ThreadsFile)
	if err != nil {
		t.Fatal(err)
	}
	if store.Threads[0].FailedCount != 2 || store.Threads[0].PendingCount != 1 {
		t.Fatalf("index stats after backstop = failed:%d pending:%d", store.Threads[0].FailedCount, store.Threads[0].PendingCount)
	}
}

func TestSuperMutationsReturnSummaryOnlyAndGzipLargeResponses(t *testing.T) {
	env, post := newSuperWriteHarness(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) {}
	})

	now := time.Now()
	msgs := make([]superMessage, 0, 100)
	for i := 1; i <= 98; i++ {
		role := "super"
		if i%2 == 1 {
			role = "user"
		}
		msgs = append(msgs, superMessage{
			ID:   fmt.Sprintf("m-%03d", i),
			Role: role,
			Text: fmt.Sprintf("HISTORICAL_MARKER_%03d %s", i, strings.Repeat("历史消息正文", 20)),
			TS:   fmt.Sprintf("2026-12-04T01:%02d:%02dZ", i/60, i%60),
		})
	}
	msgs = append(msgs,
		superMessage{
			ID:            "m-099",
			Role:          "user",
			Text:          "RETRY_TARGET_TEXT " + strings.Repeat("需要重试的长消息内容", 40),
			TS:            now.Add(-time.Minute).Format(time.RFC3339),
			Delivered:     boolPtr(false),
			DeliveryError: "Super 一直在忙",
		},
		superMessage{
			ID:   "m-100",
			Role: "super",
			Text: "LATEST_SUPER_MSG " + strings.Repeat("总结说明内容", 40),
			TS:   now.Format(time.RFC3339),
		},
	)
	seedSuperStoreV2(t, env.cfg.ThreadsFile, []superSeedThread{{
		Thread: superThread{
			ID:        "t100",
			Title:     "百条消息线程",
			Summary:   strings.Repeat("线程摘要内容用于触发大响应压缩", 25),
			ReadMsgID: "m-098",
			CreatedAt: "2026-12-04T01:00:00Z",
			UpdatedAt: now.Format(time.RFC3339),
		},
		Messages: msgs,
	}})

	gzHeaders := map[string]string{"Accept-Encoding": "gzip"}

	// 1. POST /read returns summary-only thread (no full messages array) and gzips large response.
	readRec := post(readPath("t100"), readBody("m-100"), gzHeaders)
	if readRec.Code != http.StatusOK || readRec.Header().Get("Content-Encoding") != "gzip" || readRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("POST /read status=%d enc=%q cc=%q", readRec.Code, readRec.Header().Get("Content-Encoding"), readRec.Header().Get("Cache-Control"))
	}
	readRaw := readMaybeGzipBody(t, readRec)
	if strings.Contains(string(readRaw), `"messages"`) || strings.Contains(string(readRaw), "HISTORICAL_MARKER_001") {
		t.Fatalf("POST /read must not return full messages history: %s", readRaw)
	}
	var readPayload struct {
		OK        bool                   `json:"ok"`
		ReadMsgID string                 `json:"read_msg_id"`
		Thread    superThreadSummaryView `json:"thread"`
	}
	if err := json.Unmarshal(readRaw, &readPayload); err != nil {
		t.Fatal(err)
	}
	if !readPayload.OK || readPayload.ReadMsgID != "m-100" || readPayload.Thread.MsgCount != 100 || readPayload.Thread.UnreadCount != 0 {
		t.Fatalf("unexpected /read payload: %+v", readPayload)
	}

	// 2. POST /reply returns summary + single message + msg_total (no full messages array) and gzips.
	replyText := "NEW_REPLY_BODY " + strings.Repeat("较长的用户回复文本", 40)
	replyBody, _ := json.Marshal(map[string]any{"text": replyText})
	replyRec := post(testThreadsAPIPath+"/t100/reply", string(replyBody), gzHeaders)
	if replyRec.Code != http.StatusOK || replyRec.Header().Get("Content-Encoding") != "gzip" || replyRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("POST /reply status=%d enc=%q cc=%q", replyRec.Code, replyRec.Header().Get("Content-Encoding"), replyRec.Header().Get("Cache-Control"))
	}
	replyRaw := readMaybeGzipBody(t, replyRec)
	if strings.Contains(string(replyRaw), `"messages"`) || strings.Contains(string(replyRaw), "HISTORICAL_MARKER_001") {
		t.Fatalf("POST /reply must not return full messages history: %s", replyRaw)
	}
	var replyPayload struct {
		OK       bool                   `json:"ok"`
		Message  superMessage           `json:"message"`
		MsgTotal int                    `json:"msg_total"`
		Thread   superThreadSummaryView `json:"thread"`
	}
	if err := json.Unmarshal(replyRaw, &replyPayload); err != nil {
		t.Fatal(err)
	}
	if !replyPayload.OK || replyPayload.Message.ID != "m-101" || replyPayload.Message.Text != replyText ||
		replyPayload.MsgTotal != 101 || replyPayload.Thread.MsgCount != 101 {
		t.Fatalf("unexpected /reply payload: %+v", replyPayload)
	}

	// 3. POST /retry returns summary + single message + msg_total (no full messages array) and gzips.
	retryRec := post(retryPath("t100"), `{"message_id":"m-099"}`, gzHeaders)
	if retryRec.Code != http.StatusOK || retryRec.Header().Get("Content-Encoding") != "gzip" || retryRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("POST /retry status=%d enc=%q cc=%q", retryRec.Code, retryRec.Header().Get("Content-Encoding"), retryRec.Header().Get("Cache-Control"))
	}
	retryRaw := readMaybeGzipBody(t, retryRec)
	if strings.Contains(string(retryRaw), `"messages"`) || strings.Contains(string(retryRaw), "HISTORICAL_MARKER_001") {
		t.Fatalf("POST /retry must not return full messages history: %s", retryRaw)
	}
	var retryPayload struct {
		OK       bool                   `json:"ok"`
		Retried  bool                   `json:"retried"`
		Message  superMessage           `json:"message"`
		MsgTotal int                    `json:"msg_total"`
		Thread   superThreadSummaryView `json:"thread"`
	}
	if err := json.Unmarshal(retryRaw, &retryPayload); err != nil {
		t.Fatal(err)
	}
	if !retryPayload.OK || !retryPayload.Retried || retryPayload.Message.ID != "m-099" ||
		retryPayload.MsgTotal != 101 || retryPayload.Thread.MsgCount != 101 {
		t.Fatalf("unexpected /retry payload: %+v", retryPayload)
	}
}

func TestNamedWorkerRuntime(t *testing.T) {
	rt := superRuntimeFromMeta(json.RawMessage(`{"kind":"codex","run_state":"ended","workers":{
		"audio":{"kind":"claude","level":"fast","run_state":"working","session_id":"private","pane_id":"private","cwd":"private"},
		"../bad":{"kind":"private","run_state":"idle"}}}`))
	if rt == nil || !rt.Active || len(rt.Workers) != 2 || rt.Workers[0].Name != "default" || rt.Workers[1].Name != "audio" || rt.Workers[1].Level != "fast" {
		t.Fatalf("unexpected runtime %+v", rt)
	}
	data, err := json.Marshal(rt)
	if err != nil || bytes.Contains(data, []byte("private")) {
		t.Fatalf("runtime leaked private fields %s %v", data, err)
	}
}

func TestWorkerProgressOnlyOnRunningAGY(t *testing.T) {
	rt := superRuntimeFromMeta(json.RawMessage(`{"kind":"agy","run_state":"working","agy_progress":"等待导出"}`))
	if len(rt.Workers) != 1 || rt.Workers[0].Progress != "等待导出" {
		t.Fatal(rt)
	}
	rt = superRuntimeFromMeta(json.RawMessage(`{"kind":"agy","run_state":"idle","agy_progress":"已过期","workers":{"build":{"kind":"agy","run_state":"working","agy_progress":"等待校验"},"test":{"kind":"codex","run_state":"working","agy_progress":"旧进度"}}}`))
	if len(rt.Workers) != 3 || rt.Workers[0].Progress != "" || rt.Workers[1].Progress != "等待校验" || rt.Workers[2].Progress != "" {
		t.Fatal(rt)
	}
}

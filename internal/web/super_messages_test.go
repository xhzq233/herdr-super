package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSuperThreadMessagesPathResolution(t *testing.T) {
	cases := []struct {
		threadsFile string
		threadID    string
		want        string
	}{
		{
			threadsFile: "/srv/super/state/threads.json",
			threadID:    "t007",
			want:        "/srv/super/threads/t007.d/messages.json",
		},
		{
			threadsFile: "/srv/super/state//threads.json",
			threadID:    "t042",
			want:        "/srv/super/threads/t042.d/messages.json",
		},
		{
			threadsFile: "/tmp/custom-board/threads.json",
			threadID:    "t001",
			want:        "/tmp/custom-board/threads/t001.d/messages.json",
		},
	}
	for _, tc := range cases {
		got := superThreadMessagesPath(tc.threadsFile, tc.threadID)
		if got != tc.want {
			t.Errorf("superThreadMessagesPath(%q, %q) = %q, want %q", tc.threadsFile, tc.threadID, got, tc.want)
		}
	}
}

func TestSuperSplitStorageVisibleRoleFiltering(t *testing.T) {
	env, post := newSuperWriteHarness(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) {}
	})

	seedSuperStoreV2(t, env.cfg.ThreadsFile, []superSeedThread{
		{
			Thread: superThread{
				ID:        "t001",
				Title:     "四角色混合会话",
				Source:    "IM",
				Summary:   "默认摘要",
				CreatedAt: "2026-12-04T09:00:00Z",
				UpdatedAt: "2026-12-04T09:10:00Z",
				Meta:      json.RawMessage(`{"chat_id":"chat_secret_1","cwd":"/home/alice/app"}`),
			},
			Messages: []superMessage{
				{ID: "m-001", Role: "incoming", Sender: "Bob", Text: "请帮我查一下接口", TS: "2026-12-04T09:00:00Z"},
				{
					ID:   "m-002",
					Role: "super_to_thread",
					Text: "内部派单：排查接口延迟",
					TS:   "2026-12-04T09:01:00Z",
					Meta: json.RawMessage(`{"action":"run","kind":"agy","level":"deep","model":"gemini-2.5-pro","effort":"high"}`),
				},
				{
					ID:   "m-003",
					Role: "thread_to_super",
					Text: "内部回报：定位到慢查询",
					TS:   "2026-12-04T09:03:00Z",
					Meta: json.RawMessage(`{"source":"agy","status":"auto","model":"gemini-2.5-pro","duration_seconds":9.5,"usage":{"total_tokens":3200}}`),
				},
				{ID: "m-004", Role: "user", Text: "辛苦看下索引", TS: "2026-12-04T09:04:00Z", Delivered: boolPtr(true)},
				{ID: "m-005", Role: "super", Text: "已查明是缺少联合索引", TS: "2026-12-04T09:05:00Z"},
				{
					ID:    "m-006",
					Role:  "super_to_thread",
					Text:  "内部二次派单：补索引并压测",
					Draft: "内部草稿不应影响 has_draft",
					TS:    "2026-12-04T09:06:00Z",
				},
				{
					ID:    "m-007",
					Role:  "thread_to_super",
					Text:  "内部二次回报：压测通过",
					Draft: "内部草稿不应影响 has_draft",
					TS:    "2026-12-04T09:07:00Z",
				},
			},
		},
		{
			Thread: superThread{
				ID:        "t002",
				Title:     "纯内部协调会话",
				Source:    "本地",
				Summary:   "纯内部摘要",
				CreatedAt: "2026-12-04T08:00:00Z",
				UpdatedAt: "2026-12-04T08:05:00Z",
			},
			Messages: []superMessage{
				{ID: "m-001", Role: "super_to_thread", Text: "只给 worker 的内部任务", TS: "2026-12-04T08:01:00Z"},
				{ID: "m-002", Role: "thread_to_super", Text: "worker 内部回复", Draft: "内部草稿", TS: "2026-12-04T08:02:00Z"},
			},
		},
	})

	// 1. threads.json must be v2 and must never embed messages.
	rawStore, err := os.ReadFile(env.cfg.ThreadsFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawStore), `"messages"`) || strings.Contains(string(rawStore), "内部派单") || strings.Contains(string(rawStore), "内部回报") {
		t.Fatalf("threads.json leaked messages or internal content: %s", rawStore)
	}

	// 2. GET /api/threads (summary mode) must reflect visible-only stats.
	req := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath, nil)
	req.AddCookie(env.cookie)
	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/threads status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "内部派单") || strings.Contains(rec.Body.String(), "内部二次回报") {
		t.Fatalf("summary leaked internal message text: %s", rec.Body.String())
	}
	var listResp struct {
		Threads []superThreadSummaryView `json:"threads"`
		Counts  superCounts              `json:"counts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if listResp.Counts != (superCounts{Active: 2, Working: 0, Done: 0, Total: 2, Unread: 1}) {
		t.Fatalf("counts = %+v, want Unread=1 (t002 has only internal messages)", listResp.Counts)
	}
	t001Sum := listResp.Threads[0]
	if t001Sum.ID != "t001" || t001Sum.MsgCount != 3 || t001Sum.TotalMsgCount != 7 ||
		t001Sum.UnreadCount != 2 || t001Sum.FirstUnreadID != "m-001" || t001Sum.LatestMsgID != "m-005" ||
		t001Sum.HasDraft || t001Sum.Preview == nil || t001Sum.Preview.Text != "已查明是缺少联合索引" {
		t.Fatalf("t001 summary = %+v", t001Sum)
	}
	t002Sum := listResp.Threads[1]
	if t002Sum.ID != "t002" || t002Sum.MsgCount != 0 || t002Sum.TotalMsgCount != 2 ||
		t002Sum.UnreadCount != 0 || t002Sum.LatestMsgID != "" || t002Sum.HasDraft ||
		t002Sum.Preview == nil || t002Sum.Preview.Text != "纯内部摘要" {
		t.Fatalf("t002 summary = %+v", t002Sum)
	}

	// 3. GET /api/counts must match visible-only unread counts.
	cReq := httptest.NewRequest(http.MethodGet, testOrigin+testCountsAPIPath, nil)
	cReq.AddCookie(env.cookie)
	cRec := httptest.NewRecorder()
	env.srv.ServeHTTP(cRec, cReq)
	var countsResp struct {
		Counts superCounts `json:"counts"`
	}
	if err := json.Unmarshal(cRec.Body.Bytes(), &countsResp); err != nil {
		t.Fatal(err)
	}
	if countsResp.Counts != listResp.Counts {
		t.Fatalf("/api/counts = %+v, want %+v", countsResp.Counts, listResp.Counts)
	}

	// 4. GET /api/threads/t001 must filter strictly to visible roles and return total_msg_count.
	dReq := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath+"/t001", nil)
	dReq.AddCookie(env.cookie)
	dRec := httptest.NewRecorder()
	env.srv.ServeHTTP(dRec, dReq)
	if dRec.Code != http.StatusOK {
		t.Fatalf("detail status=%d body=%s", dRec.Code, dRec.Body.String())
	}
	if strings.Contains(dRec.Body.String(), "super_to_thread") || strings.Contains(dRec.Body.String(), "thread_to_super") ||
		strings.Contains(dRec.Body.String(), "内部派单") || strings.Contains(dRec.Body.String(), "内部回报") {
		t.Fatalf("detail leaked internal messages: %s", dRec.Body.String())
	}
	var detail struct {
		Thread        superThreadView `json:"thread"`
		MsgTotal      int             `json:"msg_total"`
		TotalMsgCount int             `json:"total_msg_count"`
		UnreadCount   int             `json:"unread_count"`
		FirstUnreadID string          `json:"first_unread_id"`
		LatestMsgID   string          `json:"latest_msg_id"`
	}
	if err := json.Unmarshal(dRec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	var gotIDs []string
	for _, m := range detail.Thread.Messages {
		gotIDs = append(gotIDs, m.ID+":"+m.Role)
	}
	wantIDs := []string{"m-001:incoming", "m-004:user", "m-005:super"}
	if !reflect.DeepEqual(gotIDs, wantIDs) || detail.MsgTotal != 3 || detail.TotalMsgCount != 7 ||
		detail.UnreadCount != 2 || detail.FirstUnreadID != "m-001" || detail.LatestMsgID != "m-005" {
		t.Fatalf("detail = %+v (ids=%v)", detail, gotIDs)
	}

	// 5. Internal message IDs must be rejected by ?before=, /read, and /retry.
	for _, internalID := range []string{"m-002", "m-003", "m-006", "m-007"} {
		bReq := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath+"/t001?before="+internalID, nil)
		bReq.AddCookie(env.cookie)
		bRec := httptest.NewRecorder()
		env.srv.ServeHTTP(bRec, bReq)
		if bRec.Code != http.StatusBadRequest {
			t.Fatalf("before=%s status=%d, want 400", internalID, bRec.Code)
		}
		if rRec := post(readPath("t001"), readBody(internalID), nil); rRec.Code != http.StatusBadRequest {
			t.Fatalf("read %s status=%d, want 400", internalID, rRec.Code)
		}
		if rtRec := post(retryPath("t001"), `{"message_id":"`+internalID+`"}`, nil); rtRec.Code != http.StatusBadRequest {
			t.Fatalf("retry %s status=%d, want 400", internalID, rtRec.Code)
		}
	}

	// 6. GET /api/threads?full=1 also strips internal roles.
	fReq := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath+"?full=1", nil)
	fReq.AddCookie(env.cookie)
	fRec := httptest.NewRecorder()
	env.srv.ServeHTTP(fRec, fReq)
	if fRec.Code != http.StatusOK {
		t.Fatalf("full=1 status=%d", fRec.Code)
	}
	if strings.Contains(fRec.Body.String(), "super_to_thread") || strings.Contains(fRec.Body.String(), "thread_to_super") {
		t.Fatalf("full=1 leaked internal roles: %s", fRec.Body.String())
	}

	// 7. POST /reply allocates m-008 (strictly past internal m-007), returns summary-only thread (no messages array), hides internal roles, and keeps them on disk.
	replyRec := post(testThreadsAPIPath+"/t001/reply", `{"text":"好的，上线吧"}`, nil)
	if replyRec.Code != http.StatusOK {
		t.Fatalf("reply status=%d body=%s", replyRec.Code, replyRec.Body.String())
	}
	if strings.Contains(replyRec.Body.String(), "super_to_thread") || strings.Contains(replyRec.Body.String(), "thread_to_super") {
		t.Fatalf("reply response leaked internal roles: %s", replyRec.Body.String())
	}
	if strings.Contains(replyRec.Body.String(), `"messages"`) {
		t.Fatalf("reply response must omit full messages array: %s", replyRec.Body.String())
	}
	var replyResp struct {
		Message  superMessage `json:"message"`
		MsgTotal int          `json:"msg_total"`
		Thread   struct {
			superThreadSummaryView
			Messages []superMessage `json:"messages"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(replyRec.Body.Bytes(), &replyResp); err != nil {
		t.Fatal(err)
	}
	if replyResp.Message.ID != "m-008" || replyResp.Thread.MsgCount != 4 || replyResp.MsgTotal != 4 || len(replyResp.Thread.Messages) != 0 {
		t.Fatalf("reply msg=%+v msg_count=%d msg_total=%d msgs_len=%d", replyResp.Message, replyResp.Thread.MsgCount, replyResp.MsgTotal, len(replyResp.Thread.Messages))
	}
	diskMsgs := readSuperThreadMessagesForTest(t, env.cfg.ThreadsFile, "t001")
	if len(diskMsgs) != 8 || diskMsgs[7].ID != "m-008" || diskMsgs[1].Role != "super_to_thread" || diskMsgs[2].Role != "thread_to_super" {
		t.Fatalf("disk messages after reply = %+v", diskMsgs)
	}
}

func TestSuperSummaryAndCountsDoNotReadMessagesJSON(t *testing.T) {
	env := newSuperTestEnv(t)
	now := time.Now()
	seedSuperStoreV2(t, env.cfg.ThreadsFile, []superSeedThread{
		{
			Thread: superThread{
				ID:        "t010",
				Title:     "纯索引查询验证",
				Working:   true,
				UpdatedAt: now.Format(time.RFC3339),
			},
			Messages: []superMessage{
				{ID: "m-001", Role: "super", Text: "最新汇报内容", TS: now.Add(-20 * time.Minute).Format(time.RFC3339)},
				{ID: "m-002", Role: "user", Text: "已超时", TS: now.Add(-superDeliverStale - time.Minute).Format(time.RFC3339), Delivered: boolPtr(false)},
				{ID: "m-003", Role: "user", Text: "刚发送", TS: now.Format(time.RFC3339), Delivered: boolPtr(false)},
			},
		},
	})

	// Corrupt messages.json so any attempt to parse it would error out.
	msgPath := superThreadMessagesPath(env.cfg.ThreadsFile, "t010")
	if err := os.WriteFile(msgPath, []byte("{corrupt-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	invalidateSuperMessagesCache(msgPath)

	// Summary GET /api/threads must succeed purely from threads.json index + stale evaluation.
	req := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath, nil)
	req.AddCookie(env.cookie)
	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("summary GET /api/threads should not read messages.json, got status=%d body=%s", rec.Code, rec.Body.String())
	}
	var list struct {
		Threads []superThreadSummaryView `json:"threads"`
		Counts  superCounts              `json:"counts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Threads) != 1 || list.Threads[0].PendingCount != 1 || list.Threads[0].FailedCount != 1 ||
		list.Threads[0].MsgCount != 3 || list.Threads[0].UnreadCount != 1 || list.Counts.Unread != 1 {
		t.Fatalf("unexpected index-only summary: %+v counts=%+v", list.Threads, list.Counts)
	}

	// GET /api/counts must also succeed purely from threads.json.
	cReq := httptest.NewRequest(http.MethodGet, testOrigin+testCountsAPIPath, nil)
	cReq.AddCookie(env.cookie)
	cRec := httptest.NewRecorder()
	env.srv.ServeHTTP(cRec, cReq)
	if cRec.Code != http.StatusOK {
		t.Fatalf("GET /api/counts should not read messages.json, got status=%d", cRec.Code)
	}

	// Detail GET /api/threads/t010 DOES read messages.json and reports 500 on corrupt JSON.
	dReq := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath+"/t010", nil)
	dReq.AddCookie(env.cookie)
	dRec := httptest.NewRecorder()
	env.srv.ServeHTTP(dRec, dReq)
	if dRec.Code != http.StatusInternalServerError {
		t.Fatalf("detail on corrupt messages.json status=%d, want 500", dRec.Code)
	}
}

func TestSuperReadModifyWritePreservesAttachmentsAndMeta(t *testing.T) {
	env, post := newSuperWriteHarness(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) {}
	})
	wantAttach := `[{"type":"image","path":"/home/alice/super/threads/t001.d/shot.png","size":1024}]`
	wantMsgMeta := `{"source":"agy","status":"auto","model":"gemini-2.5-pro","effort":"high","duration_seconds":8.25,"usage":{"input_tokens":100,"output_tokens":50,"total_tokens":150}}`

	seedSuperStoreV2(t, env.cfg.ThreadsFile, []superSeedThread{{
		Thread: superThread{
			ID:        "t001",
			Title:     "保留扩展字段",
			UpdatedAt: "2026-12-04T09:00:00Z",
		},
		Messages: []superMessage{
			{
				ID:          "m-001",
				Role:        "incoming",
				Sender:      "Alice",
				Text:        "附带截图",
				Attachments: json.RawMessage(wantAttach),
				TS:          "2026-12-04T09:00:00Z",
			},
			{
				ID:   "m-002",
				Role: "thread_to_super",
				Text: "执行完成",
				Meta: json.RawMessage(wantMsgMeta),
				TS:   "2026-12-04T09:01:00Z",
			},
			{
				ID:            "m-003",
				Role:          "user",
				Text:          "待重试",
				TS:            time.Now().Add(-time.Minute).Format(time.RFC3339),
				Delivered:     boolPtr(false),
				DeliveryError: "Super 一直在忙",
			},
		},
	}})

	for _, call := range []struct{ path, body string }{
		{retryPath("t001"), `{"message_id":"m-003"}`},
		{testThreadsAPIPath + "/t001/reply", `{"text":"跟进一下"}`},
		{readPath("t001"), readBody("m-004")},
		{pinPath("t001"), `{"pinned":true}`},
		{donePath("t001"), `{"done":true}`},
	} {
		if rec := post(call.path, call.body, nil); rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", call.path, rec.Code, rec.Body.String())
		}
	}
	if err := markSuperDeliveryError(env.cfg.ThreadsFile, "t001", "m-004", "模拟失败"); err != nil {
		t.Fatal(err)
	}

	msgs := readSuperThreadMessagesForTest(t, env.cfg.ThreadsFile, "t001")
	if len(msgs) != 4 {
		t.Fatalf("len(msgs) = %d, want 4", len(msgs))
	}
	var gotAttach, expAttach, gotMeta, expMeta any
	if err := json.Unmarshal(msgs[0].Attachments, &gotAttach); err != nil {
		t.Fatalf("m-001 attachments lost: %q (%v)", msgs[0].Attachments, err)
	}
	_ = json.Unmarshal([]byte(wantAttach), &expAttach)
	if !reflect.DeepEqual(gotAttach, expAttach) {
		t.Fatalf("m-001 attachments changed: got %s want %s", msgs[0].Attachments, wantAttach)
	}
	if err := json.Unmarshal(msgs[1].Meta, &gotMeta); err != nil {
		t.Fatalf("m-002 meta lost: %q (%v)", msgs[1].Meta, err)
	}
	_ = json.Unmarshal([]byte(wantMsgMeta), &expMeta)
	if !reflect.DeepEqual(gotMeta, expMeta) {
		t.Fatalf("m-002 meta changed: got %s want %s", msgs[1].Meta, wantMsgMeta)
	}
}

func TestSuperThreadExportAllCombinationsAndValidation(t *testing.T) {
	env := newSuperTestEnv(t)
	seedSuperStoreV2(t, env.cfg.ThreadsFile, []superSeedThread{
		{
			Thread: superThread{
				ID:        "t007",
				Title:     "网关导出测试",
				Source:    "IM",
				Summary:   "导出功能验收摘要",
				Reports:   []string{"/home/alice/super/threads/t007.d/report.md"},
				CreatedAt: "2026-12-04T09:00:00+08:00",
				UpdatedAt: "2026-12-04T09:10:00+08:00",
				Meta: json.RawMessage(`{
					"chat_id":"chat_secret_export",
					"root_id":"root_secret_export",
					"pane_id":"w1:p9",
					"kind":"agy",
					"level":"deep",
					"model":"gemini-2.5-pro",
					"effort":"high",
					"cwd":"/home/alice/demo-app",
					"machine":"local",
					"run_state":"working"
				}`),
			},
			Messages: []superMessage{
				{
					ID:          "m-001",
					Role:        "incoming",
					Sender:      "Bob",
					Quote:       "前文引用内容",
					Text:        "请帮忙排查导出问题",
					Attachments: json.RawMessage(`[{"name":"log.txt"}]`),
					TS:          "2026-12-04T09:00:00+08:00",
				},
				{
					ID:   "m-002",
					Role: "user",
					Text: "帮我优先看下这个",
					TS:   "2026-12-04T09:01:00+08:00",
				},
				{
					ID:   "m-003",
					Role: "super_to_thread",
					Text: "请排查导出接口并给出修复方案",
					TS:   "2026-12-04T09:02:00+08:00",
					Meta: json.RawMessage(`{"action":"run","kind":"agy","level":"deep","model":"gemini-2.5-pro","effort":"high","cwd":"/home/alice/demo-app"}`),
				},
				{
					ID:   "m-004",
					Role: "thread_to_super",
					Text: "已定位根因并修复单测通过",
					TS:   "2026-12-04T09:05:00+08:00",
					Meta: json.RawMessage(`{"source":"agy","status":"auto","model":"gemini-2.5-pro","effort":"high","duration_seconds":12.4,"usage":{"total_tokens":4500}}`),
				},
				{
					ID:      "m-005",
					Role:    "super",
					Text:    "问题已修复，可通知对方验收。",
					Draft:   "您好，导出问题已经修复，请刷新验证。",
					Reports: []string{"/home/alice/super/threads/t007.d/report.md"},
					TS:      "2026-12-04T09:10:00+08:00",
				},
			},
		},
		{
			Thread: superThread{
				ID:        "t008",
				Title:     "空会话导出",
				CreatedAt: "2026-12-04T08:00:00+08:00",
				UpdatedAt: "2026-12-04T08:00:00+08:00",
			},
		},
	})

	do := func(method, path string, authed bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, testOrigin+path, nil)
		if authed {
			req.AddCookie(env.cookie)
		}
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		return rec
	}

	// Auth enforcement (both /api and compat /_herdr/super).
	for _, p := range []string{
		testThreadsAPIPath + "/t007/export",
		"/_herdr/super/threads/t007/export?format=json&scope=all",
	} {
		if rec := do(http.MethodGet, p, false); rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauth GET %s status=%d, want 401", p, rec.Code)
		}
	}

	// Method check (405).
	if rec := do(http.MethodPost, testThreadsAPIPath+"/t007/export", true); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST export status=%d allow=%q", rec.Code, rec.Header().Get("Allow"))
	}

	// Validation: invalid params (400), missing thread (404), bad id (404).
	for _, tc := range []struct {
		path string
		want int
	}{
		{testThreadsAPIPath + "/t007/export?format=xml", http.StatusBadRequest},
		{testThreadsAPIPath + "/t007/export?scope=internal", http.StatusBadRequest},
		{testThreadsAPIPath + "/t007/export?format=pdf&scope=bad", http.StatusBadRequest},
		{testThreadsAPIPath + "/t404/export", http.StatusNotFound},
		{testThreadsAPIPath + "/t.007/export", http.StatusNotFound},
	} {
		if rec := do(http.MethodGet, tc.path, true); rec.Code != tc.want {
			t.Fatalf("GET %s status=%d, want %d (body=%s)", tc.path, rec.Code, tc.want, rec.Body.String())
		}
	}

	// 1. Default (md + all).
	recMDAll := do(http.MethodGet, testThreadsAPIPath+"/t007/export", true)
	if recMDAll.Code != http.StatusOK {
		t.Fatalf("md/all status=%d body=%s", recMDAll.Code, recMDAll.Body.String())
	}
	if ct := recMDAll.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/markdown") {
		t.Fatalf("md/all Content-Type=%q", ct)
	}
	if cd := recMDAll.Header().Get("Content-Disposition"); cd != `attachment; filename="t007-all.md"` {
		t.Fatalf("md/all Content-Disposition=%q", cd)
	}
	if cc := recMDAll.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("md/all Cache-Control=%q", cc)
	}
	if xcto := recMDAll.Header().Get("X-Content-Type-Options"); xcto != "nosniff" {
		t.Fatalf("md/all X-Content-Type-Options=%q", xcto)
	}
	mdAll := recMDAll.Body.String()
	for _, want := range []string{
		"# t007 · 网关导出测试",
		"- **来源**: IM",
		"- **导出范围**: 全部记录（含 Super↔Thread）",
		"- **消息条数**: 5",
		"kind=agy | level=deep | model=gemini-2.5-pro | effort=high | cwd=/home/alice/demo-app | machine=local",
		"- **摘要**: 导出功能验收摘要",
		"外部输入（Bob）",
		"我的输入",
		"Super → Thread",
		"Thread → Super",
		"Super 回复",
		"action=run",
		"kind=agy",
		"level=deep",
		"model=gemini-2.5-pro",
		"effort=high",
		"cwd=/home/alice/demo-app",
		"status=auto",
		"duration=12.4s",
		"tokens=4500",
		"> 引用: 前文引用内容",
		"**拟回复草稿：**",
		"**附带报告：**",
	} {
		if !strings.Contains(mdAll, want) {
			t.Fatalf("md/all missing %q:\n%s", want, mdAll)
		}
	}
	for _, secret := range []string{"chat_secret_export", "root_secret_export", "w1:p9"} {
		if strings.Contains(mdAll, secret) {
			t.Fatalf("md/all leaked %q", secret)
		}
	}

	// 2. md + visible.
	recMDVis := do(http.MethodGet, testThreadsAPIPath+"/t007/export?format=md&scope=visible", true)
	if recMDVis.Code != http.StatusOK || recMDVis.Header().Get("Content-Disposition") != `attachment; filename="t007-visible.md"` {
		t.Fatalf("md/visible status=%d cd=%q", recMDVis.Code, recMDVis.Header().Get("Content-Disposition"))
	}
	mdVis := recMDVis.Body.String()
	if !strings.Contains(mdVis, "仅对话（我的输入 & Super 回复）") || !strings.Contains(mdVis, "- **消息条数**: 3") {
		t.Fatalf("md/visible header mismatch:\n%s", mdVis)
	}
	for _, forbidden := range []string{"Super → Thread", "Thread → Super", "请排查导出接口并给出修复方案", "已定位根因并修复单测通过"} {
		if strings.Contains(mdVis, forbidden) {
			t.Fatalf("md/visible leaked internal content %q:\n%s", forbidden, mdVis)
		}
	}

	// 3. json + all (via compat /_herdr/super and legacy th-007 alias -> canonical filename t007-all.json).
	recJSONAll := do(http.MethodGet, "/_herdr/super/threads/th-007/export?format=json&scope=all", true)
	if recJSONAll.Code != http.StatusOK {
		t.Fatalf("json/all status=%d body=%s", recJSONAll.Code, recJSONAll.Body.String())
	}
	if ct := recJSONAll.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("json/all Content-Type=%q", ct)
	}
	if cd := recJSONAll.Header().Get("Content-Disposition"); cd != `attachment; filename="t007-all.json"` {
		t.Fatalf("json/all Content-Disposition=%q", cd)
	}
	for _, secret := range []string{"chat_secret_export", "root_secret_export", "w1:p9"} {
		if strings.Contains(recJSONAll.Body.String(), secret) {
			t.Fatalf("json/all leaked secret %q", secret)
		}
	}
	var exportAll superThreadExportJSON
	if err := json.Unmarshal(recJSONAll.Body.Bytes(), &exportAll); err != nil {
		t.Fatal(err)
	}
	if exportAll.Version != 1 || exportAll.Scope != "all" || exportAll.MessageCount != 5 || len(exportAll.Messages) != 5 ||
		exportAll.ExportedAt == "" || exportAll.Thread.ID != "t007" ||
		exportAll.Thread.Runtime == nil || !exportAll.Thread.Runtime.Active || exportAll.Thread.Runtime.Model != "gemini-2.5-pro" {
		t.Fatalf("unexpected json/all payload: %+v", exportAll)
	}
	if len(exportAll.Messages[0].Attachments) == 0 || len(exportAll.Messages[3].Meta) == 0 {
		t.Fatalf("json/all dropped msg attachments/meta: %+v", exportAll.Messages)
	}

	// 4. json + visible.
	recJSONVis := do(http.MethodGet, testThreadsAPIPath+"/t007/export?format=json&scope=visible", true)
	if recJSONVis.Code != http.StatusOK || recJSONVis.Header().Get("Content-Disposition") != `attachment; filename="t007-visible.json"` {
		t.Fatalf("json/visible status=%d cd=%q", recJSONVis.Code, recJSONVis.Header().Get("Content-Disposition"))
	}
	var exportVis superThreadExportJSON
	if err := json.Unmarshal(recJSONVis.Body.Bytes(), &exportVis); err != nil {
		t.Fatal(err)
	}
	if exportVis.Scope != "visible" || exportVis.MessageCount != 3 || len(exportVis.Messages) != 3 {
		t.Fatalf("unexpected json/visible payload: %+v", exportVis)
	}
	for _, m := range exportVis.Messages {
		if !isVisibleSuperRole(m.Role) {
			t.Fatalf("json/visible included non-visible role: %+v", m)
		}
	}

	// 5. HEAD request returns headers with empty body.
	recHead := do(http.MethodHead, testThreadsAPIPath+"/t007/export?format=md&scope=all", true)
	if recHead.Code != http.StatusOK || recHead.Body.Len() != 0 ||
		recHead.Header().Get("Content-Disposition") != `attachment; filename="t007-all.md"` ||
		recHead.Header().Get("Content-Length") == "" {
		t.Fatalf("HEAD export status=%d len=%d cd=%q cl=%q", recHead.Code, recHead.Body.Len(),
			recHead.Header().Get("Content-Disposition"), recHead.Header().Get("Content-Length"))
	}

	// 6. Empty thread export.
	recEmptyMD := do(http.MethodGet, testThreadsAPIPath+"/t008/export?format=md&scope=all", true)
	if recEmptyMD.Code != http.StatusOK || !strings.Contains(recEmptyMD.Body.String(), "（暂无消息记录）") {
		t.Fatalf("empty md export status=%d body=%s", recEmptyMD.Code, recEmptyMD.Body.String())
	}
	recEmptyJSON := do(http.MethodGet, testThreadsAPIPath+"/t008/export?format=json&scope=all", true)
	if recEmptyJSON.Code != http.StatusOK || !strings.Contains(recEmptyJSON.Body.String(), `"messages": []`) {
		t.Fatalf("empty json export status=%d body=%s", recEmptyJSON.Code, recEmptyJSON.Body.String())
	}
}

func TestSuperHeadlessAgyRuntimeActiveInAPI(t *testing.T) {
	env := newSuperTestEnv(t)
	seedSuperStore(t, env.cfg.ThreadsFile, []superThread{
		{
			ID:        "t001",
			Title:     "Headless AGY 执行中",
			Working:   true,
			UpdatedAt: "2026-12-04T10:00:00Z",
			Meta: json.RawMessage(`{
				"cwd":"/home/alice/demo-app",
				"machine":"local",
				"kind":"agy",
				"level":"deep",
				"model":"gemini-2.5-pro",
				"run_state":"working",
				"runner":"agy-headless",
				"worker_pid":4242,
				"worker_pid_token":"secret_pid_token"
			}`),
		},
		{
			ID:        "t002",
			Title:     "Headless AGY 空闲",
			UpdatedAt: "2026-12-04T09:00:00Z",
			Meta: json.RawMessage(`{
				"cwd":"/home/alice/demo-app",
				"machine":"local",
				"kind":"agy",
				"level":"fast",
				"model":"gemini-2.5-flash",
				"run_state":"idle",
				"runner":"agy-headless"
			}`),
		},
	})

	req := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath, nil)
	req.AddCookie(env.cookie)
	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	for _, leak := range []string{"secret_pid_token", "worker_pid", "agy-headless", "run_state"} {
		if strings.Contains(rec.Body.String(), leak) {
			t.Fatalf("list leaked %q: %s", leak, rec.Body.String())
		}
	}
	var resp struct {
		Threads []superThreadSummaryView `json:"threads"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Threads) != 2 || resp.Threads[0].Runtime == nil || !resp.Threads[0].Runtime.Active {
		t.Fatalf("headless working thread must have runtime.active=true: %+v", resp.Threads[0].Runtime)
	}
	if resp.Threads[1].Runtime == nil || resp.Threads[1].Runtime.Active {
		t.Fatalf("headless idle thread must have runtime.active=false: %+v", resp.Threads[1].Runtime)
	}
}

func TestSuperSplitStorageInteropsWithPythonThreadStore(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repoRoot, "lib", "thread_store.py")); err != nil {
		t.Skipf("lib/thread_store.py not available: %v", err)
	}

	env, post := newSuperWriteHarness(t, func(cfg *Config) {
		cfg.Deliver = func(string, string) {}
	})

	// 1. Go creates t001 via POST /api/threads.
	createRec := post(testThreadsAPIPath, `{"text":"请帮我跑一下集成验证","title":"跨语言 v2 互通"}`, nil)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", createRec.Code, createRec.Body.String())
	}

	// 2. Python lib.thread_store appends super_to_thread, thread_to_super, and super messages.
	pyScript := `
import json, sys
sys.path.insert(0, sys.argv[1])
from lib import thread_store

data_path = sys.argv[2]
thread_store.append_message(
    data_path, "t001",
    role="super_to_thread",
    text="派单给 headless worker",
    msg_meta={"action": "run", "kind": "agy", "model": "gemini-2.5-pro", "effort": "high"},
    thread_meta_patch={"kind": "agy", "model": "gemini-2.5-pro", "run_state": "working"},
)
thread_store.append_message(
    data_path, "t001",
    role="thread_to_super",
    text="worker 跑完所有测试，全部通过",
    msg_meta={"source": "agy", "status": "auto", "model": "gemini-2.5-pro", "duration_seconds": 6.2, "usage": {"total_tokens": 1800}},
    thread_meta_patch={"run_state": "idle"},
)
thread_store.append_message(
    data_path, "t001",
    role="super",
    text="集成验证全部通过。",
    hand_back=True,
)
print(json.dumps({"ok": True}))
`
	cmd := exec.Command("python3", "-c", pyScript, repoRoot, env.cfg.ThreadsFile)
	cmd.Env = append(os.Environ(), "SUPER_HOME="+env.superHome, "SUPER_THREADS_FILE="+env.cfg.ThreadsFile, "SUPER_THREADS_DIR=")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("python thread_store append failed: %v\n%s", err, out.String())
	}

	// 3. Go reads summary & detail and sees exact visible-only stats.
	listReq := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath, nil)
	listReq.AddCookie(env.cookie)
	listRec := httptest.NewRecorder()
	env.srv.ServeHTTP(listRec, listReq)
	var listResp struct {
		Threads []superThreadSummaryView `json:"threads"`
		Counts  superCounts              `json:"counts"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Threads) != 1 || listResp.Threads[0].MsgCount != 2 || listResp.Threads[0].TotalMsgCount != 4 ||
		listResp.Threads[0].UnreadCount != 1 || listResp.Threads[0].LatestMsgID != "m-004" ||
		listResp.Threads[0].Preview == nil || listResp.Threads[0].Preview.Text != "集成验证全部通过。" {
		t.Fatalf("Go summary after Python append = %+v", listResp.Threads)
	}

	detailReq := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath+"/t001", nil)
	detailReq.AddCookie(env.cookie)
	detailRec := httptest.NewRecorder()
	env.srv.ServeHTTP(detailRec, detailReq)
	var detailResp struct {
		Thread        superThreadView `json:"thread"`
		MsgTotal      int             `json:"msg_total"`
		TotalMsgCount int             `json:"total_msg_count"`
	}
	if err := json.Unmarshal(detailRec.Body.Bytes(), &detailResp); err != nil {
		t.Fatal(err)
	}
	if detailResp.MsgTotal != 2 || detailResp.TotalMsgCount != 4 || len(detailResp.Thread.Messages) != 2 ||
		detailResp.Thread.Messages[0].ID != "m-001" || detailResp.Thread.Messages[1].ID != "m-004" {
		t.Fatalf("Go detail after Python append = %+v", detailResp)
	}

	// 4. Go appends a user reply -> m-005, then Python reads back both scopes cleanly.
	if rec := post(testThreadsAPIPath+"/t001/reply", `{"text":"收到，继续下一步"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("Go reply status=%d body=%s", rec.Code, rec.Body.String())
	}

	verifyPy := `
import json, sys
sys.path.insert(0, sys.argv[1])
from lib import thread_store

data_path = sys.argv[2]
all_msgs = thread_store.read_thread_messages("t001", data_path=data_path, scope="all")
vis_msgs = thread_store.read_thread_messages("t001", data_path=data_path, scope="visible")
store = thread_store.read_store_unlocked(data_path)
th = thread_store.find_thread(store, "t001")
print(json.dumps({
    "version": store["version"],
    "has_embedded_messages": "messages" in th,
    "all_ids": [m["id"] for m in all_msgs],
    "vis_ids": [m["id"] for m in vis_msgs],
    "m003_tokens": (all_msgs[2].get("meta") or {}).get("usage", {}).get("total_tokens"),
    "msg_count": th.get("msg_count"),
    "total_msg_count": th.get("total_msg_count"),
    "unread_count": th.get("unread_count"),
}))
`
	vCmd := exec.Command("python3", "-c", verifyPy, repoRoot, env.cfg.ThreadsFile)
	vCmd.Env = append(os.Environ(), "SUPER_HOME="+env.superHome, "SUPER_THREADS_FILE="+env.cfg.ThreadsFile, "SUPER_THREADS_DIR=")
	vOut, err := vCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python verify failed: %v\n%s", err, vOut)
	}
	var pyRes struct {
		Version             int      `json:"version"`
		HasEmbeddedMessages bool     `json:"has_embedded_messages"`
		AllIDs              []string `json:"all_ids"`
		VisIDs              []string `json:"vis_ids"`
		M003Tokens          int      `json:"m003_tokens"`
		MsgCount            int      `json:"msg_count"`
		TotalMsgCount       int      `json:"total_msg_count"`
		UnreadCount         int      `json:"unread_count"`
	}
	if err := json.Unmarshal(vOut, &pyRes); err != nil {
		t.Fatalf("decode python verify: %v (%s)", err, vOut)
	}
	if pyRes.Version != 2 || pyRes.HasEmbeddedMessages ||
		!reflect.DeepEqual(pyRes.AllIDs, []string{"m-001", "m-002", "m-003", "m-004", "m-005"}) ||
		!reflect.DeepEqual(pyRes.VisIDs, []string{"m-001", "m-004", "m-005"}) ||
		pyRes.M003Tokens != 1800 || pyRes.MsgCount != 3 || pyRes.TotalMsgCount != 5 || pyRes.UnreadCount != 0 {
		t.Fatalf("Python readback mismatch: %+v", pyRes)
	}

	// 5. Go export MD renders all 5 messages with Python-written metadata intact.
	expReq := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath+"/t001/export?format=md&scope=all", nil)
	expReq.AddCookie(env.cookie)
	expRec := httptest.NewRecorder()
	env.srv.ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusOK || !strings.Contains(expRec.Body.String(), "duration=6.2s") ||
		!strings.Contains(expRec.Body.String(), "tokens=1800") || !strings.Contains(expRec.Body.String(), "Super → Thread") ||
		!strings.Contains(expRec.Body.String(), "Thread → Super") {
		t.Fatalf("export after interop status=%d body=%s", expRec.Code, expRec.Body.String())
	}
}

func TestSuperMessagesCacheByteBudgetedLRUAndCoalescing(t *testing.T) {
	prevMaxEntries := superMessagesCacheMaxEntries
	prevMaxBytes := superMessagesCacheMaxBytes
	t.Cleanup(func() {
		superMessagesCacheMaxEntries = prevMaxEntries
		superMessagesCacheMaxBytes = prevMaxBytes
		superMessagesCache.clear()
	})
	superMessagesCache.clear()

	env := newSuperTestEnv(t)
	bodyText := strings.Repeat("payload-chunk-", 200) // ~2800 bytes per message
	seed := make([]superSeedThread, 0, 4)
	for i := 1; i <= 4; i++ {
		tid := "t00" + string(rune('0'+i))
		seed = append(seed, superSeedThread{
			Thread: superThread{ID: tid, Title: "LRU " + tid, UpdatedAt: "2026-12-04T10:00:00Z"},
			Messages: []superMessage{
				{ID: "m-001", Role: "user", Text: bodyText, TS: "2026-12-04T10:00:00Z"},
				{ID: "m-002", Role: "super", Text: bodyText, TS: "2026-12-04T10:01:00Z"},
			},
		})
	}
	seedSuperStoreV2(t, env.cfg.ThreadsFile, seed)

	p1 := filepath.Clean(superThreadMessagesPath(env.cfg.ThreadsFile, "t001"))
	p2 := filepath.Clean(superThreadMessagesPath(env.cfg.ThreadsFile, "t002"))
	p3 := filepath.Clean(superThreadMessagesPath(env.cfg.ThreadsFile, "t003"))
	p4 := filepath.Clean(superThreadMessagesPath(env.cfg.ThreadsFile, "t004"))

	// Post-write cache fill: seeding already populated the cache.
	if !superMessagesCache.has(p1) || !superMessagesCache.has(p4) {
		t.Fatalf("expected post-write cache fill after seedSuperStoreV2")
	}

	// Measure one entry's approxBytes, then set byte budget to fit 2 entries but not 3.
	superMessagesCache.clear()
	e1, err := loadSuperMessagesEntryCached(p1)
	if err != nil {
		t.Fatal(err)
	}
	if e1.approxBytes <= 0 || len(e1.visible) != 2 || e1.indexByID["m-002"] != 1 {
		t.Fatalf("unexpected precomputed entry: approx=%d visible=%d idx=%v", e1.approxBytes, len(e1.visible), e1.indexByID)
	}

	superMessagesCache.clear()
	superMessagesCacheMaxEntries = 256
	superMessagesCacheMaxBytes = e1.approxBytes*2 + e1.approxBytes/2

	if _, err := loadSuperMessagesEntryCached(p1); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSuperMessagesEntryCached(p2); err != nil {
		t.Fatal(err)
	}
	if n, totalB := superMessagesCache.stats(); n != 2 || totalB > superMessagesCacheMaxBytes {
		t.Fatalf("after 2 loads: entries=%d bytes=%d budget=%d", n, totalB, superMessagesCacheMaxBytes)
	}

	// Touch p1 so p1 becomes MRU and p2 becomes LRU.
	if _, err := loadSuperMessagesEntryCached(p1); err != nil {
		t.Fatal(err)
	}

	// Loading p3 exceeds byte budget -> must evict ONLY oldest (p2), keeping p1 and p3!
	if _, err := loadSuperMessagesEntryCached(p3); err != nil {
		t.Fatal(err)
	}
	if n, totalB := superMessagesCache.stats(); n != 2 || totalB > superMessagesCacheMaxBytes {
		t.Fatalf("after byte-budget eviction: entries=%d bytes=%d budget=%d", n, totalB, superMessagesCacheMaxBytes)
	}
	if superMessagesCache.has(p2) {
		t.Fatal("expected LRU entry p2 to be evicted")
	}
	if !superMessagesCache.has(p1) || !superMessagesCache.has(p3) {
		t.Fatalf("expected MRU entries p1 and p3 to remain cached (no cliff-wipe): p1=%v p3=%v", superMessagesCache.has(p1), superMessagesCache.has(p3))
	}

	// Concurrent cache-miss coalescing: clear cache and fan out 16 readers on p4.
	superMessagesCache.clear()
	superMessagesCacheMaxBytes = 48 << 20
	errCh := make(chan error, 16)
	for i := 0; i < 16; i++ {
		go func() {
			ent, loadErr := loadSuperMessagesEntryCached(p4)
			if loadErr != nil {
				errCh <- loadErr
				return
			}
			if len(ent.visible) != 2 || ent.indexByID["m-001"] != 0 {
				errCh <- os.ErrInvalid
				return
			}
			errCh <- nil
		}()
	}
	for i := 0; i < 16; i++ {
		if loadErr := <-errCh; loadErr != nil {
			t.Fatalf("coalesced load error: %v", loadErr)
		}
	}
}

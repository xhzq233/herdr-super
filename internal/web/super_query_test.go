package web

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func readMaybeGzipBody(t *testing.T, rec *httptest.ResponseRecorder) []byte {
	t.Helper()
	if rec.Header().Get("Content-Encoding") == "gzip" {
		gr, err := gzip.NewReader(rec.Body)
		if err != nil {
			t.Fatalf("gzip reader: %v", err)
		}
		defer gr.Close()
		raw, err := io.ReadAll(gr)
		if err != nil {
			t.Fatalf("gzip read: %v", err)
		}
		return raw
	}
	return rec.Body.Bytes()
}

func TestSuperCountsEndpointAuthETagAndGzip(t *testing.T) {
	env := newSuperTestEnv(t)

	unauth := httptest.NewRecorder()
	env.srv.ServeHTTP(unauth, httptest.NewRequest(http.MethodGet, testOrigin+testCountsAPIPath, nil))
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauth /counts status=%d, want 401", unauth.Code)
	}

	seedSuperStoreV2(t, env.cfg.ThreadsFile, []superSeedThread{
		{
			Thread:   superThread{ID: "th-001", Title: "活跃", Working: true, UpdatedAt: "2026-11-30T10:00:00Z"},
			Messages: []superMessage{{ID: "m-001", Role: "super", Text: "有新进展", TS: "2026-11-30T10:00:00Z"}},
		},
		{
			Thread:   superThread{ID: "th-002", Title: "已完成", Done: true, ReadMsgID: "m-001", UpdatedAt: "2026-11-29T10:00:00Z"},
			Messages: []superMessage{{ID: "m-001", Role: "super", Text: "收工", TS: "2026-11-29T10:00:00Z"}},
		},
	})

	req := httptest.NewRequest(http.MethodGet, testOrigin+testCountsAPIPath, nil)
	req.AddCookie(env.cookie)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/counts status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("expected tiny /counts payload (<512B) to skip gzip, got Content-Encoding=%q", rec.Header().Get("Content-Encoding"))
	}
	if rec.Header().Get("Vary") != "Accept-Encoding" {
		t.Fatalf("expected Vary: Accept-Encoding on /counts, got %q", rec.Header().Get("Vary"))
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag on /counts")
	}
	raw := readMaybeGzipBody(t, rec)
	if strings.Contains(string(raw), "threads") {
		t.Fatalf("/counts should not carry threads payload: %s", raw)
	}
	var payload struct {
		Counts superCounts `json:"counts"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Counts != (superCounts{Active: 1, Working: 1, Done: 1, Total: 2, Unread: 1}) {
		t.Fatalf("counts = %+v", payload.Counts)
	}

	req304 := httptest.NewRequest(http.MethodGet, testOrigin+testCountsAPIPath, nil)
	req304.AddCookie(env.cookie)
	req304.Header.Set("If-None-Match", etag)
	rec304 := httptest.NewRecorder()
	env.srv.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
		t.Fatalf("304 check got status=%d len=%d", rec304.Code, rec304.Body.Len())
	}

	req405 := httptest.NewRequest(http.MethodPost, testOrigin+testCountsAPIPath, nil)
	req405.AddCookie(env.cookie)
	rec405 := httptest.NewRecorder()
	env.srv.ServeHTTP(rec405, req405)
	if rec405.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /counts status=%d, want 405", rec405.Code)
	}
}

func TestSuperThreadsSummaryPaginationETagAndGzip(t *testing.T) {
	env := newSuperTestEnv(t)

	var items []superSeedThread
	for i := 1; i <= 3; i++ {
		items = append(items, superSeedThread{
			Thread: superThread{
				ID:        fmt.Sprintf("th-a%02d", i),
				Title:     fmt.Sprintf("活跃 %d", i),
				Working:   i == 1,
				Source:    "看板",
				UpdatedAt: fmt.Sprintf("2026-11-30T10:%02d:00Z", i),
				ReadMsgID: "m-001",
			},
			Messages: []superMessage{
				{ID: "m-001", Role: "user", Text: "第一条", TS: fmt.Sprintf("2026-11-30T10:%02d:00Z", i)},
				{ID: "m-002", Role: "super", Text: "**Markdown** 总结内容", Draft: "草稿正文", TS: fmt.Sprintf("2026-11-30T10:%02d:30Z", i)},
			},
		})
	}
	items = append(items, superSeedThread{
		Thread: superThread{
			ID: "th-dp", Title: "置顶已完成", Done: true, Pinned: true, ReadMsgID: "m-001",
			UpdatedAt: "2026-11-28T01:00:00Z",
		},
		Messages: []superMessage{{ID: "m-001", Role: "super", Text: "置顶内容", TS: "2026-11-28T01:00:00Z"}},
	})
	items = append(items, superSeedThread{
		Thread: superThread{
			ID: "th-du", Title: "未读已完成", Done: true,
			UpdatedAt: "2026-11-28T02:00:00Z",
		},
		Messages: []superMessage{{ID: "m-001", Role: "super", Text: "新消息", TS: "2026-11-28T02:00:00Z"}},
	})
	for i := 1; i <= 25; i++ {
		items = append(items, superSeedThread{
			Thread: superThread{
				ID:        fmt.Sprintf("th-d%02d", i),
				Title:     fmt.Sprintf("归档 %d", i),
				Done:      true,
				ReadMsgID: "m-001",
				UpdatedAt: fmt.Sprintf("2026-11-27T00:%02d:00Z", i),
			},
			Messages: []superMessage{{ID: "m-001", Role: "super", Text: strings.Repeat("历史正文", 50), TS: fmt.Sprintf("2026-11-27T00:%02d:00Z", i)}},
		})
	}
	seedSuperStoreV2(t, env.cfg.ThreadsFile, items)

	req := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	serveSuperThreads(rec, req, env.cfg)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("status=%d enc=%q", rec.Code, rec.Header().Get("Content-Encoding"))
	}
	etag := rec.Header().Get("ETag")
	raw := readMaybeGzipBody(t, rec)
	if strings.Contains(string(raw), `"messages"`) {
		t.Fatal("summary response must omit messages array")
	}
	var page1 struct {
		Threads       []superThreadSummaryView `json:"threads"`
		Counts        superCounts              `json:"counts"`
		Summary       bool                     `json:"summary"`
		DoneTotal     int                      `json:"done_total"`
		DoneOffset    int                      `json:"done_offset"`
		DoneLimit     int                      `json:"done_limit"`
		DoneReturned  int                      `json:"done_returned"`
		DoneRemaining int                      `json:"done_remaining"`
		HasMore       bool                     `json:"has_more"`
	}
	if err := json.Unmarshal(raw, &page1); err != nil {
		t.Fatal(err)
	}
	if !page1.Summary || page1.DoneTotal != 25 || page1.DoneReturned != 20 || page1.DoneRemaining != 5 || !page1.HasMore {
		t.Fatalf("unexpected page1 metadata: %+v", page1)
	}
	if len(page1.Threads) != 25 {
		t.Fatalf("page1 len=%d, want 25", len(page1.Threads))
	}
	if page1.Counts != (superCounts{Active: 3, Working: 1, Done: 27, Total: 30, Unread: 4}) {
		t.Fatalf("page1 counts=%+v", page1.Counts)
	}
	first := page1.Threads[0]
	if first.ID != "th-a03" || first.MsgCount != 2 || first.UnreadCount != 1 || first.LatestMsgID != "m-002" || !first.HasDraft ||
		first.Preview == nil || first.Preview.Text != "Markdown 总结内容" {
		t.Fatalf("unexpected summary fields on first thread: %+v", first)
	}

	req304 := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath, nil)
	req304.Header.Set("If-None-Match", etag)
	rec304 := httptest.NewRecorder()
	serveSuperThreads(rec304, req304, env.cfg)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("expected 304, got %d", rec304.Code)
	}

	rec2 := httptest.NewRecorder()
	serveSuperThreads(rec2, httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath+"?done_offset=20&done_limit=20", nil), env.cfg)
	var page2 struct {
		Threads       []superThreadSummaryView `json:"threads"`
		DoneReturned  int                      `json:"done_returned"`
		DoneRemaining int                      `json:"done_remaining"`
		HasMore       bool                     `json:"has_more"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &page2); err != nil {
		t.Fatal(err)
	}
	if page2.DoneReturned != 5 || page2.DoneRemaining != 0 || page2.HasMore || len(page2.Threads) != 10 {
		t.Fatalf("unexpected page2: %+v (len=%d)", page2, len(page2.Threads))
	}

	recInc := httptest.NewRecorder()
	serveSuperThreads(recInc, httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath+"?done_limit=5&include=th-d01", nil), env.cfg)
	if !strings.Contains(recInc.Body.String(), `"id":"th-d01"`) {
		t.Fatalf("include=th-d01 missing from response: %s", recInc.Body.String())
	}
}

func TestSuperThreadDetailPaginationAndETag(t *testing.T) {
	env := newSuperTestEnv(t)

	var msgs []superMessage
	for i := 1; i <= 95; i++ {
		role := "super"
		if i%2 == 1 {
			role = "user"
		}
		msgs = append(msgs, superMessage{
			ID:   fmt.Sprintf("m-%03d", i),
			Role: role,
			Text: fmt.Sprintf("第 %d 条消息", i),
			TS:   fmt.Sprintf("2026-11-30T01:%02d:%02dZ", i/60, i%60),
		})
	}
	seedSuperStoreV2(t, env.cfg.ThreadsFile, []superSeedThread{{
		Thread: superThread{
			ID:        "th-008",
			Title:     "超长会话",
			Done:      true,
			ReadMsgID: "m-090",
			Meta:      json.RawMessage(`{"chat_id":"chat_secret","cwd":"/home/alice/demo-app"}`),
			CreatedAt: "2026-11-30T01:00:00Z",
			UpdatedAt: "2026-11-30T01:01:35Z",
		},
		Messages: msgs,
	}})

	req := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath+"/th-008", nil)
	req.AddCookie(env.cookie)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("detail status=%d enc=%q", rec.Code, rec.Header().Get("Content-Encoding"))
	}
	raw := readMaybeGzipBody(t, rec)
	if strings.Contains(string(raw), "chat_secret") {
		t.Fatal("detail endpoint leaked private meta")
	}
	var p1 struct {
		Thread        superThreadView `json:"thread"`
		MsgTotal      int             `json:"msg_total"`
		TotalMsgCount int             `json:"total_msg_count"`
		MsgStart      int             `json:"msg_start"`
		MsgReturned   int             `json:"msg_returned"`
		HasMore       bool            `json:"has_more"`
		Remaining     int             `json:"remaining"`
		NextBefore    string          `json:"next_before"`
		UnreadCount   int             `json:"unread_count"`
		FirstUnreadID string          `json:"first_unread_id"`
		LatestMsgID   string          `json:"latest_msg_id"`
	}
	if err := json.Unmarshal(raw, &p1); err != nil {
		t.Fatal(err)
	}
	if p1.MsgTotal != 95 || p1.TotalMsgCount != 95 || p1.MsgReturned != 40 || p1.MsgStart != 55 || !p1.HasMore || p1.Remaining != 55 ||
		p1.NextBefore != "m-056" || p1.Thread.Messages[0].ID != "m-056" || p1.Thread.Messages[39].ID != "m-095" ||
		p1.UnreadCount != 2 || p1.FirstUnreadID != "m-092" || p1.LatestMsgID != "m-095" {
		t.Fatalf("unexpected page1 detail: %+v", p1)
	}

	req304 := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath+"/th-008", nil)
	req304.AddCookie(env.cookie)
	req304.Header.Set("If-None-Match", rec.Header().Get("ETag"))
	rec304 := httptest.NewRecorder()
	env.srv.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("detail 304 got %d", rec304.Code)
	}

	req2 := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath+"/th-008?limit=40&before=m-056", nil)
	req2.AddCookie(env.cookie)
	rec2 := httptest.NewRecorder()
	env.srv.ServeHTTP(rec2, req2)
	var p2 struct {
		Thread     superThreadView `json:"thread"`
		HasMore    bool            `json:"has_more"`
		Remaining  int             `json:"remaining"`
		NextBefore string          `json:"next_before"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &p2); err != nil {
		t.Fatal(err)
	}
	if len(p2.Thread.Messages) != 40 || p2.Thread.Messages[0].ID != "m-016" || p2.Thread.Messages[39].ID != "m-055" ||
		!p2.HasMore || p2.Remaining != 15 || p2.NextBefore != "m-016" {
		t.Fatalf("unexpected page2 detail: %+v", p2)
	}

	req3 := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath+"/th-008?limit=40&before=m-016", nil)
	req3.AddCookie(env.cookie)
	rec3 := httptest.NewRecorder()
	env.srv.ServeHTTP(rec3, req3)
	var p3 struct {
		Thread    superThreadView `json:"thread"`
		HasMore   bool            `json:"has_more"`
		Remaining int             `json:"remaining"`
	}
	if err := json.Unmarshal(rec3.Body.Bytes(), &p3); err != nil {
		t.Fatal(err)
	}
	if len(p3.Thread.Messages) != 15 || p3.Thread.Messages[0].ID != "m-001" || p3.HasMore || p3.Remaining != 0 {
		t.Fatalf("unexpected page3 detail: %+v", p3)
	}

	badBefore := httptest.NewRecorder()
	reqBad := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath+"/th-008?before=m-999", nil)
	reqBad.AddCookie(env.cookie)
	env.srv.ServeHTTP(badBefore, reqBad)
	if badBefore.Code != http.StatusBadRequest {
		t.Fatalf("bad before status=%d, want 400", badBefore.Code)
	}
	notFound := httptest.NewRecorder()
	req404 := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath+"/th-404", nil)
	req404.AddCookie(env.cookie)
	env.srv.ServeHTTP(notFound, req404)
	if notFound.Code != http.StatusNotFound {
		t.Fatalf("404 status=%d, want 404", notFound.Code)
	}
}

func TestSuperThreadsActiveFilter(t *testing.T) {
	env := newSuperTestEnv(t)
	seedSuperStore(t, env.cfg.ThreadsFile, []superThread{
		{ID: "t001", Title: "普通活跃", UpdatedAt: "2026-12-04T09:00:00Z"},
		{ID: "t002", Title: "置顶活跃", Pinned: true, UpdatedAt: "2026-12-04T08:00:00Z"},
		{ID: "t003", Title: "进行中", Working: true, UpdatedAt: "2026-12-04T10:00:00Z"},
		{ID: "t004", Title: "已完成", Done: true, UpdatedAt: "2026-12-04T11:00:00Z"},
		{ID: "t005", Title: "置顶已完成", Done: true, Pinned: true, UpdatedAt: "2026-12-04T12:00:00Z"},
	})

	req := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath+"?filter=active", nil)
	req.AddCookie(env.cookie)
	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("filter=active status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Threads []superThreadSummaryView `json:"threads"`
		Counts  superCounts              `json:"counts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Counts != (superCounts{Active: 3, Working: 1, Done: 2, Total: 5, Unread: 0}) {
		t.Fatalf("counts = %+v", payload.Counts)
	}
	var gotIDs []string
	for _, th := range payload.Threads {
		gotIDs = append(gotIDs, th.ID)
	}
	want := []string{"t002", "t003", "t001"}
	if strings.Join(gotIDs, ",") != strings.Join(want, ",") {
		t.Fatalf("filter=active ids=%v, want %v", gotIDs, want)
	}
}

func TestSuperWriteJSONGzipThresholdPoolAndFastETag(t *testing.T) {
	// Small payload (< 512 B) must skip gzip even when client accepts gzip.
	smallReq := httptest.NewRequest(http.MethodGet, testOrigin+"/api/test", nil)
	smallReq.Header.Set("Accept-Encoding", "gzip")
	smallRec := httptest.NewRecorder()
	writeSuperJSON(smallRec, smallReq, map[string]any{"ok": true, "n": 42})
	if smallRec.Code != http.StatusOK || smallRec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("small payload status=%d enc=%q, want plain JSON", smallRec.Code, smallRec.Header().Get("Content-Encoding"))
	}
	if smallRec.Body.Len() >= superGzipMinBytes {
		t.Fatalf("small test payload unexpectedly >= %d bytes", superGzipMinBytes)
	}

	// Large payload (>= 512 B) must be gzipped via sync.Pool and round-trip cleanly.
	bigPayload := map[string]any{"ok": true, "blob": strings.Repeat("hello-world-json-", 60)}
	bigReq := httptest.NewRequest(http.MethodGet, testOrigin+"/api/test", nil)
	bigReq.Header.Set("Accept-Encoding", "gzip")
	bigRec := httptest.NewRecorder()
	writeSuperJSON(bigRec, bigReq, bigPayload)
	if bigRec.Code != http.StatusOK || bigRec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("big payload status=%d enc=%q, want gzip", bigRec.Code, bigRec.Header().Get("Content-Encoding"))
	}
	rawBig := readMaybeGzipBody(t, bigRec)
	var decoded map[string]any
	if err := json.Unmarshal(rawBig, &decoded); err != nil || decoded["blob"] != bigPayload["blob"] {
		t.Fatalf("gzip roundtrip mismatch: err=%v decoded=%v", err, decoded)
	}

	// Concurrent pooled gzip usage must be race-free.
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, testOrigin+"/api/test", nil)
			req.Header.Set("Accept-Encoding", "gzip")
			rec := httptest.NewRecorder()
			payload := map[string]any{"i": i, "data": strings.Repeat(fmt.Sprintf("item-%d-", i), 100)}
			writeSuperActionJSON(rec, req, http.StatusOK, payload)
			if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" || rec.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("worker %d status=%d enc=%q cc=%q", i, rec.Code, rec.Header().Get("Content-Encoding"), rec.Header().Get("Cache-Control"))
				return
			}
			raw := readMaybeGzipBody(t, rec)
			var got map[string]any
			if err := json.Unmarshal(raw, &got); err != nil || int(got["i"].(float64)) != i {
				t.Errorf("worker %d decode err=%v got=%v", i, err, got)
			}
		}(i)
	}
	wg.Wait()

	// Fast ETag short-circuits 304 without calling build().
	fastETag := hashSuperETag("unit-test", "v1")
	builds := 0
	missReq := httptest.NewRequest(http.MethodGet, testOrigin+"/api/test", nil)
	missRec := httptest.NewRecorder()
	writeSuperJSONWithFastETag(missRec, missReq, fastETag, func() (any, error) {
		builds++
		return map[string]any{"ok": true}, nil
	})
	if missRec.Code != http.StatusOK || missRec.Header().Get("ETag") != fastETag || builds != 1 {
		t.Fatalf("fastETag miss status=%d etag=%q builds=%d", missRec.Code, missRec.Header().Get("ETag"), builds)
	}

	hitReq := httptest.NewRequest(http.MethodGet, testOrigin+"/api/test", nil)
	hitReq.Header.Set("If-None-Match", fastETag)
	hitRec := httptest.NewRecorder()
	writeSuperJSONWithFastETag(hitRec, hitReq, fastETag, func() (any, error) {
		builds++
		return map[string]any{"ok": true}, nil
	})
	if hitRec.Code != http.StatusNotModified || hitRec.Body.Len() != 0 || hitRec.Header().Get("ETag") != fastETag || builds != 1 {
		t.Fatalf("fastETag 304 status=%d len=%d etag=%q builds=%d (build must not run on 304)", hitRec.Code, hitRec.Body.Len(), hitRec.Header().Get("ETag"), builds)
	}
}

func TestSuperThreadDetailAfterIncrementalAndFallback(t *testing.T) {
	env := newSuperTestEnv(t)

	msgs := make([]superMessage, 0, 102)
	for i := 1; i <= 100; i++ {
		role := "super"
		if i%2 == 1 {
			role = "user"
		}
		msgs = append(msgs, superMessage{
			ID:   fmt.Sprintf("m-%03d", i),
			Role: role,
			Text: fmt.Sprintf("第 %d 条可见消息", i),
			TS:   fmt.Sprintf("2026-12-04T01:%02d:%02dZ", i/60, i%60),
		})
		if i == 90 {
			msgs = append(msgs, superMessage{
				ID:   "m-int-1",
				Role: "super_to_thread",
				Text: "内部派单消息不应泄露",
				TS:   "2026-12-04T01:01:30Z",
			})
		}
		if i == 95 {
			msgs = append(msgs, superMessage{
				ID:   "m-int-2",
				Role: "thread_to_super",
				Text: "内部回报消息不应泄露",
				TS:   "2026-12-04T01:01:35Z",
			})
		}
	}
	seedSuperStoreV2(t, env.cfg.ThreadsFile, []superSeedThread{{
		Thread: superThread{
			ID:        "t050",
			Title:     "增量拉取测试",
			ReadMsgID: "m-090",
			CreatedAt: "2026-12-04T01:00:00Z",
			UpdatedAt: "2026-12-04T01:02:00Z",
		},
		Messages: msgs,
	}})

	getDetail := func(query, ifNoneMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, testOrigin+testThreadsAPIPath+"/t050"+query, nil)
		req.AddCookie(env.cookie)
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		return rec
	}

	type detailResp struct {
		Thread        superThreadView `json:"thread"`
		MsgTotal      int             `json:"msg_total"`
		TotalMsgCount int             `json:"total_msg_count"`
		MsgStart      int             `json:"msg_start"`
		MsgReturned   int             `json:"msg_returned"`
		HasMore       bool            `json:"has_more"`
		Remaining     int             `json:"remaining"`
		UnreadCount   int             `json:"unread_count"`
		FirstUnreadID string          `json:"first_unread_id"`
		LatestMsgID   string          `json:"latest_msg_id"`
		Incremental   *bool           `json:"incremental"`
		After         string          `json:"after"`
	}

	// 1. ?after=m-090 returns only m-091..m-100 with incremental=true (internal messages filtered out).
	rec := getDetail("?after=m-090", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("after=m-090 status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "内部派单") || strings.Contains(rec.Body.String(), "内部回报") {
		t.Fatalf("after=m-090 leaked internal messages: %s", rec.Body.String())
	}
	var inc detailResp
	if err := json.Unmarshal(rec.Body.Bytes(), &inc); err != nil {
		t.Fatal(err)
	}
	if inc.Incremental == nil || !*inc.Incremental || inc.After != "m-090" ||
		inc.MsgTotal != 100 || inc.TotalMsgCount != 102 || inc.MsgReturned != 10 || inc.MsgStart != 90 ||
		!inc.HasMore || inc.LatestMsgID != "m-100" ||
		len(inc.Thread.Messages) != 10 || inc.Thread.Messages[0].ID != "m-091" || inc.Thread.Messages[9].ID != "m-100" {
		t.Fatalf("unexpected after=m-090 response: %+v", inc)
	}

	// Fast 304 ETag works on ?after=m-090.
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag on ?after=m-090")
	}
	if rec304 := getDetail("?after=m-090", etag); rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
		t.Fatalf("after=m-090 304 got status=%d len=%d", rec304.Code, rec304.Body.Len())
	}

	// 2. ?after=m-100 returns empty messages: [] with incremental=true.
	recEmpty := getDetail("?after=m-100", "")
	if recEmpty.Code != http.StatusOK {
		t.Fatalf("after=m-100 status=%d body=%s", recEmpty.Code, recEmpty.Body.String())
	}
	if !strings.Contains(recEmpty.Body.String(), `"messages":[]`) {
		t.Fatalf("after=m-100 must serialize empty JSON array, got: %s", recEmpty.Body.String())
	}
	var emptyInc detailResp
	if err := json.Unmarshal(recEmpty.Body.Bytes(), &emptyInc); err != nil {
		t.Fatal(err)
	}
	if emptyInc.Incremental == nil || !*emptyInc.Incremental || emptyInc.After != "m-100" ||
		emptyInc.MsgReturned != 0 || len(emptyInc.Thread.Messages) != 0 || emptyInc.MsgTotal != 100 {
		t.Fatalf("unexpected after=m-100 response: %+v", emptyInc)
	}

	// 3. Unknown ?after=m-999 falls back cleanly to latest limit with incremental=false.
	recUnknown := getDetail("?after=m-999", "")
	if recUnknown.Code != http.StatusOK {
		t.Fatalf("after=m-999 status=%d body=%s", recUnknown.Code, recUnknown.Body.String())
	}
	var fbUnknown detailResp
	if err := json.Unmarshal(recUnknown.Body.Bytes(), &fbUnknown); err != nil {
		t.Fatal(err)
	}
	if fbUnknown.Incremental == nil || *fbUnknown.Incremental || fbUnknown.MsgReturned != 40 ||
		len(fbUnknown.Thread.Messages) != 40 || fbUnknown.Thread.Messages[0].ID != "m-061" || fbUnknown.Thread.Messages[39].ID != "m-100" {
		t.Fatalf("unexpected after=m-999 fallback: %+v", fbUnknown)
	}

	// 4. Gap > limit (?after=m-001&limit=40) falls back cleanly to latest 40 with incremental=false.
	recGap := getDetail("?after=m-001&limit=40", "")
	if recGap.Code != http.StatusOK {
		t.Fatalf("after=m-001 gap status=%d body=%s", recGap.Code, recGap.Body.String())
	}
	var fbGap detailResp
	if err := json.Unmarshal(recGap.Body.Bytes(), &fbGap); err != nil {
		t.Fatal(err)
	}
	if fbGap.Incremental == nil || *fbGap.Incremental || fbGap.MsgReturned != 40 ||
		fbGap.Thread.Messages[0].ID != "m-061" || fbGap.Thread.Messages[39].ID != "m-100" {
		t.Fatalf("unexpected gap fallback: %+v", fbGap)
	}

	// 5. Internal message ID passed to ?after= falls back with incremental=false and leaks nothing.
	recInt := getDetail("?after=m-int-1", "")
	if recInt.Code != http.StatusOK {
		t.Fatalf("after=m-int-1 status=%d body=%s", recInt.Code, recInt.Body.String())
	}
	var fbInt detailResp
	if err := json.Unmarshal(recInt.Body.Bytes(), &fbInt); err != nil {
		t.Fatal(err)
	}
	if fbInt.Incremental == nil || *fbInt.Incremental || fbInt.MsgReturned != 40 {
		t.Fatalf("internal after id should fall back with incremental=false: %+v", fbInt)
	}

	// 6. Combining ?after= with before or non-zero offset is rejected (400).
	for _, badQuery := range []string{"?after=m-090&before=m-095", "?after=m-090&offset=5"} {
		if badRec := getDetail(badQuery, ""); badRec.Code != http.StatusBadRequest {
			t.Fatalf("%s status=%d, want 400 (body=%s)", badQuery, badRec.Code, badRec.Body.String())
		}
	}
}

package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestActiveSuperStatusSessionBindingAndCodexTerminalReadings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex"))
	state := filepath.Join(home, "state")
	const sid = "019357c0-0000-7000-8000-000000000001"
	const other = "019357c0-0000-7000-8000-000000000002"
	const ts = "2026-01-02T03:04:05Z"
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		writeAtomicTestFile(t, path, content)
	}
	write(filepath.Join(state, "super-statusline.json"), `{"ctx_pct": 97}`)
	session := filepath.Join(state, "super-session.json")
	write(filepath.Join(state, "super-status", "claude-"+sid+".json"), `{"session_id":"`+other+`","ctx_pct":12,"updated_at":"`+ts+`"}`)
	cfg := Config{SuperHome: home, StatuslineFile: filepath.Join(state, "super-statusline.json")}
	quota := func(etag string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/quota", nil)
		req.Header.Set("If-None-Match", etag)
		rec := httptest.NewRecorder()
		serveSuperQuota(rec, req, cfg)
		return rec
	}
	write(session, `{"kind":"claude","session_id":"`+sid+`"}`)
	missing := quota("")
	if !strings.Contains(missing.Body.String(), `"active_status":null`) {
		t.Fatalf("different session must not supply a snapshot: %s", missing.Body.String())
	}
	write(session, `{"kind":"codex","session_id":"`+sid+`","pane_id":"w1:p1"}`)
	log := filepath.Join(home, "codex", "sessions", "2026", "01", "02", "rollout-test-"+sid+".jsonl")
	write(log, `{"type":"event_msg","timestamp":"`+ts+`","payload":{"type":"token_count","info":{"model_context_window":258400,"last_token_usage":{"total_tokens":98363}},"rate_limits":{"limit_id":"codex","primary":{"window_minutes":300,"used_percent":10}}}}`+"\n")
	write(filepath.Join(state, "last-codex-super-session"), sid+"\n")
	if rec := quota(""); !strings.Contains(rec.Body.String(), `"active_status":null`) {
		t.Fatalf("rollout must not supply a reading: %s", rec.Body.String())
	}

	herdr := filepath.Join(home, "herdr")
	write(herdr, `#!/bin/sh
case "$*" in
  "agent get super") cat "$TEST_AGENT" ;;
  "pane read --source visible --lines 5 w1:p1") cat "$TEST_SCREEN" ;;
  *) exit 1 ;;
esac
`)
	if err := os.Chmod(herdr, 0700); err != nil {
		t.Fatal(err)
	}
	agent, screen := filepath.Join(home, "agent"), filepath.Join(home, "screen")
	t.Setenv("TEST_AGENT", agent)
	t.Setenv("TEST_SCREEN", screen)
	write(agent, `{"result":{"agent":{"agent":"codex","pane_id":"w1:p1"}}}`)
	write(screen, "Context 42% used · weekly 92% left · 258K window\n")
	cfg.Herdr = herdr
	result := quota("")
	var data struct {
		Active *activeSuperStatus `json:"active_status"`
	}
	if err := json.Unmarshal(result.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	if v := data.Active; v == nil || v.Kind != "codex" || v.Source != "terminal" || v.CtxPct == nil || *v.CtxPct != 42 ||
		v.CtxWindow != "258K" || v.Quota5hPct != nil || v.QuotaWeekPct == nil || *v.QuotaWeekPct != 92 ||
		v.QuotaWeekResetMS != nil || v.UpdatedAt != "" {
		t.Fatalf("unexpected terminal status: %s", result.Body.String())
	}
	if strings.Contains(result.Body.String(), sid) || strings.Contains(result.Body.String(), log) {
		t.Fatal("active status exposed a session ID or rollout path")
	}
	if rec := quota(result.Header().Get("ETag")); rec.Code != 304 {
		t.Fatalf("unchanged footer: got %d", rec.Code)
	}
	write(screen, "Context 42% used · weekly 92% left · 258K window\n5h 0% left\n")
	rec := quota(result.Header().Get("ETag"))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"quota_5h_pct":0`) ||
		strings.Contains(rec.Body.String(), `"quota_week_pct"`) || strings.Contains(rec.Body.String(), `"ctx_window"`) {
		t.Fatalf("missing segments must not reuse older footer values: %d %s", rec.Code, rec.Body.String())
	}
	write(agent, `{"result":{"agent":{"agent":"codex","pane_id":"w2:p2"}}}`)
	if rec := quota(""); !strings.Contains(rec.Body.String(), `"active_status":null`) {
		t.Fatalf("a different live pane must not use the saved pane: %s", rec.Body.String())
	}
	write(session, `{"kind":"claude","session_id":"`+other+`"}`)
	if rec := quota(""); !strings.Contains(rec.Body.String(), `"active_status":null`) || strings.Contains(rec.Body.String(), `"codex_quota"`) {
		t.Fatalf("inactive Codex must not read its old session: %s", rec.Body.String())
	}
}

func TestParseCodexTerminalStatus(t *testing.T) {
	status := parseCodexTerminalStatus("model · Context 65% left · 5h 12% left · weekly 0% left · 1.1M window")
	if status == nil || status.Source != "terminal" || status.CtxPct == nil || *status.CtxPct != 35 || status.CtxWindow != "1.1M" ||
		status.Quota5hPct == nil || *status.Quota5hPct != 12 || status.QuotaWeekPct == nil || *status.QuotaWeekPct != 0 {
		t.Fatalf("unexpected footer: %+v", status)
	}
	if got := parseCodexTerminalStatus("the report says weekly 12% left\nContext 101% used · 5h 101% left"); got != nil {
		t.Fatalf("not a valid status line: %+v", got)
	}
}

func TestMultiSuperThreadsQuotaAndAssignEndpoint(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, "state")
	const sid1 = "019357c0-0000-7000-8000-000000000011"
	const sid2 = "019357c0-0000-7000-8000-000000000022"
	const ts = "2026-01-02T03:04:05Z"
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		writeAtomicTestFile(t, path, content)
	}
	write(filepath.Join(home, "super.json"), `{
		"super_agent_name": "super",
		"default_super": "super2",
		"super": {"kind": "claude", "model": "opus", "effort": ""},
		"supers": {"super2": {"kind": "codex", "model": "gpt-6.3-astra", "effort": "medium"}}
	}`)
	write(filepath.Join(state, "super-session.json"), `{"kind":"claude","session_id":"`+sid1+`","pane_id":"w1:p1"}`)
	write(filepath.Join(state, "super-sessions", "super2.json"), `{"kind":"codex","session_id":"`+sid2+`","pane_id":"w2:p2"}`)
	write(filepath.Join(state, "super-status", "claude-"+sid1+".json"), `{"session_id":"`+sid1+`","ctx_pct":55,"updated_at":"`+ts+`"}`)

	herdr := filepath.Join(home, "herdr")
	write(herdr, `#!/bin/sh
case "$*" in
  "agent get super2") printf '%s\n' '{"result":{"agent":{"agent":"codex","pane_id":"w2:p2"}}}' ;;
  "pane read --source visible --lines 5 w2:p2") printf '%s\n' 'Context 20% used · 5h 88% left · weekly 91% left · 258K window' ;;
  *) exit 1 ;;
esac
`)
	if err := os.Chmod(herdr, 0700); err != nil {
		t.Fatal(err)
	}

	threadsFile := filepath.Join(state, "threads.json")
	seedSuperStore(t, threadsFile, []superThread{
		{ID: "t001", Title: "隔离卡", UpdatedAt: "2026-12-06T00:00:00Z", Meta: json.RawMessage(`{"super":"super"}`)},
		{ID: "t002", Title: "默认卡", UpdatedAt: "2026-12-06T00:01:00Z", Meta: json.RawMessage(`{}`)},
	})

	cfg := Config{
		SuperHome:   home,
		ThreadsFile: threadsFile,
		Herdr:       herdr,
		AuthMode:    "none",
		NoDeliver:   true,
	}
	srv, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)

	// 1. /api/quota resolves default Super (super2 Codex via `agent get super2`) + all profiles/statuses.
	qRec := httptest.NewRecorder()
	srv.ServeHTTP(qRec, httptest.NewRequest(http.MethodGet, "/api/quota", nil))
	if qRec.Code != http.StatusOK {
		t.Fatalf("GET /api/quota=%d %s", qRec.Code, qRec.Body.String())
	}
	var qResp struct {
		DefaultSuper  string                        `json:"default_super"`
		SuperProfile  *superProfile                 `json:"super_profile"`
		SuperProfiles []superProfile                `json:"super_profiles"`
		ActiveStatus  *activeSuperStatus            `json:"active_status"`
		SuperStatuses map[string]*activeSuperStatus `json:"super_statuses"`
	}
	if err := json.Unmarshal(qRec.Body.Bytes(), &qResp); err != nil {
		t.Fatal(err)
	}
	if qResp.DefaultSuper != "super2" || qResp.SuperProfile == nil || qResp.SuperProfile.Kind != "codex" || qResp.SuperProfile.Name != "super2" {
		t.Fatalf("unexpected default super profile: %+v", qResp)
	}
	if len(qResp.SuperProfiles) != 2 {
		t.Fatalf("want 2 super_profiles, got %d", len(qResp.SuperProfiles))
	}
	if qResp.ActiveStatus == nil || qResp.ActiveStatus.Kind != "codex" || qResp.ActiveStatus.CtxPct == nil || *qResp.ActiveStatus.CtxPct != 20 {
		t.Fatalf("secondary Codex terminal status failed (agent get super2): %+v", qResp.ActiveStatus)
	}
	if qResp.SuperStatuses["super"] == nil || qResp.SuperStatuses["super"].CtxPct == nil || *qResp.SuperStatuses["super"].CtxPct != 55 {
		t.Fatalf("missing primary claude status in super_statuses: %+v", qResp.SuperStatuses)
	}

	// 2. /api/threads returns super & super_explicit on every card.
	tRec := httptest.NewRecorder()
	srv.ServeHTTP(tRec, httptest.NewRequest(http.MethodGet, "/api/threads", nil))
	if tRec.Code != http.StatusOK {
		t.Fatalf("GET /api/threads=%d %s", tRec.Code, tRec.Body.String())
	}
	var tResp struct {
		DefaultSuper  string                   `json:"default_super"`
		SuperProfiles []superProfile           `json:"super_profiles"`
		Threads       []superThreadSummaryView `json:"threads"`
	}
	if err := json.Unmarshal(tRec.Body.Bytes(), &tResp); err != nil {
		t.Fatal(err)
	}
	byID := map[string]superThreadSummaryView{}
	for _, th := range tResp.Threads {
		byID[th.ID] = th
	}
	if byID["t001"].Super != "super" || !byID["t001"].SuperExplicit {
		t.Fatalf("t001 ownership wrong: %+v", byID["t001"])
	}
	if byID["t002"].Super != "super2" || byID["t002"].SuperExplicit {
		t.Fatalf("t002 ownership wrong: %+v", byID["t002"])
	}

	// 3. POST /api/threads/t002/super pins t002 to `super` without changing updated_at, then clears back to default.
	post := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, testOrigin+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", testOrigin)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}
	badRec := post("/api/threads/t002/super", `{"super":"unknown"}`)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("unknown super must return 400, got %d", badRec.Code)
	}
	assignRec := post("/api/threads/t002/super", `{"super":"super"}`)
	if assignRec.Code != http.StatusOK {
		t.Fatalf("assign super failed: %d %s", assignRec.Code, assignRec.Body.String())
	}
	var assignResp struct {
		Super         string                 `json:"super"`
		SuperExplicit bool                   `json:"super_explicit"`
		Thread        superThreadSummaryView `json:"thread"`
	}
	if err := json.Unmarshal(assignRec.Body.Bytes(), &assignResp); err != nil {
		t.Fatal(err)
	}
	if assignResp.Super != "super" || !assignResp.SuperExplicit || assignResp.Thread.UpdatedAt != "2026-12-06T00:01:00Z" {
		t.Fatalf("unexpected assign response: %+v", assignResp)
	}
	clearRec := post("/api/threads/t002/super", `{"super":""}`)
	if clearRec.Code != http.StatusOK {
		t.Fatalf("clear super failed: %d %s", clearRec.Code, clearRec.Body.String())
	}
	if err := json.Unmarshal(clearRec.Body.Bytes(), &assignResp); err != nil {
		t.Fatal(err)
	}
	if assignResp.Super != "super2" || assignResp.SuperExplicit {
		t.Fatalf("clear super did not restore default_super: %+v", assignResp)
	}
}

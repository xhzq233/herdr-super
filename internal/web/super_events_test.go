package web

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type sseFrame struct {
	event   string
	data    string
	comment string
}

func openSSEStream(t *testing.T, baseURL, path string, cookie *http.Cookie) (*http.Response, <-chan sseFrame, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+path, nil)
	if err != nil {
		cancel()
		t.Fatalf("new SSE request: %v", err)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		cancel()
		t.Fatalf("GET %s: %v", path, err)
	}

	frames := make(chan sseFrame, 32)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(frames)
		br := bufio.NewReader(resp.Body)
		var cur sseFrame
		hasContent := false
		for {
			line, readErr := br.ReadString('\n')
			if readErr != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				if hasContent {
					frames <- cur
					cur = sseFrame{}
					hasContent = false
				}
				continue
			}
			hasContent = true
			switch {
			case strings.HasPrefix(line, ":"):
				cur.comment = strings.TrimSpace(strings.TrimPrefix(line, ":"))
			case strings.HasPrefix(line, "event:"):
				cur.event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				cur.data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			}
		}
	}()

	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			cancel()
			_ = resp.Body.Close()
			client.CloseIdleConnections()
			<-done
		})
	}
	t.Cleanup(cleanup)
	return resp, frames, cleanup
}

func readSSEFrame(t *testing.T, frames <-chan sseFrame, timeout time.Duration) sseFrame {
	t.Helper()
	select {
	case f, ok := <-frames:
		if !ok {
			t.Fatal("SSE stream closed before receiving expected frame")
		}
		return f
	case <-time.After(timeout):
		t.Fatalf("timed out after %v waiting for SSE frame", timeout)
		return sseFrame{}
	}
}

func assertNoSSEFrame(t *testing.T, frames <-chan sseFrame, wait time.Duration) {
	t.Helper()
	select {
	case f, ok := <-frames:
		if ok {
			t.Fatalf("unexpected SSE frame received: %+v", f)
		}
	case <-time.After(wait):
	}
}

func assertShortHexRev(t *testing.T, rev string) {
	t.Helper()
	if len(rev) != 12 {
		t.Fatalf("rev %q length=%d, want 12", rev, len(rev))
	}
	if _, err := hex.DecodeString(rev); err != nil {
		t.Fatalf("rev %q is not valid hex: %v", rev, err)
	}
}

func writeAtomicTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".sse-test-*.tmp")
	if err != nil {
		t.Fatal(err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		t.Fatal(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		t.Fatal(err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		t.Fatal(err)
	}
}

type nonFlushResponseWriter struct {
	header http.Header
	code   int
	body   strings.Builder
}

func (w *nonFlushResponseWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *nonFlushResponseWriter) WriteHeader(statusCode int) {
	w.code = statusCode
}

func (w *nonFlushResponseWriter) Write(p []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.body.Write(p)
}

func TestSuperEventsAuthAndMethod(t *testing.T) {
	env := newSuperTestEnv(t)

	// Unauthenticated requests in form auth mode must fail with 401 on primary and compat routes.
	for _, path := range []string{"/api/events", "/_herdr/super/events"} {
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, testOrigin+path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated GET %s status=%d, want 401", path, rec.Code)
		}
	}

	// Non-GET methods must fail with 405 and Allow: GET.
	for _, method := range []string{http.MethodPost, http.MethodHead, http.MethodPut} {
		req := httptest.NewRequest(method, testOrigin+"/api/events", nil)
		req.AddCookie(env.cookie)
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET" {
			t.Fatalf("%s /api/events status=%d Allow=%q, want 405 GET", method, rec.Code, rec.Header().Get("Allow"))
		}
	}

	// Non-flushable ResponseWriter returns 500 cleanly without starting watcher.
	req := httptest.NewRequest(http.MethodGet, testOrigin+"/api/events", nil)
	req.AddCookie(env.cookie)
	nf := &nonFlushResponseWriter{}
	env.srv.ServeHTTP(nf, req)
	if nf.code != http.StatusInternalServerError {
		t.Fatalf("non-flusher status=%d, want 500", nf.code)
	}
	if env.srv.events.activeWatchers.Load() != 0 {
		t.Fatalf("expected 0 watchers after rejected requests, got %d", env.srv.events.activeWatchers.Load())
	}
}

func TestSuperEventsHelloHeadersAndLazySingleWatcher(t *testing.T) {
	env := newSuperTestEnv(t)
	if env.srv.events.activeWatchers.Load() != 0 {
		t.Fatalf("NewServer must spawn 0 watchers, got %d", env.srv.events.activeWatchers.Load())
	}

	ts := httptest.NewServer(env.srv)
	t.Cleanup(ts.Close)

	// Connect primary /api/events and compat /_herdr/super/events simultaneously.
	resp1, frames1, close1 := openSSEStream(t, ts.URL, "/api/events", env.cookie)
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/events status=%d, want 200", resp1.StatusCode)
	}
	if got := resp1.Header.Get("Content-Type"); got != "text/event-stream; charset=utf-8" {
		t.Fatalf("Content-Type=%q, want text/event-stream; charset=utf-8", got)
	}
	if got := resp1.Header.Get("Cache-Control"); got != "no-cache, no-store, must-revalidate" {
		t.Fatalf("Cache-Control=%q, want no-cache, no-store, must-revalidate", got)
	}
	if got := resp1.Header.Get("Connection"); !strings.EqualFold(got, "keep-alive") {
		t.Fatalf("Connection=%q, want keep-alive", got)
	}
	if got := resp1.Header.Get("X-Accel-Buffering"); got != "no" {
		t.Fatalf("X-Accel-Buffering=%q, want no", got)
	}

	hello1 := readSSEFrame(t, frames1, time.Second)
	if hello1.event != "hello" {
		t.Fatalf("first event=%q, want hello", hello1.event)
	}
	var payload1 superSSEHelloPayload
	if err := json.Unmarshal([]byte(hello1.data), &payload1); err != nil {
		t.Fatalf("unmarshal hello1: %v (%q)", err, hello1.data)
	}
	assertShortHexRev(t, payload1.ThreadsRev)
	assertShortHexRev(t, payload1.QuotaRev)

	if got := env.srv.events.activeWatchers.Load(); got != 1 {
		t.Fatalf("watchers with 1 subscriber=%d, want 1", got)
	}

	// Second subscriber on compat route shares the single watcher goroutine.
	resp2, frames2, close2 := openSSEStream(t, ts.URL, "/_herdr/super/events", env.cookie)
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("GET /_herdr/super/events status=%d, want 200", resp2.StatusCode)
	}
	hello2 := readSSEFrame(t, frames2, time.Second)
	if hello2.event != "hello" {
		t.Fatalf("compat first event=%q, want hello", hello2.event)
	}
	var payload2 superSSEHelloPayload
	if err := json.Unmarshal([]byte(hello2.data), &payload2); err != nil {
		t.Fatalf("unmarshal hello2: %v", err)
	}
	if payload2 != payload1 {
		t.Fatalf("compat hello=%+v, want %+v", payload2, payload1)
	}
	if got := env.srv.events.activeWatchers.Load(); got != 1 {
		t.Fatalf("watchers with 2 subscribers=%d, want 1", got)
	}
	if got := env.srv.events.subscriberCount(); got != 2 {
		t.Fatalf("subscriberCount=%d, want 2", got)
	}

	// Disconnecting one client keeps the single watcher alive.
	close1()
	waitFor(t, func() bool {
		return env.srv.events.subscriberCount() == 1
	})
	if got := env.srv.events.activeWatchers.Load(); got != 1 {
		t.Fatalf("watchers with 1 remaining subscriber=%d, want 1", got)
	}

	// Disconnecting the last client stops the watcher goroutine cleanly.
	close2()
	waitFor(t, func() bool {
		return env.srv.events.subscriberCount() == 0 && env.srv.events.activeWatchers.Load() == 0
	})
}

func TestSuperEventsExternalThreadsAndQuotaChanges(t *testing.T) {
	statuslineFile := ""
	claudeStatuslineFile := ""
	quotaCacheFile := ""
	env := newSuperTestEnv(t, func(cfg *Config) {
		statuslineFile = filepath.Join(cfg.SuperHome, "state", "super-statusline.json")
		claudeStatuslineFile = filepath.Join(cfg.SuperHome, "state", "claude-statusline.json")
		quotaCacheFile = filepath.Join(cfg.SuperHome, "state", "quota-cache.json")
		cfg.StatuslineFile = statuslineFile
		cfg.ClaudeStatuslineFile = claudeStatuslineFile
		cfg.QuotaCacheFile = quotaCacheFile
	})

	ts := httptest.NewServer(env.srv)
	t.Cleanup(ts.Close)

	_, frames, _ := openSSEStream(t, ts.URL, "/api/events", env.cookie)
	hello := readSSEFrame(t, frames, time.Second)
	if hello.event != "hello" {
		t.Fatalf("initial event=%q, want hello", hello.event)
	}
	var initial superSSEHelloPayload
	if err := json.Unmarshal([]byte(hello.data), &initial); err != nil {
		t.Fatal(err)
	}

	// 1. External write to state/threads.json pushes event: threads within < 1s
	//    (using default 300ms poll interval) and does NOT push event: quota.
	start := time.Now()
	seedSuperStore(t, env.cfg.ThreadsFile, []superThread{
		{ID: "t001", Title: "external write", UpdatedAt: "2026-12-06T00:00:00Z"},
	})
	thFrame := readSSEFrame(t, frames, time.Second)
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("external threads write took %v, want < 1s", elapsed)
	}
	if thFrame.event != "threads" {
		t.Fatalf("got event=%q, want threads", thFrame.event)
	}
	var thPayload superSSERevPayload
	if err := json.Unmarshal([]byte(thFrame.data), &thPayload); err != nil {
		t.Fatalf("unmarshal threads event: %v", err)
	}
	assertShortHexRev(t, thPayload.Rev)
	if thPayload.Rev == initial.ThreadsRev {
		t.Fatalf("threads rev did not change: %q", thPayload.Rev)
	}
	assertNoSSEFrame(t, frames, 400*time.Millisecond)

	// 2. External write to super-statusline.json pushes event: quota WITHOUT event: threads.
	writeAtomicTestFile(t, statuslineFile, `{"model":"gemini-2.5-pro","quota_5h_pct":42}`)
	qFrame := readSSEFrame(t, frames, time.Second)
	if qFrame.event != "quota" {
		t.Fatalf("got event=%q, want quota", qFrame.event)
	}
	var qPayload superSSERevPayload
	if err := json.Unmarshal([]byte(qFrame.data), &qPayload); err != nil {
		t.Fatalf("unmarshal quota event: %v", err)
	}
	assertShortHexRev(t, qPayload.Rev)
	if qPayload.Rev == initial.QuotaRev {
		t.Fatalf("quota rev did not change: %q", qPayload.Rev)
	}
	assertNoSSEFrame(t, frames, 400*time.Millisecond)

	// 3. External write to super.json and state/super-session.json also push event: quota only.
	prevQuotaRev := qPayload.Rev
	writeAtomicTestFile(t, filepath.Join(env.superHome, "super.json"), `{"super":{"kind":"agy","model":"gemini-2.5-pro"}}`)
	qFrame2 := readSSEFrame(t, frames, time.Second)
	if qFrame2.event != "quota" {
		t.Fatalf("super.json write emitted %q, want quota", qFrame2.event)
	}
	var qPayload2 superSSERevPayload
	if err := json.Unmarshal([]byte(qFrame2.data), &qPayload2); err != nil {
		t.Fatal(err)
	}
	if qPayload2.Rev == prevQuotaRev {
		t.Fatalf("super.json write did not change quota rev")
	}
	assertNoSSEFrame(t, frames, 400*time.Millisecond)

	writeAtomicTestFile(t, filepath.Join(env.superHome, "state", "super-session.json"), `{"kind":"agy","session_id":"s-1"}`)
	qFrame3 := readSSEFrame(t, frames, time.Second)
	if qFrame3.event != "quota" {
		t.Fatalf("super-session.json write emitted %q, want quota", qFrame3.event)
	}
	assertNoSSEFrame(t, frames, 400*time.Millisecond)
}

func TestSuperEventsLocalPostMutationTriggersImmediateWakeup(t *testing.T) {
	env := newSuperTestEnv(t, func(cfg *Config) {
		applyOfflineDiscovery(t, cfg)
		cfg.Deliver = func(string, string) {}
		cfg.SuperHerdrExec = liveHerdrHook("agy", "idle", "w1:p0")
		cfg.SuperSwitchExec = func(context.Context, []string) ([]byte, error) {
			return []byte(`{"ok":true,"message":"switched"}`), nil
		}
	})
	// Use a very long poll interval so any sub-second delivery proves Notify()
	// woke the watcher immediately instead of waiting for periodic polling.
	env.srv.events.pollInterval = 30 * time.Second

	seedSuperStore(t, env.cfg.ThreadsFile, []superThread{
		{ID: "t001", Title: "pin test", UpdatedAt: "2026-12-06T00:00:00Z"},
	})

	ts := httptest.NewServer(env.srv)
	t.Cleanup(ts.Close)

	_, frames, _ := openSSEStream(t, ts.URL, "/api/events", env.cookie)
	hello := readSSEFrame(t, frames, time.Second)
	if hello.event != "hello" {
		t.Fatalf("initial event=%q, want hello", hello.event)
	}

	// Local POST /api/threads/t001/pin triggers immediate threads hint.
	pinReq := httptest.NewRequest(http.MethodPost, testOrigin+"/api/threads/t001/pin", strings.NewReader(`{"pinned":true}`))
	pinReq.Header.Set("Content-Type", "application/json")
	pinReq.Header.Set("Origin", testOrigin)
	pinReq.AddCookie(env.cookie)
	pinRec := httptest.NewRecorder()
	start := time.Now()
	env.srv.ServeHTTP(pinRec, pinReq)
	if pinRec.Code != http.StatusOK {
		t.Fatalf("POST /api/threads/t001/pin status=%d body=%s", pinRec.Code, pinRec.Body.String())
	}

	pinEvent := readSSEFrame(t, frames, 500*time.Millisecond)
	if pinEvent.event != "threads" {
		t.Fatalf("POST pin event=%q, want threads", pinEvent.event)
	}
	if elapsed := time.Since(start); elapsed >= 500*time.Millisecond {
		t.Fatalf("POST pin SSE wakeup took %v, expected immediate wakeup", elapsed)
	}

	// Local POST /api/threads triggers immediate threads hint.
	createReq := httptest.NewRequest(http.MethodPost, testOrigin+"/api/threads", strings.NewReader(`{"title":"new task","text":"run checks"}`))
	createReq.Header.Set("Content-Type", "application/json")
	createReq.Header.Set("Origin", testOrigin)
	createReq.AddCookie(env.cookie)
	createRec := httptest.NewRecorder()
	env.srv.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/threads status=%d body=%s", createRec.Code, createRec.Body.String())
	}
	createEvent := readSSEFrame(t, frames, 500*time.Millisecond)
	if createEvent.event != "threads" {
		t.Fatalf("POST create event=%q, want threads", createEvent.event)
	}

	// Local POST /api/super/switch triggers immediate quota hint (super.json updated).
	switchReq := httptest.NewRequest(http.MethodPost, testOrigin+"/api/super/switch", strings.NewReader(`{"kind":"agy","model":"gemini-2.5-pro","effort":"high"}`))
	switchReq.Header.Set("Content-Type", "application/json")
	switchReq.Header.Set("Origin", testOrigin)
	switchReq.AddCookie(env.cookie)
	switchRec := httptest.NewRecorder()
	env.srv.ServeHTTP(switchRec, switchReq)
	if switchRec.Code != http.StatusOK {
		t.Fatalf("POST /api/super/switch status=%d body=%s", switchRec.Code, switchRec.Body.String())
	}
	switchEvent := readSSEFrame(t, frames, 500*time.Millisecond)
	if switchEvent.event != "quota" {
		t.Fatalf("POST switch event=%q, want quota", switchEvent.event)
	}
}

func TestSuperEventsHeartbeatAndMaxSubscribers(t *testing.T) {
	env := newSuperTestEnv(t)
	env.srv.events.heartbeatInterval = 30 * time.Millisecond
	env.srv.events.maxSubscribers = 2

	ts := httptest.NewServer(env.srv)
	t.Cleanup(ts.Close)

	_, frames1, close1 := openSSEStream(t, ts.URL, "/api/events", env.cookie)
	hello := readSSEFrame(t, frames1, time.Second)
	if hello.event != "hello" {
		t.Fatalf("first event=%q, want hello", hello.event)
	}

	// Heartbeat `: ping` arrives on short interval.
	ping := readSSEFrame(t, frames1, 500*time.Millisecond)
	if ping.comment != "ping" || ping.event != "" || ping.data != "" {
		t.Fatalf("unexpected heartbeat frame: %+v", ping)
	}

	// Second subscriber succeeds (hits maxSubscribers=2).
	_, frames2, close2 := openSSEStream(t, ts.URL, "/api/events", env.cookie)
	hello2 := readSSEFrame(t, frames2, time.Second)
	if hello2.event != "hello" {
		t.Fatalf("second subscriber first event=%q, want hello", hello2.event)
	}

	// Third subscriber is rejected with 503 + Retry-After: 5.
	req3 := httptest.NewRequest(http.MethodGet, testOrigin+"/api/events", nil)
	req3.AddCookie(env.cookie)
	rec3 := httptest.NewRecorder()
	env.srv.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusServiceUnavailable {
		t.Fatalf("3rd subscriber status=%d, want 503", rec3.Code)
	}
	if ra := rec3.Header().Get("Retry-After"); ra != "5" {
		t.Fatalf("3rd subscriber Retry-After=%q, want 5", ra)
	}

	// After closing one subscriber, another can connect again.
	close1()
	waitFor(t, func() bool {
		return env.srv.events.subscriberCount() == 1
	})
	_, frames3, close3 := openSSEStream(t, ts.URL, "/api/events", env.cookie)
	hello3 := readSSEFrame(t, frames3, time.Second)
	if hello3.event != "hello" {
		t.Fatalf("replacement subscriber first event=%q, want hello", hello3.event)
	}

	close2()
	close3()
	waitFor(t, func() bool {
		return env.srv.events.subscriberCount() == 0 && env.srv.events.activeWatchers.Load() == 0
	})
}

func TestSuperEventsStalledSubscriberDropsOldestWithoutBlocking(t *testing.T) {
	ch := make(chan []byte, superEventSubscriberBuffer)
	for i := 0; i < superEventSubscriberBuffer+5; i++ {
		enqueueSubscriberFrame(ch, formatSSERevEvent("threads", "rev-"+string(rune('a'+i))))
	}
	if len(ch) != superEventSubscriberBuffer {
		t.Fatalf("buffered len=%d, want %d", len(ch), superEventSubscriberBuffer)
	}
	var got []string
	for len(ch) > 0 {
		got = append(got, string(<-ch))
	}
	// Oldest 5 entries (a..e) were dropped; newest entry (m) is preserved.
	if !strings.Contains(got[0], `"rev":"rev-f"`) {
		t.Fatalf("oldest retained frame=%q, want rev-f", got[0])
	}
	if !strings.Contains(got[len(got)-1], `"rev":"rev-m"`) {
		t.Fatalf("newest retained frame=%q, want rev-m", got[len(got)-1])
	}
}

func TestSuperEventsCloseDisconnectsActiveStreamsForCleanShutdown(t *testing.T) {
	env := newSuperTestEnv(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	httpServer := &http.Server{Handler: env.srv}
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- httpServer.Serve(ln)
	}()

	baseURL := "http://" + ln.Addr().String()
	_, frames, _ := openSSEStream(t, baseURL, "/api/events", env.cookie)
	hello := readSSEFrame(t, frames, time.Second)
	if hello.event != "hello" {
		t.Fatalf("initial event=%q, want hello", hello.event)
	}

	// Closing srv.events before httpServer.Shutdown must disconnect the active
	// SSE stream immediately instead of hanging until shutdown timeout.
	start := time.Now()
	env.srv.Close()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("httpServer.Shutdown: %v", err)
	}
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("shutdown with active SSE took %v, expected immediate disconnect", elapsed)
	}
	if env.srv.events.activeWatchers.Load() != 0 {
		t.Fatalf("expected 0 watchers after Close, got %d", env.srv.events.activeWatchers.Load())
	}
	<-serveDone
}

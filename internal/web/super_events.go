package web

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultSuperEventPollInterval      = 300 * time.Millisecond
	defaultSuperEventHeartbeatInterval = 25 * time.Second
	defaultSuperEventMaxSubscribers    = 64
	superEventSubscriberBuffer         = 8
)

var (
	errSuperEventsClosed  = errors.New("event hub closed")
	errSuperEventsTooMany = errors.New("too many event subscribers")
	ssePingFrame          = []byte(": ping\n\n")
)

type superEventRevs struct {
	threads string
	quota   string
}

type superSSEHelloPayload struct {
	ThreadsRev string `json:"threads_rev"`
	QuotaRev   string `json:"quota_rev"`
}

type superSSERevPayload struct {
	Rev string `json:"rev"`
}

type superEventSubscriber struct {
	ch chan []byte
}

// superEventHub manages hint-only Server-Sent Events subscribers for the Super
// board using pure Go stdlib primitives. At most one lazy watcher goroutine
// runs while subscribers are connected; zero background goroutines exist when
// no SSE client is attached.
type superEventHub struct {
	cfg               Config
	pollInterval      time.Duration
	heartbeatInterval time.Duration
	maxSubscribers    int

	mu             sync.Mutex
	closed         bool
	closedCh       chan struct{}
	subscribers    map[*superEventSubscriber]struct{}
	lastRevs       superEventRevs
	watcherStop    chan struct{}
	watcherGen     uint64
	watcherWG      sync.WaitGroup
	activeWatchers atomic.Int32

	wakeCh chan struct{}
}

func newSuperEventHub(cfg Config) *superEventHub {
	return &superEventHub{
		cfg:               cfg,
		pollInterval:      defaultSuperEventPollInterval,
		heartbeatInterval: defaultSuperEventHeartbeatInterval,
		maxSubscribers:    defaultSuperEventMaxSubscribers,
		closedCh:          make(chan struct{}),
		wakeCh:            make(chan struct{}, 1),
	}
}

func hashSuperEventRev(parts ...string) string {
	h := sha256.New()
	var lenBuf [24]byte
	for _, p := range parts {
		b := strconv.AppendInt(lenBuf[:0], int64(len(p)), 10)
		b = append(b, ':')
		_, _ = h.Write(b)
		_, _ = h.Write([]byte(p))
		_, _ = h.Write([]byte{0})
	}
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return fmt.Sprintf("%x", sum[:6])
}

func computeSuperEventRevs(cfg Config) superEventRevs {
	superJSONKey, superSessionKey := superProfileStatKeys(cfg)
	_, activeSource := activeSuperStatusSource(cfg)
	quotaParts := []string{
		"quota",
		statFileKeyString(cfg.StatuslineFile),
		statFileKeyString(cfg.ClaudeStatuslineFile),
		statFileKeyString(cfg.QuotaCacheFile),
		statFileKeyString(activeSource),
		superJSONKey,
		superSessionKey,
	}
	quotaParts = append(quotaParts, allSuperStatusSourceKeys(cfg)...)
	return superEventRevs{
		threads: hashSuperEventRev("threads", statFileKeyString(cfg.ThreadsFile)),
		quota:   hashSuperEventRev(quotaParts...),
	}
}

func formatSSEHello(revs superEventRevs) []byte {
	data, _ := json.Marshal(superSSEHelloPayload{
		ThreadsRev: revs.threads,
		QuotaRev:   revs.quota,
	})
	out := make([]byte, 0, len("event: hello\ndata: \n\n")+len(data))
	out = append(out, "event: hello\ndata: "...)
	out = append(out, data...)
	out = append(out, '\n', '\n')
	return out
}

func formatSSERevEvent(eventName, rev string) []byte {
	data, _ := json.Marshal(superSSERevPayload{Rev: rev})
	out := make([]byte, 0, len("event: \ndata: \n\n")+len(eventName)+len(data))
	out = append(out, "event: "...)
	out = append(out, eventName...)
	out = append(out, "\ndata: "...)
	out = append(out, data...)
	out = append(out, '\n', '\n')
	return out
}

func enqueueSubscriberFrame(ch chan []byte, frame []byte) {
	select {
	case ch <- frame:
		return
	default:
	}
	// Drop the oldest buffered frame so a stalled subscriber never blocks
	// the watcher or healthy subscribers and always sees the latest hint.
	select {
	case <-ch:
	default:
	}
	select {
	case ch <- frame:
	default:
	}
}

func supportsFlush(w http.ResponseWriter) bool {
	for w != nil {
		if _, ok := w.(http.Flusher); ok {
			return true
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return false
		}
		w = u.Unwrap()
	}
	return false
}

// Notify wakes the active watcher goroutine immediately after a local Go
// mutation so connected SSE clients receive revision hints within milliseconds.
func (h *superEventHub) Notify() {
	if h == nil {
		return
	}
	h.mu.Lock()
	active := !h.closed && len(h.subscribers) > 0
	h.mu.Unlock()
	if !active {
		return
	}
	select {
	case h.wakeCh <- struct{}{}:
	default:
	}
}

// Close disconnects all active SSE subscribers and waits for the watcher
// goroutine (if running) to exit. Safe to call multiple times.
func (h *superEventHub) Close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		h.watcherWG.Wait()
		return
	}
	h.closed = true
	close(h.closedCh)
	if h.watcherStop != nil {
		close(h.watcherStop)
		h.watcherStop = nil
	}
	h.watcherGen++
	clear(h.subscribers)
	h.mu.Unlock()

	h.watcherWG.Wait()
}

func (h *superEventHub) subscribe() (*superEventSubscriber, superEventRevs, time.Duration, error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.closed {
		return nil, superEventRevs{}, 0, errSuperEventsClosed
	}
	maxSubs := h.maxSubscribers
	if maxSubs <= 0 {
		maxSubs = defaultSuperEventMaxSubscribers
	}
	if len(h.subscribers) >= maxSubs {
		return nil, superEventRevs{}, 0, errSuperEventsTooMany
	}
	if h.subscribers == nil {
		h.subscribers = make(map[*superEventSubscriber]struct{})
	}
	if len(h.subscribers) == 0 {
		h.lastRevs = computeSuperEventRevs(h.cfg)
		h.watcherGen++
		gen := h.watcherGen
		stopCh := make(chan struct{})
		h.watcherStop = stopCh
		poll := h.pollInterval
		if poll <= 0 {
			poll = defaultSuperEventPollInterval
		}
		h.watcherWG.Add(1)
		h.activeWatchers.Add(1)
		go h.watchLoop(gen, stopCh, poll)
	}
	sub := &superEventSubscriber{
		ch: make(chan []byte, superEventSubscriberBuffer),
	}
	h.subscribers[sub] = struct{}{}
	return sub, h.lastRevs, h.heartbeatInterval, nil
}

func (h *superEventHub) unsubscribe(sub *superEventSubscriber) {
	if h == nil || sub == nil {
		return
	}
	h.mu.Lock()
	if _, ok := h.subscribers[sub]; ok {
		delete(h.subscribers, sub)
		if len(h.subscribers) == 0 && h.watcherStop != nil {
			close(h.watcherStop)
			h.watcherStop = nil
			h.watcherGen++
		}
	}
	h.mu.Unlock()
}

func (h *superEventHub) subscriberCount() int {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	n := len(h.subscribers)
	h.mu.Unlock()
	return n
}

func (h *superEventHub) watchLoop(gen uint64, stopCh <-chan struct{}, pollInterval time.Duration) {
	defer func() {
		h.activeWatchers.Add(-1)
		h.watcherWG.Done()
	}()

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-stopCh:
			return
		case <-h.closedCh:
			return
		case <-ticker.C:
			h.checkAndBroadcast(gen)
		case <-h.wakeCh:
			select {
			case <-stopCh:
				return
			case <-h.closedCh:
				return
			default:
			}
			h.checkAndBroadcast(gen)
		}
	}
}

func (h *superEventHub) checkAndBroadcast(gen uint64) {
	// Stat the fixed files outside the hub lock so filesystem latency never
	// stalls concurrent subscribe/unsubscribe operations.
	next := computeSuperEventRevs(h.cfg)

	h.mu.Lock()
	defer h.mu.Unlock()

	if h.closed || h.watcherGen != gen || len(h.subscribers) == 0 {
		return
	}

	var frames [][]byte
	if next.threads != h.lastRevs.threads {
		h.lastRevs.threads = next.threads
		frames = append(frames, formatSSERevEvent("threads", next.threads))
	}
	if next.quota != h.lastRevs.quota {
		h.lastRevs.quota = next.quota
		frames = append(frames, formatSSERevEvent("quota", next.quota))
	}
	if len(frames) == 0 {
		return
	}

	for sub := range h.subscribers {
		for _, frame := range frames {
			enqueueSubscriberFrame(sub.ch, frame)
		}
	}
}

func (h *superEventHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Allow", "GET")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !supportsFlush(w) {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	sub, initialRevs, heartbeatInterval, err := h.subscribe()
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		if errors.Is(err, errSuperEventsTooMany) {
			w.Header().Set("Retry-After", "5")
			http.Error(w, "too many event subscribers", http.StatusServiceUnavailable)
			return
		}
		http.Error(w, "event stream unavailable", http.StatusServiceUnavailable)
		return
	}
	defer h.unsubscribe(sub)

	hdr := w.Header()
	hdr.Set("Content-Type", "text/event-stream; charset=utf-8")
	hdr.Set("Cache-Control", "no-cache, no-store, must-revalidate")
	hdr.Set("Connection", "keep-alive")
	hdr.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	rc := http.NewResponseController(w)
	if _, err := w.Write(formatSSEHello(initialRevs)); err != nil {
		return
	}
	if err := rc.Flush(); err != nil {
		return
	}

	var heartbeatC <-chan time.Time
	if heartbeatInterval > 0 {
		heartbeat := time.NewTicker(heartbeatInterval)
		defer heartbeat.Stop()
		heartbeatC = heartbeat.C
	}

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-h.closedCh:
			return
		case frame := <-sub.ch:
			if ctx.Err() != nil {
				return
			}
			if _, err := w.Write(frame); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
		case <-heartbeatC:
			if ctx.Err() != nil {
				return
			}
			if _, err := w.Write(ssePingFrame); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
		}
	}
}

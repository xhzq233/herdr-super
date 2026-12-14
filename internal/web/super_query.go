package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	superDefaultDoneLimit = 20
	superMaxDoneLimit     = 500
	superDefaultMsgLimit  = 40
	superMaxMsgLimit      = 500
	superPreviewMaxRunes  = 160
	superGzipMinBytes     = 512
	superGzipLevel        = 4
)

type superThreadPreview struct {
	Who  string `json:"who,omitempty"`
	Text string `json:"text"`
	Role string `json:"role,omitempty"`
}

// superThreadSummaryView is the lightweight list representation returned by
// GET /api/threads (without full message history). It carries every field a
// board card and filter segment need while keeping Meta private.
type superThreadSummaryView struct {
	ID            string              `json:"id"`
	Title         string              `json:"title"`
	Working       bool                `json:"working"`
	Done          bool                `json:"done"`
	Source        string              `json:"source"`
	Summary       string              `json:"summary,omitempty"`
	CreatedAt     string              `json:"created_at"`
	UpdatedAt     string              `json:"updated_at"`
	Pinned        bool                `json:"pinned,omitempty"`
	ReadMsgID     string              `json:"read_msg_id,omitempty"`
	Super         string              `json:"super,omitempty"`
	SuperExplicit bool                `json:"super_explicit,omitempty"`
	Runtime       *superRuntime       `json:"runtime,omitempty"`
	MsgCount      int                 `json:"msg_count"`
	TotalMsgCount int                 `json:"total_msg_count,omitempty"`
	UnreadCount   int                 `json:"unread_count"`
	FirstUnreadID string              `json:"first_unread_id,omitempty"`
	LatestMsgID   string              `json:"latest_msg_id,omitempty"`
	Preview       *superThreadPreview `json:"preview,omitempty"`
	PendingCount  int                 `json:"pending_count,omitempty"`
	FailedCount   int                 `json:"failed_count,omitempty"`
	HasDraft      bool                `json:"has_draft,omitempty"`
}

type superStoreStatKey struct {
	modTimeNano int64
	ctimNano    int64
	size        int64
	ino         uint64
}

func formatSuperStatKey(k superStoreStatKey) string {
	return strconv.FormatInt(k.modTimeNano, 10) + ":" +
		strconv.FormatInt(k.ctimNano, 10) + ":" +
		strconv.FormatInt(k.size, 10) + ":" +
		strconv.FormatUint(k.ino, 10)
}

func statFileKeyString(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return "missing"
	}
	info, err := os.Stat(filepath.Clean(path))
	if err != nil {
		return "missing"
	}
	return formatSuperStatKey(statSuperStoreKey(info))
}

type superPathLoadLock struct {
	mu   sync.Mutex
	refs int
}

// superPathCoalescer serializes cache-miss reloads per clean file path so
// concurrent readers share a single LOCK_SH + JSON parse instead of stampeding.
type superPathCoalescer struct {
	mu    sync.Mutex
	locks map[string]*superPathLoadLock
}

func (c *superPathCoalescer) lock(cleanPath string) func() {
	c.mu.Lock()
	if c.locks == nil {
		c.locks = map[string]*superPathLoadLock{}
	}
	l := c.locks[cleanPath]
	if l == nil {
		l = &superPathLoadLock{}
		c.locks[cleanPath] = l
	}
	l.refs++
	c.mu.Unlock()

	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		c.mu.Lock()
		l.refs--
		if l.refs == 0 && c.locks[cleanPath] == l {
			delete(c.locks, cleanPath)
		}
		c.mu.Unlock()
	}
}

type superStoreCacheEntry struct {
	exists             bool
	key                superStoreStatKey
	statKeyStr         string
	store              superStore
	updatedAt          string
	sortedThreads      []superThread
	runtimes           map[string]*superRuntime
	threadSupers       map[string]string
	counts             superCounts
	hasPendingDelivery bool
}

var (
	superStoreCacheMu       sync.RWMutex
	superStoreCache         = map[string]*superStoreCacheEntry{}
	superStoreLoadCoalescer = &superPathCoalescer{}
)

func statSuperStoreKey(info os.FileInfo) superStoreStatKey {
	return superStoreStatKey{
		modTimeNano: info.ModTime().UnixNano(),
		ctimNano:    fileCtimeNano(info),
		size:        info.Size(),
		ino:         fileIno(info),
	}
}

func invalidateSuperStoreCache(dataPath string) {
	clean := filepath.Clean(dataPath)
	superStoreCacheMu.Lock()
	delete(superStoreCache, clean)
	superStoreCacheMu.Unlock()
}

func storeRevisionTimestamp(store superStore, info os.FileInfo) string {
	latest := ""
	for _, th := range store.Threads {
		if th.UpdatedAt > latest {
			latest = th.UpdatedAt
		}
	}
	if latest != "" {
		return latest
	}
	if info != nil {
		return info.ModTime().UTC().Format(time.RFC3339)
	}
	return ""
}

func buildSuperStoreCacheEntry(store superStore, info os.FileInfo) *superStoreCacheEntry {
	if store.Threads == nil {
		store.Threads = []superThread{}
	}
	sorted := sortSuperThreadsForDisplay(store.Threads)
	counts := computeSuperCounts(sorted)
	runtimes := make(map[string]*superRuntime, len(store.Threads))
	threadSupers := make(map[string]string)
	hasPending := false
	for _, th := range store.Threads {
		if rt := superRuntimeFromMeta(th.Meta); rt != nil {
			runtimes[th.ID] = rt
		}
		if sup := superThreadSuperFromMeta(th.Meta); sup != "" {
			threadSupers[th.ID] = sup
		}
		if len(th.PendingMsgs) > 0 || th.PendingCount > 0 {
			hasPending = true
		}
	}
	entry := &superStoreCacheEntry{
		store:              store,
		updatedAt:          storeRevisionTimestamp(store, info),
		sortedThreads:      sorted,
		runtimes:           runtimes,
		threadSupers:       threadSupers,
		counts:             counts,
		hasPendingDelivery: hasPending,
	}
	if info != nil {
		entry.exists = true
		entry.key = statSuperStoreKey(info)
		entry.statKeyStr = formatSuperStatKey(entry.key)
	} else {
		entry.statKeyStr = "missing"
	}
	return entry
}

func emptySuperStoreCacheEntry() *superStoreCacheEntry {
	return &superStoreCacheEntry{
		exists:        false,
		statKeyStr:    "missing",
		store:         superStore{Version: superStoreVersion, NextID: 1, Threads: []superThread{}},
		sortedThreads: []superThread{},
		runtimes:      map[string]*superRuntime{},
		threadSupers:  map[string]string{},
	}
}

func putSuperStoreCacheEntry(clean string, entry *superStoreCacheEntry) {
	superStoreCacheMu.Lock()
	if len(superStoreCache) > 64 {
		// Prevent unbounded growth across temporary paths in long-running tests.
		superStoreCache = map[string]*superStoreCacheEntry{}
	}
	superStoreCache[clean] = entry
	superStoreCacheMu.Unlock()
}

func populateSuperStoreCache(dataPath string, store superStore, info os.FileInfo) {
	if info == nil {
		invalidateSuperStoreCache(dataPath)
		return
	}
	clean := filepath.Clean(dataPath)
	cloned := store
	if len(store.Threads) > 0 {
		cloned.Threads = make([]superThread, len(store.Threads))
		for i, th := range store.Threads {
			if len(th.Reports) > 0 {
				rep := make([]string, len(th.Reports))
				copy(rep, th.Reports)
				th.Reports = rep
			} else if th.Reports == nil {
				th.Reports = []string{}
			}
			if len(th.PendingMsgs) > 0 {
				pm := make([]superPendingMsg, len(th.PendingMsgs))
				copy(pm, th.PendingMsgs)
				th.PendingMsgs = pm
			}
			cloned.Threads[i] = th
		}
	} else {
		cloned.Threads = []superThread{}
	}
	putSuperStoreCacheEntry(clean, buildSuperStoreCacheEntry(cloned, info))
}

// loadSuperStoreEntryCached serves precomputed read-only snapshots of
// threads.json from memory when (mtime, ctime, size, inode) is unchanged, with
// per-path reload coalescing to prevent cache-miss stampedes.
func loadSuperStoreEntryCached(dataPath string) (*superStoreCacheEntry, error) {
	clean := filepath.Clean(dataPath)
	info, err := os.Stat(clean)
	if err != nil {
		if os.IsNotExist(err) {
			invalidateSuperStoreCache(clean)
			return emptySuperStoreCacheEntry(), nil
		}
		return nil, err
	}
	key := statSuperStoreKey(info)

	superStoreCacheMu.RLock()
	if entry, ok := superStoreCache[clean]; ok && entry.key == key {
		superStoreCacheMu.RUnlock()
		return entry, nil
	}
	superStoreCacheMu.RUnlock()

	unlock := superStoreLoadCoalescer.lock(clean)
	defer unlock()

	info, err = os.Stat(clean)
	if err != nil {
		if os.IsNotExist(err) {
			invalidateSuperStoreCache(clean)
			return emptySuperStoreCacheEntry(), nil
		}
		return nil, err
	}
	key = statSuperStoreKey(info)
	superStoreCacheMu.RLock()
	if entry, ok := superStoreCache[clean]; ok && entry.key == key {
		superStoreCacheMu.RUnlock()
		return entry, nil
	}
	superStoreCacheMu.RUnlock()

	var loaded *superStoreCacheEntry
	err = withSuperStoreLock(clean, false, func() error {
		st, statErr := os.Stat(clean)
		if statErr != nil {
			if os.IsNotExist(statErr) {
				invalidateSuperStoreCache(clean)
				loaded = emptySuperStoreCacheEntry()
				return nil
			}
			return statErr
		}
		finalKey := statSuperStoreKey(st)
		superStoreCacheMu.RLock()
		if entry, ok := superStoreCache[clean]; ok && entry.key == finalKey {
			loaded = entry
			superStoreCacheMu.RUnlock()
			return nil
		}
		superStoreCacheMu.RUnlock()

		store, readErr := readSuperStoreUnlocked(clean)
		if readErr != nil {
			return readErr
		}
		loaded = buildSuperStoreCacheEntry(store, st)
		putSuperStoreCacheEntry(clean, loaded)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return loaded, nil
}

// loadSuperStoreCached serves read-only snapshots of threads.json from memory
// when (mtime, ctime, size, inode) is unchanged. All writers replace the file
// atomically via tempfile + rename, so any new version gets a fresh inode/mtime.
func loadSuperStoreCached(dataPath string) (superStore, string, error) {
	entry, err := loadSuperStoreEntryCached(dataPath)
	if err != nil {
		return superStore{}, "", err
	}
	return entry.store, entry.updatedAt, nil
}

var (
	superPreviewHeadingRe = regexp.MustCompile(`(?m)^\s{0,3}(?:#{1,6}\s+|>\s?|[-*+]\s+(?:\[[ xX]\]\s+)?)`)
	superPreviewFenceRe   = regexp.MustCompile("(?m)```[\\w+-]*|~~~")
	superPreviewImgRe     = regexp.MustCompile(`!\[([^\]\n]*)\]\([^)\n]*\)`)
	superPreviewLinkRe    = regexp.MustCompile(`\[([^\]\n]+)\]\([^)\s]+\)`)
	superPreviewInlineRe  = regexp.MustCompile("(\\*\\*|__|~~|`)")
)

func stripSuperPreviewMarkdown(text string) string {
	s := superPreviewHeadingRe.ReplaceAllString(text, "")
	s = superPreviewFenceRe.ReplaceAllString(s, "")
	s = superPreviewImgRe.ReplaceAllStringFunc(s, func(match string) string {
		sub := superPreviewImgRe.FindStringSubmatch(match)
		if len(sub) >= 2 && strings.TrimSpace(sub[1]) != "" {
			return "[图片] " + strings.TrimSpace(sub[1])
		}
		return "[图片]"
	})
	s = superPreviewLinkRe.ReplaceAllString(s, "$1")
	s = superPreviewInlineRe.ReplaceAllString(s, "")
	return s
}

func stripSuperPreviewImages(text string) string {
	return superPreviewImgRe.ReplaceAllString(text, "[图片]")
}

func compactSuperPreviewText(text string) string {
	collapsed := strings.Join(strings.Fields(text), " ")
	if collapsed == "" {
		return ""
	}
	runes := []rune(collapsed)
	if len(runes) <= superPreviewMaxRunes {
		return collapsed
	}
	return string(runes[:superPreviewMaxRunes]) + "…"
}

func superThreadLatestPreview(summary string, visible []superMessage) *superThreadPreview {
	for i := len(visible) - 1; i >= 0; i-- {
		m := visible[i]
		raw := strings.TrimSpace(m.Text)
		if raw == "" {
			continue
		}
		switch m.Role {
		case "incoming":
			text := compactSuperPreviewText(stripSuperPreviewImages(raw))
			return &superThreadPreview{
				Who:  strings.TrimSpace(m.Sender),
				Text: text,
				Role: "incoming",
			}
		case "user":
			text := compactSuperPreviewText(stripSuperPreviewImages(raw))
			return &superThreadPreview{
				Who:  "我",
				Text: text,
				Role: "user",
			}
		default:
			text := compactSuperPreviewText(stripSuperPreviewMarkdown(raw))
			return &superThreadPreview{
				Text: text,
				Role: "super",
			}
		}
	}
	if sum := compactSuperPreviewText(strings.TrimSpace(summary)); sum != "" {
		return &superThreadPreview{Text: sum, Role: "super"}
	}
	return nil
}

func superThreadLatestMsgID(messages []superMessage) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].ID != "" {
			return messages[i].ID
		}
	}
	return ""
}

func superThreadHasDraft(threadDraft string, visible []superMessage) bool {
	for i := len(visible) - 1; i >= 0; i-- {
		m := visible[i]
		if m.Role == "user" {
			return false
		}
		if m.Role != "incoming" && strings.TrimSpace(m.Draft) != "" {
			return true
		}
	}
	return strings.TrimSpace(threadDraft) != ""
}

func publicSuperThreadSummaryWithRuntime(th superThread, rt *superRuntime, now time.Time) superThreadSummaryView {
	pending, failed := superThreadDeliveryCounts(th, now)
	preview := th.Preview
	if preview == nil {
		if sum := compactSuperPreviewText(strings.TrimSpace(th.Summary)); sum != "" {
			preview = &superThreadPreview{Text: sum, Role: "super"}
		}
	}
	hasDraft := th.HasDraft
	if !hasDraft && th.MsgCount == 0 && strings.TrimSpace(th.Draft) != "" {
		hasDraft = true
	}
	return superThreadSummaryView{
		ID:            th.ID,
		Title:         th.Title,
		Working:       th.Working,
		Done:          th.Done,
		Source:        th.Source,
		Summary:       th.Summary,
		CreatedAt:     th.CreatedAt,
		UpdatedAt:     th.UpdatedAt,
		Pinned:        th.Pinned,
		ReadMsgID:     th.ReadMsgID,
		Runtime:       rt,
		MsgCount:      th.MsgCount,
		TotalMsgCount: th.TotalMsgCount,
		UnreadCount:   superUnreadCount(th),
		FirstUnreadID: th.FirstUnreadID,
		LatestMsgID:   th.LatestMsgID,
		Preview:       preview,
		PendingCount:  pending,
		FailedCount:   failed,
		HasDraft:      hasDraft,
	}
}

func publicSuperThreadSummary(th superThread, now time.Time) superThreadSummaryView {
	return publicSuperThreadSummaryWithRuntime(th, superRuntimeFromMeta(th.Meta), now)
}

func publicSuperThreadSummaries(threads []superThread, now time.Time) []superThreadSummaryView {
	out := make([]superThreadSummaryView, len(threads))
	for i, th := range threads {
		out[i] = publicSuperThreadSummary(th, now)
	}
	return out
}

func applySuperOwnershipSummary(view *superThreadSummaryView, routing superRoutingState, threadID, metaSuper string) {
	superName, explicit := resolveThreadSuperFromState(routing, threadID, metaSuper)
	if routing.MultiSuper || explicit {
		view.Super = superName
		view.SuperExplicit = explicit
	}
}

func applySuperOwnershipView(view *superThreadView, routing superRoutingState, threadID, metaSuper string) {
	superName, explicit := resolveThreadSuperFromState(routing, threadID, metaSuper)
	if routing.MultiSuper || explicit {
		view.Super = superName
		view.SuperExplicit = explicit
	}
}

func publicSuperThreadSummaryWithRouting(th superThread, routing superRoutingState, now time.Time) superThreadSummaryView {
	view := publicSuperThreadSummary(th, now)
	applySuperOwnershipSummary(&view, routing, th.ID, superThreadSuperFromMeta(th.Meta))
	return view
}

func publicSuperThreadSummariesWithRuntimes(threads []superThread, runtimes map[string]*superRuntime, now time.Time) []superThreadSummaryView {
	out := make([]superThreadSummaryView, len(threads))
	for i, th := range threads {
		out[i] = publicSuperThreadSummaryWithRuntime(th, runtimes[th.ID], now)
	}
	return out
}

func publicSuperThreadSummariesWithRouting(threads []superThread, runtimes map[string]*superRuntime, threadSupers map[string]string, routing superRoutingState, now time.Time) []superThreadSummaryView {
	out := make([]superThreadSummaryView, len(threads))
	for i, th := range threads {
		view := publicSuperThreadSummaryWithRuntime(th, runtimes[th.ID], now)
		applySuperOwnershipSummary(&view, routing, th.ID, threadSupers[th.ID])
		out[i] = view
	}
	return out
}

var superGzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, superGzipLevel)
		return w
	},
}

func gzipSuperJSON(raw []byte) ([]byte, bool) {
	if len(raw) < superGzipMinBytes {
		return raw, false
	}
	gz, _ := superGzipWriterPool.Get().(*gzip.Writer)
	if gz == nil {
		var err error
		gz, err = gzip.NewWriterLevel(io.Discard, superGzipLevel)
		if err != nil {
			return raw, false
		}
	}
	var buf bytes.Buffer
	buf.Grow(len(raw) / 2)
	gz.Reset(&buf)
	_, wErr := gz.Write(raw)
	cErr := gz.Close()
	gz.Reset(io.Discard)
	superGzipWriterPool.Put(gz)
	if wErr != nil || cErr != nil {
		return raw, false
	}
	return buf.Bytes(), true
}

func hashSuperETag(parts ...string) string {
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
	return fmt.Sprintf(`"%x"`, sum[:12])
}

func maybeWriteSuperNotModified(w http.ResponseWriter, r *http.Request, etag string) bool {
	if etag == "" || !etagMatches(r.Header.Get("If-None-Match"), etag) {
		return false
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("Vary", "Accept-Encoding")
	w.Header().Set("ETag", etag)
	w.WriteHeader(http.StatusNotModified)
	return true
}

func writeSuperJSONBytes(w http.ResponseWriter, r *http.Request, etag string, raw []byte) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("Vary", "Accept-Encoding")
	w.Header().Set("ETag", etag)

	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	out := raw
	if acceptsGzip(r.Header.Get("Accept-Encoding")) {
		if gzOut, ok := gzipSuperJSON(raw); ok {
			w.Header().Set("Content-Encoding", "gzip")
			out = gzOut
		}
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(out)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(out)
	}
}

func writeSuperJSONWithFastETag(w http.ResponseWriter, r *http.Request, fastETag string, build func() (any, error)) {
	if fastETag != "" && maybeWriteSuperNotModified(w, r, fastETag) {
		return
	}
	payload, err := build()
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "无法读取看板数据", http.StatusInternalServerError)
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "序列化看板数据失败", http.StatusInternalServerError)
		return
	}
	etag := fastETag
	if etag == "" {
		sum := sha256.Sum256(raw)
		etag = fmt.Sprintf(`"%x"`, sum[:12])
	}
	writeSuperJSONBytes(w, r, etag, raw)
}

func writeSuperJSON(w http.ResponseWriter, r *http.Request, payload any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "序列化看板数据失败", http.StatusInternalServerError)
		return
	}
	sum := sha256.Sum256(raw)
	etag := fmt.Sprintf(`"%x"`, sum[:12])
	writeSuperJSONBytes(w, r, etag, raw)
}

func writeSuperActionJSON(w http.ResponseWriter, r *http.Request, statusCode int, payload any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "序列化看板数据失败", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Accept-Encoding")
	out := raw
	if acceptsGzip(r.Header.Get("Accept-Encoding")) {
		if gzOut, ok := gzipSuperJSON(raw); ok {
			w.Header().Set("Content-Encoding", "gzip")
			out = gzOut
		}
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(out)))
	w.WriteHeader(statusCode)
	if r.Method != http.MethodHead {
		_, _ = w.Write(out)
	}
}

func parseSuperIntQuery(r *http.Request, name string, def, minVal, maxVal int) (int, bool) {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return def, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < minVal {
		return 0, false
	}
	if n > maxVal {
		n = maxVal
	}
	return n, true
}

func parseSuperIncludeIDs(raw string) map[string]bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	out := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		id := strings.TrimSpace(part)
		if id != "" && superThreadIDPattern.MatchString(id) {
			out[id] = true
			if len(out) >= 8 {
				break
			}
		}
	}
	return out
}

func isSuperPriorityThread(th superThread) bool {
	return !th.Done || th.Working || th.Pinned || superUnreadCount(th) > 0
}

func sortSuperPinnedFirst(threads []superThread) []superThread {
	out := make([]superThread, len(threads))
	copy(out, threads)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Pinned != out[j].Pinned {
			return out[i].Pinned
		}
		return out[i].UpdatedAt > out[j].UpdatedAt
	})
	return out
}

// serveSuperCounts serves GET /api/counts for lightweight background unread
// badge polling (~150 B instead of the full thread list).
func serveSuperCounts(w http.ResponseWriter, r *http.Request, cfg Config) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	entry, err := loadSuperStoreEntryCached(cfg.ThreadsFile)
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "无法读取看板数据", http.StatusInternalServerError)
		return
	}
	c := entry.counts
	fastETag := hashSuperETag(
		"counts",
		entry.statKeyStr,
		entry.updatedAt,
		strconv.Itoa(c.Active),
		strconv.Itoa(c.Working),
		strconv.Itoa(c.Done),
		strconv.Itoa(c.Total),
		strconv.Itoa(c.Unread),
	)
	writeSuperJSONWithFastETag(w, r, fastETag, func() (any, error) {
		return map[string]any{
			"counts":     c,
			"updated_at": entry.updatedAt,
		}, nil
	})
}

// serveSuperThreadDetail serves GET /api/threads/{id} with reverse message
// pagination (default latest 40 messages, ?limit=N&before=m-xxx or ?offset=N)
// and forward incremental fetch (?after=m-xxx&limit=N).
func serveSuperThreadDetail(w http.ResponseWriter, r *http.Request, cfg Config, threadID string) {
	if !superThreadIDPattern.MatchString(threadID) {
		w.Header().Set("Cache-Control", "no-store")
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	limit, ok := parseSuperIntQuery(r, "limit", superDefaultMsgLimit, 1, superMaxMsgLimit)
	if !ok {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "limit 参数不合法", http.StatusBadRequest)
		return
	}
	offset, ok := parseSuperIntQuery(r, "offset", 0, 0, 1000000)
	if !ok {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "offset 参数不合法", http.StatusBadRequest)
		return
	}
	before := strings.TrimSpace(r.URL.Query().Get("before"))
	after := strings.TrimSpace(r.URL.Query().Get("after"))
	if after != "" && (before != "" || offset > 0) {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "after 参数不能与 before 或 offset 同时使用", http.StatusBadRequest)
		return
	}

	storeEntry, err := loadSuperStoreEntryCached(cfg.ThreadsFile)
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "无法读取看板数据", http.StatusInternalServerError)
		return
	}
	idx := findSuperThreadIndex(storeEntry.store.Threads, threadID)
	if idx < 0 {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "未找到对应的 Thread", http.StatusNotFound)
		return
	}
	target := storeEntry.store.Threads[idx]

	msgPath := superThreadMessagesPath(cfg.ThreadsFile, target.ID)
	msgEntry, msgErr := loadSuperMessagesEntryCached(msgPath)
	if msgErr != nil {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "无法读取看板消息", http.StatusInternalServerError)
		return
	}

	visibleRaw := msgEntry.visible
	total := len(visibleRaw)
	totalAll := len(msgEntry.doc.Messages)

	var (
		start       int
		end         int
		incremental bool
		useAfter    bool
	)
	if after != "" {
		useAfter = true
		if aIdx, found := msgEntry.indexByID[after]; found && total-(aIdx+1) <= limit {
			incremental = true
			start = aIdx + 1
			end = total
		} else {
			incremental = false
			end = total
			start = end - limit
			if start < 0 {
				start = 0
			}
		}
	} else {
		end = total
		if before != "" {
			bIdx, found := msgEntry.indexByID[before]
			if !found {
				w.Header().Set("Cache-Control", "no-store")
				http.Error(w, "该 Thread 中没有 before 指定的消息", http.StatusBadRequest)
				return
			}
			end = bIdx
		} else if offset > 0 {
			end = total - offset
			if end < 0 {
				end = 0
			}
		}
		start = end - limit
		if start < 0 {
			start = 0
		}
	}

	staleBucket := "0"
	if msgEntry.hasPendingUndelivered {
		staleBucket = strconv.FormatInt(time.Now().Unix()/60, 10)
	}
	superJSONKey, superSessionKey := superProfileStatKeys(cfg)
	fastETag := hashSuperETag(
		"detail",
		storeEntry.statKeyStr,
		target.ID,
		msgEntry.statKeyStr,
		superJSONKey,
		superSessionKey,
		strconv.Itoa(limit),
		strconv.Itoa(offset),
		before,
		after,
		staleBucket,
	)

	writeSuperJSONWithFastETag(w, r, fastETag, func() (any, error) {
		now := time.Now()
		routing := readSuperRoutingState(cfg)
		sliced := publicSuperMessages(visibleRaw[start:end], now)
		if len(sliced) == 0 {
			sliced = []superMessage{}
		}

		reports := target.Reports
		if reports == nil {
			reports = []string{}
		}
		view := superThreadView{
			ID:        target.ID,
			Title:     target.Title,
			Working:   target.Working,
			Done:      target.Done,
			Source:    target.Source,
			Summary:   target.Summary,
			Draft:     target.Draft,
			Reports:   reports,
			Messages:  sliced,
			CreatedAt: target.CreatedAt,
			UpdatedAt: target.UpdatedAt,
			Pinned:    target.Pinned,
			ReadMsgID: target.ReadMsgID,
			Runtime:   storeEntry.runtimes[target.ID],
		}
		applySuperOwnershipView(&view, routing, target.ID, storeEntry.threadSupers[target.ID])

		nextBefore := ""
		if start > 0 && len(sliced) > 0 {
			nextBefore = sliced[0].ID
		}
		unreadCount, firstUnreadID := computeVisibleSuperUnreadWithIndex(visibleRaw, msgEntry.indexByID, target.ReadMsgID)

		resp := map[string]any{
			"thread":          view,
			"msg_total":       total,
			"total_msg_count": totalAll,
			"msg_start":       start,
			"msg_returned":    len(sliced),
			"has_more":        start > 0,
			"remaining":       start,
			"next_before":     nextBefore,
			"unread_count":    unreadCount,
			"first_unread_id": firstUnreadID,
			"latest_msg_id":   superThreadLatestMsgID(visibleRaw),
		}
		if routing.MultiSuper {
			resp["super_profiles"] = routing.Profiles
			resp["default_super"] = routing.DefaultSuper
			if len(routing.Routes) > 0 {
				resp["super_routes"] = routing.Routes
			}
		}
		if useAfter {
			resp["incremental"] = incremental
			resp["after"] = after
		}
		return resp, nil
	})
}

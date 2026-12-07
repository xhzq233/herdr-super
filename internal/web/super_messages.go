package web

import (
	"bytes"
	"container/list"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	superStoreVersion    = 2
	superMessagesVersion = 1
)

var (
	superMessagesCacheMaxEntries = 256
	superMessagesCacheMaxBytes   = int64(48 << 20)
)

// superMessagesFile is the on-disk schema of threads/<tid>.d/messages.json.
// It stores the full 4-role chronological message stream for a single Thread.
type superMessagesFile struct {
	Version  int            `json:"version"`
	ThreadID string         `json:"thread_id"`
	NextSeq  int            `json:"next_seq"`
	Messages []superMessage `json:"messages"`
}

// superPendingMsg records an undelivered user message without a recorded
// delivery_error in the lightweight state/threads.json index so GET /api/threads
// can evaluate superDeliverStale purely from the index without reading messages.json.
type superPendingMsg struct {
	ID        string `json:"id"`
	TS        string `json:"ts"`
	RetriedAt string `json:"retried_at,omitempty"`
}

type superMessagesCacheEntry struct {
	path                  string
	exists                bool
	key                   superStoreStatKey
	statKeyStr            string
	doc                   superMessagesFile
	visible               []superMessage
	indexByID             map[string]int
	hasPendingUndelivered bool
	approxBytes           int64
}

type superMessagesLRU struct {
	mu         sync.Mutex
	byPath     map[string]*list.Element
	order      *list.List // front = MRU, back = LRU
	totalBytes int64
}

func newSuperMessagesLRU() *superMessagesLRU {
	return &superMessagesLRU{
		byPath: map[string]*list.Element{},
		order:  list.New(),
	}
}

func (c *superMessagesLRU) get(clean string, key superStoreStatKey) (*superMessagesCacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.byPath[clean]; ok {
		entry := el.Value.(*superMessagesCacheEntry)
		if entry.key == key {
			c.order.MoveToFront(el)
			return entry, true
		}
	}
	return nil, false
}

func (c *superMessagesLRU) put(clean string, entry *superMessagesCacheEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	maxEntries := superMessagesCacheMaxEntries
	maxBytes := superMessagesCacheMaxBytes

	if maxBytes > 0 && entry.approxBytes > maxBytes {
		// Oversized single file: don't evict the working set or exceed the byte budget.
		if oldEl, ok := c.byPath[clean]; ok {
			old := oldEl.Value.(*superMessagesCacheEntry)
			c.totalBytes -= old.approxBytes
			c.order.Remove(oldEl)
			delete(c.byPath, clean)
		}
		return
	}

	if el, ok := c.byPath[clean]; ok {
		old := el.Value.(*superMessagesCacheEntry)
		c.totalBytes -= old.approxBytes
		el.Value = entry
		c.totalBytes += entry.approxBytes
		c.order.MoveToFront(el)
	} else {
		el = c.order.PushFront(entry)
		c.byPath[clean] = el
		c.totalBytes += entry.approxBytes
	}

	for (maxEntries > 0 && c.order.Len() > maxEntries) || (maxBytes > 0 && c.totalBytes > maxBytes) {
		back := c.order.Back()
		if back == nil {
			break
		}
		old := back.Value.(*superMessagesCacheEntry)
		c.totalBytes -= old.approxBytes
		c.order.Remove(back)
		delete(c.byPath, old.path)
	}
	if c.totalBytes < 0 {
		c.totalBytes = 0
	}
}

func (c *superMessagesLRU) delete(clean string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.byPath[clean]; ok {
		old := el.Value.(*superMessagesCacheEntry)
		c.totalBytes -= old.approxBytes
		if c.totalBytes < 0 {
			c.totalBytes = 0
		}
		c.order.Remove(el)
		delete(c.byPath, clean)
	}
}

func (c *superMessagesLRU) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.byPath = map[string]*list.Element{}
	c.order.Init()
	c.totalBytes = 0
}

func (c *superMessagesLRU) stats() (entries int, bytes int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len(), c.totalBytes
}

func (c *superMessagesLRU) has(clean string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.byPath[clean]
	return ok
}

var (
	superMessagesCache         = newSuperMessagesLRU()
	superMessagesLoadCoalescer = &superPathCoalescer{}
)

// superThreadMessagesPath resolves the per-thread messages.json path corresponding
// to threadsFile, matching lib/thread_store.py:threads_root_for.
func superThreadMessagesPath(threadsFile, threadID string) string {
	clean := filepath.Clean(threadsFile)
	parent := filepath.Dir(clean)
	if filepath.Base(parent) == "state" {
		return filepath.Join(filepath.Dir(parent), "threads", threadID+".d", "messages.json")
	}
	return filepath.Join(parent, "threads", threadID+".d", "messages.json")
}

// withSuperMessagesLock acquires an advisory flock on msgPath + ".lock".
// Lock ordering rule (deadlock-free across Go and Python): whenever modifying
// both threads.json and messages.json, ALWAYS acquire withSuperStoreLock FIRST,
// then withSuperMessagesLock SECOND.
func withSuperMessagesLock(msgPath string, exclusive bool, fn func() error) error {
	parent := filepath.Dir(msgPath)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return fmt.Errorf("create thread messages dir: %w", err)
	}
	lockPath := msgPath + ".lock"
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open messages lock: %w", err)
	}
	defer lockFile.Close()

	if err := flockFile(lockFile.Fd(), exclusive); err != nil {
		return fmt.Errorf("acquire messages lock: %w", err)
	}
	defer func() {
		_ = funlockFile(lockFile.Fd())
	}()
	return fn()
}

func maxSuperMessageNum(messages []superMessage) int {
	maxNum := 0
	for _, m := range messages {
		if match := superMsgIDPattern.FindStringSubmatch(m.ID); len(match) == 2 {
			if n, err := strconv.Atoi(match[1]); err == nil && n > maxNum {
				maxNum = n
			}
		}
	}
	return maxNum
}

func nextSuperMessageIDFromDoc(doc *superMessagesFile) string {
	seq := max(maxSuperMessageNum(doc.Messages)+1, max(doc.NextSeq, 1))
	doc.NextSeq = seq + 1
	return fmt.Sprintf("m-%03d", seq)
}

func readSuperMessagesUnlocked(msgPath string) (superMessagesFile, error) {
	doc := superMessagesFile{
		Version:  superMessagesVersion,
		NextSeq:  1,
		Messages: []superMessage{},
	}
	raw, err := os.ReadFile(msgPath)
	if err != nil {
		if os.IsNotExist(err) {
			return doc, nil
		}
		return superMessagesFile{}, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return doc, nil
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return superMessagesFile{}, fmt.Errorf("decode thread messages: %w", err)
	}
	if doc.Version <= 0 {
		doc.Version = superMessagesVersion
	}
	if doc.Messages == nil {
		doc.Messages = []superMessage{}
	}
	minNext := maxSuperMessageNum(doc.Messages) + 1
	if doc.NextSeq < minNext {
		doc.NextSeq = minNext
	}
	if doc.NextSeq <= 0 {
		doc.NextSeq = 1
	}
	return doc, nil
}

func writeSuperMessagesAtomicUnlocked(msgPath string, doc superMessagesFile) error {
	parent := filepath.Dir(msgPath)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	doc.Version = superMessagesVersion
	if doc.Messages == nil {
		doc.Messages = []superMessage{}
	}
	minNext := maxSuperMessageNum(doc.Messages) + 1
	if doc.NextSeq < minNext {
		doc.NextSeq = minNext
	}
	if doc.NextSeq <= 0 {
		doc.NextSeq = 1
	}

	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(parent, ".messages.json.*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, msgPath); err != nil {
		return err
	}
	renamed = true
	if info, statErr := os.Stat(msgPath); statErr == nil {
		populateSuperMessagesCache(msgPath, doc, info)
	} else {
		invalidateSuperMessagesCache(msgPath)
	}
	return nil
}

func estimateSuperMessagesBytes(doc superMessagesFile, visible []superMessage, indexByID map[string]int) int64 {
	const (
		entryOverhead = 256
		msgStructSize = 224
		mapEntrySize  = 48
	)
	n := int64(entryOverhead + len(doc.ThreadID))
	n += int64(len(doc.Messages)+len(visible)) * msgStructSize
	for _, m := range doc.Messages {
		n += int64(len(m.ID) + len(m.Role) + len(m.Sender) + len(m.Quote) + len(m.Text) + len(m.Draft) + len(m.TS) + len(m.DeliveryError) + len(m.RetriedAt) + len(m.Attachments) + len(m.Meta))
		for _, r := range m.Reports {
			n += int64(len(r)) + 16
		}
	}
	n += int64(len(indexByID)) * mapEntrySize
	return n
}

func buildSuperMessagesCacheEntry(cleanPath string, doc superMessagesFile, info os.FileInfo) *superMessagesCacheEntry {
	if doc.Messages == nil {
		doc.Messages = []superMessage{}
	}
	visible := filterVisibleSuperMessages(doc.Messages)
	indexByID := make(map[string]int, len(visible))
	hasPending := false
	for i, m := range visible {
		if m.ID != "" {
			if _, dup := indexByID[m.ID]; !dup {
				indexByID[m.ID] = i
			}
		}
		if m.Role == "user" && m.Delivered != nil && !*m.Delivered && m.DeliveryError == "" {
			hasPending = true
		}
	}
	entry := &superMessagesCacheEntry{
		path:                  cleanPath,
		doc:                   doc,
		visible:               visible,
		indexByID:             indexByID,
		hasPendingUndelivered: hasPending,
		approxBytes:           estimateSuperMessagesBytes(doc, visible, indexByID),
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

func emptySuperMessagesCacheEntry(cleanPath string) *superMessagesCacheEntry {
	return &superMessagesCacheEntry{
		path:       cleanPath,
		exists:     false,
		statKeyStr: "missing",
		doc:        superMessagesFile{Version: superMessagesVersion, NextSeq: 1, Messages: []superMessage{}},
		visible:    []superMessage{},
		indexByID:  map[string]int{},
	}
}

func populateSuperMessagesCache(msgPath string, doc superMessagesFile, info os.FileInfo) {
	if info == nil {
		invalidateSuperMessagesCache(msgPath)
		return
	}
	clean := filepath.Clean(msgPath)
	cloned := doc
	if len(doc.Messages) > 0 {
		cloned.Messages = make([]superMessage, len(doc.Messages))
		copy(cloned.Messages, doc.Messages)
	} else {
		cloned.Messages = []superMessage{}
	}
	entry := buildSuperMessagesCacheEntry(clean, cloned, info)
	superMessagesCache.put(clean, entry)
}

func invalidateSuperMessagesCache(msgPath string) {
	clean := filepath.Clean(msgPath)
	superMessagesCache.delete(clean)
}

// loadSuperMessagesEntryCached serves precomputed read-only snapshots of a
// thread's messages.json from a byte-budgeted LRU cache when (mtime, ctime,
// size, inode) is unchanged, with per-path reload coalescing to prevent cache
// miss stampedes. Callers must treat returned slices and maps as read-only.
func loadSuperMessagesEntryCached(msgPath string) (*superMessagesCacheEntry, error) {
	clean := filepath.Clean(msgPath)
	info, err := os.Stat(clean)
	if err != nil {
		if os.IsNotExist(err) {
			invalidateSuperMessagesCache(clean)
			return emptySuperMessagesCacheEntry(clean), nil
		}
		return nil, err
	}
	key := statSuperStoreKey(info)
	if entry, ok := superMessagesCache.get(clean, key); ok {
		return entry, nil
	}

	unlock := superMessagesLoadCoalescer.lock(clean)
	defer unlock()

	info, err = os.Stat(clean)
	if err != nil {
		if os.IsNotExist(err) {
			invalidateSuperMessagesCache(clean)
			return emptySuperMessagesCacheEntry(clean), nil
		}
		return nil, err
	}
	key = statSuperStoreKey(info)
	if entry, ok := superMessagesCache.get(clean, key); ok {
		return entry, nil
	}

	var loaded *superMessagesCacheEntry
	err = withSuperMessagesLock(clean, false, func() error {
		st, statErr := os.Stat(clean)
		if statErr != nil {
			if os.IsNotExist(statErr) {
				invalidateSuperMessagesCache(clean)
				loaded = emptySuperMessagesCacheEntry(clean)
				return nil
			}
			return statErr
		}
		finalKey := statSuperStoreKey(st)
		if entry, ok := superMessagesCache.get(clean, finalKey); ok {
			loaded = entry
			return nil
		}
		doc, readErr := readSuperMessagesUnlocked(clean)
		if readErr != nil {
			return readErr
		}
		loaded = buildSuperMessagesCacheEntry(clean, doc, st)
		superMessagesCache.put(clean, loaded)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return loaded, nil
}

// loadSuperMessagesCached serves read-only snapshots of a thread's messages.json
// from memory when (mtime, ctime, size, inode) is unchanged. Callers must treat
// the returned Messages slice as read-only.
func loadSuperMessagesCached(msgPath string) (superMessagesFile, error) {
	entry, err := loadSuperMessagesEntryCached(msgPath)
	if err != nil {
		return superMessagesFile{}, err
	}
	return entry.doc, nil
}

// isVisibleSuperRole reports whether role is visible on the user-facing board.
// Internal coordination messages ("super_to_thread", "thread_to_super") are
// strictly hidden from board lists, thread details, unread counts, and previews.
func isVisibleSuperRole(role string) bool {
	switch strings.TrimSpace(role) {
	case "user", "incoming", "super":
		return true
	default:
		return false
	}
}

func filterVisibleSuperMessages(msgs []superMessage) []superMessage {
	out := make([]superMessage, 0, len(msgs))
	for _, m := range msgs {
		if isVisibleSuperRole(m.Role) {
			out = append(out, m)
		}
	}
	return out
}

func computeVisibleSuperUnread(visible []superMessage, readMsgID string) (count int, firstID string) {
	start := superMessageIndex(visible, readMsgID) + 1
	for _, m := range visible[start:] {
		if m.Role != "user" {
			count++
			if firstID == "" && m.ID != "" {
				firstID = m.ID
			}
		}
	}
	return count, firstID
}

func computeVisibleSuperUnreadWithIndex(visible []superMessage, indexByID map[string]int, readMsgID string) (count int, firstID string) {
	start := 0
	if readMsgID != "" {
		if idx, ok := indexByID[readMsgID]; ok {
			start = idx + 1
		}
	}
	for _, m := range visible[start:] {
		if m.Role != "user" {
			count++
			if firstID == "" && m.ID != "" {
				firstID = m.ID
			}
		}
	}
	return count, firstID
}

// refreshSuperThreadIndex recomputes all v2 lightweight index stats on th from
// its full chronological messages list (all roles).
func refreshSuperThreadIndex(th *superThread, allMsgs []superMessage) {
	visible := filterVisibleSuperMessages(allMsgs)
	th.MsgCount = len(visible)
	th.TotalMsgCount = len(allMsgs)

	unread, firstUnread := computeVisibleSuperUnread(visible, th.ReadMsgID)
	th.UnreadCount = unread
	th.FirstUnreadID = firstUnread
	th.LatestMsgID = superThreadLatestMsgID(visible)
	th.Preview = superThreadLatestPreview(th.Summary, visible)

	var pendingMsgs []superPendingMsg
	failed := 0
	for _, m := range visible {
		if m.Role == "user" && m.Delivered != nil && !*m.Delivered {
			if m.DeliveryError != "" {
				failed++
			} else {
				pendingMsgs = append(pendingMsgs, superPendingMsg{
					ID:        m.ID,
					TS:        m.TS,
					RetriedAt: m.RetriedAt,
				})
			}
		}
	}
	th.PendingCount = len(pendingMsgs)
	th.FailedCount = failed
	th.PendingMsgs = pendingMsgs
	th.HasDraft = superThreadHasDraft(th.Draft, visible)
}

func superPendingMsgStale(pm superPendingMsg, now time.Time) bool {
	since := pm.RetriedAt
	if since == "" {
		since = pm.TS
	}
	at, err := time.Parse(time.RFC3339, since)
	return err == nil && now.Sub(at) >= superDeliverStale
}

// superThreadDeliveryCounts computes pending and failed user-message counts
// purely from the lightweight index without reading messages.json.
func superThreadDeliveryCounts(th superThread, now time.Time) (pending, failed int) {
	failed = th.FailedCount
	if len(th.PendingMsgs) > 0 {
		for _, pm := range th.PendingMsgs {
			if superPendingMsgStale(pm, now) {
				failed++
			} else {
				pending++
			}
		}
		return pending, failed
	}
	return th.PendingCount, failed
}

// superThreadExportView is the fail-closed thread metadata shape included in
// JSON exports: never exposes raw Meta secrets, only derived safe Runtime.
type superThreadExportView struct {
	ID            string              `json:"id"`
	Title         string              `json:"title"`
	Working       bool                `json:"working"`
	Done          bool                `json:"done"`
	Source        string              `json:"source"`
	Summary       string              `json:"summary,omitempty"`
	Draft         string              `json:"draft,omitempty"`
	Reports       []string            `json:"reports"`
	CreatedAt     string              `json:"created_at"`
	UpdatedAt     string              `json:"updated_at"`
	Pinned        bool                `json:"pinned,omitempty"`
	ReadMsgID     string              `json:"read_msg_id,omitempty"`
	MsgCount      int                 `json:"msg_count"`
	TotalMsgCount int                 `json:"total_msg_count"`
	UnreadCount   int                 `json:"unread_count"`
	FirstUnreadID string              `json:"first_unread_id,omitempty"`
	LatestMsgID   string              `json:"latest_msg_id,omitempty"`
	Preview       *superThreadPreview `json:"preview,omitempty"`
	HasDraft      bool                `json:"has_draft,omitempty"`
	Runtime       *superRuntime       `json:"runtime,omitempty"`
}

type superThreadExportJSON struct {
	Version      int                   `json:"version"`
	ExportedAt   string                `json:"exported_at"`
	Scope        string                `json:"scope"`
	Thread       superThreadExportView `json:"thread"`
	MessageCount int                   `json:"message_count"`
	Messages     []superMessage        `json:"messages"`
}

// serveSuperThreadExport handles GET|HEAD /api/threads/{id}/export?format=md|json&scope=all|visible
// (and compat /_herdr/super/threads/{id}/export).
func serveSuperThreadExport(w http.ResponseWriter, r *http.Request, cfg Config, threadID string) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")

	if !superThreadIDPattern.MatchString(threadID) {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	q := r.URL.Query()
	format := strings.ToLower(strings.TrimSpace(q.Get("format")))
	if format == "" {
		format = "md"
	}
	if format != "md" && format != "json" {
		http.Error(w, "format 参数仅支持 md 或 json", http.StatusBadRequest)
		return
	}
	scope := strings.ToLower(strings.TrimSpace(q.Get("scope")))
	if scope == "" {
		scope = "all"
	}
	if scope != "all" && scope != "visible" {
		http.Error(w, "scope 参数仅支持 all 或 visible", http.StatusBadRequest)
		return
	}

	storeEntry, err := loadSuperStoreEntryCached(cfg.ThreadsFile)
	if err != nil {
		http.Error(w, "无法读取看板数据", http.StatusInternalServerError)
		return
	}
	idx := findSuperThreadIndex(storeEntry.store.Threads, threadID)
	if idx < 0 {
		http.Error(w, "未找到对应的 Thread", http.StatusNotFound)
		return
	}
	th := storeEntry.store.Threads[idx]

	msgPath := superThreadMessagesPath(cfg.ThreadsFile, th.ID)
	msgEntry, err := loadSuperMessagesEntryCached(msgPath)
	if err != nil {
		http.Error(w, "无法读取看板消息", http.StatusInternalServerError)
		return
	}

	var selected []superMessage
	if scope == "visible" {
		selected = msgEntry.visible
	} else {
		selected = msgEntry.doc.Messages
	}
	if selected == nil {
		selected = []superMessage{}
	}

	canonID := th.ID
	if !superThreadIDPattern.MatchString(canonID) {
		canonID = "thread"
	}
	filename := fmt.Sprintf("%s-%s.%s", canonID, scope, format)
	h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))

	var body []byte
	if format == "json" {
		visible := msgEntry.visible
		unread, firstUnread := computeVisibleSuperUnreadWithIndex(visible, msgEntry.indexByID, th.ReadMsgID)
		reports := th.Reports
		if reports == nil {
			reports = []string{}
		}
		payload := superThreadExportJSON{
			Version:    1,
			ExportedAt: time.Now().Format(time.RFC3339),
			Scope:      scope,
			Thread: superThreadExportView{
				ID:            th.ID,
				Title:         th.Title,
				Working:       th.Working,
				Done:          th.Done,
				Source:        th.Source,
				Summary:       th.Summary,
				Draft:         th.Draft,
				Reports:       reports,
				CreatedAt:     th.CreatedAt,
				UpdatedAt:     th.UpdatedAt,
				Pinned:        th.Pinned,
				ReadMsgID:     th.ReadMsgID,
				MsgCount:      len(visible),
				TotalMsgCount: len(msgEntry.doc.Messages),
				UnreadCount:   unread,
				FirstUnreadID: firstUnread,
				LatestMsgID:   superThreadLatestMsgID(visible),
				Preview:       superThreadLatestPreview(th.Summary, visible),
				HasDraft:      superThreadHasDraft(th.Draft, visible),
				Runtime:       storeEntry.runtimes[th.ID],
			},
			MessageCount: len(selected),
			Messages:     selected,
		}
		raw, encErr := json.MarshalIndent(payload, "", "  ")
		if encErr != nil {
			http.Error(w, "序列化导出数据失败", http.StatusInternalServerError)
			return
		}
		body = append(raw, '\n')
		h.Set("Content-Type", "application/json; charset=utf-8")
	} else {
		body = []byte(formatSuperThreadExportMarkdown(th, selected, scope))
		h.Set("Content-Type", "text/markdown; charset=utf-8")
	}

	h.Set("Vary", "Accept-Encoding")
	out := body
	if acceptsGzip(r.Header.Get("Accept-Encoding")) {
		if gzOut, ok := gzipSuperJSON(body); ok {
			h.Set("Content-Encoding", "gzip")
			out = gzOut
		}
	}
	h.Set("Content-Length", strconv.Itoa(len(out)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(out)
	}
}

func superExportRoleLabel(role, sender string) string {
	switch strings.TrimSpace(role) {
	case "user":
		return "我的输入"
	case "incoming":
		if s := strings.TrimSpace(sender); s != "" {
			return "外部输入（" + s + "）"
		}
		return "外部输入"
	case "super_to_thread":
		return "Super → Thread"
	case "thread_to_super":
		return "Thread → Super"
	case "super":
		return "Super 回复"
	default:
		if r := strings.TrimSpace(role); r != "" {
			return r
		}
		return "消息"
	}
}

func superSafeMetaString(fields map[string]json.RawMessage, key string, maxBytes int) string {
	raw, ok := fields[key]
	if !ok || len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	s = strings.TrimSpace(s)
	if s == "" || len(s) > maxBytes || strings.ContainsFunc(s, unicode.IsControl) {
		return ""
	}
	return s
}

func formatSuperThreadRuntimeLine(meta json.RawMessage) string {
	if len(meta) == 0 {
		return ""
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(meta, &fields); err != nil || len(fields) == 0 {
		return ""
	}
	specs := []struct {
		key string
		max int
	}{
		{"kind", superRuntimeLabelMax},
		{"level", superRuntimeLabelMax},
		{"model", superRuntimeLabelMax},
		{"effort", superRuntimeLabelMax},
		{"cwd", superRuntimePathMax},
		{"machine", superRuntimeLabelMax},
	}
	parts := make([]string, 0, len(specs))
	for _, sp := range specs {
		if val := superSafeMetaString(fields, sp.key, sp.max); val != "" {
			parts = append(parts, sp.key+"="+val)
		}
	}
	return strings.Join(parts, " | ")
}

func formatSuperMsgMetaInline(rawMeta json.RawMessage) string {
	if len(rawMeta) == 0 {
		return ""
	}
	var meta map[string]any
	if err := json.Unmarshal(rawMeta, &meta); err != nil || len(meta) == 0 {
		return ""
	}
	parts := make([]string, 0, 12)
	for _, k := range []string{"action", "source", "status", "kind", "level", "model", "effort", "cwd", "machine"} {
		v, ok := meta[k]
		if !ok || v == nil {
			continue
		}
		var s string
		switch tv := v.(type) {
		case string:
			s = strings.TrimSpace(tv)
		case float64:
			s = strconv.FormatFloat(tv, 'f', -1, 64)
		case bool:
			s = strconv.FormatBool(tv)
		}
		if s != "" && !strings.ContainsFunc(s, unicode.IsControl) {
			parts = append(parts, k+"="+s)
		}
	}
	if resume, ok := meta["resume"].(bool); ok && resume {
		parts = append(parts, "resume=true")
	}
	if dur, ok := meta["duration_seconds"].(float64); ok && dur > 0 {
		parts = append(parts, fmt.Sprintf("duration=%.1fs", dur))
	} else if dur, ok := meta["duration"].(float64); ok && dur > 0 {
		parts = append(parts, fmt.Sprintf("duration=%.1fs", dur))
	} else if durStr, ok := meta["duration"].(string); ok {
		if s := strings.TrimSpace(durStr); s != "" && !strings.ContainsFunc(s, unicode.IsControl) {
			parts = append(parts, "duration="+s)
		}
	}
	tokensAdded := false
	if usage, ok := meta["usage"].(map[string]any); ok {
		if toks, ok := usage["total_tokens"].(float64); ok && toks > 0 {
			parts = append(parts, fmt.Sprintf("tokens=%d", int64(toks)))
			tokensAdded = true
		}
	}
	if !tokensAdded {
		if toks, ok := meta["tokens"].(float64); ok && toks > 0 {
			parts = append(parts, fmt.Sprintf("tokens=%d", int64(toks)))
		}
	}
	return strings.Join(parts, " · ")
}

func formatSuperThreadExportMarkdown(th superThread, selected []superMessage, scope string) string {
	title := strings.TrimSpace(th.Title)
	if title == "" {
		title = th.ID
	}
	source := strings.TrimSpace(th.Source)
	if source == "" {
		source = "本地"
	}
	scopeLabel := "全部记录（含 Super↔Thread）"
	if scope == "visible" {
		scopeLabel = "仅对话（我的输入 & Super 回复）"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# %s · %s\n\n", th.ID, title)
	fmt.Fprintf(&b, "- **来源**: %s\n", source)
	fmt.Fprintf(&b, "- **创建时间**: %s\n", th.CreatedAt)
	fmt.Fprintf(&b, "- **更新时间**: %s\n", th.UpdatedAt)
	fmt.Fprintf(&b, "- **导出范围**: %s\n", scopeLabel)
	fmt.Fprintf(&b, "- **消息条数**: %d\n", len(selected))
	if rtLine := formatSuperThreadRuntimeLine(th.Meta); rtLine != "" {
		fmt.Fprintf(&b, "- **运行配置**: `%s`\n", rtLine)
	}
	if sum := strings.TrimSpace(th.Summary); sum != "" {
		fmt.Fprintf(&b, "- **摘要**: %s\n", sum)
	}
	b.WriteString("\n---\n\n")

	if len(selected) == 0 {
		b.WriteString("（暂无消息记录）\n")
		return b.String()
	}

	for _, m := range selected {
		label := superExportRoleLabel(m.Role, m.Sender)
		fmt.Fprintf(&b, "## [%s] %s (`%s` · `%s`)\n", m.TS, label, m.ID, m.Role)
		if metaLine := formatSuperMsgMetaInline(m.Meta); metaLine != "" {
			fmt.Fprintf(&b, "> %s\n", metaLine)
		}
		if q := strings.TrimSpace(m.Quote); q != "" {
			fmt.Fprintf(&b, "> 引用: %s\n", q)
		}
		b.WriteByte('\n')
		if body := strings.TrimRightFunc(m.Text, unicode.IsSpace); body != "" {
			b.WriteString(body)
			b.WriteString("\n\n")
		}
		if draft := strings.TrimRightFunc(m.Draft, unicode.IsSpace); draft != "" {
			b.WriteString("**拟回复草稿：**\n\n")
			b.WriteString(draft)
			b.WriteString("\n\n")
		}
		if len(m.Reports) > 0 {
			b.WriteString("**附带报告：**\n")
			for _, r := range m.Reports {
				fmt.Fprintf(&b, "- `%s`\n", r)
			}
			b.WriteByte('\n')
		}
	}
	return b.String()
}

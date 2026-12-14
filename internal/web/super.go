package web

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	superReplyBodyLimit         = 64 << 10
	superReplyMaxBytes          = 16000
	superReportMaxBytes         = 512 << 10
	superReportWriteBodyLimit   = 2 << 20
	superImageMaxBytes          = 20 << 20
	superImageTooLarge          = "图片超过 20 MB 限制"
	superFileMaxBytes           = 256 << 20
	superFileTooLarge           = "文件超过 256 MB 限制"
	superImageCacheTTL          = "private, no-cache"
	superImageThumbCacheTTL     = "private, no-cache"
	superImageImmutableCacheTTL = "private, max-age=86400, immutable"
	superImageSniffBytes        = 512
	superThumbMaxInputWidth     = 1600
	superThumbMaxPixels         = 40_000_000
	superThumbJPEGQuality       = 82
	superThumbCacheMaxBytes     = 16 << 20
	superThumbCacheMaxEntries   = 128
	superRuntimePathMax         = 1024
	superRuntimeLabelMax        = 128
	superTitleMaxRunes          = 120
	superAutoTitleRunes         = 28
	superBoardSource            = "看板"
	superStatuslineMaxBytes     = 4 << 10
	superQuotaCacheMaxBytes     = 16 << 10
	superQuotaCacheMaxSlots     = 32
	superStatuslineModelMax     = 96
	superQuotaResetMaxBytes     = 32
)

// panel-deliver gives up on its own after five minutes (queueing included)
// and writes the reason back. The server still bounds it: past
// superDeliverTimeout it is asked to stop with SIGTERM (it then records
// "投递被中止" itself) and killed superDeliverGrace later. A user message
// that is still undelivered with no recorded reason superDeliverStale after
// it was sent or retried is shown as failed, so it can never sit at 「投递中」
// forever (a server restart mid-delivery, a killed process).
var (
	superDeliverTimeout = 6 * time.Minute
	superDeliverGrace   = 15 * time.Second
	superDeliverStale   = 8 * time.Minute
)

const superStaleDeliveryError = "投递一直没有结果"

var (
	superThreadIDPattern        = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
	superWorkerNamePattern      = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,23}$`)
	superSlotPattern            = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)
	superThreadNumPattern       = regexp.MustCompile(`^(?:th-|t)(\d+)$`)
	superLegacyThreadDirPattern = regexp.MustCompile(`/threads/th-(\d+)\.d(/|$)`)
	superMsgIDPattern           = regexp.MustCompile(`^m-(\d+)$`)
	superThreadActions          = map[string]bool{"reply": true, "pin": true, "read": true, "done": true, "retry": true, "super": true}

	// Markdown residue stripped when a first line becomes a default title.
	superTitleBlockRE    = regexp.MustCompile(`^(?:(?:#{1,6}|[-*+]|\d{1,9}[.)])\s+|>\s*)+(?:\[[ xX]\]\s+)?`)
	superTitleImageRE    = regexp.MustCompile(`!\[([^\]\n]*)\]\([^)\n]*\)`)
	superTitleLinkRE     = regexp.MustCompile(`\[([^\]\n]+)\]\([^)\n]*\)`)
	superTitleEmphasisRE = regexp.MustCompile("\\*\\*|__|~~|`")
	superTitleSkipRE     = regexp.MustCompile("^(?:```|~~~|[-*_=\\s]+$)")

	// The board previews raster screenshots only. A file must carry one of
	// these extensions and its leading bytes must sniff as one of these types;
	// SVG is deliberately absent because it is a script container.
	superImageExtensions = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".webp": true, ".gif": true}
	superImageTypes      = map[string]bool{"image/png": true, "image/jpeg": true, "image/webp": true, "image/gif": true}

	superVideoMimeByExt = map[string]string{
		".mp4":  "video/mp4",
		".m4v":  "video/mp4",
		".webm": "video/webm",
		".mov":  "video/quicktime",
		".ogv":  "video/ogg",
	}
	superAudioMimeByExt = map[string]string{
		".mp3":  "audio/mpeg",
		".wav":  "audio/wav",
		".ogg":  "audio/ogg",
		".oga":  "audio/ogg",
		".opus": "audio/ogg",
		".m4a":  "audio/mp4",
		".flac": "audio/flac",
		".aac":  "audio/aac",
	}

	// Sensitive credential directories/files and system paths that the board
	// never exposes through /api/file, /api/image, or /api/report.
	superLocalSensitiveSegments = map[string]bool{
		".ssh":             true,
		".gnupg":           true,
		".aws":             true,
		".kube":            true,
		".netrc":           true,
		".git-credentials": true,
		".npmrc":           true,
		".pypirc":          true,
		".pgpass":          true,
	}
	superLocalSensitivePrefixes = []string{
		"/etc",
		"/private/etc",
		"/proc",
		"/sys",
		"/dev",
	}
)

type superMessage struct {
	ID            string          `json:"id"`
	Role          string          `json:"role"`
	Sender        string          `json:"sender,omitempty"`
	Quote         string          `json:"quote,omitempty"`
	Text          string          `json:"text"`
	Draft         string          `json:"draft,omitempty"`
	Reports       []string        `json:"reports,omitempty"`
	Attachments   json.RawMessage `json:"attachments,omitempty"`
	TS            string          `json:"ts"`
	Delivered     *bool           `json:"delivered,omitempty"`
	DeliveryError string          `json:"delivery_error,omitempty"`
	RetriedAt     string          `json:"retried_at,omitempty"`
	Meta          json.RawMessage `json:"meta,omitempty"`
}

type superThread struct {
	ID              string              `json:"id"`
	Title           string              `json:"title"`
	Working         bool                `json:"working"`
	Done            bool                `json:"done"`
	DonePaneID      string              `json:"done_pane_id,omitempty"`
	DoneWorkerPanes map[string]string   `json:"done_worker_panes,omitempty"`
	Status          string              `json:"status,omitempty"`
	Source          string              `json:"source"`
	Summary         string              `json:"summary"`
	Draft           string              `json:"draft"`
	Reports         []string            `json:"reports"`
	CreatedAt       string              `json:"created_at"`
	UpdatedAt       string              `json:"updated_at"`
	Pinned          bool                `json:"pinned,omitempty"`
	ReadMsgID       string              `json:"read_msg_id,omitempty"`
	Meta            json.RawMessage     `json:"meta,omitempty"`
	MsgCount        int                 `json:"msg_count,omitempty"`
	TotalMsgCount   int                 `json:"total_msg_count,omitempty"`
	UnreadCount     int                 `json:"unread_count,omitempty"`
	FirstUnreadID   string              `json:"first_unread_id,omitempty"`
	LatestMsgID     string              `json:"latest_msg_id,omitempty"`
	Preview         *superThreadPreview `json:"preview,omitempty"`
	PendingCount    int                 `json:"pending_count,omitempty"`
	FailedCount     int                 `json:"failed_count,omitempty"`
	PendingMsgs     []superPendingMsg   `json:"pending_msgs,omitempty"`
	HasDraft        bool                `json:"has_draft,omitempty"`
}

// superThreadView is the only thread shape the API returns: the stored fields
// without Meta, plus the derived Runtime. Keeping it a separate type makes the
// boundary fail-closed: a new stored field stays private until it is added
// here on purpose.
type superThreadView struct {
	ID            string         `json:"id"`
	Title         string         `json:"title"`
	Working       bool           `json:"working"`
	Done          bool           `json:"done"`
	Source        string         `json:"source"`
	Summary       string         `json:"summary"`
	Draft         string         `json:"draft"`
	Reports       []string       `json:"reports"`
	Messages      []superMessage `json:"messages"`
	CreatedAt     string         `json:"created_at"`
	UpdatedAt     string         `json:"updated_at"`
	Pinned        bool           `json:"pinned,omitempty"`
	ReadMsgID     string         `json:"read_msg_id,omitempty"`
	Super         string         `json:"super,omitempty"`
	SuperExplicit bool           `json:"super_explicit,omitempty"`
	Runtime       *superRuntime  `json:"runtime,omitempty"`
}

// superRuntime is the read-only part of Meta the board may show.
type superRuntime struct {
	CWD     string            `json:"cwd,omitempty"`
	Machine string            `json:"machine,omitempty"`
	Kind    string            `json:"kind,omitempty"`
	Level   string            `json:"level,omitempty"`
	Model   string            `json:"model,omitempty"`
	Active  bool              `json:"active"`
	Running bool              `json:"running,omitempty"`
	Workers []superWorkerView `json:"workers,omitempty"`
}

type superWorkerView struct {
	Progress   string `json:"progress,omitempty"`
	ProgressAt string `json:"progress_at,omitempty"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Level      string `json:"level"`
	State      string `json:"state"`
	HasPane    bool   `json:"has_pane"`
	Output     string `json:"output,omitempty"`
	Status     string `json:"status,omitempty"`
}

type superStore struct {
	Version int           `json:"version"`
	NextID  int           `json:"next_id"`
	Threads []superThread `json:"threads"`
}

type superCounts struct {
	Active  int `json:"active"`
	Working int `json:"working"`
	Done    int `json:"done"`
	Total   int `json:"total"`
	Unread  int `json:"unread"`
}

type superReplyRequest struct {
	Text   string   `json:"text"`
	Images []string `json:"images"`
}

type superCreateRequest struct {
	Text   string   `json:"text"`
	Title  string   `json:"title"`
	Images []string `json:"images"`
	Super  string   `json:"super,omitempty"`
}

type superAssignRequest struct {
	Super *string `json:"super"`
}

type superPinRequest struct {
	Pinned *bool `json:"pinned"`
}

type superReadRequest struct {
	MessageID *string `json:"message_id"`
}

type superDoneRequest struct {
	Done *bool `json:"done"`
}

type superRetryRequest struct {
	MessageID *string `json:"message_id"`
}

type superReportWriteRequest struct {
	Path    string  `json:"path"`
	Content *string `json:"content"`
	Version string  `json:"version"`
}

type superStatusline struct {
	Slot               string   `json:"slot,omitempty"`
	Model              string   `json:"model,omitempty"`
	CtxPct             *float64 `json:"ctx_pct,omitempty"`
	CtxUsed            *int64   `json:"ctx_used,omitempty"`
	CtxSize            *int64   `json:"ctx_size,omitempty"`
	Quota5hPct         *int     `json:"quota_5h_pct,omitempty"`
	Quota5hResetMS     *int64   `json:"quota_5h_reset_ms,omitempty"`
	QuotaWeekPct       *int     `json:"quota_week_pct,omitempty"`
	QuotaWeekResetMS   *int64   `json:"quota_week_reset_ms,omitempty"`
	Quota3p5hPct       *int     `json:"quota_3p_5h_pct,omitempty"`
	Quota3p5hResetMS   *int64   `json:"quota_3p_5h_reset_ms,omitempty"`
	Quota3pWeekPct     *int     `json:"quota_3p_week_pct,omitempty"`
	Quota3pWeekResetMS *int64   `json:"quota_3p_week_reset_ms,omitempty"`
	UpdatedAt          string   `json:"updated_at,omitempty"`
}

type superClaudeStatusline struct {
	FiveHourPct     *int   `json:"five_hour_pct,omitempty"`
	FiveHourResetMS *int64 `json:"five_hour_reset_ms,omitempty"`
	SevenDayPct     *int   `json:"seven_day_pct,omitempty"`
	SevenDayResetMS *int64 `json:"seven_day_reset_ms,omitempty"`
	UpdatedAt       string `json:"updated_at,omitempty"`
}

type superQuotaCacheSlot struct {
	Slot            string   `json:"slot"`
	Active          bool     `json:"active"`
	Gemini5hPct     *float64 `json:"gemini_5h_pct,omitempty"`
	Gemini5hReset   string   `json:"gemini_5h_reset,omitempty"`
	GeminiWeekPct   *float64 `json:"gemini_week_pct,omitempty"`
	GeminiWeekReset string   `json:"gemini_week_reset,omitempty"`
	Tp5hPct         *float64 `json:"tp_5h_pct,omitempty"`
	TpWeekPct       *float64 `json:"tp_week_pct,omitempty"`
}

type superQuotaCache struct {
	UpdatedAt string                `json:"updated_at,omitempty"`
	Slots     []superQuotaCacheSlot `json:"slots"`
}

func withSuperStoreLock(dataPath string, exclusive bool, fn func() error) error {
	parent := filepath.Dir(dataPath)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}
	lockPath := dataPath + ".lock"
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open store lock: %w", err)
	}
	defer lockFile.Close()

	if err := flockFile(lockFile.Fd(), exclusive); err != nil {
		return fmt.Errorf("acquire store lock: %w", err)
	}
	defer func() {
		_ = funlockFile(lockFile.Fd())
	}()
	return fn()
}

func readSuperStoreUnlocked(dataPath string) (superStore, error) {
	store := superStore{Version: superStoreVersion, NextID: 1, Threads: []superThread{}}
	raw, err := os.ReadFile(dataPath)
	if err != nil {
		if os.IsNotExist(err) {
			return store, nil
		}
		return store, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return store, nil
	}
	if err := json.Unmarshal(raw, &store); err != nil {
		return superStore{}, fmt.Errorf("decode threads store: %w", err)
	}
	if store.Version <= 0 {
		store.Version = superStoreVersion
	}
	if store.NextID <= 0 {
		store.NextID = 1
	}
	if store.Threads == nil {
		store.Threads = []superThread{}
	}
	for i := range store.Threads {
		normalizeSuperThread(&store.Threads[i])
	}
	return store, nil
}

func normalizeSuperThread(th *superThread) {
	if th.Status != "" {
		th.Working = th.Status == "working"
		th.Done = th.Status == "done"
		th.Status = ""
	}
	if !th.Done {
		th.DonePaneID = ""
		th.DoneWorkerPanes = nil
	}
	if th.Reports == nil {
		th.Reports = []string{}
	}
}

func writeSuperStoreAtomicUnlocked(dataPath string, store superStore) error {
	parent := filepath.Dir(dataPath)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	store.Version = superStoreVersion
	if store.NextID <= 0 {
		store.NextID = 1
	}
	if store.Threads == nil {
		store.Threads = []superThread{}
	}
	for i := range store.Threads {
		normalizeSuperThread(&store.Threads[i])
	}
	data, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(parent, ".threads.json.*.tmp")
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
	if err := os.Rename(tmpPath, dataPath); err != nil {
		return err
	}
	renamed = true
	if info, statErr := os.Stat(dataPath); statErr == nil {
		populateSuperStoreCache(dataPath, store, info)
	} else {
		invalidateSuperStoreCache(dataPath)
	}
	return nil
}

func publicSuperThreadWithMessages(th superThread, visibleMsgs []superMessage, now time.Time) superThreadView {
	return publicSuperThreadWithMessagesAndRuntime(th, visibleMsgs, superRuntimeFromMeta(th.Meta), now)
}

func publicSuperThreadWithMessagesAndRuntime(th superThread, visibleMsgs []superMessage, rt *superRuntime, now time.Time) superThreadView {
	reports := th.Reports
	if reports == nil {
		reports = []string{}
	}
	msgs := publicSuperMessages(visibleMsgs, now)
	if msgs == nil {
		msgs = []superMessage{}
	}
	return superThreadView{
		ID:        th.ID,
		Title:     th.Title,
		Working:   th.Working,
		Done:      th.Done,
		Source:    th.Source,
		Summary:   th.Summary,
		Draft:     th.Draft,
		Reports:   reports,
		Messages:  msgs,
		CreatedAt: th.CreatedAt,
		UpdatedAt: th.UpdatedAt,
		Pinned:    th.Pinned,
		ReadMsgID: th.ReadMsgID,
		Runtime:   rt,
	}
}

func publicSingleSuperMessage(m superMessage, now time.Time) superMessage {
	if superDeliveryStale(m, now) {
		m.DeliveryError = superStaleDeliveryError
	}
	return m
}

func publicSuperMessages(messages []superMessage, now time.Time) []superMessage {
	var out []superMessage
	for i, m := range messages {
		if !superDeliveryStale(m, now) {
			continue
		}
		if out == nil {
			out = append([]superMessage(nil), messages...)
		}
		out[i].DeliveryError = superStaleDeliveryError
	}
	if out == nil {
		return messages
	}
	return out
}

func superDeliveryStale(m superMessage, now time.Time) bool {
	if m.Role != "user" || m.Delivered == nil || *m.Delivered || m.DeliveryError != "" {
		return false
	}
	since := m.RetriedAt
	if since == "" {
		since = m.TS
	}
	at, err := time.Parse(time.RFC3339, since)
	return err == nil && now.Sub(at) >= superDeliverStale
}

func superDeliveryFailed(m superMessage, now time.Time) bool {
	return m.Role == "user" && m.Delivered != nil && !*m.Delivered &&
		(m.DeliveryError != "" || superDeliveryStale(m, now))
}

type lenientMetaString string

func (s *lenientMetaString) UnmarshalJSON(b []byte) error {
	*s = ""
	if len(b) < 2 || b[0] != '"' || b[len(b)-1] != '"' {
		return nil
	}
	inner := b[1 : len(b)-1]
	if bytes.IndexByte(inner, '\\') < 0 && utf8.Valid(inner) {
		*s = lenientMetaString(inner)
		return nil
	}
	var v string
	if err := json.Unmarshal(b, &v); err == nil {
		*s = lenientMetaString(v)
	}
	return nil
}

type superRuntimeMetaFields struct {
	Super      lenientMetaString `json:"super"`
	Progress   lenientMetaString `json:"agy_progress"`
	ProgressAt lenientMetaString `json:"agy_progress_at"`
	CWD        lenientMetaString `json:"cwd"`
	Machine    lenientMetaString `json:"machine"`
	Kind       lenientMetaString `json:"kind"`
	Level      lenientMetaString `json:"level"`
	Model      lenientMetaString `json:"model"`
	PaneID     lenientMetaString `json:"pane_id"`
	RunState   lenientMetaString `json:"run_state"`
	Output     lenientMetaString `json:"last_output_id"`
	Status     lenientMetaString `json:"last_output_status"`
	Workers    json.RawMessage   `json:"workers"`
}

func cleanSuperRuntimeStr(raw lenientMetaString, maxBytes int) string {
	s := strings.TrimSpace(string(raw))
	if len(s) > maxBytes || strings.ContainsFunc(s, unicode.IsControl) {
		return ""
	}
	return s
}

func superThreadSuperFromMeta(meta json.RawMessage) string {
	if len(meta) == 0 {
		return ""
	}
	var fields struct {
		Super lenientMetaString `json:"super"`
	}
	if err := json.Unmarshal(meta, &fields); err != nil {
		return ""
	}
	s := strings.TrimSpace(string(fields.Super))
	if !isValidSuperName(s) {
		return ""
	}
	return s
}

func namedWorkers(fields superRuntimeMetaFields) map[string]superRuntimeMetaFields {
	var raw map[string]json.RawMessage
	if len(fields.Workers) == 0 || json.Unmarshal(fields.Workers, &raw) != nil {
		return nil
	}
	workers := make(map[string]superRuntimeMetaFields)
	for name, data := range raw {
		var worker superRuntimeMetaFields
		if name != "default" && superWorkerNamePattern.MatchString(name) && json.Unmarshal(data, &worker) == nil && worker.RunState != "" {
			workers[name] = worker
		}
	}
	return workers
}

func (fields superRuntimeMetaFields) running() bool {
	return fields.RunState == "working" || fields.RunState == "open"
}

func workerView(name string, fields superRuntimeMetaFields) superWorkerView {
	view := superWorkerView{Name: name, Kind: cleanSuperRuntimeStr(fields.Kind, superRuntimeLabelMax),
		Level:   cleanSuperRuntimeStr(fields.Level, superRuntimeLabelMax),
		HasPane: cleanSuperRuntimeStr(fields.PaneID, superRuntimeLabelMax) != ""}
	switch {
	case fields.running():
		view.State = "working"
		if view.Kind == "agy" {
			view.Progress = cleanSuperRuntimeStr(fields.Progress, 960)
			if _, err := time.Parse(time.RFC3339, string(fields.ProgressAt)); err == nil && view.Progress != "" {
				view.ProgressAt = string(fields.ProgressAt)
			}
		}
	case fields.RunState == "idle" || fields.RunState == "ended":
		view.State = string(fields.RunState)
	default:
		view.State = "unknown"
	}
	if superMsgIDPattern.MatchString(string(fields.Output)) {
		view.Output = string(fields.Output)
		switch fields.Status {
		case "auto", "partial", "decision", "empty", "error":
			view.Status = string(fields.Status)
		}
	}
	return view
}

func superRuntimeFromMeta(meta json.RawMessage) *superRuntime {
	if len(meta) == 0 {
		return nil
	}
	var fields superRuntimeMetaFields
	if err := json.Unmarshal(meta, &fields); err != nil {
		return nil
	}
	rt := superRuntime{
		CWD:     cleanSuperRuntimeStr(fields.CWD, superRuntimePathMax),
		Machine: cleanSuperRuntimeStr(fields.Machine, superRuntimeLabelMax),
		Kind:    cleanSuperRuntimeStr(fields.Kind, superRuntimeLabelMax),
		Level:   cleanSuperRuntimeStr(fields.Level, superRuntimeLabelMax),
		Model:   cleanSuperRuntimeStr(fields.Model, superRuntimeLabelMax),
		Active:  cleanSuperRuntimeStr(fields.PaneID, superRuntimeLabelMax) != "" || fields.running(),
		Running: fields.running(),
	}
	workers := namedWorkers(fields)
	if len(workers) == 0 && fields.Progress != "" {
		if view := workerView("default", fields); view.Progress != "" {
			rt.Workers = []superWorkerView{view}
		}
	}
	if len(workers) > 0 {
		names := make([]string, 0, len(workers))
		for name := range workers {
			names = append(names, name)
		}
		sort.Strings(names)
		if fields.RunState != "" || fields.PaneID != "" {
			rt.Workers = append(rt.Workers, workerView("default", fields))
		}
		for _, name := range names {
			worker := workers[name]
			view := workerView(name, worker)
			rt.Workers = append(rt.Workers, view)
			rt.Active = rt.Active || worker.PaneID != "" || view.State == "working"
			rt.Running = rt.Running || worker.running()
		}
		if len(rt.Workers) == 1 {
			worker := workers[names[0]]
			rt.Kind = rt.Workers[0].Kind
			rt.Level = rt.Workers[0].Level
			rt.Model = cleanSuperRuntimeStr(worker.Model, superRuntimeLabelMax)
			rt.CWD = cleanSuperRuntimeStr(worker.CWD, superRuntimePathMax)
			rt.Machine = cleanSuperRuntimeStr(worker.Machine, superRuntimeLabelMax)
		}
	}
	if rt.CWD == "" && rt.Machine == "" && rt.Kind == "" && rt.Level == "" && rt.Model == "" && !rt.Active && len(rt.Workers) == 0 {
		return nil
	}
	return &rt
}

func sortSuperThreadsForDisplay(threads []superThread) []superThread {
	out := make([]superThread, len(threads))
	copy(out, threads)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Done != out[j].Done {
			return !out[i].Done
		}
		return out[i].UpdatedAt > out[j].UpdatedAt
	})
	return out
}

func computeSuperCounts(threads []superThread) superCounts {
	counts := superCounts{Total: len(threads)}
	for _, th := range threads {
		if !th.Done {
			counts.Active++
		}
		if th.Working {
			counts.Working++
		}
		if th.Done {
			counts.Done++
		}
		if superUnreadCount(th) > 0 {
			counts.Unread++
		}
	}
	return counts
}

func superMessageIndex(messages []superMessage, id string) int {
	if id == "" {
		return -1
	}
	for i, m := range messages {
		if m.ID == id {
			return i
		}
	}
	return -1
}

func superUnreadCount(th superThread) int {
	if th.UnreadCount < 0 {
		return 0
	}
	return th.UnreadCount
}

func readBoundedSnapshotFile(path string, maxBytes int64) []byte {
	raw, _, _ := readBoundedSnapshotFileWithInfo(path, maxBytes)
	return raw
}

func readBoundedSnapshotFileWithInfo(path string, maxBytes int64) ([]byte, os.FileInfo, bool) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil || len(raw) == 0 || int64(len(raw)) > maxBytes {
		return nil, info, true
	}
	return raw, info, true
}

type superSidecarCacheEntry[T any] struct {
	key superStoreStatKey
	val *T
}

type superSidecarCache[T any] struct {
	mu      sync.RWMutex
	entries map[string]superSidecarCacheEntry[T]
}

func (c *superSidecarCache[T]) get(path string, maxBytes int64, parse func([]byte) *T) *T {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	clean := filepath.Clean(path)
	info, err := os.Stat(clean)
	if err != nil {
		c.mu.Lock()
		delete(c.entries, clean)
		c.mu.Unlock()
		return nil
	}
	key := statSuperStoreKey(info)

	c.mu.RLock()
	if entry, ok := c.entries[clean]; ok && entry.key == key {
		val := entry.val
		c.mu.RUnlock()
		return val
	}
	c.mu.RUnlock()

	raw, fdInfo, opened := readBoundedSnapshotFileWithInfo(clean, maxBytes)
	if !opened || fdInfo == nil {
		c.mu.Lock()
		delete(c.entries, clean)
		c.mu.Unlock()
		return nil
	}
	finalKey := statSuperStoreKey(fdInfo)
	var val *T
	if len(raw) > 0 {
		val = parse(raw)
	}
	c.mu.Lock()
	if c.entries == nil || len(c.entries) > 64 {
		c.entries = map[string]superSidecarCacheEntry[T]{}
	}
	c.entries[clean] = superSidecarCacheEntry[T]{key: finalKey, val: val}
	c.mu.Unlock()
	return val
}

var (
	superStatuslineCache       superSidecarCache[superStatusline]
	superClaudeStatuslineCache superSidecarCache[superClaudeStatusline]
	superQuotaCacheStore       superSidecarCache[superQuotaCache]
)

func cleanSnapshotRFC3339(raw string) string {
	ts := strings.TrimSpace(raw)
	if ts == "" || len(ts) > 64 {
		return ""
	}
	if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
		return ""
	}
	return ts
}

func cleanIntPct(v *int) *int {
	if v == nil || *v < 0 || *v > 100 {
		return nil
	}
	c := *v
	return &c
}

func cleanFloatPct(v *float64) *float64 {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 || *v > 100 {
		return nil
	}
	c := math.Round(*v*10) / 10
	return &c
}

func cleanResetMS(v *int64) *int64 {
	if v == nil || *v <= 86400000 {
		return nil
	}
	c := *v
	return &c
}

func cleanQuotaResetText(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || s == "-" || len(s) > superQuotaResetMaxBytes || strings.ContainsFunc(s, unicode.IsControl) {
		return ""
	}
	return s
}

func readSuperStatusline(path string) *superStatusline {
	return superStatuslineCache.get(path, superStatuslineMaxBytes, parseSuperStatusline)
}

func parseSuperStatusline(raw []byte) *superStatusline {
	var in superStatusline
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil
	}
	return cleanSuperStatusline(in)
}

func cleanSuperStatusline(in superStatusline) *superStatusline {
	out := superStatusline{}
	if slot := strings.TrimSpace(in.Slot); slot != "" && superSlotPattern.MatchString(slot) {
		out.Slot = slot
	}
	if model := strings.TrimSpace(in.Model); model != "" && len(model) <= superStatuslineModelMax && !strings.ContainsFunc(model, unicode.IsControl) {
		out.Model = model
	}
	out.CtxPct = cleanFloatPct(in.CtxPct)
	if in.CtxUsed != nil && *in.CtxUsed >= 0 {
		v := *in.CtxUsed
		out.CtxUsed = &v
	}
	if in.CtxSize != nil && *in.CtxSize > 0 {
		v := *in.CtxSize
		out.CtxSize = &v
	}
	out.Quota5hPct = cleanIntPct(in.Quota5hPct)
	if out.Quota5hPct != nil {
		out.Quota5hResetMS = cleanResetMS(in.Quota5hResetMS)
	}
	out.QuotaWeekPct = cleanIntPct(in.QuotaWeekPct)
	if out.QuotaWeekPct != nil {
		out.QuotaWeekResetMS = cleanResetMS(in.QuotaWeekResetMS)
	}
	out.Quota3p5hPct = cleanIntPct(in.Quota3p5hPct)
	if out.Quota3p5hPct != nil {
		out.Quota3p5hResetMS = cleanResetMS(in.Quota3p5hResetMS)
	}
	out.Quota3pWeekPct = cleanIntPct(in.Quota3pWeekPct)
	if out.Quota3pWeekPct != nil {
		out.Quota3pWeekResetMS = cleanResetMS(in.Quota3pWeekResetMS)
	}
	out.UpdatedAt = cleanSnapshotRFC3339(in.UpdatedAt)
	if out.Model == "" && out.CtxPct == nil && out.Quota5hPct == nil && out.QuotaWeekPct == nil &&
		out.Quota3p5hPct == nil && out.Quota3pWeekPct == nil {
		return nil
	}
	return &out
}

func readSuperClaudeStatusline(path string) *superClaudeStatusline {
	return superClaudeStatuslineCache.get(path, superStatuslineMaxBytes, parseSuperClaudeStatusline)
}

func parseSuperClaudeStatusline(raw []byte) *superClaudeStatusline {
	var in superClaudeStatusline
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil
	}
	out := superClaudeStatusline{
		FiveHourPct: cleanIntPct(in.FiveHourPct),
		SevenDayPct: cleanIntPct(in.SevenDayPct),
		UpdatedAt:   cleanSnapshotRFC3339(in.UpdatedAt),
	}
	if out.FiveHourPct != nil {
		out.FiveHourResetMS = cleanResetMS(in.FiveHourResetMS)
	}
	if out.SevenDayPct != nil {
		out.SevenDayResetMS = cleanResetMS(in.SevenDayResetMS)
	}
	if out.FiveHourPct == nil && out.SevenDayPct == nil {
		return nil
	}
	return &out
}

func readSuperQuotaCache(path string) *superQuotaCache {
	return superQuotaCacheStore.get(path, superQuotaCacheMaxBytes, parseSuperQuotaCache)
}

func parseSuperQuotaCache(raw []byte) *superQuotaCache {
	var in superQuotaCache
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil
	}
	slots := make([]superQuotaCacheSlot, 0, len(in.Slots))
	seen := make(map[string]bool, len(in.Slots))
	for _, s := range in.Slots {
		if len(slots) >= superQuotaCacheMaxSlots {
			break
		}
		name := strings.TrimSpace(s.Slot)
		if name == "" || !superSlotPattern.MatchString(name) || seen[name] {
			continue
		}
		clean := superQuotaCacheSlot{
			Slot:          name,
			Active:        s.Active,
			Gemini5hPct:   cleanFloatPct(s.Gemini5hPct),
			GeminiWeekPct: cleanFloatPct(s.GeminiWeekPct),
			Tp5hPct:       cleanFloatPct(s.Tp5hPct),
			TpWeekPct:     cleanFloatPct(s.TpWeekPct),
		}
		if clean.Gemini5hPct != nil {
			clean.Gemini5hReset = cleanQuotaResetText(s.Gemini5hReset)
		}
		if clean.GeminiWeekPct != nil {
			clean.GeminiWeekReset = cleanQuotaResetText(s.GeminiWeekReset)
		}
		if clean.Gemini5hPct == nil && clean.GeminiWeekPct == nil && clean.Tp5hPct == nil && clean.TpWeekPct == nil {
			continue
		}
		seen[name] = true
		slots = append(slots, clean)
	}
	if len(slots) == 0 {
		return nil
	}
	return &superQuotaCache{
		UpdatedAt: cleanSnapshotRFC3339(in.UpdatedAt),
		Slots:     slots,
	}
}

func superProfileStatKeys(cfg Config) (string, string) {
	home := strings.TrimSpace(cfg.SuperHome)
	if home == "" {
		return "missing", "missing"
	}
	superJSONKey := statFileKeyString(filepath.Join(home, "super.json"))
	primarySessKey := statFileKeyString(filepath.Join(home, "state", "super-session.json"))
	sessDir := filepath.Join(home, "state", "super-sessions")
	entries, err := os.ReadDir(sessDir)
	if err != nil || len(entries) == 0 {
		return superJSONKey, primarySessKey
	}
	parts := []string{"primary=" + primarySessKey}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		parts = append(parts, name+"="+statFileKeyString(filepath.Join(sessDir, name)))
	}
	return superJSONKey, strings.Join(parts, "|")
}

func serveSuperQuota(w http.ResponseWriter, r *http.Request, cfg Config) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	superJSONKey, superSessionKey := superProfileStatKeys(cfg)
	routing := readSuperRoutingState(cfg)
	defaultName, primary, session, activeSource := activeSuperStatusSourceNamed(cfg)
	terminalStatus := readCodexTerminalStatusFor(r.Context(), cfg, session, defaultName, primary)
	var defaultActive *activeSuperStatus
	if session.Kind == "codex" {
		defaultActive = terminalStatus
	} else {
		defaultActive = readActiveSuperStatus(session, activeSource)
	}
	var multiStatuses map[string]*activeSuperStatus
	if routing.MultiSuper {
		multiStatuses = make(map[string]*activeSuperStatus, len(routing.Profiles))
		for _, prof := range routing.Profiles {
			if prof.Name == defaultName {
				if defaultActive != nil {
					multiStatuses[prof.Name] = defaultActive
				}
				continue
			}
			sess, src := superStatusSourceFor(cfg, prof.Name, primary)
			var st *activeSuperStatus
			if sess.Kind == "codex" {
				st = readCodexTerminalStatusFor(r.Context(), cfg, sess, prof.Name, primary)
			} else {
				st = readActiveSuperStatus(sess, src)
			}
			if st != nil {
				multiStatuses[prof.Name] = st
			}
		}
	}
	terminalRevision, _ := json.Marshal(terminalStatus)
	multiStatusesRevision, _ := json.Marshal(multiStatuses)
	etagParts := []string{
		"quota",
		statFileKeyString(cfg.StatuslineFile),
		statFileKeyString(cfg.ClaudeStatuslineFile),
		statFileKeyString(cfg.QuotaCacheFile),
		statFileKeyString(activeSource),
		string(terminalRevision),
		string(multiStatusesRevision),
		superJSONKey,
		superSessionKey,
	}
	etagParts = append(etagParts, allSuperStatusSourceKeys(cfg)...)
	fastETag := hashSuperETag(etagParts...)
	writeSuperJSONWithFastETag(w, r, fastETag, func() (any, error) {
		resp := map[string]any{}
		if sl := readSuperStatusline(cfg.StatuslineFile); sl != nil {
			resp["statusline"] = sl
		}
		if cl := readSuperClaudeStatusline(cfg.ClaudeStatuslineFile); cl != nil {
			resp["claude_statusline"] = cl
		}
		if qc := readSuperQuotaCache(cfg.QuotaCacheFile); qc != nil {
			resp["quota_cache"] = qc
		}
		if sp := readSuperProfileSummary(cfg); sp != nil {
			resp["super_profile"] = sp
		}
		if routing.MultiSuper {
			resp["super_profiles"] = routing.Profiles
			resp["default_super"] = routing.DefaultSuper
			if len(routing.Routes) > 0 {
				resp["super_routes"] = routing.Routes
			}
			if len(multiStatuses) > 0 {
				resp["super_statuses"] = multiStatuses
			}
		}
		if session.Kind == "codex" {
			resp["active_status"] = terminalStatus
		} else if session.Exists || len(resp) > 0 {
			resp["active_status"] = defaultActive
		}
		return resp, nil
	})
}

func serveSuperConfig(w http.ResponseWriter, r *http.Request, cfg Config) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	writeSuperJSON(w, r, cfg.PublicConfig())
}

func canonicalIncludeKey(includeIDs map[string]bool) string {
	if len(includeIDs) == 0 {
		return ""
	}
	keys := make([]string, 0, len(includeIDs))
	for id := range includeIDs {
		keys = append(keys, id)
	}
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

func serveSuperThreads(w http.ResponseWriter, r *http.Request, cfg Config) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Allow", "GET, HEAD, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	fullMode := q.Get("full") == "1" || strings.EqualFold(q.Get("full"), "true")
	includeQuota := q.Get("quota") != "0" && q.Get("include_quota") != "0"

	if !fullMode {
		doneLimit, ok := parseSuperIntQuery(r, "done_limit", superDefaultDoneLimit, 0, superMaxDoneLimit)
		if !ok {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "done_limit 参数不合法", http.StatusBadRequest)
			return
		}
		doneOffset, ok := parseSuperIntQuery(r, "done_offset", 0, 0, 1000000)
		if !ok {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "done_offset 参数不合法", http.StatusBadRequest)
			return
		}
		filter := strings.TrimSpace(q.Get("filter"))
		if filter != "" && filter != "all" && filter != "active" && filter != "working" && filter != "done" {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "filter 参数不合法", http.StatusBadRequest)
			return
		}
		includeIDs := parseSuperIncludeIDs(q.Get("include"))

		entry, err := loadSuperStoreEntryCached(cfg.ThreadsFile)
		if err != nil {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "无法读取看板数据", http.StatusInternalServerError)
			return
		}

		normFilter := filter
		if normFilter == "" {
			normFilter = "all"
		}
		imgRoots := superImageRoots(cfg.imageRoots())
		superJSONKey, superSessionKey := superProfileStatKeys(cfg)
		quotaFlag := "0"
		quotaSLKey, quotaCLKey, quotaQCKey := "", "", ""
		if includeQuota {
			quotaFlag = "1"
			quotaSLKey = statFileKeyString(cfg.StatuslineFile)
			quotaCLKey = statFileKeyString(cfg.ClaudeStatuslineFile)
			quotaQCKey = statFileKeyString(cfg.QuotaCacheFile)
		}
		staleBucket := "0"
		if entry.hasPendingDelivery {
			staleBucket = strconv.FormatInt(time.Now().Unix()/60, 10)
		}
		fastETag := hashSuperETag(
			"threads",
			entry.statKeyStr,
			superJSONKey,
			superSessionKey,
			quotaFlag,
			quotaSLKey,
			quotaCLKey,
			quotaQCKey,
			normFilter,
			strconv.Itoa(doneLimit),
			strconv.Itoa(doneOffset),
			canonicalIncludeKey(includeIDs),
			strings.Join(imgRoots, "\x1f"),
			staleBucket,
		)

		writeSuperJSONWithFastETag(w, r, fastETag, func() (any, error) {
			ordered := entry.sortedThreads
			now := time.Now()
			var selected []superThread
			var doneTotal, doneStart, doneReturned int
			var hasMore bool

			switch filter {
			case "active":
				var active []superThread
				for _, th := range ordered {
					if !th.Done || includeIDs[th.ID] {
						active = append(active, th)
					}
				}
				selected = sortSuperPinnedFirst(active)
			case "working":
				var working []superThread
				for _, th := range ordered {
					if th.Working || includeIDs[th.ID] {
						working = append(working, th)
					}
				}
				selected = sortSuperPinnedFirst(working)
			case "done":
				var allDone []superThread
				for _, th := range ordered {
					if th.Done {
						allDone = append(allDone, th)
					}
				}
				allDone = sortSuperPinnedFirst(allDone)
				doneTotal = len(allDone)
				doneStart = doneOffset
				if doneStart > doneTotal {
					doneStart = doneTotal
				}
				doneEnd := doneStart + doneLimit
				if doneEnd > doneTotal {
					doneEnd = doneTotal
				}
				selected = append(selected, allDone[doneStart:doneEnd]...)
				doneReturned = len(selected)
				hasMore = doneEnd < doneTotal
				if len(includeIDs) > 0 {
					present := make(map[string]bool, len(selected))
					for _, th := range selected {
						present[th.ID] = true
					}
					for _, th := range ordered {
						if includeIDs[th.ID] && !present[th.ID] {
							selected = append(selected, th)
						}
					}
				}
			default:
				var foldedIdx []int
				keep := make([]bool, len(ordered))
				for i, th := range ordered {
					if isSuperPriorityThread(th) {
						keep[i] = true
					} else {
						foldedIdx = append(foldedIdx, i)
					}
				}
				doneTotal = len(foldedIdx)
				doneStart = doneOffset
				if doneStart > doneTotal {
					doneStart = doneTotal
				}
				doneEnd := doneStart + doneLimit
				if doneEnd > doneTotal {
					doneEnd = doneTotal
				}
				for _, idx := range foldedIdx[doneStart:doneEnd] {
					keep[idx] = true
				}
				doneReturned = doneEnd - doneStart
				hasMore = doneEnd < doneTotal
				if len(includeIDs) > 0 {
					for i, th := range ordered {
						if includeIDs[th.ID] {
							keep[i] = true
						}
					}
				}
				selected = make([]superThread, 0, len(ordered))
				for i, th := range ordered {
					if keep[i] {
						selected = append(selected, th)
					}
				}
			}

			routing := readSuperRoutingState(cfg)
			resp := map[string]any{
				"counts":         entry.counts,
				"updated_at":     entry.updatedAt,
				"image_roots":    imgRoots,
				"threads":        publicSuperThreadSummariesWithRouting(selected, entry.runtimes, entry.threadSupers, routing, now),
				"summary":        true,
				"done_total":     doneTotal,
				"done_offset":    doneStart,
				"done_limit":     doneLimit,
				"done_returned":  doneReturned,
				"done_remaining": max(0, doneTotal-(doneStart+doneReturned)),
				"has_more":       hasMore,
			}
			if includeQuota {
				if sl := readSuperStatusline(cfg.StatuslineFile); sl != nil {
					resp["statusline"] = sl
				}
				if cl := readSuperClaudeStatusline(cfg.ClaudeStatuslineFile); cl != nil {
					resp["claude_statusline"] = cl
				}
				if qc := readSuperQuotaCache(cfg.QuotaCacheFile); qc != nil {
					resp["quota_cache"] = qc
				}
			}
			if sp := readSuperProfileSummary(cfg); sp != nil {
				resp["super_profile"] = sp
			}
			if routing.MultiSuper {
				resp["super_profiles"] = routing.Profiles
				resp["default_super"] = routing.DefaultSuper
				if len(routing.Routes) > 0 {
					resp["super_routes"] = routing.Routes
				}
			}
			return resp, nil
		})
		return
	}

	entry, err := loadSuperStoreEntryCached(cfg.ThreadsFile)
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "无法读取看板数据", http.StatusInternalServerError)
		return
	}
	ordered := entry.sortedThreads
	now := time.Now()
	routing := readSuperRoutingState(cfg)
	views := make([]superThreadView, len(ordered))
	for i, th := range ordered {
		msgPath := superThreadMessagesPath(cfg.ThreadsFile, th.ID)
		msgEntry, msgErr := loadSuperMessagesEntryCached(msgPath)
		if msgErr != nil {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "无法读取看板消息", http.StatusInternalServerError)
			return
		}
		v := publicSuperThreadWithMessagesAndRuntime(th, msgEntry.visible, entry.runtimes[th.ID], now)
		applySuperOwnershipView(&v, routing, th.ID, entry.threadSupers[th.ID])
		views[i] = v
	}
	resp := map[string]any{
		"counts":      entry.counts,
		"updated_at":  entry.updatedAt,
		"image_roots": superImageRoots(cfg.imageRoots()),
		"threads":     views,
	}
	if includeQuota {
		if sl := readSuperStatusline(cfg.StatuslineFile); sl != nil {
			resp["statusline"] = sl
		}
		if cl := readSuperClaudeStatusline(cfg.ClaudeStatuslineFile); cl != nil {
			resp["claude_statusline"] = cl
		}
		if qc := readSuperQuotaCache(cfg.QuotaCacheFile); qc != nil {
			resp["quota_cache"] = qc
		}
	}
	if sp := readSuperProfileSummary(cfg); sp != nil {
		resp["super_profile"] = sp
	}
	if routing.MultiSuper {
		resp["super_profiles"] = routing.Profiles
		resp["default_super"] = routing.DefaultSuper
		if len(routing.Routes) > 0 {
			resp["super_routes"] = routing.Routes
		}
	}
	writeSuperJSON(w, r, resp)
}

func isPathWithinRoot(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || filepath.IsAbs(rel) {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func isSensitiveSuperLocalPath(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	clean := filepath.ToSlash(filepath.Clean(s))
	lower := strings.ToLower(clean)
	for _, seg := range strings.Split(lower, "/") {
		if seg == "" {
			continue
		}
		if superFilesSensitiveNames[seg] || superLocalSensitiveSegments[seg] {
			return true
		}
	}
	for _, prefix := range superLocalSensitivePrefixes {
		if lower == prefix || strings.HasPrefix(lower, prefix+"/") {
			return true
		}
	}
	return false
}

func isMacOSSystemPrefixAlias(cleanPath, realPath string) bool {
	for _, prefix := range []string{"/tmp/", "/var/", "/etc/"} {
		if strings.HasPrefix(cleanPath, prefix) && realPath == "/private"+cleanPath {
			return true
		}
	}
	return false
}

// resolveReadableSuperPath validates any locally readable absolute file path
// without imposing a super/threads directory whitelist. Only login auth
// (enforced by the router) and sensitive credential/system path guards apply.
func resolveReadableSuperPath(rawPath, noun string) (string, int, string) {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		return "", http.StatusBadRequest, "缺少" + noun + "路径"
	}
	if strings.ContainsRune(rawPath, 0) || strings.HasSuffix(rawPath, "/") {
		return "", http.StatusBadRequest, "非法" + noun + "路径"
	}
	for _, seg := range strings.Split(rawPath, "/") {
		if seg == ".." || seg == "." {
			return "", http.StatusForbidden, noun + "路径不允许包含相对路径段"
		}
	}
	if !filepath.IsAbs(rawPath) {
		return "", http.StatusForbidden, noun + "路径必须为绝对路径"
	}
	cleanPath := filepath.Clean(rawPath)
	if cleanPath != rawPath || cleanPath == "/" {
		return "", http.StatusForbidden, "非法" + noun + "路径"
	}
	if isSensitiveSuperLocalPath(cleanPath) {
		return "", http.StatusForbidden, "禁止访问敏感系统或凭据文件"
	}

	realPath, err := filepath.EvalSymlinks(cleanPath)
	if err != nil && os.IsNotExist(err) {
		if migrated, ok := migratedLegacyThreadPath(cleanPath); ok {
			if rp, merr := filepath.EvalSymlinks(migrated); merr == nil {
				realPath, err = rp, nil
			}
		}
	}
	if err != nil {
		if os.IsNotExist(err) {
			if strings.HasSuffix(noun, "文件") {
				return "", http.StatusNotFound, noun + "不存在"
			}
			return "", http.StatusNotFound, noun + "文件不存在"
		}
		if os.IsPermission(err) {
			return "", http.StatusForbidden, "没有访问权限"
		}
		return "", http.StatusInternalServerError, "无法解析" + noun + "路径"
	}
	realPath = filepath.Clean(realPath)
	if isSensitiveSuperLocalPath(realPath) {
		return "", http.StatusForbidden, "禁止访问敏感系统或凭据文件"
	}
	return realPath, 0, ""
}

func resolveAllowedReportPath(rawPath string, allowedRoots []string) (string, int, string) {
	return resolveAllowedSuperPath(rawPath, allowedRoots, "报告")
}

func resolveAllowedSuperPath(rawPath string, allowedRoots []string, noun string) (string, int, string) {
	return resolveAllowedSuperPathWithPairs(rawPath, superAllowedRootPairs(allowedRoots), noun)
}

func resolveAllowedSuperPathWithPairs(rawPath string, pairs []superRootPair, noun string) (string, int, string) {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		return "", http.StatusBadRequest, "缺少" + noun + "路径"
	}
	if strings.ContainsRune(rawPath, 0) || strings.HasSuffix(rawPath, "/") {
		return "", http.StatusBadRequest, "非法" + noun + "路径"
	}
	for _, seg := range strings.Split(rawPath, "/") {
		if seg == ".." || seg == "." {
			return "", http.StatusForbidden, noun + "路径不允许包含相对路径段"
		}
	}
	if !filepath.IsAbs(rawPath) {
		return "", http.StatusForbidden, noun + "路径必须为绝对路径"
	}
	cleanPath := filepath.Clean(rawPath)
	if cleanPath != rawPath || cleanPath == "/" {
		return "", http.StatusForbidden, "非法" + noun + "路径"
	}

	realPath, err := filepath.EvalSymlinks(cleanPath)
	if err != nil && os.IsNotExist(err) {
		if migrated, ok := migratedLegacyThreadPath(cleanPath); ok {
			if rp, merr := filepath.EvalSymlinks(migrated); merr == nil {
				realPath, err = rp, nil
			}
		}
	}
	if err != nil {
		if os.IsNotExist(err) {
			inLexicalRoot := false
			for _, pair := range pairs {
				if isPathWithinRoot(pair.lexical, cleanPath) {
					inLexicalRoot = true
					break
				}
			}
			if !inLexicalRoot {
				return "", http.StatusForbidden, noun + "路径不在允许目录内"
			}
			return "", http.StatusNotFound, noun + "文件不存在"
		}
		if os.IsPermission(err) {
			return "", http.StatusForbidden, "没有访问权限"
		}
		return "", http.StatusInternalServerError, "无法解析" + noun + "路径"
	}
	realPath = filepath.Clean(realPath)

	allowed := false
	for _, pair := range pairs {
		if isPathWithinRoot(pair.resolved, realPath) {
			allowed = true
			break
		}
	}
	if !allowed {
		return "", http.StatusForbidden, noun + "路径不在允许目录内"
	}
	return realPath, 0, ""
}

func superImageRoots(allowedRoots []string) []string {
	roots := make([]string, 0, len(allowedRoots))
	for _, root := range allowedRoots {
		if clean := filepath.Clean(root); filepath.IsAbs(clean) && clean != "/" {
			roots = append(roots, clean)
		}
	}
	return roots
}

func hasSuperImageExtension(name string) bool {
	return superImageExtensions[strings.ToLower(filepath.Ext(name))]
}

type superThumbCacheKey struct {
	path        string
	modTimeNano int64
	size        int64
	width       int
}

type superThumbCacheEntry struct {
	key         superThumbCacheKey
	data        []byte
	contentType string
	etag        string
}

type superThumbLRU struct {
	mu         sync.Mutex
	byKey      map[superThumbCacheKey]*list.Element
	order      *list.List // front = MRU, back = LRU
	totalBytes int64
	maxEntries int
	maxBytes   int64
}

func newSuperThumbLRU(maxEntries int, maxBytes int64) *superThumbLRU {
	return &superThumbLRU{
		byKey:      map[superThumbCacheKey]*list.Element{},
		order:      list.New(),
		maxEntries: maxEntries,
		maxBytes:   maxBytes,
	}
}

func (c *superThumbLRU) get(key superThumbCacheKey) (*superThumbCacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.byKey[key]; ok {
		c.order.MoveToFront(el)
		return el.Value.(*superThumbCacheEntry), true
	}
	return nil, false
}

func (c *superThumbLRU) put(entry *superThumbCacheEntry) {
	if entry == nil {
		return
	}
	entryBytes := int64(len(entry.data))
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.maxBytes > 0 && entryBytes > c.maxBytes {
		if oldEl, ok := c.byKey[entry.key]; ok {
			old := oldEl.Value.(*superThumbCacheEntry)
			c.totalBytes -= int64(len(old.data))
			c.order.Remove(oldEl)
			delete(c.byKey, entry.key)
		}
		return
	}
	if el, ok := c.byKey[entry.key]; ok {
		old := el.Value.(*superThumbCacheEntry)
		c.totalBytes -= int64(len(old.data))
		el.Value = entry
		c.totalBytes += entryBytes
		c.order.MoveToFront(el)
	} else {
		el = c.order.PushFront(entry)
		c.byKey[entry.key] = el
		c.totalBytes += entryBytes
	}
	for (c.maxEntries > 0 && c.order.Len() > c.maxEntries) || (c.maxBytes > 0 && c.totalBytes > c.maxBytes) {
		back := c.order.Back()
		if back == nil {
			break
		}
		old := back.Value.(*superThumbCacheEntry)
		c.totalBytes -= int64(len(old.data))
		c.order.Remove(back)
		delete(c.byKey, old.key)
	}
	if c.totalBytes < 0 {
		c.totalBytes = 0
	}
}

var superImageThumbCache = newSuperThumbLRU(superThumbCacheMaxEntries, superThumbCacheMaxBytes)

func parseSuperThumbWidth(raw string) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	w, err := strconv.Atoi(raw)
	if err != nil || w <= 0 || w >= superThumbMaxInputWidth {
		return 0
	}
	switch {
	case w <= 320:
		return 320
	case w <= 640:
		return 640
	default:
		return 960
	}
}

type superBoxSpan struct {
	start  int
	end    int
	wStart uint32
	wEnd   uint32
}

const superBoxWeightScale = 256

func buildSuperBoxSpans(srcN, dstN int) []superBoxSpan {
	spans := make([]superBoxSpan, dstN)
	scale := float64(srcN) / float64(dstN)
	for d := 0; d < dstN; d++ {
		f0 := float64(d) * scale
		f1 := float64(d+1) * scale
		i0 := int(math.Floor(f0))
		i1 := int(math.Ceil(f1)) - 1
		if i0 < 0 {
			i0 = 0
		}
		if i1 >= srcN {
			i1 = srcN - 1
		}
		if i1 < i0 {
			i1 = i0
		}
		if i0 == i1 {
			ov := math.Min(f1, float64(i0+1)) - math.Max(f0, float64(i0))
			w := uint32(math.Round(ov * superBoxWeightScale))
			if w == 0 {
				w = 1
			}
			spans[d] = superBoxSpan{start: i0, end: i0, wStart: w, wEnd: w}
			continue
		}
		ovStart := float64(i0+1) - f0
		ovEnd := f1 - float64(i1)
		wStart := uint32(math.Round(ovStart * superBoxWeightScale))
		wEnd := uint32(math.Round(ovEnd * superBoxWeightScale))
		if wStart == 0 && i0 < i1 {
			i0++
			wStart = superBoxWeightScale
		}
		if wEnd == 0 && i1 > i0 {
			i1--
			wEnd = superBoxWeightScale
		}
		if i0 == i1 && wStart == 0 {
			wStart = 1
		}
		spans[d] = superBoxSpan{start: i0, end: i1, wStart: wStart, wEnd: wEnd}
	}
	return spans
}

func superBoxSpanWeight(sp superBoxSpan, idx int) uint64 {
	if idx == sp.start {
		return uint64(sp.wStart)
	}
	if idx == sp.end {
		return uint64(sp.wEnd)
	}
	return superBoxWeightScale
}

func clampByte(v uint64) uint8 {
	if v > 255 {
		return 255
	}
	return uint8(v)
}

func resizeSuperImageBoxDownscale(src image.Image, targetW int) (*image.NRGBA, bool) {
	bounds := src.Bounds()
	srcW, srcH := bounds.Dx(), bounds.Dy()
	dstW := targetW
	dstH := int(math.Round(float64(srcH) * float64(dstW) / float64(srcW)))
	if dstH < 1 {
		dstH = 1
	}

	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
	xSpans := buildSuperBoxSpans(srcW, dstW)
	ySpans := buildSuperBoxSpans(srcH, dstH)
	minX, minY := bounds.Min.X, bounds.Min.Y
	hasAlpha := false

	switch s := src.(type) {
	case *image.YCbCr:
		for dy := 0; dy < dstH; dy++ {
			ys := ySpans[dy]
			dstRow := dy * dst.Stride
			for dx := 0; dx < dstW; dx++ {
				xs := xSpans[dx]
				var sumR, sumG, sumB, sumW uint64
				for sy := ys.start; sy <= ys.end; sy++ {
					wy := superBoxSpanWeight(ys, sy)
					py := minY + sy
					for sx := xs.start; sx <= xs.end; sx++ {
						w := wy * superBoxSpanWeight(xs, sx)
						px := minX + sx
						r, g, b := color.YCbCrToRGB(s.Y[s.YOffset(px, py)], s.Cb[s.COffset(px, py)], s.Cr[s.COffset(px, py)])
						sumR += w * uint64(r)
						sumG += w * uint64(g)
						sumB += w * uint64(b)
						sumW += w
					}
				}
				di := dstRow + dx*4
				half := sumW / 2
				dst.Pix[di+0] = clampByte((sumR + half) / sumW)
				dst.Pix[di+1] = clampByte((sumG + half) / sumW)
				dst.Pix[di+2] = clampByte((sumB + half) / sumW)
				dst.Pix[di+3] = 255
			}
		}
		return dst, false

	case *image.NRGBA:
		for dy := 0; dy < dstH; dy++ {
			ys := ySpans[dy]
			dstRow := dy * dst.Stride
			for dx := 0; dx < dstW; dx++ {
				xs := xSpans[dx]
				var sumR, sumG, sumB, sumA, sumW uint64
				for sy := ys.start; sy <= ys.end; sy++ {
					wy := superBoxSpanWeight(ys, sy)
					rowOff := sy * s.Stride
					for sx := xs.start; sx <= xs.end; sx++ {
						w := wy * superBoxSpanWeight(xs, sx)
						off := rowOff + sx*4
						a := uint64(s.Pix[off+3])
						if a != 255 {
							hasAlpha = true
						}
						wa := w * a
						sumR += wa * uint64(s.Pix[off+0])
						sumG += wa * uint64(s.Pix[off+1])
						sumB += wa * uint64(s.Pix[off+2])
						sumA += wa
						sumW += w
					}
				}
				di := dstRow + dx*4
				outA := (sumA + sumW/2) / sumW
				if sumA == 0 || outA == 0 {
					continue
				}
				halfA := sumA / 2
				dst.Pix[di+0] = clampByte((sumR + halfA) / sumA)
				dst.Pix[di+1] = clampByte((sumG + halfA) / sumA)
				dst.Pix[di+2] = clampByte((sumB + halfA) / sumA)
				dst.Pix[di+3] = clampByte(outA)
			}
		}
		return dst, hasAlpha

	case *image.RGBA:
		for dy := 0; dy < dstH; dy++ {
			ys := ySpans[dy]
			dstRow := dy * dst.Stride
			for dx := 0; dx < dstW; dx++ {
				xs := xSpans[dx]
				var sumR, sumG, sumB, sumA, sumW uint64
				for sy := ys.start; sy <= ys.end; sy++ {
					wy := superBoxSpanWeight(ys, sy)
					rowOff := sy * s.Stride
					for sx := xs.start; sx <= xs.end; sx++ {
						w := wy * superBoxSpanWeight(xs, sx)
						off := rowOff + sx*4
						a := uint64(s.Pix[off+3])
						if a != 255 {
							hasAlpha = true
						}
						sumR += w * uint64(s.Pix[off+0])
						sumG += w * uint64(s.Pix[off+1])
						sumB += w * uint64(s.Pix[off+2])
						sumA += w * a
						sumW += w
					}
				}
				di := dstRow + dx*4
				outA := (sumA + sumW/2) / sumW
				if sumA == 0 || outA == 0 {
					continue
				}
				halfA := sumA / 2
				dst.Pix[di+0] = clampByte((sumR*255 + halfA) / sumA)
				dst.Pix[di+1] = clampByte((sumG*255 + halfA) / sumA)
				dst.Pix[di+2] = clampByte((sumB*255 + halfA) / sumA)
				dst.Pix[di+3] = clampByte(outA)
			}
		}
		return dst, hasAlpha

	case *image.Paletted:
		var pal [256]struct{ pr, pg, pb, a uint64 }
		for i, c := range s.Palette {
			if i >= len(pal) {
				break
			}
			r16, g16, b16, a16 := c.RGBA()
			pal[i].pr = uint64(r16 >> 8)
			pal[i].pg = uint64(g16 >> 8)
			pal[i].pb = uint64(b16 >> 8)
			pal[i].a = uint64(a16 >> 8)
		}
		for dy := 0; dy < dstH; dy++ {
			ys := ySpans[dy]
			dstRow := dy * dst.Stride
			for dx := 0; dx < dstW; dx++ {
				xs := xSpans[dx]
				var sumR, sumG, sumB, sumA, sumW uint64
				for sy := ys.start; sy <= ys.end; sy++ {
					wy := superBoxSpanWeight(ys, sy)
					rowOff := sy * s.Stride
					for sx := xs.start; sx <= xs.end; sx++ {
						w := wy * superBoxSpanWeight(xs, sx)
						pe := pal[s.Pix[rowOff+sx]]
						if pe.a != 255 {
							hasAlpha = true
						}
						sumR += w * pe.pr
						sumG += w * pe.pg
						sumB += w * pe.pb
						sumA += w * pe.a
						sumW += w
					}
				}
				di := dstRow + dx*4
				outA := (sumA + sumW/2) / sumW
				if sumA == 0 || outA == 0 {
					continue
				}
				halfA := sumA / 2
				dst.Pix[di+0] = clampByte((sumR*255 + halfA) / sumA)
				dst.Pix[di+1] = clampByte((sumG*255 + halfA) / sumA)
				dst.Pix[di+2] = clampByte((sumB*255 + halfA) / sumA)
				dst.Pix[di+3] = clampByte(outA)
			}
		}
		return dst, hasAlpha

	default:
		for dy := 0; dy < dstH; dy++ {
			ys := ySpans[dy]
			dstRow := dy * dst.Stride
			for dx := 0; dx < dstW; dx++ {
				xs := xSpans[dx]
				var sumR, sumG, sumB, sumA, sumW uint64
				for sy := ys.start; sy <= ys.end; sy++ {
					wy := superBoxSpanWeight(ys, sy)
					py := minY + sy
					for sx := xs.start; sx <= xs.end; sx++ {
						w := wy * superBoxSpanWeight(xs, sx)
						r16, g16, b16, a16 := src.At(minX+sx, py).RGBA()
						if a16 != 0xffff {
							hasAlpha = true
						}
						sumR += w * uint64(r16>>8)
						sumG += w * uint64(g16>>8)
						sumB += w * uint64(b16>>8)
						sumA += w * uint64(a16>>8)
						sumW += w
					}
				}
				di := dstRow + dx*4
				outA := (sumA + sumW/2) / sumW
				if sumA == 0 || outA == 0 {
					continue
				}
				halfA := sumA / 2
				dst.Pix[di+0] = clampByte((sumR*255 + halfA) / sumA)
				dst.Pix[di+1] = clampByte((sumG*255 + halfA) / sumA)
				dst.Pix[di+2] = clampByte((sumB*255 + halfA) / sumA)
				dst.Pix[di+3] = clampByte(outA)
			}
		}
		return dst, hasAlpha
	}
}

func generateSuperImageThumbnail(f *os.File, fileSize int64, contentType string, targetW int) ([]byte, string, bool) {
	if targetW <= 0 || fileSize <= 0 {
		return nil, "", false
	}
	switch contentType {
	case "image/png", "image/jpeg", "image/gif":
	default:
		return nil, "", false
	}

	cfg, _, err := image.DecodeConfig(io.NewSectionReader(f, 0, fileSize))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width <= targetW {
		return nil, "", false
	}
	if int64(cfg.Width)*int64(cfg.Height) > superThumbMaxPixels {
		return nil, "", false
	}

	var src image.Image
	if contentType == "image/gif" {
		g, decErr := gif.DecodeAll(io.NewSectionReader(f, 0, fileSize))
		if decErr != nil || len(g.Image) != 1 {
			return nil, "", false
		}
		src = g.Image[0]
	} else {
		decoded, _, decErr := image.Decode(io.NewSectionReader(f, 0, fileSize))
		if decErr != nil {
			return nil, "", false
		}
		src = decoded
	}

	bounds := src.Bounds()
	if bounds.Dx() <= targetW || bounds.Dx() <= 0 || bounds.Dy() <= 0 || int64(bounds.Dx())*int64(bounds.Dy()) > superThumbMaxPixels {
		return nil, "", false
	}

	dst, hasAlpha := resizeSuperImageBoxDownscale(src, targetW)
	var buf bytes.Buffer
	if hasAlpha {
		enc := png.Encoder{CompressionLevel: png.BestSpeed}
		if err := enc.Encode(&buf, dst); err != nil {
			return nil, "", false
		}
		return buf.Bytes(), "image/png", true
	}
	opaqueView := &image.RGBA{Pix: dst.Pix, Stride: dst.Stride, Rect: dst.Rect}
	if err := jpeg.Encode(&buf, opaqueView, &jpeg.Options{Quality: superThumbJPEGQuality}); err != nil {
		return nil, "", false
	}
	return buf.Bytes(), "image/jpeg", true
}

func isSuperPathInUploadDir(uploadDir, realPath string) bool {
	raw := strings.TrimSpace(uploadDir)
	if raw == "" || !filepath.IsAbs(raw) {
		return false
	}
	cleanDir := filepath.Clean(raw)
	if cleanDir == "/" {
		return false
	}
	realUploadDir := resolveSuperRootDir(cleanDir)
	return isPathWithinRoot(realUploadDir, realPath)
}

func serveSuperImage(w http.ResponseWriter, r *http.Request, cfg Config) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	rawPath := r.URL.Query().Get("path")
	realPath, status, msg := resolveReadableSuperPath(rawPath, "图片")
	if status != 0 {
		http.Error(w, msg, status)
		return
	}
	if !hasSuperImageExtension(rawPath) || !hasSuperImageExtension(realPath) {
		http.Error(w, "只支持预览 PNG、JPEG、WebP、GIF 图片", http.StatusUnsupportedMediaType)
		return
	}

	f, err := os.OpenFile(realPath, os.O_RDONLY|openNoFollowFlag, 0)
	if err != nil {
		if isSymlinkLoopErr(err) {
			http.Error(w, "禁止访问符号链接目标", http.StatusForbidden)
			return
		}
		fileBrowserError(w, err)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		fileBrowserError(w, err)
		return
	}
	if !info.Mode().IsRegular() {
		http.Error(w, "只能读取普通图片文件", http.StatusBadRequest)
		return
	}
	if info.Size() > superImageMaxBytes {
		http.Error(w, superImageTooLarge, http.StatusRequestEntityTooLarge)
		return
	}

	head := make([]byte, superImageSniffBytes)
	n, err := f.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		fileBrowserError(w, err)
		return
	}
	contentType := http.DetectContentType(head[:n])
	if !superImageTypes[contentType] {
		http.Error(w, "只支持预览 PNG、JPEG、WebP、GIF 图片", http.StatusUnsupportedMediaType)
		return
	}

	inUploadDir := isSuperPathInUploadDir(cfg.UploadDir, realPath)
	origCacheControl := superImageCacheTTL
	thumbCacheControl := superImageThumbCacheTTL
	if inUploadDir {
		origCacheControl = superImageImmutableCacheTTL
		thumbCacheControl = superImageImmutableCacheTTL
	}

	if targetW := parseSuperThumbWidth(r.URL.Query().Get("w")); targetW > 0 {
		key := superThumbCacheKey{
			path:        realPath,
			modTimeNano: info.ModTime().UnixNano(),
			size:        info.Size(),
			width:       targetW,
		}
		entry, ok := superImageThumbCache.get(key)
		if !ok {
			if thumbData, thumbCT, built := generateSuperImageThumbnail(f, info.Size(), contentType, targetW); built {
				sum := sha256.Sum256(thumbData)
				entry = &superThumbCacheEntry{
					key:         key,
					data:        thumbData,
					contentType: thumbCT,
					etag:        fmt.Sprintf(`"thumb-%x-%x-%d-%x"`, key.modTimeNano, key.size, key.width, sum[:8]),
				}
				superImageThumbCache.put(entry)
				ok = true
			}
		}
		if ok && entry != nil {
			h.Set("Content-Type", entry.contentType)
			h.Set("Cache-Control", thumbCacheControl)
			h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
			h.Set("ETag", entry.etag)
			http.ServeContent(w, r, "", info.ModTime(), bytes.NewReader(entry.data))
			return
		}
	}

	h.Set("Content-Type", contentType)
	h.Set("Cache-Control", origCacheControl)
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	h.Set("ETag", fmt.Sprintf(`"%x-%x"`, info.ModTime().UnixNano(), info.Size()))
	http.ServeContent(w, r, "", info.ModTime(), io.NewSectionReader(f, 0, info.Size()))
}

func superMediaMimeByExt(name string) (string, string, bool) {
	ext := strings.ToLower(filepath.Ext(name))
	if ct, ok := superVideoMimeByExt[ext]; ok {
		return ext, ct, true
	}
	if ct, ok := superAudioMimeByExt[ext]; ok {
		return ext, ct, true
	}
	return ext, "", false
}

func matchesSuperMediaMagic(ext string, head []byte) bool {
	switch ext {
	case ".mp4", ".m4v", ".mov", ".m4a":
		if len(head) < 12 {
			return false
		}
		box := string(head[4:8])
		return box == "ftyp" || (ext == ".mov" && (box == "moov" || box == "mdat" || box == "wide" || box == "free"))
	case ".webm":
		return len(head) >= 4 && head[0] == 0x1a && head[1] == 0x45 && head[2] == 0xdf && head[3] == 0xa3
	case ".ogv", ".ogg", ".oga", ".opus":
		return bytes.HasPrefix(head, []byte("OggS"))
	case ".wav":
		return len(head) >= 12 && bytes.HasPrefix(head, []byte("RIFF")) && string(head[8:12]) == "WAVE"
	case ".flac":
		return bytes.HasPrefix(head, []byte("fLaC"))
	case ".mp3":
		return bytes.HasPrefix(head, []byte("ID3")) || (len(head) >= 2 && head[0] == 0xff && (head[1]&0xe0) == 0xe0)
	case ".aac":
		return bytes.HasPrefix(head, []byte("ADIF")) || (len(head) >= 2 && head[0] == 0xff && (head[1]&0xf6) == 0xf0)
	default:
		return false
	}
}

func serveSuperFile(w http.ResponseWriter, r *http.Request, cfg Config) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	rawPath := r.URL.Query().Get("path")
	realPath, status, msg := resolveReadableSuperPath(rawPath, "文件")
	if status != 0 {
		http.Error(w, msg, status)
		return
	}

	f, err := os.OpenFile(realPath, os.O_RDONLY|openNoFollowFlag, 0)
	if err != nil {
		if isSymlinkLoopErr(err) {
			http.Error(w, "禁止访问符号链接目标", http.StatusForbidden)
			return
		}
		fileBrowserError(w, err)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		fileBrowserError(w, err)
		return
	}
	if !info.Mode().IsRegular() {
		http.Error(w, "只能读取普通文件", http.StatusBadRequest)
		return
	}
	if info.Size() > superFileMaxBytes {
		http.Error(w, superFileTooLarge, http.StatusRequestEntityTooLarge)
		return
	}

	dlParam := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("download")))
	wantDownload := dlParam == "1" || dlParam == "true"

	head := make([]byte, superImageSniffBytes)
	n, err := f.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		fileBrowserError(w, err)
		return
	}
	head = head[:n]

	rawExt, rawMediaCT, rawIsMedia := superMediaMimeByExt(rawPath)
	realExt, realMediaCT, realIsMedia := superMediaMimeByExt(realPath)
	verifiedMediaCT := ""
	if rawIsMedia && realIsMedia && rawExt == realExt && rawMediaCT == realMediaCT && matchesSuperMediaMagic(realExt, head) {
		verifiedMediaCT = realMediaCT
	}

	asAttachment := wantDownload || verifiedMediaCT == ""
	contentType := "application/octet-stream"
	if verifiedMediaCT != "" {
		contentType = verifiedMediaCT
	}

	cacheControl := superImageCacheTTL
	if isSuperPathInUploadDir(cfg.UploadDir, realPath) {
		cacheControl = superImageImmutableCacheTTL
	}
	h.Set("Content-Type", contentType)
	h.Set("Cache-Control", cacheControl)
	if asAttachment {
		disp := mime.FormatMediaType("attachment", map[string]string{"filename": info.Name()})
		if disp == "" {
			disp = "attachment"
		}
		h.Set("Content-Disposition", disp)
		h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
		h.Set("ETag", fmt.Sprintf(`"%x-%x-dl"`, info.ModTime().UnixNano(), info.Size()))
	} else {
		h.Set("Content-Security-Policy", "default-src 'none'; media-src 'self'; style-src 'unsafe-inline'; sandbox")
		h.Set("ETag", fmt.Sprintf(`"%x-%x"`, info.ModTime().UnixNano(), info.Size()))
	}
	http.ServeContent(w, r, "", info.ModTime(), io.NewSectionReader(f, 0, info.Size()))
}

type superRootPair struct {
	lexical  string
	resolved string
}

type superRootResolveEntry struct {
	key       superStoreStatKey
	resolved  string
	expiresAt time.Time
}

var (
	superRootResolveCacheMu sync.RWMutex
	superRootResolveCache   = map[string]superRootResolveEntry{}
)

func resolveSuperRootDir(cleanRoot string) string {
	if cleanRoot == "" {
		return ""
	}
	linfo, err := os.Lstat(cleanRoot)
	if err != nil {
		return cleanRoot
	}
	key := statSuperStoreKey(linfo)
	now := time.Now()

	superRootResolveCacheMu.RLock()
	if entry, ok := superRootResolveCache[cleanRoot]; ok && entry.key == key && now.Before(entry.expiresAt) {
		superRootResolveCacheMu.RUnlock()
		return entry.resolved
	}
	superRootResolveCacheMu.RUnlock()

	realRoot, err := filepath.EvalSymlinks(cleanRoot)
	if err != nil {
		return cleanRoot
	}
	resolved := filepath.Clean(realRoot)

	superRootResolveCacheMu.Lock()
	if len(superRootResolveCache) > 128 {
		superRootResolveCache = map[string]superRootResolveEntry{}
	}
	superRootResolveCache[cleanRoot] = superRootResolveEntry{
		key:       key,
		resolved:  resolved,
		expiresAt: now.Add(30 * time.Second),
	}
	superRootResolveCacheMu.Unlock()
	return resolved
}

func superAllowedRootPairs(allowedRoots []string) []superRootPair {
	pairs := make([]superRootPair, 0, len(allowedRoots))
	for _, root := range allowedRoots {
		cleanRoot := filepath.Clean(root)
		pairs = append(pairs, superRootPair{
			lexical:  cleanRoot,
			resolved: resolveSuperRootDir(cleanRoot),
		})
	}
	return pairs
}

func inspectSuperReportEditPath(rawPath string) (string, os.FileInfo, int, string) {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		return "", nil, http.StatusBadRequest, "缺少报告路径"
	}
	if strings.ContainsRune(rawPath, 0) || strings.HasSuffix(rawPath, "/") {
		return "", nil, http.StatusBadRequest, "非法报告路径"
	}
	for _, seg := range strings.Split(rawPath, "/") {
		if seg == ".." || seg == "." {
			return "", nil, http.StatusForbidden, "报告路径不允许包含相对路径段"
		}
	}
	if !filepath.IsAbs(rawPath) {
		return "", nil, http.StatusForbidden, "报告路径必须为绝对路径"
	}
	cleanPath := filepath.Clean(rawPath)
	if cleanPath != rawPath || cleanPath == "/" {
		return "", nil, http.StatusForbidden, "非法报告路径"
	}
	if isSensitiveSuperLocalPath(cleanPath) {
		return "", nil, http.StatusForbidden, "禁止访问敏感系统或凭据文件"
	}

	lstat, err := os.Lstat(cleanPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil, http.StatusNotFound, "报告文件不存在"
		}
		if os.IsPermission(err) {
			return "", nil, http.StatusForbidden, "没有访问权限"
		}
		return "", nil, http.StatusInternalServerError, "无法访问报告文件"
	}
	if lstat.Mode()&os.ModeSymlink != 0 {
		return "", nil, http.StatusForbidden, "不支持编辑符号链接文件"
	}
	if !lstat.Mode().IsRegular() {
		return "", nil, http.StatusBadRequest, "只能编辑普通文本文件"
	}

	realPath, err := filepath.EvalSymlinks(cleanPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil, http.StatusNotFound, "报告文件不存在"
		}
		if os.IsPermission(err) {
			return "", nil, http.StatusForbidden, "没有访问权限"
		}
		return "", nil, http.StatusInternalServerError, "无法解析报告路径"
	}
	realPath = filepath.Clean(realPath)
	if isSensitiveSuperLocalPath(realPath) {
		return "", nil, http.StatusForbidden, "禁止访问敏感系统或凭据文件"
	}

	if realPath != cleanPath && !isMacOSSystemPrefixAlias(cleanPath, realPath) {
		return "", nil, http.StatusForbidden, "不支持通过符号链接路径编辑文件"
	}
	return realPath, lstat, 0, ""
}

func serveSuperReport(w http.ResponseWriter, r *http.Request, cfg Config) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodPut {
		serveSuperReportSave(w, r, cfg)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD, PUT")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	rawPath := r.URL.Query().Get("path")
	realPath, status, msg := resolveReadableSuperPath(rawPath, "报告")
	if status != 0 {
		http.Error(w, msg, status)
		return
	}

	f, err := os.OpenFile(realPath, os.O_RDONLY|openNoFollowFlag, 0)
	if err != nil {
		if isSymlinkLoopErr(err) {
			http.Error(w, "禁止访问符号链接目标", http.StatusForbidden)
			return
		}
		fileBrowserError(w, err)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		fileBrowserError(w, err)
		return
	}
	if !info.Mode().IsRegular() {
		http.Error(w, "只能读取普通报告文件", http.StatusBadRequest)
		return
	}
	if info.Size() > superReportMaxBytes {
		http.Error(w, "报告文件超过 512 KB 限制", http.StatusRequestEntityTooLarge)
		return
	}
	if isKnownBinaryExtension(info.Name()) {
		http.Error(w, "不支持预览二进制文件", http.StatusUnsupportedMediaType)
		return
	}

	editCandidate := filepath.Clean(strings.TrimSpace(rawPath))
	if _, lerr := os.Lstat(editCandidate); os.IsNotExist(lerr) {
		// Legacy /threads/th-NNN.d/... fallback resolved to canonical realPath.
		editCandidate = realPath
	}
	writable := false
	readonlyReason := ""
	editReal, editInfo, editStatus, editMsg := inspectSuperReportEditPath(editCandidate)
	if editStatus != 0 {
		readonlyReason = editMsg
	} else if !isFileEditableWritable(editReal, editInfo) {
		readonlyReason = "只读，不可编辑"
	} else {
		writable = true
	}

	fastETag := hashSuperETag(
		"report",
		realPath,
		strconv.FormatInt(info.ModTime().UnixNano(), 10),
		strconv.FormatInt(fileCtimeNano(info), 10),
		strconv.FormatInt(info.Size(), 10),
		strconv.FormatUint(fileIno(info), 10),
		strconv.FormatBool(writable),
		readonlyReason,
	)
	if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && inm != "*" {
		if maybeWriteSuperNotModified(w, r, fastETag) {
			return
		}
	}

	data, err := io.ReadAll(io.LimitReader(f, superReportMaxBytes+1))
	if err != nil {
		fileBrowserError(w, err)
		return
	}
	if len(data) > superReportMaxBytes {
		http.Error(w, "报告文件超过 512 KB 限制", http.StatusRequestEntityTooLarge)
		return
	}
	if !utf8.Valid(data) || hasBinaryControlBytes(data) {
		http.Error(w, "不支持预览二进制文件", http.StatusUnsupportedMediaType)
		return
	}

	resp := map[string]any{
		"path":     realPath,
		"name":     info.Name(),
		"size":     info.Size(),
		"modified": info.ModTime().Format(time.RFC3339),
		"content":  string(data),
		"writable": writable,
		"version":  fileVersion(info, data),
	}
	if !writable && readonlyReason != "" {
		resp["readonly_reason"] = readonlyReason
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		http.Error(w, "序列化报告数据失败", http.StatusInternalServerError)
		return
	}
	writeSuperJSONBytes(w, r, fastETag, raw)
}

func serveSuperReportSave(w http.ResponseWriter, r *http.Request, cfg Config) {
	if !superSameSite(w, r) {
		return
	}
	var req superReportWriteRequest
	if !decodeJSONWriteBody(w, r, superReportWriteBodyLimit, "报告内容超过 512 KB 限制", &req) {
		return
	}
	newBytes, status, msg := validateTextFileWritePayload(req.Content, req.Version, superReportMaxBytes, "报告内容超过 512 KB 限制")
	if status != 0 {
		http.Error(w, msg, status)
		return
	}

	realPath, _, status, msg := inspectSuperReportEditPath(req.Path)
	if status != 0 {
		http.Error(w, msg, status)
		return
	}
	if isKnownBinaryExtension(realPath) {
		http.Error(w, "不支持编辑二进制文件", http.StatusUnsupportedMediaType)
		return
	}

	unlock := lockFilePath(realPath)
	defer unlock()

	// Re-verify after acquiring per-path lock.
	realPathAfterLock, _, status, msg := inspectSuperReportEditPath(req.Path)
	if status != 0 {
		http.Error(w, msg, status)
		return
	}
	if realPathAfterLock != realPath {
		http.Error(w, "文件路径状态已变化，请刷新后重试", http.StatusConflict)
		return
	}

	newInfo, newVersion, ok := writeVerifiedTextFile(w, realPath, req.Version, newBytes, superReportMaxBytes, "报告内容超过 512 KB 限制")
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":       true,
		"path":     realPath,
		"name":     newInfo.Name(),
		"size":     newInfo.Size(),
		"modified": newInfo.ModTime().Format(time.RFC3339),
		"content":  *req.Content,
		"writable": true,
		"version":  newVersion,
	})
}

func serveSuperThreadAction(w http.ResponseWriter, r *http.Request, cfg Config, threadID, action string) {
	w.Header().Set("Cache-Control", "no-store")
	if !superThreadActions[action] || !superThreadIDPattern.MatchString(threadID) {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	switch action {
	case "pin":
		serveSuperPinThread(w, r, cfg, threadID)
		return
	case "read":
		serveSuperReadThread(w, r, cfg, threadID)
		return
	case "done":
		serveSuperDoneThread(w, r, cfg, threadID)
		return
	case "retry":
		serveSuperRetryThread(w, r, cfg, threadID)
		return
	case "super":
		serveSuperAssignThread(w, r, cfg, threadID)
		return
	}
	var req superReplyRequest
	if !decodeSuperWriteRequest(w, r, &req, "回复内容") {
		return
	}
	text, ok := validSuperMessageBody(w, cfg, req.Text, req.Images, "回复内容")
	if !ok {
		return
	}

	var (
		createdMsg    superMessage
		updatedThread superThread
		counts        superCounts
		found         bool
	)
	err := withSuperStoreLock(cfg.ThreadsFile, true, func() error {
		store, readErr := readSuperStoreUnlocked(cfg.ThreadsFile)
		if readErr != nil {
			return readErr
		}
		idx := findSuperThreadIndex(store.Threads, threadID)
		if idx < 0 {
			return nil
		}
		found = true
		th := &store.Threads[idx]
		msgPath := superThreadMessagesPath(cfg.ThreadsFile, th.ID)
		var allMsgs []superMessage
		if msgErr := withSuperMessagesLock(msgPath, true, func() error {
			doc, rErr := readSuperMessagesUnlocked(msgPath)
			if rErr != nil {
				return rErr
			}
			if doc.ThreadID == "" {
				doc.ThreadID = th.ID
			}
			now := time.Now().Format(time.RFC3339)
			delivered := false
			createdMsg = superMessage{
				ID:        nextSuperMessageIDFromDoc(&doc),
				Role:      "user",
				Text:      text,
				TS:        now,
				Delivered: &delivered,
			}
			doc.Messages = append(doc.Messages, createdMsg)
			if wErr := writeSuperMessagesAtomicUnlocked(msgPath, doc); wErr != nil {
				return wErr
			}
			allMsgs = doc.Messages
			return nil
		}); msgErr != nil {
			return msgErr
		}
		th.UpdatedAt = createdMsg.TS
		th.Working = true
		th.Done = false
		th.ReadMsgID = createdMsg.ID
		normalizeSuperThread(th)
		refreshSuperThreadIndex(th, allMsgs)
		updatedThread = *th
		counts = computeSuperCounts(store.Threads)
		return writeSuperStoreAtomicUnlocked(cfg.ThreadsFile, store)
	})
	if err != nil {
		http.Error(w, "保存回复失败", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Error(w, "未找到对应的 Thread", http.StatusNotFound)
		return
	}

	launchSuperDeliver(cfg, updatedThread.ID, createdMsg.ID)

	now := time.Now()
	routing := readSuperRoutingState(cfg)
	writeSuperActionJSON(w, r, http.StatusOK, map[string]any{
		"ok":        true,
		"thread_id": updatedThread.ID,
		"message":   publicSingleSuperMessage(createdMsg, now),
		"msg_total": updatedThread.MsgCount,
		"thread":    publicSuperThreadSummaryWithRouting(updatedThread, routing, now),
		"counts":    counts,
	})
}

func serveSuperAssignThread(w http.ResponseWriter, r *http.Request, cfg Config, threadID string) {
	var req superAssignRequest
	if !decodeSuperWriteRequest(w, r, &req, "请求") {
		return
	}
	if req.Super == nil {
		http.Error(w, "缺少 super 参数", http.StatusBadRequest)
		return
	}
	target := strings.TrimSpace(*req.Super)
	routing := readSuperRoutingState(cfg)
	clearBinding := target == "" || strings.EqualFold(target, "default")
	if !clearBinding {
		if !isValidSuperName(target) {
			http.Error(w, "Super 名称不合法", http.StatusBadRequest)
			return
		}
		if _, ok := routing.ProfileByKey[target]; !ok {
			http.Error(w, "未配置 Super："+target, http.StatusBadRequest)
			return
		}
	}

	var (
		updated superThread
		counts  superCounts
		found   bool
	)
	err := withSuperStoreLock(cfg.ThreadsFile, true, func() error {
		store, readErr := readSuperStoreUnlocked(cfg.ThreadsFile)
		if readErr != nil {
			return readErr
		}
		idx := findSuperThreadIndex(store.Threads, threadID)
		if idx < 0 {
			return nil
		}
		found = true
		th := &store.Threads[idx]
		metaMap := map[string]any{}
		if len(bytes.TrimSpace(th.Meta)) > 0 {
			_ = json.Unmarshal(th.Meta, &metaMap)
			if metaMap == nil {
				metaMap = map[string]any{}
			}
		}
		prev, _ := metaMap["super"].(string)
		changed := false
		if clearBinding {
			if _, exists := metaMap["super"]; exists {
				delete(metaMap, "super")
				changed = true
			}
		} else if prev != target {
			metaMap["super"] = target
			changed = true
		}
		if changed {
			rawMeta, mErr := json.Marshal(metaMap)
			if mErr != nil {
				return mErr
			}
			th.Meta = rawMeta
		}
		updated = *th
		counts = computeSuperCounts(store.Threads)
		if !changed {
			return nil
		}
		return writeSuperStoreAtomicUnlocked(cfg.ThreadsFile, store)
	})
	if err != nil {
		http.Error(w, "保存 Super 分配失败", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Error(w, "未找到对应的 Thread", http.StatusNotFound)
		return
	}

	resolved, explicit := resolveThreadSuperFromState(routing, updated.ID, superThreadSuperFromMeta(updated.Meta))
	writeSuperActionJSON(w, r, http.StatusOK, map[string]any{
		"ok":             true,
		"thread_id":      updated.ID,
		"super":          resolved,
		"super_explicit": explicit,
		"thread":         publicSuperThreadSummaryWithRouting(updated, routing, time.Now()),
		"counts":         counts,
	})
}

func serveSuperPinThread(w http.ResponseWriter, r *http.Request, cfg Config, threadID string) {
	var req superPinRequest
	if !decodeSuperWriteRequest(w, r, &req, "请求") {
		return
	}
	if req.Pinned == nil {
		http.Error(w, "缺少 pinned（true 或 false）", http.StatusBadRequest)
		return
	}
	pinned := *req.Pinned

	var (
		updated superThread
		counts  superCounts
		found   bool
	)
	err := withSuperStoreLock(cfg.ThreadsFile, true, func() error {
		store, readErr := readSuperStoreUnlocked(cfg.ThreadsFile)
		if readErr != nil {
			return readErr
		}
		idx := findSuperThreadIndex(store.Threads, threadID)
		if idx < 0 {
			return nil
		}
		found = true
		changed := store.Threads[idx].Pinned != pinned
		store.Threads[idx].Pinned = pinned
		updated = store.Threads[idx]
		counts = computeSuperCounts(store.Threads)
		if !changed {
			return nil
		}
		return writeSuperStoreAtomicUnlocked(cfg.ThreadsFile, store)
	})
	if err != nil {
		http.Error(w, "保存置顶失败", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Error(w, "未找到对应的 Thread", http.StatusNotFound)
		return
	}

	writeSuperActionJSON(w, r, http.StatusOK, map[string]any{
		"ok":        true,
		"thread_id": updated.ID,
		"pinned":    pinned,
		"thread":    publicSuperThreadSummaryWithRouting(updated, readSuperRoutingState(cfg), time.Now()),
		"counts":    counts,
	})
}

func serveSuperReadThread(w http.ResponseWriter, r *http.Request, cfg Config, threadID string) {
	var req superReadRequest
	if !decodeSuperWriteRequest(w, r, &req, "请求") {
		return
	}
	if req.MessageID == nil || *req.MessageID == "" {
		http.Error(w, "缺少 message_id", http.StatusBadRequest)
		return
	}
	msgID := *req.MessageID

	var (
		updated superThread
		counts  superCounts
		found   bool
		known   bool
	)
	err := withSuperStoreLock(cfg.ThreadsFile, true, func() error {
		store, readErr := readSuperStoreUnlocked(cfg.ThreadsFile)
		if readErr != nil {
			return readErr
		}
		idx := findSuperThreadIndex(store.Threads, threadID)
		if idx < 0 {
			return nil
		}
		th := &store.Threads[idx]
		found = true
		msgPath := superThreadMessagesPath(cfg.ThreadsFile, th.ID)
		var allMsgs []superMessage
		if _, statErr := os.Stat(msgPath); statErr == nil {
			if msgErr := withSuperMessagesLock(msgPath, false, func() error {
				doc, rErr := readSuperMessagesUnlocked(msgPath)
				if rErr != nil {
					return rErr
				}
				allMsgs = doc.Messages
				return nil
			}); msgErr != nil {
				return msgErr
			}
		} else if !os.IsNotExist(statErr) {
			return statErr
		}
		visible := filterVisibleSuperMessages(allMsgs)
		target := superMessageIndex(visible, msgID)
		if known = target >= 0; !known {
			return nil
		}
		advanced := target > superMessageIndex(visible, th.ReadMsgID)
		if advanced {
			th.ReadMsgID = msgID
			refreshSuperThreadIndex(th, allMsgs)
		}
		updated = *th
		counts = computeSuperCounts(store.Threads)
		if !advanced {
			return nil
		}
		return writeSuperStoreAtomicUnlocked(cfg.ThreadsFile, store)
	})
	if err != nil {
		http.Error(w, "保存已读失败", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Error(w, "未找到对应的 Thread", http.StatusNotFound)
		return
	}
	if !known {
		http.Error(w, "该 Thread 中没有这条消息", http.StatusBadRequest)
		return
	}

	writeSuperActionJSON(w, r, http.StatusOK, map[string]any{
		"ok":          true,
		"thread_id":   updated.ID,
		"read_msg_id": updated.ReadMsgID,
		"thread":      publicSuperThreadSummaryWithRouting(updated, readSuperRoutingState(cfg), time.Now()),
		"counts":      counts,
	})
}

func serveSuperDoneThread(w http.ResponseWriter, r *http.Request, cfg Config, threadID string) {
	var req superDoneRequest
	if !decodeSuperWriteRequest(w, r, &req, "请求") {
		return
	}
	if req.Done == nil {
		http.Error(w, "缺少 done（true 或 false）", http.StatusBadRequest)
		return
	}
	done := *req.Done
	errWorking := errors.New("进行中，暂不能标为 Done")

	var (
		updated superThread
		counts  superCounts
		found   bool
	)
	err := withSuperStoreLock(cfg.ThreadsFile, true, func() error {
		store, readErr := readSuperStoreUnlocked(cfg.ThreadsFile)
		if readErr != nil {
			return readErr
		}
		idx := findSuperThreadIndex(store.Threads, threadID)
		if idx < 0 {
			return nil
		}
		found = true
		th := &store.Threads[idx]
		changed := th.Done != done
		if done {
			var fields superRuntimeMetaFields
			_ = json.Unmarshal(th.Meta, &fields)
			if th.Working || fields.running() {
				return errWorking
			}
			targets := map[string]string{}
			for name, worker := range namedWorkers(fields) {
				if worker.running() {
					return errWorking
				}
				if worker.PaneID != "" {
					targets[name] = string(worker.PaneID)
				}
			}
			if changed {
				th.DonePaneID = string(fields.PaneID)
				th.DoneWorkerPanes = targets
			}
		}
		th.Done = done
		updated = *th
		counts = computeSuperCounts(store.Threads)
		if !changed {
			return nil
		}
		return writeSuperStoreAtomicUnlocked(cfg.ThreadsFile, store)
	})
	if errors.Is(err, errWorking) {
		http.Error(w, errWorking.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "保存 Done 失败", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Error(w, "未找到对应的 Thread", http.StatusNotFound)
		return
	}

	writeSuperActionJSON(w, r, http.StatusOK, map[string]any{
		"ok":        true,
		"thread_id": updated.ID,
		"done":      done,
		"thread":    publicSuperThreadSummaryWithRouting(updated, readSuperRoutingState(cfg), time.Now()),
		"counts":    counts,
	})
}

func serveSuperRetryThread(w http.ResponseWriter, r *http.Request, cfg Config, threadID string) {
	var req superRetryRequest
	if !decodeSuperWriteRequest(w, r, &req, "请求") {
		return
	}
	if req.MessageID == nil || *req.MessageID == "" {
		http.Error(w, "缺少 message_id", http.StatusBadRequest)
		return
	}
	msgID := *req.MessageID

	var (
		updated  superThread
		msgTotal int
		counts   superCounts
		msg      superMessage
		found    bool
		outcome  int
		retried  bool
	)
	err := withSuperStoreLock(cfg.ThreadsFile, true, func() error {
		store, readErr := readSuperStoreUnlocked(cfg.ThreadsFile)
		if readErr != nil {
			return readErr
		}
		tidx := findSuperThreadIndex(store.Threads, threadID)
		if tidx < 0 {
			return nil
		}
		th := &store.Threads[tidx]
		found = true
		msgPath := superThreadMessagesPath(cfg.ThreadsFile, th.ID)
		if _, statErr := os.Stat(msgPath); statErr != nil {
			if os.IsNotExist(statErr) {
				outcome = http.StatusBadRequest
				return nil
			}
			return statErr
		}
		var allMsgs []superMessage
		if msgErr := withSuperMessagesLock(msgPath, true, func() error {
			doc, rErr := readSuperMessagesUnlocked(msgPath)
			if rErr != nil {
				return rErr
			}
			idx := superMessageIndex(doc.Messages, msgID)
			if idx < 0 || !isVisibleSuperRole(doc.Messages[idx].Role) {
				outcome = http.StatusBadRequest
				return nil
			}
			m := &doc.Messages[idx]
			now := time.Now()
			switch {
			case m.Role != "user" || m.Delivered == nil:
				outcome = http.StatusUnprocessableEntity
				return nil
			case *m.Delivered:
			case !superDeliveryFailed(*m, now):
				outcome = http.StatusConflict
				return nil
			default:
				m.DeliveryError = ""
				m.RetriedAt = now.Format(time.RFC3339)
				retried = true
			}
			msg = *m
			allMsgs = doc.Messages
			if !retried {
				return nil
			}
			if doc.ThreadID == "" {
				doc.ThreadID = th.ID
			}
			return writeSuperMessagesAtomicUnlocked(msgPath, doc)
		}); msgErr != nil {
			return msgErr
		}
		if outcome != 0 {
			return nil
		}
		if retried {
			th.Working = true
			th.Done = false
			refreshSuperThreadIndex(th, allMsgs)
			msgTotal = th.MsgCount
		} else {
			msgTotal = len(filterVisibleSuperMessages(allMsgs))
		}
		updated = *th
		counts = computeSuperCounts(store.Threads)
		if !retried {
			return nil
		}
		return writeSuperStoreAtomicUnlocked(cfg.ThreadsFile, store)
	})
	if err != nil {
		http.Error(w, "保存重试失败", http.StatusInternalServerError)
		return
	}
	switch {
	case !found:
		http.Error(w, "未找到对应的 Thread", http.StatusNotFound)
		return
	case outcome == http.StatusBadRequest:
		http.Error(w, "该 Thread 中没有这条消息", http.StatusBadRequest)
		return
	case outcome == http.StatusUnprocessableEntity:
		http.Error(w, "这条消息不需要投递给 Super", http.StatusUnprocessableEntity)
		return
	case outcome == http.StatusConflict:
		http.Error(w, "这条消息还在投递中", http.StatusConflict)
		return
	}
	if retried {
		launchSuperDeliver(cfg, updated.ID, msgID)
	}

	now := time.Now()
	writeSuperActionJSON(w, r, http.StatusOK, map[string]any{
		"ok":        true,
		"thread_id": updated.ID,
		"retried":   retried,
		"message":   publicSingleSuperMessage(msg, now),
		"msg_total": msgTotal,
		"thread":    publicSuperThreadSummaryWithRouting(updated, readSuperRoutingState(cfg), now),
		"counts":    counts,
	})
}

func serveSuperCreateThread(w http.ResponseWriter, r *http.Request, cfg Config) {
	w.Header().Set("Cache-Control", "no-store")
	var req superCreateRequest
	if !decodeSuperWriteRequest(w, r, &req, "内容") {
		return
	}
	text, ok := validSuperMessageBody(w, cfg, req.Text, req.Images, "内容")
	if !ok {
		return
	}
	title := cleanSuperTitle(req.Title)
	if utf8.RuneCountInString(title) > superTitleMaxRunes {
		http.Error(w, fmt.Sprintf("标题不能超过 %d 个字符", superTitleMaxRunes), http.StatusBadRequest)
		return
	}
	if title == "" {
		title = deriveSuperTitle(text)
	}
	routing := readSuperRoutingState(cfg)
	assignSuper := strings.TrimSpace(req.Super)
	if assignSuper != "" {
		if !isValidSuperName(assignSuper) {
			http.Error(w, "Super 名称不合法", http.StatusBadRequest)
			return
		}
		if _, ok := routing.ProfileByKey[assignSuper]; !ok {
			http.Error(w, "未配置 Super："+assignSuper, http.StatusBadRequest)
			return
		}
	}

	var (
		created    superThread
		createdMsg superMessage
		counts     superCounts
	)
	err := withSuperStoreLock(cfg.ThreadsFile, true, func() error {
		store, readErr := readSuperStoreUnlocked(cfg.ThreadsFile)
		if readErr != nil {
			return readErr
		}
		now := time.Now().Format(time.RFC3339)
		delivered := false
		tid := allocateSuperThreadID(&store)
		createdMsg = superMessage{
			ID:        "m-001",
			Role:      "user",
			Text:      text,
			TS:        now,
			Delivered: &delivered,
		}
		msgPath := superThreadMessagesPath(cfg.ThreadsFile, tid)
		doc := superMessagesFile{
			Version:  superMessagesVersion,
			ThreadID: tid,
			NextSeq:  2,
			Messages: []superMessage{createdMsg},
		}
		if msgErr := withSuperMessagesLock(msgPath, true, func() error {
			return writeSuperMessagesAtomicUnlocked(msgPath, doc)
		}); msgErr != nil {
			return msgErr
		}
		metaBytes := json.RawMessage(`{}`)
		if assignSuper != "" {
			if rawMeta, mErr := json.Marshal(map[string]string{"super": assignSuper}); mErr == nil {
				metaBytes = rawMeta
			}
		}
		created = superThread{
			ID:        tid,
			Title:     title,
			Working:   true,
			Source:    superBoardSource,
			Reports:   []string{},
			CreatedAt: now,
			UpdatedAt: now,
			ReadMsgID: "m-001",
			Meta:      metaBytes,
		}
		refreshSuperThreadIndex(&created, doc.Messages)
		store.Threads = append(store.Threads, created)
		counts = computeSuperCounts(store.Threads)
		return writeSuperStoreAtomicUnlocked(cfg.ThreadsFile, store)
	})
	if err != nil {
		http.Error(w, "新建 Thread 失败", http.StatusInternalServerError)
		return
	}

	launchSuperDeliver(cfg, created.ID, createdMsg.ID)

	now := time.Now()
	view := publicSuperThreadWithMessages(created, []superMessage{createdMsg}, now)
	applySuperOwnershipView(&view, routing, created.ID, assignSuper)
	writeSuperActionJSON(w, r, http.StatusCreated, map[string]any{
		"ok":        true,
		"thread_id": created.ID,
		"message":   publicSingleSuperMessage(createdMsg, now),
		"thread":    view,
		"counts":    counts,
	})
}

func decodeSuperWriteRequest(w http.ResponseWriter, r *http.Request, dst any, noun string) bool {
	return decodeSuperWriteLimited(w, r, dst, noun, superReplyBodyLimit)
}

func decodeSuperWriteLimited(w http.ResponseWriter, r *http.Request, dst any, noun string, limit int64) bool {
	if !superSameSite(w, r) {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, "application/json") {
		http.Error(w, "请求格式必须为 JSON", http.StatusUnsupportedMediaType)
		return false
	}

	r.Body = http.MaxBytesReader(w, r.Body, limit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, noun+"过长", http.StatusRequestEntityTooLarge)
			return false
		}
		http.Error(w, "请求参数无效", http.StatusBadRequest)
		return false
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		http.Error(w, "请求参数无效", http.StatusBadRequest)
		return false
	}
	return true
}

func validSuperMessageText(w http.ResponseWriter, raw, noun string) (string, bool) {
	text := strings.TrimSpace(raw)
	if text == "" {
		http.Error(w, noun+"不能为空", http.StatusBadRequest)
		return "", false
	}
	if len(text) > superReplyMaxBytes {
		http.Error(w, noun+"超过长度限制", http.StatusRequestEntityTooLarge)
		return "", false
	}
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		http.Error(w, noun+"包含非法字符", http.StatusBadRequest)
		return "", false
	}
	return text, true
}

func cleanSuperTitle(raw string) string {
	var b strings.Builder
	pendingSpace := false
	for _, r := range raw {
		switch {
		case unicode.IsSpace(r):
			pendingSpace = b.Len() > 0
		case unicode.IsControl(r), r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069, r == 0xFEFF:
		default:
			if pendingSpace {
				b.WriteByte(' ')
				pendingSpace = false
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}

func deriveSuperTitle(text string) string {
	firstLine := ""
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if firstLine == "" {
			firstLine = line
		}
		if superTitleSkipRE.MatchString(line) {
			continue
		}
		line = superTitleBlockRE.ReplaceAllString(line, "")
		line = superTitleImageRE.ReplaceAllStringFunc(line, func(m string) string {
			if alt := strings.TrimSpace(superTitleImageRE.FindStringSubmatch(m)[1]); alt != "" {
				return alt
			}
			return "[图片]"
		})
		line = superTitleLinkRE.ReplaceAllString(line, "$1")
		line = superTitleEmphasisRE.ReplaceAllString(line, "")
		if title := clipSuperTitle(line); title != "" {
			return title
		}
	}
	if title := clipSuperTitle(firstLine); title != "" {
		return title
	}
	return "看板新建"
}

func clipSuperTitle(line string) string {
	const trailing = " ：:，,；;、"
	title := strings.TrimRight(cleanSuperTitle(line), trailing)
	runes := []rune(title)
	if len(runes) <= superAutoTitleRunes {
		return title
	}
	return strings.TrimRight(string(runes[:superAutoTitleRunes]), trailing) + "…"
}

func findSuperThreadIndex(threads []superThread, threadID string) int {
	for i := range threads {
		if threads[i].ID == threadID {
			return i
		}
	}
	if m := superThreadNumPattern.FindStringSubmatch(threadID); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil {
			canon := fmt.Sprintf("t%03d", n)
			legacy := fmt.Sprintf("th-%03d", n)
			for i := range threads {
				if threads[i].ID == canon || threads[i].ID == legacy {
					return i
				}
			}
		}
	}
	return -1
}

func migratedLegacyThreadPath(cleanPath string) (string, bool) {
	loc := superLegacyThreadDirPattern.FindStringSubmatchIndex(cleanPath)
	if loc == nil {
		return "", false
	}
	n, err := strconv.Atoi(cleanPath[loc[2]:loc[3]])
	if err != nil {
		return "", false
	}
	suffix := cleanPath[loc[4]:loc[5]]
	migrated := cleanPath[:loc[0]] + fmt.Sprintf("/threads/t%03d.d", n) + suffix + cleanPath[loc[1]:]
	if migrated == cleanPath {
		return "", false
	}
	return migrated, true
}

func allocateSuperThreadID(store *superStore) string {
	num := max(store.NextID, 1)
	for _, th := range store.Threads {
		if m := superThreadNumPattern.FindStringSubmatch(th.ID); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil && n >= num {
				num = n + 1
			}
		}
	}
	store.NextID = num + 1
	return fmt.Sprintf("t%03d", num)
}

func launchSuperDeliver(cfg Config, threadID, msgID string) {
	if cfg.Deliver != nil {
		go cfg.Deliver(threadID, msgID)
		return
	}
	if cfg.NoDeliver {
		return
	}
	deliverBin := strings.TrimSpace(cfg.DeliverBin)
	if deliverBin == "" || isDisabledSentinel(deliverBin) {
		return
	}
	logWriter := cfg.LogWriter
	if logWriter == nil {
		logWriter = os.Stderr
	}
	superHome := cfg.SuperHome
	threadsFile := cfg.ThreadsFile
	timeout, grace := superDeliverTimeout, superDeliverGrace
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, deliverBin, threadID, msgID)
		cmd.Env = buildSuperDeliverEnv(os.Environ(), superHome, threadsFile)
		cmd.Cancel = func() error { return signalTerminate(cmd.Process) }
		cmd.WaitDelay = grace
		out, err := cmd.CombinedOutput()
		if err == nil {
			return
		}
		fmt.Fprintf(logWriter, "super panel-deliver %s/%s: %v: %s\n", threadID, msgID, err, strings.TrimSpace(string(out)))
		reason := fmt.Sprintf("投递没完成（%v）", err)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			reason = fmt.Sprintf("投递超时，%s 都没投出去", superDurationText(timeout))
		}
		if markErr := markSuperDeliveryError(threadsFile, threadID, msgID, reason); markErr != nil {
			fmt.Fprintf(logWriter, "super panel-deliver %s/%s: 记录失败原因出错: %v\n", threadID, msgID, markErr)
		}
	}()
}

func markSuperDeliveryError(dataPath, threadID, msgID, reason string) error {
	return withSuperStoreLock(dataPath, true, func() error {
		store, err := readSuperStoreUnlocked(dataPath)
		if err != nil {
			return err
		}
		tidx := findSuperThreadIndex(store.Threads, threadID)
		if tidx < 0 {
			return nil
		}
		th := &store.Threads[tidx]
		msgPath := superThreadMessagesPath(dataPath, th.ID)
		if _, statErr := os.Stat(msgPath); statErr != nil {
			if os.IsNotExist(statErr) {
				return nil
			}
			return statErr
		}
		var (
			changed bool
			allMsgs []superMessage
		)
		if msgErr := withSuperMessagesLock(msgPath, true, func() error {
			doc, rErr := readSuperMessagesUnlocked(msgPath)
			if rErr != nil {
				return rErr
			}
			idx := superMessageIndex(doc.Messages, msgID)
			if idx < 0 {
				return nil
			}
			m := &doc.Messages[idx]
			if m.Delivered == nil || *m.Delivered || m.DeliveryError != "" {
				return nil
			}
			m.DeliveryError = reason
			changed = true
			allMsgs = doc.Messages
			if doc.ThreadID == "" {
				doc.ThreadID = th.ID
			}
			return writeSuperMessagesAtomicUnlocked(msgPath, doc)
		}); msgErr != nil {
			return msgErr
		}
		if !changed {
			return nil
		}
		refreshSuperThreadIndex(th, allMsgs)
		return writeSuperStoreAtomicUnlocked(dataPath, store)
	})
}

func superDurationText(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%d 分钟", int(d/time.Minute))
	}
	return d.String()
}

func buildSuperDeliverEnv(baseEnv []string, superHome, threadsFile string) []string {
	home, _ := os.UserHomeDir()
	localBin := ""
	if home != "" {
		localBin = filepath.Join(home, ".local", "bin")
	}
	env := make([]string, 0, len(baseEnv)+3)
	hasPath := false
	hasHome := false
	hasThreads := false
	for _, entry := range baseEnv {
		if strings.HasPrefix(entry, "PATH=") {
			hasPath = true
			pathVal := strings.TrimPrefix(entry, "PATH=")
			if localBin != "" && !pathContainsDir(pathVal, localBin) {
				pathVal = localBin + string(os.PathListSeparator) + pathVal
			}
			env = append(env, "PATH="+pathVal)
			continue
		}
		if strings.HasPrefix(entry, superHomeEnvVar+"=") {
			hasHome = true
			if superHome != "" {
				env = append(env, superHomeEnvVar+"="+superHome)
				continue
			}
		}
		if strings.HasPrefix(entry, superThreadsEnvVar+"=") {
			hasThreads = true
			if threadsFile != "" {
				env = append(env, superThreadsEnvVar+"="+threadsFile)
				continue
			}
		}
		env = append(env, entry)
	}
	if !hasPath && localBin != "" {
		env = append(env, "PATH="+localBin+":/usr/local/bin:/usr/bin:/bin")
	}
	if !hasHome && superHome != "" {
		env = append(env, superHomeEnvVar+"="+superHome)
	}
	if !hasThreads && threadsFile != "" {
		env = append(env, superThreadsEnvVar+"="+threadsFile)
	}
	return env
}

func pathContainsDir(pathVal, target string) bool {
	for _, part := range filepath.SplitList(pathVal) {
		if filepath.Clean(part) == filepath.Clean(target) {
			return true
		}
	}
	return false
}

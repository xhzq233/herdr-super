package web

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
)

const (
	superProfileMaxBytes     = 256 << 10
	superProfileStatCacheMax = 64
)

var (
	superProfileDefaultModels = map[string][]string{
		"agy":    {"gemini-2.5-pro"},
		"claude": {"opus", "sonnet"},
		"codex":  {"gpt-6.3-astra"},
	}
	superProfileValidEfforts = map[string]bool{
		"":       true,
		"low":    true,
		"medium": true,
		"high":   true,
		"xhigh":  true,
		"max":    true,
	}
	superProfileModelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@/-]{0,115}(?:\[[A-Za-z0-9._-]{1,12}\])?$`)
)

type superProfile struct {
	Disabled bool   `json:"disabled,omitempty"`
	Kind     string `json:"kind"`
	Model    string `json:"model"`
	Effort   string `json:"effort"`
}

type superSessionSnapshot struct {
	Exists         bool
	SessionID      string
	ConversationID string
	Kind           string
	Model          string
	Effort         string
	HasEffort      bool
	PaneID         string
}

type fileStatCacheKey struct {
	size  int64
	mtime int64
	ctime int64
	ino   uint64
}

func statFileCacheKey(info os.FileInfo) fileStatCacheKey {
	return fileStatCacheKey{
		size:  info.Size(),
		mtime: info.ModTime().UnixNano(),
		ctime: fileCtimeNano(info),
		ino:   fileIno(info),
	}
}

type superJSONCacheEntry struct {
	key fileStatCacheKey
	doc map[string]any
}

type superSessionCacheEntry struct {
	key  fileStatCacheKey
	snap superSessionSnapshot
}

var (
	superJSONCacheMu    sync.RWMutex
	superJSONCache      = make(map[string]superJSONCacheEntry)
	superSessionCacheMu sync.RWMutex
	superSessionCache   = make(map[string]superSessionCacheEntry)
)

func isValidSuperProfileKind(kind string) bool {
	_, ok := superProfileDefaultModels[kind]
	return ok
}

// Keep in sync with super_config.enabled_kinds. Invalid policies block all new starts.
func enabledKinds(doc map[string]any) []string {
	enabled := []string{"agy", "claude", "codex"}
	raw, exists := doc["disabled_kinds"]
	if !exists {
		return enabled
	}
	disabled, ok := raw.([]any)
	if !ok {
		return []string{}
	}
	for _, entry := range disabled {
		value, ok := entry.(string)
		kind := strings.ToLower(strings.TrimSpace(value))
		if !ok || !isValidSuperProfileKind(kind) {
			return []string{}
		}
		enabled = slices.DeleteFunc(enabled, func(k string) bool { return k == kind })
	}
	return enabled
}

func isValidSuperProfileEffort(effort string) bool {
	return superProfileValidEfforts[effort]
}

func isValidSuperProfileModel(model string) bool {
	if model == "" {
		return false
	}
	return superProfileModelPattern.MatchString(model)
}

func cloneJSONMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

func readSuperJSONRawExists(path string) (map[string]any, bool, error) {
	if strings.TrimSpace(path) == "" {
		return map[string]any{}, false, nil
	}
	clean := filepath.Clean(path)
	info, err := os.Stat(clean)
	if err != nil {
		if os.IsNotExist(err) {
			superJSONCacheMu.Lock()
			delete(superJSONCache, clean)
			superJSONCacheMu.Unlock()
			return map[string]any{}, false, nil
		}
		return map[string]any{}, false, err
	}
	if info.IsDir() {
		return map[string]any{}, false, nil
	}
	statKey := statFileCacheKey(info)

	superJSONCacheMu.RLock()
	if entry, ok := superJSONCache[clean]; ok && entry.key == statKey {
		superJSONCacheMu.RUnlock()
		return cloneJSONMap(entry.doc), true, nil
	}
	superJSONCacheMu.RUnlock()

	if info.Size() <= 0 || info.Size() > superProfileMaxBytes {
		return map[string]any{}, true, nil
	}
	f, err := os.Open(clean)
	if err != nil {
		return map[string]any{}, false, err
	}
	defer f.Close()

	fdInfo, err := f.Stat()
	if err != nil || fdInfo.IsDir() {
		return map[string]any{}, false, err
	}
	fdKey := statFileCacheKey(fdInfo)

	raw, err := io.ReadAll(io.LimitReader(f, superProfileMaxBytes+1))
	if err != nil {
		return map[string]any{}, false, err
	}
	if len(raw) == 0 || int64(len(raw)) > superProfileMaxBytes {
		return map[string]any{}, true, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return map[string]any{}, true, err
	}

	superJSONCacheMu.Lock()
	if len(superJSONCache) >= superProfileStatCacheMax {
		superJSONCache = make(map[string]superJSONCacheEntry, superProfileStatCacheMax)
	}
	superJSONCache[clean] = superJSONCacheEntry{
		key: fdKey,
		doc: cloneJSONMap(doc),
	}
	superJSONCacheMu.Unlock()
	return doc, true, nil
}

func sortedProfileLevelKeys(levels map[string]any) []string {
	var keys []string
	if _, ok := levels["deep"]; ok {
		keys = append(keys, "deep")
	}
	if _, ok := levels["fast"]; ok {
		keys = append(keys, "fast")
	}
	var rest []string
	for k := range levels {
		if k != "deep" && k != "fast" {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(keys, rest...)
}

func readSuperConfiguredFromDoc(doc map[string]any) superProfile {
	superObj, _ := doc["super"].(map[string]any)

	kind := "agy"
	if raw, exists := superObj["kind"]; exists {
		value, _ := raw.(string)
		kind = strings.ToLower(strings.TrimSpace(value))
		if !isValidSuperProfileKind(kind) {
			return superProfile{}
		}
	}

	model := ""
	if superObj != nil {
		if rawModel, ok := superObj["model"].(string); ok {
			m := strings.TrimSpace(rawModel)
			if isValidSuperProfileModel(m) {
				model = m
			}
		}
	}
	if model == "" {
		if levels, ok := doc["levels"].(map[string]any); ok {
			for _, lvl := range sortedProfileLevelKeys(levels) {
				lvlMap, ok := levels[lvl].(map[string]any)
				if !ok {
					continue
				}
				arr, ok := lvlMap[kind].([]any)
				if !ok || len(arr) == 0 {
					continue
				}
				if rawModel, ok := arr[0].(string); ok {
					m := strings.TrimSpace(rawModel)
					if isValidSuperProfileModel(m) {
						model = m
						break
					}
				}
			}
		}
	}
	if model == "" {
		if defaults := superProfileDefaultModels[kind]; len(defaults) > 0 {
			model = defaults[0]
		}
	}

	effort := ""
	if superObj != nil {
		if rawEffort, ok := superObj["effort"].(string); ok {
			e := strings.ToLower(strings.TrimSpace(rawEffort))
			if isValidSuperProfileEffort(e) {
				effort = e
			}
		}
	}

	return superProfile{
		Kind:   kind,
		Model:  model,
		Effort: effort,
	}
}

func storeSuperSessionCache(clean string, key fileStatCacheKey, snap superSessionSnapshot) {
	superSessionCacheMu.Lock()
	if len(superSessionCache) >= superProfileStatCacheMax {
		superSessionCache = make(map[string]superSessionCacheEntry, superProfileStatCacheMax)
	}
	superSessionCache[clean] = superSessionCacheEntry{
		key:  key,
		snap: snap,
	}
	superSessionCacheMu.Unlock()
}

func readSuperSessionSnapshot(superHome string) superSessionSnapshot {
	if strings.TrimSpace(superHome) == "" {
		return superSessionSnapshot{}
	}
	clean := filepath.Clean(filepath.Join(superHome, "state", "super-session.json"))
	info, err := os.Stat(clean)
	if err != nil {
		if os.IsNotExist(err) {
			superSessionCacheMu.Lock()
			delete(superSessionCache, clean)
			superSessionCacheMu.Unlock()
		}
		return superSessionSnapshot{}
	}
	if info.IsDir() {
		return superSessionSnapshot{}
	}
	statKey := statFileCacheKey(info)

	superSessionCacheMu.RLock()
	if entry, ok := superSessionCache[clean]; ok && entry.key == statKey {
		superSessionCacheMu.RUnlock()
		return entry.snap
	}
	superSessionCacheMu.RUnlock()

	if info.Size() <= 0 || info.Size() > superProfileMaxBytes {
		storeSuperSessionCache(clean, statKey, superSessionSnapshot{})
		return superSessionSnapshot{}
	}

	f, err := os.Open(clean)
	if err != nil {
		return superSessionSnapshot{}
	}
	defer f.Close()

	fdInfo, err := f.Stat()
	if err != nil || fdInfo.IsDir() {
		return superSessionSnapshot{}
	}
	fdKey := statFileCacheKey(fdInfo)

	raw, err := io.ReadAll(io.LimitReader(f, superProfileMaxBytes+1))
	if err != nil {
		return superSessionSnapshot{}
	}
	if len(raw) == 0 || int64(len(raw)) > superProfileMaxBytes {
		storeSuperSessionCache(clean, fdKey, superSessionSnapshot{})
		return superSessionSnapshot{}
	}

	var parsed struct {
		ConversationID string  `json:"conversation_id"`
		SessionID      string  `json:"session_id"`
		Kind           string  `json:"kind"`
		Model          string  `json:"model"`
		Effort         *string `json:"effort"`
		PaneID         string  `json:"pane_id"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		storeSuperSessionCache(clean, fdKey, superSessionSnapshot{})
		return superSessionSnapshot{}
	}

	sid := strings.TrimSpace(parsed.SessionID)
	cid := strings.TrimSpace(parsed.ConversationID)
	if sid == "" {
		sid = cid
	}
	paneID := strings.TrimSpace(parsed.PaneID)
	kind := strings.ToLower(strings.TrimSpace(parsed.Kind))
	if kind != "" && !isValidSuperProfileKind(kind) {
		return superSessionSnapshot{}
	}
	if kind == "" && (sid != "" || cid != "" || paneID != "") {
		kind = "agy"
	}
	model := strings.TrimSpace(parsed.Model)
	if model != "" && !isValidSuperProfileModel(model) {
		model = ""
	}
	effort := ""
	hasEffort := false
	if parsed.Effort != nil {
		e := strings.ToLower(strings.TrimSpace(*parsed.Effort))
		if isValidSuperProfileEffort(e) {
			effort = e
			hasEffort = true
		}
	}

	var snap superSessionSnapshot
	exists := sid != "" || kind != "" || model != "" || paneID != ""
	if exists {
		snap = superSessionSnapshot{
			Exists:         true,
			SessionID:      sid,
			ConversationID: cid,
			Kind:           kind,
			Model:          model,
			Effort:         effort,
			HasEffort:      hasEffort,
			PaneID:         paneID,
		}
	}
	storeSuperSessionCache(clean, fdKey, snap)
	return snap
}

// readSuperProfileSummary returns a lightweight local-only Super profile for
// GET /api/threads and GET /api/quota (reads super.json + super-session.json
// with zero subprocesses). Returns nil when neither file exists.
func readSuperProfileSummary(cfg Config) *superProfile {
	if strings.TrimSpace(cfg.SuperHome) == "" {
		return nil
	}
	superJSONPath := filepath.Join(cfg.SuperHome, "super.json")
	doc, hasSuperJSON, err := readSuperJSONRawExists(superJSONPath)
	sess := readSuperSessionSnapshot(cfg.SuperHome)
	if err == nil && !hasSuperJSON && !sess.Exists {
		return nil
	}

	out := readSuperConfiguredFromDoc(doc)
	if err != nil {
		out = superProfile{}
	}
	if sess.Exists && sess.Kind != "" {
		if sess.Kind != out.Kind {
			out.Kind = sess.Kind
			out.Model = sess.Model
			out.Effort = sess.Effort
		} else {
			if sess.Model != "" {
				out.Model = sess.Model
			}
			if sess.HasEffort {
				out.Effort = sess.Effort
			}
		}
	}
	// A saved session is still real even if the next launch would be blocked.
	out.Disabled = err != nil || !slices.Contains(enabledKinds(doc), out.Kind)
	if out.Disabled && !sess.Exists {
		return &superProfile{Disabled: true}
	}
	return &out
}

type apiErrorResponse struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

func writeAPIJSON(w http.ResponseWriter, r *http.Request, status int, payload any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if r == nil || r.Method != http.MethodHead {
		_ = json.NewEncoder(w).Encode(payload)
	}
}

func writeAPIError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(apiErrorResponse{
		OK:    false,
		Error: message,
	})
}

type discardResponseWriter struct {
	header http.Header
}

func (d *discardResponseWriter) Header() http.Header         { return d.header }
func (d *discardResponseWriter) Write(p []byte) (int, error) { return len(p), nil }
func (d *discardResponseWriter) WriteHeader(int)             {}

func checkSuperSameSiteJSON(w http.ResponseWriter, r *http.Request) bool {
	rec := &discardResponseWriter{header: make(http.Header)}
	if superSameSite(rec, r) {
		return true
	}
	writeAPIError(w, http.StatusForbidden, "跨站请求已被拒绝")
	return false
}

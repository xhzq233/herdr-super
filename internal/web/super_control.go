package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	superHerdrQueryTimeout     = 3 * time.Second
	superLiveRuntimeTTL        = 5 * time.Second
	superSwitchExecTimeout     = 90 * time.Second
	superSwitchBodyLimit       = 8 << 10
	superSessionMaxBytes       = 64 << 10
	superSwitchErrMaxRunes     = 400
	superControlStatCacheMax   = 64
	herdrSocketCacheMaxEntries = 32
)

var (
	superControlKinds   = []string{"agy", "claude"}
	superDefaultEfforts = []string{"", "low", "medium", "high", "xhigh", "max"}
	superDefaultModels  = map[string][]string{
		"agy":    {"gemini-2.5-pro"},
		"claude": {"opus", "sonnet"},
	}
	superAllowedKinds = map[string]bool{
		"agy":    true,
		"claude": true,
	}
	superAllowedEfforts = map[string]bool{
		"":       true,
		"low":    true,
		"medium": true,
		"high":   true,
		"xhigh":  true,
		"max":    true,
	}
	superModelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@/-]{0,115}(?:\[[A-Za-z0-9._-]{1,12}\])?$`)
)

type superProfile struct {
	Kind   string `json:"kind"`
	Model  string `json:"model"`
	Effort string `json:"effort"`
}

type superRuntimeState struct {
	Alive     bool   `json:"alive"`
	Status    string `json:"status"`
	Kind      string `json:"kind"`
	Model     string `json:"model"`
	Effort    string `json:"effort"`
	PaneID    string `json:"pane_id"`
	SessionID string `json:"session_id"`
}

type superControlOptions struct {
	Kinds         []string                    `json:"kinds"`
	ModelsByKind  map[string][]string         `json:"models_by_kind"`
	EffortsByKind map[string][]string         `json:"efforts_by_kind"`
	CatalogByKind map[string]superKindCatalog `json:"catalog_by_kind,omitempty"`
}

type superControlCapabilities struct {
	CanSwitch bool `json:"can_switch"`
	Switching bool `json:"switching"`
}

type superRuntimeConfigResponse struct {
	AgentName    string                   `json:"agent_name"`
	Configured   superProfile             `json:"configured"`
	Runtime      superRuntimeState        `json:"runtime"`
	Options      superControlOptions      `json:"options"`
	Capabilities superControlCapabilities `json:"capabilities"`
}

type superSwitchRequest struct {
	Kind   string `json:"kind"`
	Model  string `json:"model"`
	Effort string `json:"effort"`
	Fresh  bool   `json:"fresh"`
}

type superSwitchEndpointState struct {
	Kind      string `json:"kind"`
	Model     string `json:"model"`
	Effort    string `json:"effort"`
	PaneID    string `json:"pane_id"`
	SessionID string `json:"session_id"`
}

type superSwitchResponse struct {
	OK          bool                       `json:"ok"`
	ForcedFresh bool                       `json:"forced_fresh"`
	Fresh       bool                       `json:"fresh"`
	Resumed     bool                       `json:"resumed"`
	Previous    superSwitchEndpointState   `json:"previous"`
	Current     superSwitchEndpointState   `json:"current"`
	Message     string                     `json:"message"`
	Config      superRuntimeConfigResponse `json:"config"`
}

type superControlErrorResponse struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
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
	Via            string
	At             string
}

type herdrAgentInfo struct {
	Name        string `json:"name"`
	Agent       string `json:"agent"`
	Kind        string `json:"kind"`
	AgentStatus string `json:"agent_status"`
	Status      string `json:"status"`
	PaneID      string `json:"pane_id"`
	Model       string `json:"model"`
	Effort      string `json:"effort"`
}

type herdrAgentGetResponse struct {
	Result *struct {
		Agent *herdrAgentInfo `json:"agent"`
	} `json:"result"`
	Agent *herdrAgentInfo `json:"agent"`
}

type teamUpJSONOutput struct {
	OK          *bool                     `json:"ok"`
	Action      string                    `json:"action"`
	ForcedFresh *bool                     `json:"forced_fresh"`
	Fresh       *bool                     `json:"fresh"`
	Resumed     *bool                     `json:"resumed"`
	Previous    *superSwitchEndpointState `json:"previous"`
	Current     *superSwitchEndpointState `json:"current"`
	Message     string                    `json:"message"`
	Error       string                    `json:"error"`
}

type discardResponseWriter struct {
	header http.Header
}

func (d *discardResponseWriter) Header() http.Header         { return d.header }
func (d *discardResponseWriter) Write(p []byte) (int, error) { return len(p), nil }
func (d *discardResponseWriter) WriteHeader(int)             {}

func isValidSuperKind(kind string) bool {
	return superAllowedKinds[kind]
}

func isValidSuperEffort(effort string) bool {
	return superAllowedEfforts[effort]
}

func isValidSuperModel(model string) bool {
	return superModelPattern.MatchString(model)
}

func defaultModelsCopy(kind string) []string {
	src := superDefaultModels[kind]
	out := make([]string, len(src))
	copy(out, src)
	return out
}

func defaultEffortsCopy() []string {
	out := make([]string, len(superDefaultEfforts))
	copy(out, superDefaultEfforts)
	return out
}

func isUnixSocket(path string) bool {
	path = strings.TrimSpace(path)
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeSocket != 0
}

func isHerdrHostDiscoveryDisabled(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	if isTruthyEnvValue(getenv(herdrNoHostDiscoveryEnv)) || isTruthyEnvValue(getenv(superTestModeEnv)) {
		return true
	}
	if isDisabledSentinel(getenv("HERDR_SOCKET_PATH")) {
		return true
	}
	return false
}

func resolveHerdrEnv(cfg Config) []string {
	return resolveHerdrEnvFrom(os.Environ(), cfg)
}

func resolveHerdrEnvFrom(baseEnv []string, cfg Config) []string {
	envMap := make(map[string]string, len(baseEnv)+4)
	order := make([]string, 0, len(baseEnv)+4)
	setEnv := func(k, v string) {
		if _, exists := envMap[k]; !exists {
			order = append(order, k)
		}
		envMap[k] = v
	}

	for _, entry := range baseEnv {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || k == "" {
			continue
		}
		setEnv(k, v)
	}

	home := strings.TrimSpace(envMap["HOME"])
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = strings.TrimSpace(h)
		}
	}
	if home != "" {
		localBin := filepath.Join(home, ".local", "bin")
		if curPath, ok := envMap["PATH"]; ok && curPath != "" {
			if !pathContainsDir(curPath, localBin) {
				setEnv("PATH", localBin+string(os.PathListSeparator)+curPath)
			}
		} else {
			setEnv("PATH", localBin+":/usr/local/bin:/usr/bin:/bin")
		}
	}

	if superHome := strings.TrimSpace(cfg.SuperHome); superHome != "" {
		setEnv(superHomeEnvVar, superHome)
	}
	if herdrBin := strings.TrimSpace(cfg.Herdr); herdrBin != "" {
		setEnv(herdrBinEnvVar, herdrBin)
	}
	if strings.TrimSpace(envMap[herdrSessionEnvVar]) == "" {
		if herdrSess := strings.TrimSpace(cfg.HerdrSession); herdrSess != "" {
			setEnv(herdrSessionEnvVar, herdrSess)
		}
	}

	curSock := strings.TrimSpace(envMap["HERDR_SOCKET_PATH"])
	switch {
	case isDisabledSentinel(curSock):
		delete(envMap, "HERDR_SOCKET_PATH")
	case isUnixSocket(curSock):
		// Keep explicit live HERDR_SOCKET_PATH untouched.
	default:
		lookupEnv := func(k string) string { return envMap[k] }
		preferredSession := strings.TrimSpace(envMap[herdrSessionEnvVar])
		if preferredSession == "" {
			preferredSession = strings.TrimSpace(cfg.HerdrSession)
		}
		superHome := strings.TrimSpace(cfg.SuperHome)
		if superHome == "" {
			superHome = strings.TrimSpace(envMap[superHomeEnvVar])
		}
		if superHome == "" {
			superHome = strings.TrimSpace(envMap[superDirEnvVar])
		}
		skipTempHostDiscovery := preferredSession == "" &&
			strings.TrimSpace(envMap[superAllowTmpHostHerdrEnv]) != "1" &&
			isIsolatedTempWorkspace(superHome, home)
		if !isHerdrHostDiscoveryDisabled(lookupEnv) && !skipTempHostDiscovery {
			if sock, sessName := discoverHerdrSocketImpl(strings.TrimSpace(envMap["XDG_CONFIG_HOME"]), home, preferredSession); sock != "" {
				setEnv("HERDR_SOCKET_PATH", sock)
				if sessName != "" {
					setEnv(herdrSessionEnvVar, sessName)
				}
			}
		}
	}

	out := make([]string, 0, len(order))
	for _, k := range order {
		v, ok := envMap[k]
		if !ok {
			continue
		}
		out = append(out, k+"="+v)
	}
	return out
}

type herdrSocketCacheKey struct {
	xdgConfigHome    string
	home             string
	preferredSession string
}

type herdrSocketCacheEntry struct {
	sock    string
	session string
}

var (
	herdrSocketCacheMu sync.RWMutex
	herdrSocketCache   = make(map[herdrSocketCacheKey]herdrSocketCacheEntry)
)

func storeHerdrSocketCache(key herdrSocketCacheKey, sock, session string) {
	if sock == "" {
		return
	}
	herdrSocketCacheMu.Lock()
	if len(herdrSocketCache) >= herdrSocketCacheMaxEntries {
		herdrSocketCache = make(map[herdrSocketCacheKey]herdrSocketCacheEntry, herdrSocketCacheMaxEntries)
	}
	herdrSocketCache[key] = herdrSocketCacheEntry{
		sock:    sock,
		session: session,
	}
	herdrSocketCacheMu.Unlock()
}

func discoverHerdrSocket(xdgConfigHome, home, preferredSession string) (string, string) {
	if isHerdrHostDiscoveryDisabled(os.Getenv) {
		return "", ""
	}
	return discoverHerdrSocketImpl(xdgConfigHome, home, preferredSession)
}

func discoverHerdrSocketImpl(xdgConfigHome, home, preferredSession string) (string, string) {
	xdg := strings.TrimSpace(xdgConfigHome)
	h := strings.TrimSpace(home)
	pref := strings.TrimSpace(preferredSession)
	cacheKey := herdrSocketCacheKey{
		xdgConfigHome:    xdg,
		home:             h,
		preferredSession: pref,
	}

	herdrSocketCacheMu.RLock()
	cached, hasCached := herdrSocketCache[cacheKey]
	herdrSocketCacheMu.RUnlock()
	if hasCached && cached.sock != "" {
		if isUnixSocket(cached.sock) {
			return cached.sock, cached.session
		}
		herdrSocketCacheMu.Lock()
		if cur, ok := herdrSocketCache[cacheKey]; ok && cur.sock == cached.sock {
			delete(herdrSocketCache, cacheKey)
		}
		herdrSocketCacheMu.Unlock()
	}

	var herdrDirs []string
	addDir := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		clean := filepath.Clean(dir)
		for _, existing := range herdrDirs {
			if existing == clean {
				return
			}
		}
		herdrDirs = append(herdrDirs, clean)
	}

	if xdg != "" {
		addDir(filepath.Join(xdg, "herdr"))
	}
	if h != "" {
		addDir(filepath.Join(h, ".config", "herdr"))
		addDir(filepath.Join(h, "Library", "Application Support", "herdr"))
	}

	// 1. Preferred session: sessions/<HerdrSession>/herdr.sock
	if pref != "" {
		for _, hdir := range herdrDirs {
			cand := filepath.Join(hdir, "sessions", pref, "herdr.sock")
			if isUnixSocket(cand) {
				storeHerdrSocketCache(cacheKey, cand, pref)
				return cand, pref
			}
		}
	}

	// 2. Default socket: herdr.sock
	for _, hdir := range herdrDirs {
		cand := filepath.Join(hdir, "herdr.sock")
		if isUnixSocket(cand) {
			storeHerdrSocketCache(cacheKey, cand, "")
			return cand, ""
		}
	}

	// 3. Newest sessions/*/herdr.sock by mtime descending.
	type sockEntry struct {
		path    string
		session string
		modTime time.Time
	}
	var extras []sockEntry
	for _, hdir := range herdrDirs {
		sessDir := filepath.Join(hdir, "sessions")
		entries, err := os.ReadDir(sessDir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			name := entry.Name()
			cand := filepath.Join(sessDir, name, "herdr.sock")
			info, statErr := os.Stat(cand)
			if statErr != nil || info.Mode()&os.ModeSocket == 0 {
				continue
			}
			extras = append(extras, sockEntry{
				path:    cand,
				session: name,
				modTime: info.ModTime(),
			})
		}
	}
	if len(extras) > 0 {
		sort.Slice(extras, func(i, j int) bool {
			if !extras[i].modTime.Equal(extras[j].modTime) {
				return extras[i].modTime.After(extras[j].modTime)
			}
			return extras[i].path < extras[j].path
		})
		storeHerdrSocketCache(cacheKey, extras[0].path, extras[0].session)
		return extras[0].path, extras[0].session
	}
	return "", ""
}

type superJSONCacheEntry struct {
	key fileStatCacheKey
	doc map[string]any
}

var (
	superJSONCacheMu sync.RWMutex
	superJSONCache   = make(map[string]superJSONCacheEntry)
)

func cloneJSONValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		return cloneJSONMap(val)
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = cloneJSONValue(item)
		}
		return out
	default:
		return val
	}
}

func cloneJSONMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = cloneJSONValue(v)
	}
	return out
}

func invalidateSuperJSONCache(path string) {
	clean := filepath.Clean(strings.TrimSpace(path))
	if clean == "" || clean == "." {
		return
	}
	superJSONCacheMu.Lock()
	delete(superJSONCache, clean)
	superJSONCacheMu.Unlock()
}

func readSuperJSONRawExists(path string) (map[string]any, bool, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return map[string]any{}, false, nil
	}
	clean := filepath.Clean(path)
	info, err := os.Stat(clean)
	if err != nil {
		if os.IsNotExist(err) {
			invalidateSuperJSONCache(clean)
			return map[string]any{}, false, nil
		}
		return nil, false, err
	}
	statKey := statFileCacheKey(info)

	superJSONCacheMu.RLock()
	if entry, ok := superJSONCache[clean]; ok && entry.key == statKey {
		superJSONCacheMu.RUnlock()
		return cloneJSONMap(entry.doc), true, nil
	}
	superJSONCacheMu.RUnlock()

	f, err := os.Open(clean)
	if err != nil {
		if os.IsNotExist(err) {
			invalidateSuperJSONCache(clean)
			return map[string]any{}, false, nil
		}
		return nil, false, err
	}
	defer f.Close()

	fdInfo, err := f.Stat()
	if err != nil {
		return nil, true, err
	}
	fdKey := statFileCacheKey(fdInfo)

	raw, err := io.ReadAll(f)
	if err != nil {
		return nil, true, err
	}
	var doc map[string]any
	if len(bytes.TrimSpace(raw)) == 0 {
		doc = map[string]any{}
	} else {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&doc); err != nil {
			invalidateSuperJSONCache(clean)
			return nil, true, err
		}
		if doc == nil {
			doc = map[string]any{}
		}
	}

	superJSONCacheMu.Lock()
	if len(superJSONCache) >= superControlStatCacheMax {
		superJSONCache = make(map[string]superJSONCacheEntry, superControlStatCacheMax)
	}
	superJSONCache[clean] = superJSONCacheEntry{
		key: fdKey,
		doc: doc,
	}
	superJSONCacheMu.Unlock()

	return cloneJSONMap(doc), true, nil
}

func readSuperJSONRaw(path string) (map[string]any, error) {
	doc, _, err := readSuperJSONRawExists(path)
	return doc, err
}

func writeBytesAtomic(path string, data []byte, mode os.FileMode) error {
	if mode == 0 {
		mode = 0o600
	}
	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(parent, ".super.json.*.tmp")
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
	if err := tmp.Chmod(mode); err != nil {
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
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	renamed = true
	return nil
}

func updateSuperJSONAtomic(path, kind, model, effort string) error {
	clean := filepath.Clean(path)
	unlock := lockFilePath(clean)
	defer unlock()

	doc, err := readSuperJSONRaw(clean)
	if err != nil {
		return err
	}
	superObj, ok := doc["super"].(map[string]any)
	if !ok || superObj == nil {
		superObj = map[string]any{}
	}
	superObj["kind"] = kind
	superObj["model"] = model
	superObj["effort"] = effort
	doc["super"] = superObj

	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := writeBytesAtomic(clean, data, 0o600); err != nil {
		return err
	}
	invalidateSuperJSONCache(clean)
	return nil
}

func readFileForBackup(path string) ([]byte, os.FileMode, bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0o600, false, nil
		}
		return nil, 0, false, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, false, err
	}
	mode := info.Mode().Perm()
	if mode == 0 {
		mode = 0o600
	}
	return raw, mode, true, nil
}

func sortedLevelKeys(levels map[string]any) []string {
	keys := make([]string, 0, len(levels))
	seen := make(map[string]bool, len(levels))
	for _, preferred := range []string{"deep", "fast"} {
		if _, ok := levels[preferred]; ok {
			keys = append(keys, preferred)
			seen[preferred] = true
		}
	}
	var rest []string
	for k := range levels {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(keys, rest...)
}

func readSuperConfiguredFromDoc(doc map[string]any) (superProfile, bool) {
	superObj, _ := doc["super"].(map[string]any)

	kind := ""
	hasKind := false
	if superObj != nil {
		if rawKind, ok := superObj["kind"].(string); ok {
			k := strings.ToLower(strings.TrimSpace(rawKind))
			if isValidSuperKind(k) {
				kind = k
				hasKind = true
			}
		}
	}
	if kind == "" {
		kind = "agy"
	}

	model := ""
	if superObj != nil {
		if rawModel, ok := superObj["model"].(string); ok {
			m := strings.TrimSpace(rawModel)
			if isValidSuperModel(m) {
				model = m
			}
		}
	}
	if model == "" {
		if levels, ok := doc["levels"].(map[string]any); ok {
			for _, lvl := range sortedLevelKeys(levels) {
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
					if isValidSuperModel(m) {
						model = m
						break
					}
				}
			}
		}
	}
	if model == "" {
		if defaults := superDefaultModels[kind]; len(defaults) > 0 {
			model = defaults[0]
		}
	}

	effort := ""
	if superObj != nil {
		if rawEffort, ok := superObj["effort"].(string); ok {
			e := strings.ToLower(strings.TrimSpace(rawEffort))
			if isValidSuperEffort(e) {
				effort = e
			}
		}
	}

	return superProfile{
		Kind:   kind,
		Model:  model,
		Effort: effort,
	}, hasKind
}

func readSuperOptionsFromFile(superJSONPath, runtimeKind, runtimeModel string) superControlOptions {
	doc, err := readSuperJSONRaw(superJSONPath)
	if err != nil {
		doc = map[string]any{}
	}
	return buildSuperOptionsFromDoc(doc, runtimeKind, runtimeModel)
}

func buildSuperOptionsFromDoc(doc map[string]any, runtimeKind, runtimeModel string) superControlOptions {
	modelsByKind := make(map[string][]string, len(superControlKinds))
	seenModels := make(map[string]map[string]bool, len(superControlKinds))
	for _, k := range superControlKinds {
		modelsByKind[k] = []string{}
		seenModels[k] = map[string]bool{}
	}

	addModel := func(kind, raw string) {
		k := strings.ToLower(strings.TrimSpace(kind))
		if !isValidSuperKind(k) {
			return
		}
		m := strings.TrimSpace(raw)
		if !isValidSuperModel(m) || seenModels[k][m] {
			return
		}
		seenModels[k][m] = true
		modelsByKind[k] = append(modelsByKind[k], m)
	}

	superObj, _ := doc["super"].(map[string]any)

	// 1. super.models[k] from super.json
	if superObj != nil {
		if modelsMap, ok := superObj["models"].(map[string]any); ok {
			for _, k := range superControlKinds {
				if arr, ok := modelsMap[k].([]any); ok {
					for _, item := range arr {
						if s, ok := item.(string); ok {
							addModel(k, s)
						}
					}
				}
			}
		}
	}

	// 2. super.model (for super.kind) and runtimeModel (for runtimeKind)
	if superObj != nil {
		cfgKind := "agy"
		if rawKind, ok := superObj["kind"].(string); ok {
			if k := strings.ToLower(strings.TrimSpace(rawKind)); isValidSuperKind(k) {
				cfgKind = k
			}
		}
		if rawModel, ok := superObj["model"].(string); ok {
			addModel(cfgKind, rawModel)
		}
	}
	addModel(runtimeKind, runtimeModel)

	// 3. levels.*.<k>[0] from super.json (filtered by Super model_filter policy so
	// lightweight worker-level models such as flash/haiku do not leak into Super).
	policy := parseSuperModelFilterPolicy(doc)
	if levels, ok := doc["levels"].(map[string]any); ok {
		for _, lvl := range sortedLevelKeys(levels) {
			lvlMap, ok := levels[lvl].(map[string]any)
			if !ok {
				continue
			}
			for _, k := range superControlKinds {
				arr, ok := lvlMap[k].([]any)
				if !ok || len(arr) == 0 {
					continue
				}
				if s, ok := arr[0].(string); ok {
					spec := superModelSpec{ID: s, Name: s}
					preserved := false
					for _, inc := range policy.IncludeModels {
						if matchesModelIdentifier(spec, inc) {
							preserved = true
							break
						}
					}
					if !preserved {
						if !policy.IncludeLightweight && isLightweightSuperModel(spec) {
							continue
						}
						excluded := false
						for _, pat := range policy.ExcludePatterns {
							if matchesFilterPattern(spec, pat) {
								excluded = true
								break
							}
						}
						if excluded {
							continue
						}
					}
					addModel(k, s)
				}
			}
		}
	}

	// 4. Generic fallback list if still empty for kind k.
	for _, k := range superControlKinds {
		if len(modelsByKind[k]) == 0 {
			modelsByKind[k] = defaultModelsCopy(k)
		}
	}

	effortsByKind := make(map[string][]string, len(superControlKinds))
	var rawEfforts map[string]any
	if superObj != nil {
		rawEfforts, _ = superObj["efforts"].(map[string]any)
	}
	for _, k := range superControlKinds {
		var list []string
		seen := map[string]bool{}
		if rawEfforts != nil {
			if arr, ok := rawEfforts[k].([]any); ok {
				for _, item := range arr {
					s, ok := item.(string)
					if !ok {
						continue
					}
					e := strings.ToLower(strings.TrimSpace(s))
					if !isValidSuperEffort(e) || seen[e] {
						continue
					}
					seen[e] = true
					list = append(list, e)
				}
			}
		}
		if len(list) == 0 {
			list = defaultEffortsCopy()
		}
		effortsByKind[k] = list
	}

	kinds := make([]string, len(superControlKinds))
	copy(kinds, superControlKinds)
	return superControlOptions{
		Kinds:         kinds,
		ModelsByKind:  modelsByKind,
		EffortsByKind: effortsByKind,
	}
}

type superSessionCacheEntry struct {
	key  fileStatCacheKey
	snap superSessionSnapshot
}

var (
	superSessionCacheMu sync.RWMutex
	superSessionCache   = make(map[string]superSessionCacheEntry)
)

func storeSuperSessionCache(clean string, key fileStatCacheKey, snap superSessionSnapshot) {
	superSessionCacheMu.Lock()
	if len(superSessionCache) >= superControlStatCacheMax {
		superSessionCache = make(map[string]superSessionCacheEntry, superControlStatCacheMax)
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

	if info.Size() <= 0 || info.Size() > superSessionMaxBytes {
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

	raw, err := io.ReadAll(io.LimitReader(f, superSessionMaxBytes+1))
	if err != nil {
		return superSessionSnapshot{}
	}
	if len(raw) == 0 || int64(len(raw)) > superSessionMaxBytes {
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
		Via            string  `json:"via"`
		At             string  `json:"at"`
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
	if kind != "" && !isValidSuperKind(kind) {
		kind = ""
	}
	if kind == "" && (sid != "" || cid != "" || paneID != "") {
		kind = "agy"
	}
	model := strings.TrimSpace(parsed.Model)
	if model != "" && !isValidSuperModel(model) {
		model = ""
	}
	effort := ""
	hasEffort := false
	if parsed.Effort != nil {
		e := strings.ToLower(strings.TrimSpace(*parsed.Effort))
		if isValidSuperEffort(e) {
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
			Via:            strings.TrimSpace(parsed.Via),
			At:             strings.TrimSpace(parsed.At),
		}
	}
	storeSuperSessionCache(clean, fdKey, snap)
	return snap
}

// readSuperProfileSummary returns a lightweight local-only Super profile for
// GET /api/threads polling (reads super.json + super-session.json with ZERO subprocesses).
// Returns nil when neither super.json nor super-session.json exists, matching
// statusline / claude_statusline / quota_cache omission semantics.
func readSuperProfileSummary(cfg Config) *superProfile {
	if strings.TrimSpace(cfg.SuperHome) == "" {
		return nil
	}
	superJSONPath := filepath.Join(cfg.SuperHome, "super.json")
	doc, hasSuperJSON, _ := readSuperJSONRawExists(superJSONPath)
	sess := readSuperSessionSnapshot(cfg.SuperHome)
	if !hasSuperJSON && !sess.Exists {
		return nil
	}

	configured, _ := readSuperConfiguredFromDoc(doc)

	out := configured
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
	return &out
}

func resolveSuperAgentName(cfg Config, doc map[string]any) string {
	if name := strings.TrimSpace(cfg.SuperAgentName); name != "" && name != "super" {
		return name
	}
	if doc != nil {
		if raw, ok := doc["super_agent_name"].(string); ok {
			if name := strings.TrimSpace(raw); name != "" {
				return name
			}
		}
	}
	if name := strings.TrimSpace(cfg.SuperAgentName); name != "" {
		return name
	}
	return "super"
}

func runSuperHerdr(ctx context.Context, cfg Config, args ...string) ([]byte, error) {
	qCtx, cancel := context.WithTimeout(ctx, superHerdrQueryTimeout)
	defer cancel()
	if cfg.SuperHerdrExec != nil {
		return cfg.SuperHerdrExec(qCtx, args)
	}
	bin := strings.TrimSpace(cfg.Herdr)
	if bin == "" {
		bin = "herdr"
	}
	cmd := exec.CommandContext(qCtx, bin, args...)
	cmd.Env = resolveHerdrEnv(cfg)
	return cmd.Output()
}

func parseHerdrAgentGet(raw []byte) *herdrAgentInfo {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	var resp herdrAgentGetResponse
	if err := json.Unmarshal(trimmed, &resp); err != nil {
		return nil
	}
	if resp.Result != nil && resp.Result.Agent != nil {
		return resp.Result.Agent
	}
	return resp.Agent
}

func normalizeSuperRuntimeStatus(raw string, alive bool) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "idle", "working", "done", "blocked":
		return strings.ToLower(strings.TrimSpace(raw)), alive
	case "offline":
		return "offline", false
	default:
		if alive {
			return "idle", true
		}
		return "offline", false
	}
}

func cloneHerdrAgentInfo(a *herdrAgentInfo) *herdrAgentInfo {
	if a == nil {
		return nil
	}
	cp := *a
	return &cp
}

func makeLiveRuntimeKey(cfg Config, agentName string) superLiveRuntimeKey {
	superHome := strings.TrimSpace(cfg.SuperHome)
	if superHome != "" {
		superHome = filepath.Clean(superHome)
	}
	return superLiveRuntimeKey{
		superHome:    superHome,
		herdrBin:     strings.TrimSpace(cfg.Herdr),
		herdrSession: strings.TrimSpace(cfg.HerdrSession),
		agentName:    strings.TrimSpace(agentName),
	}
}

func (c *modelDiscoveryCache) getLiveRuntimeFlight(key superLiveRuntimeKey) *liveRuntimeFlight {
	c.liveFlightsMu.Lock()
	defer c.liveFlightsMu.Unlock()
	if c.liveFlights == nil {
		c.liveFlights = make(map[superLiveRuntimeKey]*liveRuntimeFlight)
	}
	if f, ok := c.liveFlights[key]; ok {
		return f
	}
	if len(c.liveFlights) >= 32 {
		c.liveFlights = make(map[superLiveRuntimeKey]*liveRuntimeFlight)
	}
	f := &liveRuntimeFlight{}
	c.liveFlights[key] = f
	return f
}

func (c *modelDiscoveryCache) invalidateLiveRuntime() {
	if c == nil {
		return
	}
	c.liveMu.Lock()
	c.liveGeneration++
	c.liveCache = make(map[superLiveRuntimeKey]cachedLiveAgent)
	c.liveMu.Unlock()
}

func (c *modelDiscoveryCache) queryLiveHerdrAgent(
	ctx context.Context,
	cfg Config,
	agentName string,
	forceRefresh bool,
) *herdrAgentInfo {
	if c == nil {
		if out, err := runSuperHerdr(ctx, cfg, "agent", "get", agentName); err == nil {
			return parseHerdrAgentGet(out)
		}
		return nil
	}

	key := makeLiveRuntimeKey(cfg, agentName)
	now := c.currentTime()
	if !forceRefresh {
		c.liveMu.RLock()
		entry, ok := c.liveCache[key]
		c.liveMu.RUnlock()
		if ok && entry.hasData && !entry.fetchedAt.IsZero() {
			age := now.Sub(entry.fetchedAt)
			if age >= 0 && age < superLiveRuntimeTTL {
				return cloneHerdrAgentInfo(entry.agent)
			}
		}
	}

	if ctx != nil && ctx.Err() != nil {
		c.liveMu.RLock()
		entry, ok := c.liveCache[key]
		c.liveMu.RUnlock()
		if ok && entry.hasData {
			return cloneHerdrAgentInfo(entry.agent)
		}
		return nil
	}

	flight := c.getLiveRuntimeFlight(key)
	flight.mu.Lock()
	defer flight.mu.Unlock()

	now = c.currentTime()
	if !forceRefresh {
		c.liveMu.RLock()
		entry, ok := c.liveCache[key]
		c.liveMu.RUnlock()
		if ok && entry.hasData && !entry.fetchedAt.IsZero() {
			age := now.Sub(entry.fetchedAt)
			if age >= 0 && age < superLiveRuntimeTTL {
				return cloneHerdrAgentInfo(entry.agent)
			}
		}
	}

	c.liveMu.RLock()
	gen := c.liveGeneration
	c.liveMu.RUnlock()

	queryCtx, cancel := context.WithTimeout(context.Background(), superHerdrQueryTimeout)
	defer cancel()

	var agent *herdrAgentInfo
	if out, err := runSuperHerdr(queryCtx, cfg, "agent", "get", agentName); err == nil {
		agent = parseHerdrAgentGet(out)
	}

	c.liveMu.Lock()
	if c.liveGeneration == gen {
		if c.liveCache == nil {
			c.liveCache = make(map[superLiveRuntimeKey]cachedLiveAgent)
		}
		if len(c.liveCache) >= 32 {
			c.liveCache = make(map[superLiveRuntimeKey]cachedLiveAgent)
		}
		c.liveCache[key] = cachedLiveAgent{
			agent:     cloneHerdrAgentInfo(agent),
			hasData:   true,
			fetchedAt: now,
		}
	}
	c.liveMu.Unlock()

	return agent
}

func querySuperLiveRuntime(ctx context.Context, cfg Config) superRuntimeState {
	doc, _ := readSuperJSONRaw(filepath.Join(cfg.SuperHome, "super.json"))
	configured, _ := readSuperConfiguredFromDoc(doc)
	sess := readSuperSessionSnapshot(cfg.SuperHome)
	agentName := resolveSuperAgentName(cfg, doc)
	return querySuperLiveRuntimeWithState(ctx, cfg, agentName, configured, sess)
}

func querySuperLiveRuntimeWithState(
	ctx context.Context,
	cfg Config,
	agentName string,
	configured superProfile,
	sess superSessionSnapshot,
) superRuntimeState {
	return querySuperLiveRuntimeWithCache(ctx, cfg, nil, agentName, configured, sess, true)
}

func querySuperLiveRuntimeWithCache(
	ctx context.Context,
	cfg Config,
	cache *modelDiscoveryCache,
	agentName string,
	configured superProfile,
	sess superSessionSnapshot,
	forceRefresh bool,
) superRuntimeState {
	agent := cache.queryLiveHerdrAgent(ctx, cfg, agentName, forceRefresh)
	return buildSuperRuntimeState(agent, configured, sess)
}

func buildSuperRuntimeState(
	agent *herdrAgentInfo,
	configured superProfile,
	sess superSessionSnapshot,
) superRuntimeState {
	alive := false
	status := "offline"
	liveKind := ""
	livePane := ""
	liveModel := ""
	liveEffort := ""

	if agent != nil {
		rawKind := strings.TrimSpace(agent.Agent)
		if rawKind == "" {
			rawKind = strings.TrimSpace(agent.Kind)
		}
		rawStatus := strings.TrimSpace(agent.AgentStatus)
		if rawStatus == "" {
			rawStatus = strings.TrimSpace(agent.Status)
		}
		livePane = strings.TrimSpace(agent.PaneID)

		if rawKind != "" || rawStatus != "" || livePane != "" {
			alive = true
			status, alive = normalizeSuperRuntimeStatus(rawStatus, alive)
		}
		if k := strings.ToLower(rawKind); isValidSuperKind(k) {
			liveKind = k
		}
		if m := strings.TrimSpace(agent.Model); isValidSuperModel(m) {
			liveModel = m
		}
		if e := strings.ToLower(strings.TrimSpace(agent.Effort)); e != "" && isValidSuperEffort(e) {
			liveEffort = e
		}
	}

	if alive {
		rt := superRuntimeState{
			Alive:  true,
			Status: status,
			Kind:   liveKind,
			PaneID: livePane,
			Model:  liveModel,
			Effort: liveEffort,
		}
		if rt.Kind == "" {
			if sess.Exists && sess.Kind != "" {
				rt.Kind = sess.Kind
			} else {
				rt.Kind = configured.Kind
			}
		}
		if rt.PaneID == "" && sess.Exists {
			rt.PaneID = sess.PaneID
		}
		sessMatchesKind := sess.Exists && (sess.Kind == "" || rt.Kind == "" || sess.Kind == rt.Kind)
		if sessMatchesKind {
			rt.SessionID = sess.SessionID
			if rt.Model == "" {
				rt.Model = sess.Model
			}
			if rt.Effort == "" && sess.HasEffort {
				rt.Effort = sess.Effort
			}
		}
		if rt.Kind == configured.Kind {
			if rt.Model == "" {
				rt.Model = configured.Model
			}
			if rt.Effort == "" && !(sessMatchesKind && sess.HasEffort) {
				rt.Effort = configured.Effort
			}
		}
		return rt
	}

	// Offline: expose saved session metadata (including legacy session without kind -> "agy").
	rt := superRuntimeState{
		Alive:  false,
		Status: "offline",
	}
	if sess.Exists {
		rt.Kind = sess.Kind
		rt.Model = sess.Model
		rt.Effort = sess.Effort
		rt.PaneID = sess.PaneID
		rt.SessionID = sess.SessionID
		if rt.Kind == configured.Kind {
			if rt.Model == "" {
				rt.Model = configured.Model
			}
			if !sess.HasEffort {
				rt.Effort = configured.Effort
			}
		}
	}
	return rt
}

func canExecuteTeamBin(teamBin string) bool {
	p := strings.TrimSpace(teamBin)
	if p == "" {
		return false
	}
	if strings.ContainsRune(p, filepath.Separator) || strings.Contains(p, "/") {
		info, err := os.Stat(p)
		return err == nil && !info.IsDir() && info.Mode().Perm()&0o111 != 0
	}
	_, err := exec.LookPath(p)
	return err == nil
}

func canSwitchSuper(cfg Config) bool {
	if cfg.SuperSwitchExec != nil {
		return true
	}
	return canExecuteTeamBin(cfg.TeamBin)
}

func buildSuperRuntimeConfig(ctx context.Context, cfg Config, switching bool) superRuntimeConfigResponse {
	return buildSuperRuntimeConfigWithDiscovery(ctx, cfg, nil, switching, false)
}

func buildSuperRuntimeConfigWithDiscovery(
	ctx context.Context,
	cfg Config,
	discovery *modelDiscoveryCache,
	switching bool,
	forceRefresh bool,
) superRuntimeConfigResponse {
	superJSONPath := filepath.Join(cfg.SuperHome, "super.json")
	doc, err := readSuperJSONRaw(superJSONPath)
	if err != nil {
		doc = map[string]any{}
	}
	agentName := resolveSuperAgentName(cfg, doc)
	configured, _ := readSuperConfiguredFromDoc(doc)
	sess := readSuperSessionSnapshot(cfg.SuperHome)
	rt := querySuperLiveRuntimeWithCache(ctx, cfg, discovery, agentName, configured, sess, forceRefresh)

	var options superControlOptions
	if discovery != nil {
		options = discovery.Discover(ctx, cfg, doc, rt, forceRefresh)
	} else {
		options = buildSuperOptionsFromDoc(doc, rt.Kind, rt.Model)
	}

	return superRuntimeConfigResponse{
		AgentName:  agentName,
		Configured: configured,
		Runtime:    rt,
		Options:    options,
		Capabilities: superControlCapabilities{
			CanSwitch: canSwitchSuper(cfg),
			Switching: switching,
		},
	}
}

func writeSuperControlJSON(w http.ResponseWriter, r *http.Request, status int, payload any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if r == nil || r.Method != http.MethodHead {
		_ = json.NewEncoder(w).Encode(payload)
	}
}

func writeSuperControlError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(superControlErrorResponse{
		OK:    false,
		Error: message,
	})
}

func checkSuperSameSiteJSON(w http.ResponseWriter, r *http.Request) bool {
	rec := &discardResponseWriter{header: make(http.Header)}
	if superSameSite(rec, r) {
		return true
	}
	writeSuperControlError(w, http.StatusForbidden, "跨站请求已被拒绝")
	return false
}

func (s *Server) serveSuperRuntimeConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	refreshParam := strings.TrimSpace(r.URL.Query().Get("refresh"))
	forceRefresh := refreshParam == "1" || strings.EqualFold(refreshParam, "true")
	resp := buildSuperRuntimeConfigWithDiscovery(r.Context(), s.cfg, s.discovery, s.superSwitching.Load(), forceRefresh)
	writeSuperJSON(w, r, resp)
}

func parseTeamUpJSON(raw []byte) (*teamUpJSONOutput, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false
	}
	var direct teamUpJSONOutput
	if err := json.Unmarshal(trimmed, &direct); err == nil {
		return &direct, true
	}
	lines := strings.Split(string(trimmed), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "{") && strings.HasSuffix(line, "}") {
			var parsed teamUpJSONOutput
			if err := json.Unmarshal([]byte(line), &parsed); err == nil {
				return &parsed, true
			}
		}
	}
	return nil, false
}

func compactControlText(raw string, maxRunes int) string {
	var b strings.Builder
	pendingSpace := false
	for _, r := range raw {
		switch {
		case unicode.IsSpace(r):
			pendingSpace = b.Len() > 0
		case unicode.IsControl(r):
		default:
			if pendingSpace {
				b.WriteByte(' ')
				pendingSpace = false
			}
			b.WriteRune(r)
		}
	}
	s := strings.TrimSpace(b.String())
	runes := []rune(s)
	if maxRunes > 0 && len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "…"
	}
	return s
}

func extractSwitchErrorMessage(execCtx context.Context, err error, stdout, stderr []byte) string {
	if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
		return "切换 Super 超时，请检查 herdr 与 CLI 状态"
	}
	for _, buf := range [][]byte{stdout, stderr} {
		if parsed, ok := parseTeamUpJSON(buf); ok {
			if msg := compactControlText(parsed.Error, superSwitchErrMaxRunes); msg != "" {
				return msg
			}
			if msg := compactControlText(parsed.Message, superSwitchErrMaxRunes); msg != "" {
				return msg
			}
		}
	}
	if detail := compactControlText(string(stderr), superSwitchErrMaxRunes); detail != "" {
		return "切换 Super 失败：" + detail
	}
	if detail := compactControlText(string(stdout), superSwitchErrMaxRunes); detail != "" {
		return "切换 Super 失败：" + detail
	}
	if err != nil {
		return "切换 Super 失败：" + compactControlText(err.Error(), superSwitchErrMaxRunes)
	}
	return "切换 Super 失败"
}

func mergeEndpointState(base superSwitchEndpointState, override *superSwitchEndpointState) superSwitchEndpointState {
	if override == nil {
		return base
	}
	if v := strings.TrimSpace(override.Kind); v != "" {
		base.Kind = v
	}
	if v := strings.TrimSpace(override.Model); v != "" {
		base.Model = v
	}
	if v := strings.TrimSpace(override.Effort); v != "" {
		base.Effort = v
	}
	if v := strings.TrimSpace(override.PaneID); v != "" {
		base.PaneID = v
	}
	if v := strings.TrimSpace(override.SessionID); v != "" {
		base.SessionID = v
	}
	return base
}

func defaultSwitchMessage(kind, model, effort string, forcedFresh, fresh, resumed bool) string {
	label := kind + " / " + model
	if effort != "" {
		label += " (" + effort + ")"
	}
	switch {
	case forcedFresh:
		return "已切换 Super 到 " + label + "（跨 CLI 强制新会话）"
	case fresh:
		return "已切换 Super 到 " + label + "（新会话）"
	case resumed:
		return "已切换 Super 到 " + label + "（已续接会话）"
	default:
		return "已切换 Super 到 " + label
	}
}

func (s *Server) serveSuperSwitch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeSuperControlError(w, http.StatusMethodNotAllowed, "仅支持 POST 请求")
		return
	}
	if !checkSuperSameSiteJSON(w, r) {
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, "application/json") {
		writeSuperControlError(w, http.StatusUnsupportedMediaType, "请求格式必须为 JSON")
		return
	}

	if !s.superSwitchMu.TryLock() {
		writeSuperControlError(w, http.StatusConflict, "Super 正在切换中，请稍候")
		return
	}
	s.superSwitching.Store(true)
	defer func() {
		s.superSwitching.Store(false)
		s.superSwitchMu.Unlock()
	}()

	r.Body = http.MaxBytesReader(w, r.Body, superSwitchBodyLimit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var req superSwitchRequest
	if err := decoder.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeSuperControlError(w, http.StatusRequestEntityTooLarge, "请求体过大")
			return
		}
		writeSuperControlError(w, http.StatusBadRequest, "请求参数无效")
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		writeSuperControlError(w, http.StatusBadRequest, "请求参数无效")
		return
	}

	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if !isValidSuperKind(kind) {
		writeSuperControlError(w, http.StatusBadRequest, "kind 仅支持 agy 或 claude")
		return
	}
	model := req.Model
	if !isValidSuperModel(model) {
		writeSuperControlError(w, http.StatusBadRequest, "model 参数不合法")
		return
	}
	effort := strings.ToLower(strings.TrimSpace(req.Effort))
	if !isValidSuperEffort(effort) {
		writeSuperControlError(w, http.StatusBadRequest, "effort 参数不合法")
		return
	}

	if s.discovery != nil {
		if rawCat, ok := s.discovery.DiscoverKindRaw(r.Context(), s.cfg, kind, false); ok {
			normalizedEffort, validationErr := validateAndNormalizeSuperSwitchEffort(rawCat, model, effort)
			if validationErr != "" {
				writeSuperControlError(w, http.StatusBadRequest, validationErr)
				return
			}
			effort = normalizedEffort
		}
	}

	if !canSwitchSuper(s.cfg) {
		writeSuperControlError(w, http.StatusInternalServerError, "未找到可执行的 team 命令")
		return
	}

	superJSONPath := filepath.Join(s.cfg.SuperHome, "super.json")
	prevBytes, prevMode, hadPrev, err := readFileForBackup(superJSONPath)
	if err != nil {
		writeSuperControlError(w, http.StatusInternalServerError, "读取 super.json 失败")
		return
	}
	prevDoc, err := readSuperJSONRaw(superJSONPath)
	if err != nil {
		writeSuperControlError(w, http.StatusInternalServerError, "解析 super.json 失败")
		return
	}
	agentName := resolveSuperAgentName(s.cfg, prevDoc)
	prevConfigured, hasConfiguredKind := readSuperConfiguredFromDoc(prevDoc)
	prevSess := readSuperSessionSnapshot(s.cfg.SuperHome)
	prevLive := querySuperLiveRuntimeWithCache(r.Context(), s.cfg, s.discovery, agentName, prevConfigured, prevSess, true)

	prevKind := ""
	var prevState superSwitchEndpointState
	switch {
	case prevLive.Alive && prevLive.Kind != "":
		prevKind = prevLive.Kind
		prevState = superSwitchEndpointState{
			Kind:      prevLive.Kind,
			Model:     prevLive.Model,
			Effort:    prevLive.Effort,
			PaneID:    prevLive.PaneID,
			SessionID: prevLive.SessionID,
		}
	case prevSess.Exists && prevSess.Kind != "":
		prevKind = prevSess.Kind
		prevState = superSwitchEndpointState{
			Kind:      prevLive.Kind,
			Model:     prevLive.Model,
			Effort:    prevLive.Effort,
			PaneID:    prevLive.PaneID,
			SessionID: prevLive.SessionID,
		}
	case hadPrev || hasConfiguredKind:
		prevKind = prevConfigured.Kind
		prevState = superSwitchEndpointState{
			Kind:   prevConfigured.Kind,
			Model:  prevConfigured.Model,
			Effort: prevConfigured.Effort,
		}
	}

	forcedFresh := prevKind != "" && prevKind != kind
	effectiveFresh := req.Fresh || forcedFresh

	if err := updateSuperJSONAtomic(superJSONPath, kind, model, effort); err != nil {
		writeSuperControlError(w, http.StatusInternalServerError, "写入 super.json 失败")
		return
	}

	rollback := func() {
		unlock := lockFilePath(filepath.Clean(superJSONPath))
		defer unlock()
		if hadPrev {
			_ = writeBytesAtomic(superJSONPath, prevBytes, prevMode)
		} else {
			_ = os.Remove(superJSONPath)
		}
		invalidateSuperJSONCache(superJSONPath)
	}

	args := []string{
		"up",
		"--replace",
		"--kind", kind,
		"--model", model,
		"--effort", effort,
		"--json",
	}
	if effectiveFresh {
		args = append(args, "--fresh")
	}

	execCtx, cancel := context.WithTimeout(r.Context(), superSwitchExecTimeout)
	defer cancel()

	var (
		stdoutBytes []byte
		stderrBytes []byte
		execErr     error
	)
	if s.cfg.SuperSwitchExec != nil {
		stdoutBytes, execErr = s.cfg.SuperSwitchExec(execCtx, args)
	} else {
		cmd := exec.CommandContext(execCtx, s.cfg.TeamBin, args...)
		cmd.Env = resolveHerdrEnv(s.cfg)
		var stdoutBuf, stderrBuf bytes.Buffer
		cmd.Stdout = &stdoutBuf
		cmd.Stderr = &stderrBuf
		execErr = cmd.Run()
		stdoutBytes = stdoutBuf.Bytes()
		stderrBytes = stderrBuf.Bytes()
	}

	s.discovery.invalidateLiveRuntime()

	parsedOut, hasParsedOut := parseTeamUpJSON(stdoutBytes)
	if execErr != nil || (hasParsedOut && parsedOut.OK != nil && !*parsedOut.OK) {
		rollback()
		msg := extractSwitchErrorMessage(execCtx, execErr, stdoutBytes, stderrBytes)
		writeSuperControlError(w, http.StatusBadGateway, msg)
		return
	}

	refreshedCfg := buildSuperRuntimeConfigWithDiscovery(r.Context(), s.cfg, s.discovery, false, false)

	respForcedFresh := forcedFresh
	respFresh := effectiveFresh
	respResumed := !effectiveFresh && prevState.SessionID != ""
	respPrevious := prevState
	respCurrent := superSwitchEndpointState{
		Kind:      kind,
		Model:     model,
		Effort:    effort,
		PaneID:    refreshedCfg.Runtime.PaneID,
		SessionID: refreshedCfg.Runtime.SessionID,
	}
	respMessage := ""

	if hasParsedOut {
		if parsedOut.ForcedFresh != nil {
			respForcedFresh = respForcedFresh || *parsedOut.ForcedFresh
		}
		if parsedOut.Fresh != nil {
			respFresh = *parsedOut.Fresh
		}
		if parsedOut.Resumed != nil {
			respResumed = *parsedOut.Resumed
		}
		respPrevious = mergeEndpointState(respPrevious, parsedOut.Previous)
		respCurrent = mergeEndpointState(respCurrent, parsedOut.Current)
		if parsedOut.Current != nil && parsedOut.Current.Effort == "" && effort == "" {
			respCurrent.Effort = ""
		}
		respMessage = strings.TrimSpace(parsedOut.Message)
	}
	if respMessage == "" {
		respMessage = defaultSwitchMessage(kind, model, effort, respForcedFresh, respFresh, respResumed)
	}

	writeSuperControlJSON(w, r, http.StatusOK, superSwitchResponse{
		OK:          true,
		ForcedFresh: respForcedFresh,
		Fresh:       respFresh,
		Resumed:     respResumed,
		Previous:    respPrevious,
		Current:     respCurrent,
		Message:     respMessage,
		Config:      refreshedCfg,
	})
}

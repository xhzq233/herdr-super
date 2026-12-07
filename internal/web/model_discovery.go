package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	agyDiscoveryTTL               = 5 * time.Minute
	claudeDiscoveryTTL            = 5 * time.Minute
	cliFailureCooldown            = 45 * time.Second
	cliDiscoveryTimeout           = 6 * time.Second
	claudeScanChunkSize           = 2 << 20
	claudeScanOverlap             = 128 << 10
	claudeVersionLookback         = 2048
	claudeAliasLookahead          = 16 << 10
	claudePublishedMaxSize        = 8 << 20
	claudeBinarySyncScanMaxSize   = 8 << 20
	claudeConfigMaxSize           = 16 << 20
	claudeBinaryCacheMaxEntries   = 8
	claudeFileStatCacheMaxEntries = 64
)

var (
	canonicalEffortOrder = []string{"low", "medium", "high", "xhigh", "max"}
	canonicalEffortRank  = map[string]int{
		"low":    0,
		"medium": 1,
		"high":   2,
		"xhigh":  3,
		"max":    4,
	}
	ansiEscapePattern = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\))`)
	versionFieldRe    = regexp.MustCompile(`(?:^|[^A-Za-z0-9_])"?version"?\s*:\s*(\d+)`)
	helpEffortWordRe  = regexp.MustCompile(`[A-Za-z]+`)
	agySkipFirstToken = map[string]bool{
		"fetching":  true,
		"loading":   true,
		"error":     true,
		"warning":   true,
		"warn":      true,
		"fatal":     true,
		"usage":     true,
		"available": true,
		"model":     true,
		"models":    true,
		"id":        true,
		"name":      true,
		"note":      true,
		"hint":      true,
		"failed":    true,
		"cannot":    true,
		"unable":    true,
	}
)

type superModelSpec struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	ShortName     string            `json:"short_name,omitempty"`
	Family        string            `json:"family,omitempty"`
	Aliases       []string          `json:"aliases,omitempty"`
	Section       string            `json:"section"`
	Source        string            `json:"source"`
	EffortMode    string            `json:"effort_mode"`
	Efforts       []string          `json:"efforts"`
	DefaultEffort string            `json:"default_effort,omitempty"`
	Variants      map[string]string `json:"variants,omitempty"`
}

type superKindCatalog struct {
	Source         string           `json:"source"`
	CatalogVersion int              `json:"catalog_version,omitempty"`
	DiscoveredAt   string           `json:"discovered_at,omitempty"`
	Models         []superModelSpec `json:"models"`
}

type fileStatCacheKey struct {
	modTimeNano int64
	ctimeNano   int64
	size        int64
	ino         uint64
}

func statFileCacheKey(info os.FileInfo) fileStatCacheKey {
	return fileStatCacheKey{
		modTimeNano: info.ModTime().UnixNano(),
		ctimeNano:   fileCtimeNano(info),
		size:        info.Size(),
		ino:         fileIno(info),
	}
}

type claudeBinaryCacheKey struct {
	realPath  string
	modNano   int64
	ctimeNano int64
	size      int64
	ino       uint64
}

type claudeBinaryScanResult struct {
	catalog superKindCatalog
	found   bool
	seq     uint64
}

type cachedKindDiscovery struct {
	catalog      superKindCatalog
	hasData      bool
	fetchedAt    time.Time
	lastFailedAt time.Time
}

type superLiveRuntimeKey struct {
	superHome    string
	herdrBin     string
	herdrSession string
	agentName    string
}

type cachedLiveAgent struct {
	agent     *herdrAgentInfo
	hasData   bool
	fetchedAt time.Time
}

type liveRuntimeFlight struct {
	mu sync.Mutex
}

type modelDiscoveryCache struct {
	now func() time.Time

	agyRefreshMu    sync.Mutex
	claudeRefreshMu sync.Mutex

	mu             sync.RWMutex
	agyCache       cachedKindDiscovery
	claudeCache    cachedKindDiscovery
	binaryCache    map[claudeBinaryCacheKey]claudeBinaryScanResult
	binaryCacheSeq uint64

	liveMu         sync.RWMutex
	liveCache      map[superLiveRuntimeKey]cachedLiveAgent
	liveGeneration uint64
	liveFlightsMu  sync.Mutex
	liveFlights    map[superLiveRuntimeKey]*liveRuntimeFlight
}

func newModelDiscoveryCache() *modelDiscoveryCache {
	return &modelDiscoveryCache{
		now:         time.Now,
		binaryCache: make(map[claudeBinaryCacheKey]claudeBinaryScanResult, claudeBinaryCacheMaxEntries),
		liveCache:   make(map[superLiveRuntimeKey]cachedLiveAgent),
		liveFlights: make(map[superLiveRuntimeKey]*liveRuntimeFlight),
	}
}

func (c *modelDiscoveryCache) currentTime() time.Time {
	if c != nil && c.now != nil {
		return c.now()
	}
	return time.Now()
}

func cloneModelSpec(m superModelSpec) superModelSpec {
	out := m
	if m.Aliases != nil {
		out.Aliases = append([]string(nil), m.Aliases...)
	}
	out.Efforts = make([]string, len(m.Efforts))
	copy(out.Efforts, m.Efforts)
	if m.Variants != nil {
		out.Variants = make(map[string]string, len(m.Variants))
		for k, v := range m.Variants {
			out.Variants[k] = v
		}
	}
	return out
}

func cloneKindCatalog(cat superKindCatalog) superKindCatalog {
	out := cat
	out.Models = make([]superModelSpec, len(cat.Models))
	for i, m := range cat.Models {
		out.Models[i] = cloneModelSpec(m)
	}
	return out
}

func canonicalizeEfforts(raw []string) []string {
	seen := make(map[string]bool, len(canonicalEffortOrder))
	for _, item := range raw {
		e := strings.ToLower(strings.TrimSpace(item))
		if _, ok := canonicalEffortRank[e]; ok {
			seen[e] = true
		}
	}
	out := make([]string, 0, len(seen))
	for _, e := range canonicalEffortOrder {
		if seen[e] {
			out = append(out, e)
		}
	}
	return out
}

func stringSliceContains(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

func stripBracketSuffix(modelID string) string {
	idx := strings.IndexByte(modelID, '[')
	if idx > 0 && strings.HasSuffix(modelID, "]") {
		return modelID[:idx]
	}
	return modelID
}

func resolveAgyBin(cfg Config) string {
	if b := strings.TrimSpace(cfg.AgyBin); b != "" {
		return b
	}
	return "agy"
}

func resolveClaudeBin(cfg Config) string {
	if b := strings.TrimSpace(cfg.ClaudeBin); b != "" {
		return b
	}
	return "claude"
}

func resolveClaudeHome(cfg Config) string {
	if h := strings.TrimSpace(cfg.ClaudeHome); h != "" {
		return h
	}
	if envHome := strings.TrimSpace(os.Getenv(claudeHomeEnvVar)); envHome != "" {
		return expandHomeDir(envHome)
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(filepath.Clean(home), ".claude")
	}
	return ""
}

func resolveClaudeConfigJSONPath(cfg Config) string {
	if p := strings.TrimSpace(cfg.ClaudeConfigJSONPath); p != "" {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(filepath.Clean(home), ".claude.json")
	}
	return ""
}

func discoveryExtraBinDirs() []string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return nil
	}
	cleanHome := filepath.Clean(home)
	return []string{
		filepath.Join(cleanHome, ".local", "bin"),
		filepath.Join(cleanHome, ".npm-global", "bin"),
	}
}

// resolveCLIDiscoveryEnv returns a copy of baseEnv with ~/.local/bin and
// ~/.npm-global/bin ensured in PATH, preserving all existing environment
// variables (including proxy/network settings) untouched.
func resolveCLIDiscoveryEnv(baseEnv []string) []string {
	extraDirs := discoveryExtraBinDirs()
	if len(extraDirs) == 0 {
		return append([]string(nil), baseEnv...)
	}
	out := make([]string, 0, len(baseEnv)+1)
	hasPath := false
	for _, entry := range baseEnv {
		if strings.HasPrefix(entry, "PATH=") {
			hasPath = true
			pathVal := strings.TrimPrefix(entry, "PATH=")
			for _, dir := range extraDirs {
				if !pathContainsDir(pathVal, dir) {
					if pathVal == "" {
						pathVal = dir
					} else {
						pathVal = pathVal + string(os.PathListSeparator) + dir
					}
				}
			}
			out = append(out, "PATH="+pathVal)
			continue
		}
		out = append(out, entry)
	}
	if !hasPath {
		parts := append([]string(nil), extraDirs...)
		parts = append(parts, "/usr/local/bin", "/usr/bin", "/bin")
		out = append(out, "PATH="+strings.Join(parts, string(os.PathListSeparator)))
	}
	return out
}

func resolveExecutablePath(bin string, extraDirs []string) string {
	bin = strings.TrimSpace(bin)
	if bin == "" {
		return bin
	}
	if strings.ContainsRune(bin, filepath.Separator) || strings.Contains(bin, "/") {
		return bin
	}
	if found, err := exec.LookPath(bin); err == nil && found != "" {
		return found
	}
	for _, dir := range extraDirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		cand := filepath.Join(dir, bin)
		info, err := os.Stat(cand)
		if err == nil && !info.IsDir() && info.Mode().Perm()&0o111 != 0 {
			return cand
		}
	}
	return bin
}

// --- AGY CLI Dynamic Discovery ---

func discoverAgyCatalog(ctx context.Context, cfg Config, now time.Time) (superKindCatalog, bool) {
	cmdCtx, cancel := context.WithTimeout(ctx, cliDiscoveryTimeout)
	defer cancel()

	var (
		out []byte
		err error
	)
	if cfg.AgyModelsExec != nil {
		out, err = cfg.AgyModelsExec(cmdCtx)
	} else {
		binPath := resolveExecutablePath(resolveAgyBin(cfg), discoveryExtraBinDirs())
		cmd := exec.CommandContext(cmdCtx, binPath, "models")
		cmd.Env = resolveCLIDiscoveryEnv(os.Environ())
		out, err = cmd.Output()
	}
	if err != nil {
		return superKindCatalog{}, false
	}

	models := parseAgyModelsOutput(out)
	if len(models) == 0 {
		return superKindCatalog{}, false
	}
	return superKindCatalog{
		Source:       "cli",
		DiscoveredAt: now.UTC().Format(time.RFC3339),
		Models:       models,
	}, true
}

func extractAgyEffortSuffix(modelID, displayName string) (baseID, baseName, effort string, ok bool) {
	lowerID := strings.ToLower(modelID)
	for _, eff := range canonicalEffortOrder {
		suffix := "-" + eff
		if !strings.HasSuffix(lowerID, suffix) {
			continue
		}
		candBaseID := modelID[:len(modelID)-len(suffix)]
		if candBaseID == "" || !isValidSuperModel(candBaseID) {
			continue
		}
		trimmedName := strings.TrimSpace(displayName)
		if !strings.HasSuffix(trimmedName, ")") {
			continue
		}
		openIdx := strings.LastIndexByte(trimmedName, '(')
		if openIdx <= 0 {
			continue
		}
		label := strings.TrimSpace(trimmedName[openIdx+1 : len(trimmedName)-1])
		if !strings.EqualFold(label, eff) {
			continue
		}
		candBaseName := strings.TrimSpace(trimmedName[:openIdx])
		if candBaseName == "" {
			continue
		}
		return candBaseID, candBaseName, eff, true
	}
	return "", "", "", false
}

func parseAgyModelsOutput(raw []byte) []superModelSpec {
	if len(raw) == 0 {
		return []superModelSpec{}
	}

	type familyRecord struct {
		spec superModelSpec
	}

	order := make([]string, 0, 16)
	records := make(map[string]*familyRecord, 16)

	lines := strings.Split(string(raw), "\n")
	for _, line := range lines {
		// Strip trailing CR from CRLF, then take the final CR-delimited segment
		// so terminal spinner overwrites do not pollute parsed lines.
		line = strings.TrimRight(line, "\r")
		if cr := strings.LastIndexByte(line, '\r'); cr >= 0 {
			line = line[cr+1:]
		}
		line = ansiEscapePattern.ReplaceAllString(line, "")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		sepIdx := strings.IndexAny(line, " \t")
		if sepIdx <= 0 {
			continue
		}
		modelID := line[:sepIdx]
		displayName := strings.TrimSpace(line[sepIdx+1:])
		if modelID == "" || displayName == "" {
			continue
		}
		lastByte := modelID[len(modelID)-1]
		if lastByte == ':' || lastByte == '.' || lastByte == ',' {
			continue
		}
		if agySkipFirstToken[strings.ToLower(modelID)] {
			continue
		}
		if !isValidSuperModel(modelID) {
			continue
		}

		if baseID, baseName, eff, ok := extractAgyEffortSuffix(modelID, displayName); ok {
			key := "family:" + baseID
			rec, exists := records[key]
			if !exists {
				rec = &familyRecord{
					spec: superModelSpec{
						ID:            baseID,
						Name:          baseName,
						Section:       "main",
						Source:        "cli",
						EffortMode:    "model_suffix",
						Efforts:       []string{},
						DefaultEffort: eff,
						Variants:      map[string]string{},
					},
				}
				records[key] = rec
				order = append(order, key)
			}
			if _, dup := rec.spec.Variants[eff]; !dup {
				rec.spec.Variants[eff] = modelID
			}
			continue
		}

		key := "exact:" + modelID
		if _, exists := records[key]; exists {
			continue
		}
		records[key] = &familyRecord{
			spec: superModelSpec{
				ID:         modelID,
				Name:       displayName,
				Section:    "main",
				Source:     "cli",
				EffortMode: "none",
				Efforts:    []string{},
			},
		}
		order = append(order, key)
	}

	out := make([]superModelSpec, 0, len(order))
	for _, key := range order {
		spec := records[key].spec
		if spec.EffortMode == "model_suffix" {
			effs := make([]string, 0, len(spec.Variants))
			for _, eff := range canonicalEffortOrder {
				if _, ok := spec.Variants[eff]; ok {
					effs = append(effs, eff)
				}
			}
			spec.Efforts = effs
			if spec.DefaultEffort == "" && len(effs) > 0 {
				spec.DefaultEffort = effs[0]
			}
		}
		out = append(out, spec)
	}
	return out
}

// --- Claude Code Local Read-Only Discovery (Layers A, B, C, D) ---

type claudePublishedFile struct {
	Document struct {
		Version  int `json:"version"`
		Surfaces struct {
			CC claudeCCSurface `json:"cc"`
		} `json:"surfaces"`
	} `json:"document"`
}

type claudeCCSurface struct {
	ModelSelectorConfig  []claudeSelectorConfig             `json:"model_selector_config"`
	ProviderAliasTargets map[string]claudeProviderAliasNode `json:"provider_alias_targets"`
}

type claudeProviderAliasNode struct {
	Default string `json:"default"`
}

type claudeSelectorConfig struct {
	ID     string             `json:"id"`
	Models []claudeCatalogRaw `json:"models"`
}

type claudeCatalogRaw struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	ShortName string `json:"short_name"`
	Section   string `json:"section"`
	Runtime   struct {
		Family        string   `json:"family"`
		EffortLevels  []string `json:"effort_levels"`
		DefaultEffort string   `json:"default_effort"`
	} `json:"runtime"`
	Thinking struct {
		EffortOptions []struct {
			ID string `json:"id"`
		} `json:"effort_options"`
	} `json:"thinking"`
}

type claudeAdditionalModelOption struct {
	Value       string `json:"value"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

func buildClaudeModelSpecs(rawModels []claudeCatalogRaw, aliasTargets map[string]string, source string) []superModelSpec {
	specs := make([]superModelSpec, 0, len(rawModels))
	seenID := make(map[string]bool, len(rawModels))

	for _, rm := range rawModels {
		id := strings.TrimSpace(rm.ID)
		if id == "" || !isValidSuperModel(id) || seenID[id] {
			continue
		}
		seenID[id] = true

		name := strings.TrimSpace(rm.Name)
		if name == "" {
			name = id
		}
		shortName := strings.TrimSpace(rm.ShortName)
		family := strings.ToLower(strings.TrimSpace(rm.Runtime.Family))
		section := strings.ToLower(strings.TrimSpace(rm.Section))
		if section != "overflow" {
			section = "main"
		}

		rawEfforts := rm.Runtime.EffortLevels
		if len(rawEfforts) == 0 && len(rm.Thinking.EffortOptions) > 0 {
			rawEfforts = make([]string, 0, len(rm.Thinking.EffortOptions))
			for _, opt := range rm.Thinking.EffortOptions {
				rawEfforts = append(rawEfforts, opt.ID)
			}
		}
		efforts := canonicalizeEfforts(rawEfforts)

		effortMode := "none"
		defaultEffort := ""
		if len(efforts) > 0 {
			effortMode = "flag"
			de := strings.ToLower(strings.TrimSpace(rm.Runtime.DefaultEffort))
			if stringSliceContains(efforts, de) {
				defaultEffort = de
			}
		}

		specs = append(specs, superModelSpec{
			ID:            id,
			Name:          name,
			ShortName:     shortName,
			Family:        family,
			Section:       section,
			Source:        source,
			EffortMode:    effortMode,
			Efforts:       efforts,
			DefaultEffort: defaultEffort,
		})
	}

	attachClaudeAliases(specs, aliasTargets)
	return partitionMainBeforeOverflow(specs)
}

func attachClaudeAliases(specs []superModelSpec, aliasTargets map[string]string) {
	if len(specs) == 0 {
		return
	}

	claimedAlias := make(map[string]bool)
	addAlias := func(idx int, rawAlias string) {
		alias := strings.ToLower(strings.TrimSpace(rawAlias))
		if alias == "" || strings.EqualFold(alias, specs[idx].ID) || claimedAlias[alias] {
			return
		}
		for _, existing := range specs[idx].Aliases {
			if strings.EqualFold(existing, alias) {
				claimedAlias[alias] = true
				return
			}
		}
		specs[idx].Aliases = append(specs[idx].Aliases, alias)
		claimedAlias[alias] = true
	}

	// 1. Explicit provider_alias_targets (sorted by alias name for determinism).
	if len(aliasTargets) > 0 {
		aliases := make([]string, 0, len(aliasTargets))
		for k := range aliasTargets {
			aliases = append(aliases, k)
		}
		sort.Strings(aliases)
		for _, alias := range aliases {
			target := strings.TrimSpace(aliasTargets[alias])
			if target == "" {
				continue
			}
			matchedIdx := -1
			for i := range specs {
				if specs[i].ID == target {
					matchedIdx = i
					break
				}
			}
			if matchedIdx < 0 {
				for i := range specs {
					if strings.EqualFold(specs[i].ID, target) {
						matchedIdx = i
						break
					}
				}
			}
			if matchedIdx >= 0 {
				addAlias(matchedIdx, alias)
			}
		}
	}

	// 2. Dynamic family alias for primary main-section model of each family
	// when not already mapped by provider_alias_targets.
	for i := range specs {
		if specs[i].Section != "main" {
			continue
		}
		if fam := strings.ToLower(strings.TrimSpace(specs[i].Family)); fam != "" && !claimedAlias[fam] {
			addAlias(i, fam)
		}
	}
}

func partitionMainBeforeOverflow(specs []superModelSpec) []superModelSpec {
	mainList := make([]superModelSpec, 0, len(specs))
	overflowList := make([]superModelSpec, 0)
	for _, m := range specs {
		if m.Section == "overflow" {
			overflowList = append(overflowList, m)
		} else {
			m.Section = "main"
			mainList = append(mainList, m)
		}
	}
	return append(mainList, overflowList...)
}

type claudePublishedFileCacheEntry struct {
	key     fileStatCacheKey
	version int
	models  []superModelSpec
	valid   bool
}

var (
	claudePublishedCacheMu sync.RWMutex
	claudePublishedCache   = make(map[string]claudePublishedFileCacheEntry)
)

func cloneModelSpecSlice(src []superModelSpec) []superModelSpec {
	out := make([]superModelSpec, len(src))
	for i, m := range src {
		out[i] = cloneModelSpec(m)
	}
	return out
}

func loadClaudePublishedFile(fullPath string) (claudePublishedFileCacheEntry, bool) {
	f, err := os.Open(fullPath)
	if err != nil {
		return claudePublishedFileCacheEntry{}, false
	}
	defer f.Close()

	fdInfo, err := f.Stat()
	if err != nil || fdInfo.IsDir() || fdInfo.Size() <= 0 || fdInfo.Size() > claudePublishedMaxSize {
		return claudePublishedFileCacheEntry{}, false
	}
	fdKey := statFileCacheKey(fdInfo)

	raw, readErr := io.ReadAll(io.LimitReader(f, claudePublishedMaxSize+1))
	if readErr != nil || len(raw) == 0 || int64(len(raw)) > claudePublishedMaxSize {
		return claudePublishedFileCacheEntry{}, false
	}

	entry := claudePublishedFileCacheEntry{key: fdKey}
	var parsed claudePublishedFile
	if unmarshalErr := json.Unmarshal(raw, &parsed); unmarshalErr == nil {
		var rawModels []claudeCatalogRaw
		// Prefer explicit "cc" selector config first, then any remaining entries.
		for _, cfgItem := range parsed.Document.Surfaces.CC.ModelSelectorConfig {
			if cfgItem.ID == "cc" {
				rawModels = append(rawModels, cfgItem.Models...)
			}
		}
		for _, cfgItem := range parsed.Document.Surfaces.CC.ModelSelectorConfig {
			if cfgItem.ID != "cc" {
				rawModels = append(rawModels, cfgItem.Models...)
			}
		}

		aliasTargets := make(map[string]string, len(parsed.Document.Surfaces.CC.ProviderAliasTargets))
		for alias, node := range parsed.Document.Surfaces.CC.ProviderAliasTargets {
			if def := strings.TrimSpace(node.Default); def != "" {
				aliasTargets[strings.ToLower(strings.TrimSpace(alias))] = def
			}
		}

		models := buildClaudeModelSpecs(rawModels, aliasTargets, "cache")
		if len(models) > 0 {
			entry.version = parsed.Document.Version
			entry.models = models
			entry.valid = true
		}
	}

	claudePublishedCacheMu.Lock()
	if len(claudePublishedCache) >= claudeFileStatCacheMaxEntries {
		claudePublishedCache = make(map[string]claudePublishedFileCacheEntry, claudeFileStatCacheMaxEntries)
	}
	claudePublishedCache[fullPath] = entry
	claudePublishedCacheMu.Unlock()

	return entry, true
}

func discoverClaudePublishedCatalog(claudeHome string, now time.Time) (superKindCatalog, bool) {
	if strings.TrimSpace(claudeHome) == "" {
		return superKindCatalog{}, false
	}
	catDir := filepath.Join(claudeHome, "cache", "model-catalog")
	entries, err := os.ReadDir(catDir)
	if err != nil {
		return superKindCatalog{}, false
	}

	type candidate struct {
		version int
		modTime time.Time
		name    string
		models  []superModelSpec
	}

	var best *candidate
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "published-") || !strings.HasSuffix(name, ".json") || name == "published-floor.json" {
			continue
		}
		fullPath := filepath.Clean(filepath.Join(catDir, name))
		info, statErr := os.Stat(fullPath)
		if statErr != nil || info.IsDir() || info.Size() <= 0 || info.Size() > claudePublishedMaxSize {
			continue
		}
		statKey := statFileCacheKey(info)

		claudePublishedCacheMu.RLock()
		cached, hit := claudePublishedCache[fullPath]
		claudePublishedCacheMu.RUnlock()

		var parsedEntry claudePublishedFileCacheEntry
		if hit && cached.key == statKey {
			parsedEntry = cached
		} else {
			loaded, ok := loadClaudePublishedFile(fullPath)
			if !ok {
				continue
			}
			parsedEntry = loaded
		}
		if !parsedEntry.valid || len(parsedEntry.models) == 0 {
			continue
		}

		cand := &candidate{
			version: parsedEntry.version,
			modTime: info.ModTime(),
			name:    name,
			models:  parsedEntry.models,
		}
		if best == nil ||
			cand.version > best.version ||
			(cand.version == best.version && cand.modTime.After(best.modTime)) ||
			(cand.version == best.version && cand.modTime.Equal(best.modTime) && cand.name > best.name) {
			best = cand
		}
	}

	if best == nil {
		return superKindCatalog{}, false
	}
	return superKindCatalog{
		Source:         "cache",
		CatalogVersion: best.version,
		DiscoveredAt:   now.UTC().Format(time.RFC3339),
		Models:         cloneModelSpecSlice(best.models),
	}, true
}

func resolveClaudeBinaryRealPath(cfg Config) (string, os.FileInfo, bool) {
	var target string
	if override := strings.TrimSpace(cfg.ClaudeBinaryPath); override != "" {
		target = override
	} else {
		cand := resolveExecutablePath(resolveClaudeBin(cfg), discoveryExtraBinDirs())
		if !strings.ContainsRune(cand, filepath.Separator) && !strings.Contains(cand, "/") {
			return "", nil, false
		}
		target = cand
	}

	realPath := target
	if resolved, err := filepath.EvalSymlinks(target); err == nil && resolved != "" {
		realPath = resolved
	}
	info, err := os.Stat(realPath)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return "", nil, false
	}
	return realPath, info, true
}

func (c *modelDiscoveryCache) storeBinaryCache(key claudeBinaryCacheKey, cat superKindCatalog, found bool) {
	c.mu.Lock()
	if c.binaryCache == nil {
		c.binaryCache = make(map[claudeBinaryCacheKey]claudeBinaryScanResult, claudeBinaryCacheMaxEntries)
	}
	if _, exists := c.binaryCache[key]; !exists {
		for len(c.binaryCache) >= claudeBinaryCacheMaxEntries {
			var oldestKey claudeBinaryCacheKey
			var oldestSeq uint64
			first := true
			for k, v := range c.binaryCache {
				if first || v.seq < oldestSeq {
					oldestKey = k
					oldestSeq = v.seq
					first = false
				}
			}
			delete(c.binaryCache, oldestKey)
		}
	}
	c.binaryCacheSeq++
	c.binaryCache[key] = claudeBinaryScanResult{
		catalog: cloneKindCatalog(cat),
		found:   found,
		seq:     c.binaryCacheSeq,
	}
	c.mu.Unlock()
}

func (c *modelDiscoveryCache) discoverClaudeBinaryCatalog(cfg Config, now time.Time) (superKindCatalog, bool) {
	return c.discoverClaudeBinaryCatalogContext(context.Background(), cfg, now)
}

func (c *modelDiscoveryCache) discoverClaudeBinaryCatalogContext(ctx context.Context, cfg Config, now time.Time) (superKindCatalog, bool) {
	realPath, info, ok := resolveClaudeBinaryRealPath(cfg)
	if !ok {
		return superKindCatalog{}, false
	}
	return c.discoverClaudeBinaryCatalogResolved(ctx, realPath, info, now)
}

func (c *modelDiscoveryCache) discoverClaudeBinaryCatalogResolved(ctx context.Context, realPath string, info os.FileInfo, now time.Time) (superKindCatalog, bool) {
	key := claudeBinaryCacheKey{
		realPath:  realPath,
		modNano:   info.ModTime().UnixNano(),
		ctimeNano: fileCtimeNano(info),
		size:      info.Size(),
		ino:       fileIno(info),
	}

	c.mu.RLock()
	cached, hit := c.binaryCache[key]
	c.mu.RUnlock()
	if hit {
		if !cached.found {
			return superKindCatalog{}, false
		}
		out := cloneKindCatalog(cached.catalog)
		out.DiscoveredAt = now.UTC().Format(time.RFC3339)
		return out, true
	}

	cat, found := scanClaudeBinaryEmbeddedCatalog(ctx, realPath)
	if ctx != nil && ctx.Err() != nil {
		return superKindCatalog{}, false
	}
	c.storeBinaryCache(key, cat, found)

	if !found {
		return superKindCatalog{}, false
	}
	cat.DiscoveredAt = now.UTC().Format(time.RFC3339)
	return cat, true
}

// scanClaudeBinaryEmbeddedCatalog streams a Claude binary/script file in 2 MiB
// chunks with a 128 KiB sliding overlap to extract the embedded `cc` model
// selector catalog without loading the full binary into memory.
func scanClaudeBinaryEmbeddedCatalog(ctx context.Context, path string) (superKindCatalog, bool) {
	if ctx != nil && ctx.Err() != nil {
		return superKindCatalog{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return superKindCatalog{}, false
	}
	defer f.Close()

	buf := make([]byte, claudeScanOverlap+claudeScanChunkSize)
	marker := []byte("model_selector_config")

	var (
		bestCat      superKindCatalog
		bestAliasCnt int
		foundAny     bool
		validLen     int
	)

	for {
		if ctx != nil && ctx.Err() != nil {
			return superKindCatalog{}, false
		}
		overlapLen := 0
		if validLen > 0 {
			overlapLen = validLen
			if overlapLen > claudeScanOverlap {
				overlapLen = claudeScanOverlap
			}
			copy(buf[:overlapLen], buf[validLen-overlapLen:validLen])
		}

		n, readErr := io.ReadFull(f, buf[overlapLen:overlapLen+claudeScanChunkSize])
		if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
			break
		}
		if n == 0 {
			break
		}
		validLen = overlapLen + n
		window := buf[:validLen]

		searchFrom := 0
		for searchFrom < len(window) {
			if ctx != nil && ctx.Err() != nil {
				return superKindCatalog{}, false
			}
			rel := bytes.Index(window[searchFrom:], marker)
			if rel < 0 {
				break
			}
			pos := searchFrom + rel
			searchFrom = pos + len(marker)

			cat, aliasCnt, ok := tryParseEmbeddedCCCatalog(window, pos)
			if !ok || len(cat.Models) == 0 {
				continue
			}
			if !foundAny ||
				cat.CatalogVersion > bestCat.CatalogVersion ||
				(cat.CatalogVersion == bestCat.CatalogVersion && aliasCnt > bestAliasCnt) ||
				(cat.CatalogVersion == bestCat.CatalogVersion && aliasCnt == bestAliasCnt && len(cat.Models) > len(bestCat.Models)) {
				bestCat = cat
				bestAliasCnt = aliasCnt
				foundAny = true
			}
		}

		if foundAny && bestAliasCnt > 0 {
			break
		}
		if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
			break
		}
	}

	if ctx != nil && ctx.Err() != nil {
		return superKindCatalog{}, false
	}
	if !foundAny {
		return superKindCatalog{}, false
	}
	return bestCat, true
}

func tryParseEmbeddedCCCatalog(window []byte, markerPos int) (superKindCatalog, int, bool) {
	// Skip past `model_selector_config` (and optional closing quote), whitespace, `:`, `[`
	i := markerPos + len("model_selector_config")
	if i < len(window) && (window[i] == '"' || window[i] == '\'') {
		i++
	}
	i = skipJSWhitespace(window, i)
	if i >= len(window) || window[i] != ':' {
		return superKindCatalog{}, 0, false
	}
	i = skipJSWhitespace(window, i+1)
	if i >= len(window) || window[i] != '[' {
		return superKindCatalog{}, 0, false
	}
	i = skipJSWhitespace(window, i+1)
	// Inside model_selector_config:[ ... ], inspect top-level objects until id == "cc" is found.
	modelsArrStart := -1
	for elemPos := i; elemPos < len(window); {
		elemPos = skipJSWhitespace(window, elemPos)
		if elemPos >= len(window) || window[elemPos] == ']' {
			break
		}
		if window[elemPos] == ',' {
			elemPos++
			continue
		}
		if window[elemPos] != '{' {
			break
		}
		if mStart, ok := findCCModelsArrayStart(window, elemPos); ok {
			modelsArrStart = mStart
			break
		}
		elemEnd, ok := findBalancedJSBracket(window, elemPos, '{', '}')
		if !ok {
			break
		}
		elemPos = elemEnd
	}
	if modelsArrStart < 0 {
		return superKindCatalog{}, 0, false
	}

	modelsArrEnd, ok := findBalancedJSBracket(window, modelsArrStart, '[', ']')
	if !ok {
		return superKindCatalog{}, 0, false
	}

	// Look back up to 2048 bytes before markerPos for standalone version:<digits>.
	lbStart := markerPos - claudeVersionLookback
	if lbStart < 0 {
		lbStart = 0
	}
	version := extractLastVersionNumber(window[lbStart:markerPos])

	// Parse model objects inside models:[...].
	rawModels := parseEmbeddedJSModelsArray(window[modelsArrStart+1 : modelsArrEnd-1])
	if len(rawModels) == 0 {
		return superKindCatalog{}, 0, false
	}

	// Look ahead up to 16 KiB after models:[...] for provider_alias_targets:{...}.
	laEnd := modelsArrEnd + claudeAliasLookahead
	if laEnd > len(window) {
		laEnd = len(window)
	}
	aliasTargets := extractEmbeddedAliasTargets(window[modelsArrEnd:laEnd])

	specs := buildClaudeModelSpecs(rawModels, aliasTargets, "cli")
	if len(specs) == 0 {
		return superKindCatalog{}, 0, false
	}
	return superKindCatalog{
		Source:         "cli",
		CatalogVersion: version,
		Models:         specs,
	}, len(aliasTargets), true
}

func extractLastVersionNumber(lookback []byte) int {
	matches := versionFieldRe.FindAllSubmatch(lookback, -1)
	if len(matches) == 0 {
		return 0
	}
	v, err := strconv.Atoi(string(matches[len(matches)-1][1]))
	if err != nil || v < 0 {
		return 0
	}
	return v
}

// findCCModelsArrayStart expects window[objStart] == '{' for an entry inside
// model_selector_config:[...]. It scans top-level keys of that object (bounded)
// to verify id == "cc" and locate the '[' of its `models` array.
func findCCModelsArrayStart(window []byte, objStart int) (int, bool) {
	if objStart >= len(window) || window[objStart] != '{' {
		return -1, false
	}
	i := objStart + 1
	isCC := false
	modelsStart := -1
	scanLimit := objStart + 65536
	if scanLimit > len(window) {
		scanLimit = len(window)
	}

	for i < scanLimit {
		i = skipJSWhitespace(window, i)
		if i >= scanLimit {
			break
		}
		if window[i] == '}' {
			break
		}
		if window[i] == ',' {
			i++
			continue
		}
		key, nextIdx, ok := readJSKey(window, i)
		if !ok {
			return -1, false
		}
		i = skipJSWhitespace(window, nextIdx)
		if i >= len(window) || window[i] != ':' {
			return -1, false
		}
		i = skipJSWhitespace(window, i+1)
		if i >= len(window) {
			return -1, false
		}

		switch key {
		case "id":
			val, endIdx, ok := readJSString(window, i)
			if !ok {
				return -1, false
			}
			if val != "cc" {
				return -1, false
			}
			isCC = true
			i = endIdx
		case "models":
			if window[i] != '[' {
				return -1, false
			}
			modelsStart = i
			if isCC {
				return modelsStart, true
			}
			arrEnd, ok := findBalancedJSBracket(window, i, '[', ']')
			if !ok {
				return -1, false
			}
			i = arrEnd
		default:
			endIdx, ok := skipJSValue(window, i)
			if !ok {
				return -1, false
			}
			i = endIdx
		}
	}
	if isCC && modelsStart >= 0 {
		return modelsStart, true
	}
	return -1, false
}

func extractEmbeddedAliasTargets(lookahead []byte) map[string]string {
	marker := []byte("provider_alias_targets")
	pos := 0
	for pos < len(lookahead) {
		rel := bytes.Index(lookahead[pos:], marker)
		if rel < 0 {
			return nil
		}
		i := pos + rel + len(marker)
		pos = i
		if i < len(lookahead) && (lookahead[i] == '"' || lookahead[i] == '\'') {
			i++
		}
		i = skipJSWhitespace(lookahead, i)
		if i >= len(lookahead) || lookahead[i] != ':' {
			continue
		}
		i = skipJSWhitespace(lookahead, i+1)
		if i >= len(lookahead) || lookahead[i] != '{' {
			continue
		}
		endIdx, ok := findBalancedJSBracket(lookahead, i, '{', '}')
		if !ok {
			continue
		}
		obj, ok := parseJSObject(lookahead[i:endIdx])
		if !ok {
			continue
		}
		out := make(map[string]string, len(obj))
		for alias, rawVal := range obj {
			child, ok := rawVal.(map[string]any)
			if !ok {
				continue
			}
			if def, ok := child["default"].(string); ok {
				if trimmed := strings.TrimSpace(def); trimmed != "" {
					out[strings.ToLower(strings.TrimSpace(alias))] = trimmed
				}
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

func parseEmbeddedJSModelsArray(inner []byte) []claudeCatalogRaw {
	var models []claudeCatalogRaw
	i := 0
	for i < len(inner) {
		i = skipJSWhitespace(inner, i)
		if i >= len(inner) {
			break
		}
		if inner[i] == ',' {
			i++
			continue
		}
		if inner[i] != '{' {
			nextIdx, ok := skipJSValue(inner, i)
			if !ok {
				break
			}
			i = nextIdx
			continue
		}
		endIdx, ok := findBalancedJSBracket(inner, i, '{', '}')
		if !ok {
			break
		}
		if obj, parsed := parseJSObject(inner[i:endIdx]); parsed {
			if rm, valid := jsObjectToClaudeCatalogRaw(obj); valid {
				models = append(models, rm)
			}
		}
		i = endIdx
	}
	return models
}

func jsObjectToClaudeCatalogRaw(obj map[string]any) (claudeCatalogRaw, bool) {
	var rm claudeCatalogRaw
	id, _ := obj["id"].(string)
	rm.ID = strings.TrimSpace(id)
	if rm.ID == "" {
		return rm, false
	}
	if name, ok := obj["name"].(string); ok {
		rm.Name = name
	}
	if sn, ok := obj["short_name"].(string); ok {
		rm.ShortName = sn
	}
	if sec, ok := obj["section"].(string); ok {
		rm.Section = sec
	}
	if rt, ok := obj["runtime"].(map[string]any); ok {
		if fam, ok := rt["family"].(string); ok {
			rm.Runtime.Family = fam
		}
		if de, ok := rt["default_effort"].(string); ok {
			rm.Runtime.DefaultEffort = de
		}
		if el, ok := rt["effort_levels"].([]any); ok {
			for _, item := range el {
				if s, ok := item.(string); ok {
					rm.Runtime.EffortLevels = append(rm.Runtime.EffortLevels, s)
				}
			}
		}
	}
	if th, ok := obj["thinking"].(map[string]any); ok {
		if eo, ok := th["effort_options"].([]any); ok {
			for _, item := range eo {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if eid, ok := m["id"].(string); ok && eid != "" {
					rm.Thinking.EffortOptions = append(rm.Thinking.EffortOptions, struct {
						ID string `json:"id"`
					}{ID: eid})
				}
			}
		}
	}
	return rm, true
}

// --- Lightweight JS Object Literal Parser (handles minified JS and JSON) ---

func skipJSWhitespace(b []byte, i int) int {
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

func isJSIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c == '$'
}

func isJSIdentPart(c byte) bool {
	return isJSIdentStart(c) || (c >= '0' && c <= '9')
}

func findBalancedJSBracket(b []byte, start int, openCh, closeCh byte) (int, bool) {
	if start < 0 || start >= len(b) || b[start] != openCh {
		return -1, false
	}
	depth := 0
	var quote byte
	escaped := false
	for i := start; i < len(b); i++ {
		c := b[i]
		if quote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'', '`':
			quote = c
		case openCh:
			depth++
		case closeCh:
			depth--
			if depth == 0 {
				return i + 1, true
			}
		}
	}
	return -1, false
}

func readJSString(b []byte, start int) (string, int, bool) {
	if start >= len(b) || (b[start] != '"' && b[start] != '\'') {
		return "", start, false
	}
	quote := b[start]
	var sb strings.Builder
	for i := start + 1; i < len(b); i++ {
		c := b[i]
		if c == '\\' {
			i++
			if i >= len(b) {
				return "", start, false
			}
			switch b[i] {
			case '"', '\'', '\\', '/':
				sb.WriteByte(b[i])
			case 'n':
				sb.WriteByte('\n')
			case 'r':
				sb.WriteByte('\r')
			case 't':
				sb.WriteByte('\t')
			case 'b':
				sb.WriteByte('\b')
			case 'f':
				sb.WriteByte('\f')
			case 'u':
				if i+4 < len(b) {
					if v, err := strconv.ParseUint(string(b[i+1:i+5]), 16, 32); err == nil {
						sb.WriteRune(rune(v))
						i += 4
						continue
					}
				}
				sb.WriteByte('u')
			case 'x':
				if i+2 < len(b) {
					if v, err := strconv.ParseUint(string(b[i+1:i+3]), 16, 32); err == nil {
						sb.WriteRune(rune(v))
						i += 2
						continue
					}
				}
				sb.WriteByte('x')
			default:
				sb.WriteByte(b[i])
			}
			continue
		}
		if c == quote {
			return sb.String(), i + 1, true
		}
		sb.WriteByte(c)
	}
	return "", start, false
}

func readJSKey(b []byte, start int) (string, int, bool) {
	i := skipJSWhitespace(b, start)
	if i >= len(b) {
		return "", i, false
	}
	if b[i] == '"' || b[i] == '\'' {
		return readJSString(b, i)
	}
	if isJSIdentStart(b[i]) {
		j := i + 1
		for j < len(b) && isJSIdentPart(b[j]) {
			j++
		}
		return string(b[i:j]), j, true
	}
	if b[i] >= '0' && b[i] <= '9' {
		j := i + 1
		for j < len(b) && ((b[j] >= '0' && b[j] <= '9') || b[j] == '.') {
			j++
		}
		return string(b[i:j]), j, true
	}
	return "", i, false
}

func skipJSValue(b []byte, start int) (int, bool) {
	i := skipJSWhitespace(b, start)
	if i >= len(b) {
		return i, false
	}
	switch b[i] {
	case '{':
		return findBalancedJSBracket(b, i, '{', '}')
	case '[':
		return findBalancedJSBracket(b, i, '[', ']')
	case '"', '\'':
		_, endIdx, ok := readJSString(b, i)
		return endIdx, ok
	case '`':
		// Template literal scan
		escaped := false
		for j := i + 1; j < len(b); j++ {
			if escaped {
				escaped = false
				continue
			}
			if b[j] == '\\' {
				escaped = true
				continue
			}
			if b[j] == '`' {
				return j + 1, true
			}
		}
		return i, false
	default:
		// Primitive or arbitrary JS expression until top-level `,`, `}`, or `]`.
		parenDepth := 0
		bracketDepth := 0
		braceDepth := 0
		var quote byte
		escaped := false
		j := i
		for j < len(b) {
			c := b[j]
			if quote != 0 {
				if escaped {
					escaped = false
				} else if c == '\\' {
					escaped = true
				} else if c == quote {
					quote = 0
				}
				j++
				continue
			}
			switch c {
			case '"', '\'', '`':
				quote = c
			case '(':
				parenDepth++
			case ')':
				if parenDepth > 0 {
					parenDepth--
				}
			case '[':
				bracketDepth++
			case ']':
				if parenDepth == 0 && bracketDepth == 0 && braceDepth == 0 {
					return j, j > i
				}
				if bracketDepth > 0 {
					bracketDepth--
				}
			case '{':
				braceDepth++
			case '}':
				if parenDepth == 0 && bracketDepth == 0 && braceDepth == 0 {
					return j, j > i
				}
				if braceDepth > 0 {
					braceDepth--
				}
			case ',':
				if parenDepth == 0 && bracketDepth == 0 && braceDepth == 0 {
					return j, j > i
				}
			}
			j++
		}
		return j, j > i
	}
}

func parseJSObject(b []byte) (map[string]any, bool) {
	val, _, ok := parseJSObjectAt(b, 0, 0)
	return val, ok
}

func parseJSObjectAt(b []byte, start int, depth int) (map[string]any, int, bool) {
	if depth > 16 {
		endIdx, ok := findBalancedJSBracket(b, start, '{', '}')
		return nil, endIdx, ok
	}
	i := skipJSWhitespace(b, start)
	if i >= len(b) || b[i] != '{' {
		return nil, start, false
	}
	i++
	out := make(map[string]any)
	for i < len(b) {
		i = skipJSWhitespace(b, i)
		if i >= len(b) {
			return nil, start, false
		}
		if b[i] == '}' {
			return out, i + 1, true
		}
		if b[i] == ',' {
			i++
			continue
		}
		key, nextIdx, ok := readJSKey(b, i)
		if !ok {
			return nil, start, false
		}
		i = skipJSWhitespace(b, nextIdx)
		if i >= len(b) || b[i] != ':' {
			return nil, start, false
		}
		val, valEnd, ok := parseJSValueAt(b, i+1, depth+1)
		if !ok {
			return nil, start, false
		}
		out[key] = val
		i = valEnd
	}
	return nil, start, false
}

func parseJSArrayAt(b []byte, start int, depth int) ([]any, int, bool) {
	if depth > 16 {
		endIdx, ok := findBalancedJSBracket(b, start, '[', ']')
		return nil, endIdx, ok
	}
	i := skipJSWhitespace(b, start)
	if i >= len(b) || b[i] != '[' {
		return nil, start, false
	}
	i++
	out := make([]any, 0)
	for i < len(b) {
		i = skipJSWhitespace(b, i)
		if i >= len(b) {
			return nil, start, false
		}
		if b[i] == ']' {
			return out, i + 1, true
		}
		if b[i] == ',' {
			i++
			continue
		}
		val, valEnd, ok := parseJSValueAt(b, i, depth+1)
		if !ok {
			return nil, start, false
		}
		out = append(out, val)
		i = valEnd
	}
	return nil, start, false
}

func parseJSValueAt(b []byte, start int, depth int) (any, int, bool) {
	i := skipJSWhitespace(b, start)
	if i >= len(b) {
		return nil, start, false
	}
	switch b[i] {
	case '{':
		return parseJSObjectAt(b, i, depth)
	case '[':
		return parseJSArrayAt(b, i, depth)
	case '"', '\'':
		return readJSString(b, i)
	default:
		endIdx, ok := skipJSValue(b, i)
		if !ok {
			return nil, start, false
		}
		tok := strings.TrimSpace(string(b[i:endIdx]))
		switch tok {
		case "true", "!0":
			return true, endIdx, true
		case "false", "!1":
			return false, endIdx, true
		case "null", "undefined", "void 0":
			return nil, endIdx, true
		default:
			if n, err := strconv.ParseInt(tok, 10, 64); err == nil {
				return n, endIdx, true
			}
			return tok, endIdx, true
		}
	}
}

// --- Layer C: Streaming Read of ~/.claude.json additionalModelOptionsCache ---

func skipJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok || (delim != '{' && delim != '[') {
		return nil
	}
	depth := 1
	for depth > 0 {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		if d, isDelim := t.(json.Delim); isDelim {
			switch d {
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
		}
	}
	return nil
}

type claudeAdditionalOptsCacheEntry struct {
	key  fileStatCacheKey
	opts []claudeAdditionalModelOption
}

var (
	claudeAdditionalOptsCacheMu sync.RWMutex
	claudeAdditionalOptsCache   = make(map[string]claudeAdditionalOptsCacheEntry)
)

func cloneAdditionalModelOptions(src []claudeAdditionalModelOption) []claudeAdditionalModelOption {
	if len(src) == 0 {
		return nil
	}
	out := make([]claudeAdditionalModelOption, len(src))
	copy(out, src)
	return out
}

// readClaudeAdditionalModelOptions streams ~/.claude.json and decodes ONLY the
// top-level `additionalModelOptionsCache` array without retaining any other
// keys (credentials, OAuth tokens, org IDs, or user metadata).
func readClaudeAdditionalModelOptions(path string) []claudeAdditionalModelOption {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	clean := filepath.Clean(path)
	info, err := os.Stat(clean)
	if err != nil {
		if os.IsNotExist(err) {
			claudeAdditionalOptsCacheMu.Lock()
			delete(claudeAdditionalOptsCache, clean)
			claudeAdditionalOptsCacheMu.Unlock()
		}
		return nil
	}
	if info.IsDir() || info.Size() == 0 {
		return nil
	}
	statKey := statFileCacheKey(info)

	claudeAdditionalOptsCacheMu.RLock()
	if cached, ok := claudeAdditionalOptsCache[clean]; ok && cached.key == statKey {
		claudeAdditionalOptsCacheMu.RUnlock()
		return cloneAdditionalModelOptions(cached.opts)
	}
	claudeAdditionalOptsCacheMu.RUnlock()

	f, err := os.Open(clean)
	if err != nil {
		return nil
	}
	defer f.Close()

	fdInfo, err := f.Stat()
	if err != nil || fdInfo.IsDir() {
		return nil
	}
	fdKey := statFileCacheKey(fdInfo)

	var opts []claudeAdditionalModelOption
	dec := json.NewDecoder(io.LimitReader(f, claudeConfigMaxSize))
	tok, err := dec.Token()
	if err == nil {
		if d, ok := tok.(json.Delim); ok && d == '{' {
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					break
				}
				key, ok := keyTok.(string)
				if !ok {
					break
				}
				if key == "additionalModelOptionsCache" {
					var decoded []claudeAdditionalModelOption
					if err := dec.Decode(&decoded); err == nil {
						opts = decoded
					}
					break
				}
				if err := skipJSONValue(dec); err != nil {
					break
				}
			}
		}
	}

	claudeAdditionalOptsCacheMu.Lock()
	if len(claudeAdditionalOptsCache) >= claudeFileStatCacheMaxEntries {
		claudeAdditionalOptsCache = make(map[string]claudeAdditionalOptsCacheEntry, claudeFileStatCacheMaxEntries)
	}
	claudeAdditionalOptsCache[clean] = claudeAdditionalOptsCacheEntry{
		key:  fdKey,
		opts: cloneAdditionalModelOptions(opts),
	}
	claudeAdditionalOptsCacheMu.Unlock()

	return cloneAdditionalModelOptions(opts)
}

func inferAdditionalOptionName(opt claudeAdditionalModelOption, fallbackID string) string {
	desc := strings.TrimSpace(opt.Description)
	if desc != "" {
		if prefix, _, ok := strings.Cut(desc, " · "); ok {
			if trimmed := strings.TrimSpace(prefix); trimmed != "" {
				return trimmed
			}
		}
	}
	if label := strings.TrimSpace(opt.Label); label != "" {
		return label
	}
	return fallbackID
}

func matchesFamilyToken(haystack, family string) bool {
	if family == "" || haystack == "" {
		return false
	}
	lowerHay := strings.ToLower(haystack)
	lowerFam := strings.ToLower(family)
	idx := 0
	for {
		pos := strings.Index(lowerHay[idx:], lowerFam)
		if pos < 0 {
			return false
		}
		abs := idx + pos
		end := abs + len(lowerFam)
		leftOK := abs == 0 || !isASCIIAlphaNum(lowerHay[abs-1])
		rightOK := end == len(lowerHay) || !isASCIIAlphaNum(lowerHay[end])
		if leftOK && rightOK {
			return true
		}
		idx = abs + 1
	}
}

func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func mergeClaudeAdditionalOptions(base []superModelSpec, opts []claudeAdditionalModelOption) []superModelSpec {
	if len(opts) == 0 {
		return base
	}
	out := make([]superModelSpec, len(base))
	for i, m := range base {
		out[i] = cloneModelSpec(m)
	}

	hasModel := func(candidate string) bool {
		candBase := stripBracketSuffix(candidate)
		for _, m := range out {
			if strings.EqualFold(m.ID, candidate) || strings.EqualFold(m.ID, candBase) {
				return true
			}
			if mBase := stripBracketSuffix(m.ID); strings.EqualFold(mBase, candidate) || strings.EqualFold(mBase, candBase) {
				return true
			}
			for _, a := range m.Aliases {
				if strings.EqualFold(a, candidate) || strings.EqualFold(a, candBase) {
					return true
				}
			}
		}
		return false
	}

	findFamilyTemplate := func(baseID, name string) (superModelSpec, bool) {
		// Prefer main-section models and longest matching family token.
		var best superModelSpec
		bestLen := 0
		for _, sectionWanted := range []string{"main", "overflow"} {
			for _, m := range out {
				if m.Section != sectionWanted || m.Family == "" {
					continue
				}
				if matchesFamilyToken(baseID, m.Family) || matchesFamilyToken(name, m.Family) {
					if len(m.Family) > bestLen {
						best = m
						bestLen = len(m.Family)
					}
				}
			}
			if bestLen > 0 {
				return best, true
			}
		}
		return superModelSpec{}, false
	}

	added := make([]superModelSpec, 0, len(opts))
	for _, opt := range opts {
		val := strings.TrimSpace(opt.Value)
		if val == "" || !isValidSuperModel(val) {
			continue
		}
		baseID := stripBracketSuffix(val)
		if hasModel(val) || hasModel(baseID) {
			continue
		}

		name := inferAdditionalOptionName(opt, val)
		spec := superModelSpec{
			ID:         val,
			Name:       name,
			Section:    "main",
			Source:     "cache",
			EffortMode: "flag",
			Efforts:    append([]string(nil), canonicalEffortOrder...),
		}
		if tmpl, ok := findFamilyTemplate(baseID, name); ok {
			spec.Family = tmpl.Family
			spec.EffortMode = tmpl.EffortMode
			spec.Efforts = make([]string, len(tmpl.Efforts))
			copy(spec.Efforts, tmpl.Efforts)
			spec.DefaultEffort = tmpl.DefaultEffort
		}
		added = append(added, spec)
		out = append(out, spec)
	}
	if len(added) == 0 {
		return base
	}
	return partitionMainBeforeOverflow(out)
}

// --- Layer D: Fallback (`claude --help`) ---

func parseClaudeHelpEfforts(raw []byte) []string {
	if len(raw) == 0 {
		return nil
	}
	lines := strings.Split(string(raw), "\n")
	for i, line := range lines {
		if !strings.Contains(line, "--effort") {
			continue
		}
		var block strings.Builder
		block.WriteString(line)
		for j := i + 1; j < len(lines) && j <= i+4; j++ {
			next := lines[j]
			trimmed := strings.TrimSpace(next)
			if trimmed == "" || strings.HasPrefix(trimmed, "-") {
				break
			}
			block.WriteByte(' ')
			block.WriteString(trimmed)
		}
		text := block.String()
		// Prefer parenthesized choices like "(low, medium, high, xhigh, max)".
		if openIdx := strings.IndexByte(text, '('); openIdx >= 0 {
			if closeIdx := strings.IndexByte(text[openIdx+1:], ')'); closeIdx >= 0 {
				inner := text[openIdx+1 : openIdx+1+closeIdx]
				words := helpEffortWordRe.FindAllString(inner, -1)
				if effs := canonicalizeEfforts(words); len(effs) > 0 {
					return effs
				}
			}
		}
		// Fallback: scan words after "--effort".
		if idx := strings.Index(text, "--effort"); idx >= 0 {
			words := helpEffortWordRe.FindAllString(text[idx+len("--effort"):], -1)
			if effs := canonicalizeEfforts(words); len(effs) > 0 {
				return effs
			}
		}
	}
	return nil
}

func discoverClaudeHelpFallback(ctx context.Context, cfg Config, now time.Time) (superKindCatalog, bool) {
	cmdCtx, cancel := context.WithTimeout(ctx, cliDiscoveryTimeout)
	defer cancel()

	var (
		out []byte
		err error
	)
	if cfg.ClaudeHelpExec != nil {
		out, err = cfg.ClaudeHelpExec(cmdCtx)
	} else {
		binPath := resolveExecutablePath(resolveClaudeBin(cfg), discoveryExtraBinDirs())
		cmd := exec.CommandContext(cmdCtx, binPath, "--help")
		cmd.Env = resolveCLIDiscoveryEnv(os.Environ())
		out, err = cmd.Output()
	}
	if err != nil {
		return superKindCatalog{}, false
	}

	efforts := parseClaudeHelpEfforts(out)
	if len(efforts) == 0 {
		efforts = append([]string(nil), canonicalEffortOrder...)
	}

	defaults := superDefaultModels["claude"]
	models := make([]superModelSpec, 0, len(defaults))
	for _, id := range defaults {
		models = append(models, superModelSpec{
			ID:         id,
			Name:       titleCaseASCII(id),
			Section:    "main",
			Source:     "fallback",
			EffortMode: "flag",
			Efforts:    append([]string(nil), efforts...),
		})
	}
	return superKindCatalog{
		Source:       "fallback",
		DiscoveredAt: now.UTC().Format(time.RFC3339),
		Models:       models,
	}, true
}

func titleCaseASCII(s string) string {
	if s == "" {
		return ""
	}
	b := []byte(s)
	if b[0] >= 'a' && b[0] <= 'z' {
		b[0] = b[0] - 'a' + 'A'
	}
	return string(b)
}

func (c *modelDiscoveryCache) discoverClaudeCatalog(ctx context.Context, cfg Config, now time.Time) (superKindCatalog, bool) {
	claudeHome := resolveClaudeHome(cfg)
	pubCat, hasPub := discoverClaudePublishedCatalog(claudeHome, now)

	var (
		binCat superKindCatalog
		hasBin bool
	)
	if hasPub && len(pubCat.Models) > 0 {
		// When published-*.json already provides a valid catalog, skip synchronous
		// binary scanning for large binaries (> 8 MiB, e.g. 409 MiB claude.exe),
		// while still scanning small scripts/fixtures (<= 8 MiB).
		if realPath, info, ok := resolveClaudeBinaryRealPath(cfg); ok && info.Size() <= claudeBinarySyncScanMaxSize {
			binCat, hasBin = c.discoverClaudeBinaryCatalogResolved(ctx, realPath, info, now)
		}
	} else {
		binCat, hasBin = c.discoverClaudeBinaryCatalogContext(ctx, cfg, now)
	}

	var base superKindCatalog
	hasBase := false

	switch {
	case hasPub && hasBin:
		if binCat.CatalogVersion > pubCat.CatalogVersion {
			base = binCat
		} else if pubCat.CatalogVersion > binCat.CatalogVersion {
			base = pubCat
		} else if len(binCat.Models) > len(pubCat.Models) {
			base = binCat
		} else {
			base = pubCat
		}
		hasBase = true
	case hasBin:
		base = binCat
		hasBase = true
	case hasPub:
		base = pubCat
		hasBase = true
	}

	additionalOpts := readClaudeAdditionalModelOptions(resolveClaudeConfigJSONPath(cfg))

	if hasBase {
		base.Models = mergeClaudeAdditionalOptions(base.Models, additionalOpts)
		return base, true
	}

	// Layer D: fallback via `claude --help`.
	if helpCat, ok := discoverClaudeHelpFallback(ctx, cfg, now); ok {
		helpCat.Models = mergeClaudeAdditionalOptions(helpCat.Models, additionalOpts)
		return helpCat, true
	}

	if len(additionalOpts) > 0 {
		merged := mergeClaudeAdditionalOptions(nil, additionalOpts)
		if len(merged) > 0 {
			return superKindCatalog{
				Source:       "cache",
				DiscoveredAt: now.UTC().Format(time.RFC3339),
				Models:       merged,
			}, true
		}
	}

	return superKindCatalog{
		Source:       "fallback",
		DiscoveredAt: now.UTC().Format(time.RFC3339),
		Models:       []superModelSpec{},
	}, false
}

// --- Cached Orchestration ---

func cachedKindHit(entry cachedKindDiscovery, ttl time.Duration, now time.Time, preserveFallbackSource bool) (superKindCatalog, bool, bool) {
	if entry.hasData && !entry.fetchedAt.IsZero() {
		age := now.Sub(entry.fetchedAt)
		if age >= 0 && age < ttl {
			out := cloneKindCatalog(entry.catalog)
			if !preserveFallbackSource || out.Source != "fallback" {
				out.Source = "cache"
			}
			return out, true, true
		}
	}
	if !entry.lastFailedAt.IsZero() {
		failAge := now.Sub(entry.lastFailedAt)
		if failAge >= 0 && failAge < cliFailureCooldown {
			if entry.hasData && len(entry.catalog.Models) > 0 {
				out := cloneKindCatalog(entry.catalog)
				if !preserveFallbackSource || out.Source != "fallback" {
					out.Source = "cache"
				}
				return out, true, true
			}
			return superKindCatalog{
				Source:       "fallback",
				DiscoveredAt: now.UTC().Format(time.RFC3339),
				Models:       []superModelSpec{},
			}, false, true
		}
	}
	return superKindCatalog{}, false, false
}

func (c *modelDiscoveryCache) getRawAgyCatalog(ctx context.Context, cfg Config, forceRefresh bool) (superKindCatalog, bool) {
	now := c.currentTime()
	if !forceRefresh {
		c.mu.RLock()
		entry := c.agyCache
		c.mu.RUnlock()
		if cat, ok, hit := cachedKindHit(entry, agyDiscoveryTTL, now, false); hit {
			return cat, ok
		}
	}

	if ctx != nil && ctx.Err() != nil {
		c.mu.RLock()
		stale := c.agyCache
		c.mu.RUnlock()
		if stale.hasData && len(stale.catalog.Models) > 0 {
			out := cloneKindCatalog(stale.catalog)
			out.Source = "cache"
			return out, true
		}
		return superKindCatalog{
			Source:       "fallback",
			DiscoveredAt: now.UTC().Format(time.RFC3339),
			Models:       []superModelSpec{},
		}, false
	}

	c.agyRefreshMu.Lock()
	defer c.agyRefreshMu.Unlock()

	now = c.currentTime()
	if !forceRefresh {
		c.mu.RLock()
		entry := c.agyCache
		c.mu.RUnlock()
		if cat, ok, hit := cachedKindHit(entry, agyDiscoveryTTL, now, false); hit {
			return cat, ok
		}
	}

	refreshCtx, cancel := context.WithTimeout(context.Background(), cliDiscoveryTimeout)
	defer cancel()

	cat, ok := discoverAgyCatalog(refreshCtx, cfg, now)
	if ok {
		c.mu.Lock()
		c.agyCache = cachedKindDiscovery{
			catalog:      cloneKindCatalog(cat),
			hasData:      true,
			fetchedAt:    now,
			lastFailedAt: time.Time{},
		}
		c.mu.Unlock()
		return cat, true
	}

	// On CLI failure, record cooldown timestamp and degrade gracefully to stale cache if available.
	c.mu.Lock()
	c.agyCache.lastFailedAt = now
	stale := c.agyCache
	c.mu.Unlock()
	if stale.hasData && len(stale.catalog.Models) > 0 {
		out := cloneKindCatalog(stale.catalog)
		out.Source = "cache"
		return out, true
	}

	return superKindCatalog{
		Source:       "fallback",
		DiscoveredAt: now.UTC().Format(time.RFC3339),
		Models:       []superModelSpec{},
	}, false
}

func (c *modelDiscoveryCache) getRawClaudeCatalog(ctx context.Context, cfg Config, forceRefresh bool) (superKindCatalog, bool) {
	now := c.currentTime()
	if !forceRefresh {
		c.mu.RLock()
		entry := c.claudeCache
		c.mu.RUnlock()
		if cat, ok, hit := cachedKindHit(entry, claudeDiscoveryTTL, now, true); hit {
			return cat, ok
		}
	}

	if ctx != nil && ctx.Err() != nil {
		c.mu.RLock()
		stale := c.claudeCache
		c.mu.RUnlock()
		if stale.hasData && len(stale.catalog.Models) > 0 {
			out := cloneKindCatalog(stale.catalog)
			if out.Source != "fallback" {
				out.Source = "cache"
			}
			return out, true
		}
		return superKindCatalog{
			Source:       "fallback",
			DiscoveredAt: now.UTC().Format(time.RFC3339),
			Models:       []superModelSpec{},
		}, false
	}

	c.claudeRefreshMu.Lock()
	defer c.claudeRefreshMu.Unlock()

	now = c.currentTime()
	if !forceRefresh {
		c.mu.RLock()
		entry := c.claudeCache
		c.mu.RUnlock()
		if cat, ok, hit := cachedKindHit(entry, claudeDiscoveryTTL, now, true); hit {
			return cat, ok
		}
	}

	refreshCtx, cancel := context.WithTimeout(context.Background(), cliDiscoveryTimeout)
	defer cancel()

	cat, ok := c.discoverClaudeCatalog(refreshCtx, cfg, now)
	if ok {
		c.mu.Lock()
		c.claudeCache = cachedKindDiscovery{
			catalog:      cloneKindCatalog(cat),
			hasData:      true,
			fetchedAt:    now,
			lastFailedAt: time.Time{},
		}
		c.mu.Unlock()
		return cat, true
	}

	c.mu.Lock()
	c.claudeCache.lastFailedAt = now
	stale := c.claudeCache
	c.mu.Unlock()
	if stale.hasData && len(stale.catalog.Models) > 0 {
		out := cloneKindCatalog(stale.catalog)
		if out.Source != "fallback" {
			out.Source = "cache"
		}
		return out, true
	}

	return cat, false
}

// --- Super-Tier Pruning & Merging with super.json + Runtime ---

var superLightweightTokens = map[string]bool{
	"haiku":        true,
	"mini":         true,
	"nano":         true,
	"micro":        true,
	"lite":         true,
	"flash":        true,
	"orchestrator": true,
	"router":       true,
	"small":        true,
	"instant":      true,
}

type superModelFilterPolicy struct {
	IncludeOverflow    bool
	IncludeLightweight bool
	ExcludePatterns    []string
	IncludeModels      []string
}

func parseSuperModelFilterPolicy(doc map[string]any) superModelFilterPolicy {
	var policy superModelFilterPolicy
	superObj, _ := doc["super"].(map[string]any)
	if superObj == nil {
		return policy
	}
	mf, _ := superObj["model_filter"].(map[string]any)
	if mf == nil {
		return policy
	}
	if v, ok := mf["include_overflow"].(bool); ok {
		policy.IncludeOverflow = v
	}
	if v, ok := mf["include_lightweight"].(bool); ok {
		policy.IncludeLightweight = v
	}
	if arr, ok := mf["exclude_patterns"].([]any); ok {
		seen := make(map[string]bool, len(arr))
		for _, item := range arr {
			s, ok := item.(string)
			if !ok {
				continue
			}
			p := strings.ToLower(strings.TrimSpace(s))
			if p == "" || seen[p] {
				continue
			}
			seen[p] = true
			policy.ExcludePatterns = append(policy.ExcludePatterns, p)
		}
	}
	if arr, ok := mf["include_models"].([]any); ok {
		seen := make(map[string]bool, len(arr))
		for _, item := range arr {
			s, ok := item.(string)
			if !ok {
				continue
			}
			m := strings.ToLower(strings.TrimSpace(s))
			if m == "" || seen[m] {
				continue
			}
			seen[m] = true
			policy.IncludeModels = append(policy.IncludeModels, m)
		}
	}
	return policy
}

func modelSearchTokens(raw string) []string {
	if raw == "" {
		return nil
	}
	var tokens []string
	start := -1
	for i := 0; i < len(raw); i++ {
		if isASCIIAlphaNum(raw[i]) {
			if start < 0 {
				start = i
			}
		} else if start >= 0 {
			tokens = append(tokens, strings.ToLower(raw[start:i]))
			start = -1
		}
	}
	if start >= 0 {
		tokens = append(tokens, strings.ToLower(raw[start:]))
	}
	return tokens
}

func isLightweightModelText(raw string) bool {
	for _, tok := range modelSearchTokens(raw) {
		if superLightweightTokens[tok] {
			return true
		}
	}
	return false
}

func isLightweightSuperModel(spec superModelSpec) bool {
	if isLightweightModelText(spec.ID) ||
		isLightweightModelText(spec.Name) ||
		isLightweightModelText(spec.ShortName) ||
		isLightweightModelText(spec.Family) {
		return true
	}
	for _, alias := range spec.Aliases {
		if isLightweightModelText(alias) {
			return true
		}
	}
	return false
}

// wildcardMatch performs ASCII case-sensitive glob matching with '*' and '?'.
func wildcardMatch(pattern, text string) bool {
	pi, ti := 0, 0
	starIdx, matchIdx := -1, 0
	for ti < len(text) {
		if pi < len(pattern) && (pattern[pi] == '?' || pattern[pi] == text[ti]) {
			pi++
			ti++
		} else if pi < len(pattern) && pattern[pi] == '*' {
			starIdx = pi
			matchIdx = ti
			pi++
		} else if starIdx >= 0 {
			pi = starIdx + 1
			matchIdx++
			ti = matchIdx
		} else {
			return false
		}
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}

func matchesModelIdentifier(spec superModelSpec, rawTarget string) bool {
	target := strings.ToLower(strings.TrimSpace(rawTarget))
	if target == "" {
		return false
	}
	targetBase := stripBracketSuffix(target)

	check := func(cand string) bool {
		c := strings.ToLower(strings.TrimSpace(cand))
		if c == "" {
			return false
		}
		if c == target || c == targetBase {
			return true
		}
		if cBase := stripBracketSuffix(c); cBase == target || cBase == targetBase {
			return true
		}
		return false
	}

	if check(spec.ID) {
		return true
	}
	for _, alias := range spec.Aliases {
		if check(alias) {
			return true
		}
	}
	for _, v := range spec.Variants {
		if check(v) {
			return true
		}
	}
	return false
}

func matchesFilterPattern(spec superModelSpec, rawPattern string) bool {
	pat := strings.ToLower(strings.TrimSpace(rawPattern))
	if pat == "" {
		return false
	}
	hasGlob := strings.ContainsAny(pat, "*?")
	candidates := make([]string, 0, 4+len(spec.Aliases)+len(spec.Variants))
	candidates = append(candidates, spec.ID, stripBracketSuffix(spec.ID), spec.Name, spec.ShortName, spec.Family)
	candidates = append(candidates, spec.Aliases...)
	for _, v := range spec.Variants {
		candidates = append(candidates, v)
	}
	for _, rawCand := range candidates {
		c := strings.ToLower(strings.TrimSpace(rawCand))
		if c == "" {
			continue
		}
		if hasGlob {
			if wildcardMatch(pat, c) {
				return true
			}
			continue
		}
		if strings.Contains(c, pat) {
			return true
		}
	}
	return false
}

func filterSuperCatalogModels(
	models []superModelSpec,
	policy superModelFilterPolicy,
	preservedIDs []string,
) []superModelSpec {
	if len(models) == 0 {
		return []superModelSpec{}
	}

	isPreserved := func(spec superModelSpec) bool {
		for _, pid := range preservedIDs {
			if matchesModelIdentifier(spec, pid) {
				return true
			}
		}
		return false
	}

	isExcluded := func(spec superModelSpec) bool {
		for _, pat := range policy.ExcludePatterns {
			if matchesFilterPattern(spec, pat) {
				return true
			}
		}
		return false
	}

	filtered := make([]superModelSpec, 0, len(models))
	for _, m := range models {
		preserved := isPreserved(m)
		if preserved {
			cloned := cloneModelSpec(m)
			if !policy.IncludeOverflow && cloned.Section == "overflow" {
				cloned.Section = "main"
			}
			filtered = append(filtered, cloned)
			continue
		}
		if !policy.IncludeOverflow && m.Section == "overflow" {
			continue
		}
		if !policy.IncludeLightweight && isLightweightSuperModel(m) {
			continue
		}
		if isExcluded(m) {
			continue
		}
		filtered = append(filtered, cloneModelSpec(m))
	}

	if len(filtered) > 0 {
		return partitionMainBeforeOverflow(filtered)
	}

	// Safety net: never collapse a non-empty discovered catalog to zero models.
	mainFallback := make([]superModelSpec, 0, len(models))
	for _, m := range models {
		if m.Section != "overflow" {
			mainFallback = append(mainFallback, cloneModelSpec(m))
		}
	}
	if len(mainFallback) > 0 {
		return partitionMainBeforeOverflow(mainFallback)
	}
	allFallback := make([]superModelSpec, len(models))
	for i, m := range models {
		allFallback[i] = cloneModelSpec(m)
	}
	return partitionMainBeforeOverflow(allFallback)
}

type configModelsSplit struct {
	explicit []string // super.models[kind]
	active   []string // super.model (matching kind) + runtimeModel (matching kind)
	levels   []string // levels.*.<kind>[0]
}

func extractConfigModelsSplitForKind(doc map[string]any, kind, runtimeKind, runtimeModel string) configModelsSplit {
	var out configModelsSplit
	appendUnique := func(dst *[]string, seen map[string]bool, raw string) {
		m := strings.TrimSpace(raw)
		if !isValidSuperModel(m) || seen[m] {
			return
		}
		seen[m] = true
		*dst = append(*dst, m)
	}

	superObj, _ := doc["super"].(map[string]any)
	// 1. super.models[kind]
	seenExplicit := make(map[string]bool)
	if superObj != nil {
		if modelsMap, ok := superObj["models"].(map[string]any); ok {
			if arr, ok := modelsMap[kind].([]any); ok {
				for _, item := range arr {
					if s, ok := item.(string); ok {
						appendUnique(&out.explicit, seenExplicit, s)
					}
				}
			}
		}
	}

	// 2. super.model (when super.kind matches) and runtimeModel (when runtimeKind matches)
	seenActive := make(map[string]bool)
	if superObj != nil {
		cfgKind := "agy"
		if rawKind, ok := superObj["kind"].(string); ok {
			if k := strings.ToLower(strings.TrimSpace(rawKind)); isValidSuperKind(k) {
				cfgKind = k
			}
		}
		if cfgKind == kind {
			if rawModel, ok := superObj["model"].(string); ok {
				appendUnique(&out.active, seenActive, rawModel)
			}
		}
	}
	if strings.EqualFold(strings.TrimSpace(runtimeKind), kind) {
		appendUnique(&out.active, seenActive, runtimeModel)
	}

	// 3. levels.*.<kind>[0]
	seenLevels := make(map[string]bool)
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
			if s, ok := arr[0].(string); ok {
				appendUnique(&out.levels, seenLevels, s)
			}
		}
	}
	return out
}

func extractConfigModelsForKind(doc map[string]any, kind, runtimeKind, runtimeModel string) []string {
	split := extractConfigModelsSplitForKind(doc, kind, runtimeKind, runtimeModel)
	list := make([]string, 0, len(split.explicit)+len(split.active)+len(split.levels))
	seen := make(map[string]bool, len(split.explicit)+len(split.active)+len(split.levels))
	for _, group := range [][]string{split.explicit, split.active, split.levels} {
		for _, m := range group {
			if !seen[m] {
				seen[m] = true
				list = append(list, m)
			}
		}
	}
	return list
}

func extractEffortsForKind(doc map[string]any, kind string) []string {
	superObj, _ := doc["super"].(map[string]any)
	if superObj != nil {
		if rawEfforts, ok := superObj["efforts"].(map[string]any); ok {
			if arr, ok := rawEfforts[kind].([]any); ok {
				var list []string
				seen := make(map[string]bool)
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
				if len(list) > 0 {
					return list
				}
			}
		}
	}
	return defaultEffortsCopy()
}

func nonEmptyEfforts(efforts []string) []string {
	out := make([]string, 0, len(efforts))
	for _, e := range efforts {
		if e != "" {
			out = append(out, e)
		}
	}
	if len(out) == 0 {
		return append([]string(nil), canonicalEffortOrder...)
	}
	return out
}

// resolveModelInCatalog matches modelID against a kind catalog by:
// 1. Concrete model_suffix variant value
// 2. Exact model ID
// 3. Case-insensitive alias
// 4. Optional bracket context suffix (e.g. `id[1m]` -> `id`)
func resolveModelInCatalog(cat superKindCatalog, modelID string) (superModelSpec, string, bool) {
	target := strings.TrimSpace(modelID)
	if target == "" {
		return superModelSpec{}, "", false
	}

	matchOnce := func(candidate string) (superModelSpec, string, bool) {
		// 1. Exact concrete variant match for model_suffix families (deterministic order).
		for _, m := range cat.Models {
			if len(m.Variants) == 0 {
				continue
			}
			for _, eff := range m.Efforts {
				if v, ok := m.Variants[eff]; ok && v == candidate {
					return m, eff, true
				}
			}
			for _, eff := range canonicalEffortOrder {
				if v, ok := m.Variants[eff]; ok && v == candidate {
					return m, eff, true
				}
			}
		}
		// 2. Exact model ID match.
		for _, m := range cat.Models {
			if m.ID == candidate {
				return m, "", true
			}
		}
		// 3. Case-insensitive variant match.
		for _, m := range cat.Models {
			if len(m.Variants) == 0 {
				continue
			}
			for _, eff := range m.Efforts {
				if v, ok := m.Variants[eff]; ok && strings.EqualFold(v, candidate) {
					return m, eff, true
				}
			}
		}
		// 4. Case-insensitive ID or alias match.
		for _, m := range cat.Models {
			if strings.EqualFold(m.ID, candidate) {
				return m, "", true
			}
			for _, alias := range m.Aliases {
				if strings.EqualFold(alias, candidate) {
					return m, "", true
				}
			}
		}
		return superModelSpec{}, "", false
	}

	if spec, eff, ok := matchOnce(target); ok {
		return spec, eff, true
	}
	if base := stripBracketSuffix(target); base != target {
		if spec, eff, ok := matchOnce(base); ok {
			return spec, eff, true
		}
	}
	return superModelSpec{}, "", false
}

func mergeCatalogWithConfig(
	kind string,
	discovered superKindCatalog,
	hasDiscovered bool,
	doc map[string]any,
	rt superRuntimeState,
	now time.Time,
) (superKindCatalog, []string, []string) {
	effortsList := extractEffortsForKind(doc, kind)
	configEfforts := nonEmptyEfforts(effortsList)
	policy := parseSuperModelFilterPolicy(doc)
	split := extractConfigModelsSplitForKind(doc, kind, rt.Kind, rt.Model)

	preservedIDs := make([]string, 0, len(policy.IncludeModels)+len(split.explicit)+len(split.active))
	preservedIDs = append(preservedIDs, policy.IncludeModels...)
	preservedIDs = append(preservedIDs, split.explicit...)
	preservedIDs = append(preservedIDs, split.active...)

	merged := cloneKindCatalog(discovered)
	if merged.DiscoveredAt == "" {
		merged.DiscoveredAt = now.UTC().Format(time.RFC3339)
	}
	hadInitialModels := hasDiscovered && len(merged.Models) > 0
	if hadInitialModels {
		merged.Models = filterSuperCatalogModels(merged.Models, policy, preservedIDs)
	} else {
		merged.Models = partitionMainBeforeOverflow(merged.Models)
	}

	isIncludedModel := func(cm string) bool {
		spec := superModelSpec{ID: cm, Name: cm}
		for _, pid := range preservedIDs {
			if matchesModelIdentifier(spec, pid) {
				return true
			}
		}
		return false
	}

	isExcludedByPolicy := func(cm string) bool {
		spec := superModelSpec{ID: cm, Name: cm}
		if !policy.IncludeLightweight && isLightweightSuperModel(spec) {
			return true
		}
		for _, pat := range policy.ExcludePatterns {
			if matchesFilterPattern(spec, pat) {
				return true
			}
		}
		return false
	}

	// Append explicit super.models / active runtime / configured models not already
	// covered by discovered models (never blocked by default pruning).
	addedConfig := false
	for _, group := range [][]string{split.explicit, split.active} {
		for _, cm := range group {
			if _, _, matched := resolveModelInCatalog(merged, cm); matched {
				continue
			}
			merged.Models = append(merged.Models, superModelSpec{
				ID:         cm,
				Name:       cm,
				Section:    "main",
				Source:     "config",
				EffortMode: "flag",
				Efforts:    append([]string(nil), configEfforts...),
			})
			addedConfig = true
		}
	}

	// Append worker levels.*.<kind>[0] only when not already covered (or intentionally
	// pruned from discovery) and not lightweight/excluded by Super filter policy.
	for _, cm := range split.levels {
		if _, _, matched := resolveModelInCatalog(merged, cm); matched {
			continue
		}
		if !isIncludedModel(cm) {
			if hadInitialModels {
				if _, _, inRaw := resolveModelInCatalog(discovered, cm); inRaw {
					continue
				}
			}
			if isExcludedByPolicy(cm) {
				continue
			}
		}
		merged.Models = append(merged.Models, superModelSpec{
			ID:         cm,
			Name:       cm,
			Section:    "main",
			Source:     "config",
			EffortMode: "flag",
			Efforts:    append([]string(nil), configEfforts...),
		})
		addedConfig = true
	}

	if addedConfig {
		merged.Models = partitionMainBeforeOverflow(merged.Models)
	}

	if !hadInitialModels {
		if len(merged.Models) > 0 {
			merged.Source = "config"
		} else {
			defaults := defaultModelsCopy(kind)
			merged.Source = "fallback"
			merged.Models = make([]superModelSpec, 0, len(defaults))
			for _, id := range defaults {
				name := id
				if kind == "claude" {
					name = titleCaseASCII(id)
				}
				merged.Models = append(merged.Models, superModelSpec{
					ID:         id,
					Name:       name,
					Section:    "main",
					Source:     "fallback",
					EffortMode: "flag",
					Efforts:    append([]string(nil), configEfforts...),
				})
			}
		}
	}

	// Build backward-compatible flat selectable model list.
	flat := make([]string, 0, len(merged.Models))
	seenFlat := make(map[string]bool, len(merged.Models))
	addFlat := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seenFlat[id] {
			return
		}
		seenFlat[id] = true
		flat = append(flat, id)
	}

	// Collect active/configured variant IDs per model_suffix family so they stay
	// represented in models_by_kind alongside the family's default variant.
	configModels := extractConfigModelsForKind(doc, kind, rt.Kind, rt.Model)
	configuredVariantSet := make(map[string]bool, len(configModels))
	for _, cm := range configModels {
		configuredVariantSet[cm] = true
	}

	for _, m := range merged.Models {
		if m.EffortMode == "model_suffix" && len(m.Variants) > 0 {
			if m.DefaultEffort != "" {
				if v, ok := m.Variants[m.DefaultEffort]; ok {
					addFlat(v)
				}
			} else if len(m.Efforts) > 0 {
				if v, ok := m.Variants[m.Efforts[0]]; ok {
					addFlat(v)
				}
			}
			for _, eff := range m.Efforts {
				if v, ok := m.Variants[eff]; ok && configuredVariantSet[v] {
					addFlat(v)
				}
			}
			continue
		}
		addFlat(m.ID)
	}
	if len(flat) == 0 {
		flat = defaultModelsCopy(kind)
	}

	return merged, flat, effortsList
}

// DiscoverKindRaw returns the complete, unfiltered locally discovered catalog
// for kind. Used by POST /api/super/switch so manually entered models (including
// models hidden from the Super switcher chips) still receive exact per-model
// effort validation.
func (c *modelDiscoveryCache) DiscoverKindRaw(
	ctx context.Context,
	cfg Config,
	kind string,
	forceRefresh bool,
) (superKindCatalog, bool) {
	now := c.currentTime()
	switch kind {
	case "agy":
		return c.getRawAgyCatalog(ctx, cfg, forceRefresh)
	case "claude":
		return c.getRawClaudeCatalog(ctx, cfg, forceRefresh)
	default:
		return superKindCatalog{
			Source:       "fallback",
			DiscoveredAt: now.UTC().Format(time.RFC3339),
			Models:       []superModelSpec{},
		}, false
	}
}

func (c *modelDiscoveryCache) DiscoverKind(
	ctx context.Context,
	cfg Config,
	kind string,
	doc map[string]any,
	rt superRuntimeState,
	forceRefresh bool,
) (superKindCatalog, []string, []string) {
	now := c.currentTime()
	raw, ok := c.DiscoverKindRaw(ctx, cfg, kind, forceRefresh)
	return mergeCatalogWithConfig(kind, raw, ok, doc, rt, now)
}

func (c *modelDiscoveryCache) Discover(
	ctx context.Context,
	cfg Config,
	doc map[string]any,
	rt superRuntimeState,
	forceRefresh bool,
) superControlOptions {
	kinds := make([]string, len(superControlKinds))
	copy(kinds, superControlKinds)

	type kindResult struct {
		cat     superKindCatalog
		models  []string
		efforts []string
	}
	results := make([]kindResult, len(kinds))

	var wg sync.WaitGroup
	for i, k := range kinds {
		wg.Add(1)
		go func(idx int, kind string) {
			defer wg.Done()
			cat, models, efforts := c.DiscoverKind(ctx, cfg, kind, doc, rt, forceRefresh)
			results[idx] = kindResult{
				cat:     cat,
				models:  models,
				efforts: efforts,
			}
		}(i, k)
	}
	wg.Wait()

	modelsByKind := make(map[string][]string, len(kinds))
	effortsByKind := make(map[string][]string, len(kinds))
	catalogByKind := make(map[string]superKindCatalog, len(kinds))
	for i, k := range kinds {
		modelsByKind[k] = results[i].models
		effortsByKind[k] = results[i].efforts
		catalogByKind[k] = results[i].cat
	}

	return superControlOptions{
		Kinds:         kinds,
		ModelsByKind:  modelsByKind,
		EffortsByKind: effortsByKind,
		CatalogByKind: catalogByKind,
	}
}

func validateAndNormalizeSuperSwitchEffort(cat superKindCatalog, model, effort string) (string, string) {
	spec, variantEffort, matched := resolveModelInCatalog(cat, model)
	if !matched {
		return effort, ""
	}
	displayName := strings.TrimSpace(spec.Name)
	if displayName == "" {
		displayName = spec.ID
	}
	switch spec.EffortMode {
	case "model_suffix":
		if variantEffort != "" {
			if effort == "" || effort == variantEffort {
				return "", ""
			}
			return "", "该模型的 Effort 已编码在模型名中，请勿传冲突档位"
		}
		if effort != "" && len(spec.Efforts) > 0 && !stringSliceContains(spec.Efforts, effort) {
			return "", fmt.Sprintf("模型 %s 不支持 Effort 档位 %s", displayName, effort)
		}
		return effort, ""
	case "none":
		if effort != "" {
			return "", "该模型不支持独立 Effort 档位"
		}
		return "", ""
	case "flag":
		if effort != "" && len(spec.Efforts) > 0 && !stringSliceContains(spec.Efforts, effort) {
			return "", fmt.Sprintf("模型 %s 不支持 Effort 档位 %s", displayName, effort)
		}
		return effort, ""
	default:
		return effort, ""
	}
}

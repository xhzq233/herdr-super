package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	superFilesMaxEntries     = 300
	superFilesScanLimit      = 2000
	superFilePreviewMaxBytes = 256 << 10
	superFileRelPathMax      = 1024
)

var superFilesIgnoredNames = map[string]bool{
	"node_modules": true,
	"target":       true,
	"__pycache__":  true,
	"venv":         true,
	"Pods":         true,
	"DerivedData":  true,
}

var superFilesSensitiveNames = map[string]bool{
	".ssh": true,
}

var superFileCodeLanguages = map[string]string{
	".go":         "go",
	".py":         "python",
	".js":         "javascript",
	".mjs":        "javascript",
	".cjs":        "javascript",
	".jsx":        "jsx",
	".ts":         "typescript",
	".tsx":        "tsx",
	".json":       "json",
	".yaml":       "yaml",
	".yml":        "yaml",
	".toml":       "toml",
	".sh":         "bash",
	".bash":       "bash",
	".zsh":        "zsh",
	".css":        "css",
	".scss":       "scss",
	".html":       "html",
	".htm":        "html",
	".xml":        "xml",
	".svg":        "xml",
	".sql":        "sql",
	".rs":         "rust",
	".c":          "c",
	".h":          "c",
	".cc":         "cpp",
	".cpp":        "cpp",
	".hpp":        "cpp",
	".java":       "java",
	".kt":         "kotlin",
	".swift":      "swift",
	".rb":         "ruby",
	".php":        "php",
	".lua":        "lua",
	".gd":         "gdscript",
	".wgsl":       "wgsl",
	".glsl":       "glsl",
	".proto":      "protobuf",
	".ini":        "ini",
	".cfg":        "ini",
	".conf":       "conf",
	".env":        "env",
	".dockerfile": "dockerfile",
	".mk":         "makefile",
}

type superFileRootInfo struct {
	Scope        string `json:"scope"`
	Available    bool   `json:"available"`
	Label        string `json:"label"`
	Path         string `json:"path,omitempty"`
	BoundaryPath string `json:"boundary_path,omitempty"`
	DefaultPath  string `json:"default_path,omitempty"`
	Machine      string `json:"machine,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

type superResolvedRoot struct {
	info         superFileRootInfo
	realRoot     string
	boundaryRoot string
	defaultRel   string
}

type superFileEntry struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	Directory bool   `json:"directory"`
	Size      int64  `json:"size,omitempty"`
	Modified  string `json:"modified,omitempty"`
	Kind      string `json:"kind"`
	Ext       string `json:"ext,omitempty"`
}

func superFileKindAndLang(name string, isDir bool) (kind, ext, lang string) {
	if isDir {
		return "dir", "", ""
	}
	lowerName := strings.ToLower(name)
	rawExt := strings.ToLower(filepath.Ext(name))
	ext = strings.TrimPrefix(rawExt, ".")
	if rawExt == ".md" || rawExt == ".markdown" {
		return "markdown", ext, "markdown"
	}
	if superImageExtensions[rawExt] {
		return "image", ext, ""
	}
	if isKnownBinaryExtension(name) {
		return "binary", ext, ""
	}
	if l, ok := superFileCodeLanguages[rawExt]; ok {
		return "code", ext, l
	}
	switch lowerName {
	case "makefile", "gnumakefile":
		return "code", "mk", "makefile"
	case "dockerfile":
		return "code", "dockerfile", "dockerfile"
	case ".gitignore", ".dockerignore", ".editorconfig", ".env.example":
		return "text", ext, "text"
	}
	return "text", ext, ""
}

func shouldSkipFileBrowserEntry(name string, showHidden bool) (skip bool, countedHidden bool) {
	if name == "" || name == "." || name == ".." || name == ".DS_Store" {
		return true, false
	}
	if superFilesSensitiveNames[strings.ToLower(name)] {
		return true, true
	}
	if !showHidden {
		if strings.HasPrefix(name, ".") || superFilesIgnoredNames[name] {
			return true, true
		}
	}
	return false, false
}

func resolveFileBrowserSafeHome(cfg Config) string {
	raw := strings.TrimSpace(cfg.FileBrowserRoot)
	if raw == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		raw = strings.TrimSpace(home)
	}
	if raw == "" || !filepath.IsAbs(raw) {
		return ""
	}
	clean := filepath.Clean(raw)
	if clean == "/" {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return ""
	}
	resolved = filepath.Clean(resolved)
	if resolved == "/" {
		return ""
	}
	st, err := os.Stat(resolved)
	if err != nil || !st.IsDir() {
		return ""
	}
	return resolved
}

func isSensitiveFileBrowserPath(boundaryRoot, resolvedPath string) bool {
	if boundaryRoot == "" || resolvedPath == "" {
		return false
	}
	if resolvedPath == boundaryRoot {
		return false
	}
	rel, err := filepath.Rel(boundaryRoot, resolvedPath)
	if err != nil {
		return true
	}
	relSlash := filepath.ToSlash(filepath.Clean(rel))
	if relSlash == "." || relSlash == "" {
		return false
	}
	if relSlash == ".." || strings.HasPrefix(relSlash, "../") {
		return true
	}
	for _, seg := range strings.Split(relSlash, "/") {
		if superFilesSensitiveNames[strings.ToLower(seg)] {
			return true
		}
	}
	return false
}

func resolveThreadCwdScope(cfg Config, th superThread) superResolvedRoot {
	var cwdRoot superResolvedRoot
	cwdRoot.info = superFileRootInfo{
		Scope: "cwd",
		Label: "工作目录",
	}
	rt := superRuntimeFromMeta(th.Meta)
	if rt == nil || strings.TrimSpace(rt.CWD) == "" {
		cwdRoot.info.Reason = "no_cwd"
		return cwdRoot
	}
	rawCWD := strings.TrimSpace(rt.CWD)
	machine := strings.TrimSpace(rt.Machine)
	cwdRoot.info.Path = rawCWD
	cwdRoot.info.Machine = machine
	if machine != "" && !strings.EqualFold(machine, strings.TrimSpace(cfg.LocalMachine)) {
		cwdRoot.info.Reason = "remote_machine"
		return cwdRoot
	}
	if !filepath.IsAbs(rawCWD) || strings.ContainsRune(rawCWD, 0) || strings.ContainsFunc(rawCWD, unicode.IsControl) {
		cwdRoot.info.Reason = "invalid_root"
		return cwdRoot
	}
	cleanCWD := filepath.Clean(rawCWD)
	cwdRoot.info.Path = cleanCWD
	if cleanCWD == "/" {
		cwdRoot.info.Reason = "invalid_root"
		return cwdRoot
	}
	realCWD, err := filepath.EvalSymlinks(cleanCWD)
	if err != nil {
		cwdRoot.info.Reason = "not_found"
		return cwdRoot
	}
	realCWD = filepath.Clean(realCWD)
	if realCWD == "/" {
		cwdRoot.info.Reason = "invalid_root"
		return cwdRoot
	}
	st, statErr := os.Stat(realCWD)
	if statErr != nil || !st.IsDir() {
		cwdRoot.info.Reason = "not_found"
		return cwdRoot
	}
	cwdRoot.info.Available = true
	cwdRoot.realRoot = realCWD
	cwdRoot.boundaryRoot = realCWD
	cwdRoot.defaultRel = ""
	if safeHome := resolveFileBrowserSafeHome(cfg); safeHome != "" && (realCWD == safeHome || isPathWithinRoot(safeHome, realCWD)) {
		cwdRoot.boundaryRoot = safeHome
		if rel, relErr := filepath.Rel(safeHome, realCWD); relErr == nil {
			relSlash := filepath.ToSlash(filepath.Clean(rel))
			if relSlash != "." && relSlash != "" && !strings.HasPrefix(relSlash, "..") {
				cwdRoot.defaultRel = relSlash
			}
		}
	}
	cwdRoot.info.BoundaryPath = cwdRoot.boundaryRoot
	cwdRoot.info.DefaultPath = cwdRoot.defaultRel
	return cwdRoot
}

func resolveThreadArtifactsScope(cfg Config, th superThread) superResolvedRoot {
	var artifactsRoot superResolvedRoot
	threadsDir := filepath.Clean(filepath.Join(cfg.SuperHome, "threads"))
	realThreadsDir := threadsDir
	if resolved, err := filepath.EvalSymlinks(threadsDir); err == nil {
		realThreadsDir = filepath.Clean(resolved)
	}
	defaultArtifacts := filepath.Join(threadsDir, th.ID+".d")
	candidates := []string{defaultArtifacts}
	if match := superThreadNumPattern.FindStringSubmatch(th.ID); len(match) == 2 {
		legacy := filepath.Join(threadsDir, "th-"+match[1]+".d")
		if legacy != defaultArtifacts {
			candidates = append(candidates, legacy)
		}
	}
	artifactsRoot.info = superFileRootInfo{
		Scope: "artifacts",
		Label: th.ID + ".d",
		Path:  defaultArtifacts,
	}
	for _, cand := range candidates {
		cleanCand := filepath.Clean(cand)
		if !isPathWithinRoot(threadsDir, cleanCand) {
			continue
		}
		realCand, err := filepath.EvalSymlinks(cleanCand)
		if err != nil {
			continue
		}
		realCand = filepath.Clean(realCand)
		if !isPathWithinRoot(realThreadsDir, realCand) {
			continue
		}
		st, statErr := os.Stat(realCand)
		if statErr != nil || !st.IsDir() {
			continue
		}
		artifactsRoot.info.Available = true
		artifactsRoot.info.Path = cleanCand
		artifactsRoot.info.BoundaryPath = realCand
		artifactsRoot.info.DefaultPath = ""
		artifactsRoot.info.Label = filepath.Base(cleanCand)
		artifactsRoot.realRoot = realCand
		artifactsRoot.boundaryRoot = realCand
		artifactsRoot.defaultRel = ""
		return artifactsRoot
	}
	artifactsRoot.info.Reason = "no_artifacts"
	return artifactsRoot
}

func resolveThreadFileScope(cfg Config, th superThread, scope string) superResolvedRoot {
	if scope == "artifacts" {
		return resolveThreadArtifactsScope(cfg, th)
	}
	return resolveThreadCwdScope(cfg, th)
}

func resolveThreadFileScopes(cfg Config, th superThread) (cwdRoot, artifactsRoot superResolvedRoot) {
	return resolveThreadCwdScope(cfg, th), resolveThreadArtifactsScope(cfg, th)
}

func parseThreadFileScope(raw string) (string, bool) {
	scope := strings.ToLower(strings.TrimSpace(raw))
	if scope == "" || scope == "cwd" {
		return "cwd", true
	}
	if scope == "artifacts" {
		return "artifacts", true
	}
	return "", false
}

// resolveThreadScopedPath strictly normalizes a relative POSIX path under
// realRoot and verifies via filepath.EvalSymlinks that neither path traversal
// nor symlinks can escape realRoot.
func resolveThreadScopedPath(realRoot, rawRel string) (realPath, cleanRel string, status int, msg string) {
	trimmed := strings.TrimSpace(rawRel)
	if trimmed == "" || trimmed == "." {
		return realRoot, "", 0, ""
	}
	if len(trimmed) > superFileRelPathMax || strings.ContainsRune(trimmed, 0) ||
		strings.ContainsFunc(trimmed, unicode.IsControl) || strings.ContainsRune(trimmed, '\\') {
		return "", "", http.StatusBadRequest, "非法文件路径"
	}
	if strings.HasPrefix(trimmed, "/") {
		return "", "", http.StatusForbidden, "文件路径必须为相对路径"
	}
	trimmed = strings.TrimSuffix(trimmed, "/")
	if trimmed == "" {
		return "", "", http.StatusForbidden, "非法文件路径"
	}
	segs := strings.Split(trimmed, "/")
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return "", "", http.StatusForbidden, "文件路径不允许包含相对路径段"
		}
	}
	cleanRel = strings.Join(segs, "/")
	candidate := filepath.Join(realRoot, filepath.FromSlash(cleanRel))
	if !isPathWithinRoot(realRoot, candidate) {
		return "", "", http.StatusForbidden, "路径超出允许目录范围"
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		if os.IsNotExist(err) {
			return "", "", http.StatusNotFound, "路径不存在"
		}
		if os.IsPermission(err) {
			return "", "", http.StatusForbidden, "没有访问权限"
		}
		return "", "", http.StatusForbidden, "无法解析路径"
	}
	resolved = filepath.Clean(resolved)
	if resolved != realRoot && !isPathWithinRoot(realRoot, resolved) {
		return "", "", http.StatusForbidden, "路径超出允许目录范围"
	}
	return resolved, cleanRel, 0, ""
}

func loadThreadForFileBrowser(w http.ResponseWriter, r *http.Request, cfg Config, threadID string) (superThread, bool) {
	if !superThreadIDPattern.MatchString(threadID) {
		http.NotFound(w, r)
		return superThread{}, false
	}
	store, _, err := loadSuperStoreCached(cfg.ThreadsFile)
	if err != nil {
		http.Error(w, "无法读取看板数据", http.StatusInternalServerError)
		return superThread{}, false
	}
	idx := findSuperThreadIndex(store.Threads, threadID)
	if idx < 0 {
		http.Error(w, "未找到对应的 Thread", http.StatusNotFound)
		return superThread{}, false
	}
	return store.Threads[idx], true
}

func parseBoolQueryParam(raw string, defaultVal bool) bool {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return defaultVal
	}
	switch v {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return defaultVal
	}
}

func parseThreadFileBase(raw string) (useBoundary bool, ok bool) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" || v == "cwd" || v == "root" {
		return false, true
	}
	if v == "boundary" {
		return true, true
	}
	return false, false
}

func parentRelPath(cleanRel string) string {
	if cleanRel == "" {
		return ""
	}
	idx := strings.LastIndex(cleanRel, "/")
	if idx <= 0 {
		return ""
	}
	return cleanRel[:idx]
}

// serveSuperThreadFiles serves GET /api/threads/{id}/files?scope=cwd|artifacts&base=boundary&path=<rel>
func serveSuperThreadFiles(w http.ResponseWriter, r *http.Request, cfg Config, threadID string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !superThreadIDPattern.MatchString(threadID) {
		w.Header().Set("Cache-Control", "no-store")
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	scope, ok := parseThreadFileScope(q.Get("scope"))
	if !ok {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "scope 参数不合法", http.StatusBadRequest)
		return
	}
	useBoundary, baseOK := parseThreadFileBase(q.Get("base"))
	if !baseOK {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "base 参数不合法", http.StatusBadRequest)
		return
	}
	th, found := loadThreadForFileBrowser(w, r, cfg, threadID)
	if !found {
		return
	}

	cwdRoot, artifactsRoot := resolveThreadFileScopes(cfg, th)
	selected := cwdRoot
	if scope == "artifacts" {
		selected = artifactsRoot
	}
	rootsPayload := map[string]superFileRootInfo{
		"cwd":       cwdRoot.info,
		"artifacts": artifactsRoot.info,
	}

	hasPathParam := q.Has("path")
	rawRel := strings.TrimSpace(q.Get("path"))
	showHidden := parseBoolQueryParam(q.Get("show_hidden"), true)

	if !selected.info.Available {
		if rawRel != "" && rawRel != "." {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "目标目录不可用", http.StatusNotFound)
			return
		}
		writeSuperJSON(w, r, map[string]any{
			"thread_id":     threadID,
			"scope":         scope,
			"available":     false,
			"reason":        selected.info.Reason,
			"root_path":     selected.info.Path,
			"boundary_path": selected.info.BoundaryPath,
			"current_path":  "",
			"default_path":  "",
			"path":          "",
			"parent_path":   "",
			"can_go_up":     false,
			"show_hidden":   showHidden,
			"entries":       []superFileEntry{},
			"total_entries": 0,
			"truncated":     false,
			"hidden_count":  0,
			"roots":         rootsPayload,
		})
		return
	}

	anchorRoot := selected.realRoot
	targetRel := rawRel
	if useBoundary {
		anchorRoot = selected.boundaryRoot
		if !hasPathParam {
			targetRel = selected.defaultRel
		}
	}

	realDir, cleanRel, status, msg := resolveThreadScopedPath(anchorRoot, targetRel)
	if status != 0 {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, msg, status)
		return
	}
	if isSensitiveFileBrowserPath(selected.boundaryRoot, realDir) {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "禁止访问敏感系统或凭据目录", http.StatusForbidden)
		return
	}
	effectiveShowHidden := showHidden

	dirFile, err := os.Open(realDir)
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		fileBrowserError(w, err)
		return
	}
	defer dirFile.Close()

	dirInfo, err := dirFile.Stat()
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		fileBrowserError(w, err)
		return
	}
	if !dirInfo.IsDir() {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "目标路径不是目录", http.StatusBadRequest)
		return
	}

	dirEntries, readErr := dirFile.ReadDir(superFilesScanLimit + 1)
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		w.Header().Set("Cache-Control", "no-store")
		fileBrowserError(w, readErr)
		return
	}
	scanTruncated := false
	if len(dirEntries) > superFilesScanLimit {
		scanTruncated = true
		dirEntries = dirEntries[:superFilesScanLimit]
	}

	type superFileCandidate struct {
		de        os.DirEntry
		name      string
		lowerName string
		isDir     bool
		info      os.FileInfo
	}

	candidates := make([]superFileCandidate, 0, len(dirEntries))
	hiddenCount := 0
	for _, de := range dirEntries {
		name := de.Name()
		skip, isHidden := shouldSkipFileBrowserEntry(name, effectiveShowHidden)
		if skip {
			if isHidden {
				hiddenCount++
			}
			continue
		}

		mode := de.Type()
		var (
			isDir bool
			info  os.FileInfo
		)
		switch {
		case mode&os.ModeSymlink != 0:
			fullEntryPath := filepath.Join(realDir, name)
			resolvedTarget, symErr := filepath.EvalSymlinks(fullEntryPath)
			if symErr != nil {
				continue
			}
			resolvedTarget = filepath.Clean(resolvedTarget)
			if resolvedTarget != anchorRoot && !isPathWithinRoot(anchorRoot, resolvedTarget) {
				// Never list or follow symlinks that point outside the allowed root.
				continue
			}
			if isSensitiveFileBrowserPath(selected.boundaryRoot, resolvedTarget) {
				hiddenCount++
				continue
			}
			st, stErr := os.Stat(resolvedTarget)
			if stErr != nil {
				continue
			}
			isDir = st.IsDir()
			if !isDir && !st.Mode().IsRegular() {
				continue
			}
			info = st
		case mode.IsDir():
			isDir = true
		case mode.IsRegular():
			isDir = false
		case mode&os.ModeIrregular != 0:
			st, stErr := de.Info()
			if stErr != nil {
				continue
			}
			isDir = st.IsDir()
			if !isDir && !st.Mode().IsRegular() {
				continue
			}
			info = st
		default:
			continue
		}

		candidates = append(candidates, superFileCandidate{
			de:        de,
			name:      name,
			lowerName: strings.ToLower(name),
			isDir:     isDir,
			info:      info,
		})
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].isDir != candidates[j].isDir {
			return candidates[i].isDir
		}
		if candidates[i].lowerName != candidates[j].lowerName {
			return candidates[i].lowerName < candidates[j].lowerName
		}
		return candidates[i].name < candidates[j].name
	})

	totalEntries := len(candidates)
	truncated := scanTruncated
	if len(candidates) > superFilesMaxEntries {
		candidates = candidates[:superFilesMaxEntries]
		truncated = true
	}

	entries := make([]superFileEntry, 0, len(candidates))
	for _, cand := range candidates {
		info := cand.info
		if info == nil {
			st, stErr := cand.de.Info()
			if stErr != nil {
				continue
			}
			info = st
		}
		isDir := info.IsDir()
		if !isDir && !info.Mode().IsRegular() {
			continue
		}
		entryRel := cand.name
		if cleanRel != "" {
			entryRel = cleanRel + "/" + cand.name
		}
		kind, ext, _ := superFileKindAndLang(cand.name, isDir)
		item := superFileEntry{
			Name:      cand.name,
			Path:      entryRel,
			Directory: isDir,
			Modified:  info.ModTime().Format(time.RFC3339),
			Kind:      kind,
			Ext:       ext,
		}
		if !isDir {
			item.Size = info.Size()
		}
		entries = append(entries, item)
	}

	boundaryRel := ""
	if rel, relErr := filepath.Rel(selected.boundaryRoot, realDir); relErr == nil {
		rs := filepath.ToSlash(filepath.Clean(rel))
		if rs != "." && rs != "" && !strings.HasPrefix(rs, "..") {
			boundaryRel = rs
		}
	}
	canGoUp := realDir != selected.boundaryRoot
	parentRel := ""
	if canGoUp {
		if useBoundary {
			parentRel = parentRelPath(cleanRel)
		} else {
			parentRel = parentRelPath(boundaryRel)
		}
	}

	baseLabel := "cwd"
	if useBoundary {
		baseLabel = "boundary"
	}

	writeSuperJSON(w, r, map[string]any{
		"thread_id":     threadID,
		"scope":         scope,
		"base":          baseLabel,
		"available":     true,
		"root_path":     selected.info.Path,
		"boundary_path": selected.boundaryRoot,
		"current_path":  realDir,
		"default_path":  selected.defaultRel,
		"path":          cleanRel,
		"parent_path":   parentRel,
		"can_go_up":     canGoUp,
		"show_hidden":   effectiveShowHidden,
		"entries":       entries,
		"total_entries": totalEntries,
		"truncated":     truncated,
		"hidden_count":  hiddenCount,
		"roots":         rootsPayload,
	})
}

// serveSuperThreadFileRead serves GET/PUT /api/threads/{id}/file?scope=cwd|artifacts&base=boundary&path=<rel>
func serveSuperThreadFileRead(w http.ResponseWriter, r *http.Request, cfg Config, threadID string) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodPut {
		serveSuperThreadFileSave(w, r, cfg, threadID)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD, PUT")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !superThreadIDPattern.MatchString(threadID) {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	scope, ok := parseThreadFileScope(q.Get("scope"))
	if !ok {
		http.Error(w, "scope 参数不合法", http.StatusBadRequest)
		return
	}
	useBoundary, baseOK := parseThreadFileBase(q.Get("base"))
	if !baseOK {
		http.Error(w, "base 参数不合法", http.StatusBadRequest)
		return
	}
	rawRel := strings.TrimSpace(q.Get("path"))
	if rawRel == "" || rawRel == "." {
		http.Error(w, "缺少文件路径", http.StatusBadRequest)
		return
	}
	th, found := loadThreadForFileBrowser(w, r, cfg, threadID)
	if !found {
		return
	}
	selected := resolveThreadFileScope(cfg, th, scope)
	if !selected.info.Available {
		http.Error(w, "目标目录不可用", http.StatusNotFound)
		return
	}

	anchorRoot := selected.realRoot
	if useBoundary {
		anchorRoot = selected.boundaryRoot
	}
	realPath, cleanRel, status, msg := resolveThreadScopedPath(anchorRoot, rawRel)
	if status != 0 {
		http.Error(w, msg, status)
		return
	}
	if isSensitiveFileBrowserPath(selected.boundaryRoot, realPath) {
		http.Error(w, "禁止访问敏感系统或凭据文件", http.StatusForbidden)
		return
	}

	f, err := os.OpenFile(realPath, os.O_RDONLY|openNoFollowFlag, 0)
	if err != nil {
		if isSymlinkLoopErr(err) {
			http.Error(w, "路径超出允许目录范围", http.StatusForbidden)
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
		http.Error(w, "只能预览普通文件", http.StatusBadRequest)
		return
	}

	writable, readonlyReason := inspectScopedFileWritable(anchorRoot, cleanRel, realPath, info)

	baseTag := "cwd"
	if useBoundary {
		baseTag = "boundary"
	}
	fastETag := hashSuperETag(
		"file",
		cfg.BasePrefix(),
		threadID,
		scope,
		baseTag,
		cleanRel,
		realPath,
		strconv.FormatInt(info.ModTime().UnixNano(), 10),
		strconv.FormatInt(fileCtimeNano(info), 10),
		strconv.FormatInt(info.Size(), 10),
		strconv.FormatUint(fileIno(info), 10),
		strconv.FormatBool(writable),
		readonlyReason,
	)
	if maybeWriteSuperNotModified(w, r, fastETag) {
		return
	}

	writeFileJSON := func(payload map[string]any) {
		raw, encErr := json.Marshal(payload)
		if encErr != nil {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "序列化文件数据失败", http.StatusInternalServerError)
			return
		}
		writeSuperJSONBytes(w, r, fastETag, raw)
	}

	kindHint, ext, lang := superFileKindAndLang(info.Name(), false)
	resp := map[string]any{
		"thread_id": threadID,
		"scope":     scope,
		"path":      cleanRel,
		"abs_path":  realPath,
		"base_dir":  filepath.Dir(realPath),
		"name":      info.Name(),
		"ext":       ext,
		"size":      info.Size(),
		"modified":  info.ModTime().Format(time.RFC3339),
	}

	// Raster images: sniff magic bytes and return a thread-scoped /raw URL.
	if hasSuperImageExtension(cleanRel) && hasSuperImageExtension(realPath) {
		if info.Size() > superImageMaxBytes {
			resp["kind"] = "too_large"
			resp["limit"] = superImageMaxBytes
			resp["message"] = superImageTooLarge
			writeFileJSON(resp)
			return
		}
		head := make([]byte, superImageSniffBytes)
		n, readErr := f.ReadAt(head, 0)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			fileBrowserError(w, readErr)
			return
		}
		mimeType := http.DetectContentType(head[:n])
		if superImageTypes[mimeType] {
			resp["kind"] = "image"
			resp["mime"] = mimeType
			baseQuery := ""
			if useBoundary {
				baseQuery = "&base=boundary"
			}
			resp["raw_url"] = fmt.Sprintf(
				"%s/api/threads/%s/raw?scope=%s%s&path=%s",
				cfg.BasePrefix(),
				url.PathEscape(threadID),
				url.QueryEscape(scope),
				baseQuery,
				url.QueryEscape(cleanRel),
			)
			writeFileJSON(resp)
			return
		}
		resp["kind"] = "binary"
		resp["mime"] = mimeType
		resp["message"] = "二进制文件不支持文本预览"
		writeFileJSON(resp)
		return
	}

	if isKnownBinaryExtension(info.Name()) {
		resp["kind"] = "binary"
		resp["message"] = "二进制文件不支持文本预览"
		writeFileJSON(resp)
		return
	}

	if info.Size() > superFilePreviewMaxBytes {
		resp["kind"] = "too_large"
		resp["limit"] = superFilePreviewMaxBytes
		resp["message"] = "文件超过 256 KB 预览上限"
		writeFileJSON(resp)
		return
	}

	data, err := io.ReadAll(io.LimitReader(f, superFilePreviewMaxBytes+1))
	if err != nil {
		fileBrowserError(w, err)
		return
	}
	if len(data) > superFilePreviewMaxBytes {
		resp["kind"] = "too_large"
		resp["limit"] = superFilePreviewMaxBytes
		resp["message"] = "文件超过 256 KB 预览上限"
		writeFileJSON(resp)
		return
	}
	if !utf8.Valid(data) || hasBinaryControlBytes(data) {
		resp["kind"] = "binary"
		resp["mime"] = http.DetectContentType(data)
		resp["message"] = "二进制文件不支持文本预览"
		writeFileJSON(resp)
		return
	}

	lineCount := countTextLines(data)
	resp["kind"] = kindHint
	if lang != "" {
		resp["lang"] = lang
	}
	resp["content"] = string(data)
	resp["line_count"] = lineCount
	resp["writable"] = writable
	if !writable && readonlyReason != "" {
		resp["readonly_reason"] = readonlyReason
	}
	resp["version"] = fileVersion(info, data)
	writeFileJSON(resp)
}

type superThreadFileWriteRequest struct {
	Scope   string  `json:"scope"`
	Base    string  `json:"base"`
	Path    string  `json:"path"`
	Content *string `json:"content"`
	Version string  `json:"version"`
}

func isSymlinkFreeScopedPath(anchorRoot, cleanRel, realPath string) bool {
	if anchorRoot == "" || cleanRel == "" || cleanRel == "." || realPath == "" {
		return false
	}
	lexicalPath := filepath.Clean(filepath.Join(anchorRoot, filepath.FromSlash(cleanRel)))
	if filepath.Clean(realPath) != lexicalPath {
		return false
	}
	linfo, err := os.Lstat(lexicalPath)
	if err != nil || linfo.Mode()&os.ModeSymlink != 0 {
		return false
	}
	return true
}

func inspectScopedFileWritable(anchorRoot, cleanRel, realPath string, info os.FileInfo) (bool, string) {
	if info == nil || !info.Mode().IsRegular() {
		return false, "只能编辑普通文本文件"
	}
	if !isSymlinkFreeScopedPath(anchorRoot, cleanRel, realPath) {
		return false, "不支持编辑符号链接文件"
	}
	if info.Mode().Perm()&0222 == 0 {
		return false, "文件为只读，没有写入权限"
	}
	if !isDirWritable(filepath.Dir(realPath)) {
		return false, "目录为只读，没有写入权限"
	}
	if !isFileEditableWritable(realPath, info) {
		return false, "文件为只读，没有写入权限"
	}
	return true, ""
}

func serveSuperThreadFileSave(w http.ResponseWriter, r *http.Request, cfg Config, threadID string) {
	if !superSameSite(w, r) {
		return
	}
	if !superThreadIDPattern.MatchString(threadID) {
		http.NotFound(w, r)
		return
	}
	var req superThreadFileWriteRequest
	if !decodeJSONWriteBody(w, r, superReportWriteBodyLimit, "文件内容超过 256 KB 限制", &req) {
		return
	}
	newBytes, status, msg := validateTextFileWritePayload(req.Content, req.Version, superFilePreviewMaxBytes, "文件内容超过 256 KB 限制")
	if status != 0 {
		http.Error(w, msg, status)
		return
	}
	scope, ok := parseThreadFileScope(req.Scope)
	if !ok {
		http.Error(w, "scope 参数不合法", http.StatusBadRequest)
		return
	}
	useBoundary, baseOK := parseThreadFileBase(req.Base)
	if !baseOK {
		http.Error(w, "base 参数不合法", http.StatusBadRequest)
		return
	}
	rawRel := strings.TrimSpace(req.Path)
	if rawRel == "" || rawRel == "." {
		http.Error(w, "缺少文件路径", http.StatusBadRequest)
		return
	}
	th, found := loadThreadForFileBrowser(w, r, cfg, threadID)
	if !found {
		return
	}
	selected := resolveThreadFileScope(cfg, th, scope)
	if !selected.info.Available {
		http.Error(w, "目标目录不可用", http.StatusNotFound)
		return
	}
	anchorRoot := selected.realRoot
	if useBoundary {
		anchorRoot = selected.boundaryRoot
	}

	inspectSaveTarget := func() (realPath, cleanRel string, writable bool, reason string, status int, msg string) {
		realPath, cleanRel, status, msg = resolveThreadScopedPath(anchorRoot, rawRel)
		if status != 0 {
			return "", "", false, "", status, msg
		}
		if isSensitiveFileBrowserPath(selected.boundaryRoot, realPath) {
			return "", "", false, "", http.StatusForbidden, "禁止编辑敏感系统或凭据文件"
		}
		if hasSuperImageExtension(cleanRel) || hasSuperImageExtension(realPath) ||
			isKnownBinaryExtension(cleanRel) || isKnownBinaryExtension(realPath) {
			return "", "", false, "", http.StatusUnsupportedMediaType, "不支持编辑图片或二进制文件"
		}
		if !isSymlinkFreeScopedPath(anchorRoot, cleanRel, realPath) {
			return "", "", false, "", http.StatusForbidden, "不支持编辑符号链接文件"
		}
		linfo, lerr := os.Lstat(realPath)
		if lerr != nil {
			if os.IsNotExist(lerr) {
				return "", "", false, "", http.StatusNotFound, "文件不存在"
			}
			return "", "", false, "", http.StatusForbidden, "没有写入权限"
		}
		if linfo.Mode()&os.ModeSymlink != 0 {
			return "", "", false, "", http.StatusForbidden, "不支持编辑符号链接文件"
		}
		wOK, roReason := inspectScopedFileWritable(anchorRoot, cleanRel, realPath, linfo)
		if !wOK {
			code := http.StatusForbidden
			if !linfo.Mode().IsRegular() {
				code = http.StatusBadRequest
			}
			return "", "", false, "", code, roReason
		}
		return realPath, cleanRel, true, "", 0, ""
	}

	realPath, _, _, _, status, msg := inspectSaveTarget()
	if status != 0 {
		http.Error(w, msg, status)
		return
	}

	unlock := lockFilePath(realPath)
	defer unlock()

	realPathAfterLock, cleanRel, _, _, status, msg := inspectSaveTarget()
	if status != 0 {
		http.Error(w, msg, status)
		return
	}
	if realPathAfterLock != realPath {
		http.Error(w, "文件路径状态已变化，请刷新后重试", http.StatusConflict)
		return
	}

	newInfo, newVer, written := writeVerifiedTextFile(w, realPath, req.Version, newBytes, superFilePreviewMaxBytes, "文件内容超过 256 KB 限制")
	if !written {
		return
	}
	kindHint, ext, lang := superFileKindAndLang(newInfo.Name(), false)
	payload := map[string]any{
		"ok":         true,
		"thread_id":  threadID,
		"scope":      scope,
		"path":       cleanRel,
		"abs_path":   realPath,
		"base_dir":   filepath.Dir(realPath),
		"name":       newInfo.Name(),
		"ext":        ext,
		"kind":       kindHint,
		"size":       newInfo.Size(),
		"modified":   newInfo.ModTime().Format(time.RFC3339),
		"content":    *req.Content,
		"line_count": countTextLines(newBytes),
		"writable":   true,
		"version":    newVer,
	}
	if lang != "" {
		payload["lang"] = lang
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(payload)
}

// serveSuperThreadFileRaw serves GET /api/threads/{id}/raw?scope=cwd|artifacts&base=boundary&path=<rel>
// Strictly limited to sniffed raster images (PNG, JPEG, WebP, GIF) inside the
// thread's scoped root; SVG and non-image files are rejected.
func serveSuperThreadFileRaw(w http.ResponseWriter, r *http.Request, cfg Config, threadID string) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !superThreadIDPattern.MatchString(threadID) {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	scope, ok := parseThreadFileScope(q.Get("scope"))
	if !ok {
		http.Error(w, "scope 参数不合法", http.StatusBadRequest)
		return
	}
	useBoundary, baseOK := parseThreadFileBase(q.Get("base"))
	if !baseOK {
		http.Error(w, "base 参数不合法", http.StatusBadRequest)
		return
	}
	rawRel := strings.TrimSpace(q.Get("path"))
	if rawRel == "" || rawRel == "." {
		http.Error(w, "缺少图片路径", http.StatusBadRequest)
		return
	}
	th, found := loadThreadForFileBrowser(w, r, cfg, threadID)
	if !found {
		return
	}
	selected := resolveThreadFileScope(cfg, th, scope)
	if !selected.info.Available {
		http.Error(w, "目标目录不可用", http.StatusNotFound)
		return
	}

	anchorRoot := selected.realRoot
	if useBoundary {
		anchorRoot = selected.boundaryRoot
	}
	realPath, cleanRel, status, msg := resolveThreadScopedPath(anchorRoot, rawRel)
	if status != 0 {
		http.Error(w, msg, status)
		return
	}
	if isSensitiveFileBrowserPath(selected.boundaryRoot, realPath) {
		http.Error(w, "禁止访问敏感系统或凭据文件", http.StatusForbidden)
		return
	}
	if !hasSuperImageExtension(cleanRel) || !hasSuperImageExtension(realPath) {
		http.Error(w, "只支持预览 PNG、JPEG、WebP、GIF 图片", http.StatusUnsupportedMediaType)
		return
	}

	f, err := os.OpenFile(realPath, os.O_RDONLY|openNoFollowFlag, 0)
	if err != nil {
		if isSymlinkLoopErr(err) {
			http.Error(w, "图片路径超出允许目录范围", http.StatusForbidden)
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

	h.Set("Content-Type", contentType)
	h.Set("Cache-Control", superImageCacheTTL)
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	h.Set("ETag", fmt.Sprintf(`"%x-%x"`, info.ModTime().UnixNano(), info.Size()))
	http.ServeContent(w, r, "", info.ModTime(), io.NewSectionReader(f, 0, info.Size()))
}

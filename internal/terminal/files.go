package terminal

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	filePreviewLimit  = 256 << 10
	fileEditLimit     = filePreviewLimit
	fileEditBodyLimit = 1 << 20
)

type browserFile struct {
	Name      string    `json:"name"`
	Path      string    `json:"path"`
	Directory bool      `json:"directory"`
	Size      int64     `json:"size"`
	Modified  time.Time `json:"modified"`
}

type fileWriteRequest struct {
	Path    string  `json:"path"`
	Content *string `json:"content"`
	Version string  `json:"version"`
}

type pathLockEntry struct {
	mu   sync.Mutex
	refs int
}

var (
	fileWriteLocksMu sync.Mutex
	fileWriteLocks   = map[string]*pathLockEntry{}
)

func lockFilePath(path string) func() {
	fileWriteLocksMu.Lock()
	entry := fileWriteLocks[path]
	if entry == nil {
		entry = &pathLockEntry{}
		fileWriteLocks[path] = entry
	}
	entry.refs++
	fileWriteLocksMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		fileWriteLocksMu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(fileWriteLocks, path)
		}
		fileWriteLocksMu.Unlock()
	}
}

var knownBinaryExtensions = map[string]struct{}{
	".pdf": {}, ".doc": {}, ".docx": {}, ".xls": {}, ".xlsx": {}, ".ppt": {}, ".pptx": {},
	".odt": {}, ".ods": {}, ".odp": {}, ".epub": {},
	".png": {}, ".jpg": {}, ".jpeg": {}, ".gif": {}, ".webp": {}, ".bmp": {}, ".ico": {},
	".avif": {}, ".heic": {}, ".heif": {}, ".tif": {}, ".tiff": {}, ".psd": {},
	".mp3": {}, ".wav": {}, ".ogg": {}, ".flac": {}, ".aac": {}, ".m4a": {},
	".mp4": {}, ".mov": {}, ".webm": {}, ".mkv": {}, ".avi": {},
	".zip": {}, ".gz": {}, ".tgz": {}, ".tar": {}, ".bz2": {}, ".xz": {}, ".7z": {}, ".rar": {}, ".zst": {}, ".dmg": {}, ".iso": {},
	".bin": {}, ".exe": {}, ".dll": {}, ".so": {}, ".dylib": {}, ".a": {}, ".o": {}, ".obj": {},
	".wasm": {}, ".class": {}, ".jar": {}, ".pyc": {}, ".pyo": {},
	".woff": {}, ".woff2": {}, ".ttf": {}, ".otf": {}, ".eot": {},
	".sqlite": {}, ".sqlite3": {}, ".db": {},
}

func isKnownBinaryExtension(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	_, ok := knownBinaryExtensions[ext]
	return ok
}

// Matches WHATWG MIME sniffing binary-data bytes (plus NUL and DEL) across the full buffer.
func hasBinaryControlBytes(data []byte) bool {
	for _, b := range data {
		if b <= 0x08 || b == 0x0B || (b >= 0x0E && b <= 0x1A) || (b >= 0x1C && b <= 0x1F) || b == 0x7F {
			return true
		}
	}
	return false
}

func isTextData(data []byte, name string, contentType string) bool {
	if isKnownBinaryExtension(name) {
		return false
	}
	if !strings.HasPrefix(contentType, "text/") {
		return false
	}
	return utf8.Valid(data) && !bytes.ContainsRune(data, 0) && !hasBinaryControlBytes(data)
}

func fileVersion(info os.FileInfo, data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%d:%d:%x", info.Size(), info.ModTime().UnixNano(), sum[:16])
}

func fileBrowserPath(value string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if value == "" || value == "~" {
		return home, nil
	}
	if strings.HasPrefix(value, "~/") {
		value = filepath.Join(home, value[2:])
	}
	if !filepath.IsAbs(value) {
		value = filepath.Join(home, value)
	}
	return filepath.Clean(value), nil
}

func validateEditRawPath(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("文件路径不能为空")
	}
	if strings.ContainsRune(raw, 0) || strings.HasSuffix(raw, "/") {
		return "", errors.New("非法文件路径")
	}
	for _, segment := range strings.Split(raw, "/") {
		if segment == ".." || segment == "." {
			return "", errors.New("文件路径不允许包含相对路径段")
		}
	}
	resolved := raw
	if strings.HasPrefix(raw, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", errors.New("无法解析主目录")
		}
		resolved = filepath.Join(home, raw[2:])
	} else if !filepath.IsAbs(raw) {
		return "", errors.New("文件路径必须为绝对路径")
	}
	clean := filepath.Clean(resolved)
	if clean != resolved || clean == "/" {
		return "", errors.New("非法文件路径")
	}
	return clean, nil
}

func allowedRealPathMatch(cleanPath, realPath string) bool {
	if realPath == cleanPath {
		return true
	}
	bases := make([]string, 0, 4)
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		bases = append(bases, filepath.Clean(home))
	}
	if tmp := filepath.Clean(os.TempDir()); tmp != "" {
		bases = append(bases, tmp)
	}
	if runtime.GOOS == "darwin" {
		bases = append(bases, "/tmp", "/var")
	}
	for _, base := range bases {
		rel, err := filepath.Rel(base, cleanPath)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		realBase, err := filepath.EvalSymlinks(base)
		if err != nil {
			continue
		}
		if realPath == filepath.Join(realBase, rel) {
			return true
		}
	}
	return false
}

func inspectEditablePath(cleanPath string) (string, os.FileInfo, int, string) {
	lstat, err := os.Lstat(cleanPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil, http.StatusNotFound, "文件不存在"
		}
		if os.IsPermission(err) {
			return "", nil, http.StatusForbidden, "没有访问权限"
		}
		return "", nil, http.StatusInternalServerError, "无法访问文件"
	}
	if lstat.Mode()&os.ModeSymlink != 0 {
		return "", nil, http.StatusForbidden, "不支持编辑符号链接文件"
	}
	if !lstat.Mode().IsRegular() {
		return "", nil, http.StatusBadRequest, "只能编辑普通文件"
	}
	realPath, err := filepath.EvalSymlinks(cleanPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil, http.StatusNotFound, "文件不存在"
		}
		if os.IsPermission(err) {
			return "", nil, http.StatusForbidden, "没有访问权限"
		}
		return "", nil, http.StatusInternalServerError, "无法解析文件路径"
	}
	if !allowedRealPathMatch(cleanPath, realPath) {
		return "", nil, http.StatusForbidden, "不支持通过符号链接路径编辑文件"
	}
	return realPath, lstat, 0, ""
}

func isDirWritable(dir string) bool {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return false
	}
	if info.Mode().Perm()&0222 == 0 {
		return false
	}
	// W_OK | X_OK == 0x2 | 0x1 on POSIX (Linux and Darwin).
	return syscall.Access(dir, 0x3) == nil
}

func isFileEditableWritable(realPath string, info os.FileInfo) bool {
	if info.Mode().Perm()&0222 == 0 {
		return false
	}
	f, err := os.OpenFile(realPath, os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	_ = f.Close()
	return isDirWritable(filepath.Dir(realPath))
}

func fileBrowserError(w http.ResponseWriter, err error) {
	status, message := http.StatusInternalServerError, "无法读取文件"
	if os.IsNotExist(err) {
		status, message = http.StatusNotFound, "路径不存在"
	}
	if os.IsPermission(err) || errors.Is(err, syscall.EROFS) {
		status, message = http.StatusForbidden, "没有访问权限"
	}
	http.Error(w, message, status)
}

func fileWriteError(w http.ResponseWriter, err error) {
	status, message := http.StatusInternalServerError, "无法保存文件"
	switch {
	case errors.Is(err, syscall.ELOOP):
		status, message = http.StatusForbidden, "不支持编辑符号链接文件"
	case errors.Is(err, syscall.EISDIR):
		status, message = http.StatusBadRequest, "只能编辑普通文件"
	case os.IsNotExist(err):
		status, message = http.StatusNotFound, "文件不存在"
	case os.IsPermission(err) || errors.Is(err, syscall.EROFS):
		status, message = http.StatusForbidden, "没有写入权限"
	}
	http.Error(w, message, status)
}

// ServeFileBrowser handles /_herdr/files (browse, preview, atomic save) and
// /_herdr/download (attachment downloads). The browser has the same filesystem
// permissions as the terminal's OS user; downloads are attachments so remote
// HTML and scripts never execute in this origin.
func ServeFileBrowser(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path == "/_herdr/files" && r.Method == http.MethodPut {
		serveFileSave(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if r.URL.Path == "/_herdr/files" {
			w.Header().Set("Allow", "GET, HEAD, PUT")
		} else {
			w.Header().Set("Allow", "GET, HEAD")
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	path, err := fileBrowserPath(r.URL.Query().Get("path"))
	if err != nil {
		fileBrowserError(w, err)
		return
	}
	initialInfo, err := os.Stat(path)
	if err != nil {
		fileBrowserError(w, err)
		return
	}
	if !initialInfo.IsDir() && !initialInfo.Mode().IsRegular() {
		http.Error(w, "不支持访问此文件类型", http.StatusBadRequest)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		fileBrowserError(w, err)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		fileBrowserError(w, err)
		return
	}
	if r.URL.Path == "/_herdr/download" {
		if !info.Mode().IsRegular() {
			http.Error(w, "只能下载普通文件", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": info.Name()}))
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, info.Name(), info.ModTime(), f)
		return
	}
	result := map[string]any{"path": path, "parent": filepath.Dir(path), "name": info.Name(), "directory": info.IsDir(), "size": info.Size()}
	if info.IsDir() {
		entries, err := f.ReadDir(-1)
		if err != nil {
			fileBrowserError(w, err)
			return
		}
		files := make([]browserFile, 0, len(entries))
		for _, entry := range entries {
			entryPath := filepath.Join(path, entry.Name())
			entryInfo, err := os.Stat(entryPath)
			if err != nil {
				continue
			}
			files = append(files, browserFile{entry.Name(), entryPath, entryInfo.IsDir(), entryInfo.Size(), entryInfo.ModTime()})
		}
		sort.Slice(files, func(i, j int) bool {
			if files[i].Directory != files[j].Directory {
				return files[i].Directory
			}
			return strings.ToLower(files[i].Name) < strings.ToLower(files[j].Name)
		})
		result["entries"] = files
	} else if info.Mode().IsRegular() {
		data, err := io.ReadAll(io.LimitReader(f, filePreviewLimit+4))
		if err != nil {
			fileBrowserError(w, err)
			return
		}
		contentType := http.DetectContentType(data)
		result["contentType"] = contentType
		result["modified"] = info.ModTime()
		truncated := len(data) > filePreviewLimit
		if truncated {
			data = data[:filePreviewLimit]
			for len(data) > 0 && !utf8.Valid(data) && len(data) > filePreviewLimit-4 {
				data = data[:len(data)-1]
			}
		}
		textOK := isTextData(data, info.Name(), contentType)
		if textOK {
			result["text"] = string(data)
		}
		result["truncated"] = truncated
		editable := false
		if textOK && !truncated {
			realPath, lstat, status, _ := inspectEditablePath(path)
			if status != 0 {
				if status == http.StatusForbidden {
					result["editReason"] = "符号链接，不可编辑"
				}
			} else if !isFileEditableWritable(realPath, lstat) {
				result["editReason"] = "只读，不可编辑"
			} else {
				editable = true
				result["version"] = fileVersion(info, data)
			}
		}
		result["editable"] = editable
	} else {
		http.Error(w, "不支持预览此文件类型", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if r.Method != http.MethodHead {
		_ = json.NewEncoder(w).Encode(result)
	}
}

func serveFileSave(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		http.Error(w, "跨站请求已被拒绝", http.StatusForbidden)
		return
	}
	if fetchSite := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); fetchSite != "" &&
		!strings.EqualFold(fetchSite, "same-origin") &&
		!strings.EqualFold(fetchSite, "none") {
		http.Error(w, "跨站请求已被拒绝", http.StatusForbidden)
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, "application/json") {
		http.Error(w, "请求格式必须为 JSON", http.StatusUnsupportedMediaType)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, fileEditBodyLimit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var req fileWriteRequest
	if err := decoder.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "保存内容超过 256 KB 限制", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "请求参数无效", http.StatusBadRequest)
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		http.Error(w, "请求参数无效", http.StatusBadRequest)
		return
	}
	if req.Content == nil {
		http.Error(w, "缺少文件内容", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Version) == "" {
		http.Error(w, "缺少文件版本标识，请刷新后重试", http.StatusPreconditionRequired)
		return
	}

	cleanPath, err := validateEditRawPath(req.Path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	newBytes := []byte(*req.Content)
	if len(newBytes) > fileEditLimit {
		http.Error(w, "保存内容超过 256 KB 限制", http.StatusRequestEntityTooLarge)
		return
	}
	if !utf8.Valid(newBytes) || bytes.ContainsRune(newBytes, 0) || hasBinaryControlBytes(newBytes) {
		http.Error(w, "仅支持保存纯文本内容", http.StatusBadRequest)
		return
	}

	realPath, _, status, msg := inspectEditablePath(cleanPath)
	if status != 0 {
		http.Error(w, msg, status)
		return
	}

	unlock := lockFilePath(realPath)
	defer unlock()

	// Re-verify after acquiring per-path lock.
	realPathAfterLock, _, status, msg := inspectEditablePath(cleanPath)
	if status != 0 {
		http.Error(w, msg, status)
		return
	}
	if realPathAfterLock != realPath {
		http.Error(w, "文件路径状态已变化，请刷新后重试", http.StatusConflict)
		return
	}

	f, err := os.OpenFile(realPath, os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if err != nil {
		fileWriteError(w, err)
		return
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		fileWriteError(w, err)
		return
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		http.Error(w, "只能编辑普通文件", http.StatusBadRequest)
		return
	}
	if info.Mode().Perm()&0222 == 0 {
		_ = f.Close()
		http.Error(w, "文件为只读，没有写入权限", http.StatusForbidden)
		return
	}
	dir := filepath.Dir(realPath)
	if !isDirWritable(dir) {
		_ = f.Close()
		http.Error(w, "目录为只读，没有写入权限", http.StatusForbidden)
		return
	}
	if info.Size() > fileEditLimit {
		_ = f.Close()
		http.Error(w, "文件超过 256 KB，不支持在线编辑", http.StatusRequestEntityTooLarge)
		return
	}
	existing, err := io.ReadAll(io.LimitReader(f, fileEditLimit+1))
	_ = f.Close()
	if err != nil {
		fileWriteError(w, err)
		return
	}
	if len(existing) > fileEditLimit {
		http.Error(w, "文件超过 256 KB，不支持在线编辑", http.StatusRequestEntityTooLarge)
		return
	}
	existingType := http.DetectContentType(existing)
	if !isTextData(existing, info.Name(), existingType) {
		http.Error(w, "仅支持编辑纯文本文件", http.StatusUnsupportedMediaType)
		return
	}
	if !isTextData(newBytes, info.Name(), http.DetectContentType(newBytes)) {
		http.Error(w, "仅支持保存纯文本内容", http.StatusBadRequest)
		return
	}

	if fileVersion(info, existing) != req.Version {
		http.Error(w, "文件已被其他进程修改，请刷新后重试", http.StatusConflict)
		return
	}

	tmp, err := os.CreateTemp(dir, ".herdr-edit-*.tmp")
	if err != nil {
		fileWriteError(w, err)
		return
	}
	tmpPath := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		_ = tmp.Close()
		fileWriteError(w, err)
		return
	}
	if _, err := tmp.Write(newBytes); err != nil {
		_ = tmp.Close()
		fileWriteError(w, err)
		return
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		fileWriteError(w, err)
		return
	}
	if err := tmp.Close(); err != nil {
		fileWriteError(w, err)
		return
	}

	// Re-check target immediately before atomic rename to catch concurrent external changes.
	afterLstat, err := os.Lstat(realPath)
	if err != nil {
		fileWriteError(w, err)
		return
	}
	if afterLstat.Mode()&os.ModeSymlink != 0 {
		http.Error(w, "不支持编辑符号链接文件", http.StatusForbidden)
		return
	}
	if !afterLstat.Mode().IsRegular() || !os.SameFile(info, afterLstat) ||
		!afterLstat.ModTime().Equal(info.ModTime()) || afterLstat.Size() != info.Size() {
		http.Error(w, "文件已被其他进程修改，请刷新后重试", http.StatusConflict)
		return
	}

	if err := os.Rename(tmpPath, realPath); err != nil {
		fileWriteError(w, err)
		return
	}
	renamed = true

	newInfo, err := os.Lstat(realPath)
	if err != nil {
		fileWriteError(w, err)
		return
	}
	newContentType := http.DetectContentType(newBytes)
	result := map[string]any{
		"path":        cleanPath,
		"parent":      filepath.Dir(cleanPath),
		"name":        newInfo.Name(),
		"directory":   false,
		"size":        newInfo.Size(),
		"modified":    newInfo.ModTime(),
		"contentType": newContentType,
		"text":        *req.Content,
		"truncated":   false,
		"editable":    true,
		"version":     fileVersion(newInfo, newBytes),
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(result)
}

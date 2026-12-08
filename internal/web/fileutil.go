package web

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
	"strings"
	"sync"
	"unicode/utf8"
)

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

// hasBinaryControlBytes matches WHATWG MIME sniffing binary-data bytes (plus NUL and DEL) across the full buffer.
func hasBinaryControlBytes(data []byte) bool {
	for _, b := range data {
		if b <= 0x08 || b == 0x0B || (b >= 0x0E && b <= 0x1A) || (b >= 0x1C && b <= 0x1F) || b == 0x7F {
			return true
		}
	}
	return false
}

func fileVersion(info os.FileInfo, data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%d:%d:%x", info.Size(), info.ModTime().UnixNano(), sum[:16])
}

func isDirWritable(dir string) bool {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return false
	}
	if info.Mode().Perm()&0222 == 0 {
		return false
	}
	return accessDirWritable(dir)
}

func isFileEditableWritable(realPath string, info os.FileInfo) bool {
	if info.Mode().Perm()&0222 == 0 {
		return false
	}
	f, err := os.OpenFile(realPath, os.O_RDWR|openNoFollowFlag, 0)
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
	if os.IsPermission(err) || isReadOnlyFSErr(err) {
		status, message = http.StatusForbidden, "没有访问权限"
	}
	http.Error(w, message, status)
}

func fileWriteError(w http.ResponseWriter, err error) {
	status, message := http.StatusInternalServerError, "无法保存文件"
	switch {
	case isSymlinkLoopErr(err):
		status, message = http.StatusForbidden, "不支持编辑符号链接文件"
	case isDirErr(err):
		status, message = http.StatusBadRequest, "只能编辑普通文件"
	case os.IsNotExist(err):
		status, message = http.StatusNotFound, "文件不存在"
	case os.IsPermission(err) || isReadOnlyFSErr(err):
		status, message = http.StatusForbidden, "没有写入权限"
	}
	http.Error(w, message, status)
}

func countTextLines(data []byte) int {
	if len(data) == 0 {
		return 0
	}
	lineCount := bytes.Count(data, []byte("\n")) + 1
	if data[len(data)-1] == '\n' {
		lineCount--
	}
	return lineCount
}

func decodeJSONWriteBody(w http.ResponseWriter, r *http.Request, maxBodyBytes int64, tooLargeMsg string, dst any) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, "application/json") {
		http.Error(w, "请求格式必须为 JSON", http.StatusUnsupportedMediaType)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, tooLargeMsg, http.StatusRequestEntityTooLarge)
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

func validateTextFileWritePayload(content *string, version string, maxBytes int, tooLargeMsg string) ([]byte, int, string) {
	if content == nil {
		return nil, http.StatusBadRequest, "缺少文件内容"
	}
	if strings.TrimSpace(version) == "" {
		return nil, http.StatusPreconditionRequired, "缺少文件版本标识，请刷新后重试"
	}
	newBytes := []byte(*content)
	if len(newBytes) > maxBytes {
		return nil, http.StatusRequestEntityTooLarge, tooLargeMsg
	}
	if !utf8.Valid(newBytes) || bytes.ContainsRune(newBytes, 0) || hasBinaryControlBytes(newBytes) {
		return nil, http.StatusBadRequest, "仅支持保存纯文本内容"
	}
	return newBytes, 0, ""
}

func writeVerifiedTextFile(w http.ResponseWriter, realPath, reqVersion string, newBytes []byte, maxBytes int, tooLargeMsg string) (os.FileInfo, string, bool) {
	f, err := os.OpenFile(realPath, os.O_RDWR|openNoFollowFlag, 0)
	if err != nil {
		fileWriteError(w, err)
		return nil, "", false
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		fileWriteError(w, err)
		return nil, "", false
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		http.Error(w, "只能编辑普通文本文件", http.StatusBadRequest)
		return nil, "", false
	}
	if info.Mode().Perm()&0222 == 0 {
		_ = f.Close()
		http.Error(w, "文件为只读，没有写入权限", http.StatusForbidden)
		return nil, "", false
	}
	dir := filepath.Dir(realPath)
	if !isDirWritable(dir) {
		_ = f.Close()
		http.Error(w, "目录为只读，没有写入权限", http.StatusForbidden)
		return nil, "", false
	}
	if isKnownBinaryExtension(info.Name()) {
		_ = f.Close()
		http.Error(w, "不支持编辑二进制文件", http.StatusUnsupportedMediaType)
		return nil, "", false
	}
	if info.Size() > int64(maxBytes) {
		_ = f.Close()
		http.Error(w, tooLargeMsg, http.StatusRequestEntityTooLarge)
		return nil, "", false
	}
	existing, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)+1))
	_ = f.Close()
	if err != nil {
		fileWriteError(w, err)
		return nil, "", false
	}
	if len(existing) > maxBytes {
		http.Error(w, tooLargeMsg, http.StatusRequestEntityTooLarge)
		return nil, "", false
	}
	if !utf8.Valid(existing) || bytes.ContainsRune(existing, 0) || hasBinaryControlBytes(existing) {
		http.Error(w, "仅支持编辑纯文本文件", http.StatusUnsupportedMediaType)
		return nil, "", false
	}
	if fileVersion(info, existing) != reqVersion {
		http.Error(w, "文件已被其他进程修改，请刷新后重试", http.StatusConflict)
		return nil, "", false
	}

	tmp, err := os.CreateTemp(dir, ".herdr-super-edit-*.tmp")
	if err != nil {
		fileWriteError(w, err)
		return nil, "", false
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
		return nil, "", false
	}
	if _, err := tmp.Write(newBytes); err != nil {
		_ = tmp.Close()
		fileWriteError(w, err)
		return nil, "", false
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		fileWriteError(w, err)
		return nil, "", false
	}
	if err := tmp.Close(); err != nil {
		fileWriteError(w, err)
		return nil, "", false
	}

	// Re-check target immediately before atomic rename to catch concurrent external changes.
	afterLstat, err := os.Lstat(realPath)
	if err != nil {
		fileWriteError(w, err)
		return nil, "", false
	}
	if afterLstat.Mode()&os.ModeSymlink != 0 {
		http.Error(w, "不支持编辑符号链接文件", http.StatusForbidden)
		return nil, "", false
	}
	if !afterLstat.Mode().IsRegular() || !os.SameFile(info, afterLstat) ||
		!afterLstat.ModTime().Equal(info.ModTime()) || afterLstat.Size() != info.Size() {
		http.Error(w, "文件已被其他进程修改，请刷新后重试", http.StatusConflict)
		return nil, "", false
	}

	if err := os.Rename(tmpPath, realPath); err != nil {
		fileWriteError(w, err)
		return nil, "", false
	}
	renamed = true

	newInfo, err := os.Lstat(realPath)
	if err != nil {
		fileWriteError(w, err)
		return nil, "", false
	}
	return newInfo, fileVersion(newInfo, newBytes), true
}

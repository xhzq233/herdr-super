package web

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

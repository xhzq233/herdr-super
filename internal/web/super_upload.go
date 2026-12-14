package web

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	// superUploadMaxFiles caps how many files one board message carries.
	superUploadMaxFiles = 9
	// superUploadAlt is the alt text of every image line a message gets.
	superUploadAlt = "图片"

	superUploadTmpPrefix   = ".upload-"
	superUploadTmpSuffix   = ".tmp"
	superUploadTmpMaxAge   = time.Hour
	superUploadCleanupFreq = time.Hour
)

var lastSuperUploadTmpCleanup atomic.Int64

type superUploadErrTrackReader struct {
	r   io.Reader
	err error
}

func (t *superUploadErrTrackReader) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		t.err = err
	}
	return n, err
}

func maybeCleanupStaleSuperUploadTemps(dir string, now time.Time) {
	nowNano := now.UnixNano()
	last := lastSuperUploadTmpCleanup.Load()
	if last != 0 && nowNano-last < int64(superUploadCleanupFreq) {
		return
	}
	if !lastSuperUploadTmpCleanup.CompareAndSwap(last, nowNano) {
		return
	}
	cleanupStaleSuperUploadTemps(dir, now, superUploadTmpMaxAge)
}

func cleanupStaleSuperUploadTemps(dir string, now time.Time, maxAge time.Duration) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := now.Add(-maxAge)
	for _, de := range entries {
		name := de.Name()
		if !strings.HasPrefix(name, superUploadTmpPrefix) || !strings.HasSuffix(name, superUploadTmpSuffix) {
			continue
		}
		if de.IsDir() || de.Type()&os.ModeSymlink != 0 {
			continue
		}
		info, err := de.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

// The extension an upload is saved under follows its sniffed type, never
// the client's file name.
var superImageExtByType = map[string]string{
	"image/png":  ".png",
	"image/jpeg": ".jpg",
	"image/webp": ".webp",
	"image/gif":  ".gif",
}

// superSameSite refuses cross-site writes the way every board write does.
func superSameSite(w http.ResponseWriter, r *http.Request) bool {
	if !sameOrigin(r) {
		http.Error(w, "跨站请求已被拒绝", http.StatusForbidden)
		return false
	}
	if fetchSite := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); fetchSite != "" &&
		!strings.EqualFold(fetchSite, "same-origin") &&
		!strings.EqualFold(fetchSite, "none") {
		http.Error(w, "跨站请求已被拒绝", http.StatusForbidden)
		return false
	}
	return true
}

// Keep the generated prefix. Only a bounded, Markdown-safe display name
// may follow it, never client directories or control characters.
var uploadUnsafe = regexp.MustCompile(`[^\pL\pN._-]+`)
var uploadFileName = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[0-9a-f]{16}-file-([\pL\pN._-]+)$`)

func cleanUploadName(header string) string {
	name, err := url.PathUnescape(header)
	if err != nil || !utf8.ValidString(name) {
		return ""
	}
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.Trim(uploadUnsafe.ReplaceAllString(name, "_"), "._-")
	for len(name) > 180 {
		_, n := utf8.DecodeRuneInString(name)
		name = name[n:]
	}
	return name
}

// Images retain sniffed extensions. Other attachments require an explicit
// filename and a non-form octet-stream request.
func serveSuperUpload(w http.ResponseWriter, r *http.Request, cfg Config) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !superSameSite(w, r) {
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	mediaType = strings.ToLower(mediaType)
	if err != nil || (!strings.HasPrefix(mediaType, "image/") && mediaType != "application/octet-stream") {
		http.Error(w, "请直接上传文件", http.StatusUnsupportedMediaType)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, superImageMaxBytes)
	var header [superImageSniffBytes]byte
	n, readErr := io.ReadFull(r.Body, header[:])
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		var maxErr *http.MaxBytesError
		if errors.As(readErr, &maxErr) {
			http.Error(w, "文件超过 20 MB 限制", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "文件没有传完整", http.StatusBadRequest)
		return
	}
	if n == 0 {
		http.Error(w, "没有收到文件", http.StatusBadRequest)
		return
	}
	kind := http.DetectContentType(header[:n])
	ext, ok := superImageExtByType[kind]
	if !ok && mediaType == "application/octet-stream" {
		if name := cleanUploadName(r.Header.Get("X-Super-Filename")); name != "" && !hasSuperImageExtension(name) {
			ext, ok = "-file-"+name, true
			kind = "application/octet-stream"
		}
	}
	if !ok {
		http.Error(w, "只支持 PNG、JPEG、WebP、GIF 图片", http.StatusUnsupportedMediaType)
		return
	}

	if cfg.UploadDir == "" || !filepath.IsAbs(cfg.UploadDir) {
		http.Error(w, "保存文件失败", http.StatusInternalServerError)
		return
	}
	cleanDir := filepath.Clean(cfg.UploadDir)
	if err := os.MkdirAll(cleanDir, 0o700); err != nil {
		http.Error(w, "保存文件失败", http.StatusInternalServerError)
		return
	}

	tmp, err := os.CreateTemp(cleanDir, superUploadTmpPrefix+"*"+superUploadTmpSuffix)
	if err != nil {
		http.Error(w, "保存文件失败", http.StatusInternalServerError)
		return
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
		http.Error(w, "保存文件失败", http.StatusInternalServerError)
		return
	}

	var src io.Reader = bytes.NewReader(header[:n])
	var tr *superUploadErrTrackReader
	if readErr == nil {
		tr = &superUploadErrTrackReader{r: r.Body}
		src = io.MultiReader(src, tr)
	}
	written, copyErr := io.Copy(tmp, src)
	closeErr := tmp.Close()
	if copyErr != nil {
		if tr != nil && tr.err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(tr.err, &maxErr) {
				http.Error(w, "文件超过 20 MB 限制", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "文件没有传完整", http.StatusBadRequest)
			return
		}
		http.Error(w, "保存文件失败", http.StatusInternalServerError)
		return
	}
	if closeErr != nil {
		http.Error(w, "保存文件失败", http.StatusInternalServerError)
		return
	}

	// Previewable through the same whitelist the board reads with, or gone.
	if _, status, _ := resolveAllowedSuperPath(tmpPath, cfg.imageRoots(), "文件"); status != 0 {
		http.Error(w, "上传目录不在看板可预览的目录内", http.StatusInternalServerError)
		return
	}

	random := make([]byte, 8)
	if _, err := rand.Read(random); err != nil {
		http.Error(w, "保存文件失败", http.StatusInternalServerError)
		return
	}
	name := time.Now().Format("20060102-150405") + "-" + hex.EncodeToString(random) + ext
	finalPath := filepath.Join(cleanDir, name)
	if err := os.Rename(tmpPath, finalPath); err != nil {
		http.Error(w, "保存文件失败", http.StatusInternalServerError)
		return
	}
	renamed = true

	maybeCleanupStaleSuperUploadTemps(cleanDir, time.Now())

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":    true,
		"path":  finalPath,
		"type":  kind,
		"bytes": written,
	})
}

// The legacy images field contains ordered attachment paths. Both reply
// and retry deliver the same absolute paths via the message body.
func validSuperMessageBody(w http.ResponseWriter, cfg Config, rawText string, files []string, noun string) (string, bool) {
	text := strings.TrimSpace(rawText)
	if text == "" && len(files) == 0 {
		http.Error(w, noun+"不能为空", http.StatusBadRequest)
		return "", false
	}
	if text != "" {
		var ok bool
		if text, ok = validSuperMessageText(w, text, noun); !ok {
			return "", false
		}
	}
	if len(files) > superUploadMaxFiles {
		http.Error(w, fmt.Sprintf("一条消息最多 %d 个文件", superUploadMaxFiles), http.StatusBadRequest)
		return "", false
	}
	lines := make([]string, 0, len(files))
	seen := make(map[string]bool, len(files))
	for _, raw := range files {
		path, msg := checkSuperUploadedFile(cfg, raw)
		if msg != "" {
			http.Error(w, msg, http.StatusBadRequest)
			return "", false
		}
		if seen[path] {
			continue
		}
		seen[path] = true
		if name := uploadFileName.FindStringSubmatch(filepath.Base(path)); name != nil {
			lines = append(lines, "["+name[1]+"]("+path+")")
		} else {
			lines = append(lines, "!["+superUploadAlt+"]("+path+")")
		}
	}
	if len(lines) == 0 {
		return text, true
	}
	if text == "" {
		return strings.Join(lines, "\n"), true
	}
	return text + "\n\n" + strings.Join(lines, "\n"), true
}

// checkSuperUploadedFile accepts only a file the board uploaded: an exact
// absolute path directly inside UploadDir (symlinks resolved on both sides),
// a regular file within the size limit, previewable through the
// whitelist. It returns the path as given, or a reason.
func checkSuperUploadedFile(cfg Config, raw string) (string, string) {
	const bad = "文件无效，请重新上传"
	path := strings.TrimSpace(raw)
	if path == "" || !utf8.ValidString(path) || strings.ContainsAny(path, "\x00\r\n()<>[] \t") ||
		!filepath.IsAbs(path) || filepath.Clean(path) != path || (!hasSuperImageExtension(path) && !uploadFileName.MatchString(filepath.Base(path))) {
		return "", bad
	}
	dir := filepath.Clean(cfg.UploadDir)
	if cfg.UploadDir == "" || filepath.Dir(path) != dir {
		return "", "只能附带在看板上传的文件"
	}
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", "文件不存在或已被删除"
	}
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", "文件不存在或已被删除"
	}
	if filepath.Dir(realPath) != filepath.Clean(realDir) || filepath.Base(realPath) != filepath.Base(path) {
		return "", "只能附带在看板上传的文件"
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > superImageMaxBytes {
		return "", bad
	}
	if _, status, _ := resolveAllowedSuperPath(path, cfg.imageRoots(), "文件"); status != 0 {
		return "", "只能附带在看板上传的文件"
	}
	return path, ""
}

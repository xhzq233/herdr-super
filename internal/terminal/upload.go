package terminal

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// ServeFileUpload handles POST /_herdr/file and /_herdr/image uploads for the
// terminal toolbar. Files remain available after a server restart so agents can
// read sent paths.
func ServeFileUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !sameOrigin(r) {
		http.Error(w, "cross-origin request denied", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 20<<20)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "File exceeds 20 MB or could not be read", http.StatusRequestEntityTooLarge)
		return
	}
	name := filepath.Base(strings.ReplaceAll(r.URL.Query().Get("name"), "\\", "/"))
	if name == "." || name == "/" || name == "" {
		name = "attachment"
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		http.Error(w, "File storage unavailable", http.StatusInternalServerError)
		return
	}
	dir := filepath.Join(cache, "herdr-tty", "files")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		http.Error(w, "File storage unavailable", http.StatusInternalServerError)
		return
	}
	uploadDir, err := os.MkdirTemp(dir, "upload-")
	if err != nil {
		http.Error(w, "File storage unavailable", http.StatusInternalServerError)
		return
	}
	f, err := os.OpenFile(filepath.Join(uploadDir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		http.Error(w, "File storage unavailable", http.StatusInternalServerError)
		return
	}
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		_ = os.RemoveAll(uploadDir)
		http.Error(w, "File could not be saved", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"path": f.Name()})
}

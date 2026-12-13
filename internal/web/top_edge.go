package web

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

// Decode into a closed schema and re-encode it. Never log the request body,
// headers, URL, DOM text, input values, or browser identifiers.
type edgeSample struct {
	At       int64      `json:"at"`
	Event    string     `json:"event"`
	Viewport [2]float64 `json:"viewport"`
	Visual   [5]float64 `json:"visual"`
	Scroll   [4]float64 `json:"scroll"`
	Shell    [4]float64 `json:"shell"`
	Header   [4]float64 `json:"header"`
	Edge     [4]float64 `json:"edge"`
	Color    string     `json:"color"`
	Opacity  float64    `json:"opacity"`
	Clip     string     `json:"clip"`
	Keyboard bool       `json:"keyboard"`
	Editing  bool       `json:"editing"`
	Hidden   bool       `json:"hidden"`
	Portrait bool       `json:"portrait"`
}

type edgeReport struct {
	Build   string       `json:"build"`
	Samples []edgeSample `json:"samples"`
}

var (
	edgeBuild    = regexp.MustCompile(`^[0-9a-f]{12}-[0-9a-f]{12}$`)
	edgeColor    = regexp.MustCompile(`^rgba?\([0-9., /%]{5,64}\)$`)
	edgeFilename = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}\.[0-9]{9}Z-[a-f0-9]{8}\.json$`)
	edgeWriteMu  sync.Mutex
)

func (report edgeReport) valid() bool {
	n := len(report.Samples)
	if !edgeBuild.MatchString(report.Build) || n == 0 || n > 640 || report.Samples[n-1].Event != "submit" {
		return false
	}
	start := report.Samples[0].At
	prev := start
	for _, s := range report.Samples {
		if start <= 0 || s.At < prev || s.At-start > 120000 || !edgeColor.MatchString(s.Color) || s.Opacity < 0 || s.Opacity > 1 {
			return false
		}
		prev = s.At
		switch s.Clip {
		case "text", "content-box", "border-box", "padding-box":
		default:
			return false
		}
		switch s.Event {
		case "load", "show", "restore", "hide", "visible", "hidden", "rotate", "resize", "pan", "scroll", "focus", "blur", "layout", "theme", "press", "submit":
		default:
			return false
		}
	}
	return true
}

func serveTopEdgeDiagnostic(w http.ResponseWriter, r *http.Request, cfg Config) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var report edgeReport
	if !decodeSuperWriteLimited(w, r, &report, "诊断记录", 512<<10) {
		return
	}
	if !report.valid() {
		http.Error(w, "无效的诊断记录", http.StatusBadRequest)
		return
	}
	id, err := storeEdgeReport(cfg.SuperHome, report)
	if err != nil {
		http.Error(w, "无法保存诊断记录", http.StatusInternalServerError)
		return
	}
	writeSuperActionJSON(w, r, http.StatusCreated, map[string]string{"id": id})
}

func storeEdgeReport(home string, report edgeReport) (string, error) {
	if home == "" {
		return "", os.ErrInvalid
	}
	dir := filepath.Join(home, "jobs", "top-edge")
	edgeWriteMu.Lock()
	defer edgeWriteMu.Unlock()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(suffix[:])
	name := time.Now().UTC().Format("20060102T150405.000000000Z") + "-" + id + ".json"
	f, err := os.CreateTemp(dir, ".capture-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(report)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, name)); err != nil {
		return "", err
	}
	// ReadDir is sorted by UTC receipt time. Only prune our own reports.
	entries, _ := os.ReadDir(dir)
	kept := 0
	for i := len(entries) - 1; i >= 0; i-- {
		entry := entries[i]
		if entry.Name() == name || !entry.Type().IsRegular() || !edgeFilename.MatchString(entry.Name()) {
			continue
		}
		kept++
		if kept >= 20 {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
	return id, nil
}

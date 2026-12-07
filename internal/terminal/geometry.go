package terminal

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// GeometryReportPath is the helper route for optional viewport geometry diagnostics.
const GeometryReportPath = "/_herdr/geometry"

// Deliberately accept dimensions only: no terminal contents, input or URLs.
type geometryEvent struct {
	At        int64      `json:"at"`
	Event     string     `json:"event"`
	Hidden    bool       `json:"hidden"`
	DPR       float64    `json:"dpr"`
	Viewport  [5]float64 `json:"viewport"`
	Window    [2]int     `json:"window"`
	Grid      [2]int     `json:"grid"`
	Font      float64    `json:"font"`
	Container [4]float64 `json:"container"`
	Screen    [2]float64 `json:"screen"`
	Canvas    [4]float64 `json:"canvas"`
}

type geometryReport struct {
	Client string          `json:"client"`
	Events []geometryEvent `json:"events"`
}

// ServeGeometryReport logs validated client-side viewport geometry batches.
func ServeGeometryReport(writer http.ResponseWriter, request *http.Request, output io.Writer) {
	if output == nil {
		output = io.Discard
	}
	writer.Header().Set("Cache-Control", "no-store")
	if request.Method != http.MethodPost {
		writer.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !sameOrigin(request) || request.Header.Get("Origin") == "" {
		http.Error(writer, "cross-origin request denied", http.StatusForbidden)
		return
	}
	request.Body = http.MaxBytesReader(writer, request.Body, 16<<10)
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	var report geometryReport
	if err := decoder.Decode(&report); err != nil || len(report.Events) == 0 || len(report.Events) > 24 || len(report.Client) == 0 || len(report.Client) > 32 || strings.IndexFunc(report.Client, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-')
	}) >= 0 {
		http.Error(writer, "invalid geometry report", http.StatusBadRequest)
		return
	}
	if decoder.Decode(new(any)) != io.EOF {
		http.Error(writer, "invalid geometry report", http.StatusBadRequest)
		return
	}
	for _, event := range report.Events {
		switch event.Event {
		case "load", "resize", "viewport", "scroll", "visibility", "pageshow", "pagehide", "focus", "blur", "grid", "settled":
		default:
			http.Error(writer, "invalid geometry event", http.StatusBadRequest)
			return
		}
	}
	encoded, _ := json.Marshal(report)
	fmt.Fprintf(output, "%s terminal-geometry %s\n", time.Now().UTC().Format(time.RFC3339Nano), encoded)
	writer.WriteHeader(http.StatusNoContent)
}

package terminal

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"
)

// ClientEventPath is the helper route for structured browser lifecycle events.
const ClientEventPath = "/_herdr/client-event"

// Things the page does on its own that the server never sees otherwise: the
// terminal reloading itself, or board restoration telemetry. A known event name
// and a short token only, never content.
type clientEvent struct {
	Event  string `json:"event"`
	Detail string `json:"detail,omitempty"`
}

var clientEventDetail = regexp.MustCompile(`^[a-z0-9.-]{0,48}$`)

func knownClientEvent(name string) bool {
	switch name {
	case "terminal-reload", "super-restore", "super-discard":
		return true
	}
	return false
}

// ServeClientEvent writes one "client-event" line to the server log.
func ServeClientEvent(w http.ResponseWriter, r *http.Request, output io.Writer) {
	if output == nil {
		output = io.Discard
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !sameOrigin(r) || r.Header.Get("Origin") == "" {
		http.Error(w, "cross-origin request denied", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var event clientEvent
	if err := decoder.Decode(&event); err != nil || decoder.Decode(new(any)) != io.EOF ||
		!knownClientEvent(event.Event) || !clientEventDetail.MatchString(event.Detail) {
		http.Error(w, "invalid client event", http.StatusBadRequest)
		return
	}
	encoded, _ := json.Marshal(event)
	fmt.Fprintf(output, "%s client-event %s\n", time.Now().UTC().Format(time.RFC3339Nano), encoded)
	w.WriteHeader(http.StatusNoContent)
}

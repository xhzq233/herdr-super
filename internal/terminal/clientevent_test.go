package terminal

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientEventsRequireSameOriginAndValidSchema(t *testing.T) {
	var output bytes.Buffer
	h := NewHandler(http.NotFoundHandler(), Config{Stderr: &output})
	valid := `{"event":"terminal-reload","detail":"stalled-9s"}`
	for _, tc := range []struct {
		name, method, origin, payload string
		status                        int
		logged                        string
	}{
		{"cross-origin", http.MethodPost, "http://other.test", valid, http.StatusForbidden, ""},
		{"missing-origin", http.MethodPost, "", valid, http.StatusForbidden, ""},
		{"get", http.MethodGet, "http://terminal.test", "", http.StatusMethodNotAllowed, ""},
		{"unknown-event", http.MethodPost, "http://terminal.test", `{"event":"keylog"}`, http.StatusBadRequest, ""},
		{"unknown-field", http.MethodPost, "http://terminal.test", `{"event":"super-restore","text":"private"}`, http.StatusBadRequest, ""},
		{"free-text-detail", http.MethodPost, "http://terminal.test", `{"event":"super-restore","detail":"Hello World"}`, http.StatusBadRequest, ""},
		{"long-detail", http.MethodPost, "http://terminal.test", `{"event":"super-restore","detail":"` + strings.Repeat("a", 49) + `"}`, http.StatusBadRequest, ""},
		{"oversized", http.MethodPost, "http://terminal.test", `{"event":"super-restore","detail":"` + strings.Repeat("a", 2<<10) + `"}`, http.StatusBadRequest, ""},
		{"trailing-payload", http.MethodPost, "http://terminal.test", valid + `{}`, http.StatusBadRequest, ""},
		{"valid", http.MethodPost, "http://terminal.test", valid, http.StatusNoContent, ` client-event {"event":"terminal-reload","detail":"stalled-9s"}`},
		{"no-detail", http.MethodPost, "http://terminal.test", `{"event":"super-discard"}`, http.StatusNoContent, ` client-event {"event":"super-discard"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output.Reset()
			request := httptest.NewRequest(tc.method, "http://terminal.test"+ClientEventPath, strings.NewReader(tc.payload))
			if tc.origin != "" {
				request.Header.Set("Origin", tc.origin)
			}
			response := httptest.NewRecorder()
			if !h.ServeHelper(response, request) {
				t.Fatal("ServeHelper did not handle ClientEventPath")
			}
			if response.Code != tc.status {
				t.Fatalf("status=%d, want %d (%s)", response.Code, tc.status, response.Body)
			}
			if tc.logged == "" {
				if output.Len() != 0 {
					t.Fatalf("rejected event was logged: %s", &output)
				}
				return
			}
			if line := output.String(); !strings.HasSuffix(line, tc.logged+"\n") || strings.Count(line, "\n") != 1 {
				t.Fatalf("log line = %q, want one line ending in %q", line, tc.logged)
			}
		})
	}
}

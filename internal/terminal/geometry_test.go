package terminal

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGeometryReportsRequireSameOriginAndValidSchema(t *testing.T) {
	var output bytes.Buffer
	h := NewHandler(http.NotFoundHandler(), Config{Stderr: &output})
	body := `{"client":"pwa-123","events":[{"event":"visibility","grid":[168,57],"hidden":false}]}`
	for _, tc := range []struct {
		name, method, origin, payload string
		status                        int
	}{
		{"get-not-allowed", http.MethodGet, "http://terminal.test", "", http.StatusMethodNotAllowed},
		{"cross-origin", http.MethodPost, "http://other.test", body, http.StatusForbidden},
		{"missing-origin", http.MethodPost, "", body, http.StatusForbidden},
		{"content-not-accepted", http.MethodPost, "http://terminal.test", `{"client":"pwa-123","events":[{"event":"grid","text":"private"}]}`, http.StatusBadRequest},
		{"oversized", http.MethodPost, "http://terminal.test", `{"client":"` + strings.Repeat("a", 20<<10) + `"}`, http.StatusBadRequest},
		{"trailing-payload", http.MethodPost, "http://terminal.test", body + `{}`, http.StatusBadRequest},
		{"valid", http.MethodPost, "http://terminal.test", body, http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output.Reset()
			request := httptest.NewRequest(tc.method, "http://terminal.test"+GeometryReportPath, strings.NewReader(tc.payload))
			if tc.origin != "" {
				request.Header.Set("Origin", tc.origin)
			}
			response := httptest.NewRecorder()
			if !h.ServeHelper(response, request) {
				t.Fatal("ServeHelper did not handle GeometryReportPath")
			}
			if response.Code != tc.status {
				t.Fatalf("status=%d, want %d", response.Code, tc.status)
			}
			if tc.status == http.StatusNoContent {
				if !strings.Contains(output.String(), `"grid":[168,57]`) {
					t.Fatalf("missing dimensions: %s", &output)
				}
			} else if output.Len() != 0 {
				t.Fatal("rejected report was logged")
			}
		})
	}
}

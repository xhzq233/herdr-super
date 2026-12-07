package terminal

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestTabDirectorySelectsFocusedPaneAndLiveDirectory(t *testing.T) {
	other, shell, foreground := t.TempDir(), t.TempDir(), t.TempDir()
	data, _ := json.Marshal(map[string]any{"result": map[string]any{"snapshot": map[string]any{
		"focused_pane_id": "w2:p7",
		"panes": []map[string]string{
			{"pane_id": "w1:p1", "tab_id": "w1:t1", "cwd": other},
			{"pane_id": "w2:p7", "tab_id": "w2:t3", "cwd": shell, "foreground_cwd": foreground},
		},
	}}})
	got, err := directoryFromSnapshot(data)
	if err != nil || got.Path != foreground || got.TabID != "w2:t3" || got.PaneID != "w2:p7" {
		t.Fatalf("wrong focused directory: %+v %v", got, err)
	}
	if err := os.Remove(foreground); err != nil {
		t.Fatal(err)
	}
	got, err = directoryFromSnapshot(data)
	if err != nil || got.Path != shell {
		t.Fatalf("shell cwd fallback failed: %+v %v", got, err)
	}
}

func TestTabDirectoryDoesNotGuessAnotherPane(t *testing.T) {
	for _, data := range []string{
		`{"error":{"code":"unavailable"}}`,
		`{"result":{"snapshot":{"focused_pane_id":"missing","panes":[{"pane_id":"other","cwd":"/"}]}}}`,
	} {
		if got, err := directoryFromSnapshot([]byte(data)); err == nil {
			t.Fatalf("guessed directory: %+v", got)
		}
	}
}

func TestTabDirectoryEndpointUsesConfiguredSession(t *testing.T) {
	dir := t.TempDir()
	data, _ := json.Marshal(map[string]any{"result": map[string]any{"snapshot": map[string]any{
		"focused_pane_id": "w1:p2",
		"panes":           []map[string]string{{"pane_id": "w1:p2", "tab_id": "w1:t2", "cwd": dir}},
	}}})
	fixture := filepath.Join(dir, "snapshot.json")
	if err := os.WriteFile(fixture, data, 0o600); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(dir, "herdr")
	script := "#!/bin/sh\n[ \"$1\" = --session ] && [ \"$2\" = web-test ] && [ \"$3\" = api ] && [ \"$4\" = snapshot ] || exit 1\ncat \"$(dirname \"$0\")/snapshot.json\"\n"
	if err := os.WriteFile(helper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	h := NewHandler(http.NotFoundHandler(), Config{Herdr: helper, Session: "web-test"})

	// POST is rejected with 405.
	postRec := httptest.NewRecorder()
	if !h.ServeHelper(postRec, httptest.NewRequest(http.MethodPost, "/_herdr/cwd", nil)) {
		t.Fatal("ServeHelper did not handle /_herdr/cwd")
	}
	if postRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /_herdr/cwd status = %d, want 405", postRec.Code)
	}

	// GET returns the focused pane directory.
	rec := httptest.NewRecorder()
	if !h.ServeHelper(rec, httptest.NewRequest(http.MethodGet, "/_herdr/cwd", nil)) {
		t.Fatal("ServeHelper did not handle /_herdr/cwd")
	}
	var got tabDirectory
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || got.Path != dir {
		t.Fatalf("cwd request failed: %d %+v", rec.Code, got)
	}
}

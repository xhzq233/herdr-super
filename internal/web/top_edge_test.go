package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTopEdgeSubmission(t *testing.T) {
	env, post := newSuperWriteHarness(t, func(cfg *Config) { cfg.BasePath = "/_super" })
	const target = "/_super/api/diagnostics/top-edge"
	const sample = `{"at":123456789,"event":"submit","edge":[0,0,1366,12],"color":"rgb(245, 246, 248)","clip":"content-box","opacity":1}`
	const valid = `{"build":"0123456789ab-fedcba987654","samples":[` + sample + `]}`
	req := httptest.NewRequest(http.MethodPost, testOrigin+target, strings.NewReader(valid))
	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatal(rec.Code)
	}
	if got := post(target, valid, map[string]string{"Origin": "https://other.example", "Sec-Fetch-Site": "cross-site"}); got.Code != http.StatusForbidden {
		t.Fatal(got.Code)
	}
	for _, bad := range []string{
		strings.Replace(valid, "submit", "draft", 1),
		strings.Replace(valid, `"edge":`, `"input":"secret","edge":`, 1),
		strings.Replace(valid, "rgb(245, 246, 248)", "secret", 1),
		strings.Replace(valid, "0123456789ab", "secret", 1),
		strings.Replace(valid, sample, strings.Replace(sample, "123456789", "123336788", 1)+","+sample, 1),
	} {
		if got := post(target, bad, nil); got.Code != http.StatusBadRequest {
			t.Fatalf("accepted invalid report: %d", got.Code)
		}
	}
	dir := filepath.Join(env.superHome, "jobs", "top-edge")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("unexpected diagnostic storage before valid submission")
	}
	var reply struct {
		ID string `json:"id"`
	}
	for i := 0; i < 21; i++ {
		got := post(target, valid, nil)
		if got.Code != http.StatusCreated || json.Unmarshal(got.Body.Bytes(), &reply) != nil || len(reply.ID) != 8 {
			t.Fatal(got.Code, got.Body.String())
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 20 {
		t.Fatalf("retained %d: %v", len(entries), err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*-"+reply.ID+".json"))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	info, err := os.Stat(files[0])
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	data, err := os.ReadFile(files[0])
	var report edgeReport
	if err != nil || json.Unmarshal(data, &report) != nil || !report.valid() || report.Samples[0].Edge[2] != 1366 {
		t.Fatal("cannot read validated capture")
	}
}

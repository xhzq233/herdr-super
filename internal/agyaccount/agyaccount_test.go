package agyaccount

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func newTestManager(t *testing.T) (*Manager, string) {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	cliDir := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(filepath.Join(cliDir, "accounts"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		CLIDir:      cliDir,
		AGYBin:      "agy",
		Home:        home,
		ExecTimeout: 5 * time.Second,
		Now:         func() time.Time { return time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC) },
		RunningChecker: func(string) ([]int, bool) { return nil, false },
	}
	return New(cfg), cliDir
}

func writeToken(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSlotValidation(t *testing.T) {
	for _, bad := range []string{"", "a/b", "../x", "a b", strings.Repeat("a", 65), "a\x00b"} {
		if SlotNamePattern.MatchString(bad) {
			t.Fatalf("expected %q to be invalid", bad)
		}
	}
	for _, good := range []string{"a", "s221", "shin_01", "x.y-z", strings.Repeat("a", 64)} {
		if !SlotNamePattern.MatchString(good) {
			t.Fatalf("expected %q to be valid", good)
		}
	}
}

func TestListSwitchSaveRemoveLifecycle(t *testing.T) {
	mgr, cliDir := newTestManager(t)
	accounts := filepath.Join(cliDir, "accounts")

	writeToken(t, filepath.Join(cliDir, ActiveTokenName), "token-zeta-live")
	writeToken(t, filepath.Join(accounts, "zeta.token"), "token-zeta-saved")
	writeToken(t, filepath.Join(accounts, "beta.token"), "token-beta")
	writeToken(t, filepath.Join(accounts, CurrentFileName), "zeta\n")

	listed, err := mgr.List()
	if err != nil {
		t.Fatal(err)
	}
	if listed.Current != "zeta" || !listed.Configured {
		t.Fatalf("unexpected list: %+v", listed)
	}
	if len(listed.Slots) != 2 || !listed.Slots[1].Active || listed.Slots[0].Name != "beta" {
		t.Fatalf("slots not sorted/current: %+v", listed.Slots)
	}

	// Switch to beta: current zeta token must be synced back first.
	res, err := mgr.Switch(context.Background(), "beta", false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Previous != "zeta" || res.Current != "beta" {
		t.Fatalf("bad switch result: %+v", res)
	}
	got, err := os.ReadFile(filepath.Join(accounts, "zeta.token"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "token-zeta-live" {
		t.Fatalf("current token not synced back: %q", got)
	}
	active, err := os.ReadFile(filepath.Join(cliDir, ActiveTokenName))
	if err != nil {
		t.Fatal(err)
	}
	if string(active) != "token-beta" {
		t.Fatalf("active token not installed: %q", active)
	}
	current, _ := os.ReadFile(filepath.Join(accounts, CurrentFileName))
	if strings.TrimSpace(string(current)) != "beta" {
		t.Fatalf("current marker = %q", current)
	}

	// Switching to same slot syncs again and reports Already.
	res2, err := mgr.Switch(context.Background(), "beta", false)
	if err != nil || !res2.Already {
		t.Fatalf("same-slot switch: %+v err=%v", res2, err)
	}

	// Save live token as a new slot; save marks it current (matching agy-switch).
	if _, err := mgr.Save("gamma"); err != nil {
		t.Fatal(err)
	}
	saved, _ := os.ReadFile(filepath.Join(accounts, "gamma.token"))
	if string(saved) != "token-beta" {
		t.Fatalf("save copied wrong token: %q", saved)
	}

	// Cannot remove the active slot (gamma after save).
	if err := mgr.Remove("gamma"); !errors.Is(err, ErrActiveSlot) {
		t.Fatalf("remove active err = %v", err)
	}
	// beta is now inactive and can be removed.
	if err := mgr.Remove("beta"); err != nil {
		t.Fatalf("remove inactive: %v", err)
	}
	if _, err := os.Stat(filepath.Join(accounts, "beta.token")); !os.IsNotExist(err) {
		t.Fatal("beta token still present")
	}
	// Missing slot / invalid name.
	if _, err := mgr.Switch(context.Background(), "nope", false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing switch err=%v", err)
	}
	if _, err := mgr.Switch(context.Background(), "../x", false); !errors.Is(err, ErrInvalidName) {
		t.Fatalf("invalid switch err=%v", err)
	}
}

func TestSwitchRefusesRunningWithoutForce(t *testing.T) {
	mgr, cliDir := newTestManager(t)
	mgr.cfg.RunningChecker = func(string) ([]int, bool) { return []int{1234}, true }
	writeToken(t, filepath.Join(cliDir, ActiveTokenName), "live")
	writeToken(t, filepath.Join(cliDir, "accounts", "a.token"), "a")

	_, err := mgr.Switch(context.Background(), "a", false)
	var running *RunningError
	if !errors.As(err, &running) || len(running.PIDs) != 1 {
		t.Fatalf("expected RunningError, got %v", err)
	}
	if _, err := mgr.Switch(context.Background(), "a", true); err != nil {
		t.Fatalf("force switch failed: %v", err)
	}
}

func TestNewSlotClearsActiveToken(t *testing.T) {
	mgr, cliDir := newTestManager(t)
	writeToken(t, filepath.Join(cliDir, ActiveTokenName), "live-token")
	writeToken(t, filepath.Join(cliDir, "accounts", "old.token"), "old")
	writeToken(t, filepath.Join(cliDir, "accounts", CurrentFileName), "old\n")

	if _, err := mgr.NewSlot(context.Background(), "fresh", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cliDir, ActiveTokenName)); !os.IsNotExist(err) {
		t.Fatal("active token should be removed for new sign-in")
	}
	if got, _ := os.ReadFile(filepath.Join(cliDir, "accounts", "old.token")); string(got) != "live-token" {
		t.Fatalf("old slot not synced: %q", got)
	}
	if mgr.Current() != "fresh" {
		t.Fatalf("current=%q", mgr.Current())
	}
}

func TestToggleRequiresTwoSlots(t *testing.T) {
	mgr, cliDir := newTestManager(t)
	writeToken(t, filepath.Join(cliDir, "accounts", "a.token"), "a")
	writeToken(t, filepath.Join(cliDir, "accounts", CurrentFileName), "a\n")
	if _, err := mgr.Toggle(context.Background(), false); err == nil {
		t.Fatal("toggle with one slot should fail")
	}
	writeToken(t, filepath.Join(cliDir, "accounts", "b.token"), "b")
	res, err := mgr.Toggle(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Current != "b" {
		t.Fatalf("toggle current=%s", res.Current)
	}
}

type fakeRunner struct {
	out    []byte
	err    error
	env    []string
	dir    string
	args   []string
}

func (f *fakeRunner) Run() error { return f.err }
func (f *fakeRunner) Output() ([]byte, error) {
	f.args = nil
	return f.out, f.err
}
func (f *fakeRunner) SetEnv(env []string) { f.env = env }
func (f *fakeRunner) SetDir(dir string) { f.dir = dir }

func TestQueryUsageAndCacheMapping(t *testing.T) {
	mgr, cliDir := newTestManager(t)
	writeToken(t, filepath.Join(cliDir, ActiveTokenName), "live-zeta")
	writeToken(t, filepath.Join(cliDir, "accounts", "zeta.token"), "zeta-token")
	writeToken(t, filepath.Join(cliDir, "accounts", "beta.token"), "beta-token")
	writeToken(t, filepath.Join(cliDir, "accounts", CurrentFileName), "zeta\n")

	canned := `{"status":"SUCCESS","command":{"data":{"groups":[
		{"name":"Gemini Models","buckets":[
			{"id":"gemini-5h","window":"5h","remaining_fraction":0.5,"reset_time":"2026-12-11T05:36:47Z"},
			{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.01268,"reset_time":"2026-12-13T00:30:28Z"}]},
		{"name":"Claude and GPT models","buckets":[
			{"id":"3p-5h","window":"5h","remaining_fraction":1},
			{"id":"3p-weekly","window":"weekly","remaining_fraction":0.5,"reset_time":"2026-12-17T02:21:53Z"}]}
	]}}}`
	mgr.cfg.CommandContext = func(_ context.Context, _ string, args ...string) commandRunner {
		return &fakeRunner{out: []byte(canned), args: args}
	}

	results, err := mgr.QueryUsage(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("results=%d", len(results))
	}
	var zeta *UsageResult
	for i := range results {
		if results[i].Slot == "zeta" {
			zeta = &results[i]
		}
	}
	if zeta == nil || !zeta.OK {
		t.Fatalf("zeta result: %+v", zeta)
	}
	if len(zeta.Groups) != 2 || zeta.Groups[0].Pool != "gemini" || zeta.Groups[1].Pool != "tp" {
		t.Fatalf("groups: %+v", zeta.Groups)
	}
	var g5 *Bucket
	for i := range zeta.Groups[0].Buckets {
		if zeta.Groups[0].Buckets[i].Window == "5h" {
			g5 = &zeta.Groups[0].Buckets[i]
		}
	}
	if g5 == nil || g5.RemainingPct == nil || *g5.RemainingPct != 50 {
		t.Fatalf("5h bucket: %+v", g5)
	}
	if g5.ResetText != "12-11 13:36" {
		t.Fatalf("reset text=%q", g5.ResetText)
	}

	cache := BuildQuotaCache(results, "zeta", time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC))
	if cache == nil || len(cache.Slots) != 2 {
		t.Fatalf("cache: %+v", cache)
	}
	var zetaSlot *QuotaSlot
	for i := range cache.Slots {
		if cache.Slots[i].Slot == "zeta" {
			zetaSlot = &cache.Slots[i]
		}
	}
	if zetaSlot == nil || !zetaSlot.Active || zetaSlot.Gemini5hPct == nil || *zetaSlot.Gemini5hPct != 50 {
		t.Fatalf("zeta slot cache: %+v", zetaSlot)
	}
	if zetaSlot.GeminiWeekReset != "12-13 08:30" {
		t.Fatalf("week reset=%q", zetaSlot.GeminiWeekReset)
	}
	if zetaSlot.TpWeekPct == nil || *zetaSlot.TpWeekPct != 50 {
		t.Fatalf("tp week=%+v", zetaSlot)
	}

	// Cache round-trip through the file schema.
	cachePath := filepath.Join(t.TempDir(), "quota-cache.json")
	if err := WriteQuotaCache(cachePath, cache); err != nil {
		t.Fatal(err)
	}
	read, err := ReadQuotaCache(cachePath)
	if err != nil || len(read.Slots) != 2 || read.UpdatedAt != "2026-12-11T02:00:00Z" {
		t.Fatalf("read cache: %+v err=%v", read, err)
	}
}

func TestMergeRefreshKeepsPreviousOnError(t *testing.T) {
	prev := &QuotaCache{Slots: []QuotaSlot{{Slot: "a", Gemini5hPct: floatPtr(80)}}}
	fresh := &QuotaCache{Slots: []QuotaSlot{{Slot: "b", Gemini5hPct: floatPtr(10)}}}
	results := []UsageResult{
		{Slot: "a", OK: false, Error: "boom"},
		{Slot: "b", OK: true},
	}
	merged := MergeRefresh(prev, fresh, results, "")
	if len(merged.Slots) != 2 {
		t.Fatalf("merged slots=%+v", merged.Slots)
	}
	for _, s := range merged.Slots {
		if s.Slot == "a" && (s.Gemini5hPct == nil || *s.Gemini5hPct != 80) {
			t.Fatalf("previous metrics lost: %+v", s)
		}
	}

	// Single-slot refresh preserves other slots.
	one := MergeRefresh(prev, &QuotaCache{Slots: []QuotaSlot{{Slot: "a", Gemini5hPct: floatPtr(12)}}},
		[]UsageResult{{Slot: "a", OK: true}}, "a")
	if len(one.Slots) != 1 || *one.Slots[0].Gemini5hPct != 12 {
		t.Fatalf("single merge: %+v", one.Slots)
	}
}

func floatPtr(v float64) *float64 { return &v }

func TestFormatResetCST(t *testing.T) {
	cases := map[string]string{
		"2026-12-13T00:30:28Z": "12-13 08:30",
		"2026-12-11T05:36:47Z": "12-11 13:36",
		"":                     "",
		"not-a-time":          "",
	}
	for in, want := range cases {
		if got := FormatResetCST(in); got != want {
			t.Fatalf("FormatResetCST(%q)=%q want %q", in, got, want)
		}
	}
}

func TestQueryUsageRetriesFailedSlot(t *testing.T) {
	mgr, cliDir := newTestManager(t)
	writeToken(t, filepath.Join(cliDir, ActiveTokenName), "live-zeta")
	writeToken(t, filepath.Join(cliDir, "accounts", "zeta.token"), "zeta-token")
	writeToken(t, filepath.Join(cliDir, "accounts", CurrentFileName), "zeta\n")

	calls := 0
	mgr.cfg.CommandContext = func(_ context.Context, _ string, _ ...string) commandRunner {
		calls++
		if calls == 1 {
			return &fakeRunner{err: errors.New("temporary contention")}
		}
		return &fakeRunner{out: []byte(`{"status":"SUCCESS","command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":0.9}]}]}}}`)}
	}

	results, err := mgr.QueryUsage(context.Background(), "zeta")
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || !results[0].OK {
		t.Fatalf("retry should recover: %+v", results)
	}
	if calls != 2 {
		t.Fatalf("expected first wave + one retry, got %d calls", calls)
	}
}

func TestQueryUsageFiltersMissingSlot(t *testing.T) {
	mgr, _ := newTestManager(t)
	_, err := mgr.QueryUsage(context.Background(), "ghost")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err=%v", err)
	}
}

func TestDefaultConfigPaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix path assumptions")
	}
	home := filepath.Join(t.TempDir(), "testhome")
	cfg := DefaultConfig(home, "agy").WithDefaults()
	wantCLIDir := filepath.Join(home, ".gemini", "antigravity-cli")
	if cfg.CLIDir != wantCLIDir {
		t.Fatalf("cli dir=%s want %s", cfg.CLIDir, wantCLIDir)
	}
	if cfg.AccountsDir != filepath.Join(wantCLIDir, "accounts") {
		t.Fatalf("accounts=%s", cfg.AccountsDir)
	}
	if cfg.ActiveToken != filepath.Join(wantCLIDir, "antigravity-oauth-token") {
		t.Fatalf("active=%s", cfg.ActiveToken)
	}
}

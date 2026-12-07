package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func offlineDiscoveryConfig(t *testing.T) Config {
	t.Helper()
	tmp := t.TempDir()
	return Config{
		SuperHome:            filepath.Join(tmp, "super"),
		ClaudeHome:           filepath.Join(tmp, "empty-claude-home"),
		ClaudeBinaryPath:     filepath.Join(tmp, "missing-claude-bin"),
		ClaudeConfigJSONPath: filepath.Join(tmp, "missing-claude.json"),
		AgyModelsExec: func(context.Context) ([]byte, error) {
			return nil, errors.New("agy offline in unit test")
		},
		ClaudeHelpExec: func(context.Context) ([]byte, error) {
			return nil, errors.New("claude offline in unit test")
		},
	}
}

func TestParseAgyModelsOutput(t *testing.T) {
	raw := strings.Join([]string{
		"",
		"\x1b[?25l⠋ Fetching available models...\r\x1b[2K",
		"Fetching available models...",
		"Available models:",
		"MODEL\tDISPLAY NAME",
		"Error: transient notice",
		"Warning: ignored notice",
		"\x1b[?25l⠙ Fetching...\r\x1b[2K\x1b[32malpha-pro-high\x1b[0m\t\x1b[1mAlpha Pro (High)\x1b[0m\r",
		"alpha-pro-xhigh\tAlpha Pro (XHigh)\r",
		"alpha-pro-medium   Alpha Pro (Medium)",
		"alpha-pro-low\tAlpha Pro (Low)",
		"alpha-pro-high\tAlpha Pro (High)", // duplicate should be ignored
		"beta-core-medium\tBeta Core (Medium)",
		"beta-core-high\tBeta Core (High)",
		"beta-core-low\tBeta Core (Low)",
		"router-alpha\tRouter (Alpha)",
		"gamma-solo-max   Gamma Solo (Max)",
		"custom-standalone   Custom Standalone 2.0",
		"single-token-no-name",
		"-invalid-leading-dash   Bad Model",
		"",
	}, "\n")

	got := parseAgyModelsOutput([]byte(raw))
	if len(got) != 5 {
		t.Fatalf("parsed %d models, want 5: %+v", len(got), got)
	}

	// 1. alpha-pro: 4-tier suffix family, default = first-listed ("high"), canonical order.
	if got[0].ID != "alpha-pro" || got[0].Name != "Alpha Pro" || got[0].EffortMode != "model_suffix" ||
		got[0].DefaultEffort != "high" || got[0].Section != "main" || got[0].Source != "cli" {
		t.Fatalf("got[0]=%+v", got[0])
	}
	wantAlphaEfforts := []string{"low", "medium", "high", "xhigh"}
	if !reflect.DeepEqual(got[0].Efforts, wantAlphaEfforts) {
		t.Fatalf("alpha-pro efforts=%v, want %v", got[0].Efforts, wantAlphaEfforts)
	}
	wantAlphaVariants := map[string]string{
		"low":    "alpha-pro-low",
		"medium": "alpha-pro-medium",
		"high":   "alpha-pro-high",
		"xhigh":  "alpha-pro-xhigh",
	}
	if !reflect.DeepEqual(got[0].Variants, wantAlphaVariants) {
		t.Fatalf("alpha-pro variants=%v, want %v", got[0].Variants, wantAlphaVariants)
	}

	// 2. beta-core: 3-tier suffix family ONLY (no xhigh/max), default = "medium".
	if got[1].ID != "beta-core" || got[1].Name != "Beta Core" || got[1].EffortMode != "model_suffix" ||
		got[1].DefaultEffort != "medium" {
		t.Fatalf("got[1]=%+v", got[1])
	}
	wantBetaEfforts := []string{"low", "medium", "high"}
	if !reflect.DeepEqual(got[1].Efforts, wantBetaEfforts) {
		t.Fatalf("beta-core efforts=%v, want %v", got[1].Efforts, wantBetaEfforts)
	}

	// 3. router-alpha: standalone model whose parenthesized suffix is NOT an effort token.
	if got[2].ID != "router-alpha" || got[2].Name != "Router (Alpha)" || got[2].EffortMode != "none" ||
		got[2].Efforts == nil || len(got[2].Efforts) != 0 || len(got[2].Variants) != 0 {
		t.Fatalf("got[2]=%+v", got[2])
	}

	// 4. gamma-solo: single-variant suffix family keeps model_suffix + variants.
	if got[3].ID != "gamma-solo" || got[3].Name != "Gamma Solo" || got[3].EffortMode != "model_suffix" ||
		got[3].DefaultEffort != "max" || !reflect.DeepEqual(got[3].Efforts, []string{"max"}) ||
		got[3].Variants["max"] != "gamma-solo-max" {
		t.Fatalf("got[3]=%+v", got[3])
	}

	// 5. custom-standalone: plain standalone model.
	if got[4].ID != "custom-standalone" || got[4].Name != "Custom Standalone 2.0" || got[4].EffortMode != "none" {
		t.Fatalf("got[4]=%+v", got[4])
	}
}

func makeSyntheticEmbeddedCatalogJS(version int) string {
	return fmt.Sprintf(
		`var cat={schema_version:1,version:%d,surfaces:{cc:{model_selector_config:[{id:"cc",models:[`+
			`{id:"claude-tier-a",name:"Tier A",short_name:"TierA",description:"Primary model",section:"main",capabilities:{images:!0,pdf:!1},thinking:{type:"adaptive",effort_options:[{id:"low",name:"Low"},{id:"medium",name:"Medium"}]},runtime:{family:"tier-a",effort_levels:["low","medium","high","xhigh","max"],default_effort:"medium"}},`+
			`{id:"claude-tier-b",name:"Tier B",short_name:"TierB",section:"main",runtime:{family:"tier-b",effort_levels:["low","medium","high","max"],default_effort:"high"}},`+
			`{id:"claude-legacy-a",name:"Legacy A",short_name:"LegacyA",section:"overflow",thinking:{type:"none"},runtime:{family:"legacy"}},`+
			`{id:"claude-thinking-only",name:"Thinking Fallback",short_name:"ThinkFB",section:"overflow",thinking:{effort_options:[{id:"low",name:"Low"},{id:"high",name:"High"}]},runtime:{family:"tier-c",default_effort:"high"}}`+
			`]}],provider_alias_targets:{'tier-a':{default:"claude-tier-a",per_provider:{cloud:"alt-a"}},'tier-b':{default:"claude-tier-b"}}}}};`+
			`var schema={provider_alias_targets:helperFn(x(),y())};`,
		version,
	)
}

func TestScanClaudeBinaryEmbeddedCatalogStreamingBoundaries(t *testing.T) {
	payload := []byte(makeSyntheticEmbeddedCatalogJS(7123))
	markerOffset := bytes.Index(payload, []byte("model_selector_config"))
	aliasOffset := bytes.Index(payload, []byte("provider_alias_targets"))
	if markerOffset < 0 || aliasOffset < 0 {
		t.Fatalf("invalid synthetic payload")
	}

	cases := []struct {
		name      string
		prefixLen int
	}{
		{
			name:      "small file single chunk",
			prefixLen: 1024,
		},
		{
			name:      "marker split directly across 2MiB chunk boundary",
			prefixLen: claudeScanChunkSize - markerOffset - 10,
		},
		{
			name:      "models array spanning across 2MiB chunk boundary",
			prefixLen: claudeScanChunkSize - markerOffset - 80,
		},
		{
			name:      "provider_alias_targets spanning across 2MiB chunk boundary",
			prefixLen: claudeScanChunkSize - aliasOffset - 12,
		},
		{
			name:      "beyond 4MiB third chunk",
			prefixLen: 2*claudeScanChunkSize + 5000,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			binPath := filepath.Join(t.TempDir(), "fake-claude.bin")
			f, err := os.Create(binPath)
			if err != nil {
				t.Fatal(err)
			}
			// Write deterministic non-matching filler bytes up to prefixLen.
			filler := bytes.Repeat([]byte("X"), 64*1024)
			rem := tc.prefixLen
			for rem > 0 {
				chunk := len(filler)
				if rem < chunk {
					chunk = rem
				}
				if _, err := f.Write(filler[:chunk]); err != nil {
					t.Fatal(err)
				}
				rem -= chunk
			}
			if _, err := f.Write(payload); err != nil {
				t.Fatal(err)
			}
			if _, err := f.Write(bytes.Repeat([]byte("Z"), 8192)); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}

			cat, found := scanClaudeBinaryEmbeddedCatalog(context.Background(), binPath)
			if !found {
				t.Fatalf("expected embedded catalog to be found")
			}
			if cat.Source != "cli" {
				t.Fatalf("source=%q, want cli", cat.Source)
			}
			if cat.CatalogVersion != 7123 {
				t.Fatalf("catalog_version=%d, want 7123 (must ignore schema_version:1)", cat.CatalogVersion)
			}
			if len(cat.Models) != 4 {
				t.Fatalf("models len=%d, want 4: %+v", len(cat.Models), cat.Models)
			}

			// Model 0: 5-level main model with alias from provider_alias_targets
			m0 := cat.Models[0]
			if m0.ID != "claude-tier-a" || m0.Name != "Tier A" || m0.ShortName != "TierA" ||
				m0.Family != "tier-a" || m0.Section != "main" || m0.EffortMode != "flag" ||
				m0.DefaultEffort != "medium" ||
				!reflect.DeepEqual(m0.Efforts, []string{"low", "medium", "high", "xhigh", "max"}) ||
				!reflect.DeepEqual(m0.Aliases, []string{"tier-a"}) {
				t.Fatalf("m0=%+v", m0)
			}

			// Model 1: 4-level main model without xhigh
			m1 := cat.Models[1]
			if m1.ID != "claude-tier-b" || m1.EffortMode != "flag" || m1.DefaultEffort != "high" ||
				!reflect.DeepEqual(m1.Efforts, []string{"low", "medium", "high", "max"}) ||
				!reflect.DeepEqual(m1.Aliases, []string{"tier-b"}) {
				t.Fatalf("m1=%+v", m1)
			}

			// Model 2: 0-level overflow model -> effort_mode = "none"
			m2 := cat.Models[2]
			if m2.ID != "claude-legacy-a" || m2.Section != "overflow" || m2.EffortMode != "none" ||
				m2.Efforts == nil || len(m2.Efforts) != 0 || m2.DefaultEffort != "" {
				t.Fatalf("m2=%+v", m2)
			}

			// Model 3: thinking.effort_options fallback
			m3 := cat.Models[3]
			if m3.ID != "claude-thinking-only" || m3.Section != "overflow" || m3.EffortMode != "flag" ||
				m3.DefaultEffort != "high" || !reflect.DeepEqual(m3.Efforts, []string{"low", "high"}) {
				t.Fatalf("m3=%+v", m3)
			}
		})
	}
}

func TestScanClaudeBinaryJSONQuotedAndMultiSurface(t *testing.T) {
	// Verify JSON-quoted syntax, whitespace, non-cc surface skipped, and second entry id:"cc" matched.
	doc := `{"schema_version": 2, "version": 8050, "surfaces": {"cc": {
		"model_selector_config": [
			{"id": "other", "models": [{"id": "ignored-model", "name": "Ignored"}]},
			{"id": "cc", "models": [
				{"id": "claude-tier-a", "name": "Tier A", "section": "main", "runtime": {"family": "tier-a", "effort_levels": ["low", "high"], "default_effort": "high"}}
			]}
		],
		"provider_alias_targets": {"primary": {"default": "claude-tier-a"}}
	}}}`
	binPath := filepath.Join(t.TempDir(), "json-style-claude.js")
	if err := os.WriteFile(binPath, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	cat, ok := scanClaudeBinaryEmbeddedCatalog(context.Background(), binPath)
	if !ok {
		t.Fatalf("expected JSON-quoted cc catalog to parse")
	}
	if cat.CatalogVersion != 8050 || len(cat.Models) != 1 || cat.Models[0].ID != "claude-tier-a" {
		t.Fatalf("unexpected cat: %+v", cat)
	}
	if !reflect.DeepEqual(cat.Models[0].Aliases, []string{"primary", "tier-a"}) {
		t.Fatalf("aliases=%v, want [primary tier-a]", cat.Models[0].Aliases)
	}
}

func writePublishedCatalogFixture(t *testing.T, claudeHome, filename string, version int, models []map[string]any) string {
	t.Helper()
	dir := filepath.Join(claudeHome, "cache", "model-catalog")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{
		"document": map[string]any{
			"version": version,
			"surfaces": map[string]any{
				"cc": map[string]any{
					"model_selector_config": []map[string]any{
						{
							"id":     "cc",
							"models": models,
						},
					},
				},
			},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, filename)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestClaudeCatalogVersionPrecedenceAndAdditionalOptionsMerge(t *testing.T) {
	t.Run("embedded binary higher version wins over published json, floor skipped, additionalModelOptionsCache merged", func(t *testing.T) {
		cfg := offlineDiscoveryConfig(t)
		// Write published-floor.json with huge version (MUST be skipped!)
		writePublishedCatalogFixture(t, cfg.ClaudeHome, "published-floor.json", 999999, []map[string]any{
			{"id": "floor-ignored", "name": "Floor Ignored", "section": "main"},
		})
		// Write two published-*.json files: v4000 and v5000 (v5000 wins among published)
		writePublishedCatalogFixture(t, cfg.ClaudeHome, "published-old.json", 4000, []map[string]any{
			{"id": "claude-old", "name": "Old", "section": "main"},
		})
		writePublishedCatalogFixture(t, cfg.ClaudeHome, "published-mid.json", 5000, []map[string]any{
			{
				"id": "claude-tier-a", "name": "Tier A (Published)", "section": "main",
				"runtime": map[string]any{"family": "tier-a", "effort_levels": []string{"low", "high"}, "default_effort": "low"},
			},
		})
		// Write synthetic embedded binary with HIGHER version 7200
		binPath := filepath.Join(t.TempDir(), "claude-bin")
		if err := os.WriteFile(binPath, []byte(makeSyntheticEmbeddedCatalogJS(7200)), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg.ClaudeBinaryPath = binPath

		// Write ~/.claude.json with unrelated keys + additionalModelOptionsCache
		claudeJSONPath := filepath.Join(t.TempDir(), "claude.json")
		claudeJSON := `{
			"unrelatedTop": {"nested": [1, 2, 3], "secret_placeholder": "never-read"},
			"additionalModelOptionsCache": [
				{
					"value": "claude-tier-a[1m]",
					"label": "Tier A (1M)",
					"description": "Tier A (1M context) · Duplicate of base claude-tier-a"
				},
				{
					"value": "claude-tier-b-preview[1m]",
					"label": "Tier B Preview Label",
					"description": "Tier B Preview (1M) · Early preview model"
				},
				{
					"value": "claude-novel-x",
					"label": "Novel X",
					"description": "No middle dot here"
				}
			],
			"trailingObj": {"ok": true}
		}`
		if err := os.WriteFile(claudeJSONPath, []byte(claudeJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg.ClaudeConfigJSONPath = claudeJSONPath

		cache := newModelDiscoveryCache()
		cat, ok := cache.discoverClaudeCatalog(context.Background(), cfg, time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC))
		if !ok {
			t.Fatalf("expected discovery success")
		}
		if cat.Source != "cli" || cat.CatalogVersion != 7200 {
			t.Fatalf("got source=%q version=%d, want cli / 7200", cat.Source, cat.CatalogVersion)
		}

		// Expect: 4 binary models (2 main + 2 overflow) + 2 newly merged main models (claude-tier-a[1m] deduped!)
		// Main models must appear before overflow models.
		ids := make([]string, len(cat.Models))
		for i, m := range cat.Models {
			ids[i] = m.ID
		}
		wantIDs := []string{
			"claude-tier-a",
			"claude-tier-b",
			"claude-tier-b-preview[1m]",
			"claude-novel-x",
			"claude-legacy-a",
			"claude-thinking-only",
		}
		if !reflect.DeepEqual(ids, wantIDs) {
			t.Fatalf("ids=%v, want %v", ids, wantIDs)
		}

		// Verify claude-tier-b-preview[1m] inherited tier-b's 4-level efforts & default_effort="high" & inferred name before " · ".
		prev := cat.Models[2]
		if prev.Name != "Tier B Preview (1M)" || prev.Section != "main" || prev.Source != "cache" ||
			prev.Family != "tier-b" || prev.EffortMode != "flag" || prev.DefaultEffort != "high" ||
			!reflect.DeepEqual(prev.Efforts, []string{"low", "medium", "high", "max"}) {
			t.Fatalf("preview model=%+v", prev)
		}

		// Verify claude-novel-x fell back to label and 5 canonical efforts.
		novel := cat.Models[3]
		if novel.Name != "Novel X" || novel.Section != "main" || novel.Source != "cache" ||
			novel.EffortMode != "flag" || !reflect.DeepEqual(novel.Efforts, canonicalEffortOrder) {
			t.Fatalf("novel model=%+v", novel)
		}
	})

	t.Run("published json higher version wins over embedded binary", func(t *testing.T) {
		cfg := offlineDiscoveryConfig(t)
		writePublishedCatalogFixture(t, cfg.ClaudeHome, "published-new.json", 9001, []map[string]any{
			{
				"id": "claude-tier-a-v2", "name": "Tier A v2", "short_name": "TierAv2", "section": "main",
				"runtime": map[string]any{"family": "tier-a", "effort_levels": []string{"low", "medium", "high", "xhigh", "max"}, "default_effort": "xhigh"},
			},
		})
		binPath := filepath.Join(t.TempDir(), "claude-bin-older")
		if err := os.WriteFile(binPath, []byte(makeSyntheticEmbeddedCatalogJS(6800)), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg.ClaudeBinaryPath = binPath

		cache := newModelDiscoveryCache()
		cat, ok := cache.discoverClaudeCatalog(context.Background(), cfg, time.Now())
		if !ok {
			t.Fatalf("expected discovery success")
		}
		if cat.Source != "cache" || cat.CatalogVersion != 9001 {
			t.Fatalf("got source=%q version=%d, want cache / 9001", cat.Source, cat.CatalogVersion)
		}
		if len(cat.Models) != 1 || cat.Models[0].ID != "claude-tier-a-v2" || cat.Models[0].DefaultEffort != "xhigh" {
			t.Fatalf("unexpected models: %+v", cat.Models)
		}
		// Dynamic family alias attached even without provider_alias_targets
		if !reflect.DeepEqual(cat.Models[0].Aliases, []string{"tier-a"}) {
			t.Fatalf("aliases=%v, want [tier-a]", cat.Models[0].Aliases)
		}
	})
}

func TestClaudeBinaryScanCachedPerFileMetadata(t *testing.T) {
	cfg := offlineDiscoveryConfig(t)
	binPath := filepath.Join(t.TempDir(), "claude-cached")
	if err := os.WriteFile(binPath, []byte(makeSyntheticEmbeddedCatalogJS(6100)), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.ClaudeBinaryPath = binPath

	cache := newModelDiscoveryCache()
	cat1, ok := cache.discoverClaudeBinaryCatalog(cfg, time.Now())
	if !ok || cat1.CatalogVersion != 6100 {
		t.Fatalf("first scan failed: ok=%v cat=%+v", ok, cat1)
	}
	if len(cache.binaryCache) != 1 {
		t.Fatalf("binaryCache len=%d, want 1", len(cache.binaryCache))
	}

	// Second call with unchanged file metadata reuses cached entry.
	cat2, ok := cache.discoverClaudeBinaryCatalog(cfg, time.Now())
	if !ok || cat2.CatalogVersion != 6100 || len(cache.binaryCache) != 1 {
		t.Fatalf("second scan unexpected: ok=%v version=%d cacheLen=%d", ok, cat2.CatalogVersion, len(cache.binaryCache))
	}

	// Updating binary content & mtime triggers a fresh scan.
	if err := os.WriteFile(binPath, []byte(makeSyntheticEmbeddedCatalogJS(6200)+" // updated"), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(5 * time.Second)
	_ = os.Chtimes(binPath, future, future)

	cat3, ok := cache.discoverClaudeBinaryCatalog(cfg, time.Now())
	if !ok || cat3.CatalogVersion != 6200 {
		t.Fatalf("third scan after binary update: ok=%v version=%d, want 6200", ok, cat3.CatalogVersion)
	}
	if len(cache.binaryCache) != 2 {
		t.Fatalf("binaryCache len=%d, want 2", len(cache.binaryCache))
	}
}

func TestClaudeHelpFallbackAndGracefulDegradation(t *testing.T) {
	t.Run("Layer D parses multi-line --effort choices from claude --help", func(t *testing.T) {
		cfg := offlineDiscoveryConfig(t)
		cfg.ClaudeHelpExec = func(context.Context) ([]byte, error) {
			return []byte(
				"Usage: claude [options]\n" +
					"  --effort <level>       Effort level for the current session\n" +
					"                         (low, medium, high, max)\n" +
					"  --model <model>        Model for the session\n",
			), nil
		}

		cache := newModelDiscoveryCache()
		opts := cache.Discover(context.Background(), cfg, map[string]any{}, superRuntimeState{}, false)
		cc := opts.CatalogByKind["claude"]
		if cc.Source != "fallback" {
			t.Fatalf("claude source=%q, want fallback", cc.Source)
		}
		if len(cc.Models) != 2 || cc.Models[0].ID != "opus" || cc.Models[1].ID != "sonnet" {
			t.Fatalf("claude fallback models=%+v, want 2 flagship models [opus sonnet]", cc.Models)
		}
		wantEfforts := []string{"low", "medium", "high", "max"}
		for _, m := range cc.Models {
			if m.Source != "fallback" || m.EffortMode != "flag" || !reflect.DeepEqual(m.Efforts, wantEfforts) {
				t.Fatalf("fallback model=%+v, want efforts=%v", m, wantEfforts)
			}
		}
	})

	t.Run("missing CLIs and empty super.json degrade gracefully without error", func(t *testing.T) {
		cfg := offlineDiscoveryConfig(t)
		cache := newModelDiscoveryCache()
		opts := cache.Discover(context.Background(), cfg, map[string]any{}, superRuntimeState{}, false)
		for _, kind := range []string{"agy", "claude"} {
			cat := opts.CatalogByKind[kind]
			if cat.Source != "fallback" || len(cat.Models) == 0 {
				t.Fatalf("%s fallback catalog invalid: %+v", kind, cat)
			}
			if len(opts.ModelsByKind[kind]) == 0 {
				t.Fatalf("%s models_by_kind must never be empty", kind)
			}
		}
	})
}

func TestModelDiscoveryCacheTTLRefreshStaleAndConcurrency(t *testing.T) {
	cfg := offlineDiscoveryConfig(t)

	var agyCalls atomic.Int32
	var agyFail atomic.Bool
	var agyOut atomic.Value
	agyOut.Store("alpha-pro-high\tAlpha Pro (High)\nalpha-pro-low\tAlpha Pro (Low)\n")

	cfg.AgyModelsExec = func(context.Context) ([]byte, error) {
		agyCalls.Add(1)
		if agyFail.Load() {
			return nil, errors.New("agy temporary failure")
		}
		return []byte(agyOut.Load().(string)), nil
	}

	var curMu sync.Mutex
	curTime := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	cache := newModelDiscoveryCache()
	cache.now = func() time.Time {
		curMu.Lock()
		defer curMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		curMu.Lock()
		curTime = curTime.Add(d)
		curMu.Unlock()
	}

	// 1. Concurrent cold requests coalesce into a single AGY CLI invocation.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			opts := cache.Discover(context.Background(), cfg, map[string]any{}, superRuntimeState{}, false)
			if len(opts.CatalogByKind["agy"].Models) != 1 {
				t.Errorf("expected 1 agy family, got %+v", opts.CatalogByKind["agy"])
			}
		}()
	}
	wg.Wait()
	if calls := agyCalls.Load(); calls != 1 {
		t.Fatalf("concurrent cold discover made %d agy calls, want 1", calls)
	}

	// 2. Subsequent call within 5m TTL hits cache without calling CLI.
	advance(2 * time.Minute)
	optsCached := cache.Discover(context.Background(), cfg, map[string]any{}, superRuntimeState{}, false)
	if agyCalls.Load() != 1 {
		t.Fatalf("expected cache hit within TTL, got calls=%d", agyCalls.Load())
	}
	if optsCached.CatalogByKind["agy"].Source != "cache" {
		t.Fatalf("cached agy source=%q, want cache", optsCached.CatalogByKind["agy"].Source)
	}

	// 3. After TTL expires, CLI failure falls back to stale cache without losing models.
	advance(4 * time.Minute)
	agyFail.Store(true)
	optsStale := cache.Discover(context.Background(), cfg, map[string]any{}, superRuntimeState{}, false)
	if agyCalls.Load() != 2 {
		t.Fatalf("expected refresh attempt after TTL, got calls=%d", agyCalls.Load())
	}
	if optsStale.CatalogByKind["agy"].Source != "cache" || len(optsStale.CatalogByKind["agy"].Models) != 1 ||
		optsStale.CatalogByKind["agy"].Models[0].ID != "alpha-pro" {
		t.Fatalf("stale cache fallback failed: %+v", optsStale.CatalogByKind["agy"])
	}

	// 4. forceRefresh=true bypasses TTL and updates cache when CLI recovers.
	agyFail.Store(false)
	agyOut.Store("beta-core-medium\tBeta Core (Medium)\nbeta-core-high\tBeta Core (High)\n")
	optsRefreshed := cache.Discover(context.Background(), cfg, map[string]any{}, superRuntimeState{}, true)
	if agyCalls.Load() != 3 {
		t.Fatalf("expected forceRefresh CLI call, got calls=%d", agyCalls.Load())
	}
	if optsRefreshed.CatalogByKind["agy"].Source != "cli" ||
		len(optsRefreshed.CatalogByKind["agy"].Models) != 1 ||
		optsRefreshed.CatalogByKind["agy"].Models[0].ID != "beta-core" {
		t.Fatalf("forceRefresh result unexpected: %+v", optsRefreshed.CatalogByKind["agy"])
	}
}

func TestMergeCatalogWithConfigDedupeAndFlatModels(t *testing.T) {
	cfg := offlineDiscoveryConfig(t)
	cfg.AgyModelsExec = func(context.Context) ([]byte, error) {
		return []byte(
			"alpha-pro-high\tAlpha Pro (High)\n" +
				"alpha-pro-xhigh\tAlpha Pro (XHigh)\n" +
				"alpha-pro-low\tAlpha Pro (Low)\n" +
				"router-alpha\tRouter (Alpha)\n",
		), nil
	}
	binPath := filepath.Join(t.TempDir(), "claude-bin")
	if err := os.WriteFile(binPath, []byte(makeSyntheticEmbeddedCatalogJS(7000)), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.ClaudeBinaryPath = binPath

	doc := map[string]any{
		"super": map[string]any{
			"kind":  "agy",
			"model": "alpha-pro-xhigh",
			"models": map[string]any{
				"agy":    []any{"alpha-pro-xhigh", "custom-agy-only"},
				"claude": []any{"tier-a", "custom-claude-only"},
			},
		},
	}

	cache := newModelDiscoveryCache()
	opts := cache.Discover(context.Background(), cfg, doc, superRuntimeState{Kind: "agy", Model: "alpha-pro-xhigh"}, false)

	// AGY: alpha-pro-xhigh matches existing variant -> NOT duplicated; router-alpha pruned by default;
	// custom-agy-only appended with source="config".
	agyCat := opts.CatalogByKind["agy"]
	agyIDs := make([]string, len(agyCat.Models))
	for i, m := range agyCat.Models {
		agyIDs[i] = m.ID
	}
	wantAgyCatIDs := []string{"alpha-pro", "custom-agy-only"}
	if !reflect.DeepEqual(agyIDs, wantAgyCatIDs) {
		t.Fatalf("agy catalog ids=%v, want %v", agyIDs, wantAgyCatIDs)
	}
	if agyCat.Models[1].Source != "config" || agyCat.Models[1].Section != "main" {
		t.Fatalf("custom agy model=%+v", agyCat.Models[1])
	}
	// Flat models_by_kind includes concrete default variant + configured active variant + custom.
	wantAgyFlat := []string{"alpha-pro-high", "alpha-pro-xhigh", "custom-agy-only"}
	if !reflect.DeepEqual(opts.ModelsByKind["agy"], wantAgyFlat) {
		t.Fatalf("agy flat models=%v, want %v", opts.ModelsByKind["agy"], wantAgyFlat)
	}

	// Claude: "tier-a" matches alias of claude-tier-a -> NOT duplicated; overflow legacy models pruned by default;
	// custom-claude-only appended in main.
	claudeCat := opts.CatalogByKind["claude"]
	claudeIDs := make([]string, len(claudeCat.Models))
	for i, m := range claudeCat.Models {
		claudeIDs[i] = m.ID
	}
	wantClaudeIDs := []string{"claude-tier-a", "claude-tier-b", "custom-claude-only"}
	if !reflect.DeepEqual(claudeIDs, wantClaudeIDs) {
		t.Fatalf("claude catalog ids=%v, want %v", claudeIDs, wantClaudeIDs)
	}
	if claudeCat.Models[2].Source != "config" || claudeCat.Models[2].Section != "main" {
		t.Fatalf("custom claude model=%+v", claudeCat.Models[2])
	}

	// With include_overflow + include_lightweight enabled, all raw models are preserved (main before overflow).
	docIncludeAll := map[string]any{
		"super": map[string]any{
			"kind":  "agy",
			"model": "alpha-pro-xhigh",
			"models": map[string]any{
				"agy":    []any{"alpha-pro-xhigh", "custom-agy-only"},
				"claude": []any{"tier-a", "custom-claude-only"},
			},
			"model_filter": map[string]any{
				"include_overflow":    true,
				"include_lightweight": true,
			},
		},
	}
	optsAll := cache.Discover(context.Background(), cfg, docIncludeAll, superRuntimeState{Kind: "agy", Model: "alpha-pro-xhigh"}, false)
	allClaudeIDs := make([]string, len(optsAll.CatalogByKind["claude"].Models))
	for i, m := range optsAll.CatalogByKind["claude"].Models {
		allClaudeIDs[i] = m.ID
	}
	wantAllClaudeIDs := []string{"claude-tier-a", "claude-tier-b", "custom-claude-only", "claude-legacy-a", "claude-thinking-only"}
	if !reflect.DeepEqual(allClaudeIDs, wantAllClaudeIDs) {
		t.Fatalf("include_all claude catalog ids=%v, want %v", allClaudeIDs, wantAllClaudeIDs)
	}

	// Verify effort_mode="none" encodes "efforts":[] (not null) in JSON.
	rawJSON, err := json.Marshal(optsAll)
	if err != nil {
		t.Fatalf("marshal options: %v", err)
	}
	if strings.Contains(string(rawJSON), `"efforts":null`) {
		t.Fatalf("catalog JSON must never encode efforts as null: %s", string(rawJSON))
	}
}

func TestClaudeDiscovery30sTTLReloadsAdditionalOptions(t *testing.T) {
	cfg := offlineDiscoveryConfig(t)
	binPath := filepath.Join(t.TempDir(), "claude-bin")
	if err := os.WriteFile(binPath, []byte(makeSyntheticEmbeddedCatalogJS(7000)), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeJSONPath := filepath.Join(t.TempDir(), "claude.json")
	if err := os.WriteFile(claudeJSONPath, []byte(`{"additionalModelOptionsCache":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.ClaudeBinaryPath = binPath
	cfg.ClaudeConfigJSONPath = claudeJSONPath

	curTime := time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC)
	cache := newModelDiscoveryCache()
	cache.now = func() time.Time { return curTime }

	opts1 := cache.Discover(context.Background(), cfg, map[string]any{}, superRuntimeState{}, false)
	if len(opts1.CatalogByKind["claude"].Models) != 2 {
		t.Fatalf("initial main flagship models=%d, want 2: %+v", len(opts1.CatalogByKind["claude"].Models), opts1.CatalogByKind["claude"].Models)
	}

	// Update ~/.claude.json with a newly added preview model.
	updated := `{"additionalModelOptionsCache":[{"value":"claude-tier-a-next[1m]","label":"Tier A Next","description":"Tier A Next · Preview"}]}`
	if err := os.WriteFile(claudeJSONPath, []byte(updated), 0o600); err != nil {
		t.Fatal(err)
	}

	// Within 5m TTL: cached result still returned.
	curTime = curTime.Add(2 * time.Minute)
	opts2 := cache.Discover(context.Background(), cfg, map[string]any{}, superRuntimeState{}, false)
	if len(opts2.CatalogByKind["claude"].Models) != 2 || opts2.CatalogByKind["claude"].Source != "cache" {
		t.Fatalf("within 5m TTL got len=%d source=%q, want 2 / cache", len(opts2.CatalogByKind["claude"].Models), opts2.CatalogByKind["claude"].Source)
	}

	// After 5m TTL expires: picks up new ~/.claude.json entry while reusing permanent binary scan cache.
	curTime = curTime.Add(4 * time.Minute)
	opts3 := cache.Discover(context.Background(), cfg, map[string]any{}, superRuntimeState{}, false)
	if len(opts3.CatalogByKind["claude"].Models) != 3 {
		t.Fatalf("after 5m TTL got %d models, want 3: %+v", len(opts3.CatalogByKind["claude"].Models), opts3.CatalogByKind["claude"].Models)
	}
	if len(cache.binaryCache) != 1 {
		t.Fatalf("binaryCache len=%d, want 1 (unchanged binary must not re-scan)", len(cache.binaryCache))
	}
}

func TestSuperModelFilterPolicyAndPruning(t *testing.T) {
	cfg := offlineDiscoveryConfig(t)
	cfg.AgyModelsExec = func(context.Context) ([]byte, error) {
		return []byte(
			"alpha-pro-high\tAlpha Pro (High)\n" +
				"alpha-pro-xhigh\tAlpha Pro (XHigh)\n" +
				"beta-core-medium\tBeta Core (Medium)\n" +
				"beta-core-high\tBeta Core (High)\n" +
				"minimalist-pro-high\tMinimalist Pro (High)\n" +
				"model-orchestrator-a\tOrchestrator (A)\n" +
				"model-orchestrator-b\tOrchestrator (B)\n" +
				"model-flash-lite-low\tModel Flash Lite (Low)\n" +
				"model-flash-medium\tModel Flash (Medium)\n" +
				"model-mini-high\tModel Mini (High)\n" +
				"model-nano-low\tModel Nano (Low)\n" +
				"claude-haiku-next-low\tClaude Haiku Next (Low)\n" +
				"claude-opus-next-high\tClaude Opus Next (High)\n",
		), nil
	}

	claudeEmbedded := `var cat={version:8100,surfaces:{cc:{model_selector_config:[{id:"cc",models:[` +
		`{id:"claude-opus-next",name:"Opus Next",section:"main",runtime:{family:"opus",effort_levels:["low","medium","high","xhigh","max"],default_effort:"medium"}},` +
		`{id:"claude-sonnet-next",name:"Sonnet Next",section:"main",runtime:{family:"sonnet",effort_levels:["low","medium","high","xhigh","max"],default_effort:"medium"}},` +
		`{id:"claude-haiku-next",name:"Haiku Next",section:"main",runtime:{family:"haiku",effort_levels:["low","medium","high"],default_effort:"medium"}},` +
		`{id:"claude-mini-preview",name:"Mini Preview",section:"main",runtime:{family:"mini",effort_levels:["low","high"],default_effort:"low"}},` +
		`{id:"claude-opus-prev",name:"Opus Prev",section:"overflow",runtime:{family:"opus",effort_levels:["low","medium","high","max"],default_effort:"high"}},` +
		`{id:"claude-haiku-prev",name:"Haiku Prev",section:"overflow",runtime:{family:"haiku",effort_levels:[]}}` +
		`]}],provider_alias_targets:{opus:{default:"claude-opus-next"},sonnet:{default:"claude-sonnet-next"},haiku:{default:"claude-haiku-next"}}}}};`
	binPath := filepath.Join(t.TempDir(), "claude-bin")
	if err := os.WriteFile(binPath, []byte(claudeEmbedded), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeJSONPath := filepath.Join(t.TempDir(), "claude.json")
	if err := os.WriteFile(claudeJSONPath, []byte(`{"additionalModelOptionsCache":[{"value":"claude-lite-preview[1m]","label":"Lite Preview"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.ClaudeBinaryPath = binPath
	cfg.ClaudeConfigJSONPath = claudeJSONPath

	cache := newModelDiscoveryCache()

	t.Run("default policy keeps flagship models, drops lightweight and overflow, respects token boundaries", func(t *testing.T) {
		doc := map[string]any{
			"levels": map[string]any{
				"fast": map[string]any{
					"agy":    []any{"model-flash-medium", nil},
					"claude": []any{"haiku", "low"},
				},
			},
		}
		opts := cache.Discover(context.Background(), cfg, doc, superRuntimeState{}, false)

		agyIDs := make([]string, 0, len(opts.CatalogByKind["agy"].Models))
		for _, m := range opts.CatalogByKind["agy"].Models {
			agyIDs = append(agyIDs, m.ID)
		}
		// minimalist-pro MUST survive (token "minimalist" != "mini").
		// Orchestrator, flash-lite, flash, mini, nano, haiku are all pruned.
		wantAgy := []string{"alpha-pro", "beta-core", "minimalist-pro", "claude-opus-next"}
		if !reflect.DeepEqual(agyIDs, wantAgy) {
			t.Fatalf("pruned agy ids=%v, want %v", agyIDs, wantAgy)
		}

		clIDs := make([]string, 0, len(opts.CatalogByKind["claude"].Models))
		for _, m := range opts.CatalogByKind["claude"].Models {
			clIDs = append(clIDs, m.ID)
		}
		// Haiku Next, Mini Preview, Lite Preview (from .claude.json), and both overflow entries are pruned.
		wantClaude := []string{"claude-opus-next", "claude-sonnet-next"}
		if !reflect.DeepEqual(clIDs, wantClaude) {
			t.Fatalf("pruned claude ids=%v, want %v", clIDs, wantClaude)
		}

		// Raw catalog still retains every discovered model for POST /api/super/switch validation.
		rawCl, ok := cache.DiscoverKindRaw(context.Background(), cfg, "claude", false)
		if !ok || len(rawCl.Models) != 7 {
			t.Fatalf("raw claude models=%d (ok=%v), want 7", len(rawCl.Models), ok)
		}
	})

	t.Run("super.model_filter exclude_patterns, include_models, and active runtime protection", func(t *testing.T) {
		doc := map[string]any{
			"super": map[string]any{
				"kind":  "claude",
				"model": "claude-haiku-next",
				"model_filter": map[string]any{
					"exclude_patterns": []any{"*minimalist*", "beta-core"},
					"include_models":   []any{"claude-opus-prev"},
				},
			},
		}
		opts := cache.Discover(context.Background(), cfg, doc, superRuntimeState{Kind: "agy", Model: "model-orchestrator-a"}, false)

		agyIDs := make([]string, 0, len(opts.CatalogByKind["agy"].Models))
		for _, m := range opts.CatalogByKind["agy"].Models {
			agyIDs = append(agyIDs, m.ID)
		}
		// Active runtime model-orchestrator-a is protected; minimalist-pro and beta-core are excluded by pattern.
		wantAgy := []string{"alpha-pro", "model-orchestrator-a", "claude-opus-next"}
		if !reflect.DeepEqual(agyIDs, wantAgy) {
			t.Fatalf("filtered agy ids=%v, want %v", agyIDs, wantAgy)
		}

		clModels := opts.CatalogByKind["claude"].Models
		clIDs := make([]string, 0, len(clModels))
		for _, m := range clModels {
			clIDs = append(clIDs, m.ID)
			if m.Section != "main" {
				t.Fatalf("whitelisted overflow model %q should promote to main when include_overflow=false, got section=%q", m.ID, m.Section)
			}
		}
		// Configured super.model (claude-haiku-next) and include_models (claude-opus-prev) are both preserved.
		wantClaude := []string{"claude-opus-next", "claude-sonnet-next", "claude-haiku-next", "claude-opus-prev"}
		if !reflect.DeepEqual(clIDs, wantClaude) {
			t.Fatalf("filtered claude ids=%v, want %v", clIDs, wantClaude)
		}
	})

	t.Run("safety net prevents collapsing discovered catalog to zero models", func(t *testing.T) {
		onlyLightCfg := offlineDiscoveryConfig(t)
		onlyLightCfg.AgyModelsExec = func(context.Context) ([]byte, error) {
			return []byte("only-mini-low\tOnly Mini (Low)\nonly-mini-high\tOnly Mini (High)\n"), nil
		}
		c2 := newModelDiscoveryCache()
		cat, flat, _ := c2.DiscoverKind(context.Background(), onlyLightCfg, "agy", map[string]any{}, superRuntimeState{}, false)
		if len(cat.Models) != 1 || cat.Models[0].ID != "only-mini" || len(flat) == 0 {
			t.Fatalf("safety net failed: cat=%+v flat=%v", cat, flat)
		}
	})
}

func TestClaudeDiscoverySkipsLargeBinaryWhenPublishedValid(t *testing.T) {
	cfg := offlineDiscoveryConfig(t)
	writePublishedCatalogFixture(t, cfg.ClaudeHome, "published-v5000.json", 5000, []map[string]any{
		{
			"id": "claude-tier-a", "name": "Tier A (Published)", "section": "main",
			"runtime": map[string]any{"family": "tier-a", "effort_levels": []string{"low", "high"}, "default_effort": "high"},
		},
	})

	// Create a >8 MiB sparse binary file carrying a higher version (9999).
	// When published-*.json is valid, synchronous scanning of >8 MiB binaries must be skipped.
	largeBin := filepath.Join(t.TempDir(), "large-claude.bin")
	f, err := os.Create(largeBin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte(makeSyntheticEmbeddedCatalogJS(9999))); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if _, err := f.Seek(claudeBinarySyncScanMaxSize+4096, io.SeekStart); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("EOF")); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.ClaudeBinaryPath = largeBin

	cache := newModelDiscoveryCache()
	now := time.Date(2026, 12, 4, 16, 0, 0, 0, time.UTC)
	cat, ok := cache.discoverClaudeCatalog(context.Background(), cfg, now)
	if !ok {
		t.Fatalf("expected published discovery success")
	}
	if cat.Source != "cache" || cat.CatalogVersion != 5000 {
		t.Fatalf("got source=%q version=%d, want cache / 5000 (large binary must be skipped)", cat.Source, cat.CatalogVersion)
	}
	if len(cache.binaryCache) != 0 {
		t.Fatalf("binaryCache len=%d, want 0 (large binary must not be scanned)", len(cache.binaryCache))
	}

	// Without published-*.json, the large binary is scanned normally (and hits early exit).
	cfgNoPub := cfg
	cfgNoPub.ClaudeHome = filepath.Join(t.TempDir(), "no-published")
	cat2, ok := cache.discoverClaudeCatalog(context.Background(), cfgNoPub, now)
	if !ok || cat2.Source != "cli" || cat2.CatalogVersion != 9999 {
		t.Fatalf("fallback scan without published failed: ok=%v source=%q version=%d", ok, cat2.Source, cat2.CatalogVersion)
	}
	if len(cache.binaryCache) != 1 {
		t.Fatalf("binaryCache len=%d, want 1 after fallback binary scan", len(cache.binaryCache))
	}
}

func TestScanClaudeBinaryEarlyExitAndContextCancellation(t *testing.T) {
	binPath := filepath.Join(t.TempDir(), "multi-chunk-claude.bin")
	f, err := os.Create(binPath)
	if err != nil {
		t.Fatal(err)
	}
	// Chunk 1: valid catalog with alias targets (version 7100).
	if _, err := f.Write(bytes.Repeat([]byte("A"), 1024)); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if _, err := f.Write([]byte(makeSyntheticEmbeddedCatalogJS(7100))); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	// Advance past chunk 1 & 2 into chunk 3 and place a higher-version catalog (9900).
	if _, err := f.Seek(int64(2*claudeScanChunkSize+4096), io.SeekStart); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if _, err := f.Write([]byte(makeSyntheticEmbeddedCatalogJS(9900))); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// 1. Early exit: must return chunk-1 catalog (7100) without scanning chunk 3 (9900).
	cat, ok := scanClaudeBinaryEmbeddedCatalog(context.Background(), binPath)
	if !ok {
		t.Fatalf("expected scan success")
	}
	if cat.CatalogVersion != 7100 {
		t.Fatalf("CatalogVersion=%d, want 7100 (early exit after first valid catalog with aliases)", cat.CatalogVersion)
	}

	// 2. Cancelled context aborts scan immediately and does not poison binaryCache.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := scanClaudeBinaryEmbeddedCatalog(cancelledCtx, binPath); ok {
		t.Fatalf("expected cancelled context scan to return false")
	}

	cfg := offlineDiscoveryConfig(t)
	cfg.ClaudeBinaryPath = binPath
	cache := newModelDiscoveryCache()
	if _, ok := cache.discoverClaudeBinaryCatalogContext(cancelledCtx, cfg, time.Now()); ok {
		t.Fatalf("expected cancelled discoverClaudeBinaryCatalogContext to return false")
	}
	if len(cache.binaryCache) != 0 {
		t.Fatalf("cancelled scan poisoned binaryCache: len=%d", len(cache.binaryCache))
	}
	// Subsequent uncancelled call succeeds.
	catAfter, ok := cache.discoverClaudeBinaryCatalogContext(context.Background(), cfg, time.Now())
	if !ok || catAfter.CatalogVersion != 7100 {
		t.Fatalf("uncancelled scan after cancellation failed: ok=%v version=%d", ok, catAfter.CatalogVersion)
	}
}

func TestModelDiscoveryNegativeCacheCooldownAndDetachedContext(t *testing.T) {
	t.Run("CLI failure cooldown suppresses repeated failures for 45s across agy and claude", func(t *testing.T) {
		cfg := offlineDiscoveryConfig(t)
		var agyCalls, claudeHelpCalls atomic.Int32
		var agyFail, claudeFail atomic.Bool
		agyFail.Store(true)
		claudeFail.Store(true)

		cfg.AgyModelsExec = func(context.Context) ([]byte, error) {
			agyCalls.Add(1)
			if agyFail.Load() {
				return nil, errors.New("agy failing")
			}
			return []byte("alpha-pro-high\tAlpha Pro (High)\n"), nil
		}
		cfg.ClaudeHelpExec = func(context.Context) ([]byte, error) {
			claudeHelpCalls.Add(1)
			if claudeFail.Load() {
				return nil, errors.New("claude failing")
			}
			return []byte("  --effort <level> (low, medium, high, max)\n"), nil
		}

		curTime := time.Date(2026, 12, 4, 17, 0, 0, 0, time.UTC)
		cache := newModelDiscoveryCache()
		cache.now = func() time.Time { return curTime }

		// 1. Cold failure records lastFailedAt.
		opts1 := cache.Discover(context.Background(), cfg, map[string]any{}, superRuntimeState{}, false)
		if agyCalls.Load() != 1 || claudeHelpCalls.Load() != 1 {
			t.Fatalf("cold failure calls: agy=%d claude=%d, want 1/1", agyCalls.Load(), claudeHelpCalls.Load())
		}
		if opts1.CatalogByKind["agy"].Source != "fallback" || opts1.CatalogByKind["claude"].Source != "fallback" {
			t.Fatalf("expected fallback sources on cold failure: %+v", opts1.CatalogByKind)
		}

		// 2. Within 45s cooldown: 2nd call does NOT re-invoke failing CLIs.
		curTime = curTime.Add(20 * time.Second)
		_ = cache.Discover(context.Background(), cfg, map[string]any{}, superRuntimeState{}, false)
		if agyCalls.Load() != 1 || claudeHelpCalls.Load() != 1 {
			t.Fatalf("within cooldown calls: agy=%d claude=%d, want 1/1", agyCalls.Load(), claudeHelpCalls.Load())
		}

		// 3. After 45s cooldown expires: retries CLIs and recovers.
		agyFail.Store(false)
		claudeFail.Store(false)
		curTime = curTime.Add(30 * time.Second) // total 50s > 45s
		opts3 := cache.Discover(context.Background(), cfg, map[string]any{}, superRuntimeState{}, false)
		if agyCalls.Load() != 2 || claudeHelpCalls.Load() != 2 {
			t.Fatalf("after cooldown calls: agy=%d claude=%d, want 2/2", agyCalls.Load(), claudeHelpCalls.Load())
		}
		if opts3.CatalogByKind["agy"].Source != "cli" || len(opts3.CatalogByKind["agy"].Models) != 1 {
			t.Fatalf("recovered agy=%+v", opts3.CatalogByKind["agy"])
		}

		// 4. Stale cache + CLI failure also respects cooldown without losing stale data.
		curTime = curTime.Add(agyDiscoveryTTL + time.Minute)
		agyFail.Store(true)
		optsStale1 := cache.Discover(context.Background(), cfg, map[string]any{}, superRuntimeState{}, false)
		if agyCalls.Load() != 3 || optsStale1.CatalogByKind["agy"].Source != "cache" {
			t.Fatalf("stale refresh fail: calls=%d cat=%+v", agyCalls.Load(), optsStale1.CatalogByKind["agy"])
		}
		curTime = curTime.Add(15 * time.Second)
		optsStale2 := cache.Discover(context.Background(), cfg, map[string]any{}, superRuntimeState{}, false)
		if agyCalls.Load() != 3 || optsStale2.CatalogByKind["agy"].Source != "cache" {
			t.Fatalf("stale cooldown violated: calls=%d cat=%+v", agyCalls.Load(), optsStale2.CatalogByKind["agy"])
		}
	})

	t.Run("caller 1 disconnect does not abort detached refresh for queued caller 2", func(t *testing.T) {
		cfg := offlineDiscoveryConfig(t)
		entered := make(chan struct{})
		release := make(chan struct{})
		var cliCalls atomic.Int32

		cfg.AgyModelsExec = func(ctx context.Context) ([]byte, error) {
			cliCalls.Add(1)
			close(entered)
			<-release
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return []byte("alpha-pro-high\tAlpha Pro (High)\n"), nil
		}

		cache := newModelDiscoveryCache()
		ctx1, cancel1 := context.WithCancel(context.Background())

		done1 := make(chan bool, 1)
		go func() {
			_, ok := cache.getRawAgyCatalog(ctx1, cfg, false)
			done1 <- ok
		}()

		<-entered
		// Caller 2 queues on agyRefreshMu while caller 1 disconnects.
		done2 := make(chan superKindCatalog, 1)
		go func() {
			cat, _ := cache.getRawAgyCatalog(context.Background(), cfg, false)
			done2 <- cat
		}()

		cancel1()
		close(release)

		<-done1
		cat2 := <-done2
		if cliCalls.Load() != 1 {
			t.Fatalf("expected single coalesced CLI call, got %d", cliCalls.Load())
		}
		if len(cat2.Models) != 1 || cat2.Models[0].ID != "alpha-pro" {
			t.Fatalf("queued caller 2 did not get detached refresh result: %+v", cat2)
		}
	})
}

func TestClaudeBinaryCacheBoundedSize(t *testing.T) {
	dir := t.TempDir()
	cache := newModelDiscoveryCache()
	now := time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC)

	keys := make([]claudeBinaryCacheKey, 0, 12)
	for i := 0; i < 12; i++ {
		binPath := filepath.Join(dir, fmt.Sprintf("claude-%02d.bin", i))
		if err := os.WriteFile(binPath, []byte(makeSyntheticEmbeddedCatalogJS(7000+i)), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg := offlineDiscoveryConfig(t)
		cfg.ClaudeBinaryPath = binPath
		cat, ok := cache.discoverClaudeBinaryCatalog(cfg, now)
		if !ok || cat.CatalogVersion != 7000+i {
			t.Fatalf("scan %d failed: ok=%v version=%d", i, ok, cat.CatalogVersion)
		}
		if len(cache.binaryCache) > claudeBinaryCacheMaxEntries {
			t.Fatalf("binaryCache exceeded bound after insert %d: len=%d > %d", i, len(cache.binaryCache), claudeBinaryCacheMaxEntries)
		}
		realPath, info, _ := resolveClaudeBinaryRealPath(cfg)
		keys = append(keys, claudeBinaryCacheKey{
			realPath:  realPath,
			modNano:   info.ModTime().UnixNano(),
			ctimeNano: fileCtimeNano(info),
			size:      info.Size(),
			ino:       fileIno(info),
		})
	}

	if len(cache.binaryCache) != claudeBinaryCacheMaxEntries {
		t.Fatalf("final binaryCache len=%d, want %d", len(cache.binaryCache), claudeBinaryCacheMaxEntries)
	}
	// Oldest 4 entries (0..3) evicted; newest 8 entries (4..11) retained.
	for i := 0; i < 4; i++ {
		if _, exists := cache.binaryCache[keys[i]]; exists {
			t.Fatalf("expected oldest binaryCache entry %d to be evicted", i)
		}
	}
	for i := 4; i < 12; i++ {
		if _, exists := cache.binaryCache[keys[i]]; !exists {
			t.Fatalf("expected recent binaryCache entry %d to remain cached", i)
		}
	}
}

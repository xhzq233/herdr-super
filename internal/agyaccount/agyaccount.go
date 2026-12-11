// Package agyaccount provides generic, path-configurable management of AGY
// (Antigravity CLI) OAuth account slots and live quota/usage collection.
//
// It is a native re-implementation of the personal agy-switch shell workflow:
// slots are *.token files inside an accounts directory, the active token is a
// single file in the CLI config directory, and .current marks the active slot.
// Nothing in this package assumes a particular user, home directory, slot name,
// or email address; all paths come from Config (defaults are derived from HOME
// using the upstream AGY CLI layout).
package agyaccount

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultCLIDirRel is the upstream AGY/Antigravity CLI config directory
	// relative to HOME.
	DefaultCLIDirRel = ".gemini/antigravity-cli"

	AccountsDirName  = "accounts"
	ActiveTokenName  = "antigravity-oauth-token"
	CurrentFileName  = ".current"
	LockFileName     = ".lock"
	TokenSuffix      = ".token"
	DefaultAGYBin    = "agy"
	DefaultExecTimeout = 45 * time.Second
	MaxSlots           = 64
	// UsageRetryWaves is the number of additional parallel collection waves
	// for slots that failed in the first wave (cold-start/contention hiccups).
	UsageRetryWaves = 1
)

// SlotNamePattern validates slot names. It intentionally matches the web
// board's superSlotPattern so names stay safe on disk and in API payloads.
var SlotNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// Sentinel errors. Handlers map them to HTTP status codes.
var (
	ErrInvalidName   = errors.New("invalid account slot name")
	ErrNotFound      = errors.New("account slot not found")
	ErrActiveSlot    = errors.New("cannot remove the active account slot")
	ErrNoActiveToken = errors.New("no active AGY token found")
	ErrAGYRunning    = errors.New("agy process is running")
	ErrNoAccounts    = errors.New("no saved AGY account slots")
)

// RunningError indicates an interactive agy process was detected. Force is
// required to proceed.
type RunningError struct {
	PIDs []int
}

func (e *RunningError) Error() string {
	if e == nil || len(e.PIDs) == 0 {
		return ErrAGYRunning.Error()
	}
	return fmt.Sprintf("%s (pids: %s)", ErrAGYRunning.Error(), strings.Join(itoaSlice(e.PIDs), ","))
}

func itoaSlice(xs []int) []string {
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i] = fmt.Sprintf("%d", x)
	}
	return out
}

// Config locates the AGY CLI state and the executable used for usage queries.
type Config struct {
	// CLIDir is the AGY CLI config directory (contains the active token).
	CLIDir string
	// AccountsDir holds <slot>.token files. Defaults to CLIDir/accounts.
	AccountsDir string
	// ActiveToken is the live OAuth token file. Defaults to CLIDir/antigravity-oauth-token.
	ActiveToken string
	// CurrentFile stores the active slot name. Defaults to AccountsDir/.current.
	CurrentFile string
	// LockFile serializes slot mutations. Defaults to AccountsDir/.lock.
	LockFile string

	// AGYBin is the agy executable (name or absolute path).
	AGYBin string
	// Home is used for isolated usage-query HOME sandboxes and path defaults.
	Home string

	// ExecTimeout bounds a single live usage query.
	ExecTimeout time.Duration

	// Now is injectable for tests.
	Now func() time.Time

	// RunningChecker reports whether an interactive agy process is active.
	// nil uses the platform default scanner.
	RunningChecker func(bin string) ([]int, bool)
	// CommandContext is injectable for tests; nil uses exec.CommandContext.
	CommandContext func(ctx context.Context, name string, args ...string) commandRunner
}

// commandRunner abstracts *exec.Cmd so tests can fake the agy CLI.
type commandRunner interface {
	Run() error
	Output() ([]byte, error)
	SetEnv([]string)
	SetDir(string)
}

// DefaultConfig builds a Config from HOME (or the supplied home) and agyBin.
func DefaultConfig(home, agyBin string) Config {
	home = strings.TrimSpace(home)
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
	}
	cliDir := filepath.Join(home, filepath.FromSlash(DefaultCLIDirRel))
	if strings.TrimSpace(agyBin) == "" {
		agyBin = DefaultAGYBin
	}
	return Config{
		CLIDir:      cliDir,
		AGYBin:      agyBin,
		Home:        home,
		ExecTimeout: DefaultExecTimeout,
	}
}

// WithDefaults fills derived paths and defaults. It returns a normalized copy.
func (c Config) WithDefaults() Config {
	c.CLIDir = expandPath(c.CLIDir)
	if c.CLIDir == "" {
		home := c.Home
		if home == "" {
			if h, err := os.UserHomeDir(); err == nil {
				home = h
			}
		}
		c.CLIDir = filepath.Join(home, filepath.FromSlash(DefaultCLIDirRel))
	}
	if c.AccountsDir == "" {
		c.AccountsDir = filepath.Join(c.CLIDir, AccountsDirName)
	}
	c.AccountsDir = expandPath(c.AccountsDir)
	if c.ActiveToken == "" {
		c.ActiveToken = filepath.Join(c.CLIDir, ActiveTokenName)
	}
	c.ActiveToken = expandPath(c.ActiveToken)
	if c.CurrentFile == "" {
		c.CurrentFile = filepath.Join(c.AccountsDir, CurrentFileName)
	}
	c.CurrentFile = expandPath(c.CurrentFile)
	if c.LockFile == "" {
		c.LockFile = filepath.Join(c.AccountsDir, LockFileName)
	}
	c.LockFile = expandPath(c.LockFile)
	if strings.TrimSpace(c.AGYBin) == "" {
		c.AGYBin = DefaultAGYBin
	}
	if c.ExecTimeout <= 0 {
		c.ExecTimeout = DefaultExecTimeout
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.RunningChecker == nil {
		c.RunningChecker = defaultAGYRunning
	}
	return c
}

func expandPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil && h != "" {
			if p == "~" {
				p = h
			} else {
				p = filepath.Join(h, p[2:])
			}
		}
	}
	return filepath.Clean(p)
}

// Manager performs slot and usage operations against one Config.
type Manager struct {
	cfg Config
}

// New creates a Manager and normalizes cfg.
func New(cfg Config) *Manager {
	return &Manager{cfg: cfg.WithDefaults()}
}

// Config returns the normalized configuration (useful for diagnostics).
func (m *Manager) Config() Config { return m.cfg }

// SlotInfo is one saved account slot.
type SlotInfo struct {
	Name         string `json:"name"`
	Active       bool   `json:"active"`
	TokenPresent bool   `json:"token_present"`
}

// ListResult is the slot listing payload.
type ListResult struct {
	// Configured reports whether the accounts directory exists.
	Configured bool       `json:"configured"`
	Current    string     `json:"current"`
	Slots      []SlotInfo `json:"slots"`
	AGYRunning bool       `json:"agy_running"`
	PIDs       []int      `json:"agy_pids,omitempty"`
}

// List reads the current marker and all *.token slots.
func (m *Manager) List() (ListResult, error) {
	out := ListResult{Slots: []SlotInfo{}}
	current := m.Current()
	out.Current = current

	entries, err := os.ReadDir(m.cfg.AccountsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return out, fmt.Errorf("read accounts dir: %w", err)
	}
	out.Configured = true
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, TokenSuffix) {
			continue
		}
		slot := strings.TrimSuffix(name, TokenSuffix)
		if !SlotNamePattern.MatchString(slot) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		_ = info
		out.Slots = append(out.Slots, SlotInfo{
			Name:         slot,
			Active:       slot == current,
			TokenPresent: true,
		})
	}
	sort.Slice(out.Slots, func(i, j int) bool { return out.Slots[i].Name < out.Slots[j].Name })

	if pids, running := m.cfg.RunningChecker(m.cfg.AGYBin); running {
		out.AGYRunning = true
		out.PIDs = pids
	}
	return out, nil
}

// Current reads the .current marker (empty when absent/invalid).
func (m *Manager) Current() string {
	raw, err := os.ReadFile(m.cfg.CurrentFile)
	if err != nil {
		return ""
	}
	name := strings.TrimSpace(string(raw))
	if !SlotNamePattern.MatchString(name) {
		return ""
	}
	return name
}

// SwitchResult describes a switch operation.
type SwitchResult struct {
	Previous string `json:"previous"`
	Current  string `json:"current"`
	Target   string `json:"target"`
	Already  bool   `json:"already"`
	Message  string `json:"message"`
}

// Switch activates <name>: it first syncs the live token back into the
// current slot, then atomically installs the target token. Unless force is
// true it refuses while an interactive agy process is running.
func (m *Manager) Switch(ctx context.Context, name string, force bool) (*SwitchResult, error) {
	name = strings.TrimSpace(name)
	if !SlotNamePattern.MatchString(name) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidName, name)
	}
	targetFile := m.slotTokenPath(name)
	if _, err := os.Stat(targetFile); err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, name)
		}
		return nil, fmt.Errorf("stat slot token: %w", err)
	}

	unlock, err := m.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()

	if !force {
		if pids, running := m.cfg.RunningChecker(m.cfg.AGYBin); running {
			return nil, &RunningError{PIDs: pids}
		}
	}

	previous := m.Current()
	if err := m.syncCurrentBackLocked(previous); err != nil {
		return nil, err
	}

	if previous == name {
		if _, err := os.Stat(m.cfg.ActiveToken); err == nil {
			if err := atomicCopyFile(targetFile, m.cfg.ActiveToken, 0o600); err != nil {
				return nil, fmt.Errorf("install active token: %w", err)
			}
		}
		if err := m.writeCurrentLocked(name); err != nil {
			return nil, err
		}
		return &SwitchResult{
			Previous: previous, Current: name, Target: name, Already: true,
			Message: fmt.Sprintf("已在槽位 %s（已回写同步）", name),
		}, nil
	}

	if err := atomicCopyFile(targetFile, m.cfg.ActiveToken, 0o600); err != nil {
		return nil, fmt.Errorf("install active token: %w", err)
	}
	if err := m.writeCurrentLocked(name); err != nil {
		return nil, err
	}
	return &SwitchResult{
		Previous: previous, Current: name, Target: name,
		Message: fmt.Sprintf("已切换 AGY 账号槽位：%s → %s", emptyAsNone(previous), name),
	}, nil
}

// Save copies the live active token into slot <name> and marks it current.
func (m *Manager) Save(name string) (*SwitchResult, error) {
	name = strings.TrimSpace(name)
	if !SlotNamePattern.MatchString(name) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidName, name)
	}
	if _, err := os.Stat(m.cfg.ActiveToken); err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNoActiveToken
		}
		return nil, fmt.Errorf("stat active token: %w", err)
	}
	unlock, err := m.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()

	previous := m.Current()
	if err := atomicCopyFile(m.cfg.ActiveToken, m.slotTokenPath(name), 0o600); err != nil {
		return nil, fmt.Errorf("save slot token: %w", err)
	}
	if err := m.writeCurrentLocked(name); err != nil {
		return nil, err
	}
	return &SwitchResult{
		Previous: previous, Current: name, Target: name,
		Message:  fmt.Sprintf("已将当前登录保存为槽位 %s", name),
	}, nil
}

// NewSlot prepares a fresh sign-in for <name>: syncs the current token back,
// removes the active token, and marks <name> current.
func (m *Manager) NewSlot(ctx context.Context, name string, force bool) (*SwitchResult, error) {
	name = strings.TrimSpace(name)
	if !SlotNamePattern.MatchString(name) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidName, name)
	}
	unlock, err := m.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()

	if !force {
		if pids, running := m.cfg.RunningChecker(m.cfg.AGYBin); running {
			return nil, &RunningError{PIDs: pids}
		}
	}
	previous := m.Current()
	if err := m.syncCurrentBackLocked(previous); err != nil {
		return nil, err
	}
	if err := os.Remove(m.cfg.ActiveToken); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("clear active token: %w", err)
	}
	if err := m.writeCurrentLocked(name); err != nil {
		return nil, err
	}
	return &SwitchResult{
		Previous: previous, Current: name, Target: name,
		Message:  fmt.Sprintf("已清空活动令牌，槽位 %s 待登录；请运行 agy 完成登录后执行 save %s", name, name),
	}, nil
}

// Remove deletes a non-active slot token.
func (m *Manager) Remove(name string) error {
	name = strings.TrimSpace(name)
	if !SlotNamePattern.MatchString(name) {
		return fmt.Errorf("%w: %q", ErrInvalidName, name)
	}
	if m.Current() == name {
		return fmt.Errorf("%w: %s", ErrActiveSlot, name)
	}
	path := m.slotTokenPath(name)
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %s", ErrNotFound, name)
		}
		return err
	}
	unlock, err := m.lock()
	if err != nil {
		return err
	}
	defer unlock()
	if m.Current() == name {
		return fmt.Errorf("%w: %s", ErrActiveSlot, name)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove slot token: %w", err)
	}
	return nil
}

// Toggle switches between exactly two saved slots.
func (m *Manager) Toggle(ctx context.Context, force bool) (*SwitchResult, error) {
	listed, err := m.List()
	if err != nil {
		return nil, err
	}
	var others []string
	for _, s := range listed.Slots {
		if !s.Active {
			others = append(others, s.Name)
		}
	}
	if len(others) != 1 {
		return nil, fmt.Errorf("toggle requires exactly two saved slots (found %d)", len(listed.Slots))
	}
	return m.Switch(ctx, others[0], force)
}

func (m *Manager) slotTokenPath(name string) string {
	return filepath.Join(m.cfg.AccountsDir, name+TokenSuffix)
}

func (m *Manager) syncCurrentBackLocked(current string) error {
	if current == "" {
		return nil
	}
	if !SlotNamePattern.MatchString(current) {
		return nil
	}
	if _, err := os.Stat(m.cfg.ActiveToken); err != nil {
		return nil // no live token to sync
	}
	if err := atomicCopyFile(m.cfg.ActiveToken, m.slotTokenPath(current), 0o600); err != nil {
		return fmt.Errorf("sync current slot back: %w", err)
	}
	return nil
}

func (m *Manager) writeCurrentLocked(name string) error {
	if err := os.MkdirAll(m.cfg.AccountsDir, 0o700); err != nil {
		return fmt.Errorf("create accounts dir: %w", err)
	}
	return writeFileAtomic(m.cfg.CurrentFile, []byte(name+"\n"), 0o600)
}

func (m *Manager) lock() (func(), error) {
	if err := os.MkdirAll(m.cfg.AccountsDir, 0o700); err != nil {
		return nil, fmt.Errorf("create accounts dir: %w", err)
	}
	f, err := os.OpenFile(m.cfg.LockFile, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	if err := flockExclusive(f.Fd()); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("acquire accounts lock: %w", err)
	}
	return func() {
		_ = funlock(f.Fd())
		_ = f.Close()
	}, nil
}

// atomicCopyFile copies src to dst via a same-directory temp file with mode.
func atomicCopyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	parent := filepath.Dir(dst)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(parent, ".slot-token.*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	renamed = true
	return nil
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(parent, ".agy-write.*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	renamed = true
	return nil
}

func emptyAsNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "none"
	}
	return s
}

// ---------------------------------------------------------------------------
// Live usage collection
// ---------------------------------------------------------------------------

// Bucket is one quota window inside a usage group.
type Bucket struct {
	ID                string   `json:"id,omitempty"`
	Name              string   `json:"name,omitempty"`
	Window            string   `json:"window,omitempty"`
	RemainingFraction *float64 `json:"remaining_fraction,omitempty"`
	RemainingPct      *float64 `json:"remaining_pct,omitempty"`
	ResetTime         string   `json:"reset_time,omitempty"`
	ResetText         string   `json:"reset_text,omitempty"`
}

// Group is a quota pool (e.g. Gemini Models, Claude and GPT models).
type Group struct {
	Name    string   `json:"name"`
	Pool    string   `json:"pool,omitempty"` // "gemini" | "tp" | ""
	Buckets []Bucket `json:"buckets"`
}

// UsageResult is the per-slot live query outcome.
type UsageResult struct {
	Slot      string  `json:"slot"`
	OK        bool    `json:"ok"`
	Groups    []Group `json:"groups,omitempty"`
	Error     string  `json:"error,omitempty"`
	FetchedAt string  `json:"fetched_at"`
}

type usageCLIResponse struct {
	Status   string `json:"status"`
	Error    string `json:"error"`
	Response string `json:"response"`
	Command  struct {
		Data struct {
			Groups []struct {
				Name    string `json:"name"`
				Buckets []struct {
					ID                string   `json:"id"`
					Name              string   `json:"name"`
					Window            string   `json:"window"`
					RemainingFraction *float64 `json:"remaining_fraction"`
					ResetTime         string   `json:"reset_time"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

// QueryUsage collects live /usage quotas for all slots (or one named slot).
// Each slot is queried with an isolated temporary HOME so the active token is
// never disturbed and no browser/profile state is touched.
func (m *Manager) QueryUsage(ctx context.Context, filter string) ([]UsageResult, error) {
	listed, err := m.List()
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(listed.Slots))
	for _, s := range listed.Slots {
		names = append(names, s.Name)
	}
	filter = strings.TrimSpace(filter)
	if filter != "" {
		if !SlotNamePattern.MatchString(filter) {
			return nil, fmt.Errorf("%w: %q", ErrInvalidName, filter)
		}
		found := false
		for _, n := range names {
			if n == filter {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, filter)
		}
		names = []string{filter}
	}
	if len(names) == 0 {
		return nil, ErrNoAccounts
	}

	current := listed.Current
	results := m.queryUsageWave(ctx, names, current)

	// Retry failed slots once more; slow cold starts under load often succeed
	// on the second attempt when binaries are already warm.
	for wave := 0; wave < UsageRetryWaves; wave++ {
		if ctx.Err() != nil {
			break
		}
		var failed []string
		for _, r := range results {
			if !r.OK {
				failed = append(failed, r.Slot)
			}
		}
		if len(failed) == 0 {
			break
		}
		retry := m.queryUsageWave(ctx, failed, current)
		byName := make(map[string]UsageResult, len(retry))
		for _, r := range retry {
			byName[r.Slot] = r
		}
		for i, r := range results {
			if rr, ok := byName[r.Slot]; ok && rr.OK {
				results[i] = rr
			}
		}
	}
	return results, nil
}

func (m *Manager) queryUsageWave(ctx context.Context, names []string, current string) []UsageResult {
	results := make([]UsageResult, len(names))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, name := range names {
		wg.Add(1)
		go func(i int, name string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = m.queryOneUsage(ctx, name, current)
		}(i, name)
	}
	wg.Wait()
	return results
}

func (m *Manager) queryOneUsage(ctx context.Context, name, current string) UsageResult {
	fetchedAt := m.cfg.Now().UTC().Format(time.RFC3339)
	res := UsageResult{Slot: name, FetchedAt: fetchedAt}

	srcToken := m.slotTokenPath(name)
	if name == current {
		if _, err := os.Stat(m.cfg.ActiveToken); err == nil {
			srcToken = m.cfg.ActiveToken
		}
	}
	if _, err := os.Stat(srcToken); err != nil {
		res.Error = "槽位令牌文件缺失"
		return res
	}

	tmpHome, err := os.MkdirTemp("", "agy-usage-*")
	if err != nil {
		res.Error = "创建临时目录失败"
		return res
	}
	defer os.RemoveAll(tmpHome)
	_ = os.Chmod(tmpHome, 0o700)

	cliDir := filepath.Join(tmpHome, filepath.FromSlash(DefaultCLIDirRel))
	if err := os.MkdirAll(cliDir, 0o700); err != nil {
		res.Error = "创建隔离 CLI 目录失败"
		return res
	}
	dstToken := filepath.Join(cliDir, ActiveTokenName)
	if err := atomicCopyFile(srcToken, dstToken, 0o600); err != nil {
		res.Error = "复制槽位令牌失败"
		return res
	}

	queryCtx, cancel := context.WithTimeout(ctx, m.cfg.ExecTimeout)
	defer cancel()

	args := []string{"-p", "/usage", "--output-format", "json", "--print-timeout", "20s"}
	var stdout []byte
	var runErr error
	var cmd commandRunner
	if m.cfg.CommandContext != nil {
		cmd = m.cfg.CommandContext(queryCtx, m.cfg.AGYBin, args...)
	} else {
		cmd = newExecCommand(queryCtx, m.cfg.AGYBin, args...)
	}
	cmd.SetEnv(m.usageEnv(tmpHome))
	cmd.SetDir(tmpHome)
	stdout, runErr = cmd.Output()

	if runErr != nil {
		msg := compactCLIError(runErr, stdout)
		if queryCtx.Err() == context.DeadlineExceeded {
			msg = "查询超时"
		}
		res.Error = msg
		return res
	}
	raw := strings.TrimSpace(string(stdout))
	if raw == "" {
		res.Error = "agy 无输出"
		return res
	}
	var parsed usageCLIResponse
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		res.Error = "解析 usage JSON 失败"
		return res
	}
	if !strings.EqualFold(parsed.Status, "SUCCESS") {
		msg := strings.TrimSpace(parsed.Error)
		if msg == "" {
			msg = strings.TrimSpace(parsed.Response)
		}
		if msg == "" {
			msg = "agy 返回非 SUCCESS"
		}
		res.Error = truncateRunes(msg, 160)
		return res
	}

	groups := make([]Group, 0, len(parsed.Command.Data.Groups))
	for _, g := range parsed.Command.Data.Groups {
		group := Group{Name: strings.TrimSpace(g.Name), Pool: classifyPool(g.Name)}
		for _, b := range g.Buckets {
			bucket := Bucket{
				ID:     strings.TrimSpace(b.ID),
				Name:   strings.TrimSpace(b.Name),
				Window: normalizeWindow(b.Window, b.ID),
			}
			if b.RemainingFraction != nil {
				frac := *b.RemainingFraction
				pct := fractionToPct(frac)
				bucket.RemainingFraction = &frac
				bucket.RemainingPct = &pct
			}
			if rt := strings.TrimSpace(b.ResetTime); rt != "" {
				bucket.ResetTime = rt
				bucket.ResetText = FormatResetCST(rt)
			}
			group.Buckets = append(group.Buckets, bucket)
		}
		groups = append(groups, group)
	}
	res.OK = true
	res.Groups = groups
	return res
}

func (m *Manager) usageEnv(tmpHome string) []string {
	env := os.Environ()
	removed := map[string]bool{
		"HOME": true,
		"XDG_CONFIG_HOME": true,
		"XDG_DATA_HOME":   true,
		"XDG_CACHE_HOME":  true,
		"XDG_STATE_HOME":  true,
		"DBUS_SESSION_BUS_ADDRESS": true,
	}
	out := make([]string, 0, len(env)+2)
	for _, entry := range env {
		k, _, ok := strings.Cut(entry, "=")
		if !ok || removed[k] {
			continue
		}
		out = append(out, entry)
	}
	out = append(out, "HOME="+tmpHome, "AGY_CLI_DISABLE_AUTO_UPDATE=true")
	return out
}

// FormatResetCST formats an ISO-8601 reset timestamp as "MM-DD HH:MM" in
// fixed UTC+8, matching the legacy quota-cache convention.
func FormatResetCST(iso string) string {
	iso = strings.TrimSpace(iso)
	if iso == "" {
		return ""
	}
	dt, err := time.Parse(time.RFC3339, iso)
	if err != nil {
		if dt2, err2 := time.Parse("2006-01-02T15:04:05Z07:00", iso); err2 == nil {
			dt = dt2
		} else {
			return ""
		}
	}
	return dt.In(cstZone).Format("01-02 15:04")
}

var cstZone = time.FixedZone("CST", 8*60*60)

func fractionToPct(frac float64) float64 {
	if frac < 0 {
		frac = 0
	}
	if frac > 1 {
		frac = 1
	}
	return roundTo(frac*100, 1)
}

func roundTo(v float64, digits int) float64 {
	pow := 1.0
	for i := 0; i < digits; i++ {
		pow *= 10
	}
	return float64(int64(v*pow+0.5)) / pow
}

func classifyPool(groupName string) string {
	s := strings.ToLower(groupName)
	switch {
	case strings.Contains(s, "gemini"):
		return "gemini"
	case strings.Contains(s, "claude"), strings.Contains(s, "gpt"):
		return "tp"
	default:
		return ""
	}
}

func normalizeWindow(window, id string) string {
	w := strings.ToLower(strings.TrimSpace(window))
	switch {
	case w == "5h" || strings.Contains(w, "5h"):
		return "5h"
	case w == "weekly" || w == "week" || strings.Contains(w, "week"):
		return "week"
	}
	id = strings.ToLower(id)
	switch {
	case strings.Contains(id, "5h"):
		return "5h"
	case strings.Contains(id, "week") || strings.Contains(id, "weekly"):
		return "week"
	}
	return w
}

func compactCLIError(runErr error, stdout []byte) string {
	raw := strings.TrimSpace(string(stdout))
	if raw != "" {
		lines := strings.Split(raw, "\n")
		return truncateRunes(strings.TrimSpace(lines[len(lines)-1]), 160)
	}
	if runErr != nil {
		return truncateRunes(runErr.Error(), 160)
	}
	return "agy 查询失败"
}

func truncateRunes(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// ---------------------------------------------------------------------------
// Quota cache (same on-disk schema as the legacy patrol quota-cache.json)
// ---------------------------------------------------------------------------

// QuotaSlot is one slot's cleaned quota snapshot.
type QuotaSlot struct {
	Slot            string   `json:"slot"`
	Active          bool     `json:"active"`
	UpdatedAt       string   `json:"updated_at,omitempty"`
	Gemini5hPct     *float64 `json:"gemini_5h_pct,omitempty"`
	Gemini5hReset   string   `json:"gemini_5h_reset,omitempty"`
	GeminiWeekPct   *float64 `json:"gemini_week_pct,omitempty"`
	GeminiWeekReset string   `json:"gemini_week_reset,omitempty"`
	Tp5hPct         *float64 `json:"tp_5h_pct,omitempty"`
	TpWeekPct       *float64 `json:"tp_week_pct,omitempty"`
}

// QuotaCache is the atomic state file consumed by the web board.
type QuotaCache struct {
	UpdatedAt string      `json:"updated_at,omitempty"`
	Slots     []QuotaSlot `json:"slots"`
}

// BuildQuotaCache maps live usage results into the board quota-cache schema.
// Results without any usable metric are skipped.
func BuildQuotaCache(results []UsageResult, current string, now time.Time) *QuotaCache {
	updatedAt := now.UTC().Format(time.RFC3339)
	cache := &QuotaCache{UpdatedAt: updatedAt, Slots: []QuotaSlot{}}
	for _, r := range results {
		if !r.OK {
			continue
		}
		slot := QuotaSlot{Slot: r.Slot, Active: r.Slot == current, UpdatedAt: updatedAt}
		for _, g := range r.Groups {
			pool := g.Pool
			if pool == "" {
				pool = classifyPool(g.Name)
			}
			for _, b := range g.Buckets {
				if b.RemainingPct == nil {
					continue
				}
				pct := *b.RemainingPct
				reset := b.ResetText
				switch pool {
				case "gemini":
					switch b.Window {
					case "5h":
						v := pct
						slot.Gemini5hPct = &v
						slot.Gemini5hReset = reset
					case "week":
						v := pct
						slot.GeminiWeekPct = &v
						slot.GeminiWeekReset = reset
					}
				case "tp":
					switch b.Window {
					case "5h":
						v := pct
						slot.Tp5hPct = &v
					case "week":
						v := pct
						slot.TpWeekPct = &v
					}
				}
			}
		}
		if slot.Gemini5hPct == nil && slot.GeminiWeekPct == nil && slot.Tp5hPct == nil && slot.TpWeekPct == nil {
			continue
		}
		cache.Slots = append(cache.Slots, slot)
	}
	if len(cache.Slots) == 0 {
		return nil
	}
	return cache
}

// ReadQuotaCache loads a quota cache file. A missing file yields nil.
func ReadQuotaCache(path string) (*QuotaCache, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, nil
	}
	var cache QuotaCache
	if err := json.Unmarshal(raw, &cache); err != nil {
		return nil, fmt.Errorf("decode quota cache: %w", err)
	}
	if cache.Slots == nil {
		cache.Slots = []QuotaSlot{}
	}
	return &cache, nil
}

// WriteQuotaCache atomically writes a 0600 quota cache file.
func WriteQuotaCache(path string, cache *QuotaCache) error {
	if cache == nil {
		return errors.New("nil quota cache")
	}
	data, err := json.MarshalIndent(cache, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeFileAtomic(path, data, 0o600)
}

// UpsertSlot inserts or replaces a slot by name, preserving order and
// de-duplicating.
func (c *QuotaCache) UpsertSlot(slot QuotaSlot) {
	if c == nil {
		return
	}
	for i := range c.Slots {
		if c.Slots[i].Slot == slot.Slot {
			c.Slots[i] = slot
			return
		}
	}
	c.Slots = append(c.Slots, slot)
}

// MergeRefresh combines freshly collected slots with the previous cache so
// errored slots keep their last known metrics. When onlySlot is non-empty, all
// other slots are preserved untouched.
func MergeRefresh(prev, fresh *QuotaCache, results []UsageResult, onlySlot string) *QuotaCache {
	now := time.Now().UTC().Format(time.RFC3339)
	out := &QuotaCache{UpdatedAt: now, Slots: []QuotaSlot{}}
	byName := map[string]QuotaSlot{}
	order := []string{}
	remember := func(s QuotaSlot) {
		if _, ok := byName[s.Slot]; !ok {
			order = append(order, s.Slot)
		}
		byName[s.Slot] = s
	}
	if prev != nil {
		for _, s := range prev.Slots {
			remember(s)
		}
	}
	if fresh != nil {
		for _, s := range fresh.Slots {
			remember(s)
		}
	}
	for _, r := range results {
		if !r.OK {
			// Keep previous metrics for failed slots when refreshing all.
			continue
		}
		if onlySlot != "" && r.Slot != onlySlot {
			continue
		}
		if s, ok := findSlot(fresh, r.Slot); ok {
			remember(s)
		}
	}
	// If a single-slot refresh failed and the slot was absent before, drop it.
	for _, name := range order {
		s := byName[name]
		if onlySlot != "" && name != onlySlot {
			out.Slots = append(out.Slots, s)
			continue
		}
		if s.Gemini5hPct == nil && s.GeminiWeekPct == nil && s.Tp5hPct == nil && s.TpWeekPct == nil {
			if onlySlot != "" && name == onlySlot {
				// Failed single refresh with no prior data: omit.
				continue
			}
		}
		out.Slots = append(out.Slots, s)
	}
	if len(out.Slots) == 0 {
		return nil
	}
	return out
}

func findSlot(c *QuotaCache, name string) (QuotaSlot, bool) {
	if c == nil {
		return QuotaSlot{}, false
	}
	for _, s := range c.Slots {
		if s.Slot == name {
			return s, true
		}
	}
	return QuotaSlot{}, false
}

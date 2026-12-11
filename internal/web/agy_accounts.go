package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"herdr-super/internal/agyaccount"
)

const (
	superAGYBodyLimit      = 4 << 10
	superAGYRefreshTimeout = 150 * time.Second
)

// agyRefreshStatus is the lightweight last-run state shown by the panel.
type agyRefreshStatus struct {
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at,omitempty"`
	OK         bool      `json:"ok"`
	Slot       string    `json:"slot,omitempty"`
	Error      string    `json:"error,omitempty"`
}

type agySwitchRequest struct {
	Slot  string `json:"slot"`
	Force bool   `json:"force"`
}

type agyUsageRefreshRequest struct {
	Slot string `json:"slot"`
}

func agyManagerFor(cfg Config) *agyaccount.Manager {
	return agyaccount.New(agyaccount.Config{
		CLIDir: cfg.AGYCLIDir,
		AGYBin: cfg.AgyBin,
		Home:   resolveHomeDir(os.Getenv),
	})
}

func (s *Server) agyRefreshStatusSnapshot() agyRefreshStatus {
	s.agyRefreshStateMu.RLock()
	defer s.agyRefreshStateMu.RUnlock()
	if s.agyLastRefresh == nil {
		return agyRefreshStatus{}
	}
	return *s.agyLastRefresh
}

func (s *Server) agyRefreshStatusPresent() (agyRefreshStatus, bool) {
	s.agyRefreshStateMu.RLock()
	defer s.agyRefreshStateMu.RUnlock()
	if s.agyLastRefresh == nil {
		return agyRefreshStatus{}, false
	}
	return *s.agyLastRefresh, true
}

func (s *Server) setAgyRefreshStatus(st agyRefreshStatus) {
	s.agyRefreshStateMu.Lock()
	cp := st
	s.agyLastRefresh = &cp
	s.agyRefreshStateMu.Unlock()
}

// serveAGYAccounts lists AGY account slots and the live process guard state.
func (s *Server) serveAGYAccounts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeAPIError(w, http.StatusMethodNotAllowed, "仅支持 GET 请求")
		return
	}
	mgr := agyManagerFor(s.cfg)
	listed, err := mgr.List()
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "读取 AGY 账号槽位失败")
		return
	}
	resp := map[string]any{
		"ok":          true,
		"configured":  listed.Configured,
		"current":     listed.Current,
		"slots":       listed.Slots,
		"agy_running": listed.AGYRunning,
		"agy_pids":    listed.PIDs,
	}
	if st, ok := s.agyRefreshStatusPresent(); ok {
		resp["refresh"] = st
	}
	writeAPIJSON(w, r, http.StatusOK, resp)
}

// serveAGYUsageRefresh runs a live /usage collection (all slots or one),
// merges the result into quota-cache.json, and returns the refreshed cache.
func (s *Server) serveAGYUsageRefresh(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeAPIError(w, http.StatusMethodNotAllowed, "仅支持 POST 请求")
		return
	}
	if !checkSuperSameSiteJSON(w, r) {
		return
	}

	var req agyUsageRefreshRequest
	if r.ContentLength != 0 {
		if err := decodeSuperAGYBody(w, r, &req); err != nil {
			writeAPIError(w, http.StatusBadRequest, "请求参数无效")
			return
		}
	}
	slot := strings.TrimSpace(req.Slot)

	if !s.agyUsageMu.TryLock() {
		writeAPIError(w, http.StatusConflict, "额度正在刷新中，请稍候")
		return
	}
	s.agyUsageRunning.Store(true)
	defer func() {
		s.agyUsageRunning.Store(false)
		s.agyUsageMu.Unlock()
	}()

	started := time.Now()
	s.setAgyRefreshStatus(agyRefreshStatus{StartedAt: started, Slot: slot})

	ctx, cancel := context.WithTimeout(r.Context(), superAGYRefreshTimeout)
	defer cancel()

	cache, results, err := s.refreshAGYUsage(ctx, slot)
	finished := time.Now()
	if err != nil {
		s.setAgyRefreshStatus(agyRefreshStatus{StartedAt: started, FinishedAt: finished, OK: false, Slot: slot, Error: err.Error()})
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":      false,
			"error":   err.Error(),
			"results": results,
		})
		return
	}
	s.setAgyRefreshStatus(agyRefreshStatus{StartedAt: started, FinishedAt: finished, OK: true, Slot: slot})
	if s.events != nil {
		s.events.Notify()
	}
	writeAPIJSON(w, r, http.StatusOK, map[string]any{
		"ok":       true,
		"slot":     slot,
		"cache":    cache,
		"results":  results,
		"refresh":  s.agyRefreshStatusSnapshot(),
	})
}

// refreshAGYUsage collects live usage, merges with the previous cache and
// atomically persists it. It returns the merged cache plus raw per-slot
// results.
func (s *Server) refreshAGYUsage(ctx context.Context, slot string) (*agyaccount.QuotaCache, []agyaccount.UsageResult, error) {
	mgr := agyManagerFor(s.cfg)
	results, err := mgr.QueryUsage(ctx, slot)
	if err != nil {
		return nil, nil, err
	}
	current := mgr.Current()
	fresh := agyaccount.BuildQuotaCache(results, current, time.Now())

	succeeded := 0
	for _, r := range results {
		if r.OK {
			succeeded++
		}
	}
	if succeeded == 0 {
		var details []string
		for _, res := range results {
			if res.Error != "" {
				details = append(details, res.Slot+": "+res.Error)
			}
		}
		msg := "所有账号额度查询失败"
		if len(details) > 0 {
			msg += "：" + strings.Join(details, "；")
		}
		return nil, results, errors.New(msg)
	}

	prev, prevErr := agyaccount.ReadQuotaCache(s.cfg.QuotaCacheFile)
	if prevErr != nil {
		prev = nil
	}
	merged := agyaccount.MergeRefresh(prev, fresh, results, slot)
	if merged == nil {
		return nil, results, errors.New("没有可用的额度数据")
	}
	if err := agyaccount.WriteQuotaCache(s.cfg.QuotaCacheFile, merged); err != nil {
		return nil, results, errors.New("写入额度缓存失败: " + err.Error())
	}
	return merged, results, nil
}

func (s *Server) serveAGYSwitch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeAPIError(w, http.StatusMethodNotAllowed, "仅支持 POST 请求")
		return
	}
	if !checkSuperSameSiteJSON(w, r) {
		return
	}
	var req agySwitchRequest
	if err := decodeSuperAGYBody(w, r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "请求参数无效")
		return
	}
	req.Slot = strings.TrimSpace(req.Slot)
	if !agyaccount.SlotNamePattern.MatchString(req.Slot) {
		writeAPIError(w, http.StatusBadRequest, "槽位名称不合法")
		return
	}

	mgr := agyManagerFor(s.cfg)
	res, err := mgr.Switch(r.Context(), req.Slot, req.Force)
	if err != nil {
		writeAGYActionError(w, err)
		return
	}
	listed, _ := mgr.List()
	writeAPIJSON(w, r, http.StatusOK, map[string]any{
		"ok":      true,
		"result":  res,
		"current": res.Current,
		"slots":   listed.Slots,
	})
}

func (s *Server) serveAGYSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeAPIError(w, http.StatusMethodNotAllowed, "仅支持 POST 请求")
		return
	}
	if !checkSuperSameSiteJSON(w, r) {
		return
	}
	var req agySwitchRequest
	if err := decodeSuperAGYBody(w, r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "请求参数无效")
		return
	}
	req.Slot = strings.TrimSpace(req.Slot)
	if !agyaccount.SlotNamePattern.MatchString(req.Slot) {
		writeAPIError(w, http.StatusBadRequest, "槽位名称不合法")
		return
	}
	mgr := agyManagerFor(s.cfg)
	res, err := mgr.Save(req.Slot)
	if err != nil {
		writeAGYActionError(w, err)
		return
	}
	listed, _ := mgr.List()
	writeAPIJSON(w, r, http.StatusOK, map[string]any{
		"ok":      true,
		"result":  res,
		"current": res.Current,
		"slots":   listed.Slots,
	})
}

func (s *Server) serveAGYRemove(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeAPIError(w, http.StatusMethodNotAllowed, "仅支持 POST 请求")
		return
	}
	if !checkSuperSameSiteJSON(w, r) {
		return
	}
	var req agySwitchRequest
	if err := decodeSuperAGYBody(w, r, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "请求参数无效")
		return
	}
	req.Slot = strings.TrimSpace(req.Slot)
	if !agyaccount.SlotNamePattern.MatchString(req.Slot) {
		writeAPIError(w, http.StatusBadRequest, "槽位名称不合法")
		return
	}
	mgr := agyManagerFor(s.cfg)
	if err := mgr.Remove(req.Slot); err != nil {
		writeAGYActionError(w, err)
		return
	}
	listed, _ := mgr.List()
	writeAPIJSON(w, r, http.StatusOK, map[string]any{
		"ok":    true,
		"slot":  req.Slot,
		"slots": listed.Slots,
	})
}

func decodeSuperAGYBody(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, superAGYBodyLimit)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing JSON value")
	}
	return nil
}

func writeAGYActionError(w http.ResponseWriter, err error) {
	var running *agyaccount.RunningError
	if errors.As(err, &running) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":          false,
			"error":       "agy 正在运行，切换会影响当前会话；确认后可强制切换",
			"code":        "agy_running",
			"agy_running": true,
			"agy_pids":    running.PIDs,
		})
		return
	}
	switch {
	case errors.Is(err, agyaccount.ErrInvalidName):
		writeAPIError(w, http.StatusBadRequest, "槽位名称不合法（仅允许字母、数字、点、下划线、连字符，1-64 位）")
	case errors.Is(err, agyaccount.ErrNotFound):
		writeAPIError(w, http.StatusNotFound, "账号槽位不存在")
	case errors.Is(err, agyaccount.ErrActiveSlot):
		writeAPIError(w, http.StatusConflict, "不能移除当前活动槽位，请先切换到其他槽位")
	case errors.Is(err, agyaccount.ErrNoActiveToken):
		writeAPIError(w, http.StatusConflict, "当前没有活动 AGY 令牌，无法保存")
	default:
		writeAPIError(w, http.StatusInternalServerError, "AGY 槽位操作失败："+err.Error())
	}
}

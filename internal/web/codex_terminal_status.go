package web

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"herdr-super/internal/terminal"
)

var (
	codexFooterContext = regexp.MustCompile(`^Context (\d{1,3})% (used|left)$`)
	codexFooterWindow  = regexp.MustCompile(`^(\d{1,9}(?:\.\d{1,3})?[KkMmBbTt]?) window$`)
	codexFooterQuota   = regexp.MustCompile(`^(5h|weekly) (\d{1,3})% left$`)
)

func readCodexTerminalStatus(ctx context.Context, cfg Config, sess superSessionSnapshot) *activeSuperStatus {
	return readCodexTerminalStatusFor(ctx, cfg, sess, "super", "super")
}

func readCodexTerminalStatusFor(ctx context.Context, cfg Config, sess superSessionSnapshot, agentName, primary string) *activeSuperStatus {
	if sess.Kind != "codex" || !statusSessionID.MatchString(sess.SessionID) || sess.PaneID == "" || cfg.Herdr == "" {
		return nil
	}
	agentName = strings.TrimSpace(agentName)
	if agentName == "" {
		agentName = "super"
	}
	primary = strings.TrimSpace(primary)
	if primary == "" {
		primary = "super"
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var args []string
	if cfg.HerdrSession != "" {
		args = append(args, "--session", cfg.HerdrSession)
	}
	read := func(tail ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, cfg.Herdr, append(args, tail...)...)
		cmd.Env = terminal.ChildEnvironment(os.Environ())
		return cmd.Output()
	}
	// A saved pane ID can outlive its agent. Verify the live Super binding
	// before reading visible lines, so scrollback cannot stand in for it.
	var live struct {
		Result struct {
			Agent struct {
				Kind   string `json:"agent"`
				PaneID string `json:"pane_id"`
			} `json:"agent"`
		} `json:"result"`
	}
	output, err := read("agent", "get", agentName)
	if err != nil || json.Unmarshal(output, &live) != nil || live.Result.Agent.Kind != "codex" || live.Result.Agent.PaneID != sess.PaneID {
		return nil
	}
	output, err = read("pane", "read", "--source", "visible", "--lines", "5", sess.PaneID)
	if err != nil {
		return nil
	}
	current := readSuperSessionSnapshotFor(cfg.SuperHome, agentName, primary)
	if current.Kind != sess.Kind || current.SessionID != sess.SessionID || current.PaneID != sess.PaneID {
		return nil
	}
	return parseCodexTerminalStatus(string(output))
}

func parseCodexTerminalStatus(output string) *activeSuperStatus {
	// Take a single visible footer row. Never combine it with older lines.
	lines := strings.Split(strings.TrimRight(output, "\r\n"), "\n")
	for i := len(lines) - 1; i >= max(0, len(lines)-3); i-- {
		status := &activeSuperStatus{Kind: "codex", Source: "terminal"}
		for _, raw := range strings.Split(lines[i], " · ") {
			item := strings.TrimSpace(raw)
			if m := codexFooterContext.FindStringSubmatch(item); m != nil {
				pct, _ := strconv.Atoi(m[1])
				if pct <= 100 {
					if m[2] == "left" {
						pct = 100 - pct
					}
					used := float64(pct)
					status.CtxPct = &used
				}
			} else if m := codexFooterWindow.FindStringSubmatch(item); m != nil {
				status.CtxWindow = m[1]
			} else if m := codexFooterQuota.FindStringSubmatch(item); m != nil {
				pct, _ := strconv.Atoi(m[2])
				if pct <= 100 {
					if m[1] == "weekly" {
						status.QuotaWeekPct = &pct
					} else {
						status.Quota5hPct = &pct
					}
				}
			}
		}
		if status.CtxPct != nil || status.CtxWindow != "" || status.Quota5hPct != nil || status.QuotaWeekPct != nil {
			return status
		}
	}
	return nil
}

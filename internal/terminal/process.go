package terminal

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"
)

var applicationEnvironmentPrefixes = [...]string{"HERDR_TTY_", "HERDR_WEB_", "SUPER_WEB_"}

// NewTtydCommand builds an exec.Cmd for ttyd with a sanitized child environment.
func NewTtydCommand(ctx context.Context, path string, args, environment []string) *exec.Cmd {
	command := exec.CommandContext(ctx, path, args...)
	command.Env = ChildEnvironment(environment)
	return command
}

// ChildEnvironment strips gateway credentials, TLS keylog hooks, and NO_COLOR
// from the environment passed to terminal subprocesses.
func ChildEnvironment(environment []string) []string {
	clean := make([]string, 0, len(environment))
	for _, entry := range environment {
		name, value, found := strings.Cut(entry, "=")
		if found && excludeChildEnvironment(strings.ToUpper(name), value) {
			continue
		}
		clean = append(clean, entry)
	}
	return clean
}

func excludeChildEnvironment(name, value string) bool {
	// Automation launchers may disable colors for captured logs. The browser
	// hosts an interactive terminal and must not inherit that setting.
	if name == "NO_COLOR" {
		return true
	}
	for _, prefix := range applicationEnvironmentPrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	if name == "SSLKEYLOGFILE" || name == "NSS_KEYLOGFILE" {
		return true
	}
	return name == "NODE_OPTIONS" && strings.Contains(strings.ToLower(value), "--tls-keylog")
}

// StopProcess signals a child process with Interrupt and falls back to Kill
// if it does not exit within a short grace period.
func StopProcess(process *os.Process, childExit <-chan error) {
	if process == nil {
		return
	}
	if err := process.Signal(os.Interrupt); errors.Is(err, os.ErrProcessDone) {
		return
	}
	select {
	case <-childExit:
		return
	case <-time.After(time.Second):
		_ = process.Kill()
		select {
		case <-childExit:
		case <-time.After(time.Second):
		}
	}
}

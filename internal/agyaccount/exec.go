package agyaccount

import (
	"context"
	"os/exec"
)

// execCommandAdapter wraps *exec.Cmd to satisfy commandRunner while allowing
// tests to inject a fake command factory.
type execCommandAdapter struct {
	cmd *exec.Cmd
}

func (a *execCommandAdapter) Run() error { return a.cmd.Run() }

func (a *execCommandAdapter) Output() ([]byte, error) { return a.cmd.Output() }

func (a *execCommandAdapter) SetEnv(env []string) { a.cmd.Env = env }

func (a *execCommandAdapter) SetDir(dir string) { a.cmd.Dir = dir }

func newExecCommand(ctx context.Context, name string, args ...string) commandRunner {
	return &execCommandAdapter{cmd: exec.CommandContext(ctx, name, args...)}
}

//go:build linux

package agyaccount

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// defaultAGYRunning scans /proc for live agy processes. One-shot usage probes
// (args contain "/usage") are excluded because they run against an isolated
// HOME and never touch the active token.
func defaultAGYRunning(bin string) ([]int, bool) {
	target := resolveExecutablePath(bin)
	self := os.Getpid()
	var pids []int

	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, false
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 || pid == self {
			continue
		}
		cmdlineRaw, err := os.ReadFile("/proc/" + entry.Name() + "/cmdline")
		if err != nil {
			continue
		}
		cmdline := string(cmdlineRaw)
		if cmdline == "" {
			continue
		}
		args := strings.Split(cmdline, "\x00")
		if len(args) == 0 || args[0] == "" {
			continue
		}
		if isUsageProbeArgs(args[1:]) {
			continue
		}

		matched := false
		if exe, err := os.Readlink("/proc/" + entry.Name() + "/exe"); err == nil {
			if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil {
				exe = resolved
			}
			if target != "" && exe == target {
				matched = true
			}
		}
		if !matched {
			argv0 := args[0]
			if target != "" && (argv0 == bin || argv0 == target || argv0 == filepath.Join(target)) {
				matched = true
			}
			if !matched && target != "" && filepath.Base(argv0) == filepath.Base(target) &&
				strings.HasPrefix(cmdline, bin+"\x00") {
				matched = true
			}
		}
		if matched {
			pids = append(pids, pid)
		}
	}
	sort.Ints(pids)
	return pids, len(pids) > 0
}

func isUsageProbeArgs(args []string) bool {
	for _, a := range args {
		if a == "/usage" {
			return true
		}
	}
	return false
}

func resolveExecutablePath(bin string) string {
	bin = strings.TrimSpace(bin)
	if bin == "" {
		return ""
	}
	if strings.ContainsAny(bin, `/\`) {
		if abs, err := filepath.Abs(bin); err == nil {
			bin = abs
		}
		if resolved, err := filepath.EvalSymlinks(bin); err == nil {
			return filepath.Clean(resolved)
		}
		return filepath.Clean(bin)
	}
	if path, err := exec.LookPath(bin); err == nil {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			return filepath.Clean(resolved)
		}
		return filepath.Clean(path)
	}
	return bin
}

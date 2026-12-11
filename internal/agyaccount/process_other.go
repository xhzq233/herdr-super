//go:build !linux

package agyaccount

import (
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// defaultAGYRunning uses pgrep on non-Linux unices (macOS). It returns no
// result when pgrep is unavailable; the switch path then proceeds.
func defaultAGYRunning(bin string) ([]int, bool) {
	bin = strings.TrimSpace(bin)
	if bin == "" {
		bin = "agy"
	}
	pattern := "^" + regexp.QuoteMeta(bin) + `([[:space:]]|$)`
	out, err := exec.Command("pgrep", "-f", pattern).Output()
	if err != nil {
		return nil, false
	}
	var pids []int
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if pid, err := strconv.Atoi(strings.TrimSpace(line)); err == nil {
			pids = append(pids, pid)
		}
	}
	return pids, len(pids) > 0
}

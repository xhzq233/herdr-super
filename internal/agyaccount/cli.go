package agyaccount

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// IsCLIInvocation reports whether the binary should run the integrated agy
// slot CLI instead of the web server: an explicit "agy"/"agy-switch" first
// argument, or invocation through an agy-switch symlink (argv0 basename).
func IsCLIInvocation(argv0 string, args []string) bool {
	if filepath.Base(strings.TrimSpace(argv0)) == "agy-switch" {
		return true
	}
	if len(args) > 0 {
		switch strings.TrimSpace(args[0]) {
		case "agy", "agy-switch":
			return true
		}
	}
	return false
}

// CLIArgs strips the leading "agy"/"agy-switch" subcommand alias.
func CLIArgs(argv0 string, args []string) []string {
	if filepath.Base(strings.TrimSpace(argv0)) == "agy-switch" {
		return args
	}
	if len(args) > 0 {
		switch strings.TrimSpace(args[0]) {
		case "agy", "agy-switch":
			return args[1:]
		}
	}
	return args
}

// RunCLI executes the native agy slot/usage command line. It returns a process
// exit code and never calls os.Exit itself.
func RunCLI(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if getenv == nil {
		getenv = os.Getenv
	}

	home := strings.TrimSpace(getenv("HOME"))
	agyBin := firstNonEmpty(getenv("SUPER_AGY_BIN"), "agy")
	cfg := DefaultConfig(home, agyBin)
	if cliDir := strings.TrimSpace(getenv("SUPER_AGY_CLI_DIR")); cliDir != "" {
		cfg.CLIDir = cliDir
	}
	mgr := New(cfg)

	cmd := ""
	if len(args) > 0 {
		cmd = strings.TrimSpace(args[0])
	}
	rest := args
	if cmd != "" {
		rest = args[1:]
	}

	switch cmd {
	case "", "status", "list", "ls":
		return cliList(mgr, rest, stdout, stderr)
	case "-h", "--help", "help":
		fmt.Fprint(stdout, CLIUsage())
		return 0
	case "usage", "u":
		return cliUsage(mgr, rest, stdout, stderr, getenv)
	case "switch", "use":
		return cliSwitch(mgr, rest, stdout, stderr)
	case "toggle":
		return cliToggle(mgr, rest, stdout, stderr)
	case "save":
		return cliSave(mgr, rest, stdout, stderr)
	case "new":
		return cliNew(mgr, rest, stdout, stderr)
	case "rm", "remove", "delete":
		return cliRemove(mgr, rest, stdout, stderr)
	default:
		// Bare slot name acts as switch, matching agy-switch <name>.
		if SlotNamePattern.MatchString(cmd) {
			return cliSwitch(mgr, args, stdout, stderr)
		}
		fmt.Fprintf(stderr, "未知子命令: %s\n\n%s", cmd, CLIUsage())
		return 2
	}
}

// CLIUsage is the help text for the integrated command.
func CLIUsage() string {
	return `Usage:
  herdr-super-web agy [list]                 Show current & saved AGY account slots
  herdr-super-web agy usage [name] [--json] [--write-cache]
                                             Show live /usage quotas (all slots or one)
  herdr-super-web agy switch <name> [--force]
                                             Switch active slot (syncs current back first)
  herdr-super-web agy toggle [--force]        Toggle between exactly two slots
  herdr-super-web agy save <name>            Save current active token into a slot
  herdr-super-web agy new <name> [--force]   Save current slot, clear token to sign in anew
  herdr-super-web agy rm <name>              Remove a non-active slot

Environment:
  SUPER_AGY_CLI_DIR       AGY CLI config dir (default $HOME/.gemini/antigravity-cli)
  SUPER_AGY_BIN           agy executable (default agy)
  SUPER_QUOTA_CACHE_FILE  quota-cache.json path for usage --write-cache
  SUPER_HOME              Super workspace (default $HOME/super), used for the cache
`
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func parseCLIFlags(args []string) (positional []string, jsonOut bool, force bool, writeCache bool, err error) {
	for _, a := range args {
		switch {
		case a == "--json":
			jsonOut = true
		case a == "--force" || a == "-f":
			force = true
		case a == "--write-cache":
			writeCache = true
		case strings.HasPrefix(a, "--"):
			return nil, false, false, false, fmt.Errorf("unknown flag: %s", a)
		default:
			positional = append(positional, a)
		}
	}
	return positional, jsonOut, force, writeCache, nil
}

func cliList(mgr *Manager, args []string, stdout, stderr io.Writer) int {
	pos, jsonOut, _, _, err := parseCLIFlags(args)
	if err != nil {
		fmt.Fprintln(stderr, "Error:", err)
		return 2
	}
	if len(pos) > 0 {
		fmt.Fprintf(stderr, "Error: list takes no arguments (got %q)\n", pos[0])
		return 2
	}
	listed, err := mgr.List()
	if err != nil {
		fmt.Fprintln(stderr, "Error:", err)
		return 1
	}
	if jsonOut {
		return writeCLIJSON(stdout, listed)
	}
	fmt.Fprintln(stdout, "AGY account slots:")
	if len(listed.Slots) == 0 {
		fmt.Fprintln(stdout, "  (no saved accounts)")
	}
	for _, s := range listed.Slots {
		if s.Active {
			fmt.Fprintf(stdout, "  * %s (active)\n", s.Name)
		} else {
			fmt.Fprintf(stdout, "    %s\n", s.Name)
		}
	}
	if listed.AGYRunning {
		fmt.Fprintf(stdout, "  ! agy is running (pids: %s); switch requires --force\n", strings.Join(itoaSlice(listed.PIDs), ","))
	}
	return 0
}

func cliUsage(mgr *Manager, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	pos, jsonOut, _, writeCache, err := parseCLIFlags(args)
	if err != nil {
		fmt.Fprintln(stderr, "Error:", err)
		return 2
	}
	var filter string
	if len(pos) > 0 {
		filter = pos[0]
	}
	results, err := mgr.QueryUsage(context.Background(), filter)
	if err != nil {
		fmt.Fprintln(stderr, "Error:", err)
		return 1
	}
	if jsonOut {
		if code := writeCLIJSON(stdout, map[string]any{"results": results}); code != 0 {
			return 1
		}
	} else {
		printUsageText(stdout, results)
	}
	if writeCache {
		current := mgr.Current()
		cache := BuildQuotaCache(results, current, mgr.cfg.Now())
		if cache == nil {
			fmt.Fprintln(stderr, "Error: no usable quota data to write")
			return 1
		}
		cachePath := resolveQuotaCachePath(getenv)
		if prev, rerr := ReadQuotaCache(cachePath); rerr == nil {
			cache = MergeRefresh(prev, cache, results, filter)
		}
		if err := WriteQuotaCache(cachePath, cache); err != nil {
			fmt.Fprintln(stderr, "Error writing quota cache:", err)
			return 1
		}
		fmt.Fprintf(stdout, "Wrote quota cache: %s\n", cachePath)
	}
	return 0
}

func printUsageText(stdout io.Writer, results []UsageResult) {
	fmt.Fprintln(stdout, "AGY account quotas (reset times UTC+8):")
	for _, r := range results {
		mark := " "
		if r.Slot == "" {
			mark = "?"
		}
		fmt.Fprintf(stdout, "\n%s %s\n", mark, r.Slot)
		if !r.OK {
			fmt.Fprintf(stdout, "    ERROR: %s\n", r.Error)
			continue
		}
		for _, g := range r.Groups {
			parts := []string{}
			for _, b := range g.Buckets {
				if b.RemainingPct == nil {
					continue
				}
				win := b.Window
				if win == "" {
					win = b.Name
				}
				rst := b.ResetText
				if rst == "" {
					rst = "-"
				}
				parts = append(parts, fmt.Sprintf("%s: %.1f%% (reset %s)", win, *b.RemainingPct, rst))
			}
			if len(parts) > 0 {
				fmt.Fprintf(stdout, "    %-24s %s\n", g.Name, strings.Join(parts, " | "))
			}
		}
	}
}

func cliSwitch(mgr *Manager, args []string, stdout, stderr io.Writer) int {
	pos, _, force, _, err := parseCLIFlags(args)
	if err != nil {
		fmt.Fprintln(stderr, "Error:", err)
		return 2
	}
	if len(pos) != 1 {
		fmt.Fprintln(stderr, "Usage: agy switch <name> [--force]")
		return 2
	}
	res, err := mgr.Switch(context.Background(), pos[0], force)
	if err != nil {
		printCLIError(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, res.Message)
	return 0
}

func cliToggle(mgr *Manager, args []string, stdout, stderr io.Writer) int {
	_, _, force, _, err := parseCLIFlags(args)
	if err != nil {
		fmt.Fprintln(stderr, "Error:", err)
		return 2
	}
	res, err := mgr.Toggle(context.Background(), force)
	if err != nil {
		printCLIError(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, res.Message)
	return 0
}

func cliSave(mgr *Manager, args []string, stdout, stderr io.Writer) int {
	pos, _, _, _, err := parseCLIFlags(args)
	if err != nil {
		fmt.Fprintln(stderr, "Error:", err)
		return 2
	}
	if len(pos) != 1 {
		fmt.Fprintln(stderr, "Usage: agy save <name>")
		return 2
	}
	res, err := mgr.Save(pos[0])
	if err != nil {
		printCLIError(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, res.Message)
	return 0
}

func cliNew(mgr *Manager, args []string, stdout, stderr io.Writer) int {
	pos, _, force, _, err := parseCLIFlags(args)
	if err != nil {
		fmt.Fprintln(stderr, "Error:", err)
		return 2
	}
	if len(pos) != 1 {
		fmt.Fprintln(stderr, "Usage: agy new <name> [--force]")
		return 2
	}
	res, err := mgr.NewSlot(context.Background(), pos[0], force)
	if err != nil {
		printCLIError(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, res.Message)
	return 0
}

func cliRemove(mgr *Manager, args []string, stdout, stderr io.Writer) int {
	pos, _, _, _, err := parseCLIFlags(args)
	if err != nil {
		fmt.Fprintln(stderr, "Error:", err)
		return 2
	}
	if len(pos) != 1 {
		fmt.Fprintln(stderr, "Usage: agy rm <name>")
		return 2
	}
	if err := mgr.Remove(pos[0]); err != nil {
		printCLIError(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "Removed account slot %s\n", pos[0])
	return 0
}

func printCLIError(stderr io.Writer, err error) {
	var running *RunningError
	if errors.As(err, &running) {
		fmt.Fprintln(stderr, "Error: agy is currently running. Exit agy first, or pass --force.")
		return
	}
	fmt.Fprintln(stderr, "Error:", err)
}

func writeCLIJSON(w io.Writer, v any) int {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		fmt.Fprintln(os.Stderr, "Error encoding JSON:", err)
		return 1
	}
	return 0
}

func resolveQuotaCachePath(getenv func(string) string) string {
	if p := strings.TrimSpace(getenv("SUPER_QUOTA_CACHE_FILE")); p != "" {
		return p
	}
	superHome := strings.TrimSpace(getenv("SUPER_HOME"))
	if superHome == "" {
		superHome = filepath.Join(strings.TrimSpace(getenv("HOME")), "super")
	}
	return filepath.Join(superHome, "state", "quota-cache.json")
}

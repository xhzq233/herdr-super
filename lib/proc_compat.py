"""Cross-platform (Linux /proc + macOS ps/lsof/pgrep) process inspection helpers.

Pure Python 3.8+ standard library with dependency injection hooks for unit testing
both Linux and macOS code paths on either OS.
"""

from __future__ import annotations

import datetime
import os
import subprocess
import sys
from typing import Callable, Optional


def is_darwin(platform: str | None = None) -> bool:
    return (platform or sys.platform) == "darwin"


def is_linux(platform: str | None = None) -> bool:
    return (platform or sys.platform).startswith("linux")


def _coerce_pid(pid: int | str | None) -> Optional[int]:
    if pid is None or isinstance(pid, bool):
        return None
    try:
        val = int(pid)
    except (TypeError, ValueError):
        return None
    return val if val > 0 else None


def pid_alive(pid: int | str | None) -> bool:
    """Return True if process `pid` exists (via `os.kill(pid, 0)`)."""
    p = _coerce_pid(pid)
    if p is None:
        return False
    try:
        os.kill(p, 0)
        return True
    except PermissionError:
        return True
    except OSError:
        return False


def list_open_files(
    pid: int | str | None,
    *,
    platform: str | None = None,
    proc_root: str = "/proc",
    runner: Callable[..., subprocess.CompletedProcess] = subprocess.run,
    listdir: Callable[[str], list[str]] = os.listdir,
    readlink: Callable[[str], str] = os.readlink,
) -> list[str]:
    """List open file paths for `pid`.

    - Linux: reads `/proc/<pid>/fd/*` via `os.readlink`.
    - macOS: runs `lsof -Fn -p <pid>` and parses `n<path>` lines.
    """
    p = _coerce_pid(pid)
    if p is None:
        return []
    if is_darwin(platform):
        try:
            proc = runner(
                ["lsof", "-Fn", "-p", str(p)],
                capture_output=True,
                text=True,
                timeout=5,
            )
        except (OSError, subprocess.SubprocessError):
            return []
        if proc.returncode != 0 and not (proc.stdout or "").strip():
            return []
        out: list[str] = []
        for line in (proc.stdout or "").splitlines():
            if line.startswith("n") and len(line) > 1:
                out.append(line[1:])
        return out

    fd_dir = os.path.join(proc_root, str(p), "fd")
    try:
        names = listdir(fd_dir)
    except OSError:
        return []
    out = []
    for fn in names:
        try:
            out.append(readlink(os.path.join(fd_dir, fn)))
        except OSError:
            continue
    return out


def _linux_proc_ticks(pid: int, *, proc_root: str = "/proc") -> Optional[int]:
    try:
        with open(os.path.join(proc_root, str(pid), "stat"), "rb") as fh:
            raw = fh.read().decode("utf-8", "replace")
        return int(raw[raw.rindex(")") + 2 :].split()[19])
    except (OSError, ValueError, IndexError):
        return None


def _darwin_lstart(
    pid: int,
    *,
    runner: Callable[..., subprocess.CompletedProcess] = subprocess.run,
) -> Optional[str]:
    env = dict(os.environ)
    env["LC_ALL"] = "C"
    try:
        proc = runner(
            ["ps", "-o", "lstart=", "-p", str(pid)],
            capture_output=True,
            text=True,
            env=env,
            timeout=5,
        )
    except (OSError, subprocess.SubprocessError):
        return None
    if proc.returncode != 0:
        return None
    raw = " ".join((proc.stdout or "").strip().split())
    return raw or None


def proc_start_time(
    pid: int | str | None,
    *,
    platform: str | None = None,
    proc_root: str = "/proc",
    runner: Callable[..., subprocess.CompletedProcess] = subprocess.run,
    clk_tck: Optional[int] = None,
) -> Optional[float]:
    """Return process start time as float epoch seconds, or None if unavailable."""
    p = _coerce_pid(pid)
    if p is None:
        return None
    if is_darwin(platform):
        lstart = _darwin_lstart(p, runner=runner)
        if not lstart:
            return None
        try:
            dt = datetime.datetime.strptime(lstart, "%a %b %d %H:%M:%S %Y")
            return float(dt.timestamp())
        except (ValueError, OverflowError):
            return None

    ticks = _linux_proc_ticks(p, proc_root=proc_root)
    if ticks is None:
        return None
    try:
        with open(os.path.join(proc_root, "stat"), encoding="ascii", errors="replace") as fh:
            btime = next(int(line.split()[1]) for line in fh if line.startswith("btime "))
        tck = clk_tck if clk_tck is not None else os.sysconf("SC_CLK_TCK")
        if not tck or tck <= 0:
            return None
        return float(btime + ticks / tck)
    except (OSError, ValueError, StopIteration):
        return None


def proc_identity_token(
    pid: int | str | None,
    *,
    platform: str | None = None,
    proc_root: str = "/proc",
    runner: Callable[..., subprocess.CompletedProcess] = subprocess.run,
) -> Optional[str]:
    """Return a stable per-process identity token to detect PID reuse.

    - Linux: `linux:<pid>:<starttime_ticks>`
    - macOS: `darwin:<pid>:<lstart_str>`
    """
    p = _coerce_pid(pid)
    if p is None:
        return None
    if is_darwin(platform):
        lstart = _darwin_lstart(p, runner=runner)
        if not lstart:
            return None
        return f"darwin:{p}:{lstart}"

    if is_linux(platform):
        ticks = _linux_proc_ticks(p, proc_root=proc_root)
        if ticks is None:
            return None
        return f"linux:{p}:{ticks}"

    return f"posix:{p}" if pid_alive(p) else None


def find_pids_by_pattern(
    pattern: str,
    *,
    runner: Callable[..., subprocess.CompletedProcess] = subprocess.run,
) -> list[int]:
    """Find PIDs matching a full command-line regex pattern via `pgrep -f`."""
    if not pattern:
        return []
    try:
        proc = runner(["pgrep", "-f", pattern], capture_output=True, text=True, timeout=5)
    except (OSError, subprocess.SubprocessError):
        return []
    if proc.returncode not in (0, 1):
        return []
    pids: set[int] = set()
    for line in (proc.stdout or "").splitlines():
        p = _coerce_pid(line.strip())
        if p is not None:
            pids.add(p)
    return sorted(pids)


def service_status_hint(
    service_name: str = "super-trajectory-sync",
    *,
    platform: str | None = None,
) -> str:
    """Return an OS-appropriate command hint for checking a background service."""
    if is_darwin(platform):
        return f"launchctl list | grep {service_name}"
    return f"systemctl --user status {service_name}"

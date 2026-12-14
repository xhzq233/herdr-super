#!/usr/bin/env python3
"""Linux Codex Super Stop. Arm one event watch per turn, then release Codex."""
import ctypes
import datetime
import json
import mmap
import os
from pathlib import Path
import runpy
import select
import sys
import time
import traceback

sync = runpy.run_path(str(Path(__file__).with_name("super-trajectory-sync.py")))
HOME = Path(sync["SUPER"])


def _session_files():
    files = [HOME / "state/super-session.json"]
    sess_dir = HOME / "state/super-sessions"
    if sess_dir.is_dir():
        files.extend(
            sorted(p for p in sess_dir.iterdir() if p.suffix == ".json" and not p.name.startswith("."))
        )
    return files


def _matches_recorded_codex_super(want):
    for path in _session_files():
        try:
            info = json.loads(path.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            continue
        if (
            isinstance(info, dict)
            and info.get("kind") == "codex"
            and str(info.get("session_id") or "").strip().lower() == want
        ):
            return True
    return False


def active(sid, *, allow_capture=False):
    want = str(sid or "").strip().lower()
    if not want:
        return False
    if _matches_recorded_codex_super(want):
        return True
    if not allow_capture:
        return False
    pane_id = (os.environ.get("HERDR_PANE_ID") or "").strip()
    if not pane_id:
        return False
    try:
        team_mod = sync["load_team"]()
        sc = sync["super_config"]
        cfg = sc.load_config(str(HOME))
        live = team_mod.live_agents()
        for sname in sc.all_super_names(cfg):
            agent = live.get(sname)
            if isinstance(agent, dict) and agent.get("pane_id") == pane_id and agent.get("agent") == "codex":
                team_mod.capture_super_session(pane_id, kind="codex", via="stop-hook", super_name=sname)
                if _matches_recorded_codex_super(want):
                    return True
                scfg = sc.super_profile_config(cfg, super_name=sname)
                team_mod.write_super_session(
                    want,
                    pane_id,
                    "stop-hook",
                    kind="codex",
                    model=str(scfg.get("model") or ""),
                    effort=str(scfg.get("effort") or ""),
                    super_name=sname,
                    cfg=cfg,
                )
                return True
    except Exception:
        return False
    return False


def watch(path):
    libc = ctypes.CDLL(None, use_errno=True)
    fd = libc.inotify_init1(os.O_CLOEXEC)
    if fd < 0 or libc.inotify_add_watch(fd, os.fsencode(path), 0x002) < 0:  # IN_MODIFY
        err = ctypes.get_errno()
        raise OSError(err, os.strerror(err))
    return fd


def records(stream, fd, turn, timeout=60):
    """Seek backwards to this turn. Consume complete lines once, including queued writes."""
    yield json.loads(stream.readline())
    with mmap.mmap(stream.fileno(), 0, access=mmap.ACCESS_READ) as data:
        end = len(data)
        while True:
            pos = data.rfind(b'"task_started"', 0, end)
            if pos < 0:
                stream.seek(0)
                break
            end = data.rfind(b'\n', 0, pos) + 1
            stream.seek(end)
            line = stream.readline()
            if line.endswith(b'\n') and turn.encode() in line:
                rec = json.loads(line)
                payload = rec.get("payload") or {}
                if rec.get("type") == "event_msg" and payload.get("turn_id") == turn and payload.get("type") == "task_started":
                    stream.seek(end)
                    break
    deadline = time.monotonic() + timeout
    while True:
        offset = stream.tell()
        line = stream.readline()
        if line.endswith(b'\n'):
            yield json.loads(line)
            continue
        stream.seek(offset)
        remaining = deadline - time.monotonic()
        if remaining <= 0 or not select.select([fd], [], [], remaining)[0]:
            raise TimeoutError(f"missing task_complete {turn}")
        os.read(fd, 65536)


def post(sid, turn, stream, fd):
    parsed = sync["parse_codex_super_turn"](stream.name, anchor="turn:" + turn,
                                           records=records(stream, fd, turn))
    if not parsed["ready"] or not parsed["tid"] or not active(sid):
        print(turn, "skipped", parsed["binding"], flush=True)
        return
    parsed["turn"]["codex_turn"] = (sid, turn)
    writer = sync["PanelWriter"]()
    for _ in range(sync["POST_RETRIES"]):
        result = writer._post(parsed["tid"], parsed["text"] or sync["SUPER_EMPTY_FALLBACK"],
                              "codex:" + turn, parsed["binding"], parsed["turn"])
        if result != sync["RETRY"]:
            return
    raise RuntimeError(f"panel failed {turn}")


def main():
    event = json.load(sys.stdin)
    sid, turn = event.get("session_id"), event.get("turn_id")
    if event.get("hook_event_name") != "Stop" or not all(
            isinstance(v, str) and sync["UUID_RE"].fullmatch(v) for v in (sid, turn)):
        return
    if not active(sid, allow_capture=True):
        return
    path = event.get("transcript_path")
    if not path or os.path.realpath(path) != os.path.realpath(sync["codex_rollout_path"](sid)):
        raise ValueError("unexpected Super transcript")
    with open(path, "rb") as stream:
        meta = json.loads(stream.readline())
        if meta["type"] != "session_meta" or meta["payload"].get("id") != sid:
            raise ValueError("session mismatch")
        stream.seek(0)
        fd = watch(path)
        log = os.open(HOME / "jobs/codex-super-stop.log", os.O_CREAT | os.O_APPEND | os.O_WRONLY, 0o600)
        # Stop is synchronous. Codex cannot emit task_complete until its pipes close.
        if os.fork():
            return
        os.setsid()
        os.dup2(os.open(os.devnull, os.O_RDONLY), 0)
        os.dup2(log, 1)
        os.dup2(log, 2)
        print(datetime.datetime.now().isoformat(), sid, turn, flush=True)
        try:
            post(sid, turn, stream, fd)
        except Exception:
            traceback.print_exc()


if __name__ == "__main__":
    main()

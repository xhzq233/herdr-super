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


def active(sid):
    info = json.loads((HOME / "state/super-session.json").read_text())
    return info.get("kind") == "codex" and info.get("session_id") == sid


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
    if not active(sid):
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

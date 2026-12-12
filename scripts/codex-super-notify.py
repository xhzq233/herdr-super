#!/usr/bin/env python3
"""Codex Super notify hook.

Codex calls `notify` programs after each turn with one JSON argument
(`{"type": "agent-turn-complete", "thread-id", "turn-id", "cwd", "last-assistant-message", ...}`).
We atomically drop a spool event into `$SUPER_HOME/jobs/super-events/` so
`super-trajectory-sync.py` can resolve the completed turn and post its reply
to its source thread. Never raises / never prints: must not disturb the Codex TUI.
"""
import glob
import json
import os
import secrets
import sys
import time


def _events_dir():
    override = (os.environ.get("SUPER_SUPER_EVENTS_DIR") or "").strip()
    if override:
        return os.path.abspath(os.path.expanduser(override))
    home = (os.environ.get("SUPER_HOME") or os.environ.get("SUPER_DIR") or "").strip() or "~/super"
    return os.path.join(os.path.abspath(os.path.expanduser(home)), "jobs", "super-events")


def _rollout_path(sid):
    if not sid:
        return ""
    codex_home = os.path.abspath(os.path.expanduser(os.environ.get("CODEX_HOME") or "~/.codex"))
    hits = glob.glob(os.path.join(codex_home, "sessions", "*", "*", "*", f"rollout-*{sid}.jsonl"))
    if not hits:
        return ""
    return max(hits, key=lambda p: os.path.getmtime(p))


def main(argv):
    raw = argv[-1] if len(argv) > 1 else ""
    try:
        payload = json.loads(raw)
    except ValueError:
        return 0
    if not isinstance(payload, dict) or payload.get("type") != "agent-turn-complete":
        return 0
    sid = str(payload.get("thread-id") or payload.get("thread_id") or "").strip().lower()
    pane_id = (os.environ.get("HERDR_PANE_ID") or "").strip()
    if not sid and not pane_id:
        return 0
    text = str(payload.get("last-assistant-message") or "").strip()
    tpath = _rollout_path(sid)
    try:
        size = os.path.getsize(tpath) if tpath else 0
    except OSError:
        size = 0
    turn_id = str(payload.get("turn-id") or "").strip()
    now = time.time()
    event = {
        "version": 1,
        "source": "codex",
        "role": "super",
        "event": "Stop",
        "kind": "auto" if text else "empty",
        "session_id": sid,
        "pane_id": pane_id,
        "cwd": str(payload.get("cwd") or os.getcwd()),
        "transcript_path": tpath,
        "anchor": f"turn:{turn_id}" if turn_id else f"sz:{size}",
        "text": text,
        "error": "",
        "error_details": "",
        "ts": now,
    }
    spool = _events_dir()
    os.makedirs(spool, mode=0o700, exist_ok=True)
    uid = secrets.token_hex(4)
    final = os.path.join(spool, f"{int(now * 1000)}-{os.getpid()}-{uid}.json")
    tmp = os.path.join(spool, f".tmp.{os.getpid()}.{uid}")
    with open(tmp, "w", encoding="utf-8") as fh:
        fh.write(json.dumps(event, ensure_ascii=False) + "\n")
    os.replace(tmp, final)
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main(sys.argv))
    except Exception:  # noqa: BLE001 - never disturb Codex
        sys.exit(0)

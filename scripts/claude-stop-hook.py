#!/usr/bin/env python3
"""Claude Worker / Super 进程级 Stop / StopFailure 异步 Hook：仅过滤并原子写盘到 spool 目录。

通过 `team run --kind claude`（`$SUPER_HOME/jobs/claude-hooks.json`，默认 role=worker）与
`team up --kind claude`（`$SUPER_HOME/jobs/claude-super-hooks.json`，`SUPER_HOOK_ROLE=super`）
传入 `--settings` 注入，不改 ~/.claude/settings.json，零全局入侵；不在 hook 内阻塞，耗时 <20ms。
消费、记录 thread_to_super 消息、上板写入与非阻塞投递均由 super-trajectory-sync.py 统一完成。
"""

from __future__ import annotations

import json
import os
import sys
import time
import uuid


def resolve_hook_role(env=None):
    environ = env if env is not None else os.environ
    role = (environ.get("SUPER_HOOK_ROLE") or "worker").strip().lower()
    return "super" if role == "super" else "worker"


def resolve_events_dir(events_dir=None, env=None, role=None):
    if events_dir:
        return os.path.abspath(os.path.expanduser(str(events_dir)))
    environ = env if env is not None else os.environ
    resolved_role = (
        ("super" if str(role).strip().lower() == "super" else "worker")
        if role is not None
        else resolve_hook_role(environ)
    )
    if resolved_role == "super":
        override = (environ.get("SUPER_SUPER_EVENTS_DIR") or "").strip()
        if override:
            return os.path.abspath(os.path.expanduser(override))
        subdir = "super-events"
    else:
        override = (environ.get("SUPER_THREAD_EVENTS_DIR") or "").strip()
        if override:
            return os.path.abspath(os.path.expanduser(override))
        subdir = "thread-events"
    super_home = (environ.get("SUPER_HOME") or environ.get("SUPER_DIR") or "").strip()
    if super_home:
        return os.path.join(os.path.abspath(os.path.expanduser(super_home)), "jobs", subdir)
    return os.path.join(os.path.abspath(os.path.expanduser("~/super")), "jobs", subdir)


def _super_transcript_path(session_id, env):
    if not session_id or not all(ch in "0123456789abcdef-" for ch in session_id):
        return ""
    home = env.get("CLAUDE_CONFIG_DIR") or env.get("CLAUDE_HOME") or "~/.claude"
    projects = os.path.join(os.path.expanduser(home), "projects")
    try:
        for entry in sorted(os.listdir(projects)):
            path = os.path.join(projects, entry, f"{session_id}.jsonl")
            if os.path.isfile(path):
                return path
    except OSError:
        pass
    return ""


def _transcript_anchor(transcript_path):
    """用 transcript 文件大小 + 尾部最近一条记录的 uuid 构造锚点，防止相邻两轮相同短回复被误去重。"""
    if not transcript_path:
        return f"ts:{time.time_ns()}"
    try:
        st = os.stat(transcript_path)
    except OSError:
        return f"ts:{time.time_ns()}"
    tail_id = ""
    try:
        with open(transcript_path, "rb") as f:
            if st.st_size > 32768:
                f.seek(st.st_size - 32768)
                f.readline()
            lines = f.read(max(0, st.st_size - f.tell())).splitlines()
        for raw in reversed(lines):
            if not raw.strip():
                continue
            try:
                rec = json.loads(raw)
            except ValueError:
                continue
            if isinstance(rec, dict):
                uid = rec.get("uuid") or rec.get("requestId")
                if isinstance(uid, str) and uid:
                    tail_id = uid
                    break
    except OSError:
        pass
    return f"sz:{st.st_size}:{tail_id}" if tail_id else f"sz:{st.st_size}"


def _clip_text(value, limit=120):
    s = " ".join(str(value or "").split())
    if len(s) <= limit:
        return s
    return s[: limit - 1] + "…"


def _summarize_background_tasks(raw):
    if not raw:
        return []
    if not isinstance(raw, list):
        return [{"id": "", "type": "unknown", "status": "running", "description": _clip_text(raw)}]
    out = []
    for item in raw[:20]:
        if isinstance(item, dict):
            entry = {}
            for key, lim in (("id", 64), ("type", 32), ("status", 32), ("description", 120)):
                val = _clip_text(item.get(key), lim)
                if val:
                    entry[key] = val
            if entry:
                out.append(entry)
        elif item:
            out.append({"description": _clip_text(item)})
    return out


def _summarize_session_crons(raw):
    if not raw:
        return []
    if not isinstance(raw, list):
        return [{"id": "", "description": _clip_text(raw)}]
    out = []
    for item in raw[:20]:
        if isinstance(item, dict):
            entry = {}
            for key, lim in (("id", 64), ("cron", 64), ("schedule", 64), ("description", 120)):
                val = _clip_text(item.get(key), lim)
                if val:
                    entry[key] = val
            if not entry:
                entry = {"id": _clip_text(item.get("id") or "cron", 64)}
            out.append(entry)
        elif item:
            out.append({"id": _clip_text(item, 64)})
    return out


def build_event(payload, env=None, now=None):
    """把 Claude Stop / StopFailure hook payload 转为待落盘事件；需要跳过时返回 None。"""
    if not isinstance(payload, dict):
        return None
    event_name = str(payload.get("hook_event_name") or "").strip()
    if event_name not in ("Stop", "StopFailure"):
        return None
    if str(payload.get("agent_id") or "").strip():
        return None
    if event_name == "Stop" and payload.get("stop_hook_active") is True:
        return None
    env = env if env is not None else os.environ
    role = resolve_hook_role(env)
    session_id = str(payload.get("session_id") or "").strip().lower()
    pane_id = str(env.get("HERDR_PANE_ID") or "").strip()
    if not session_id and not pane_id:
        return None
    raw_msg = payload.get("last_assistant_message")
    text = raw_msg if isinstance(raw_msg, str) else ""
    transcript_path = str(payload.get("transcript_path") or "").strip()
    if role == "super" and not transcript_path:
        transcript_path = _super_transcript_path(session_id, env)
    bg_tasks = _summarize_background_tasks(payload.get("background_tasks")) if event_name == "Stop" else []
    crons = _summarize_session_crons(payload.get("session_crons")) if event_name == "Stop" else []
    if event_name == "StopFailure":
        kind = "error"
    else:
        kind = "auto" if text.strip() else "empty"
    event = {
        "version": 1,
        "source": "claude",
        "role": role,
        "event": event_name,
        "kind": kind,
        "session_id": session_id,
        "pane_id": pane_id,
        "cwd": str(payload.get("cwd") or "").strip(),
        "transcript_path": transcript_path,
        "anchor": _transcript_anchor(transcript_path),
        "text": text,
        "background_tasks": bg_tasks,
        "session_crons": crons,
        "error": str(payload.get("error") or "").strip() if event_name == "StopFailure" else "",
        "error_details": str(payload.get("error_details") or "").strip() if event_name == "StopFailure" else "",
        "ts": time.time() if now is None else float(now),
    }
    if role == "super":
        super_name = str(env.get("SUPER_AGENT_NAME") or "").strip()
        if super_name:
            event["super_name"] = super_name
    return event


def write_spool_event(event, events_dir=None, env=None):
    role_hint = event.get("role") if isinstance(event, dict) else None
    spool_dir = resolve_events_dir(events_dir=events_dir, env=env, role=role_hint)
    os.makedirs(spool_dir, mode=0o700, exist_ok=True)
    ms = int(event.get("ts", time.time()) * 1000)
    uid = uuid.uuid4().hex[:8]
    final_path = os.path.join(spool_dir, f"{ms}-{os.getpid()}-{uid}.json")
    tmp_path = os.path.join(spool_dir, f".tmp.{os.getpid()}.{uid}")
    fd = os.open(tmp_path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as f:
            json.dump(event, f, ensure_ascii=False)
            f.write("\n")
            f.flush()
        os.replace(tmp_path, final_path)
    except Exception:
        try:
            os.unlink(tmp_path)
        except OSError:
            pass
        raise
    return final_path


def main():
    try:
        raw = sys.stdin.read()
        if not raw.strip():
            return
        payload = json.loads(raw)
        event = build_event(payload)
        if event is not None:
            write_spool_event(event)
    except Exception:
        # 永不阻塞或污染 Claude 终端
        pass


if __name__ == "__main__":
    main()

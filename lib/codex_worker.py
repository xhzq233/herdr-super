"""Codex TUI Worker binding and native agent-turn-complete handler."""
from __future__ import annotations

import hashlib
import json
import os
import sys
import time
import uuid

if __name__ == "__main__":
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.realpath(__file__))))

from lib import agy_worker, thread_store


def prompt_digest(text):
    # Bracketed paste and terminal line endings can differ.
    return hashlib.sha256(text.replace("\r\n", "\n").replace("\r", "\n").strip().encode()).hexdigest()


def notify_args(tid, instance, board, threads, events):
    command = [sys.executable, os.path.realpath(__file__), tid, instance, board, threads, events]
    return ["-c", "notify=" + json.dumps(command, ensure_ascii=False)]


def complete(tid, instance, board, threads, events, pane, data):
    """Claim a matching turn under the same lock as dispatch, then use the existing FIFO."""
    if not pane or not instance or data.get("type") != "agent-turn-complete":
        return
    inputs = data.get("input-messages")
    if not isinstance(inputs, list) or not inputs or not isinstance(inputs[-1], str):
        return
    try:
        sid = str(uuid.UUID(str(data.get("thread-id"))))
        turn = str(uuid.UUID(str(data.get("turn-id"))))
    except ValueError:
        return
    body = thread_store.reply_body(str(data.get("last-assistant-message") or "").strip())
    kind = "auto" if body else "empty"
    body = body or "（本轮 Codex 返回空正文，请用 team peek 核对）"
    now = time.time()
    card, name = thread_store.split_target(tid)
    with thread_store.store_lock(board, exclusive=True):
        store = thread_store.read_store_unlocked(board)
        th = thread_store.find_thread(store, card)
        meta = thread_store.worker_meta(th, tid)
        # Codex also fires notify for ephemeral title generation in the same pane.
        # Its input is a title instruction, and its session is NOT the worker's.
        if (meta.get("runner") != "codex-pty" or meta.get("kind") != "codex"
                or meta.get("run_id") != instance or meta.get("pane_id") != pane
                or meta.get("run_state") != "working"
                or meta.get("session_id") not in (None, "", sid)
                or meta.get("codex_input") != prompt_digest(inputs[-1])):
            return
        # Reject replay even if a later turn asks the identical question.
        messages = thread_store.read_thread_messages(th["id"], data_path=board, threads_dir=threads, scope="all")
        if any((m.get("meta") or {}).get("codex_turn") == turn for m in messages):
            return
        msg_meta = {k: meta.get(k) for k in ("model", "effort", "level", "turn_id")}
        msg_meta.update(source="codex", status=kind, session_id=sid, codex_turn=turn)
        msg = thread_store.append_message_locked(store, th, board, role="thread_to_super",
                                                 text=body, msg_meta=thread_store.worker_message(tid, msg_meta), threads_dir=threads)
        thread_store.apply_worker_meta(th, tid, {
            "last_output_id": msg["id"], "last_output_status": kind,
            "session_id": sid, "session_kind": "codex", "session_cwd": meta.get("cwd"),
            "run_state": "idle", "codex_input": None, "codex_first_input": None,
            "last_active": time.strftime("%Y-%m-%d %H:%M:%S"),
            "last_report": f"{kind} · {time.strftime('%Y-%m-%d %H:%M')} · {body.splitlines()[0][:80]}",
        })
        thread_store.write_store_atomic_unlocked(board, store)

    path = thread_store.messages_file_path(th["id"], data_path=board, threads_dir=threads)
    agy_worker._write_spool_notification(events, {
        "version": 1, "source": "codex-pty", "already_recorded": True, "tid": card, "worker_name": name,
        "kind": kind, "run_id": instance, "msg_id": msg["id"], "ts": now,
        "body_short": thread_store.format_worker_delivery(card, msg["id"], body, msg_path=path),
        "key": f"w:codex-pty|{tid}|{sid}|{turn}",
    })


if __name__ == "__main__":
    if len(sys.argv) == 7:
        complete(*sys.argv[1:6], os.environ.get("HERDR_PANE_ID"), json.loads(sys.argv[-1]))

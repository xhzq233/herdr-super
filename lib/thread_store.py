"""Per-thread message storage (`threads/<tid>.d/messages.json`) and lightweight index (`state/threads.json` v2).

Storage contract (v2, clean split — no embedded `messages` in `state/threads.json`):
- `$SUPER_HOME/state/threads.json` holds lightweight Thread index records + cached
  visible-message stats (`msg_count`, `total_msg_count`, `unread_count`,
  `first_unread_id`, `latest_msg_id`, `preview`, `pending_count`, `failed_count`,
  `pending_msgs`, `has_draft`).
- `$SUPER_HOME/threads/<tid>.d/messages.json` holds the full 4-role chronological
  message stream for that Thread (`user`, `incoming`, `super_to_thread`,
  `thread_to_super`, `super`), protected by its own `.lock` file and written
  atomically.

Lock ordering rule (deadlock-free across Python and Go):
  Always acquire `threads.json.lock` BEFORE `threads/<tid>.d/messages.json.lock`.
"""

from __future__ import annotations

import contextlib
import datetime
import fcntl
import json
import os
import re
import tempfile
from typing import Any

from lib import super_config

STORE_VERSION = 2
MESSAGES_VERSION = 1

VISIBLE_ROLES = ("user", "incoming", "super")
INTERNAL_ROLES = ("super_to_thread", "thread_to_super")
ALL_ROLES = VISIBLE_ROLES + INTERNAL_ROLES

THREAD_ID_RE = re.compile(r"^(?:t|th-)(\d+)$")
THREAD_ID_INPUT_RE = re.compile(r"^(?:th-?|t)(\d+)$", re.I)
MSG_ID_RE = re.compile(r"^m-(\d+)$")

PREVIEW_MAX_CHARS = 160
WORKER_INLINE_MAX_LINES = 5
WORKER_INLINE_MAX_CHARS = 1200

_MD_HEADING_RE = re.compile(r"(?m)^\s{0,3}(?:#{1,6}\s+|>\s?|[-*+]\s+(?:\[[ xX]\]\s+)?)")
_MD_FENCE_RE = re.compile(r"(?m)```[\w+-]*|~~~")
_MD_IMG_RE = re.compile(r"!\[([^\]\n]*)\]\([^)\n]*\)")
_MD_LINK_RE = re.compile(r"\[([^\]\n]+)\]\([^)\s]+\)")
_MD_INLINE_RE = re.compile(r"(\*\*|__|~~|`)")


def now_iso() -> str:
    return datetime.datetime.now().astimezone().isoformat(timespec="seconds")


def is_visible_role(role: str | None) -> bool:
    return str(role or "").strip() in VISIBLE_ROLES


def normalize_thread_id(raw: str) -> str:
    m = THREAD_ID_INPUT_RE.match(str(raw or "").strip())
    if not m:
        return str(raw or "").strip()
    return f"t{int(m.group(1)):03d}"


def thread_id_candidates(thread_id: str) -> tuple[str, ...]:
    m = THREAD_ID_INPUT_RE.match(str(thread_id or "").strip())
    if not m:
        return ()
    num = int(m.group(1))
    return (f"t{num:03d}", f"th-{num:03d}")


# A target is the Herdr agent name. Only the card ID addresses messages.json.
WORKER_NAME_RE = re.compile(r"[a-z][a-z0-9_-]{0,23}")


def worker_target(tid, name=""):
    card = normalize_thread_id(tid)
    if not THREAD_ID_RE.fullmatch(card):
        raise ValueError("无效的 Thread ID")
    if not name or name == "default":
        return card
    if not WORKER_NAME_RE.fullmatch(name) or len(card) + len(name) >= 32:
        raise ValueError("Worker 名需以小写字母开头，使用小写字母、数字、- 或 _，最长 24 位")
    return f"{card}-{name}"


def split_target(target):
    match = re.fullmatch(r"(t\d+)-([a-z][a-z0-9_-]{0,23})", target)
    return match.groups() if match else (target, "")


def worker_items(th):
    meta = th.get("meta") if isinstance(th.get("meta"), dict) else {}
    workers = meta.get("workers")
    if not isinstance(workers, dict):
        workers = {}
    if not workers or any(meta.get(k) for k in ("runner", "run_state", "pane_id", "session_id", "worker_pid")):
        yield "", meta
    for name, worker in workers.items():
        if name != "default" and WORKER_NAME_RE.fullmatch(name) and isinstance(worker, dict):
            yield name, worker


def worker_meta(th, target):
    _, name = split_target(target)
    meta = (th or {}).get("meta")
    if not isinstance(meta, dict):
        return {}
    if not name:
        return meta
    workers = meta.get("workers")
    worker = workers.get(name) if isinstance(workers, dict) else None
    return worker if isinstance(worker, dict) else {}


def apply_worker_meta(th, target, patch):
    _, name = split_target(target)
    if not name:
        apply_meta(th, patch)
        return
    worker = {"meta": worker_meta(th, target)}
    apply_meta(worker, patch)
    meta = th.get("meta") or {}
    workers = meta.get("workers") or {}
    apply_meta(th, {"workers": {**workers, name: worker["meta"]}})


def agy_progress_text(text: str) -> str:
    """Keep the first meaningful lines, without transport labels."""
    body = str(text or "").strip()
    body = re.sub(r"^(?:【(?:后台任务仍在运行|阶段汇报)】\s*)+", "", body)
    return " ".join(body.split())[:240]


def worker_message(target, meta):
    _, name = split_target(target)
    return {**meta, "worker_name": name} if name else meta


def any_worker_running(th):
    return any(m.get("run_state") in ("working", "open") for _, m in worker_items(th))


def threads_root_for(data_path: str | None = None, threads_dir: str | None = None) -> str:
    """Resolve the `threads/` directory corresponding to `data_path` (matching Go's rule)."""
    if threads_dir:
        return os.path.abspath(os.path.expanduser(threads_dir))
    env_dir = (os.environ.get("SUPER_THREADS_DIR") or "").strip()
    if env_dir:
        return os.path.abspath(os.path.expanduser(env_dir))
    tp = os.path.abspath(os.path.expanduser(data_path)) if data_path else super_config.threads_file()
    parent = os.path.dirname(tp)
    if os.path.basename(parent) == "state":
        return os.path.join(os.path.dirname(parent), "threads")
    return os.path.join(parent, "threads")


def thread_dir(tid: str, data_path: str | None = None, threads_dir: str | None = None) -> str:
    return os.path.join(threads_root_for(data_path, threads_dir), f"{tid}.d")


def messages_file_path(tid: str, data_path: str | None = None, threads_dir: str | None = None) -> str:
    return os.path.join(thread_dir(tid, data_path, threads_dir), "messages.json")


def lock_file_path(path: str) -> str:
    return path + ".lock"


@contextlib.contextmanager
def file_lock(path: str, exclusive: bool = True, *, blocking: bool = True):
    parent = os.path.dirname(os.path.abspath(path))
    os.makedirs(parent, mode=0o700, exist_ok=True)
    lp = lock_file_path(path)
    fd = os.open(lp, os.O_CREAT | os.O_RDWR, 0o600)
    try:
        mode = fcntl.LOCK_EX if exclusive else fcntl.LOCK_SH
        fcntl.flock(fd, mode if blocking else mode | fcntl.LOCK_NB)
        try:
            yield
        finally:
            fcntl.flock(fd, fcntl.LOCK_UN)
    finally:
        os.close(fd)


store_lock = file_lock
messages_lock = file_lock


def _write_json_atomic(path: str, payload_obj: dict[str, Any], prefix: str = ".tmp-") -> None:
    parent = os.path.dirname(os.path.abspath(path))
    os.makedirs(parent, mode=0o700, exist_ok=True)
    payload = json.dumps(payload_obj, ensure_ascii=False, indent=2) + "\n"
    fd, tmp_path = tempfile.mkstemp(prefix=prefix, suffix=".tmp", dir=parent)
    try:
        os.fchmod(fd, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as f:
            f.write(payload)
            f.flush()
            os.fsync(f.fileno())
        os.replace(tmp_path, path)
    except Exception:
        with contextlib.suppress(OSError):
            os.unlink(tmp_path)
        raise


def default_store() -> dict[str, Any]:
    return {"version": STORE_VERSION, "next_id": 1, "threads": []}


def default_messages_doc(tid: str = "") -> dict[str, Any]:
    return {"version": MESSAGES_VERSION, "thread_id": tid, "next_seq": 1, "messages": []}


def normalize_flags(th: dict[str, Any]) -> None:
    if "status" in th:
        legacy = th.pop("status")
        th["working"] = legacy == "working"
        th["done"] = legacy == "done"
    th["working"] = th.get("working") is True
    th["done"] = th.get("done") is True
    if not th["done"]:
        th.pop("done_pane_id", None)
        th.pop("done_worker_panes", None)


def read_store_unlocked(data_path: str) -> dict[str, Any]:
    if not os.path.exists(data_path):
        return default_store()
    with open(data_path, "r", encoding="utf-8") as f:
        raw = f.read().strip()
    if not raw:
        return default_store()
    data = json.loads(raw)
    if not isinstance(data, dict):
        raise ValueError("threads.json root must be a JSON object")
    threads = data.get("threads")
    if not isinstance(threads, list):
        threads = []
    next_id = data.get("next_id", 1)
    if not isinstance(next_id, int) or next_id < 1:
        next_id = 1
    clean_threads = []
    for th in threads:
        if isinstance(th, dict):
            normalize_flags(th)
            clean_threads.append(th)
    return {
        "version": int(data.get("version", STORE_VERSION)),
        "next_id": next_id,
        "threads": clean_threads,
    }


def write_store_atomic_unlocked(data_path: str, store: dict[str, Any]) -> None:
    """Persist lightweight v2 index to `state/threads.json` (never embeds `messages`)."""
    out_threads = []
    for th in store.get("threads") or []:
        if not isinstance(th, dict):
            continue
        item = {k: v for k, v in th.items() if k != "messages"}
        normalize_flags(item)
        out_threads.append(item)
    payload = {
        "version": STORE_VERSION,
        "next_id": int(store.get("next_id", 1) or 1),
        "threads": out_threads,
    }
    _write_json_atomic(data_path, payload, prefix=".threads.json.")


def _max_msg_num(messages: list[dict[str, Any]]) -> int:
    max_num = 0
    for msg in messages:
        if not isinstance(msg, dict):
            continue
        m = MSG_ID_RE.match(str(msg.get("id") or ""))
        if m:
            max_num = max(max_num, int(m.group(1)))
    return max_num


def read_messages_unlocked(msg_path: str, tid: str = "") -> dict[str, Any]:
    if not os.path.exists(msg_path):
        return default_messages_doc(tid)
    with open(msg_path, "r", encoding="utf-8") as f:
        raw = f.read().strip()
    if not raw:
        return default_messages_doc(tid)
    data = json.loads(raw)
    if not isinstance(data, dict):
        raise ValueError(f"messages.json root must be a JSON object: {msg_path}")
    msgs = data.get("messages")
    if not isinstance(msgs, list):
        msgs = []
    msgs = [m for m in msgs if isinstance(m, dict)]
    max_num = _max_msg_num(msgs)
    raw_next = data.get("next_seq", max_num + 1)
    next_seq = max(max_num + 1, int(raw_next) if isinstance(raw_next, int) else 1)
    return {
        "version": int(data.get("version", MESSAGES_VERSION)),
        "thread_id": str(data.get("thread_id") or tid),
        "next_seq": next_seq,
        "messages": msgs,
    }


def write_messages_atomic_unlocked(msg_path: str, doc: dict[str, Any]) -> None:
    msgs = [m for m in (doc.get("messages") or []) if isinstance(m, dict)]
    next_seq = max(_max_msg_num(msgs) + 1, int(doc.get("next_seq") or 1))
    payload = {
        "version": MESSAGES_VERSION,
        "thread_id": str(doc.get("thread_id") or ""),
        "next_seq": next_seq,
        "messages": msgs,
    }
    _write_json_atomic(msg_path, payload, prefix=".messages.json.")


def next_message_id_from_doc(doc: dict[str, Any]) -> str:
    msgs = doc.get("messages") or []
    seq = max(_max_msg_num(msgs) + 1, int(doc.get("next_seq") or 1))
    doc["next_seq"] = seq + 1
    return f"m-{seq:03d}"


def read_thread_messages(
    tid: str,
    data_path: str | None = None,
    *,
    threads_dir: str | None = None,
    scope: str = "all",
) -> list[dict[str, Any]]:
    mp = messages_file_path(tid, data_path=data_path, threads_dir=threads_dir)
    if not os.path.exists(mp):
        return []
    with messages_lock(mp, exclusive=False):
        doc = read_messages_unlocked(mp, tid=tid)
    msgs = doc["messages"]
    if scope == "visible":
        return [m for m in msgs if is_visible_role(m.get("role"))]
    return msgs


def filter_messages(messages: list[dict[str, Any]], scope: str = "visible") -> list[dict[str, Any]]:
    if scope == "all":
        return list(messages)
    return [m for m in messages if is_visible_role(m.get("role"))]


def find_thread(store: dict[str, Any], thread_id: str) -> dict[str, Any] | None:
    for th in store.get("threads") or []:
        if th.get("id") == thread_id:
            return th
    cands = thread_id_candidates(thread_id)
    if cands:
        for th in store.get("threads") or []:
            if th.get("id") in cands:
                return th
    return None


def _strip_preview_markdown(text: str) -> str:
    s = _MD_HEADING_RE.sub("", text)
    s = _MD_FENCE_RE.sub("", s)
    s = _MD_IMG_RE.sub(lambda m: f"[图片] {m.group(1).strip()}" if m.group(1).strip() else "[图片]", s)
    s = _MD_LINK_RE.sub(r"\1", s)
    s = _MD_INLINE_RE.sub("", s)
    return s


def _strip_preview_images(text: str) -> str:
    return _MD_IMG_RE.sub("[图片]", text)


def _compact_preview(text: str) -> str:
    collapsed = " ".join(text.split())
    if not collapsed:
        return ""
    if len(collapsed) <= PREVIEW_MAX_CHARS:
        return collapsed
    return collapsed[:PREVIEW_MAX_CHARS] + "…"


def compute_preview(th: dict[str, Any], visible_msgs: list[dict[str, Any]]) -> dict[str, str] | None:
    for m in reversed(visible_msgs):
        raw = str(m.get("text") or "").strip()
        if not raw:
            continue
        role = m.get("role")
        if role == "incoming":
            item: dict[str, str] = {"text": _compact_preview(_strip_preview_images(raw)), "role": "incoming"}
            who = str(m.get("sender") or "").strip()
            if who:
                item["who"] = who
            return item
        if role == "user":
            return {"who": "我", "text": _compact_preview(_strip_preview_images(raw)), "role": "user"}
        return {"text": _compact_preview(_strip_preview_markdown(raw)), "role": "super"}
    summary = _compact_preview(str(th.get("summary") or "").strip())
    if summary:
        return {"text": summary, "role": "super"}
    return None


def compute_unread(visible_msgs: list[dict[str, Any]], read_msg_id: str | None) -> tuple[int, str]:
    start = 0
    if isinstance(read_msg_id, str) and read_msg_id:
        for i, m in enumerate(visible_msgs):
            if m.get("id") == read_msg_id:
                start = i + 1
                break
    count = 0
    first_id = ""
    for m in visible_msgs[start:]:
        if m.get("role") != "user":
            count += 1
            if not first_id and m.get("id"):
                first_id = str(m["id"])
    return count, first_id


def compute_has_draft(th: dict[str, Any], visible_msgs: list[dict[str, Any]]) -> bool:
    for m in reversed(visible_msgs):
        role = m.get("role")
        if role == "user":
            return False
        if role != "incoming" and str(m.get("draft") or "").strip():
            return True
    return bool(str(th.get("draft") or "").strip())


def refresh_thread_index_stats(th: dict[str, Any], all_messages: list[dict[str, Any]]) -> None:
    """Recompute cached summary stats on a Thread index record from its full messages list."""
    visible = [m for m in all_messages if is_visible_role(m.get("role"))]
    th["msg_count"] = len(visible)
    th["total_msg_count"] = len(all_messages)

    unread, first_unread = compute_unread(visible, th.get("read_msg_id"))
    th["unread_count"] = unread
    if first_unread:
        th["first_unread_id"] = first_unread
    else:
        th.pop("first_unread_id", None)

    latest_id = ""
    for m in reversed(visible):
        if m.get("id"):
            latest_id = str(m["id"])
            break
    if latest_id:
        th["latest_msg_id"] = latest_id
    else:
        th.pop("latest_msg_id", None)

    preview = compute_preview(th, visible)
    if preview:
        th["preview"] = preview
    else:
        th.pop("preview", None)

    pending_msgs: list[dict[str, str]] = []
    failed = 0
    for m in visible:
        if m.get("role") == "user" and m.get("delivered") is False:
            if m.get("delivery_error"):
                failed += 1
            else:
                entry = {"id": str(m.get("id") or ""), "ts": str(m.get("ts") or "")}
                if m.get("retried_at"):
                    entry["retried_at"] = str(m["retried_at"])
                pending_msgs.append(entry)
    if pending_msgs:
        th["pending_count"] = len(pending_msgs)
        th["pending_msgs"] = pending_msgs
    else:
        th.pop("pending_count", None)
        th.pop("pending_msgs", None)
    if failed:
        th["failed_count"] = failed
    else:
        th.pop("failed_count", None)

    if compute_has_draft(th, visible):
        th["has_draft"] = True
    else:
        th.pop("has_draft", None)


def apply_meta(th: dict[str, Any], patch: dict[str, Any] | None) -> None:
    meta = th.get("meta")
    if not isinstance(meta, dict):
        meta = {}
    for k, v in (patch or {}).items():
        if v is None:
            meta.pop(k, None)
        else:
            meta[k] = v
    th["meta"] = meta


def append_message_locked(
    store: dict[str, Any],
    th: dict[str, Any],
    data_path: str,
    *,
    role: str,
    text: str,
    ts: str | None = None,
    sender: str = "",
    quote: str = "",
    draft: str = "",
    reports: list[str] | None = None,
    attachments: list[Any] | None = None,
    msg_meta: dict[str, Any] | None = None,
    delivered: bool | None = None,
    threads_dir: str | None = None,
) -> dict[str, Any]:
    """Append a message while caller ALREADY holds exclusive `threads.json.lock`."""
    if role not in ALL_ROLES:
        raise ValueError(f"Unsupported message role: {role!r}")
    tid = str(th["id"])
    stamp = ts or now_iso()
    mp = messages_file_path(tid, data_path=data_path, threads_dir=threads_dir)
    with messages_lock(mp, exclusive=True):
        doc = read_messages_unlocked(mp, tid=tid)
        msg: dict[str, Any] = {
            "id": next_message_id_from_doc(doc),
            "role": role,
            "text": text,
            "ts": stamp,
        }
        if sender and sender.strip():
            msg["sender"] = sender.strip()
        if quote and quote.strip():
            msg["quote"] = quote.strip()
        if draft and draft.strip():
            msg["draft"] = draft
        if reports:
            msg["reports"] = list(reports)
        if attachments:
            msg["attachments"] = list(attachments)
        if isinstance(msg_meta, dict) and msg_meta:
            msg["meta"] = dict(msg_meta)
        if delivered is not None:
            msg["delivered"] = bool(delivered)
        doc["messages"].append(msg)
        write_messages_atomic_unlocked(mp, doc)
        refresh_thread_index_stats(th, doc["messages"])
    return msg


TURN_ANCHOR_LIMIT = 50


def _find_turn_output_message(
    messages: list[dict[str, Any]],
    *,
    target_msg_id: str = "",
    turn_id: str = "",
) -> dict[str, Any] | None:
    """Locate the existing `thread_to_super` message belonging to the current turn."""
    want_mid = str(target_msg_id or "").strip()
    want_tid = str(turn_id or "").strip()
    if want_mid:
        for m in reversed(messages):
            if m.get("role") == "super_to_thread":
                break
            if m.get("role") == "thread_to_super" and m.get("id") == want_mid:
                return m
    if want_tid:
        for m in reversed(messages):
            role = m.get("role")
            if role == "super_to_thread":
                m_meta = m.get("meta") if isinstance(m.get("meta"), dict) else {}
                if str(m_meta.get("turn_id") or "").strip() != want_tid:
                    break
                continue
            if role == "thread_to_super":
                m_meta = m.get("meta") if isinstance(m.get("meta"), dict) else {}
                if str(m_meta.get("turn_id") or "").strip() == want_tid:
                    return m
    return None


def upsert_turn_output_locked(
    store: dict[str, Any],
    th: dict[str, Any],
    data_path: str,
    *,
    text: str,
    status: str = "auto",
    turn_id: str = "",
    target_msg_id: str = "",
    anchor_key: str = "",
    ts: str | None = None,
    msg_meta: dict[str, Any] | None = None,
    separator: str = "\n\n---\n\n",
    is_empty: bool = False,
    threads_dir: str | None = None,
) -> tuple[dict[str, Any], str]:
    """Create or in-place append the current turn's `thread_to_super` message under exclusive `threads.json.lock`.

    Returns `(msg, action)` where `action` is one of:
    `"created"`, `"appended"`, `"duplicate"`, `"skipped_empty"`.
    """
    tid = str(th["id"])
    stamp = ts or now_iso()
    mp = messages_file_path(tid, data_path=data_path, threads_dir=threads_dir)
    want_tid = str(turn_id or "").strip()
    want_anchor = str(anchor_key or "").strip()

    with messages_lock(mp, exclusive=True):
        doc = read_messages_unlocked(mp, tid=tid)
        existing = _find_turn_output_message(
            [m for m in doc["messages"] if (m.get("meta") or {}).get("worker_name") == (msg_meta or {}).get("worker_name")],
            target_msg_id=target_msg_id,
            turn_id=want_tid,
        )
        if existing is None:
            meta_out = dict(msg_meta) if isinstance(msg_meta, dict) else {}
            meta_out["status"] = status
            if want_tid:
                meta_out["turn_id"] = want_tid
            if want_anchor:
                meta_out["anchors"] = [want_anchor]
            meta_out["segments"] = 1
            msg: dict[str, Any] = {
                "id": next_message_id_from_doc(doc),
                "role": "thread_to_super",
                "text": text,
                "ts": stamp,
                "meta": meta_out,
            }
            doc["messages"].append(msg)
            write_messages_atomic_unlocked(mp, doc)
            refresh_thread_index_stats(th, doc["messages"])
            return msg, "created"

        emeta = existing.get("meta")
        if not isinstance(emeta, dict):
            emeta = {}
            existing["meta"] = emeta
        anchors = [str(a) for a in (emeta.get("anchors") or []) if isinstance(a, str) and a]
        if want_anchor and want_anchor in anchors:
            return existing, "duplicate"

        prev_status = str(emeta.get("status") or "").strip()
        prev_text = str(existing.get("text") or "")
        if is_empty and prev_text.strip() and prev_status != "empty":
            if want_anchor:
                anchors.append(want_anchor)
                emeta["anchors"] = anchors[-TURN_ANCHOR_LIMIT:]
            if isinstance(msg_meta, dict):
                for k, v in msg_meta.items():
                    if k not in ("status", "anchors", "segments", "turn_id"):
                        emeta[k] = v
            emeta["status"] = "auto" if status == "empty" else status
            emeta["updated_ts"] = stamp
            write_messages_atomic_unlocked(mp, doc)
            refresh_thread_index_stats(th, doc["messages"])
            return existing, "skipped_empty"

        if "first_ts" not in emeta and existing.get("ts"):
            emeta["first_ts"] = str(existing["ts"])
        if prev_status == "empty" or not prev_text.strip():
            existing["text"] = text
            emeta["segments"] = 1
        else:
            existing["text"] = prev_text.rstrip() + separator + text
            emeta["segments"] = int(emeta.get("segments") or 1) + 1
        existing["ts"] = stamp
        if isinstance(msg_meta, dict):
            for k, v in msg_meta.items():
                if k not in ("anchors", "segments"):
                    emeta[k] = v
        emeta["status"] = status
        emeta["updated_ts"] = stamp
        if want_tid:
            emeta["turn_id"] = want_tid
        if want_anchor:
            anchors.append(want_anchor)
            emeta["anchors"] = anchors[-TURN_ANCHOR_LIMIT:]
        write_messages_atomic_unlocked(mp, doc)
        refresh_thread_index_stats(th, doc["messages"])
        return existing, "appended"


def append_message(
    data_path: str,
    thread_id: str,
    *,
    role: str,
    text: str,
    ts: str | None = None,
    sender: str = "",
    quote: str = "",
    draft: str = "",
    reports: list[str] | None = None,
    attachments: list[Any] | None = None,
    msg_meta: dict[str, Any] | None = None,
    delivered: bool | None = None,
    thread_meta_patch: dict[str, Any] | None = None,
    working: bool | None = None,
    hand_back: bool = False,
    touch: bool | None = None,
    threads_dir: str | None = None,
) -> tuple[dict[str, Any], dict[str, Any]]:
    """Atomically append a message to `threads/<tid>.d/messages.json` and update `state/threads.json`."""
    stamp = ts or now_iso()
    with store_lock(data_path, exclusive=True):
        store = read_store_unlocked(data_path)
        th = find_thread(store, thread_id)
        if th is None:
            raise KeyError(f"未找到 Thread {thread_id}")
        msg = append_message_locked(
            store,
            th,
            data_path,
            role=role,
            text=text,
            ts=stamp,
            sender=sender,
            quote=quote,
            draft=draft,
            reports=reports,
            attachments=attachments,
            msg_meta=msg_meta,
            delivered=delivered,
            threads_dir=threads_dir,
        )
        if thread_meta_patch:
            apply_meta(th, thread_meta_patch)
        if working is not None:
            th["working"] = bool(working)
            if working and th.get("done") is True:
                th["done"] = False
        if hand_back and not any_worker_running(th):
            th["working"] = False
        if role in ("incoming", "user") and th.get("done") is True:
            th["done"] = False
        should_touch = is_visible_role(role) if touch is None else bool(touch)
        if should_touch:
            th["updated_at"] = stamp
        write_store_atomic_unlocked(data_path, store)
        return th, msg


def get_worker_output(
    data_path: str,
    thread_id: str,
    msg_id: str | None = None,
    *,
    threads_dir: str | None = None,
) -> tuple[dict[str, Any], dict[str, Any] | None]:
    with store_lock(data_path, exclusive=False):
        store = read_store_unlocked(data_path)
        th = find_thread(store, thread_id)
    if th is None:
        raise KeyError(f"未找到 Thread {thread_id}")
    msgs = read_thread_messages(th["id"], data_path=data_path, threads_dir=threads_dir, scope="all")
    outputs = [m for m in msgs if m.get("role") == "thread_to_super"]
    if msg_id:
        want = str(msg_id).strip()
        for m in outputs:
            if m.get("id") == want:
                return th, m
        # Fallback: allow inspecting any message ID if explicitly requested
        for m in msgs:
            if m.get("id") == want:
                return th, m
        return th, None
    return th, (outputs[-1] if outputs else None)


def reply_body(text: str) -> str:
    lines = str(text or "").replace("\r\n", "\n").replace("\r", "\n").split("\n")
    start, end = 0, len(lines)
    while start < end and not lines[start].strip():
        start += 1
    while end > start and not lines[end - 1].strip():
        end -= 1
    return "\n".join(lines[start:end])


def format_worker_delivery(
    tid: str,
    msg_id: str,
    text: str,
    *,
    msg_path: str = "",
    max_lines: int = WORKER_INLINE_MAX_LINES,
    max_chars: int = WORKER_INLINE_MAX_CHARS,
) -> str:
    """Format worker output for Super: inline if short, else concise pointer to `panel show --output`."""
    body = reply_body(text)
    if not body:
        return ""
    non_empty = sum(1 for line in body.split("\n") if line.strip())
    if non_empty < max_lines and len(body) <= max_chars:
        return body
    ref = f"panel show {tid} --output {msg_id}" if msg_id else f"panel show {tid} --output"
    if msg_path:
        return f"output: {ref} ({msg_path}#{msg_id})" if msg_id else f"output: {ref} ({msg_path})"
    return f"output: {ref}"


ROLE_DISPLAY_LABELS = {
    "user": "我的输入",
    "incoming": "外部输入",
    "super_to_thread": "Super → Thread",
    "thread_to_super": "Thread → Super",
    "super": "Super 回复",
}


def public_thread_export_meta(th: dict[str, Any]) -> dict[str, Any]:
    out = {k: v for k, v in th.items() if k not in ("messages", "pending_msgs")}
    meta = th.get("meta")
    if isinstance(meta, dict):
        safe_keys = ("cwd", "machine", "kind", "level", "model", "effort", "run_state", "runner", "channel")
        rt = {k: meta[k] for k in safe_keys if meta.get(k) not in (None, "")}
        if rt:
            out["runtime"] = rt
    out.pop("meta", None)
    return out


def build_export_json(
    th: dict[str, Any],
    all_messages: list[dict[str, Any]],
    *,
    scope: str = "all",
) -> dict[str, Any]:
    norm_scope = "visible" if scope == "visible" else "all"
    selected = filter_messages(all_messages, scope=norm_scope)
    return {
        "version": 1,
        "exported_at": now_iso(),
        "scope": norm_scope,
        "thread": public_thread_export_meta(th),
        "message_count": len(selected),
        "messages": selected,
    }


def _format_meta_inline(meta: dict[str, Any] | None) -> str:
    if not isinstance(meta, dict) or not meta:
        return ""
    parts: list[str] = []
    for k in ("action", "source", "status", "kind", "level", "model", "effort", "cwd", "machine"):
        val = meta.get(k)
        if val not in (None, ""):
            parts.append(f"{k}={val}")
    if meta.get("resume") is True:
        parts.append("resume=true")
    dur = meta.get("duration_seconds")
    if isinstance(dur, (int, float)) and dur > 0:
        parts.append(f"duration={dur:.1f}s")
    usage = meta.get("usage")
    if isinstance(usage, dict):
        toks = usage.get("total_tokens")
        if isinstance(toks, (int, float)) and toks > 0:
            parts.append(f"tokens={int(toks)}")
    return " · ".join(parts)


def format_export_markdown(
    th: dict[str, Any],
    all_messages: list[dict[str, Any]],
    *,
    scope: str = "all",
) -> str:
    norm_scope = "visible" if scope == "visible" else "all"
    selected = filter_messages(all_messages, scope=norm_scope)
    tid = str(th.get("id") or "")
    title = str(th.get("title") or "").strip() or tid
    lines = [
        f"# {tid} · {title}",
        "",
        f"- **来源**: {th.get('source') or '本地'}",
        f"- **创建时间**: {th.get('created_at') or ''}",
        f"- **更新时间**: {th.get('updated_at') or ''}",
        f"- **导出范围**: {'全部记录（含 Super↔Thread）' if norm_scope == 'all' else '仅对话（我的输入 & Super 回复）'}",
        f"- **消息条数**: {len(selected)}",
    ]
    meta = th.get("meta") if isinstance(th.get("meta"), dict) else {}
    rt_parts = [f"{k}={meta[k]}" for k in ("kind", "level", "model", "effort", "cwd", "machine") if meta.get(k)]
    if rt_parts:
        lines.append(f"- **运行配置**: `{' | '.join(rt_parts)}`")
    if th.get("summary"):
        lines.append(f"- **摘要**: {th['summary']}")
    lines.append("")
    lines.append("---")
    lines.append("")
    if not selected:
        lines.append("（暂无消息记录）")
        lines.append("")
        return "\n".join(lines)
    for m in selected:
        role = str(m.get("role") or "")
        label = ROLE_DISPLAY_LABELS.get(role, role or "消息")
        if role == "incoming" and m.get("sender"):
            label = f"外部输入（{m['sender']}）"
        mid = str(m.get("id") or "")
        ts = str(m.get("ts") or "")
        lines.append(f"## [{ts}] {label} (`{mid}` · `{role}`)")
        meta_line = _format_meta_inline(m.get("meta"))
        if meta_line:
            lines.append(f"> {meta_line}")
        if m.get("quote"):
            lines.append(f"> 引用: {m['quote']}")
        lines.append("")
        body = str(m.get("text") or "").rstrip()
        if body:
            lines.append(body)
            lines.append("")
        if m.get("draft"):
            lines.append("**拟回复草稿：**")
            lines.append("")
            lines.append(str(m["draft"]).rstrip())
            lines.append("")
        if m.get("reports"):
            lines.append("**附带报告：**")
            for r in m["reports"]:
                lines.append(f"- `{r}`")
            lines.append("")
    return "\n".join(lines)

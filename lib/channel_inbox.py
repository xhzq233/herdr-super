"""Generic channel incoming inbox capture & idempotent Thread ingestion helpers.

Used by `bin/panel` (`panel inbox add`, `panel inbox ls`, `panel new --ingest`,
`panel use --ingest`) and external channel plugins (chat bots, webhooks, mailers).
Supports canonical generic fields (`id`, `channel`, `source`, `conversation_id`,
`thread_key`, `message_id`, `sender`, `text`, `quote`, `attachments`, `meta`,
`created_at`) while remaining backwards-compatible with legacy field aliases
(`event_id`, `chat_id`, `root_id`, `msg_id`, `msg_ids`, `ts`, `target_msg_id`).
"""

from __future__ import annotations

import contextlib
import fcntl
import json
import os
import re
import tempfile
from datetime import datetime
from typing import Any

from lib import super_config, thread_store

DEFAULT_MAX_INBOX_ITEMS = 200
MAX_INGESTED_EVENT_KEYS = 60

LATEST_SENTINEL = "__LATEST__"
EVENT_ID_RE = re.compile(r"^[A-Za-z0-9_-]+$")


class InboxError(ValueError):
    """Raised on missing inbox, unknown event ID, or invalid event payload."""


def now_iso() -> str:
    return datetime.now().astimezone().isoformat(timespec="seconds")


def resolve_threads_file(
    threads_file: str | None = None,
    super_home: str | None = None,
) -> str:
    if threads_file:
        return os.path.abspath(os.path.expanduser(threads_file))
    return super_config.threads_file(super_home=super_home)


def resolve_inbox_dir(
    inbox_dir: str | None = None,
    threads_file: str | None = None,
    super_home: str | None = None,
    cfg: dict[str, Any] | None = None,
) -> str:
    if inbox_dir:
        return os.path.abspath(os.path.expanduser(inbox_dir))
    return super_config.inbox_dir(super_home=super_home, cfg=cfg, threads_path=threads_file)


def _max_inbox_items(max_items: int | None = None, cfg: dict[str, Any] | None = None) -> int:
    if max_items is not None:
        return max(1, int(max_items))
    env_max = (os.environ.get("SUPER_INBOX_MAX") or "").strip()
    if env_max:
        try:
            return max(1, int(env_max))
        except ValueError:
            pass
    if isinstance(cfg, dict):
        inbox_cfg = cfg.get("inbox")
        if isinstance(inbox_cfg, dict) and inbox_cfg.get("max_events") is not None:
            try:
                return max(1, int(inbox_cfg["max_events"]))
            except (TypeError, ValueError):
                pass
    return DEFAULT_MAX_INBOX_ITEMS


@contextlib.contextmanager
def file_lock(lock_path: str, exclusive: bool = True, dir_mode: int = 0o700):
    os.makedirs(os.path.dirname(os.path.abspath(lock_path)), mode=dir_mode, exist_ok=True)
    fd = os.open(lock_path, os.O_CREAT | os.O_RDWR, 0o600)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX if exclusive else fcntl.LOCK_SH)
        try:
            yield
        finally:
            fcntl.flock(fd, fcntl.LOCK_UN)
    finally:
        os.close(fd)


def _write_json_atomic(path: str, data: dict[str, Any], mode: int = 0o600, dir_mode: int = 0o700) -> None:
    parent = os.path.dirname(os.path.abspath(path))
    os.makedirs(parent, mode=dir_mode, exist_ok=True)
    fd, tmp_path = tempfile.mkstemp(prefix=".tmp-", suffix=".json", dir=parent)
    try:
        os.fchmod(fd, mode)
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            json.dump(data, fh, ensure_ascii=False, indent=2)
            fh.write("\n")
            fh.flush()
            os.fsync(fh.fileno())
        os.replace(tmp_path, path)
    except Exception:
        with contextlib.suppress(OSError):
            os.unlink(tmp_path)
        raise


def _read_json(path: str) -> dict[str, Any] | None:
    if not os.path.exists(path):
        return None
    with open(path, "r", encoding="utf-8") as fh:
        raw = fh.read().strip()
    if not raw:
        return None
    data = json.loads(raw)
    return data if isinstance(data, dict) else None


def _normalize_message_ids(payload: dict[str, Any]) -> list[str]:
    out: list[str] = []
    seen: set[str] = set()
    for list_key in ("message_ids", "msg_ids"):
        raw_list = payload.get(list_key)
        if isinstance(raw_list, (list, tuple)):
            for item in raw_list:
                mid = str(item or "").strip()
                if mid and mid not in seen:
                    seen.add(mid)
                    out.append(mid)
    for single_key in ("message_id", "msg_id"):
        single = str(payload.get(single_key) or "").strip()
        if single and single not in seen:
            seen.add(single)
            out.append(single)
    return out


def _normalize_attachments(raw: Any) -> list[Any]:
    if not isinstance(raw, list):
        return []
    out: list[Any] = []
    for item in raw:
        if isinstance(item, dict) and item:
            out.append(dict(item))
        elif isinstance(item, str) and item.strip():
            out.append(item.strip())
    return out


def _parse_optional_is_thread(obj: dict[str, Any]) -> bool | None:
    if isinstance(obj.get("is_thread"), bool):
        return obj["is_thread"]
    meta = obj.get("meta")
    if isinstance(meta, dict) and isinstance(meta.get("is_thread"), bool):
        return meta["is_thread"]
    return None


def _normalize_quote_ids(
    payload: dict[str, Any],
    *,
    is_thread: bool | None,
    thread_key: str,
    msg_ids: list[str],
) -> list[str]:
    out: list[str] = []
    seen: set[str] = set()
    self_ids = set(msg_ids)

    def _add(val: Any) -> None:
        s = str(val or "").strip()
        if s and s != "0" and s not in self_ids and s not in seen:
            seen.add(s)
            out.append(s)

    raw_list = payload.get("quote_ids")
    if isinstance(raw_list, (list, tuple)):
        for item in raw_list:
            _add(item)
    for key in ("quote_id", "reply_to_message_id"):
        _add(payload.get(key))
    if is_thread is False or not thread_key:
        _add(payload.get("parent_id"))
    return out


def _normalize_record_on_read(rec: dict[str, Any]) -> dict[str, Any]:
    """Ensure records read from disk (including legacy inbox JSON files) expose canonical fields."""
    out = dict(rec)
    ev_id = str(out.get("id") or out.get("event_id") or "").strip()
    if ev_id:
        out["id"] = ev_id
    is_thread = _parse_optional_is_thread(out)
    conv_id = str(out.get("conversation_id") or out.get("chat_id") or "").strip()
    if is_thread is False:
        thread_key = ""
    else:
        thread_key = str(out.get("thread_key") or out.get("root_id") or out.get("anchor") or "").strip()
    msg_ids = _normalize_message_ids(out)
    msg_id = str(out.get("message_id") or out.get("msg_id") or "").strip() or (msg_ids[-1] if msg_ids else "")
    channel = str(out.get("channel") or "").strip()
    source = str(out.get("source") or channel or "external").strip() or "external"
    created_at = str(out.get("created_at") or out.get("ts") or "").strip()

    out["channel"] = channel
    out["source"] = source
    out["conversation_id"] = conv_id
    out["thread_key"] = thread_key
    out["message_id"] = msg_id
    out["message_ids"] = msg_ids
    out["sender"] = str(out.get("sender") or out.get("sender_name") or "").strip()
    out["text"] = str(out.get("text") or "").strip()
    out["quote"] = str(out.get("quote") or "").strip()
    out["attachments"] = _normalize_attachments(out.get("attachments"))
    out["created_at"] = created_at
    if is_thread is not None:
        out["is_thread"] = is_thread
    quote_ids = _normalize_quote_ids(out, is_thread=is_thread, thread_key=thread_key, msg_ids=msg_ids)
    if quote_ids:
        out["quote_id"] = quote_ids[0]
        out["quote_ids"] = quote_ids

    meta = dict(out["meta"]) if isinstance(out.get("meta"), dict) else {}
    # Preserve legacy aliases inside meta if the raw record came with them.
    if out.get("chat_id") and "chat_id" not in meta:
        meta["chat_id"] = str(out["chat_id"]).strip()
    if is_thread is False:
        meta.pop("root_id", None)
        meta.pop("thread_key", None)
        meta.pop("is_thread", None)
        if "root_id" in out:
            out["root_id"] = ""
    else:
        if out.get("root_id") and "root_id" not in meta:
            meta["root_id"] = str(out["root_id"]).strip()
    out["meta"] = meta
    if out.get("target_msg_id") and not out.get("target_message_id"):
        out["target_message_id"] = str(out["target_msg_id"]).strip()
    return out


def _normalize_event_payload(payload: dict[str, Any]) -> dict[str, Any]:
    if not isinstance(payload, dict):
        raise InboxError("错误：事件数据必须是 JSON 对象")

    is_thread = _parse_optional_is_thread(payload)
    channel = str(payload.get("channel") or "").strip()
    source = str(payload.get("source") or channel or "external").strip() or "external"
    raw_chat_id = str(payload.get("chat_id") or "").strip()
    raw_root_id = str(payload.get("root_id") or "").strip()
    conv_id = str(payload.get("conversation_id") or raw_chat_id).strip()
    if is_thread is False:
        thread_key = ""
    else:
        thread_key = str(payload.get("thread_key") or raw_root_id or payload.get("anchor") or "").strip()
    sender = str(payload.get("sender") or payload.get("sender_name") or "").strip()
    quote = str(payload.get("quote") or "").strip()
    text = str(payload.get("text") or "").strip()
    created_at = str(payload.get("created_at") or payload.get("ts") or "").strip() or now_iso()
    msg_ids = _normalize_message_ids(payload)
    msg_id = str(payload.get("message_id") or payload.get("msg_id") or "").strip() or (msg_ids[-1] if msg_ids else "")
    attachments = _normalize_attachments(payload.get("attachments"))
    quote_ids = _normalize_quote_ids(payload, is_thread=is_thread, thread_key=thread_key, msg_ids=msg_ids)

    meta: dict[str, Any] = {}
    if isinstance(payload.get("meta"), dict):
        meta.update(payload["meta"])
    if raw_chat_id and "chat_id" not in meta:
        meta["chat_id"] = raw_chat_id
    if is_thread is False:
        meta.pop("root_id", None)
        meta.pop("thread_key", None)
        meta.pop("is_thread", None)
    else:
        if raw_root_id and "root_id" not in meta:
            meta["root_id"] = raw_root_id
    for extra_key in ("chat_name", "chat_type", "at_me"):
        if extra_key in payload and payload[extra_key] is not None and extra_key not in meta:
            meta[extra_key] = payload[extra_key]

    record: dict[str, Any] = {
        "channel": channel,
        "source": source,
        "conversation_id": conv_id,
        "thread_key": thread_key,
        "message_id": msg_id,
        "message_ids": msg_ids,
        "sender": sender,
        "text": text,
        "quote": quote,
        "attachments": attachments,
        "meta": meta,
        "created_at": created_at,
    }
    if is_thread is not None:
        record["is_thread"] = is_thread
    if quote_ids:
        record["quote_id"] = quote_ids[0]
        record["quote_ids"] = quote_ids
    event_kind = str(payload.get("event_kind") or "").strip()
    if event_kind:
        record["event_kind"] = event_kind
    target_msg_id = str(payload.get("target_message_id") or payload.get("target_msg_id") or "").strip()
    if target_msg_id:
        record["target_message_id"] = target_msg_id
    return record


def _load_index(index_path: str) -> dict[str, Any]:
    data = _read_json(index_path) or {}
    next_seq = int(data.get("next_seq") or 1)
    latest = data.get("latest")
    order = data.get("order")
    if not isinstance(order, list):
        order = []
    return {
        "next_seq": max(1, next_seq),
        "latest": str(latest) if latest else None,
        "order": [str(x) for x in order if x],
    }


def _find_duplicate_record(
    inbox_path: str,
    order: list[str],
    channel: str,
    conversation_id: str,
    message_ids: list[str],
) -> dict[str, Any] | None:
    if not message_ids:
        return None
    target_set = set(message_ids)
    for ev_id in reversed(order[-50:]):
        rec = _read_json(os.path.join(inbox_path, f"{ev_id}.json"))
        if not rec:
            continue
        norm_rec = _normalize_record_on_read(rec)
        if channel and norm_rec.get("channel") and norm_rec["channel"] != channel:
            continue
        if norm_rec["conversation_id"] != conversation_id:
            continue
        rec_ids = norm_rec["message_ids"]
        if rec_ids and set(rec_ids) == target_set:
            return norm_rec
    return None


def record_inbox_event(
    payload: dict[str, Any],
    *,
    inbox_dir: str | None = None,
    threads_file: str | None = None,
    super_home: str | None = None,
    cfg: dict[str, Any] | None = None,
    max_items: int | None = None,
) -> dict[str, Any]:
    """Persist a structured incoming channel event into `$SUPER_HOME/state/inbox/`."""
    resolved_cfg = cfg if cfg is not None else super_config.load_config(super_home)
    target_dir = resolve_inbox_dir(
        inbox_dir=inbox_dir,
        threads_file=threads_file,
        super_home=super_home,
        cfg=resolved_cfg,
    )
    os.makedirs(target_dir, mode=0o700, exist_ok=True)
    with contextlib.suppress(OSError):
        os.chmod(target_dir, 0o700)
    limit = _max_inbox_items(max_items, cfg=resolved_cfg)
    norm = _normalize_event_payload(payload)
    lock_path = os.path.join(target_dir, ".inbox.lock")
    index_path = os.path.join(target_dir, "index.json")

    with file_lock(lock_path, exclusive=True, dir_mode=0o700):
        idx = _load_index(index_path)
        existing = _find_duplicate_record(
            target_dir,
            idx["order"],
            norm["channel"],
            norm["conversation_id"],
            norm["message_ids"],
        )
        if existing is not None:
            return existing

        seq = idx["next_seq"]
        event_id = f"e{seq}"
        record = {"id": event_id, **norm}
        _write_json_atomic(os.path.join(target_dir, f"{event_id}.json"), record, mode=0o600, dir_mode=0o700)
        _write_json_atomic(os.path.join(target_dir, "latest.json"), record, mode=0o600, dir_mode=0o700)

        idx["next_seq"] = seq + 1
        idx["latest"] = event_id
        idx["order"].append(event_id)

        while len(idx["order"]) > limit:
            old_id = idx["order"].pop(0)
            with contextlib.suppress(OSError):
                os.unlink(os.path.join(target_dir, f"{old_id}.json"))

        _write_json_atomic(index_path, idx, mode=0o600, dir_mode=0o700)
        return record


def _normalize_event_id_arg(ev_id: str | None) -> str | None:
    if ev_id is None or ev_id == LATEST_SENTINEL:
        return None
    raw = str(ev_id).strip()
    if not raw or raw.lower() == "latest":
        return None
    if raw.startswith("ev="):
        raw = raw[3:].strip()
    if raw.isdigit():
        raw = f"e{int(raw)}"
    if not EVENT_ID_RE.match(raw):
        raise InboxError(f"错误：无效的收件箱编号 {ev_id!r}")
    return raw


def _read_event_from_dir(target_dir: str, norm_id: str | None) -> dict[str, Any] | None:
    if not os.path.isdir(target_dir):
        return None
    lock_path = os.path.join(target_dir, ".inbox.lock")
    with file_lock(lock_path, exclusive=False, dir_mode=0o700):
        if norm_id is None:
            idx = _load_index(os.path.join(target_dir, "index.json"))
            latest_id = idx.get("latest")
            if latest_id:
                rec = _read_json(os.path.join(target_dir, f"{latest_id}.json"))
                if rec is not None:
                    return _normalize_record_on_read(rec)
            rec = _read_json(os.path.join(target_dir, "latest.json"))
            if rec is not None:
                return _normalize_record_on_read(rec)
            return None
        rec = _read_json(os.path.join(target_dir, f"{norm_id}.json"))
        if rec is not None:
            return _normalize_record_on_read(rec)
        return None


def load_inbox_event(
    ev_id: str | None = None,
    *,
    inbox_dir: str | None = None,
    threads_file: str | None = None,
    super_home: str | None = None,
    cfg: dict[str, Any] | None = None,
) -> dict[str, Any]:
    """Load an inbox event by short ID (`e12` / `12` / `ev=e12`) or latest when omitted.

    Falls back to configured `inbox.legacy_dirs` if an explicit event ID is not found in
    the primary inbox directory (or when the primary inbox is empty).
    """
    resolved_cfg = cfg if cfg is not None else super_config.load_config(super_home)
    primary_dir = resolve_inbox_dir(
        inbox_dir=inbox_dir,
        threads_file=threads_file,
        super_home=super_home,
        cfg=resolved_cfg,
    )
    norm_id = _normalize_event_id_arg(ev_id)

    rec = _read_event_from_dir(primary_dir, norm_id)
    if rec is not None:
        return rec

    legacy_dirs = (
        []
        if inbox_dir is not None
        else super_config.legacy_inbox_dirs(super_home=super_home, cfg=resolved_cfg, threads_path=threads_file)
    )
    for ldir in legacy_dirs:
        if os.path.abspath(ldir) == os.path.abspath(primary_dir):
            continue
        rec = _read_event_from_dir(ldir, norm_id)
        if rec is not None:
            return rec

    if not os.path.isdir(primary_dir):
        raise InboxError(f"错误：收件箱为空（尚未记录消息：{primary_dir}）")
    if norm_id is None:
        raise InboxError("错误：收件箱为空，没有可导入的最新消息")
    raise InboxError(f"错误：收件箱中未找到消息 {norm_id}")


# Compatibility alias
read_inbox_event = load_inbox_event


def list_inbox_events(
    limit: int = 20,
    *,
    inbox_dir: str | None = None,
    threads_file: str | None = None,
    super_home: str | None = None,
    cfg: dict[str, Any] | None = None,
) -> list[dict[str, Any]]:
    """Return recent inbox events (newest first), up to `limit`."""
    resolved_cfg = cfg if cfg is not None else super_config.load_config(super_home)
    target_dir = resolve_inbox_dir(
        inbox_dir=inbox_dir,
        threads_file=threads_file,
        super_home=super_home,
        cfg=resolved_cfg,
    )
    if not os.path.isdir(target_dir):
        return []
    cap = max(1, int(limit))
    lock_path = os.path.join(target_dir, ".inbox.lock")
    with file_lock(lock_path, exclusive=False, dir_mode=0o700):
        idx = _load_index(os.path.join(target_dir, "index.json"))
        events: list[dict[str, Any]] = []
        for ev_id in reversed(idx["order"]):
            if len(events) >= cap:
                break
            rec = _read_json(os.path.join(target_dir, f"{ev_id}.json"))
            if rec is not None:
                events.append(_normalize_record_on_read(rec))
        return events


def build_ingest_payload(rec: dict[str, Any]) -> dict[str, Any]:
    """Build a normalized ingestion summary (message fields + thread meta patch) from an inbox record."""
    norm = _normalize_record_on_read(rec)
    is_thread = _parse_optional_is_thread(norm)
    meta_patch: dict[str, Any] = {}
    if norm["channel"]:
        meta_patch["channel"] = norm["channel"]
    if norm["conversation_id"]:
        meta_patch["conversation_id"] = norm["conversation_id"]
    if is_thread is not False and norm["thread_key"]:
        meta_patch["thread_key"] = norm["thread_key"]
    for k, v in norm["meta"].items():
        if k == "is_thread":
            continue
        if is_thread is False and k in ("thread_key", "root_id"):
            continue
        if v is not None and k not in meta_patch:
            meta_patch[k] = v
    res: dict[str, Any] = {
        "id": norm.get("id", ""),
        "channel": norm["channel"],
        "source": norm["source"],
        "conversation_id": norm["conversation_id"],
        "thread_key": "" if is_thread is False else norm["thread_key"],
        "message_id": norm["message_id"],
        "sender": norm["sender"],
        "text": norm["text"],
        "quote": norm["quote"],
        "attachments": norm["attachments"],
        "meta": meta_patch,
        "event_kind": str(norm.get("event_kind") or "").strip(),
        "created_at": norm["created_at"],
    }
    if is_thread is not None:
        res["is_thread"] = is_thread
    return res


def _event_dedup_keys(rec: dict[str, Any]) -> list[str]:
    norm = _normalize_record_on_read(rec)
    conv_id = norm["conversation_id"]
    msg_ids = norm["message_ids"]
    if msg_ids:
        return [f"msg:{conv_id}:{mid}" for mid in msg_ids]
    ev_id = str(norm.get("id") or "").strip()
    return [f"ev:{ev_id}"] if ev_id else []


def is_event_ingested(thread: dict[str, Any], rec: dict[str, Any]) -> bool:
    meta = thread.get("meta")
    if not isinstance(meta, dict):
        return False
    ingested = meta.get("ingested_events")
    if not isinstance(ingested, list):
        return False
    ingested_set = {str(x) for x in ingested}
    keys = _event_dedup_keys(rec)
    if not keys:
        return False
    return all(k in ingested_set for k in keys)


def _record_ingested_keys(thread: dict[str, Any], rec: dict[str, Any]) -> None:
    keys = _event_dedup_keys(rec)
    if not keys:
        return
    meta = thread.setdefault("meta", {})
    existing = meta.get("ingested_events")
    cur = [str(x) for x in existing] if isinstance(existing, list) else []
    seen = set(cur)
    for k in keys:
        if k not in seen:
            cur.append(k)
            seen.add(k)
    if len(cur) > MAX_INGESTED_EVENT_KEYS:
        cur = cur[-MAX_INGESTED_EVENT_KEYS:]
    meta["ingested_events"] = cur


def _merge_event_meta(thread: dict[str, Any], rec: dict[str, Any], *, fill_source: bool = True) -> None:
    payload = build_ingest_payload(rec)
    rec_is_thread = _parse_optional_is_thread(rec)
    meta = thread.setdefault("meta", {})
    existing_conv = str(meta.get("conversation_id") or meta.get("chat_id") or "").strip()
    existing_tkey = str(meta.get("thread_key") or meta.get("root_id") or "").strip()
    # Guard against mutating an already-bound main-chat Thread into a topic Thread
    # (or writing thread_key/root_id from an explicit `is_thread=False` event).
    forbid_thread_keys = (bool(existing_conv) and not existing_tkey) or (rec_is_thread is False)
    for k, v in payload["meta"].items():
        if v is None or v == "":
            continue
        if forbid_thread_keys and k in ("thread_key", "root_id"):
            continue
        cur = meta.get(k)
        if cur is None or (isinstance(cur, str) and not cur.strip()):
            meta[k] = v
    if fill_source:
        src = payload["source"]
        cur_src = str(thread.get("source") or "").strip()
        if src and cur_src in ("", "本地", "local"):
            thread["source"] = src


def build_incoming_message(rec: dict[str, Any], msg_id: str, ts: str | None = None) -> dict[str, Any]:
    norm = _normalize_record_on_read(rec)
    text = norm["text"]
    attachments = norm["attachments"]
    if not text and not attachments:
        raise InboxError(f"错误：收件箱消息 {norm.get('id') or ''} 正文为空")
    msg: dict[str, Any] = {
        "id": msg_id,
        "role": "incoming",
        "text": text or "[附件]",
        "ts": ts or now_iso(),
    }
    if norm["sender"]:
        msg["sender"] = norm["sender"]
    if norm["quote"]:
        msg["quote"] = norm["quote"]
    if attachments:
        msg["attachments"] = attachments
    return msg


def append_inbox_to_thread_unlocked(
    thread: dict[str, Any],
    rec: dict[str, Any],
    *,
    data_path: str | None = None,
    threads_dir: str | None = None,
    fill_source: bool = True,
    ts: str | None = None,
    reactivate: bool | None = None,
) -> tuple[str | None, bool]:
    """Idempotently append an inbox record as an `incoming` message to `threads/<tid>.d/messages.json`.

    Caller MUST already hold exclusive `thread_store.store_lock(data_path)`.
    For non-reaction events (unless `reactivate=False`), appending a new message to a
    `done` Thread clears `done` so it returns to active.
    Returns `(msg_id, added)`. When already ingested, returns `(None, False)`.
    """
    if is_event_ingested(thread, rec):
        _merge_event_meta(thread, rec, fill_source=fill_source)
        return None, False

    norm = _normalize_record_on_read(rec)
    if not norm["text"] and not norm["attachments"]:
        raise InboxError(f"错误：收件箱消息 {norm.get('id') or ''} 正文为空")

    if reactivate is None:
        reactivate = str(norm.get("event_kind") or "").strip() != "reaction"

    tid = str(thread.get("id") or "").strip()
    if not tid:
        raise InboxError("错误：Thread 缺少 id")

    stamp = ts or now_iso()
    mp = thread_store.messages_file_path(tid, data_path=data_path, threads_dir=threads_dir)
    with thread_store.messages_lock(mp, exclusive=True):
        doc = thread_store.read_messages_unlocked(mp, tid=tid)
        msg_id = thread_store.next_message_id_from_doc(doc)
        msg = build_incoming_message(norm, msg_id, ts=stamp)
        doc["messages"].append(msg)
        thread_store.write_messages_atomic_unlocked(mp, doc)
        thread_store.refresh_thread_index_stats(thread, doc["messages"])

    _merge_event_meta(thread, norm, fill_source=fill_source)
    _record_ingested_keys(thread, norm)
    if reactivate and thread.get("done") is True:
        thread["done"] = False
    thread["updated_at"] = stamp
    return msg["id"], True


def _thread_channel_keys(meta: dict[str, Any]) -> tuple[str, str, str]:
    ch = str(meta.get("channel") or "").strip()
    conv = str(meta.get("conversation_id") or meta.get("chat_id") or "").strip()
    tkey = str(meta.get("thread_key") or meta.get("root_id") or "").strip()
    return ch, conv, tkey


def find_open_threads_for_conversation(
    conversation_id: str,
    thread_key: str = "",
    message_id: str = "",
    *,
    channel: str = "",
    threads_file: str | None = None,
    super_home: str | None = None,
) -> list[dict[str, Any]]:
    """Read-only lookup of open Threads matching `conversation_id` (and optionally `thread_key`/`message_id`)."""
    cid = str(conversation_id or "").strip()
    tkey = str(thread_key or "").strip()
    mid = str(message_id or "").strip()
    ch = str(channel or "").strip()
    if not cid:
        return []

    data_path = resolve_threads_file(threads_file=threads_file, super_home=super_home)
    if not os.path.exists(data_path):
        return []

    with thread_store.store_lock(data_path, exclusive=False):
        store = thread_store.read_store_unlocked(data_path)

    open_for_conv: list[tuple[dict[str, Any], str]] = []
    exact_matches: list[tuple[dict[str, Any], str]] = []
    for th in store.get("threads", []):
        if th.get("done") is True:
            continue
        meta = th.get("meta")
        if not isinstance(meta, dict):
            continue
        m_ch, m_conv, m_tkey = _thread_channel_keys(meta)
        if ch and m_ch and m_ch != ch:
            continue
        if m_conv != cid:
            continue
        open_for_conv.append((th, m_tkey))
        if m_tkey and ((tkey and m_tkey == tkey) or (mid and m_tkey == mid)):
            exact_matches.append((th, m_tkey))

    if exact_matches:
        return [
            {
                "id": str(th["id"]),
                "title": str(th.get("title") or ""),
                "thread_key": m_tkey,
                "exact": True,
            }
            for th, m_tkey in exact_matches
        ]

    if not tkey and open_for_conv:
        empty_key = [(th, m_tkey) for th, m_tkey in open_for_conv if not m_tkey]
        if empty_key:
            return [
                {
                    "id": str(th["id"]),
                    "title": str(th.get("title") or ""),
                    "thread_key": m_tkey,
                    "exact": False,
                }
                for th, m_tkey in empty_key
            ]
        if len(open_for_conv) == 1:
            th, m_tkey = open_for_conv[0]
            return [
                {
                    "id": str(th["id"]),
                    "title": str(th.get("title") or ""),
                    "thread_key": m_tkey,
                    "exact": False,
                }
            ]
    return []


def auto_append_to_matching_thread(
    rec: dict[str, Any],
    *,
    threads_file: str | None = None,
    threads_dir: str | None = None,
    super_home: str | None = None,
) -> tuple[str, str | None, bool] | None:
    """If `(conversation_id, thread_key)` or main-chat quote chain uniquely matches a Thread, append idempotently.

    - Non-reaction messages with `thread_key` match open Threads first; if none match,
      also match a unique `done` Thread with the same `(conversation_id, thread_key)`,
      reactivating it.
    - Non-reaction main-chat quote replies (`thread_key == ""` with `quote_id`/`quote_ids`/
      `reply_to_message_id`) match main-chat Threads (empty `meta.thread_key`/`meta.root_id`,
      open preferred over done) in the same `(channel, conversation_id)` whose
      `meta.ingested_events` contains `msg:{conversation_id}:{qref}` for any referenced ID,
      keeping `meta.thread_key` / `meta.root_id` untouched (empty).
    - Plain main-chat messages (`thread_key == ""` and no quote refs) return `None`.
    - For `event_kind == 'reaction'`, only open Threads match (never reactivates `done`),
      also allowing `meta.thread_key == target_message_id` or a unique open Thread for
      `conversation_id` with empty `thread_key` when event `thread_key` is empty.
    Returns `(thread_id, msg_id, added)` on match, or `None` otherwise.
    """
    norm = _normalize_record_on_read(rec)
    channel = norm["channel"]
    conv_id = norm["conversation_id"]
    thread_key = norm["thread_key"]
    is_reaction = str(norm.get("event_kind") or "").strip() == "reaction"
    target_msg_id = str(norm.get("target_message_id") or norm.get("target_msg_id") or "").strip()
    quote_refs = list(norm.get("quote_ids") or ())

    if not conv_id:
        return None
    if not is_reaction and not thread_key and not quote_refs:
        return None
    if not norm["text"] and not norm["attachments"]:
        return None

    data_path = resolve_threads_file(threads_file=threads_file, super_home=super_home)
    if not os.path.exists(data_path):
        return None

    quote_event_keys = {f"msg:{conv_id}:{qref}" for qref in quote_refs} if (not is_reaction and not thread_key and quote_refs) else set()

    with thread_store.store_lock(data_path, exclusive=True):
        store = thread_store.read_store_unlocked(data_path)
        open_matches: list[dict[str, Any]] = []
        done_matches: list[dict[str, Any]] = []
        empty_key_matches: list[dict[str, Any]] = []

        for th in store.get("threads", []):
            is_done = th.get("done") is True
            if is_reaction and is_done:
                continue
            meta = th.get("meta")
            if not isinstance(meta, dict):
                continue
            m_ch, m_conv, m_tkey = _thread_channel_keys(meta)
            if channel and m_ch and m_ch != channel:
                continue
            if m_conv != conv_id:
                continue
            if is_reaction:
                if m_tkey and ((thread_key and m_tkey == thread_key) or (target_msg_id and m_tkey == target_msg_id)):
                    open_matches.append(th)
                elif not m_tkey:
                    empty_key_matches.append(th)
            elif thread_key:
                if m_tkey == thread_key:
                    (done_matches if is_done else open_matches).append(th)
            elif quote_event_keys:
                if not m_tkey:
                    ingested = meta.get("ingested_events")
                    if isinstance(ingested, list) and any(str(k) in quote_event_keys for k in ingested):
                        (done_matches if is_done else open_matches).append(th)

        if is_reaction:
            matches = open_matches
            if not matches and not thread_key and len(empty_key_matches) == 1:
                matches = empty_key_matches
        else:
            matches = open_matches if open_matches else done_matches

        if len(matches) != 1:
            return None

        target = matches[0]
        msg_id, added = append_inbox_to_thread_unlocked(
            target,
            norm,
            data_path=data_path,
            threads_dir=threads_dir,
            fill_source=False,
            reactivate=not is_reaction,
        )
        if added:
            thread_store.write_store_atomic_unlocked(data_path, store)
        return str(target["id"]), msg_id, added

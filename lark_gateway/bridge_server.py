"""Two-mode Lark Bridge runner and pure-stdlib loopback HTTP/SSE Bridge Server.

Modes:
1. External bridge adapter (`backend="larkx"` or explicit `command`):
   ensures a 0600 Bearer token file (>= 16 bytes) exists, launches and supervises
   the local Bridge process with clean signal forwarding.
2. Built-in pure-stdlib loopback HTTP/SSE Bridge Server (`BuiltInBridgeServer` +
   pluggable `BridgeBackend` + `MemoryBridgeBackend` reference/test backend):
   enforces loopback-only `Host` header (403 otherwise) and constant-time Bearer
   token auth (401 otherwise), implementing the full Bridge wire protocol:
   `/health`, `/events` (SSE), `/events/poll`, `/send`, `/self-chat`, `/history`,
   `/message`, `/check-handled`, `/media/upload`, `/media/download`, `/react`,
   `/notify/macos`.
"""

from __future__ import annotations

import argparse
import base64
import contextlib
import hmac
import http.server
import json
import os
import secrets
import shutil
import signal
import socketserver
import subprocess
import sys
import tempfile
import threading
import time
import urllib.parse
import uuid
from pathlib import Path
from typing import Any, Callable, Optional

from .config import DEFAULT_BRIDGE_TOKEN_FILE, load_config
from .media_store import MAX_IMAGE_BYTES, sniff_image_ext_and_mime

_LOOPBACK_HOSTS = {"127.0.0.1", "localhost", "::1"}
_SYSTEM_RECEIPT_PREFIXES = (
    "⏳ 飞书助手",
    "⚠️ 飞书助手",
    "❌ 飞书助手",
    "⏳ Personal 飞书助手",
    "⚠️ Personal 飞书助手",
    "❌ Personal 飞书助手",
)


def _default_log(msg: str) -> None:
    ts = time.strftime("%Y-%m-%d %H:%M:%S")
    print(f"[{ts}] [lark-bridge] {msg}", flush=True)


def is_loopback_bind_host(host: str) -> bool:
    h = str(host or "").strip().lower()
    if h.startswith("[") and h.endswith("]"):
        h = h[1:-1]
    return h in _LOOPBACK_HOSTS


def is_loopback_host_header(host_header: str | None) -> bool:
    raw = str(host_header or "").strip().lower()
    if not raw:
        return False
    if raw.startswith("["):
        end = raw.find("]")
        if end == -1:
            return False
        host_part = raw[1:end]
        rest = raw[end + 1 :]
        if rest and not (rest.startswith(":") and rest[1:].isdigit()):
            return False
        return host_part in _LOOPBACK_HOSTS
    if raw.count(":") > 1:
        # Unbracketed IPv6 literal without port (rare)
        return raw in _LOOPBACK_HOSTS
    host_part, sep, port_part = raw.partition(":")
    if sep and (not port_part.isdigit()):
        return False
    return host_part in _LOOPBACK_HOSTS


def ensure_token_file(path: Path | str, *, min_bytes: int = 16) -> str:
    """Ensure a 0600 Bearer token file with at least `min_bytes` bytes exists."""
    tok_path = Path(os.path.expanduser(str(path)))
    if tok_path.is_file():
        try:
            existing = tok_path.read_text(encoding="utf-8").strip()
            if len(existing.encode("utf-8")) >= min_bytes:
                with contextlib.suppress(OSError):
                    os.chmod(tok_path, 0o600)
                return existing
        except OSError:
            pass

    tok_path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    with contextlib.suppress(OSError):
        os.chmod(tok_path.parent, 0o700)

    token = secrets.token_urlsafe(max(24, min_bytes))
    fd, tmp_name = tempfile.mkstemp(prefix=".tmp-token-", dir=str(tok_path.parent))
    try:
        os.fchmod(fd, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write(token + "\n")
            fh.flush()
            os.fsync(fh.fileno())
        os.chmod(tmp_name, 0o600)
        os.replace(tmp_name, tok_path)
    except Exception:
        with contextlib.suppress(OSError):
            os.unlink(tmp_name)
        raise
    return token


class BridgeBackend:
    """Pluggable backend interface for `BuiltInBridgeServer`."""

    def health(self) -> dict[str, Any]:
        raise NotImplementedError

    def get_self_chat(self) -> dict[str, Any]:
        raise NotImplementedError

    def poll_events(
        self,
        *,
        since: int = 0,
        boot_id: str = "",
        timeout: float = 0.0,
        limit: int = 100,
        stop_event: Optional[threading.Event] = None,
    ) -> tuple[int, dict[str, Any]]:
        raise NotImplementedError

    def wait_for_events(
        self,
        *,
        since: int,
        boot_id: str,
        timeout: float = 15.0,
        stop_event: Optional[threading.Event] = None,
    ) -> tuple[str, list[dict[str, Any]]]:
        raise NotImplementedError

    def send_message(self, payload: dict[str, Any]) -> tuple[int, dict[str, Any]]:
        raise NotImplementedError

    def get_history(
        self,
        *,
        chat_id: str,
        limit: int = 10,
        anchor: str = "",
        remote: bool = False,
    ) -> list[dict[str, Any]]:
        raise NotImplementedError

    def get_message(
        self,
        *,
        msg_id: str,
        chat_id: str = "",
        remote: bool = True,
    ) -> Optional[dict[str, Any]]:
        raise NotImplementedError

    def check_handled(self, payload: dict[str, Any]) -> tuple[int, dict[str, Any]]:
        raise NotImplementedError

    def upload_media(self, *, filename: str, data: bytes, mime: str) -> tuple[int, dict[str, Any]]:
        raise NotImplementedError

    def download_media(self, *, msg_id: str, key: str, chat_id: str) -> Optional[tuple[bytes, str]]:
        raise NotImplementedError

    def react(self, *, msg_id: str, emoji: str, delete: bool = False) -> tuple[int, dict[str, Any]]:
        raise NotImplementedError

    def notify_macos(self, *, title: str, subtitle: str, body: str) -> dict[str, Any]:
        raise NotImplementedError

    def notify_shutdown(self) -> None:
        pass


class MemoryBridgeBackend(BridgeBackend):
    """Thread-safe in-memory Bridge backend for testing, local dev, and reference."""

    def __init__(
        self,
        *,
        my_user_id: str = "u_owner_001",
        owner_name: str = "Owner",
        self_chat_id: str = "chat_self_001",
        boot_id: str = "",
    ):
        self.my_user_id = str(my_user_id)
        self.owner_name = str(owner_name)
        self.self_chat_id = str(self_chat_id)
        self.boot_id = boot_id or f"boot-{uuid.uuid4().hex[:12]}"
        self.seq = 0
        self.events: list[dict[str, Any]] = []
        self.sent: list[dict[str, Any]] = []
        self.sent_ids: set[str] = set()
        self.history_db: dict[str, list[dict[str, Any]]] = {}
        self.messages_by_id: dict[str, dict[str, Any]] = {}
        self.macos_notifications: list[dict[str, Any]] = []
        self.read_states: dict[str, bool] = {}
        self.reaction_states: dict[str, bool] = {}
        self.uploaded_media: list[dict[str, Any]] = []
        self.media_blobs: dict[str, tuple[bytes, str]] = {}
        self.download_calls: list[dict[str, str]] = []
        self.reactions_sent: list[dict[str, Any]] = []
        self.fail_check_handled = False
        self.fail_next_polls = 0
        self._msg_seq = 0
        self._upload_seq = 0
        self._lock = threading.Lock()
        self._cond = threading.Condition(self._lock)

    def notify_shutdown(self) -> None:
        with self._cond:
            self._cond.notify_all()

    def health(self) -> dict[str, Any]:
        with self._lock:
            return {
                "ok": True,
                "mode": "bridge",
                "backend": "builtin",
                "boot_id": self.boot_id,
                "state": "running",
                "mark_read": False,
                "agent_backend": "none",
                "last_seq": self.seq,
            }

    def get_self_chat(self) -> dict[str, Any]:
        return {
            "ok": True,
            "chat_id": self.self_chat_id,
            "my_user_id": self.my_user_id,
        }

    def poll_events(
        self,
        *,
        since: int = 0,
        boot_id: str = "",
        timeout: float = 0.0,
        limit: int = 100,
        stop_event: Optional[threading.Event] = None,
    ) -> tuple[int, dict[str, Any]]:
        deadline = time.monotonic() + max(0.0, float(timeout))
        cap = max(1, int(limit or 100))
        with self._cond:
            if self.fail_next_polls > 0:
                self.fail_next_polls -= 1
                return 503, {"detail": "simulated bridge unavailable"}

            while True:
                eff = 0 if (boot_id and boot_id != self.boot_id) else int(since or 0)
                items = [e for e in self.events if int(e.get("seq") or 0) > eff][:cap]
                if items or timeout <= 0 or (stop_event and stop_event.is_set()):
                    return 200, {"boot_id": self.boot_id, "last_seq": self.seq, "events": items}
                rem = deadline - time.monotonic()
                if rem <= 0:
                    return 200, {"boot_id": self.boot_id, "last_seq": self.seq, "events": []}
                self._cond.wait(timeout=min(rem, 0.5))

    def wait_for_events(
        self,
        *,
        since: int,
        boot_id: str,
        timeout: float = 15.0,
        stop_event: Optional[threading.Event] = None,
    ) -> tuple[str, list[dict[str, Any]]]:
        deadline = time.monotonic() + max(0.0, float(timeout))
        with self._cond:
            while True:
                boot_changed = bool(boot_id and boot_id != self.boot_id)
                eff = 0 if boot_changed else int(since or 0)
                items = [e for e in self.events if int(e.get("seq") or 0) > eff]
                if items or boot_changed or (stop_event and stop_event.is_set()):
                    return self.boot_id, items
                rem = deadline - time.monotonic()
                if rem <= 0:
                    return self.boot_id, []
                self._cond.wait(timeout=min(rem, 0.5))

    def send_message(self, payload: dict[str, Any]) -> tuple[int, dict[str, Any]]:
        target = str(payload.get("target") or "chat")
        raw_cid = str(payload.get("chat_id") or "")
        chat_id = self.self_chat_id if (target == "self_chat" or raw_cid == "self") else raw_cid
        if not chat_id:
            return 400, {"detail": "chat_id is required"}

        with self._lock:
            self._msg_seq += 1
            mid = f"om_sent_{self._msg_seq}"
            txt_val = str(payload.get("text") or "")
            rec = {
                "msg_id": mid,
                "chat_id": chat_id,
                "text": txt_val,
                "root_id": payload.get("root_id"),
                "quote_id": payload.get("quote_id"),
                "markdown": bool(payload.get("markdown", False)),
                "mentions": list(payload.get("mentions") or []),
                "image_key": payload.get("image_key"),
                "images": payload.get("images"),
                "mark_agent_sent": bool(payload.get("mark_agent_sent", True)),
            }
            self.sent.append(rec)
            self.sent_ids.add(mid)
            has_root = bool(str(payload.get("root_id") or "").strip())
            eff_root = str(payload.get("root_id") or "").strip()
            eff_quote = str(payload.get("quote_id") or "").strip() if not has_root else ""
            hist_item = {
                "msg_id": mid,
                "chat_id": chat_id,
                "sender_id": self.my_user_id,
                "sender_name": self.owner_name,
                "direction": "out",
                "is_thread": has_root,
                "scope": "topic" if has_root else "chat",
                "anchor": eff_root,
                "root_id": eff_root,
                "parent_id": str(payload.get("quote_id") or payload.get("root_id") or ""),
                "quote_id": eff_quote,
                "content": txt_val,
                "create_time": int(time.time()),
            }
            self.history_db.setdefault(chat_id, []).append(hist_item)
            self.messages_by_id[mid] = dict(hist_item)
        return 200, {"ok": True, "msg_id": mid, "chat_id": chat_id}

    def get_history(
        self,
        *,
        chat_id: str,
        limit: int = 10,
        anchor: str = "",
        remote: bool = False,
    ) -> list[dict[str, Any]]:
        _ = remote
        cap = max(1, int(limit or 10))
        anc = str(anchor or "").strip()
        with self._lock:
            items = list(self.history_db.get(str(chat_id), []))
        if anc:
            items = [m for m in items if str(m.get("anchor") or "") == anc or str(m.get("msg_id") or "") == anc]
        return [dict(m) for m in items[-cap:]]

    def get_message(
        self,
        *,
        msg_id: str,
        chat_id: str = "",
        remote: bool = True,
    ) -> Optional[dict[str, Any]]:
        _ = remote
        mid = str(msg_id or "").strip()
        cid = str(chat_id or "").strip()
        with self._lock:
            found = self.messages_by_id.get(mid)
            if found is not None:
                return dict(found)
            if cid:
                for item in self.history_db.get(cid, []):
                    if str(item.get("msg_id") or "") == mid:
                        return dict(item)
            for items in self.history_db.values():
                for item in items:
                    if str(item.get("msg_id") or "") == mid:
                        return dict(item)
        return None

    def check_handled(self, payload: dict[str, Any]) -> tuple[int, dict[str, Any]]:
        with self._lock:
            if self.fail_check_handled:
                return 503, {"detail": "simulated check-handled error"}
            cid = str(payload.get("chat_id") or "")
            mids = [str(m) for m in (payload.get("msg_ids") or ()) if m]
            id_set = set(mids)
            anc = str(payload.get("anchor") or "")
            max_pos = int(payload.get("max_position") or 0)
            max_ts = int(payload.get("max_create_time") or 0)
            if max_pos < 0 or max_ts < 0:
                return 422, {"detail": "negative position/timestamp"}

            replied = False
            if payload.get("check_reply", True):
                for h in self.history_db.get(cid, []):
                    if h.get("direction") != "out":
                        continue
                    if str(h.get("msg_id") or "") in id_set:
                        continue
                    txt = str(h.get("content") or "").strip()
                    if txt.startswith(_SYSTEM_RECEIPT_PREFIXES):
                        continue
                    r_anc = str(h.get("anchor") or "")
                    r_root = str(h.get("root_id") or "")
                    r_parent = str(h.get("parent_id") or "")
                    direct = bool(id_set and (r_anc in id_set or r_root in id_set or r_parent in id_set))
                    if anc:
                        if r_anc != anc and not direct:
                            continue
                    else:
                        if r_anc and not direct:
                            continue
                    if direct:
                        replied = True
                        break
                    r_pos = int(h.get("position") or 0)
                    r_ts = int(h.get("create_time") or 0)
                    if max_pos > 0 and r_pos > 0:
                        if r_pos > max_pos:
                            replied = True
                            break
                        continue
                    if max_ts > 0 and r_ts > 0 and ((r_pos == 0 and r_ts >= max_ts) or r_ts > max_ts):
                        replied = True
                        break

            if replied:
                return 200, {
                    "ok": True,
                    "replied": True,
                    "all_read": False,
                    "all_reacted": False,
                    "all_handled": True,
                    "read_check_ok": False,
                    "read_status": {},
                    "unread_msg_ids": [],
                    "reaction_check_ok": False,
                    "reaction_status": {},
                    "reacted_msg_ids": [],
                    "unhandled_msg_ids": [],
                }

            check_read = bool(payload.get("check_read", True))
            check_reaction = bool(payload.get("check_reaction", True))
            read_status = {m: bool(self.read_states.get(m, False)) for m in mids} if check_read else {}
            read_ok = bool(check_read and mids)
            react_status = {m: bool(self.reaction_states.get(m, False)) for m in mids} if check_reaction else {}
            react_ok = bool(check_reaction and mids)
            unread = [m for m in mids if not read_status.get(m, False)]
            reacted = [m for m in mids if react_status.get(m, False)]
            unhandled = [m for m in mids if not read_status.get(m, False) and not react_status.get(m, False)]
            all_read = bool(read_ok and not unread)
            all_reacted = bool(react_ok and len(reacted) == len(mids))
            all_handled = bool((read_ok or react_ok) and not unhandled)
            return 200, {
                "ok": True,
                "replied": False,
                "all_read": all_read,
                "all_reacted": all_reacted,
                "all_handled": all_handled,
                "read_check_ok": read_ok,
                "read_status": read_status,
                "unread_msg_ids": unread,
                "reaction_check_ok": react_ok,
                "reaction_status": react_status,
                "reacted_msg_ids": reacted,
                "unhandled_msg_ids": unhandled,
            }

    def upload_media(self, *, filename: str, data: bytes, mime: str) -> tuple[int, dict[str, Any]]:
        if not data:
            return 400, {"detail": "empty media"}
        if len(data) > MAX_IMAGE_BYTES:
            return 413, {"detail": "media exceeds 20MB limit"}
        _ext, sniffed_mime = sniff_image_ext_and_mime(data)
        eff_mime = mime or sniffed_mime or "application/octet-stream"
        with self._lock:
            self._upload_seq += 1
            key = f"img_v3_builtin_{self._upload_seq}"
            self.media_blobs[key] = (data, eff_mime)
            self.uploaded_media.append(
                {
                    "filename": filename,
                    "mime": eff_mime,
                    "size": len(data),
                    "image_key": key,
                }
            )
        return 200, {"ok": True, "image_key": key, "width": 640, "height": 480}

    def download_media(self, *, msg_id: str, key: str, chat_id: str) -> Optional[tuple[bytes, str]]:
        with self._lock:
            self.download_calls.append({"msg_id": msg_id, "key": key, "chat_id": chat_id})
            return self.media_blobs.get(key)

    def react(self, *, msg_id: str, emoji: str, delete: bool = False) -> tuple[int, dict[str, Any]]:
        if not msg_id or not emoji:
            return 400, {"detail": "msg_id and emoji are required"}
        rec = {"msg_id": str(msg_id), "emoji": str(emoji), "delete": bool(delete)}
        with self._lock:
            self.reactions_sent.append(rec)
        return 200, {"ok": True, **rec}

    def notify_macos(self, *, title: str, subtitle: str, body: str) -> dict[str, Any]:
        with self._lock:
            self.macos_notifications.append({"title": title, "subtitle": subtitle, "body": body})
        return {"ok": True}

    # ---- Helpers for tests & local simulation ----
    def push_message(
        self,
        msg_id: str,
        chat_id: str,
        from_id: str,
        content: str,
        *,
        chat_type: int = 1,
        chat_name: str = "",
        sender_name: str = "",
        at_me: bool = False,
        anchor: str = "",
        is_bot: bool = False,
        parent_id: str = "",
        root_id: str = "",
        quote_id: str = "",
        is_thread: bool | None = None,
        position: int | None = None,
        include_is_thread: bool = True,
        reply_to: dict[str, Any] | None = None,
        force_typed_by_owner: bool | None = None,
        msg_type: int = 4,
        msg_type_name: str | None = None,
        image_keys: list[str] | None = None,
        reactions: list[dict[str, Any]] | None = None,
        stale: bool = False,
    ) -> dict[str, Any]:
        is_own = str(from_id) == self.my_user_id
        is_self_chat = str(chat_id) == self.self_chat_id
        with self._cond:
            typed_by_owner = (
                (is_own and (msg_id not in self.sent_ids))
                if force_typed_by_owner is None
                else bool(force_typed_by_owner)
            )
            self.seq += 1
            mtype_name = msg_type_name or {2: "POST", 4: "TEXT", 5: "IMAGE", 6: "SYSTEM"}.get(msg_type, "UNKNOWN")
            now_ts = int(time.time())
            eff_is_thread = bool(anchor) if is_thread is None else bool(is_thread)
            eff_anchor = str(anchor or "")
            eff_root = str(root_id) if root_id else ("" if (eff_anchor and eff_anchor == str(msg_id)) else eff_anchor)
            eff_parent = (
                str(parent_id)
                if parent_id
                else (str(quote_id) if quote_id else ("" if (eff_anchor and eff_anchor == str(msg_id)) else eff_anchor))
            )
            eff_quote_id = str(quote_id or "").strip()
            if not eff_quote_id and not eff_is_thread and eff_parent and eff_parent != str(msg_id):
                eff_quote_id = eff_parent
            eff_pos = self.seq if position is None else int(position)
            ev: dict[str, Any] = {
                "seq": self.seq,
                "boot_id": self.boot_id,
                "type": "message",
                "ts": time.time(),
                "account_id": "default",
                "my_user_id": self.my_user_id,
                "chat_id": str(chat_id),
                "chat_name": chat_name or (self.owner_name if is_self_chat else str(chat_id)),
                "chat_type": int(chat_type),
                "chat_type_name": {1: "P2P", 2: "GROUP", 3: "TOPIC_GROUP"}.get(int(chat_type), "UNKNOWN"),
                "msg_id": str(msg_id),
                "anchor": eff_anchor,
                "root_id": eff_root,
                "parent_id": eff_parent,
                "reply_to": reply_to,
                "from_id": str(from_id),
                "sender_name": sender_name or (self.owner_name if is_own else str(from_id)),
                "msg_type": int(msg_type),
                "msg_type_name": mtype_name,
                "content": content,
                "at_me": bool(at_me),
                "position": eff_pos,
                "create_time": now_ts,
                "is_own": is_own,
                "is_self_chat": is_self_chat,
                "typed_by_owner": typed_by_owner,
                "is_bot": bool(is_bot),
                "stale": bool(stale),
            }
            if include_is_thread:
                ev["is_thread"] = eff_is_thread
                ev["scope"] = "topic" if eff_is_thread else "chat"
                ev["quote_id"] = eff_quote_id
            if image_keys is not None:
                ev["image_keys"] = list(image_keys)
            self.events.append(ev)
            hist_entry: dict[str, Any] = {
                "msg_id": str(msg_id),
                "chat_id": str(chat_id),
                "sender_id": str(from_id),
                "sender_name": ev["sender_name"],
                "direction": "out" if is_own else "in",
                "anchor": eff_anchor,
                "root_id": eff_root,
                "parent_id": eff_parent,
                "position": eff_pos,
                "msg_type": int(msg_type),
                "msg_type_name": mtype_name,
                "content": content,
                "create_time": now_ts,
            }
            if include_is_thread:
                hist_entry["is_thread"] = eff_is_thread
                hist_entry["scope"] = "topic" if eff_is_thread else "chat"
                hist_entry["quote_id"] = eff_quote_id
            if image_keys is not None:
                hist_entry["image_keys"] = list(image_keys)
            if reactions is not None:
                hist_entry["reactions"] = list(reactions)
            self.history_db.setdefault(str(chat_id), []).append(hist_entry)
            self.messages_by_id[str(msg_id)] = dict(hist_entry)
            self._cond.notify_all()
            return ev

    def push_reaction(
        self,
        msg_id: str,
        *,
        from_id: str = "",
        reaction_type: str = "THUMBSUP",
        is_cancelled: bool = False,
        chat_id: str = "",
        chat_name: str = "",
        chat_type: int = 0,
        anchor: str = "",
        root_id: str = "",
        is_thread: bool | None = None,
        include_is_thread: bool = True,
        sender_name: str = "",
        target_is_own: bool = False,
        target_content: str = "",
    ) -> dict[str, Any]:
        actor = str(from_id or self.my_user_id)
        eff_is_thread = bool(anchor) if is_thread is None else bool(is_thread)
        with self._cond:
            self.seq += 1
            ev = {
                "seq": self.seq,
                "boot_id": self.boot_id,
                "type": "reaction",
                "ts": time.time(),
                "account_id": "default",
                "my_user_id": self.my_user_id,
                "msg_id": str(msg_id),
                "from_id": actor,
                "reaction_type": str(reaction_type),
                "is_own": actor == self.my_user_id,
                "is_cancelled": bool(is_cancelled),
                "chat_id": str(chat_id),
                "chat_name": chat_name or str(chat_id),
                "chat_type": int(chat_type),
                "anchor": str(anchor or ""),
                "root_id": str(root_id or anchor or ""),
                "sender_name": sender_name or (self.owner_name if actor == self.my_user_id else actor),
                "target_is_own": bool(target_is_own),
                "target_content": str(target_content or ""),
            }
            if include_is_thread:
                ev["is_thread"] = eff_is_thread
                ev["scope"] = "topic" if eff_is_thread else "chat"
            self.events.append(ev)
            self._cond.notify_all()
            return ev

    def simulate_restart(self, new_boot_id: str = "") -> str:
        with self._cond:
            self.boot_id = new_boot_id or f"boot-{uuid.uuid4().hex[:12]}"
            self.seq = 0
            self.events = []
            self._cond.notify_all()
            return self.boot_id


class _ThreadedHTTPServer(socketserver.ThreadingMixIn, http.server.HTTPServer):
    daemon_threads = True
    allow_reuse_address = True


class BuiltInBridgeServer:
    """Pure-stdlib loopback HTTP/SSE Bridge Server."""

    def __init__(
        self,
        *,
        host: str = "127.0.0.1",
        port: int = 8766,
        token: str = "",
        token_file: Path | str | None = None,
        backend: BridgeBackend | None = None,
        sse_ping_interval: float = 15.0,
        log_fn: Callable[[str], None] | None = None,
    ):
        if not is_loopback_bind_host(host):
            raise ValueError(f"Bridge server refuses non-loopback bind host: {host!r}")
        self.host = host
        self.requested_port = int(port)
        self.token_file = Path(os.path.expanduser(str(token_file))) if token_file else None
        if token:
            self.token = str(token).strip()
        elif self.token_file is not None:
            self.token = ensure_token_file(self.token_file)
        else:
            self.token = secrets.token_urlsafe(32)
        if len(self.token.encode("utf-8")) < 16:
            raise ValueError("Bridge bearer token must be at least 16 bytes")
        self.backend: BridgeBackend = backend if backend is not None else MemoryBridgeBackend()
        self.sse_ping_interval = max(0.2, float(sse_ping_interval))
        self._log = log_fn or _default_log

        self._stop_event = threading.Event()
        self._server: Optional[_ThreadedHTTPServer] = None
        self._thread: Optional[threading.Thread] = None
        self.port: int = 0

    @property
    def url(self) -> str:
        return f"http://{self.host}:{self.port}"

    def _build_handler_cls(self):
        srv = self

        class BridgeHandler(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, format: str, *args: Any) -> None:
                pass

            def _send_json(self, code: int, obj: dict[str, Any]) -> None:
                body = json.dumps(obj, ensure_ascii=False).encode("utf-8")
                self.send_response(code)
                self.send_header("Content-Type", "application/json; charset=utf-8")
                self.send_header("Content-Length", str(len(body)))
                self.send_header("Connection", "close")
                self.end_headers()
                self.wfile.write(body)

            def _guard_request(self) -> bool:
                if not is_loopback_host_header(self.headers.get("Host")):
                    self._send_json(403, {"detail": "forbidden: loopback Host required"})
                    return False
                auth = self.headers.get("Authorization") or ""
                expected = f"Bearer {srv.token}"
                if not hmac.compare_digest(auth.encode("utf-8"), expected.encode("utf-8")):
                    self._send_json(401, {"detail": "unauthorized"})
                    return False
                return True

            def _read_json_body(self) -> Optional[dict[str, Any]]:
                try:
                    length = int(self.headers.get("Content-Length") or "0")
                except ValueError:
                    self._send_json(400, {"detail": "invalid Content-Length"})
                    return None
                if length < 0 or length > (MAX_IMAGE_BYTES * 2):
                    self._send_json(413, {"detail": "payload too large"})
                    return None
                raw = self.rfile.read(length) if length > 0 else b"{}"
                try:
                    data = json.loads(raw.decode("utf-8") or "{}")
                except ValueError:
                    self._send_json(400, {"detail": "invalid json"})
                    return None
                if not isinstance(data, dict):
                    self._send_json(400, {"detail": "json object expected"})
                    return None
                return data

            def _handle_sse(self, qs: dict[str, list[str]]) -> None:
                try:
                    since = int((qs.get("since") or ["0"])[0])
                except ValueError:
                    since = 0
                boot_id = (qs.get("boot_id") or [""])[0]

                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream; charset=utf-8")
                self.send_header("Cache-Control", "no-cache")
                self.send_header("Connection", "close")
                self.end_headers()

                def _write_sse(event_name: str, payload: dict[str, Any]) -> None:
                    chunk = f"event: {event_name}\ndata: {json.dumps(payload, ensure_ascii=False)}\n\n"
                    self.wfile.write(chunk.encode("utf-8"))
                    self.wfile.flush()

                try:
                    health = srv.backend.health()
                    cur_boot = str(health.get("boot_id") or "")
                    cur_seq = int(health.get("last_seq") or 0)
                    _write_sse("ready", {"boot_id": cur_boot, "last_seq": cur_seq})
                    if boot_id and boot_id != cur_boot:
                        since = 0
                    boot_id = cur_boot

                    while not srv._stop_event.is_set():
                        new_boot, items = srv.backend.wait_for_events(
                            since=since,
                            boot_id=boot_id,
                            timeout=srv.sse_ping_interval,
                            stop_event=srv._stop_event,
                        )
                        if srv._stop_event.is_set():
                            break
                        if new_boot != boot_id:
                            boot_id = new_boot
                            since = 0
                            _write_sse("ready", {"boot_id": boot_id, "last_seq": 0})
                        if items:
                            for ev in items:
                                ev_type = str(ev.get("type") or "message")
                                _write_sse(ev_type, ev)
                                ev_seq = int(ev.get("seq") or 0)
                                if ev_seq > since:
                                    since = ev_seq
                        else:
                            self.wfile.write(b": ping\n\n")
                            self.wfile.flush()
                except (BrokenPipeError, ConnectionResetError, ConnectionAbortedError, OSError):
                    return

            def do_GET(self) -> None:
                if not self._guard_request():
                    return
                parsed = urllib.parse.urlparse(self.path)
                qs = urllib.parse.parse_qs(parsed.query)
                path = parsed.path

                if path == "/health":
                    self._send_json(200, srv.backend.health())
                    return
                if path == "/self-chat":
                    self._send_json(200, srv.backend.get_self_chat())
                    return
                if path == "/events":
                    self._handle_sse(qs)
                    return
                if path == "/events/poll":
                    try:
                        since = int((qs.get("since") or ["0"])[0])
                    except ValueError:
                        since = 0
                    boot_id = (qs.get("boot_id") or [""])[0]
                    try:
                        timeout = float((qs.get("timeout") or ["0"])[0])
                    except ValueError:
                        timeout = 0.0
                    try:
                        limit = int((qs.get("limit") or ["100"])[0])
                    except ValueError:
                        limit = 100
                    code, payload = srv.backend.poll_events(
                        since=since,
                        boot_id=boot_id,
                        timeout=timeout,
                        limit=limit,
                        stop_event=srv._stop_event,
                    )
                    self._send_json(code, payload)
                    return
                if path == "/history":
                    cid = (qs.get("chat_id") or [""])[0]
                    try:
                        limit = int((qs.get("limit") or ["10"])[0])
                    except ValueError:
                        limit = 10
                    anchor = (qs.get("anchor") or [""])[0]
                    remote = ((qs.get("remote") or ["false"])[0]).lower() in ("1", "true", "yes")
                    msgs = srv.backend.get_history(chat_id=cid, limit=limit, anchor=anchor, remote=remote)
                    self._send_json(200, {"chat_id": cid, "messages": msgs})
                    return
                if path == "/message":
                    mid = (qs.get("msg_id") or [""])[0]
                    cid = (qs.get("chat_id") or [""])[0]
                    remote = ((qs.get("remote") or ["true"])[0]).lower() in ("1", "true", "yes")
                    found = srv.backend.get_message(msg_id=mid, chat_id=cid, remote=remote)
                    self._send_json(200, {"ok": True, "found": found is not None, "message": found})
                    return
                if path == "/media/download":
                    mid = (qs.get("msg_id") or [""])[0]
                    key = (qs.get("key") or [""])[0]
                    cid = (qs.get("chat_id") or [""])[0]
                    blob_info = srv.backend.download_media(msg_id=mid, key=key, chat_id=cid)
                    if blob_info is None:
                        self._send_json(404, {"detail": f"media not found: {key}"})
                        return
                    blob, ct = blob_info
                    self.send_response(200)
                    self.send_header("Content-Type", ct or "application/octet-stream")
                    self.send_header("Content-Length", str(len(blob)))
                    self.send_header("Connection", "close")
                    self.end_headers()
                    self.wfile.write(blob)
                    return
                self._send_json(404, {"detail": "not found"})

            def do_POST(self) -> None:
                if not self._guard_request():
                    return
                body = self._read_json_body()
                if body is None:
                    return
                parsed = urllib.parse.urlparse(self.path)
                path = parsed.path

                if path == "/send":
                    code, resp = srv.backend.send_message(body)
                    self._send_json(code, resp)
                    return
                if path == "/check-handled":
                    code, resp = srv.backend.check_handled(body)
                    self._send_json(code, resp)
                    return
                if path == "/media/upload":
                    raw_b64 = str(body.get("data_base64") or "")
                    try:
                        raw_bytes = base64.b64decode(raw_b64, validate=True)
                    except Exception:
                        self._send_json(400, {"detail": "invalid base64"})
                        return
                    code, resp = srv.backend.upload_media(
                        filename=str(body.get("filename") or ""),
                        data=raw_bytes,
                        mime=str(body.get("mime") or ""),
                    )
                    self._send_json(code, resp)
                    return
                if path == "/react":
                    code, resp = srv.backend.react(
                        msg_id=str(body.get("msg_id") or ""),
                        emoji=str(body.get("emoji") or ""),
                        delete=bool(body.get("delete", False)),
                    )
                    self._send_json(code, resp)
                    return
                if path == "/notify/macos":
                    resp = srv.backend.notify_macos(
                        title=str(body.get("title") or ""),
                        subtitle=str(body.get("subtitle") or ""),
                        body=str(body.get("body") or ""),
                    )
                    self._send_json(200, resp)
                    return
                self._send_json(404, {"detail": "not found"})

        return BridgeHandler

    def start(self) -> None:
        if self._server is not None:
            return
        self._stop_event.clear()
        self._server = _ThreadedHTTPServer((self.host, self.requested_port), self._build_handler_cls())
        self.port = int(self._server.server_address[1])
        self._thread = threading.Thread(target=self._server.serve_forever, kwargs={"poll_interval": 0.2}, daemon=True)
        self._thread.start()

    def stop(self) -> None:
        self._stop_event.set()
        self.backend.notify_shutdown()
        if self._server is not None:
            self._server.shutdown()
            self._server.server_close()
            self._server = None
        if self._thread is not None:
            self._thread.join(timeout=3.0)
            self._thread = None

    def serve_forever(self) -> None:
        self.start()
        self._log(f"Built-in Lark Bridge listening on {self.url} (loopback only)")
        try:
            while not self._stop_event.is_set():
                time.sleep(0.25)
        finally:
            self.stop()
            self._log("Built-in Lark Bridge stopped")


def resolve_external_bridge_command(
    *,
    host: str,
    port: int,
    command: list[str] | None = None,
    which_fn: Callable[[str], Optional[str]] | None = None,
) -> Optional[list[str]]:
    if command:
        return [str(x) for x in command if str(x)]
    finder = which_fn or shutil.which
    lark_bin = finder("lark")
    if lark_bin:
        return [lark_bin, "gateway", "--host", str(host), "--port", str(int(port))]
    return None


class ExternalBridgeSupervisor:
    """Launches and supervises an external local Lark Bridge command."""

    def __init__(
        self,
        *,
        command: list[str],
        token_file: Path | str,
        host: str = "127.0.0.1",
        port: int = 8766,
        log_fn: Callable[[str], None] | None = None,
    ):
        if not command:
            raise ValueError("External bridge command cannot be empty")
        if not is_loopback_bind_host(host):
            raise ValueError(f"Bridge refuses non-loopback bind host: {host!r}")
        self.command = list(command)
        self.token_file = Path(os.path.expanduser(str(token_file)))
        self.host = host
        self.port = int(port)
        self._log = log_fn or _default_log
        self._proc: Optional[subprocess.Popen[Any]] = None
        self._stopping = False

    def build_env(self) -> dict[str, str]:
        env = dict(os.environ)
        env["LARK_GATEWAY_HOST"] = self.host
        env["LARK_GATEWAY_PORT"] = str(self.port)
        env["LARK_GATEWAY_TOKEN_FILE"] = str(self.token_file)
        env["SUPER_LARK_GATEWAY_TOKEN_FILE"] = str(self.token_file)
        return env

    def request_stop(self) -> None:
        self._stopping = True
        proc = self._proc
        if proc is not None and proc.poll() is None:
            with contextlib.suppress(OSError):
                proc.terminate()

    def run(self) -> int:
        ensure_token_file(self.token_file)
        env = self.build_env()
        self._log(f"Launching external Lark Bridge: {self.command[0]} ({self.host}:{self.port})")
        self._proc = subprocess.Popen(self.command, env=env)
        try:
            rc = self._proc.wait()
            return 0 if self._stopping else int(rc)
        except KeyboardInterrupt:
            self.request_stop()
            try:
                self._proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                with contextlib.suppress(OSError):
                    self._proc.kill()
            return 0
        finally:
            self._proc = None


def resolve_bridge_mode(
    cfg: dict[str, Any],
    *,
    which_fn: Callable[[str], Optional[str]] | None = None,
) -> tuple[str, list[str]]:
    """Return `("external", cmd)` or `("builtin", [])` according to `bridge_server` config."""
    bs = cfg.get("bridge_server") if isinstance(cfg.get("bridge_server"), dict) else {}
    backend = str(bs.get("backend") or "auto").strip().lower()
    host = str(bs.get("host") or "127.0.0.1").strip() or "127.0.0.1"
    port = int(bs.get("port") or 8766)
    explicit_cmd = list(bs.get("command") or [])

    if backend == "builtin":
        return "builtin", []

    ext_cmd = resolve_external_bridge_command(
        host=host,
        port=port,
        command=explicit_cmd,
        which_fn=which_fn,
    )
    if backend == "larkx":
        if not ext_cmd:
            raise RuntimeError(
                "bridge_server.backend='larkx' requested, but neither bridge_server.command nor `lark` CLI was found."
            )
        return "external", ext_cmd

    # backend == "auto"
    if ext_cmd:
        return "external", ext_cmd
    return "builtin", []


def build_parser() -> argparse.ArgumentParser:
    ap = argparse.ArgumentParser(
        prog="herdr-super-lark-bridge",
        description="Run the Herdr Super Lark Bridge (external adapter or built-in loopback HTTP/SSE server).",
    )
    ap.add_argument("--super-home", default="", help="Optional $SUPER_HOME override")
    ap.add_argument("--host", default="", help="Loopback listen host (default: 127.0.0.1)")
    ap.add_argument("--port", type=int, default=0, help="Listen port (default: 8766)")
    ap.add_argument("--token-file", default="", help="Path to 0600 bearer token file")
    ap.add_argument("--backend", choices=("auto", "larkx", "builtin"), default="", help="Bridge backend mode")
    ap.add_argument("--command", nargs="+", default=None, help="Explicit external bridge command")
    return ap


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    bs_ovr: dict[str, Any] = {}
    if args.host:
        bs_ovr["host"] = args.host
    if args.port:
        bs_ovr["port"] = args.port
    if args.token_file:
        bs_ovr["token_file"] = args.token_file
    if args.backend:
        bs_ovr["backend"] = args.backend
    if args.command:
        bs_ovr["command"] = args.command

    overrides: dict[str, Any] = {}
    if args.super_home:
        overrides["super_dir"] = args.super_home
    if bs_ovr:
        overrides["bridge_server"] = bs_ovr

    cfg = load_config(overrides)
    bs = cfg["bridge_server"]
    host = bs["host"]
    port = bs["port"]
    token_file = bs.get("token_file") or DEFAULT_BRIDGE_TOKEN_FILE

    try:
        mode, cmd = resolve_bridge_mode(cfg)
    except Exception as exc:
        print(f"启动 Bridge 失败: {exc}", file=sys.stderr)
        return 1

    if mode == "external":
        sup = ExternalBridgeSupervisor(command=cmd, token_file=token_file, host=host, port=port)

        def _on_sig(_signum: int, _frame: Any) -> None:
            sup.request_stop()

        for sig in (signal.SIGINT, signal.SIGTERM):
            with contextlib.suppress(ValueError, OSError):
                signal.signal(sig, _on_sig)
        return sup.run()

    try:
        server = BuiltInBridgeServer(host=host, port=port, token_file=token_file)
    except Exception as exc:
        print(f"启动 Built-in Bridge 失败: {exc}", file=sys.stderr)
        return 1

    def _on_builtin_sig(_signum: int, _frame: Any) -> None:
        server._stop_event.set()
        server.backend.notify_shutdown()

    for sig in (signal.SIGINT, signal.SIGTERM):
        with contextlib.suppress(ValueError, OSError):
            signal.signal(sig, _on_builtin_sig)

    try:
        server.serve_forever()
    except KeyboardInterrupt:
        server.stop()
    return 0

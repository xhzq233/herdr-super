"""Pure stdlib HTTP/SSE client for Herdr Super Lark Bridge.

Wire-compatible with both the built-in loopback Bridge server and external
Lark Bridge implementations (e.g., LarkAgentX).
"""

from __future__ import annotations

import asyncio
import base64
import http.client
import json
import mimetypes
import os
import socket
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path
from typing import Any, AsyncIterator, Optional

from .media_store import MAX_IMAGE_BYTES, sniff_image_ext_and_mime

_LOOPBACK_HOSTS = {"127.0.0.1", "localhost", "::1"}


class BridgeError(RuntimeError):
    def __init__(self, status: int, message: str):
        super().__init__(f"Bridge HTTP {status}: {message}")
        self.status = status
        self.message = message


class BridgeClient:
    def __init__(self, base_url: str, token: str, timeout: float = 15.0):
        self.base_url = str(base_url or "").rstrip("/")
        self.token = str(token or "").strip()
        self.timeout = float(timeout)
        parsed = urllib.parse.urlparse(self.base_url)
        self._scheme = parsed.scheme or "http"
        self._host = parsed.hostname or "127.0.0.1"
        self._port = parsed.port or (443 if self._scheme == "https" else 80)
        # Never send loopback bridge calls through system HTTP proxies.
        if self._host.lower() in _LOOPBACK_HOSTS:
            self._opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        else:
            self._opener = urllib.request.build_opener()

    def _headers(self, extra: dict[str, str] | None = None) -> dict[str, str]:
        headers = {
            "Authorization": f"Bearer {self.token}",
            "Accept": "application/json",
        }
        if extra:
            headers.update(extra)
        return headers

    def _request_sync(
        self,
        method: str,
        path: str,
        body: dict[str, Any] | None = None,
        timeout: float | None = None,
    ) -> dict[str, Any]:
        url = self.base_url + path
        data = None
        headers = self._headers()
        if body is not None:
            data = json.dumps(body, ensure_ascii=False).encode("utf-8")
            headers["Content-Type"] = "application/json"
        req = urllib.request.Request(url, data=data, headers=headers, method=method)
        try:
            with self._opener.open(req, timeout=timeout or self.timeout) as resp:
                raw = resp.read().decode("utf-8", errors="replace")
                return json.loads(raw) if raw.strip() else {}
        except urllib.error.HTTPError as exc:
            detail = exc.read().decode("utf-8", errors="replace")
            raise BridgeError(exc.code, detail) from exc

    async def health(self) -> dict[str, Any]:
        return await asyncio.to_thread(self._request_sync, "GET", "/health")

    async def get_self_chat(self) -> dict[str, Any]:
        return await asyncio.to_thread(self._request_sync, "GET", "/self-chat")

    async def poll_events(
        self,
        since: int = 0,
        boot_id: str = "",
        timeout: float = 20.0,
        limit: int = 100,
    ) -> dict[str, Any]:
        q = urllib.parse.urlencode(
            {
                "since": int(since or 0),
                "boot_id": boot_id or "",
                "timeout": float(timeout),
                "limit": int(limit),
            }
        )
        return await asyncio.to_thread(
            self._request_sync,
            "GET",
            f"/events/poll?{q}",
            None,
            max(float(timeout) + 10.0, 15.0),
        )

    async def send_message(
        self,
        chat_id: str = "",
        text: str = "",
        *,
        root_id: str | None = None,
        quote_id: str | None = None,
        target: str = "chat",
        markdown: bool = False,
        mark_agent_sent: bool = True,
        mentions: list[dict[str, Any]] | None = None,
        image_key: str | None = None,
        images: dict[str, Any] | None = None,
    ) -> dict[str, Any]:
        payload: dict[str, Any] = {
            "chat_id": str(chat_id or ""),
            "target": target,
            "text": text,
            "root_id": root_id or None,
            "quote_id": quote_id or None,
            "markdown": bool(markdown),
            "mark_agent_sent": bool(mark_agent_sent),
        }
        if mentions:
            payload["mentions"] = [
                {"user_id": str(m["user_id"]), "name": str(m["name"])}
                for m in mentions
            ]
        if image_key:
            payload["image_key"] = str(image_key)
        if images:
            payload["images"] = dict(images)
        return await asyncio.to_thread(self._request_sync, "POST", "/send", payload)

    async def upload_image(self, path: str | Path) -> dict[str, Any]:
        p = Path(os.path.expanduser(str(path)))
        if not p.is_file():
            raise FileNotFoundError(f"图片文件不存在: {p}")
        data = await asyncio.to_thread(p.read_bytes)
        if not data:
            raise ValueError(f"图片文件为空: {p}")
        if len(data) > MAX_IMAGE_BYTES:
            raise ValueError(f"图片超过 20MB 限制 ({len(data)} bytes): {p}")
        _ext, mime = sniff_image_ext_and_mime(data)
        if not mime:
            mime = (
                {
                    ".jpg": "image/jpeg",
                    ".jpeg": "image/jpeg",
                    ".png": "image/png",
                    ".webp": "image/webp",
                    ".gif": "image/gif",
                }.get(p.suffix.lower())
                or mimetypes.guess_type(p.name)[0]
                or "application/octet-stream"
            )
        payload = {
            "filename": p.name,
            "data_base64": base64.b64encode(data).decode("ascii"),
            "mime": mime,
        }
        return await asyncio.to_thread(self._request_sync, "POST", "/media/upload", payload, 60.0)

    def _download_sync(self, path: str, timeout: float = 60.0) -> tuple[bytes, str]:
        url = self.base_url + path
        req = urllib.request.Request(
            url,
            headers={"Authorization": f"Bearer {self.token}"},
            method="GET",
        )
        try:
            with self._opener.open(req, timeout=timeout) as resp:
                content_type = resp.headers.get("Content-Type") or ""
                raw = resp.read(MAX_IMAGE_BYTES + 1)
                if len(raw) > MAX_IMAGE_BYTES:
                    raise ValueError(f"下载媒体超过 {MAX_IMAGE_BYTES} 字节限制")
                return raw, content_type
        except urllib.error.HTTPError as exc:
            detail = exc.read().decode("utf-8", errors="replace")
            raise BridgeError(exc.code, detail) from exc

    async def download_media(self, msg_id: str, key: str, chat_id: str) -> tuple[bytes, str]:
        q = urllib.parse.urlencode(
            {
                "msg_id": str(msg_id or ""),
                "key": str(key or ""),
                "chat_id": str(chat_id or ""),
            }
        )
        return await asyncio.to_thread(self._download_sync, f"/media/download?{q}", 60.0)

    async def react(self, msg_id: str, emoji: str, *, delete: bool = False) -> dict[str, Any]:
        payload = {
            "msg_id": str(msg_id),
            "emoji": str(emoji),
            "delete": bool(delete),
        }
        return await asyncio.to_thread(self._request_sync, "POST", "/react", payload)

    async def get_history(
        self,
        chat_id: str,
        limit: int = 10,
        anchor: str = "",
        remote: bool = False,
    ) -> list[dict[str, Any]]:
        q = urllib.parse.urlencode(
            {
                "chat_id": str(chat_id),
                "limit": int(limit),
                "anchor": anchor or "",
                "remote": "true" if remote else "false",
            }
        )
        resp = await asyncio.to_thread(self._request_sync, "GET", f"/history?{q}")
        return list(resp.get("messages") or [])

    async def get_message(
        self,
        msg_id: str,
        chat_id: str = "",
        remote: bool = True,
    ) -> Optional[dict[str, Any]]:
        mid = str(msg_id or "").strip()
        if not mid or mid == "0":
            return None
        q = urllib.parse.urlencode(
            {
                "msg_id": mid,
                "chat_id": str(chat_id or ""),
                "remote": "true" if remote else "false",
            }
        )
        resp = await asyncio.to_thread(self._request_sync, "GET", f"/message?{q}", None, 10.0)
        msg = (resp or {}).get("message")
        return msg if isinstance(msg, dict) else None

    async def check_handled(
        self,
        chat_id: str,
        msg_ids: list[str],
        *,
        anchor: str = "",
        max_position: int = 0,
        max_create_time: int = 0,
        check_read: bool = True,
        check_reply: bool = True,
        check_reaction: bool = True,
    ) -> dict[str, Any]:
        payload = {
            "chat_id": str(chat_id or ""),
            "msg_ids": [str(m) for m in (msg_ids or ()) if m],
            "anchor": str(anchor or ""),
            "max_position": max(0, int(max_position or 0)),
            "max_create_time": max(0, int(max_create_time or 0)),
            "check_read": bool(check_read),
            "check_reply": bool(check_reply),
            "check_reaction": bool(check_reaction),
        }
        return await asyncio.to_thread(self._request_sync, "POST", "/check-handled", payload, 10.0)

    async def notify_macos(self, title: str, subtitle: str, body: str) -> bool:
        try:
            res = await asyncio.to_thread(
                self._request_sync,
                "POST",
                "/notify/macos",
                {"title": title, "subtitle": subtitle, "body": body},
                10.0,
            )
            return bool(res.get("ok"))
        except Exception:
            return False

    async def stream_events(self, since: int = 0, boot_id: str = "") -> AsyncIterator[dict[str, Any]]:
        """Subscribe to Bridge SSE `/events` and yield decoded event dicts."""
        loop = asyncio.get_running_loop()
        queue: asyncio.Queue[tuple[str, Any]] = asyncio.Queue()
        stop_flag: dict[str, Any] = {"stop": False, "conn": None}
        q = urllib.parse.urlencode({"since": int(since or 0), "boot_id": boot_id or ""})
        path = f"/events?{q}"

        def reader() -> None:
            conn = None
            try:
                conn_cls = http.client.HTTPSConnection if self._scheme == "https" else http.client.HTTPConnection
                conn = conn_cls(self._host, self._port, timeout=35)
                stop_flag["conn"] = conn
                conn.request("GET", path, headers=self._headers({"Accept": "text/event-stream"}))
                resp = conn.getresponse()
                if resp.status != 200:
                    body = resp.read().decode("utf-8", errors="replace")
                    loop.call_soon_threadsafe(queue.put_nowait, ("error", BridgeError(resp.status, body)))
                    return
                ev_type = "message"
                data_lines: list[str] = []
                while not stop_flag["stop"]:
                    raw_line = resp.readline()
                    if not raw_line:
                        break
                    line = raw_line.decode("utf-8", errors="replace").rstrip("\r\n")
                    if line == "":
                        if data_lines:
                            raw_data = "\n".join(data_lines)
                            try:
                                payload = json.loads(raw_data)
                                if isinstance(payload, dict):
                                    payload.setdefault("_sse_event", ev_type)
                                    loop.call_soon_threadsafe(queue.put_nowait, ("event", payload))
                            except ValueError:
                                pass
                        ev_type = "message"
                        data_lines = []
                    elif line.startswith(":"):
                        continue
                    elif line.startswith("event:"):
                        ev_type = line[6:].strip()
                    elif line.startswith("data:"):
                        data_lines.append(line[5:].lstrip())
            except Exception as exc:
                if not stop_flag["stop"]:
                    loop.call_soon_threadsafe(queue.put_nowait, ("error", exc))
            finally:
                if conn is not None:
                    try:
                        conn.close()
                    except Exception:
                        pass
                loop.call_soon_threadsafe(queue.put_nowait, ("eof", None))

        task = asyncio.create_task(asyncio.to_thread(reader))
        try:
            while True:
                kind, item = await queue.get()
                if kind == "event":
                    yield item
                elif kind == "error":
                    raise item
                else:
                    break
        finally:
            stop_flag["stop"] = True
            conn_ref = stop_flag.get("conn")
            if conn_ref is not None:
                try:
                    sock = getattr(conn_ref, "sock", None)
                    if sock is not None:
                        try:
                            sock.shutdown(socket.SHUT_RDWR)
                        except OSError:
                            pass
                        sock.close()
                    conn_ref.close()
                except Exception:
                    pass
            task.cancel()
            await asyncio.gather(task, return_exceptions=True)


# Compatibility aliases
GatewayError = BridgeError
GatewayClient = BridgeClient

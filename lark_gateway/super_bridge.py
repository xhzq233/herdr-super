"""Resident Super FIFO delivery bridge (`SuperDeliveryBridge`).

Responsibilities:
- Serializes incoming Lark triggers (`triage`, `owner_ai`, `self_chat`) into a
  persistent SQLite-backed FIFO queue for the resident Super agent.
- Checks herdr agent status before delivery (`working` -> safe queue without
  interrupting; `blocked`/`offline` -> user notice for owner commands, silent
  skip for background triage).
- Records triage events into `$SUPER_HOME/state/inbox` via `lib.channel_inbox`
  and auto-appends to an exact matching Thread when present, tagging the prompt
  header with `ev=<id>` and `已自动归入 <tid> (<mid>)`.
- Uses `lib.super_config.build_herdr_env()` for herdr socket discovery with zero
  hardcoded personal paths or host names.
"""

from __future__ import annotations

import asyncio
import json
import os
import stat
import subprocess
import tempfile
import time
from pathlib import Path
from typing import Any, Awaitable, Callable, Optional

from lib import channel_inbox, super_config

from .bridge_client import BridgeClient
from .storage import GatewayStorage

SYSTEM_RECEIPT_PREFIXES = (
    "⏳ 飞书助手",
    "⚠️ 飞书助手",
    "❌ 飞书助手",
    "⏳ Personal 飞书助手",
    "⚠️ Personal 飞书助手",
    "❌ Personal 飞书助手",
)


def _is_unix_socket(path: Path) -> bool:
    try:
        return stat.S_ISSOCK(path.stat().st_mode)
    except OSError:
        return False


def _default_team_bin(super_dir: str = "") -> str:
    engine_team = os.path.join(super_config.ENGINE_DIR, "bin", "team")
    if os.path.isfile(engine_team):
        return engine_team
    if super_dir:
        ws_team = os.path.join(super_dir, "bin", "team")
        if os.path.isfile(ws_team):
            return ws_team
    return engine_team


def _build_herdr_env(cfg: dict[str, Any] | None = None, base_env: dict[str, str] | None = None) -> dict[str, str]:
    """Build subprocess env with resolved `HERDR_SOCKET_PATH` via `lib.super_config`."""
    c = cfg or {}
    env = dict(base_env if base_env is not None else os.environ)
    super_dir = str(c.get("super_dir") or "").strip()
    if super_dir:
        env.setdefault("SUPER_HOME", super_dir)

    cfg_sock = str(c.get("herdr_socket_path") or "").strip()
    if cfg_sock and _is_unix_socket(Path(cfg_sock)):
        env["HERDR_SOCKET_PATH"] = cfg_sock
        return env

    ws_cfg = super_config.load_config(super_dir or None)
    cfg_session = str(c.get("herdr_session") or "").strip()
    if cfg_session:
        ws_cfg["herdr_session"] = cfg_session
    return super_config.build_herdr_env(base_env=env, cfg=ws_cfg)


def _latest_team_record(super_dir: str, agent_name: str) -> Optional[dict[str, Any]]:
    if not super_dir:
        return None
    reg = Path(super_config.registry_file(super_dir))
    if not reg.is_file():
        return None
    found = None
    try:
        for line in reg.read_text(encoding="utf-8").splitlines():
            line = line.strip()
            if not line:
                continue
            try:
                rec = json.loads(line)
            except ValueError:
                continue
            if rec.get("name") == agent_name:
                found = rec
    except OSError:
        return None
    return found


def _try_recover_agent_name(herdr_bin: str, agent_name: str, super_dir: str, env: dict[str, str]) -> bool:
    """Recover volatile herdr agent name using `team.jsonl` pane_id/label after restart."""
    rec = _latest_team_record(super_dir, agent_name)
    if not rec:
        return False
    rec_pane = str(rec.get("pane_id") or "").strip()
    rec_label = str(rec.get("label") or "").strip()
    rec_cwd = str(rec.get("cwd") or "").strip()
    try:
        p = subprocess.run([herdr_bin, "agent", "list"], capture_output=True, text=True, timeout=8, env=env)
        if p.returncode != 0:
            return False
        agents = ((json.loads((p.stdout or "").strip() or "{}").get("result") or {}).get("agents")) or []
    except Exception:
        return False

    target_pane = ""
    for a in agents:
        if a.get("name") == agent_name:
            return True
    if rec_pane:
        for a in agents:
            if a.get("pane_id") == rec_pane and (not rec_cwd or a.get("cwd") == rec_cwd) and not a.get("name"):
                target_pane = rec_pane
                break
    if not target_pane and rec_label:
        try:
            pp = subprocess.run([herdr_bin, "pane", "list"], capture_output=True, text=True, timeout=8, env=env)
            if pp.returncode == 0:
                panes = ((json.loads((pp.stdout or "").strip() or "{}").get("result") or {}).get("panes")) or []
                live_unnamed = {a.get("pane_id") for a in agents if not a.get("name")}
                for pane in panes:
                    pid = pane.get("pane_id") or ""
                    if pid in live_unnamed and pane.get("label") == rec_label:
                        target_pane = pid
                        break
        except Exception:
            pass
    if not target_pane:
        return False
    try:
        rn = subprocess.run(
            [herdr_bin, "agent", "rename", target_pane, agent_name],
            capture_output=True,
            text=True,
            timeout=8,
            env=env,
        )
        return rn.returncode == 0
    except Exception:
        return False


def _query_herdr_status(
    herdr_bin: str,
    agent_name: str,
    *,
    super_dir: str = "",
    env: dict[str, str] | None = None,
) -> str:
    run_env = env if env is not None else _build_herdr_env({"super_dir": super_dir})

    def _get() -> tuple[int, str]:
        p = subprocess.run([herdr_bin, "agent", "get", agent_name], capture_output=True, text=True, timeout=8, env=run_env)
        if p.returncode != 0:
            return p.returncode, ""
        data = json.loads((p.stdout or "").strip() or "{}")
        st = (data.get("result") or {}).get("agent", {}).get("agent_status") or ""
        return 0, st

    try:
        rc, st = _get()
        if rc != 0 and super_dir and _try_recover_agent_name(herdr_bin, agent_name, super_dir, run_env):
            rc, st = _get()
        if rc != 0:
            return "offline"
        return st if st in ("idle", "done", "working", "blocked") else "offline"
    except Exception:
        return "offline"


def _invoke_team_ask(
    team_bin: str,
    agent_name: str,
    prompt: str,
    timeout_sec: int,
    cwd: str | None = None,
    env: dict[str, str] | None = None,
    *,
    no_read: bool = False,
) -> tuple[bool, str]:
    timeout_ms = max(10000, int(timeout_sec) * 1000)
    run_env = env if env is not None else _build_herdr_env()
    tmp_path = ""
    try:
        fd, tmp_path = tempfile.mkstemp(prefix=f"herdr-super-lark-{agent_name}-", suffix=".txt")
        os.fchmod(fd, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write(prompt)
        cmd = [team_bin, "ask", agent_name, f"@{tmp_path}", "--timeout", str(timeout_ms)]
        if no_read:
            cmd.append("--no-read")
        proc = subprocess.run(
            cmd,
            capture_output=True,
            text=True,
            timeout=int(timeout_sec) + 30,
            cwd=cwd or None,
            env=run_env,
        )
    except subprocess.TimeoutExpired:
        return False, f"{agent_name} 响应超过 {timeout_sec}s，请在终端用 team peek {agent_name} 查看进展。"
    except Exception as exc:
        return False, f"调用 team ask {agent_name} 失败：{exc}"
    finally:
        if tmp_path:
            try:
                os.unlink(tmp_path)
            except OSError:
                pass

    out = (proc.stdout or "").strip()
    err = (proc.stderr or "").strip()
    if proc.returncode == 0:
        if no_read:
            return True, out or f"（已投递给 {agent_name}）"
        return True, out or f"（{agent_name} 已处理，但未输出正文）"
    if proc.returncode == 2:
        return False, (
            f"{agent_name} 停在审批/提问框上，请先用 team peek {agent_name} 处理。"
            + (f"\n{out[:300]}" if out else "")
        )
    return False, err or out or f"team ask {agent_name} 返回非零退出码({proc.returncode})"


class SuperDeliveryBridge:
    """Serial FIFO delivery bridge to the resident Super agent."""

    def __init__(
        self,
        cfg: dict[str, Any],
        storage: GatewayStorage,
        gateway: BridgeClient,
        *,
        on_triage_result: Callable[[dict[str, Any], str], Awaitable[None]] | None = None,
        on_ai_result: Callable[[dict[str, Any], str], Awaitable[None]] | None = None,
        on_self_chat_result: Callable[[dict[str, Any], str], Awaitable[None]] | None = None,
        pre_dispatch_triage_check: Callable[[dict[str, Any]], Awaitable[Optional[str]]] | None = None,
        status_fn: Callable[[], str] | None = None,
        ask_fn: Callable[[str, int], tuple[bool, str]] | None = None,
        log_fn: Callable[[str], None] | None = None,
    ):
        self.cfg = cfg
        self.storage = storage
        self.gateway = gateway
        self.on_triage_result = on_triage_result
        self.on_ai_result = on_ai_result
        self.on_self_chat_result = on_self_chat_result
        self.pre_dispatch_triage_check = pre_dispatch_triage_check
        self._status_fn = status_fn
        self._ask_fn = ask_fn
        self._log = log_fn or (lambda msg: None)
        self._queue: asyncio.Queue[int] = asyncio.Queue()
        self._worker_task: Optional[asyncio.Task[Any]] = None
        self._busy = False

    @property
    def agent_name(self) -> str:
        if self.cfg.get("_agent_name_explicit") is False:
            super_dir = str(self.cfg.get("super_dir") or "").strip()
            if super_dir and os.path.isfile(os.path.join(super_dir, "super.json")):
                return super_config.default_super_name(super_config.load_config(super_dir))
        raw = self.cfg.get("agent_name") or self.cfg.get("lark_super_agent_name") or "super"
        return str(raw).strip() or "super"

    def _resolve_thread_agent(self, tid: str) -> str:
        if not tid or self.cfg.get("_agent_name_explicit") is True:
            return self.agent_name
        super_dir = str(self.cfg.get("super_dir") or "").strip()
        threads_path = (
            str(self.cfg.get("threads_file") or "").strip()
            or os.environ.get("SUPER_THREADS_FILE")
            or (super_config.threads_file(super_dir) if super_dir else "")
        )
        ws_cfg = super_config.load_config(super_dir) if super_dir else super_config.load_config()
        th = None
        if threads_path and os.path.isfile(threads_path):
            try:
                from lib import thread_store
                with thread_store.store_lock(threads_path, exclusive=False):
                    th = thread_store.find_thread(thread_store.read_store_unlocked(threads_path), tid)
            except Exception:
                th = None
        return super_config.resolve_thread_super(th, thread_id=tid, cfg=ws_cfg)

    def get_status(self, agent_name: str | None = None) -> str:
        if self._status_fn is not None:
            return self._status_fn()
        env = _build_herdr_env(self.cfg)
        return _query_herdr_status(
            str(self.cfg.get("herdr_bin") or "herdr"),
            agent_name or self.agent_name,
            super_dir=str(self.cfg.get("super_dir") or ""),
            env=env,
        )

    def _ask_sync(
        self,
        prompt: str,
        timeout_sec: int,
        *,
        no_read: bool = False,
        agent_name: str | None = None,
    ) -> tuple[bool, str]:
        if self._ask_fn is not None:
            return self._ask_fn(prompt, timeout_sec)
        env = _build_herdr_env(self.cfg)
        super_dir = str(self.cfg.get("super_dir") or "")
        team_bin = str(self.cfg.get("team_bin") or "").strip() or _default_team_bin(super_dir)
        return _invoke_team_ask(
            team_bin,
            agent_name or self.agent_name,
            prompt,
            timeout_sec,
            cwd=super_dir or None,
            env=env,
            no_read=no_read,
        )

    async def start(self) -> None:
        if self._worker_task and not self._worker_task.done():
            return
        for row in self.storage.lark_req_pending():
            await self._queue.put(int(row["id"]))
        self._worker_task = asyncio.create_task(self._worker_loop())

    async def stop(self) -> None:
        if self._worker_task and not self._worker_task.done():
            self._worker_task.cancel()
            await asyncio.gather(self._worker_task, return_exceptions=True)
        self._worker_task = None

    async def wait_idle(self, timeout: float = 10.0) -> bool:
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if (not self._busy) and self._queue.empty():
                return True
            await asyncio.sleep(0.02)
        return False

    async def submit_triage(self, ev: dict[str, Any], prompt: str) -> dict[str, Any]:
        """Queue incoming message for silent delivery to resident Super (never replies to source chat)."""
        req_id = self.storage.lark_req_add(
            "triage",
            str(ev.get("chat_id") or ""),
            str(ev.get("anchor") or ""),
            str(ev.get("msg_id") or ""),
            prompt,
            ev,
        )
        await self.start()
        await self._queue.put(req_id)
        return {"status": "queued", "req_id": req_id}

    async def _send_notice(self, chat_id: str, text: str, root_id: str | None = None) -> None:
        res = await self.gateway.send_message(chat_id=chat_id, text=text, root_id=root_id, mark_agent_sent=True)
        if isinstance(res, dict) and res.get("msg_id"):
            self.storage.mark_seen(str(res.get("chat_id") or chat_id), str(res["msg_id"]))

    async def _submit_owner_request(self, kind: str, ev: dict[str, Any], prompt: str) -> dict[str, Any]:
        chat_id = str(ev.get("chat_id") or "")
        anchor = (ev.get("anchor") or "") or None
        status = await asyncio.to_thread(self.get_status)
        if status == "offline":
            await self._send_notice(
                chat_id,
                f"⚠️ 飞书助手 {self.agent_name} 当前未运行，请先执行 team up。",
                root_id=anchor,
            )
            return {"status": "offline"}
        if status == "blocked":
            await self._send_notice(
                chat_id,
                f"⚠️ 飞书助手 {self.agent_name} 停在审批/提问框上，请先用 team peek {self.agent_name} 处理；本次请求未打断。",
                root_id=anchor,
            )
            return {"status": "blocked"}

        req_id = self.storage.lark_req_add(
            kind,
            chat_id,
            anchor or "",
            str(ev.get("msg_id") or ""),
            prompt,
            ev,
        )
        will_wait = (status == "working") or self._busy or (not self._queue.empty())
        if will_wait:
            await self._send_notice(
                chat_id,
                f"⏳ 飞书助手 {self.agent_name} 正在处理中，已为你安全排队（#{req_id}），空闲后自动回复，绝不打断当前任务。",
                root_id=anchor,
            )
        await self.start()
        await self._queue.put(req_id)
        return {"status": "queued", "req_id": req_id, "waited": will_wait}

    async def submit_self_chat(self, ev: dict[str, Any], prompt: str) -> dict[str, Any]:
        return await self._submit_owner_request("self_chat", ev, prompt)

    async def submit_owner_ai(self, ev: dict[str, Any], prompt: str) -> dict[str, Any]:
        return await self._submit_owner_request("owner_ai", ev, prompt)

    async def _worker_loop(self) -> None:
        poll_sec = float(self.cfg.get("wait_poll") or self.cfg.get("lark_super_wait_poll") or 2.0)
        max_wait = float(self.cfg.get("max_wait") or self.cfg.get("lark_super_max_wait") or 600.0)
        ask_timeout = int(self.cfg.get("ask_timeout") or self.cfg.get("lark_super_ask_timeout") or 300)

        while True:
            req_id = await self._queue.get()
            self._busy = True
            try:
                req = self.storage.lark_req_get(req_id)
                if not req or req["status"] in ("done", "failed"):
                    continue
                kind = req["kind"]
                chat_id = req["chat_id"]
                anchor = req["anchor"] or None
                try:
                    ev = json.loads(req.get("event_json") or "{}")
                except ValueError:
                    ev = {"chat_id": chat_id, "anchor": anchor or "", "msg_id": req["msg_id"]}

                waited_start = time.monotonic()
                ready = False
                fail_reason = ""
                skip_reason: Optional[str] = None
                while True:
                    st = await asyncio.to_thread(self.get_status)
                    if st in ("idle", "done") and kind == "triage" and self.pre_dispatch_triage_check:
                        try:
                            skip_reason = await self.pre_dispatch_triage_check(ev)
                        except Exception as exc:
                            self._log(f"排队前已读/已回复/已表情复核异常(fail-open): {exc}")
                            skip_reason = None
                        if skip_reason:
                            break
                        # Re-check agent status after remote check to avoid interrupting newly started work.
                        st = await asyncio.to_thread(self.get_status)
                    if st in ("idle", "done"):
                        ready = True
                        break
                    if st == "blocked":
                        fail_reason = (
                            f"⚠️ 飞书助手 {self.agent_name} 停在审批/提问框上，请先用 team peek {self.agent_name} 处理。"
                        )
                        break
                    if st == "offline":
                        fail_reason = f"⚠️ 飞书助手 {self.agent_name} 已离线，请先执行 team up。"
                        break
                    if time.monotonic() - waited_start >= max_wait:
                        fail_reason = (
                            f"⚠️ 飞书助手排队任务 #{req_id} 等待超时（>{int(max_wait)}s），仍在忙碌中，未打断原任务。"
                        )
                        break
                    await asyncio.sleep(poll_sec)

                if skip_reason:
                    self.storage.lark_req_update(req_id, "done", response=f"[skipped: {skip_reason}]")
                    where = ev.get("chat_name") or chat_id
                    self._log(f"跳过排队投递（{skip_reason}）#{req_id} [{where}]")
                    continue

                if not ready:
                    self.storage.lark_req_update(req_id, "failed", error=fail_reason)
                    if kind in ("owner_ai", "self_chat"):
                        await self._send_notice(chat_id, fail_reason, root_id=anchor)
                    else:
                        self._log(f"静默分拣 #{req_id} 跳过: {fail_reason}")
                    continue

                self.storage.lark_req_update(req_id, "running")
                prompt_to_send = req["prompt"]
                target_agent = self.agent_name
                if kind == "triage":
                    prompt_to_send, matched_tid = self._capture_and_tag_triage(ev, prompt_to_send)
                    if matched_tid:
                        target_agent = self._resolve_thread_agent(matched_tid)
                ev["_delivered_agent"] = target_agent
                ok, reply_text = await asyncio.to_thread(
                    self._ask_sync,
                    prompt_to_send,
                    ask_timeout,
                    no_read=(kind == "triage"),
                    agent_name=target_agent,
                )
                if not ok:
                    self.storage.lark_req_update(req_id, "failed", error=reply_text)
                    if kind in ("owner_ai", "self_chat"):
                        await self._send_notice(
                            chat_id,
                            f"❌ 飞书助手 {target_agent} 执行 #{req_id} 未完成：{reply_text}",
                            root_id=anchor,
                        )
                    else:
                        self._log(f"静默分拣 #{req_id} 失败: {reply_text}")
                    continue

                self.storage.lark_req_update(req_id, "done", response=reply_text)
                if kind == "triage" and self.on_triage_result:
                    await self.on_triage_result(ev, reply_text)
                elif kind == "owner_ai" and self.on_ai_result:
                    await self.on_ai_result(ev, reply_text)
                elif kind == "self_chat" and self.on_self_chat_result:
                    await self.on_self_chat_result(ev, reply_text)
            except asyncio.CancelledError:
                raise
            except Exception as exc:
                self._log(f"SuperDeliveryBridge 处理 #{req_id} 异常: {exc}")
            finally:
                self._busy = False

    def _capture_and_tag_triage(self, ev: dict[str, Any], prompt: str) -> tuple[str, str]:
        payload = ev.get("inbox_payload")
        if not isinstance(payload, dict):
            return prompt, ""

        super_home = str(self.cfg.get("super_dir") or "").strip() or None
        threads_file = str(self.cfg.get("threads_file") or "").strip() or os.environ.get("SUPER_THREADS_FILE") or None
        try:
            rec = channel_inbox.record_inbox_event(
                payload,
                threads_file=threads_file,
                super_home=super_home,
            )
            ev_id = str(rec.get("id") or rec.get("event_id") or "").strip()
            auto_hit = channel_inbox.auto_append_to_matching_thread(
                rec,
                threads_file=threads_file,
                super_home=super_home,
            )
        except Exception as exc:
            self._log(f"收件箱记录/自动归档失败: {exc}")
            return prompt, ""

        matched_tid = ""
        suffix = f" | ev={ev_id}" if ev_id else ""
        if auto_hit:
            tid, msg_id, _added = auto_hit
            matched_tid = str(tid or "").strip()
            suffix += f" | 已自动归入 {tid} ({msg_id})" if msg_id else f" | 已自动归入 {tid}"
        if not suffix:
            return prompt, matched_tid
        head, sep, rest = prompt.partition("\n")
        return f"{head}{suffix}{sep}{rest}", matched_tid


# Compatibility alias
LarkSuperBridge = SuperDeliveryBridge

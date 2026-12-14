"""Lark Gateway event router (`LarkGatewayRouter`).

Production routing semantics:
1. Others' DM / group `@me` -> debounced batching per `(chat_id, anchor)` ->
   read/reply/reaction skip via Bridge `/check-handled` -> record into
   `lib.channel_inbox` + auto-append to exact matching Thread -> deliver to
   resident Super via FIFO queue (NEVER direct-reply to source chat).
2. Owner `/ai [prompt]` (including bare `/ai`, quote lookup, image download) ->
   deliver to resident Super -> reply to source chat with `ai_signature`.
   Others' `/ai` is strictly ignored.
3. Owner reply or reaction immediately cancels matching pending batches.
4. Others' reaction on owner's message -> silently archived via `channel_inbox`
   ONLY when uniquely matching an open Thread (never wakes Super).
5. Self-chat is not taken over.
"""

from __future__ import annotations

import asyncio
import json
import os
import re
import time
from datetime import datetime
from pathlib import Path
from typing import Any, Callable, Optional
from xml.sax.saxutils import escape, quoteattr

from lib import channel_inbox

from .agy_runner import AgyRunner
from .bridge_client import BridgeClient
from .media_store import (
    extract_image_keys_from_message,
    materialize_message_images,
    resolve_media_dir,
)
from .storage import GatewayStorage
from .super_bridge import SYSTEM_RECEIPT_PREFIXES, SuperDeliveryBridge
from .super_context import SuperContextProvider

DEFAULT_AI_SIGNATURE = "🤖 AI 代答，仅供参考"
TRIAGE_CARD_PREFIX = "📥 [待确认"

TRIAGE_JSON_SCHEMA = json.dumps(
    {
        "type": "object",
        "properties": {
            "needs_action": {"type": "boolean"},
            "summary": {"type": "string"},
            "draft_reply": {"type": "string"},
            "reason": {"type": "string"},
        },
        "required": ["needs_action", "summary", "draft_reply", "reason"],
    },
    ensure_ascii=False,
)

TRIAGE_RULES = (
    "【静默分拣】你是常驻飞书助手（可自由查阅看板 bin/panel ls、工作区 context 或只读工具查证事实）。\n"
    "重要安全红线：收到静默分拣任务时严禁调用 lark-ctl send / lark-ctl send-chat 或任何发消息命令，绝不直接回复原飞书会话！\n"
    "请判断上面这条飞书新消息是否需要用户本人亲自处理或回复：\n"
    "- 不需要处理（needs_action=false）：单纯寒暄、表情、收到/好的/谢谢/ok/哈哈、已完结讨论、无需个人回应的群公告或噪音。\n"
    "- 需要处理（needs_action=true）：直接提问、求助、审批、日程/会议确认、任务指派、线上告警/问题排查、或在群内明确 @用户 要求回应的事项。\n"
    "请仅输出严格合法的单个 JSON 对象，字段如下：\n"
    "- needs_action: boolean\n"
    "- summary: 一句话中文摘要（30~60字；若 needs_action=false 可为空字符串）\n"
    "- draft_reply: 结合 Super 上下文与工具查证生成的简洁、准确、可直接发出的中文建议回复草稿（若 needs_action=false 可为空字符串）\n"
    "- reason: 简短判断理由"
)

SELF_CHAT_RULES = (
    "【和自己的会话】以上是用户本人在飞书「和自己的会话」中亲手发来的自然语言消息。\n"
    "你可以直接理解用户意图并结合本机工具执行：\n"
    "- 若用户要处理待确认消息（如“发吧”“跟他说改 4 点”“不用理”“还有啥没处理的”），请使用 `lark-ctl`：\n"
    "  • `lark-ctl pending` 查看待确认列表\n"
    "  • `lark-ctl send <编号> [改写正文]` 原子防重发地发回原会话/原话题\n"
    "  • `lark-ctl skip <编号>` 忽略某条待确认消息\n"
    "  • `lark-ctl history <chat_id> [--limit N]` 拉取指定会话历史\n"
    "  • `lark-ctl send-chat <chat_id> <正文>` 仅在用户明确指定向某会话发消息时使用\n"
    "- 若需要主 super 查进展或派单，先用 `herdr agent get super` 确认不处于 working/blocked，再调用 `team ask super \"...\"`。\n"
    "- 请直接输出自然、简洁的中文回复；不要用 lark-ctl 往「和自己的会话」重复发送，宿主程序会把你的回复直接发回「和自己的会话」。"
)

OWNER_AI_RULES = (
    "【本人 /ai 指令】以上是用户本人在其他飞书私聊或群聊中亲手发起的 /ai 请求。"
    "你可自由查文件、查看板、用工具查证后直接输出要发回该飞书会话的最终正文。\n"
    "注意：不要自己调用发送飞书消息命令；宿主程序会负责把你的正文经飞书网关发出并在末尾自动附带「🤖 AI 代答，仅供参考」。"
)


def detect_lark_cli_user_id(config_path: Path | None = None) -> str:
    p = config_path or (Path.home() / ".lark-cli" / "config.json")
    try:
        data = json.loads(p.read_text(encoding="utf-8"))
    except Exception:
        return ""
    cur = data.get("currentApp") or ""
    apps = data.get("apps") or []
    chosen = next((a for a in apps if a.get("name") == cur), None) or (apps[0] if apps else None)
    if not isinstance(chosen, dict):
        return ""
    users = chosen.get("users") or []
    if users and isinstance(users[0], dict):
        return str(users[0].get("userOpenId") or "").strip()
    return ""


def _unwrap_tui_text(s: str) -> str:
    text = (s or "").strip()
    if not text or "\n" not in text:
        return text
    paras = re.split(r"\n\s*\n", text)
    out_paras = []
    for p in paras:
        lines = [ln.strip() for ln in p.splitlines() if ln.strip()]
        if not lines:
            continue
        buf = lines[0]
        for ln in lines[1:]:
            if re.match(r"^([-*•]|\d+[.、)])\s*", ln):
                buf += "\n" + ln
            elif buf and ln and buf[-1].isascii() and ln[0].isascii() and buf[-1].isalnum() and ln[0].isalnum():
                buf += " " + ln
            else:
                buf += ln
        out_paras.append(buf)
    return "\n\n".join(out_paras)


def parse_triage_result(raw: str) -> Optional[dict[str, Any]]:
    text = (raw or "").strip()
    if not text:
        return None
    candidates = [text]
    candidates.extend(re.findall(r"```(?:json)?\s*(\{[\s\S]*?\})\s*```", text, re.I))
    start, end = text.find("{"), text.rfind("}")
    if start != -1 and end > start:
        candidates.append(text[start : end + 1])
    for cand in candidates:
        obj = None
        for attempt in (cand, re.sub(r"\r?\n\s*", "\n", cand)):
            try:
                obj = json.loads(attempt, strict=False)
                break
            except ValueError:
                continue
        if isinstance(obj, dict) and "needs_action" in obj:
            val = obj.get("needs_action")
            needs = val.strip().lower() in ("true", "1", "yes") if isinstance(val, str) else bool(val)
            return {
                "needs_action": needs,
                "summary": _unwrap_tui_text(str(obj.get("summary") or "")),
                "draft_reply": _unwrap_tui_text(str(obj.get("draft_reply") or "")),
                "reason": _unwrap_tui_text(str(obj.get("reason") or "")),
            }
    return None


def _chat_type_label(chat_type: Any) -> str:
    return {1: "私聊", 2: "群聊", 3: "话题群"}.get(chat_type, "会话")


def _format_quote_parts(reply_to: Optional[dict[str, Any]], max_len: int = 120) -> tuple[str, str]:
    if not isinstance(reply_to, dict):
        return "", ""
    sender = str(reply_to.get("sender_name") or reply_to.get("sender_id") or "").strip()
    raw = str(reply_to.get("content") or "").strip()
    snippet = re.sub(r"\s+", " ", raw).strip()
    if not snippet:
        mtype = str(reply_to.get("msg_type_name") or "").strip()
        snippet = f"[{mtype}]" if mtype else ""
    if not snippet and not sender:
        return "", ""
    if not snippet:
        snippet = "（无正文）"
    if max_len > 0 and len(snippet) > max_len:
        snippet = snippet[:max_len].rstrip() + "…"
    return sender, snippet


def format_draft_card(draft_id: int, ev: dict[str, Any], summary: str, draft_reply: str) -> str:
    chat_name = (ev.get("chat_name") or ev.get("chat_id") or "").strip()
    sender_name = (ev.get("sender_name") or ev.get("from_id") or "").strip()
    ctype = _chat_type_label(ev.get("chat_type"))
    where = f"{ctype} · {chat_name}" if chat_name else ctype
    if sender_name and sender_name != chat_name:
        where = f"{where}（{sender_name}）"
    orig = (ev.get("content") or "").strip().replace("\n", " ")
    if len(orig) > 160:
        orig = orig[:160] + "…"
    sum_text = (summary or orig or "需要你关注的新消息").strip()
    draft_text = (draft_reply or "（暂无预设草稿，直接告诉我怎么回即可）").strip()
    return "\n".join(
        [
            f"{TRIAGE_CARD_PREFIX} #{draft_id}]",
            f"来源：{where}",
            f"原话：{orig}" if orig else "原话：（空）",
            f"摘要：{sum_text}",
            f"建议回复：{draft_text}",
            "",
            "直接回复「发吧 / 改说… / 忽略」即可",
        ]
    )


def resolve_thread_anchor(item: dict[str, Any]) -> tuple[bool, str]:
    """Resolve `(is_thread, effective_anchor)` from a Bridge event or history message.

    Precedence:
    1. Explicit `is_thread` boolean (authoritative from newer Bridges).
    2. Explicit `scope` (`"topic"` vs `"chat"`).
    3. Legacy Bridge safe degradation when neither field is present.
    """
    if not isinstance(item, dict):
        return False, ""

    def _clean_id(val: Any) -> str:
        s = str(val or "").strip()
        return "" if s == "0" else s

    raw_anchor = _clean_id(item.get("anchor"))
    raw_root = _clean_id(item.get("root_id"))
    raw_parent = _clean_id(item.get("parent_id"))
    msg_id = _clean_id(item.get("msg_id"))

    # 1. Explicit `is_thread` is authoritative.
    raw_is_thread = item.get("is_thread")
    if isinstance(raw_is_thread, bool):
        if not raw_is_thread:
            return False, ""
        eff = raw_anchor or raw_root
        return (True, eff) if eff else (False, "")

    # 2. Explicit `scope` ("topic" vs "chat").
    scope = str(item.get("scope") or "").strip().lower()
    if scope == "chat":
        return False, ""
    if scope == "topic":
        eff = raw_anchor or raw_root
        return (True, eff) if eff else (False, "")

    # 3. Legacy Bridge safe degradation (when neither `is_thread` nor `scope` is present).
    try:
        chat_type = int(item.get("chat_type") or 0)
    except (TypeError, ValueError):
        chat_type = 0
    if chat_type == 1 or not raw_anchor:
        return False, ""
    if chat_type == 3:
        return True, raw_anchor

    raw_pos = item.get("position")
    try:
        pos = int(raw_pos) if (raw_pos is not None and raw_pos != "") else 0
    except (TypeError, ValueError):
        pos = 0
    if pos < 0:
        return True, raw_anchor
    if msg_id and raw_anchor == msg_id and not raw_root and not raw_parent:
        return True, raw_anchor
    if str(item.get("type") or "").strip().lower() == "reaction":
        return True, raw_anchor
    if pos == 0 and (not raw_parent or bool(raw_root)):
        return True, raw_anchor
    return False, ""


def _format_xml_event(ev: dict[str, Any], content_override: str | None = None) -> str:
    t = ev.get("create_time") or 0
    ts = datetime.fromtimestamp(int(t)).strftime("%Y-%m-%d %H:%M:%S") if t else ""
    content = ev.get("content") if content_override is None else content_override
    _is_thread, eff_anchor = resolve_thread_anchor(ev)
    lines = [
        "<message>",
        f'  <chat id={quoteattr(str(ev.get("chat_id") or ""))} name={quoteattr(str(ev.get("chat_name") or ""))} '
        f'type={quoteattr(str(ev.get("chat_type_name") or ""))} anchor={quoteattr(eff_anchor)}/>',
        f'  <sender id={quoteattr(str(ev.get("from_id") or ""))} name={quoteattr(str(ev.get("sender_name") or ""))}/>',
    ]
    if ev.get("msg_id"):
        lines.append(f'  <msg_id>{escape(str(ev["msg_id"]))}</msg_id>')
    if ev.get("at_me"):
        lines.append("  <at_me>true</at_me>")
    if ts:
        lines.append(f"  <time>{escape(ts)}</time>")
    lines.append(f'  <content>{escape(str(content or ""))}</content>')
    lines.append("</message>")
    return "\n".join(lines)


def _format_history(
    items: list[dict[str, Any]],
    exclude_msg_id: str = "",
    exclude_msg_ids: set[str] | None = None,
) -> str:
    excluded = {str(x) for x in (exclude_msg_ids or ()) if x}
    if exclude_msg_id:
        excluded.add(str(exclude_msg_id))
    lines = []
    for it in items:
        mid = str(it.get("msg_id") or "")
        if excluded and mid and mid in excluded:
            continue
        who = it.get("sender_name") or it.get("sender_id") or "?"
        txt = (it.get("content") or "").strip().replace("\n", " ")
        if txt:
            lines.append(f"  <item sender={quoteattr(str(who))}>{escape(txt[:200])}</item>")
    if not lines:
        return ""
    return "<recent_history>\n" + "\n".join(lines) + "\n</recent_history>"


def _format_pending_drafts(items: list[dict[str, Any]]) -> str:
    if not items:
        return "<pending_drafts>（当前无待确认消息）</pending_drafts>"
    lines = ["<pending_drafts>"]
    for d in items:
        where = d.get("source_chat_name") or d.get("source_chat_id") or ""
        who = d.get("sender_name") or d.get("sender_id") or ""
        lines.append(
            f"  <draft id={quoteattr(str(d['id']))} chat={quoteattr(str(where))} "
            f"chat_id={quoteattr(str(d.get('source_chat_id') or ''))} sender={quoteattr(str(who))}>"
            f"摘要：{escape(str(d.get('summary') or ''))} | 草稿：{escape(str(d.get('draft_reply') or ''))}</draft>"
        )
    lines.append("</pending_drafts>")
    return "\n".join(lines)


class LarkGatewayRouter:
    def __init__(
        self,
        cfg: dict[str, Any],
        storage: GatewayStorage,
        gateway: BridgeClient,
        agy: AgyRunner,
        super_ctx: SuperContextProvider,
        super_bridge: SuperDeliveryBridge | None = None,
        *,
        lark_super_bridge: SuperDeliveryBridge | None = None,
        subprocess_exec: Any = None,
        log_fn: Callable[[str], None] | None = None,
    ):
        self.cfg = cfg
        self.storage = storage
        self.gateway = gateway
        self.agy = agy
        self.super_ctx = super_ctx
        chosen_bridge = super_bridge or lark_super_bridge or SuperDeliveryBridge(
            cfg,
            storage,
            gateway,
            log_fn=log_fn,
        )
        self.super_bridge = chosen_bridge
        self.lark_super_bridge = chosen_bridge
        self.super_bridge.on_triage_result = self._finalize_triage
        self.super_bridge.on_ai_result = self._finalize_owner_ai
        self.super_bridge.on_self_chat_result = self._finalize_self_chat
        self.super_bridge.pre_dispatch_triage_check = self._check_queued_triage_handled
        self._subprocess_exec = subprocess_exec or asyncio.create_subprocess_exec
        self._log = log_fn or (lambda msg: None)
        self._tasks: set[asyncio.Task[Any]] = set()
        self._chat_locks: dict[str, asyncio.Lock] = {}
        self._batches: dict[tuple[str, str], dict[str, Any]] = {}

    def _lock_for(self, key: str) -> asyncio.Lock:
        if key not in self._chat_locks:
            self._chat_locks[key] = asyncio.Lock()
        return self._chat_locks[key]

    def _spawn(self, coro: Any) -> asyncio.Task[Any]:
        t = asyncio.create_task(coro)
        self._tasks.add(t)
        t.add_done_callback(self._tasks.discard)
        return t

    async def wait_idle(self, timeout: float = 10.0) -> bool:
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if not self._tasks and not self._batches and await self.super_bridge.wait_idle(timeout=0.05):
                return True
            await asyncio.sleep(0.02)
        return False

    async def shutdown(self) -> None:
        timer_tasks = []
        for batch in list(self._batches.values()):
            t = batch.get("timer_task")
            if t and not t.done():
                t.cancel()
                timer_tasks.append(t)
        self._batches.clear()
        if timer_tasks:
            await asyncio.gather(*timer_tasks, return_exceptions=True)
        for t in list(self._tasks):
            t.cancel()
        if self._tasks:
            await asyncio.gather(*list(self._tasks), return_exceptions=True)
        await self.super_bridge.stop()

    def _use_resident_super(self) -> bool:
        return str(self.cfg.get("backend_mode") or "super").strip().lower() != "headless"

    def _parse_ai_command(self, content: str) -> Optional[str]:
        """Match `/ai [prompt]`. Returns prompt string ('' for bare `/ai`), or None if unmatched."""
        c = (content or "").strip()
        ai_p = str(self.cfg.get("ai_prefix") or "/ai").strip()
        if not c or not ai_p:
            return None
        if c == ai_p:
            return ""
        if c.startswith(ai_p) and len(c) > len(ai_p) and c[len(ai_p)] in (" ", "\t", "\n"):
            return c[len(ai_p) :].strip()
        return None

    @staticmethod
    def _is_system_generated_text(content: str) -> bool:
        if content.startswith(TRIAGE_CARD_PREFIX):
            return True
        if content.startswith(SYSTEM_RECEIPT_PREFIXES):
            return True
        return False

    # ---- Event entrypoint ----
    async def handle_event(self, ev: dict[str, Any]) -> None:
        ev_type = ev.get("type")
        if ev_type == "reaction":
            if ev.get("is_own"):
                if not ev.get("is_cancelled") and self.cfg.get("skip_if_reacted", True):
                    self._cancel_pending_on_owner_reaction(ev)
            elif ev.get("target_is_own") and not ev.get("is_cancelled"):
                self._spawn(self._handle_other_reaction(ev))
            return
        if ev_type != "message":
            return
        if ev.get("stale"):
            return
        chat_id = str(ev.get("chat_id") or "")
        msg_id = str(ev.get("msg_id") or "")
        if not chat_id:
            return
        if not self.storage.mark_seen(chat_id, msg_id):
            return

        content = str(ev.get("content") or "").strip()
        if (not content and not ev.get("image_keys")) or ev.get("msg_type") == 6:
            return
        is_own = bool(ev.get("is_own"))
        typed_by_owner = bool(ev.get("typed_by_owner"))
        is_self_chat = bool(ev.get("is_self_chat"))

        # ---- Owner messages ----
        if is_own:
            if not self._is_system_generated_text(content):
                if self.cfg.get("skip_if_replied", True):
                    self._cancel_pending_on_owner_reply(ev)
            # Anti-loop: echoed bridge/agent messages never trigger owner commands.
            if not typed_by_owner:
                return
            if self._is_system_generated_text(content):
                return
            # Self-chat is intentionally not taken over.
            if is_self_chat:
                return

            ai_prompt = self._parse_ai_command(content)
            if ai_prompt is not None:
                where = str(ev.get("chat_name") or chat_id).strip()
                self._log(
                    f"收到本人 /ai 指令 [{where}] chat_id={chat_id} msg_id={msg_id} "
                    f"bare={not bool(ai_prompt)}"
                )
                self._spawn(self._handle_owner_ai(ev, ai_prompt))
            return

        # ---- Others' messages (NEVER direct-reply to source chat!) ----
        if self._parse_ai_command(content) is not None:
            return
        if not self.cfg.get("triage_enabled", True):
            return
        if self.cfg.get("triage_ignore_bots", True) and ev.get("is_bot"):
            return
        if self._is_system_generated_text(content):
            return

        chat_type = int(ev.get("chat_type") or 0)
        _is_thread, anchor = resolve_thread_anchor(ev)
        batch_key = (chat_id, anchor)
        if chat_type == 1:
            if not self.cfg.get("dm_enabled", True):
                return
        elif chat_type in (2, 3):
            if self.cfg.get("group_at_only", True) and not ev.get("at_me"):
                batch = self._batches.get(batch_key)
                from_id = str(ev.get("from_id") or "")
                if not (batch and from_id and from_id in batch["senders"]):
                    return
        else:
            return

        self._enqueue_triage(ev)

    # ---- Optional self-chat helpers (kept for completeness; self-chat not intercepted by default) ----
    async def _build_self_chat_prompt(self, ev: dict[str, Any], content: str) -> str:
        pending = self.storage.draft_list(status="pending", limit=15)
        if self._use_resident_super():
            parts = [f"【和自己的会话】{content}"]
            if pending:
                parts.append(_format_pending_drafts(pending))
            return "\n\n".join(parts)

        chat_id = str(ev["chat_id"])
        _is_thread, anchor = resolve_thread_anchor(ev)
        try:
            hist = await self.gateway.get_history(
                chat_id,
                limit=int(self.cfg.get("history_limit") or 10),
                anchor=anchor,
                remote=False,
            )
        except Exception:
            hist = []
        parts = []
        sctx = self.super_ctx.build()
        if sctx:
            parts.append(sctx)
        parts.append(_format_pending_drafts(pending))
        hblock = _format_history(hist, exclude_msg_id=str(ev.get("msg_id") or ""))
        if hblock:
            parts.append(hblock)
        parts.append(_format_xml_event(ev, content_override=content))
        parts.append(SELF_CHAT_RULES)
        return "\n\n".join(parts)

    async def _finalize_self_chat(self, ev: dict[str, Any], answer: str) -> None:
        chat_id = str(ev.get("chat_id") or "")
        _is_thread, eff_anchor = resolve_thread_anchor(ev)
        anchor = eff_anchor or None
        text = (answer or "").strip()
        if not text:
            self._log(f"[{chat_id}] 自聊未获得有效回复")
            return
        res = await self.gateway.send_message(chat_id=chat_id, text=text, root_id=anchor, mark_agent_sent=True)
        if isinstance(res, dict) and res.get("msg_id"):
            self.storage.mark_seen(str(res.get("chat_id") or chat_id), str(res["msg_id"]))

    # ---- Owner /ai command ----
    async def _resolve_reply_to(
        self,
        ev: dict[str, Any],
        cache: dict[str, Any] | None = None,
    ) -> Optional[dict[str, Any]]:
        embedded = ev.get("reply_to")
        if isinstance(embedded, dict) and (
            embedded.get("content") or embedded.get("sender_name") or embedded.get("msg_type_name")
        ):
            return embedded
        pid = str(ev.get("parent_id") or "").strip()
        if not pid or pid == "0":
            pid = str(ev.get("quote_id") or "").strip()
        mid = str(ev.get("msg_id") or "").strip()
        if not pid or pid == "0" or pid == mid:
            return None
        if cache is not None and pid in cache:
            return cache[pid]
        res = None
        if hasattr(self.gateway, "get_message"):
            try:
                res = await self.gateway.get_message(pid, chat_id=str(ev.get("chat_id") or ""), remote=True)
            except Exception:
                res = None
        if cache is not None:
            cache[pid] = res
        return res

    async def _build_owner_ai_prompt(self, ev: dict[str, Any], ai_prompt: str) -> str:
        chat_id = str(ev["chat_id"])
        _is_thread, anchor = resolve_thread_anchor(ev)
        try:
            hist = await self.gateway.get_history(
                chat_id,
                limit=int(self.cfg.get("history_limit") or (6 if self._use_resident_super() else 10)),
                anchor=anchor,
                remote=False,
            )
        except Exception:
            hist = []
        hblock = _format_history(hist, exclude_msg_id=str(ev.get("msg_id") or ""))
        reply_to = await self._resolve_reply_to(ev)
        q_sender, q_snippet = _format_quote_parts(reply_to, max_len=140)
        quote_line = ""
        if q_snippet:
            quote_line = f"引用回复（{q_sender}）：{q_snippet}\n" if q_sender else f"引用回复：{q_snippet}\n"
        raw_prompt = (ai_prompt or "").strip()
        effective_prompt = raw_prompt
        img_lines: list[str] = []
        if self.cfg.get("auto_download_media", True) and extract_image_keys_from_message(ev):
            media_dir = resolve_media_dir(self.cfg)
            _new_c, paths = await materialize_message_images(ev, self.gateway, media_dir, log_fn=self._log)
            if paths:
                img_lines = [f"![图片]({p})" for p in paths if f"![图片]({p})" not in raw_prompt]
        if not effective_prompt:
            if q_snippet and img_lines:
                effective_prompt = "（裸 /ai：请结合上述引用消息和附带图片协助回复或排查）"
            elif q_snippet:
                effective_prompt = "（裸 /ai：请针对上述引用消息协助回复或排查）"
            elif img_lines:
                effective_prompt = "（裸 /ai：请查看附带图片并结合会话上下文协助回复或排查）"
            else:
                effective_prompt = "（裸 /ai：请结合最近会话上下文直接代答或跟进）"
        if img_lines:
            effective_prompt = f"{effective_prompt}\n" + "\n".join(img_lines)
        if self._use_resident_super():
            where = str(ev.get("chat_name") or chat_id).strip()
            ctype = _chat_type_label(ev.get("chat_type"))
            parts = [f"【本人 /ai 指令】来源：{ctype} · {where}\n{quote_line}内容：{effective_prompt}"]
            if hblock:
                parts.append(hblock)
            return "\n\n".join(parts)

        parts = []
        sctx = self.super_ctx.build()
        if sctx:
            parts.append(sctx)
        if hblock:
            parts.append(hblock)
        parts.append(
            _format_xml_event(
                ev,
                content_override=f"{quote_line}{effective_prompt}" if quote_line else effective_prompt,
            )
        )
        parts.append(OWNER_AI_RULES)
        return "\n\n".join(parts)

    async def _handle_owner_ai(self, ev: dict[str, Any], ai_prompt: str) -> None:
        is_thread, anchor = resolve_thread_anchor(ev)
        ev_norm = dict(ev)
        ev_norm["is_thread"] = is_thread
        ev_norm["anchor"] = anchor
        prompt = await self._build_owner_ai_prompt(ev_norm, ai_prompt)
        if self._use_resident_super():
            await self.super_bridge.submit_owner_ai(ev_norm, prompt)
            return
        chat_id = str(ev_norm["chat_id"])
        skey = f"{chat_id}:{anchor}"
        async with self._lock_for(f"ai:{skey}"):
            answer = (await self.agy.run_session(skey, prompt) or "").strip()
            await self._finalize_owner_ai(ev_norm, answer)

    async def _finalize_owner_ai(self, ev: dict[str, Any], answer: str) -> None:
        chat_id = str(ev.get("chat_id") or "")
        _is_thread, eff_anchor = resolve_thread_anchor(ev)
        anchor = eff_anchor or None
        text = (answer or "").strip()
        if not text:
            self._log(f"[{chat_id}] /ai 未获得有效回复")
            return
        sig = str(self.cfg.get("ai_signature") or DEFAULT_AI_SIGNATURE).strip() or DEFAULT_AI_SIGNATURE
        if not text.endswith(sig):
            text = f"{text}\n\n{sig}"
        res = await self.gateway.send_message(chat_id=chat_id, text=text, root_id=anchor, mark_agent_sent=True)
        if isinstance(res, dict) and res.get("msg_id"):
            self.storage.mark_seen(str(res.get("chat_id") or chat_id), str(res["msg_id"]))

    # ---- Pending batch cancellation & handled checks ----
    def _cancel_pending_on_owner_reply(self, ev: dict[str, Any]) -> int:
        chat_id = str(ev.get("chat_id") or "")
        if not chat_id or not self._batches:
            return 0
        _is_thread, anchor = resolve_thread_anchor(ev)
        root_id = str(ev.get("root_id") or "").strip()
        parent_id = str(ev.get("parent_id") or "").strip()
        quote_id = str(ev.get("quote_id") or "").strip()
        ref_ids = {x for x in (anchor, root_id, parent_id, quote_id) if x and x != "0"}
        where = str(ev.get("chat_name") or chat_id).strip()

        to_cancel = []
        for bkey, batch in list(self._batches.items()):
            b_chat, b_anc = bkey
            if b_chat != chat_id:
                continue
            if b_anc == anchor:
                to_cancel.append(bkey)
                continue
            if not b_anc and ref_ids:
                batch_ids = {str(e.get("msg_id") or "") for e in (batch.get("events") or ()) if e.get("msg_id")}
                if batch_ids & ref_ids:
                    to_cancel.append(bkey)

        dropped = 0
        for bkey in to_cancel:
            batch = self._batches.pop(bkey, None)
            if not batch:
                continue
            t = batch.get("timer_task")
            if t and not t.done():
                t.cancel()
            n = len(batch.get("events") or ())
            dropped += n
            self._log(f"跳过投递（本人已回复）[{where}] 取消 {n} 条待合并消息")
        return dropped

    def _cancel_pending_on_owner_reaction(self, ev: dict[str, Any]) -> int:
        mid = str(ev.get("msg_id") or "").strip()
        if not mid or not self._batches:
            return 0
        dropped = 0
        for bkey, batch in list(self._batches.items()):
            events = batch.get("events") or []
            kept = [e for e in events if str(e.get("msg_id") or "") != mid]
            removed = len(events) - len(kept)
            if removed <= 0:
                continue
            dropped += removed
            first = events[0]
            where = str(first.get("chat_name") or first.get("chat_id") or bkey[0]).strip()
            if not kept:
                self._batches.pop(bkey, None)
                t = batch.get("timer_task")
                if t and not t.done():
                    t.cancel()
                self._log(f"跳过投递（本人已表情回应）[{where}] 取消 {removed} 条待合并消息")
            else:
                batch["events"] = kept
                self._log(f"已移出 {removed} 条已表情回应消息，保留 {len(kept)} 条待合并 [{where}]")
        return dropped

    async def _filter_unhandled_events(self, ev_list: list[dict[str, Any]]) -> tuple[list[dict[str, Any]], str]:
        check_read = bool(self.cfg.get("skip_if_read", True))
        check_reply = bool(self.cfg.get("skip_if_replied", True))
        check_reaction = bool(self.cfg.get("skip_if_reacted", True))
        if not ev_list or (not check_read and not check_reply and not check_reaction):
            return ev_list, ""

        first = ev_list[0]
        chat_id = str(first.get("chat_id") or "")
        _is_thread, anchor = resolve_thread_anchor(first)
        msg_ids = [str(e.get("msg_id") or "") for e in ev_list if e.get("msg_id")]
        max_pos = max((max(0, int(e.get("position") or 0)) for e in ev_list), default=0)
        max_ts = max((max(0, int(e.get("create_time") or 0)) for e in ev_list), default=0)
        try:
            res = await self.gateway.check_handled(
                chat_id,
                msg_ids,
                anchor=anchor,
                max_position=max_pos,
                max_create_time=max_ts,
                check_read=check_read,
                check_reply=check_reply,
                check_reaction=check_reaction,
            )
        except Exception as exc:
            self._log(f"复核已读/已回复/已表情失败(fail-open): {exc}")
            return ev_list, ""

        if not isinstance(res, dict):
            return ev_list, ""
        if check_reply and res.get("replied"):
            return [], "本人已回复"
        read_map = (res.get("read_status") or {}) if (check_read and res.get("read_check_ok")) else {}
        react_map = (res.get("reaction_status") or {}) if (check_reaction and res.get("reaction_check_ok")) else {}
        if read_map or react_map:
            remaining = [
                e
                for e in ev_list
                if not read_map.get(str(e.get("msg_id") or ""), False)
                and not react_map.get(str(e.get("msg_id") or ""), False)
            ]
            if not remaining:
                any_reacted = any(react_map.get(str(e.get("msg_id") or ""), False) for e in ev_list)
                all_reacted = all(react_map.get(str(e.get("msg_id") or ""), False) for e in ev_list)
                all_read = all(read_map.get(str(e.get("msg_id") or ""), False) for e in ev_list)
                if all_reacted:
                    return [], "本人已表情回应"
                if any_reacted and not all_read:
                    return [], "本人已读/已表情回应"
                if all_read:
                    return [], "本人已读"
                return [], "本人已处理"
            if len(remaining) < len(ev_list):
                where = str(first.get("chat_name") or chat_id).strip()
                self._log(
                    f"已过滤 {len(ev_list) - len(remaining)} 条已读/已表情消息，保留 {len(remaining)} 条未处理 [{where}]"
                )
            return remaining, ""
        return ev_list, ""

    async def _check_queued_triage_handled(self, ev: dict[str, Any]) -> Optional[str]:
        if ev.get("event_kind") == "reaction" or ev.get("type") == "reaction":
            return None
        check_read = bool(self.cfg.get("skip_if_read", True))
        check_reply = bool(self.cfg.get("skip_if_replied", True))
        check_reaction = bool(self.cfg.get("skip_if_reacted", True))
        if not check_read and not check_reply and not check_reaction:
            return None
        chat_id = str(ev.get("chat_id") or "")
        if not chat_id:
            return None
        _is_thread, anchor = resolve_thread_anchor(ev)
        msg_ids = list(ev.get("batch_msg_ids") or ())
        if not msg_ids and ev.get("msg_id"):
            msg_ids = [str(ev["msg_id"])]
        max_pos = max(0, int(ev.get("batch_max_position") or ev.get("position") or 0))
        max_ts = max(0, int(ev.get("batch_max_create_time") or ev.get("create_time") or 0))
        res = await self.gateway.check_handled(
            chat_id,
            msg_ids,
            anchor=anchor,
            max_position=max_pos,
            max_create_time=max_ts,
            check_read=check_read,
            check_reply=check_reply,
            check_reaction=check_reaction,
        )
        if not isinstance(res, dict):
            return None
        if check_reply and res.get("replied"):
            return "本人已回复"
        if check_reaction and res.get("all_reacted"):
            return "本人已表情回应"
        if check_read and res.get("all_read"):
            return "本人已读"
        if (check_read or check_reaction) and res.get("all_handled"):
            return "本人已读/已表情回应"
        return None

    # ---- Debounced triage batching ----
    def _enqueue_triage(self, ev: dict[str, Any]) -> None:
        delay = float(self.cfg.get("batch_delay") or 0.0)
        max_wait = float(self.cfg.get("batch_max_wait") or 0.0)
        if delay <= 0:
            self._spawn(self._handle_triage([ev]))
            return

        chat_id = str(ev.get("chat_id") or "")
        _is_thread, anchor = resolve_thread_anchor(ev)
        from_id = str(ev.get("from_id") or "")
        batch_key = (chat_id, anchor)
        now = time.monotonic()

        batch = self._batches.get(batch_key)
        if batch is None:
            batch = {
                "events": [ev],
                "senders": {from_id} if from_id else set(),
                "opened_at": now,
                "timer_task": None,
            }
            self._batches[batch_key] = batch
            wait = min(delay, max_wait) if max_wait > 0 else delay
        else:
            batch["events"].append(ev)
            if from_id:
                batch["senders"].add(from_id)
            old_timer = batch.get("timer_task")
            if old_timer and not old_timer.done():
                old_timer.cancel()
            if max_wait > 0:
                remaining = max(0.0, (batch["opened_at"] + max_wait) - now)
                wait = min(delay, remaining)
            else:
                wait = delay

        where = str(ev.get("chat_name") or chat_id).strip()
        who = str(ev.get("sender_name") or from_id or "").strip()
        self._log(f'暂存飞书消息等待合并 [{where}] {who}（当前 {len(batch["events"])} 条，{wait:.1f}s 后递交）')
        batch["timer_task"] = asyncio.create_task(self._batch_timer(batch_key, wait))

    async def _batch_timer(self, batch_key: tuple[str, str], wait: float) -> None:
        try:
            if wait > 0:
                await asyncio.sleep(wait)
        except asyncio.CancelledError:
            return
        batch = self._batches.get(batch_key)
        if not batch or batch.get("timer_task") is not asyncio.current_task():
            return
        self._batches.pop(batch_key, None)
        events = batch.get("events") or []
        if events:
            self._spawn(self._handle_triage(events))

    # ---- Silent reaction archival (never wakes Super) ----
    async def _handle_other_reaction(self, ev: dict[str, Any]) -> None:
        msg_id = str(ev.get("msg_id") or "").strip()
        from_id = str(ev.get("from_id") or "").strip()
        reaction_type = str(ev.get("reaction_type") or "").strip()
        chat_id = str(ev.get("chat_id") or "").strip()
        chat_name = str(ev.get("chat_name") or "").strip()
        chat_type = ev.get("chat_type")
        sender_name = str(ev.get("sender_name") or "").strip()
        target_content = str(ev.get("target_content") or "").strip()

        if not (msg_id and from_id and reaction_type):
            return
        if not self.storage.mark_reaction_seen(msg_id, from_id, reaction_type):
            return

        is_thread, anc = resolve_thread_anchor(ev)
        if not is_thread:
            anc = ""
        where = (chat_name or chat_id).strip()
        who = (sender_name or from_id).strip()
        threads_file = str(self.cfg.get("threads_file") or "").strip() or os.environ.get("SUPER_THREADS_FILE") or None
        super_home = str(self.cfg.get("super_dir") or "").strip() or None
        try:
            matches = channel_inbox.find_open_threads_for_conversation(
                chat_id,
                thread_key=anc,
                message_id=msg_id,
                channel="lark",
                threads_file=threads_file,
                super_home=super_home,
            )
        except Exception as exc:
            self._log(f"查询关联 Thread 失败: {exc}")
            return

        if len(matches) != 1 or (not matches[0].get("exact") and matches[0].get("thread_key")):
            self._log(f"忽略无匹配 Thread 的表情回应 [{where}] {who} {reaction_type} (msg_id={msg_id})")
            return

        try:
            chat_type_int = int(chat_type or 0)
        except (TypeError, ValueError):
            chat_type_int = 0

        ctype = _chat_type_label(chat_type_int)
        if ctype == "私聊":
            source_label = "飞书私聊"
        elif chat_name and chat_name != chat_id:
            source_label = f"飞书群 · {chat_name}"
        else:
            source_label = "飞书群"
        snippet = re.sub(r"\s+", " ", target_content or "").strip()[:80]
        ts_raw = ev.get("ts") or ev.get("create_time") or 0
        ts_iso = datetime.fromtimestamp(int(ts_raw)).astimezone().isoformat(timespec="seconds") if ts_raw else ""
        rx_msg_id = f"rx:{msg_id}:{from_id}:{reaction_type}"
        eff_anc = anc if (is_thread and anc) else ""
        inbox_payload = {
            "channel": "lark",
            "created_at": ts_iso,
            "ts": ts_iso,
            "source": source_label,
            "sender": who,
            "conversation_id": chat_id,
            "is_thread": is_thread,
            "thread_key": eff_anc,
            "chat_id": chat_id,
            "root_id": eff_anc,
            "target_message_id": msg_id,
            "target_msg_id": msg_id,
            "event_kind": "reaction",
            "quote": snippet,
            "text": f"[表情回应] {reaction_type}",
            "message_id": rx_msg_id,
            "message_ids": [rx_msg_id],
            "msg_id": rx_msg_id,
            "msg_ids": [rx_msg_id],
            "chat_name": chat_name,
            "chat_type": chat_type_int,
        }
        try:
            rec = channel_inbox.record_inbox_event(
                inbox_payload,
                threads_file=threads_file,
                super_home=super_home,
            )
            auto_hit = channel_inbox.auto_append_to_matching_thread(
                rec,
                threads_file=threads_file,
                super_home=super_home,
            )
        except Exception as exc:
            self._log(f"静默记录表情回应失败 [{where}] {who} {reaction_type}: {exc}")
            return

        if auto_hit:
            tid, appended_msg_id, added = auto_hit
            if added:
                self._log(
                    f"静默归档表情回应到 {tid} ({appended_msg_id}) [{where}] {who} {reaction_type}"
                    if appended_msg_id
                    else f"静默归档表情回应到 {tid} [{where}] {who} {reaction_type}"
                )
            else:
                self._log(f"表情回应已存在于 {tid}，跳过重复记录 [{where}] {who} {reaction_type}")
        else:
            self._log(f"表情回应未唯一匹配可追加 Thread，静默跳过 [{where}] {who} {reaction_type}")

    # ---- Triage prompt & inbox payload assembly ----
    async def _build_triage_prompt_and_payload(self, events: Any) -> tuple[str, dict[str, Any]]:
        ev_list = [events] if isinstance(events, dict) else list(events)
        if self.cfg.get("auto_download_media", True):
            media_dir = resolve_media_dir(self.cfg)
            enriched = []
            for e in ev_list:
                if extract_image_keys_from_message(e):
                    new_content, paths = await materialize_message_images(
                        e,
                        self.gateway,
                        media_dir,
                        log_fn=self._log,
                    )
                    if paths:
                        e_copy = dict(e)
                        e_copy["content"] = new_content
                        e_copy["local_images"] = paths
                        enriched.append(e_copy)
                        continue
                enriched.append(e)
            ev_list = enriched

        first = ev_list[0]
        chat_id = str(first["chat_id"])
        is_thread, anchor = resolve_thread_anchor(first)
        eff_anchor = anchor if (is_thread and anchor) else ""
        hist_limit = int(self.cfg.get("triage_history_limit") or 6)
        excluded_ids = {str(e.get("msg_id") or "") for e in ev_list if e.get("msg_id")}
        try:
            hist = await self.gateway.get_history(
                chat_id,
                limit=hist_limit + len(ev_list),
                anchor=eff_anchor,
                remote=False,
            )
        except Exception:
            hist = []
        filtered_hist = [it for it in hist if not (excluded_ids and str(it.get("msg_id") or "") in excluded_ids)]
        if hist_limit > 0:
            filtered_hist = filtered_hist[-hist_limit:]
        hblock = _format_history(filtered_hist, exclude_msg_ids=excluded_ids)
        where = str(first.get("chat_name") or chat_id).strip()
        chat_name = str(first.get("chat_name") or "").strip()
        chat_type = first.get("chat_type")
        ctype = _chat_type_label(chat_type)
        if ctype == "私聊":
            source_label = "飞书私聊"
        elif chat_name and chat_name != chat_id:
            source_label = f"飞书群 · {chat_name}"
        else:
            source_label = "飞书群"
        anchor_tag = f", anchor={eff_anchor}" if eff_anchor else ""

        quote_cache: dict[str, Any] = {}
        if len(ev_list) == 1:
            ev = ev_list[0]
            who = str(ev.get("sender_name") or ev.get("from_id") or "").strip()
            at_tag = " | @我" if ev.get("at_me") else ""
            content = str(ev.get("content") or "").strip()
            reply_to = await self._resolve_reply_to(ev, cache=quote_cache)
            q_sender, q_snippet = _format_quote_parts(reply_to, max_len=140)
            lines = [f"【飞书新消息】{ctype} · {where} (chat_id={chat_id}{anchor_tag}) | 发送人：{who}{at_tag}"]
            if q_snippet:
                lines.append(f"引用回复（{q_sender}）：{q_snippet}" if q_sender else f"引用回复：{q_snippet}")
            lines.append(f"原话：{content}")
            parts = ["\n".join(lines)]
            inbox_sender = who
            inbox_quote = f"{q_sender}：{q_snippet}" if (q_snippet and q_sender) else q_snippet
            inbox_text = content
            ts_raw = ev.get("create_time") or 0
        else:
            senders = []
            for e in ev_list:
                s = str(e.get("sender_name") or e.get("from_id") or "").strip()
                if s and s not in senders:
                    senders.append(s)
            multi_sender = len(senders) > 1
            who_header = "、".join(senders)
            at_tag = " | @我" if any(bool(e.get("at_me")) for e in ev_list) else ""
            lines = [
                f"【飞书新消息（{len(ev_list)} 条合并）】{ctype} · {where} (chat_id={chat_id}{anchor_tag}) | 发送人：{who_header}{at_tag}"
            ]
            for idx, e in enumerate(ev_list, 1):
                t = e.get("create_time") or 0
                ts = datetime.fromtimestamp(int(t)).strftime("%H:%M:%S") if t else ""
                ts_tag = f"[{ts}] " if ts else ""
                sender_tag = ""
                if multi_sender:
                    s = str(e.get("sender_name") or e.get("from_id") or "").strip()
                    if s:
                        sender_tag = f"{s}："
                msg_at = "[@我] " if (multi_sender and e.get("at_me")) else ""
                reply_to = await self._resolve_reply_to(e, cache=quote_cache)
                q_sender, q_snippet = _format_quote_parts(reply_to, max_len=80)
                quote_tag = ""
                if q_snippet:
                    quote_tag = f"[引用 {q_sender}：{q_snippet}] " if q_sender else f"[引用 {q_snippet}] "
                txt = str(e.get("content") or "").strip()
                lines.append(f"{idx}. {ts_tag}{sender_tag}{msg_at}{quote_tag}{txt}")
            parts = ["\n".join(lines)]
            inbox_sender = who_header
            inbox_quote = ""
            inbox_text = "\n".join(lines[1:])
            ts_raw = max((int(e.get("create_time") or 0) for e in ev_list), default=0)

        if hblock:
            parts.append(hblock)
        msg_ids = [str(e.get("msg_id") or "") for e in ev_list if e.get("msg_id")]
        ts_iso = datetime.fromtimestamp(int(ts_raw)).astimezone().isoformat(timespec="seconds") if ts_raw else ""
        attachments: list[dict[str, str]] = []
        seen_paths: set[str] = set()
        for e in ev_list:
            for p in e.get("local_images") or ():
                ps = str(p or "").strip()
                if ps and ps not in seen_paths:
                    seen_paths.add(ps)
                    attachments.append({"type": "image", "path": ps})

        quote_ids: list[str] = []
        if not is_thread:
            seen_quotes: set[str] = set()
            for e in ev_list:
                e_mid = str(e.get("msg_id") or "").strip()
                reply_to_obj = e.get("reply_to") if isinstance(e.get("reply_to"), dict) else {}
                for raw_q in (e.get("quote_id"), e.get("parent_id"), reply_to_obj.get("msg_id")):
                    q = str(raw_q or "").strip()
                    if q and q != "0" and q != e_mid and q not in excluded_ids and q not in seen_quotes:
                        seen_quotes.add(q)
                        quote_ids.append(q)

        inbox_payload: dict[str, Any] = {
            "channel": "lark",
            "created_at": ts_iso,
            "ts": ts_iso,
            "source": source_label,
            "sender": inbox_sender,
            "conversation_id": chat_id,
            "is_thread": is_thread,
            "thread_key": eff_anchor,
            "chat_id": chat_id,
            "root_id": eff_anchor,
            "quote": inbox_quote,
            "text": inbox_text,
            "message_id": str(ev_list[-1].get("msg_id") or ""),
            "message_ids": msg_ids,
            "msg_id": str(ev_list[-1].get("msg_id") or ""),
            "msg_ids": msg_ids,
            "chat_name": chat_name,
            "chat_type": chat_type,
            "at_me": any(bool(e.get("at_me")) for e in ev_list),
        }
        if quote_ids:
            inbox_payload["quote_id"] = quote_ids[0]
            inbox_payload["quote_ids"] = quote_ids
        if attachments:
            inbox_payload["attachments"] = attachments
        return "\n\n".join(parts), inbox_payload

    async def _build_triage_prompt(self, events: Any) -> str:
        prompt, _ = await self._build_triage_prompt_and_payload(events)
        return prompt

    async def _handle_triage(self, events: Any) -> None:
        ev_list = [events] if isinstance(events, dict) else list(events)
        if not ev_list:
            return
        ev_list, skip_reason = await self._filter_unhandled_events(ev_list)
        if not ev_list:
            first = events if isinstance(events, dict) else events[0]
            where = str(first.get("chat_name") or first.get("chat_id") or "").strip()
            who = str(first.get("sender_name") or first.get("from_id") or "").strip()
            cnt = 1 if isinstance(events, dict) else len(events)
            self._log(f"跳过投递（{skip_reason}）[{where}] {who}（{cnt} 条）")
            return
        prompt, inbox_payload = await self._build_triage_prompt_and_payload(ev_list)
        is_thread, eff_anchor = resolve_thread_anchor(ev_list[0])
        rep = dict(ev_list[-1])
        rep["is_thread"] = is_thread
        rep["anchor"] = eff_anchor if (is_thread and eff_anchor) else ""
        rep["batch_msg_ids"] = [str(e.get("msg_id") or "") for e in ev_list if e.get("msg_id")]
        rep["batch_max_position"] = max((int(e.get("position") or 0) for e in ev_list), default=0)
        rep["batch_max_create_time"] = max((int(e.get("create_time") or 0) for e in ev_list), default=0)
        rep["inbox_payload"] = inbox_payload
        if len(ev_list) > 1:
            senders = []
            for e in ev_list:
                s = str(e.get("sender_name") or e.get("from_id") or "").strip()
                if s and s not in senders:
                    senders.append(s)
            rep["sender_name"] = "、".join(senders) or rep.get("sender_name", "")
            rep["batch_count"] = len(ev_list)
        if self._use_resident_super():
            await self.super_bridge.submit_triage(rep, prompt)
            return
        chat_id = str(rep["chat_id"])
        async with self._lock_for(f"triage:{chat_id}"):
            raw = await self.agy.run_triage(prompt)
            await self._finalize_triage(rep, raw)

    async def _finalize_triage(self, ev: dict[str, Any], raw: str) -> None:
        _ = raw
        chat_id = str(ev.get("chat_id") or "")
        where = ev.get("chat_name") or chat_id
        who = ev.get("sender_name") or ev.get("from_id") or ""
        batch_count = int(ev.get("batch_count") or 1)
        suffix = f"（{batch_count} 条合并）" if batch_count > 1 else ""
        target = (
            str(ev.get("_delivered_agent") or "").strip()
            or (self.super_bridge.agent_name if self.super_bridge is not None else "")
            or str(self.cfg.get("agent_name") or self.cfg.get("lark_super_agent_name") or "super").strip()
            or "super"
        )
        self._log(f"已递交飞书消息给 {target} [{where}] {who}{suffix}")

    async def _notify_draft(self, draft_id: int, ev: dict[str, Any], summary: str, draft_reply: str) -> dict[str, bool]:
        card = format_draft_card(draft_id, ev, summary, draft_reply)
        channel = str(self.cfg.get("notify_channel") or "none").strip().lower()
        sent = {"self_chat": False, "lark_cli_bot": False, "macos": False}

        async def send_self() -> bool:
            try:
                res = await self.gateway.send_message(target="self_chat", text=card, mark_agent_sent=True)
                if isinstance(res, dict) and res.get("msg_id") and res.get("chat_id"):
                    self.storage.mark_seen(str(res["chat_id"]), str(res["msg_id"]))
                return bool(res.get("ok"))
            except Exception as exc:
                self._log(f"经飞书网关推自聊通知失败: {exc}")
                return False

        async def send_bot_cli() -> bool:
            cli = str(self.cfg.get("notify_lark_cli_bin") or "").strip()
            uid = str(self.cfg.get("notify_lark_cli_user_id") or "").strip() or detect_lark_cli_user_id()
            if not cli or not uid:
                return False
            try:
                proc = await self._subprocess_exec(
                    cli,
                    "im",
                    "+messages-send",
                    "--as",
                    "bot",
                    "--user-id",
                    uid,
                    "--text",
                    card,
                    stdout=asyncio.subprocess.PIPE,
                    stderr=asyncio.subprocess.PIPE,
                )
                await asyncio.wait_for(proc.communicate(), timeout=20)
                return proc.returncode == 0
            except Exception as exc:
                self._log(f"lark-cli bot 通知失败: {exc}")
                return False

        if channel == "self_chat":
            sent["self_chat"] = await send_self()
        elif channel == "lark_cli_bot":
            sent["lark_cli_bot"] = await send_bot_cli()
            if not sent["lark_cli_bot"]:
                sent["self_chat"] = await send_self()
        elif channel == "both":
            sent["self_chat"] = await send_self()
            sent["lark_cli_bot"] = await send_bot_cli()
        elif channel == "none":
            pass
        else:
            sent["self_chat"] = await send_self()

        if self.cfg.get("notify_macos"):
            where = str(ev.get("chat_name") or ev.get("chat_id") or "").strip()
            who = str(ev.get("sender_name") or ev.get("from_id") or "").strip()
            subtitle = f"{where} · {who}" if (where and who and where != who) else (who or where or "飞书消息")
            body = str(summary or (ev.get("content") or "")[:80] or "有新的待确认消息").strip()
            sent["macos"] = await self.gateway.notify_macos(f"Super 飞书待确认 #{draft_id}", subtitle, body)

        return sent


# Compatibility alias
BrainRouter = LarkGatewayRouter

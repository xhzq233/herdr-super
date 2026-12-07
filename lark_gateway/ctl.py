"""Unified `lark-ctl` CLI for inspecting and operating Herdr Super Lark Gateway & Bridge.

Subcommands:
- health [--json]                                          Read-only GET /health against Bridge
- status [--probe] [--json]                                Read-only cursor, pending counts, and config summary
- pending [--limit N] [--all] [--json]                     List pending drafts
- send <id> [text...] [--json]                             Atomically send pending draft (anti-dup)
- skip <id> [--json]                                       Skip pending draft
- history <chat_id> [--limit N] [--anchor ID] [--remote] [--download-media] [--json]
- send-chat <chat_id> <text...> [--root-id ID] [--quote-id ID] [--mention UID:NAME ...] [-m|--markdown] [--json]
- react <msg_id> <emoji> [--delete] [--json]
"""

from __future__ import annotations

import argparse
import asyncio
import json
import sys
from pathlib import Path
from typing import Any

from .bridge_client import BridgeClient, BridgeError
from .config import load_config
from .media_store import (
    MD_IMAGE_RE,
    extract_image_keys_from_message,
    materialize_message_images,
    prepare_markdown_images_for_send,
    resolve_media_dir,
)
from .router import resolve_thread_anchor
from .storage import GatewayStorage

_STATUS_LABEL = {
    "already_sent": "已发送",
    "already_skipped": "已忽略",
    "already_sending": "正在发送中",
}


def _parse_draft_id(raw: str) -> int:
    s = str(raw or "").strip().lstrip("#")
    if not s.isdigit():
        raise ValueError(f"无效编号: {raw!r}（应为数字，如 1 或 #1）")
    return int(s)


def _read_text_parts(parts: list[str]) -> str:
    if parts == ["-"]:
        return sys.stdin.read().strip()
    return " ".join(parts).strip()


def _parse_mentions(raw_mentions: list[str]) -> list[dict[str, str]]:
    """Parse `--mention <user_id:name>` entries with deduplication and validation."""
    out: list[dict[str, str]] = []
    seen: set[str] = set()
    for raw in raw_mentions or ():
        s = str(raw or "")
        if ":" not in s:
            raise ValueError(f"无效 --mention 参数 {raw!r}，格式应为 <数字user_id>:<名字>")
        uid_raw, name_raw = s.split(":", 1)
        uid = uid_raw.strip()
        name = name_raw.strip()
        if not uid or not uid.isdigit() or not name:
            raise ValueError(f"无效 --mention 参数 {raw!r}，格式应为 <数字user_id>:<名字>")
        if uid not in seen:
            seen.add(uid)
            out.append({"user_id": uid, "name": name})
    return out


def _resolve_cfg(args: argparse.Namespace, cfg: dict[str, Any] | None = None) -> dict[str, Any]:
    if cfg is not None:
        return cfg
    super_home = str(getattr(args, "super_home", "") or "").strip() or None
    return load_config(super_home=super_home)


def _make_client(c: dict[str, Any]) -> BridgeClient:
    bridge = c.get("bridge") if isinstance(c.get("bridge"), dict) else {}
    url = str(bridge.get("url") or c.get("gateway_url") or "")
    token = str(bridge.get("token") or c.get("gateway_token") or "")
    return BridgeClient(url, token)


def _open_deps(args: argparse.Namespace, cfg: dict[str, Any] | None = None) -> tuple[dict[str, Any], GatewayStorage, BridgeClient]:
    c = _resolve_cfg(args, cfg)
    st = GatewayStorage(Path(c["state_dir"]) / "state.db")
    gw = _make_client(c)
    return c, st, gw


def cmd_health(args: argparse.Namespace, cfg: dict[str, Any] | None = None) -> int:
    c = _resolve_cfg(args, cfg)
    gw = _make_client(c)
    try:
        res = asyncio.run(gw.health())
        if args.json:
            print(json.dumps(res, ensure_ascii=False, indent=2))
        else:
            ok = bool(res.get("ok"))
            state = res.get("state") or ("ok" if ok else "error")
            boot = str(res.get("boot_id") or "")
            seq = res.get("last_seq", 0)
            print(f"Bridge health: ok={ok} state={state} boot_id={boot} last_seq={seq} url={gw.base_url}")
        return 0 if bool(res.get("ok")) else 1
    except Exception as exc:
        if args.json:
            print(json.dumps({"ok": False, "url": gw.base_url, "error": str(exc)}, ensure_ascii=False))
        else:
            print(f"Bridge 健康检查失败 ({gw.base_url}): {exc}", file=sys.stderr)
        return 1


def cmd_status(args: argparse.Namespace, cfg: dict[str, Any] | None = None) -> int:
    c = _resolve_cfg(args, cfg)
    bridge = c.get("bridge") if isinstance(c.get("bridge"), dict) else {}
    db_path = Path(c["state_dir"]) / "state.db"

    boot_id = ""
    last_seq = 0
    counts = {"drafts_pending": 0, "requests_pending": 0, "super_requests_pending": 0}
    if db_path.is_file():
        st = GatewayStorage(db_path)
        try:
            boot_id, last_seq = st.get_cursor()
            counts = st.pending_counts()
        finally:
            st.close()

    summary: dict[str, Any] = {
        "enabled": bool(c.get("enabled", False)),
        "transport": str(bridge.get("transport") or "direct"),
        "bridge_url": str(bridge.get("url") or c.get("gateway_url") or ""),
        "state_dir": str(c.get("state_dir") or ""),
        "super_dir": str(c.get("super_dir") or ""),
        "media_dir": str(c.get("media_dir") or ""),
        "agent_name": str(c.get("agent_name") or c.get("lark_super_agent_name") or "super"),
        "backend_mode": str(c.get("backend_mode") or "super"),
        "token_configured": bool(str(bridge.get("token") or c.get("gateway_token") or "").strip()),
        "cursor": {"boot_id": boot_id, "last_seq": last_seq},
        "pending": counts,
    }

    if getattr(args, "probe", False):
        gw = _make_client(c)
        try:
            health = asyncio.run(gw.health())
            summary["bridge_health"] = health
        except Exception as exc:
            summary["bridge_health"] = {"ok": False, "error": str(exc)}

    if args.json:
        print(json.dumps(summary, ensure_ascii=False, indent=2))
        return 0

    print(f"enabled: {summary['enabled']}")
    print(f"transport: {summary['transport']}")
    print(f"bridge_url: {summary['bridge_url']}")
    print(f"state_dir: {summary['state_dir']}")
    print(f"agent: {summary['agent_name']} ({summary['backend_mode']})")
    print(f"token_configured: {summary['token_configured']}")
    print(f"cursor: boot_id={boot_id or '-'} last_seq={last_seq}")
    print(
        f"pending: drafts={counts['drafts_pending']} "
        f"requests={counts['requests_pending']} super_requests={counts['super_requests_pending']}"
    )
    if "bridge_health" in summary:
        bh = summary["bridge_health"]
        print(f"bridge_health: ok={bool(bh.get('ok'))}" + (f" error={bh['error']}" if bh.get("error") else ""))
    return 0


def cmd_pending(args: argparse.Namespace, cfg: dict[str, Any] | None = None) -> int:
    _, st, _ = _open_deps(args, cfg)
    try:
        status = "" if args.all else "pending"
        items = st.draft_list(status=status, limit=args.limit)
        if args.json:
            print(json.dumps(items, ensure_ascii=False, indent=2))
            return 0
        if not items:
            print("（当前没有待确认消息）")
            return 0
        for d in items:
            where = d["source_chat_name"] or d["source_chat_id"]
            who = d["sender_name"] or d["sender_id"]
            label = f"{where} · {who}" if (who and who != where) else where
            anchor_tag = f" [话题:{d['source_anchor']}]" if d.get("source_anchor") else ""
            print(f"#{d['id']} [{d['status']}] {label}{anchor_tag}")
            print(f"  会话ID: {d['source_chat_id']}")
            print(f"  原话: {(d['original_content'] or '').replace(chr(10), ' ')[:160]}")
            print(f"  摘要: {d['summary']}")
            print(f"  草稿: {d['draft_reply']}")
        return 0
    finally:
        st.close()


def cmd_send(args: argparse.Namespace, cfg: dict[str, Any] | None = None) -> int:
    try:
        draft_id = _parse_draft_id(args.id)
    except ValueError as exc:
        print(str(exc), file=sys.stderr)
        return 1

    custom_text = _read_text_parts(args.text) if args.text else ""
    _, st, gw = _open_deps(args, cfg)
    try:
        status, draft = st.draft_claim_for_send(draft_id)
        if status == "not_found" or draft is None:
            print(f"未找到待确认条目 #{draft_id}", file=sys.stderr)
            return 1
        if status != "ok":
            label = _STATUS_LABEL.get(status, status)
            print(f"#{draft_id} 已处理（状态：{label}），不会重复发送", file=sys.stderr)
            return 2

        text_to_send = custom_text if custom_text else (draft["draft_reply"] or "").strip()
        if not text_to_send:
            st.draft_release_sending(draft_id)
            print(f"#{draft_id} 没有预设草稿，请传入要发送的正文", file=sys.stderr)
            return 1

        try:
            res = asyncio.run(
                gw.send_message(
                    chat_id=draft["source_chat_id"],
                    text=text_to_send,
                    root_id=draft["source_anchor"] or None,
                    mark_agent_sent=True,
                )
            )
            sent_msg_id = str(res.get("msg_id") or "")
        except (BridgeError, Exception) as exc:
            st.draft_release_sending(draft_id)
            print(f"经飞书网关发送 #{draft_id} 失败（已恢复为 pending）: {exc}", file=sys.stderr)
            return 1

        if not sent_msg_id:
            st.draft_release_sending(draft_id)
            print(f"发送 #{draft_id} 未返回有效 msg_id（已恢复为 pending）", file=sys.stderr)
            return 1

        st.mark_seen(str(res.get("chat_id") or draft["source_chat_id"]), sent_msg_id)
        st.draft_mark_sent(draft_id, text_to_send, sent_msg_id)
        out = {
            "ok": True,
            "id": draft_id,
            "chat_id": draft["source_chat_id"],
            "chat_name": draft["source_chat_name"] or draft["source_chat_id"],
            "root_id": draft["source_anchor"] or "",
            "msg_id": sent_msg_id,
            "sent_text": text_to_send,
        }
        if args.json:
            print(json.dumps(out, ensure_ascii=False))
        else:
            print(f"已发送 #{draft_id} 到 [{out['chat_name']}] (msg_id={sent_msg_id})：{text_to_send}")
        return 0
    finally:
        st.close()


def cmd_skip(args: argparse.Namespace, cfg: dict[str, Any] | None = None) -> int:
    try:
        draft_id = _parse_draft_id(args.id)
    except ValueError as exc:
        print(str(exc), file=sys.stderr)
        return 1

    _, st, _ = _open_deps(args, cfg)
    try:
        status, draft = st.draft_skip(draft_id)
        if status == "not_found":
            print(f"未找到待确认条目 #{draft_id}", file=sys.stderr)
            return 1
        if status != "skipped":
            label = _STATUS_LABEL.get(status, status)
            print(f"#{draft_id} 已处理（状态：{label}）", file=sys.stderr)
            return 2
        where = (draft["source_chat_name"] or draft["source_chat_id"]) if draft else ""
        if args.json:
            print(json.dumps({"ok": True, "id": draft_id, "status": "skipped", "chat_name": where}, ensure_ascii=False))
        else:
            print(f"已忽略 #{draft_id}（{where}）")
        return 0
    finally:
        st.close()


def format_reactions_tag(reactions: list[Any]) -> str:
    if not reactions:
        return ""
    parts: list[str] = []
    for r in reactions:
        if not isinstance(r, dict):
            continue
        emoji = str(r.get("emoji_type") or r.get("type") or "").strip()
        if not emoji:
            continue
        names: list[str] = []
        for u in r.get("users") or ():
            if isinstance(u, dict):
                label = str(u.get("name") or u.get("user_id") or "").strip()
            else:
                label = str(u or "").strip()
            if label:
                names.append(label)
        if names:
            parts.append(f'{emoji}({", ".join(names)})')
        else:
            try:
                cnt = int(r.get("count") or 0)
            except (TypeError, ValueError):
                cnt = 0
            parts.append(f"{emoji}×{cnt}" if cnt > 0 else emoji)
    return f'[表情: {", ".join(parts)}]' if parts else ""


def cmd_history(args: argparse.Namespace, cfg: dict[str, Any] | None = None) -> int:
    c, st, gw = _open_deps(args, cfg)
    try:
        async def _fetch() -> list[dict[str, Any]]:
            fetched = await gw.get_history(
                args.chat_id,
                limit=args.limit,
                anchor=args.anchor or "",
                remote=bool(args.remote),
            )
            if getattr(args, "download_media", False) and fetched:
                media_dir = resolve_media_dir(c)
                for m in fetched:
                    if not isinstance(m, dict):
                        continue
                    msg_for_dl = m if m.get("chat_id") else {**m, "chat_id": args.chat_id}
                    if extract_image_keys_from_message(msg_for_dl):
                        new_content, paths = await materialize_message_images(
                            msg_for_dl,
                            gw,
                            media_dir,
                            log_fn=lambda msg: print(msg, file=sys.stderr),
                        )
                        if paths:
                            m["local_images"] = paths
                            m["content"] = new_content
            return fetched

        items = asyncio.run(_fetch())
        if args.json:
            print(json.dumps(items, ensure_ascii=False, indent=2))
            return 0
        if not items:
            print("（无历史消息）")
            return 0
        for m in items:
            who = m.get("sender_name") or m.get("sender_id") or "?"
            raw_txt = str(m.get("content") or "").strip().replace("\n", " ")
            is_thread, eff_anchor = resolve_thread_anchor(m)
            raw_quote = str(m.get("quote_id") or "").strip()
            if not raw_quote or raw_quote == "0":
                raw_quote = str(m.get("parent_id") or "").strip()
            quote_ref = "" if raw_quote == "0" else raw_quote
            msg_id_str = str(m.get("msg_id") or "").strip()
            if is_thread and eff_anchor:
                prefix = f"[话题:{eff_anchor[:8]}]"
            elif quote_ref and quote_ref != msg_id_str:
                prefix = f"[引用:{quote_ref[:8]}]"
            else:
                prefix = ""
            has_local_imgs = bool(m.get("local_images"))
            if has_local_imgs and "![图片](" in raw_txt:
                txt = raw_txt
            else:
                txt = raw_txt[:240]
            img_keys = [str(k).strip() for k in (m.get("image_keys") or ()) if str(k or "").strip()]
            if img_keys and not has_local_imgs and not all(k in txt for k in img_keys):
                txt = f"{txt} [图片: {', '.join(img_keys)}]".strip()
            rx_tag = format_reactions_tag(m.get("reactions") or [])
            if rx_tag:
                txt = f"{txt} {rx_tag}".strip()
            print(f"{prefix} {who}: {txt}".strip())
        return 0
    except Exception as exc:
        print(f"拉取历史失败: {exc}", file=sys.stderr)
        return 1
    finally:
        st.close()


def cmd_send_chat(args: argparse.Namespace, cfg: dict[str, Any] | None = None) -> int:
    text = _read_text_parts(args.text)
    if not text:
        print("发送内容不能为空", file=sys.stderr)
        return 1
    try:
        mentions = _parse_mentions(getattr(args, "mention", None) or [])
    except ValueError as exc:
        print(str(exc), file=sys.stderr)
        return 1
    _, st, gw = _open_deps(args, cfg)
    try:
        async def _do_send() -> tuple[dict[str, Any], list[dict[str, Any]]]:
            rewritten, images_meta, uploaded = await prepare_markdown_images_for_send(text, gw)
            if uploaded:
                if (not mentions) and len(uploaded) == 1 and MD_IMAGE_RE.fullmatch(rewritten.strip()):
                    res = await gw.send_message(
                        chat_id=args.chat_id,
                        text="",
                        root_id=args.root_id or None,
                        quote_id=args.quote_id or None,
                        markdown=False,
                        mark_agent_sent=True,
                        image_key=uploaded[0]["image_key"],
                    )
                else:
                    res = await gw.send_message(
                        chat_id=args.chat_id,
                        text=rewritten,
                        root_id=args.root_id or None,
                        quote_id=args.quote_id or None,
                        markdown=True,
                        mark_agent_sent=True,
                        mentions=mentions or None,
                        images=images_meta,
                    )
            else:
                res = await gw.send_message(
                    chat_id=args.chat_id,
                    text=text,
                    root_id=args.root_id or None,
                    quote_id=args.quote_id or None,
                    markdown=bool(args.markdown),
                    mark_agent_sent=True,
                    mentions=mentions or None,
                )
            return res, uploaded

        res, uploaded = asyncio.run(_do_send())
        msg_id = str(res.get("msg_id") or "")
        if not msg_id:
            print("发送失败：未返回 msg_id", file=sys.stderr)
            return 1
        st.mark_seen(str(res.get("chat_id") or args.chat_id), msg_id)
        if args.json:
            out: dict[str, Any] = {"ok": True, "chat_id": args.chat_id, "msg_id": msg_id, "text": text}
            if mentions:
                out["mentions"] = mentions
            if uploaded:
                out["uploaded_images"] = uploaded
            print(json.dumps(out, ensure_ascii=False))
        else:
            print(f"已发送到 {args.chat_id} (msg_id={msg_id})")
        return 0
    except Exception as exc:
        print(f"发送失败: {exc}", file=sys.stderr)
        return 1
    finally:
        st.close()


def cmd_react(args: argparse.Namespace, cfg: dict[str, Any] | None = None) -> int:
    msg_id = str(args.msg_id or "").strip()
    emoji = str(args.emoji or "").strip()
    if not msg_id or not emoji:
        print("msg_id 和 emoji 不能为空", file=sys.stderr)
        return 1
    _, st, gw = _open_deps(args, cfg)
    try:
        res = asyncio.run(gw.react(msg_id, emoji, delete=bool(args.delete)))
        if args.json:
            out: dict[str, Any] = {
                "ok": bool((res or {}).get("ok", True)),
                "msg_id": msg_id,
                "emoji": emoji,
                "delete": bool(args.delete),
            }
            if isinstance(res, dict):
                for k, v in res.items():
                    out.setdefault(k, v)
            print(json.dumps(out, ensure_ascii=False))
        else:
            action = "已取消表情回应" if args.delete else "已添加表情回应"
            print(f"{action}: {emoji} (msg_id={msg_id})")
        return 0
    except Exception as exc:
        print(f"表情回应操作失败: {exc}", file=sys.stderr)
        return 1
    finally:
        st.close()


def build_parser() -> argparse.ArgumentParser:
    ap = argparse.ArgumentParser(
        prog="lark-ctl",
        description="Unified CLI for Herdr Super Lark Gateway & Bridge.",
    )
    ap.add_argument("--super-home", default="", help="Optional $SUPER_HOME override")
    sub = ap.add_subparsers(dest="cmd", required=True)

    p = sub.add_parser("health", help="只读检查 Bridge /health（绝不发消息）")
    p.add_argument("--json", action="store_true", help="输出 JSON 格式")
    p.set_defaults(fn=cmd_health)

    p = sub.add_parser("status", help="只读查看本地游标、排队计数与配置摘要")
    p.add_argument("--probe", action="store_true", help="同时执行只读 Bridge /health 探测")
    p.add_argument("--json", action="store_true", help="输出 JSON 格式")
    p.set_defaults(fn=cmd_status)

    p = sub.add_parser("pending", help="列出待确认消息队列")
    p.add_argument("--limit", type=int, default=20)
    p.add_argument("--all", action="store_true", help="包含已发送/已忽略条目")
    p.add_argument("--json", action="store_true", help="输出 JSON 格式")
    p.set_defaults(fn=cmd_pending)

    p = sub.add_parser("send", help="原子防重发地发送指定编号的待确认草稿（支持改写正文）")
    p.add_argument("id", help="待确认编号（如 1 或 #1）")
    p.add_argument("text", nargs="*", help="可选：改写后的回复正文；传 - 时从 stdin 读取")
    p.add_argument("--json", action="store_true")
    p.set_defaults(fn=cmd_send)

    p = sub.add_parser("skip", help="将指定编号的待确认条目设为已忽略")
    p.add_argument("id", help="待确认编号（如 1 或 #1）")
    p.add_argument("--json", action="store_true")
    p.set_defaults(fn=cmd_skip)

    p = sub.add_parser("history", help="只读拉取指定会话近期历史消息")
    p.add_argument("chat_id", help="飞书会话 chat_id")
    p.add_argument("--limit", type=int, default=20)
    p.add_argument("--anchor", default="", help="可选：限定话题 anchor")
    p.add_argument("--remote", action="store_true", help="尝试向远端只读补拉（不标已读）")
    p.add_argument("--download-media", action="store_true", help="只读下载历史消息中的图片并替换为本地路径")
    p.add_argument("--json", action="store_true")
    p.set_defaults(fn=cmd_history)

    p = sub.add_parser("send-chat", help="向指定会话发送消息（仅限用户明确要求时使用）")
    p.add_argument("chat_id", help="目标会话 chat_id")
    p.add_argument("text", nargs="+", help="消息正文；传 - 时从 stdin 读取")
    p.add_argument("--root-id", default="", help="可选：回复到指定话题/子线程 root_id（发入话题内，非主会话引用）")
    p.add_argument("--quote-id", default="", help="可选：在主会话内引用回复指定消息 id（保持主会话，不进入子话题）")
    p.add_argument(
        "--mention",
        action="append",
        default=[],
        metavar="USER_ID:NAME",
        help="可选：@指定成员，格式为 user_id:name（可重复传入多次）",
    )
    p.add_argument("-m", "--markdown", action="store_true", help="按 markdown 富文本发送")
    p.add_argument("--json", action="store_true")
    p.set_defaults(fn=cmd_send_chat)

    p = sub.add_parser("react", help="对指定消息添加或取消表情回应")
    p.add_argument("msg_id", help="目标消息 msg_id")
    p.add_argument("emoji", help="表情类型（如 OK、THUMBSUP、Get、Yes）")
    p.add_argument("--delete", action="store_true", help="取消已添加的表情回应")
    p.add_argument("--json", action="store_true")
    p.set_defaults(fn=cmd_react)

    return ap


def main(argv: list[str] | None = None, cfg: dict[str, Any] | None = None) -> int:
    ap = build_parser()
    args = ap.parse_args(argv)
    return int(args.fn(args, cfg=cfg))

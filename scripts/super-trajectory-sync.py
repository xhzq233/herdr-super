#!/usr/bin/env python3
"""Super 轨迹同步与 Thread 自动汇报：单一常驻守护进程，每轮非阻塞执行 3 个阶段。

Stage 1 — Super 轨迹同步（Super → 看板）：
  - AGY Super：增量 tail brain/<cid>/.../transcript.jsonl（+ transcript_full）。
  - Claude Super：消费 jobs/super-events/*.json（由 claude-stop-hook.py 以 SUPER_HOOK_ROLE=super 落盘），
    并按 Stop 锚点读取 Claude JSONL，恢复该轮触发 Thread 与显式选卡回执。
  - Codex Super 单独由 codex-super-stop.py 触发，守护进程不读取其轨迹。
  把 Super 每轮最终回复整条写进本轮 Thread（本轮最后一次 panel use，或触发本轮的
  【看板回复】tNNN / 【tNNN·汇报|空回复|异常|ready|waiting|blocked|failed】（兼容旧 th-NNN）；都没有则只留终端）。
  写入用 panel note --hand-back：执行窗口不在跑（meta.run_state 不是 working / open）就去掉「进行中」；用户的 Done 不碰。
  若 Super 本轮返回空正文（"" / "\\n" / None）或异常终止（status=ERROR / StopFailure）且绑定了 Thread：
  不再静默挂死，打 warning 并写兜底提示 + --hand-back 摘除「进行中」（绝不盲目自动重跑）。

Stage 2 — Worker Spool 消费（Worker → 记录 thread_to_super + 置 idle + 入队）：
  - Claude Worker（--settings 注入 Stop / StopFailure 异步 Hook）：消费 jobs/thread-events/*.json 中
    source=="claude" 的 spool 事件；在 threads.json.lock 排他锁内确认 meta.run_state == working 后，
    原子写入 thread_to_super 消息到 threads/<tid>.d/messages.json、更新 threads.json（run_state=idle），
    按 thread_store.format_worker_delivery 格式化后入队 pending_deliveries。
  - AGY 无头进程和 Codex TUI 的 notify（lib/agy_worker.py、lib/codex_worker.py）：已完成 messages.json 与 threads.json 写入并在
    jobs/thread-events/*.json 落盘 source 为 agy-headless、codex-pty 或历史 codex-headless（already_recorded=true）事件；
    守护直接按 key 去重、入队 pending_deliveries 并清理 spool 文件。

Stage 3 — 非阻塞投递 Super（FIFO 持久化队列）：
  每次 tick 仅检查队头：Super 空闲（idle/done）且非阻塞拿到 jobs/super-prompt.lock 时切 active-thread 并投递
  【tNNN·汇报|空回复|异常】[cwd=… | kind=…]（非空行数 < 5 且总字符 ≤ 1200 时原文内联，否则指向 panel show <tid> --output <msg_id>）；
  Super 忙/离线/锁被占则立刻跳过待下轮重试，绝不阻塞 Stage 1 或造成死锁。

  super-trajectory-sync.py [--once] [--dry-run] [--interval 秒] [--conversation ID]
                           [--state 文件] [--panel 路径] [--agy-home 目录]
                           [--events-dir 目录] [--threads-dir 目录]
"""

from __future__ import annotations

import argparse
import datetime
import fcntl
import glob
import hashlib
import importlib.machinery
import importlib.util
import json
import os
import re
import signal
import subprocess
import sys
import time
import traceback

SCRIPT_DIR = os.path.dirname(os.path.realpath(__file__))
ENGINE_DIR = os.path.dirname(SCRIPT_DIR)
if ENGINE_DIR not in sys.path:
    sys.path.insert(0, ENGINE_DIR)

from lib import proc_compat, super_config, thread_store

CFG = super_config.load_config()
SUPER = super_config.get_super_home()
SUPER_AGENT_NAME = str(CFG.get("super_agent_name") or "super")
DEFAULT_PANEL = os.path.join(ENGINE_DIR, "bin", "panel")
DEFAULT_TEAM_BIN = os.path.join(ENGINE_DIR, "bin", "team")
DEFAULT_STATE = os.path.join(super_config.jobs_dir(SUPER), "trajectory-sync-state.json")
DEFAULT_THREADS_FILE = super_config.threads_file()
DEFAULT_THREADS_DIR = super_config.threads_dir()
DEFAULT_EVENTS_DIR = super_config.events_dir()
DEFAULT_SUPER_EVENTS_DIR = super_config.super_events_dir()
DEFAULT_PROMPT_LOCK = super_config.prompt_lock_file()
DEFAULT_AGY_HOME = super_config.agy_home()

SEEN_LIMIT = 1000         # 已处理去重键滑窗上限
CONV_LIMIT = 20           # Super 会话进度上限
POLL_SEC = 1.5            # 主循环间隔
CONFIRM_SEC = 30.0        # Super 进程活着时复核 herdr 的间隔
RETRY_SEC = 5.0           # 找不到 super 的重试间隔
SLACK_SEC = 5.0           # 运行中出现会话的时间余量
FULL_WAIT_SEC = 60.0      # 截断正文等 transcript_full 补齐的最长时间
STOP_FAILURE_SETTLE_SEC = 5.0  # StopFailure 缓冲期：确认主线程真已停止而非瞬态恢复/继续运行
CLAUDE_FLUSH_SEC = 6.0  # Interactive Stop can precede the JSONL flush.
MAX_AGE_SEC = 12 * 3600   # 更早的回复/待投递消息不再补写
POST_TIMEOUT = 120
POST_RETRIES = 3
DELIVER_MAX_ATTEMPTS = 10
DELIVER_LOG_INTERVAL = 60.0
DELIVER_CONFIRM_MS = 6000

TASK_LIMIT = 50           # 单会话跟踪的后台任务上限

SUPER_EMPTY_FALLBACK = "⚠️（Super 本轮返回空回复，未生成可见正文，请重试或追问）"
SUPER_ERROR_FALLBACK = "⚠️（Super 本轮执行异常终止，未生成可见正文，请重试或追问）"
SUPER_ERROR_SUFFIX = "⚠️（Super 本轮执行异常终止，内容可能不完整，请重试或追问）"

# 触发本轮的输入开头：看板回复（panel-deliver）、自动汇报（阶段汇报/汇报/空回复/异常）及兼容期旧 team report（统一兼容 tNNN / th-NNN）
TRIGGER_RES = (
    re.compile(r"^【看板回复】(?:th-|t)(\d{1,6})(?=[\s\[]|$)"),
    re.compile(r"^【(?:th-|t)(\d{1,6})·(?:([a-z][a-z0-9_-]{0,23})·)?(?:阶段汇报|需要决策|汇报|空回复|异常|ready|waiting|blocked|failed)】"),
)
# panel use 的回执（bin/panel cmd_use）：切换、清空；只查看的「当前工作 Thread：」不算
USE_SET_RE = re.compile(r"^已切到工作 Thread (?:th-|t)(\d{1,6})(?=\s|$)")
USE_NONE_RE = re.compile(r"^已清空当前工作 Thread：")
LEGACY_TID_RE = re.compile(r"^th-(\d{1,6})$")
UUID_RE = re.compile(r"^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", re.I)
VALID_TASK_ID_RE = re.compile(
    r"^([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})/task-[0-9a-zA-Z_-]+$",
    re.I,
)
GENERIC_HEADER_LINE_RE = re.compile(r"^(?:Created At|Completed At):\s*\S+\s*$")
TASK_START_RE = re.compile(r"^Tool is running as a background task with task id: (\S+)")
TASK_DONE_RE = re.compile(r"\[Message\][^\n]*\bsender=(\S+/task-[0-9a-zA-Z_-]+)")

WORKER_KIND_TAGS = {"auto": "汇报", "partial": "阶段汇报", "decision": "需要决策", "empty": "空回复", "error": "异常"}
WORKING_AGENT_STATUSES = ("working", "running", "busy", "thinking")

OK, FAILED, RETRY = "ok", "failed", "retry"
WAIT = object()


def _can_recover_from_stop_failure(meta, *, ev_name, kind, session_id, now):
    """仅当线程因 StopFailure 刚转 idle、同会话在 MAX_AGE_SEC 内补发非空最终 Stop 时放行补录。"""
    if not isinstance(meta, dict):
        return False
    if ev_name != "Stop" or kind != "auto":
        return False
    if meta.get("run_state") != "idle" or meta.get("last_idle_reason") != "stop_failure":
        return False
    try:
        last_idle_at = float(meta.get("last_idle_at") or 0)
    except (TypeError, ValueError):
        return False
    if last_idle_at <= 0:
        return False
    age = float(now) - last_idle_at
    if age < 0 or age > MAX_AGE_SEC:
        return False
    last_sid = str(meta.get("last_idle_session_id") or "").strip().lower()
    cur_sid = str(session_id or "").strip().lower()
    if last_sid and cur_sid and last_sid != cur_sid:
        return False
    return True


def _load_spool_batch(spool, names):
    batch = []
    for fn in names:
        fpath = os.path.join(spool, fn)
        try:
            with open(fpath, encoding="utf-8") as f:
                ev = json.load(f)
            batch.append((fn, fpath, ev, None))
        except (OSError, ValueError) as e:
            batch.append((fn, fpath, None, e))
    return batch


def _is_superseded_by_newer_stop(batch, cur_idx, ev, *, session_id="", pane_id="", now=None):
    """同批 spool 中若已存在同一 session/pane 的更晚正常 Stop（非错误、非子代理），则当前 StopFailure 已被取代。"""
    cur_sid = str(session_id or ev.get("session_id") or "").strip().lower()
    cur_pane = str(pane_id or ev.get("pane_id") or "").strip()
    if not cur_sid and not cur_pane:
        return False
    cur_ts = float(ev.get("ts") or 0)
    for other_idx, (_, _, other_ev, other_err) in enumerate(batch):
        if other_idx == cur_idx or other_err is not None or not isinstance(other_ev, dict):
            continue
        if other_ev.get("source") != "claude":
            continue
        if str(other_ev.get("agent_id") or "").strip():
            continue
        other_name = str(other_ev.get("event") or "Stop")
        other_kind = str(other_ev.get("kind") or "auto")
        if other_name != "Stop" or other_kind == "error":
            continue
        other_ts = float(other_ev.get("ts") or 0)
        if now is not None and other_ts and (now - other_ts) > MAX_AGE_SEC:
            continue
        if cur_ts > 0 and other_ts > 0:
            if other_ts < cur_ts or (other_ts == cur_ts and other_idx < cur_idx):
                continue
        elif other_idx < cur_idx:
            continue
        other_sid = str(other_ev.get("session_id") or "").strip().lower()
        other_pane = str(other_ev.get("pane_id") or "").strip()
        if cur_sid and other_sid:
            if cur_sid == other_sid:
                return True
        elif cur_pane and other_pane and cur_pane == other_pane:
            return True
    return False


def _log(msg):
    print(msg, flush=True)


reply_body = thread_store.reply_body


# ---------------------------------------------------------------- transcript 记录

def is_turn_end(rec):
    """无 tool_calls 的模型终态记录（正常回复、空正文或 ERROR 异常终止）。"""
    return (isinstance(rec, dict) and rec.get("source") == "MODEL"
            and rec.get("type") == "PLANNER_RESPONSE"
            and rec.get("status") in ("DONE", "ERROR")
            and not rec.get("tool_calls"))


def is_final_response(rec):
    return (is_turn_end(rec) and rec.get("status") == "DONE"
            and isinstance(rec.get("content"), str) and rec["content"].strip() != "")


def parse_ts(value):
    """created_at（UTC，结尾 Z）转 epoch 秒；解析不了返回 None。"""
    if not isinstance(value, str) or not value:
        return None
    try:
        dt = datetime.datetime.fromisoformat(value.replace("Z", "+00:00"))
    except ValueError:
        return None
    if dt.tzinfo is None:
        dt = dt.replace(tzinfo=datetime.timezone.utc)
    return dt.timestamp()


def transcript_paths(agy_home, cid):
    logs = os.path.join(agy_home, "brain", cid, ".system_generated", "logs")
    return os.path.join(logs, "transcript.jsonl"), os.path.join(logs, "transcript_full.jsonl")


def _same_record(a, b):
    return (isinstance(a, dict) and a.get("step_index") == b.get("step_index") and a.get("type") == b.get("type")
            and a.get("source") == b.get("source") and a.get("created_at") == b.get("created_at"))


def full_content(full_path, line_no, rec):
    """transcript_full.jsonl 里与 rec 是同一条的完整 content（两份文件逐行对齐，同一行号优先）。

    还没写到（或那份文件不存在）返回 None。step_index 会在重试时复用，所以还要比对 type 和 created_at。
    """
    try:
        f = open(full_path, "rb")
    except OSError:
        return None
    step = str(rec.get("step_index")).encode()
    match = None
    with f:
        for i, raw in enumerate(f):
            if not raw.endswith(b"\n"):
                break  # 最后一行还在写
            if i != line_no and step not in raw:
                continue
            try:
                cand = json.loads(raw)
            except ValueError:
                continue
            if not _same_record(cand, rec) or "content" in (cand.get("truncated_fields") or []):
                continue
            content = cand.get("content")
            if not isinstance(content, str):
                continue
            if i == line_no:
                return content
            match = content
    return match


def _eof(path):
    """文件末尾最后一个换行之后的位置和此前的行数；文件不存在时都是 0。"""
    try:
        with open(path, "rb") as f:
            data = f.read()
    except OSError:
        return 0, 0
    cut = data.rfind(b"\n") + 1
    return cut, data.count(b"\n", 0, cut)


# ---------------------------------------------------------------- Super 本轮绑定

def new_turn():
    """这一轮的绑定。trigger：触发本轮的输入点名的 Thread；use：本轮最后一次 panel use（"none" 即 --none）；
    open：这一轮还没回完；tasks：本轮起的后台任务（它们做完、agy 接着回的那条还算本轮）。"""
    return {"trigger": None, "use": None, "open": False, "tasks": [], "route_tools": []}


def _tid(num):
    return f"t{int(num):03d}"


def _norm_loaded_tid(val):
    if not isinstance(val, str):
        return val
    m = LEGACY_TID_RE.match(val)
    return _tid(m.group(1)) if m else val


def user_text(content):
    """USER_INPUT 的正文：去掉 agy 包的 <USER_REQUEST> 外壳和后面的 <ADDITIONAL_METADATA>。"""
    text = str(content or "").strip()
    if text.startswith("<USER_REQUEST>"):
        text = text[len("<USER_REQUEST>"):]
        end = text.find("</USER_REQUEST>")
        if end >= 0:
            text = text[:end]
    return text.strip()


def trigger_thread(content):
    """触发本轮的输入开头是【看板回复】tNNN 或【tNNN·阶段汇报|需要决策|汇报|空回复|异常|ready|waiting|blocked|failed】（兼容 th-NNN）时返回该 Thread。"""
    first = user_text(content).split("\n", 1)[0].strip()
    for rx in TRIGGER_RES:
        m = rx.match(first)
        if m:
            return _tid(m.group(1))
    return None


def trigger_worker(content):
    match = TRIGGER_RES[1].match(user_text(content))
    return match.group(2) if match else None


def use_receipt(text):
    """工具输出里 panel use 的回执：以最后一次为准，切换返回 tNNN，清空返回 "none"，没有返回 None。"""
    found = None
    for line in str(text or "").replace("\r", "").split("\n"):
        m = USE_SET_RE.match(line)
        if m:
            found = _tid(m.group(1))
        elif USE_NONE_RE.match(line):
            found = "none"
    return found


# Match direct shell invocations and the shell snippets recorded by Codex's
# exec tool. Route only from a matching tool call in the same turn.
PANEL_ROUTE_CMD_RE = re.compile(
    r"(?:^|[\s;|&`\"'])(?:[^\s;|&`\"']*/)?panel[ \t]+(?:use|new)(?=[ \t]|$)"
)


def is_panel_route_command(command):
    return isinstance(command, str) and bool(PANEL_ROUTE_CMD_RE.search(command.replace(r"\n", "\n")))


def set_route_from_output(turn, chunks):
    for chunk in chunks:
        receipt = use_receipt(chunk)
        if receipt:
            turn["use"] = receipt


def _is_claude_ignored_record(rec):
    return bool(
        rec.get("isSidechain")
        or rec.get("isMeta")
        or rec.get("agentId")
        or rec.get("isCompactSummary")
        or rec.get("isVisibleInTranscriptOnly")
    )


def transcript_records(path, anchor="", *, cutoff=None, claude_stop_ts=None):
    """Read the hook snapshot, allowing a timestamped Claude final to flush late."""
    limit = int(anchor.split(":")[1]) if re.fullmatch(r"sz:\d+(?::[^:]+)?", anchor) else None
    try:
        with open(path, "rb") as f:
            while limit is None or f.tell() < limit or claude_stop_ts:
                # Claude's interactive Stop may snapshot a partial final line.
                # Only finish this turn, never consume the next prompt.
                raw = f.readline(-1 if limit is None or claude_stop_ts else limit - f.tell())
                if not raw.endswith(b"\n"):
                    break
                try:
                    rec = json.loads(raw)
                except ValueError:
                    continue
                if isinstance(rec, dict):
                    if claude_stop_ts and limit is not None and f.tell() > limit:
                        if _is_claude_ignored_record(rec):
                            continue
                        if rec.get("type") == "user":
                            break
                        if rec.get("type") != "assistant":
                            continue
                        stamp = parse_ts(rec.get("timestamp"))
                        if stamp is None or stamp > claude_stop_ts:
                            break
                    if cutoff is not None:
                        stamp = parse_ts(rec.get("timestamp"))
                        if stamp is None or stamp > cutoff:
                            continue
                    yield rec
    except (OSError, TypeError):
        pass


def parsed_turn(turn, assistant_texts, fallback_text="", *, ready=True):
    turn["assistant_texts"] = assistant_texts
    return {
        "turn": turn,
        "tid": bound_thread(turn),
        "binding": describe_binding(turn),
        "text": reply_body(fallback_text) or reply_body("\n".join(assistant_texts)),
        "ready": ready,
    }


def bound_thread(turn):
    """本轮的最终回复该写进哪条 Thread；None 表示只留终端。"""
    use = turn.get("use")
    if use == "none":
        return None
    return use or turn.get("trigger")


def describe_binding(turn):
    if turn.get("use") == "none":
        return "本轮 panel use --none"
    if turn.get("use"):
        return f"本轮 panel use {turn['use']}"
    if turn.get("trigger"):
        return f"本轮由 {turn['trigger']} 触发"
    return "本轮没有绑定 Thread（终端直聊 / 巡检 / 外部渠道）"


def track(turn, rec, content):
    """按一条 transcript 记录推进 Super 本轮绑定（同一条记录重复喂也不会变）；content 是全文（截断时已补齐）。"""
    kind = rec.get("type")
    if kind == "USER_INPUT":
        turn.update(new_turn(), trigger=trigger_thread(content), worker_name=trigger_worker(content), open=True)
    elif kind == "PLANNER_RESPONSE":
        calls = rec.get("tool_calls") or []
        if not calls:
            turn["open"] = False
        turn["route_tools"] = [
            call.get("name") == "run_command"
            and is_panel_route_command((call.get("args") or {}).get("CommandLine"))
            for call in calls if isinstance(call, dict)
        ]
    elif kind == "GENERIC" and turn.get("open"):
        tools = turn.get("route_tools") or []
        if tools and tools.pop(0) and "Command output:" in str(content or ""):
            set_route_from_output(turn, (content,))
        if rec.get("status") == "RUNNING":
            body = _strip_generic_header(content)
            m = TASK_START_RE.match(body)
            if m and _valid_task_id(m.group(1)):
                tasks = [t for t in turn.get("tasks") or [] if t != m.group(1)]
                turn["tasks"] = (tasks + [m.group(1)])[-TASK_LIMIT:]
    elif kind == "SYSTEM_MESSAGE" and not turn.get("open"):
        senders = [m.group(1) for m in TASK_DONE_RE.finditer(str(content or ""))]
        if senders:
            # Only tasks started by the most recent turn may continue its route.
            known_tasks = set(turn.get("tasks") or [])
            if not set(senders).issubset(known_tasks):
                turn.update(new_turn())
            else:
                turn["tasks"] = [task for task in turn["tasks"] if task not in senders]
            turn["open"] = True


def _claude_tool_result_texts(blk):
    content = blk.get("content")
    if isinstance(content, str):
        return [content] if content else []
    if isinstance(content, list):
        out = []
        for sub in content:
            if isinstance(sub, dict) and sub.get("type") == "text" and isinstance(sub.get("text"), str):
                out.append(sub["text"])
            elif isinstance(sub, str):
                out.append(sub)
        return out
    return []


def parse_claude_super_turn(transcript_path, fallback_text="", *, anchor="", cutoff=None, match_reply=False,
                            stop_ts=None):
    """Recover only the main Claude turn visible to this completion hook."""
    turn = new_turn()
    assistant_texts = []
    route_calls = set()
    expected = reply_body(fallback_text) if match_reply else ""
    matching_turn = None

    def capture_match():
        if expected and assistant_texts and expected in (
            reply_body("\n".join(assistant_texts)), reply_body(assistant_texts[-1])
        ):
            return parsed_turn(turn, assistant_texts, fallback_text)
        return None

    for rec in transcript_records(transcript_path, anchor, cutoff=cutoff,
                                  claude_stop_ts=stop_ts if expected else None):
        if _is_claude_ignored_record(rec):
            continue
        rtype = rec.get("type")
        if rtype == "system" and rec.get("subtype") == "compact_boundary":
            meta = rec.get("compactMetadata")
            if isinstance(meta, dict) and meta.get("trigger") == "manual":
                matching_turn = capture_match()
                turn = new_turn()
                assistant_texts = []
                route_calls.clear()
            continue
        msg = rec.get("message")
        content = msg.get("content") if isinstance(msg, dict) else rec.get("content")
        blocks = [b for b in content if isinstance(b, dict)] if isinstance(content, list) else []
        if rtype == "user":
            results = [b for b in blocks if b.get("type") == "tool_result"]
            texts = [content] if isinstance(content, str) else [
                b["text"] for b in blocks if b.get("type") == "text" and isinstance(b.get("text"), str)
            ]
            user_input = "\n".join(text for text in texts if text.strip()).strip()
            # Claude Code may wrap an entire bracketed paste, including its
            # delivery header. Never search arbitrary prose for a thread ID.
            paste = re.fullmatch(r'<pasted_content id="([\w-]+)">(.*?)</pasted_content id="\1">',
                                 user_input, re.DOTALL)
            if paste:
                user_input = paste.group(2).strip()
            internal_input = user_input.startswith(("<system-reminder", "<task-notification", "<local-command"))
            if user_input and not internal_input:
                matching_turn = capture_match()
                # An earlier identical short answer is ambiguous while the
                # current turn's final line is still pending.
                if matching_turn and stop_ts:
                    stamp = parse_ts(rec.get("timestamp"))
                    if stamp is not None and stamp <= stop_ts:
                        matching_turn = None
                turn = new_turn()
                turn.update(trigger=trigger_thread(user_input), worker_name=trigger_worker(user_input), open=True)
                assistant_texts = []
                route_calls.clear()
            elif results:
                matched = [b for b in results if b.get("tool_use_id") in route_calls and not b.get("is_error")]
                for blk in results:
                    route_calls.discard(blk.get("tool_use_id"))
                for blk in matched:
                    set_route_from_output(turn, _claude_tool_result_texts(blk))
                result = rec.get("toolUseResult")
                if len(results) == 1 and matched and isinstance(result, dict):
                    set_route_from_output(turn, (result.get("stdout"),))
                assistant_texts = []
            elif internal_input and assistant_texts:
                # An autonomous wake-up following a reply must not inherit its route.
                matching_turn = capture_match()
                turn = new_turn()
                assistant_texts = []
                route_calls.clear()
        elif rtype == "assistant":
            if isinstance(content, str) and content.strip():
                assistant_texts.append(content)
            for blk in blocks:
                if blk.get("type") == "tool_use":
                    assistant_texts = []
                    args = blk.get("input")
                    if (blk.get("name") == "Bash" and isinstance(args, dict)
                            and blk.get("id") and is_panel_route_command(args.get("command"))):
                        route_calls.add(blk["id"])
                elif blk.get("type") == "text" and isinstance(blk.get("text"), str):
                    assistant_texts.append(blk["text"])
    if expected:
        return capture_match() or matching_turn or parsed_turn(new_turn(), [], fallback_text, ready=False)
    return parsed_turn(turn, assistant_texts, fallback_text)


CODEX_INJECTED_USER_PREFIXES = (
    "<environment_context", "<user_instructions", "<turn_aborted", "# AGENTS.md",
    "<skills_instructions", "<subagent_notification",
)


def codex_rollout_path(session_id):
    if not UUID_RE.fullmatch(session_id):
        return ""
    home = os.path.expanduser(os.environ.get("CODEX_HOME") or "~/.codex")
    matches = glob.glob(os.path.join(home, "sessions", "*", "*", "*", f"rollout-*{session_id}.jsonl"))
    return matches[0] if len(matches) == 1 else ""


def _codex_output_texts(output):
    """展开 Codex tool 输出：字符串/输入块列表；JSON 块里的 output 字段（转义换行）还原为原文。"""
    raw = []
    if isinstance(output, str):
        raw = [output]
    elif isinstance(output, list):
        for blk in output:
            if isinstance(blk, dict) and isinstance(blk.get("text"), str):
                raw.append(blk["text"])
            elif isinstance(blk, str):
                raw.append(blk)
    elif isinstance(output, dict):
        raw = [json.dumps(output, ensure_ascii=False)]
    out = []
    for txt in raw:
        out.append(txt)
        stripped = txt.strip()
        if stripped.startswith("{"):
            try:
                obj = json.loads(stripped)
            except ValueError:
                obj = None
            if isinstance(obj, dict):
                for key in ("output", "stdout", "aggregated_output"):
                    val = obj.get(key)
                    if isinstance(val, str) and val:
                        out.append(val)
    return out


def parse_codex_super_turn(transcript_path, *, anchor, records=None):
    """Resolve a completed rollout turn using only its own input and route receipts."""
    target = anchor[5:] if anchor.startswith("turn:") else ""
    if not target:
        return parsed_turn(new_turn(), [], ready=False)
    current = ""
    matched = False
    turn = new_turn()
    assistant_texts = []
    route_calls = set()
    for rec in records if records is not None else transcript_records(transcript_path, anchor):
        rtype = rec.get("type")
        item = rec.get("payload")
        if not isinstance(item, dict):
            continue
        itype = item.get("type")
        if rtype == "session_meta" and (
            item.get("agent_role") or item.get("parent_thread_id")
            or isinstance(item.get("source"), dict) and "subagent" in item["source"]
        ):
            return parsed_turn(new_turn(), [], "")
        if rtype == "turn_context" or (rtype == "event_msg" and itype == "task_started"):
            turn_id = str(item.get("turn_id") or "")
            if turn_id and turn_id != current:
                if matched:
                    break
                current = turn_id
                matched = current == target
                turn = new_turn()
                assistant_texts = []
                route_calls.clear()
            continue
        if not matched:
            continue
        if rtype == "event_msg" and itype == "task_complete" and item.get("turn_id") == target:
            return parsed_turn(turn, assistant_texts, item.get("last_agent_message") or "")
        if rtype != "response_item":
            continue
        if itype == "message":
            role = item.get("role")
            texts = [b["text"] for b in item.get("content") or []
                     if isinstance(b, dict) and isinstance(b.get("text"), str) and b["text"].strip()]
            if role == "user":
                joined = "\n".join(texts).strip()
                if not joined or joined.startswith(CODEX_INJECTED_USER_PREFIXES):
                    continue
                if not turn["open"]:
                    # Manual team report uses tNNN-name; automatic delivery uses tNNN·name.
                    joined = re.sub(r"^【(t\d+)-(?=[a-z])", r"【\1·", joined)
                    turn = new_turn()
                    turn.update(trigger=trigger_thread(joined), worker_name=trigger_worker(joined), open=True)
                    route_calls.clear()
                assistant_texts = []
            elif role == "assistant" and item.get("phase") != "commentary":
                assistant_texts.extend(texts)
        elif itype in ("function_call", "custom_tool_call", "local_shell_call"):
            assistant_texts = []
            call_id = item.get("call_id")
            content = item.get("input") or item.get("arguments")
            if itype == "function_call" and isinstance(content, str):
                try:
                    args = json.loads(content)
                except ValueError:
                    args = {}
                content = (args.get("cmd") or args.get("command")) if isinstance(args, dict) else None
            if (call_id and item.get("name") in ("exec", "exec_command", "shell", "shell_command")
                    and is_panel_route_command(content)):
                route_calls.add(call_id)
        elif itype in ("function_call_output", "custom_tool_call_output", "local_shell_call_output"):
            call_id = item.get("call_id")
            if call_id in route_calls:
                route_calls.remove(call_id)
                set_route_from_output(turn, _codex_output_texts(item.get("output")))
            assistant_texts = []
    return parsed_turn(new_turn(), [], ready=False)


# ---------------------------------------------------------------- 后台任务辅助（Super Stage 1 使用）

def _strip_generic_header(text):
    """去掉 AGY GENERIC 记录开头的 Created At / Completed At 元数据行，返回工具原始输出正文。"""
    lines = str(text or "").replace("\r\n", "\n").replace("\r", "\n").split("\n")
    i = 0
    while i < len(lines) and (not lines[i].strip() or GENERIC_HEADER_LINE_RE.match(lines[i])):
        i += 1
    return "\n".join(lines[i:])


def _valid_task_id(tid, cid=None):
    """校验后台任务 ID 合法性（且给了 cid 时必须归属该会话，杜绝日志/文件内容误注幽灵任务）。"""
    if not isinstance(tid, str):
        return False
    m = VALID_TASK_ID_RE.match(tid)
    if not m:
        return False
    if cid and m.group(1).lower() != str(cid).lower():
        return False
    return True


# ---------------------------------------------------------------- 进程与模块加载

def _proc_identity(pid):
    """跨平台进程身份标识（Linux: linux:<pid>:<ticks>；macOS: darwin:<pid>:<lstart>），防 PID 复用。"""
    return proc_compat.proc_identity_token(pid)


def _proc_start(pid):
    """跨平台进程启动时间（float epoch 秒），进程不在返回 None。"""
    return proc_compat.proc_start_time(pid)


def load_team(team_bin=None):
    path = os.path.abspath(team_bin or os.environ.get("SUPER_TEAM_BIN") or DEFAULT_TEAM_BIN)
    loader = importlib.machinery.SourceFileLoader("super_team_for_trajectory_sync", path)
    spec = importlib.util.spec_from_loader(loader.name, loader)
    mod = importlib.util.module_from_spec(spec)
    loader.exec_module(mod)
    return mod


_PANEL_MODS = {}


def _looks_non_python_script(path):
    try:
        with open(path, "rb") as f:
            first = f.readline(256)
    except OSError:
        return False
    return first.startswith(b"#!") and b"python" not in first.lower()


def load_panel(panel_path=None):
    """按路径加载并缓存 bin/panel 模块，确保自定义 --panel 生效；非 Python 包装脚本安全回退默认 panel。"""
    default_abs = os.path.abspath(DEFAULT_PANEL)
    path = os.path.abspath(panel_path or DEFAULT_PANEL)
    mod = _PANEL_MODS.get(path)
    if mod is not None:
        return mod
    if path != default_abs and _looks_non_python_script(path):
        return load_panel(default_abs)
    try:
        key = hashlib.sha1(path.encode("utf-8")).hexdigest()[:8]
        loader = importlib.machinery.SourceFileLoader(f"super_panel_for_trajectory_sync_{key}", path)
        spec = importlib.util.spec_from_loader(loader.name, loader)
        mod = importlib.util.module_from_spec(spec)
        loader.exec_module(mod)
        if not hasattr(mod, "read_store_unlocked") or not hasattr(mod, "store_lock"):
            raise AttributeError("not a panel module")
    except (OSError, SyntaxError, UnicodeDecodeError, AttributeError):
        if path != default_abs:
            return load_panel(default_abs)
        raise
    _PANEL_MODS[path] = mod
    return mod


# ---------------------------------------------------------------- 进度文件

def load_state(path, log=_log):
    data = {}
    try:
        with open(path, encoding="utf-8") as f:
            data = json.load(f)
    except FileNotFoundError:
        pass
    except (OSError, ValueError) as e:
        bad = f"{path}.bad-{time.strftime('%Y%m%d-%H%M%S')}"
        try:
            os.replace(path, bad)
        except OSError:
            bad = "（无法备份）"
        log(f"warning: 进度文件读不了（{e}），已移到 {bad}；当前会话从文件末尾重新开始")
        data = {}
    if not isinstance(data, dict):
        data = {}
    convs = data.get("conversations")
    convs = {k: v for k, v in convs.items() if isinstance(v, dict)} if isinstance(convs, dict) else {}
    for conv in convs.values():
        conv["offset"] = int(conv.get("offset") or 0)
        conv["lines"] = int(conv.get("lines") or 0)
        turn = conv.get("turn")
        if isinstance(turn, dict):  # 坏了就丢掉，下一轮从 transcript 重建
            fresh = new_turn()
            fresh.update({k: _norm_loaded_tid(turn.get(k)) for k in ("trigger", "use") if isinstance(turn.get(k), str)})
            if thread_store.WORKER_NAME_RE.fullmatch(str(turn.get("worker_name") or "")):
                fresh["worker_name"] = turn["worker_name"]
            fresh["open"] = turn.get("open") is True
            fresh["route_tools"] = [item is True for item in (turn.get("route_tools") or [])]
            fresh["tasks"] = [t for t in turn.get("tasks") or [] if isinstance(t, str)][-TASK_LIMIT:]
            conv["turn"] = fresh
        else:
            conv.pop("turn", None)
    deliveries_raw = data.get("pending_deliveries")
    deliveries = [
        d for d in (deliveries_raw or [])
        if isinstance(d, dict) and isinstance(d.get("tid"), str) and isinstance(d.get("key"), str)
    ] if isinstance(deliveries_raw, list) else []
    seen = [k for k in (data.get("seen") or []) if isinstance(k, str)][-SEEN_LIMIT:]
    return {
        "version": 1,
        "conversations": convs,
        "pending_deliveries": deliveries,
        "seen": seen,
    }


def save_state(path, state):
    convs = state["conversations"]
    if len(convs) > CONV_LIMIT:
        keep = sorted(convs, key=lambda k: convs[k].get("touched") or 0, reverse=True)[:CONV_LIMIT]
        state["conversations"] = {k: convs[k] for k in keep}
    state["seen"] = state["seen"][-SEEN_LIMIT:]
    os.makedirs(os.path.dirname(path) or ".", exist_ok=True)
    tmp = f"{path}.tmp"
    with open(tmp, "w", encoding="utf-8") as f:
        json.dump(state, f, ensure_ascii=False, indent=1)
        f.write("\n")
    os.replace(tmp, path)


def acquire_lock(path):
    os.makedirs(os.path.dirname(path) or ".", exist_ok=True)
    fd = os.open(path, os.O_RDWR | os.O_CREAT, 0o600)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except OSError:
        os.close(fd)
        return None
    return fd


# ---------------------------------------------------------------- 同步器

class PanelWriter:
    def __init__(self, panel=DEFAULT_PANEL, dry_run=False, log=_log):
        self.panel = panel
        self.dry_run = dry_run
        self.log = log

    def _post(self, tid, body, step, why, turn=None):
        """整条回复追加到 tid；--hand-back 让 panel 在同一把锁里看 run_state，窗口不在跑就去掉「进行中」。"""
        cmd = [self.panel, "note", tid, "--stdin", "--hand-back"]
        if turn and turn.get("codex_turn"):
            cmd.extend(["--codex-turn", *turn["codex_turn"]])
        if turn and turn.get("trigger") == tid and turn.get("worker_name"):
            cmd.extend(["--sender", "worker:" + turn["worker_name"]])
        return self._run_panel(cmd, body, tid, f"step {step} 整条回复，{why}")

    def _run_panel(self, cmd, body, what, where):
        if self.dry_run:
            self.log(f"[dry-run] 会写入 {what}（{where}，{len(body)} 字）")
            return OK
        try:
            p = subprocess.run(cmd, input=body, capture_output=True, text=True, timeout=POST_TIMEOUT)
        except subprocess.TimeoutExpired:
            self.log(f"error: 写入 {what}（{where}）超时，可能已经写入，不再重试")
            return FAILED
        except OSError as e:
            self.log(f"error: 调不起 panel（{e}），稍后重试")
            return RETRY
        out = f"{p.stdout}\n{p.stderr}".strip()
        if p.returncode == 0:
            receipt = (p.stdout or "").strip().split("\n")[0]
            self.log(f"已写入 {what}（{where}，{len(body)} 字）" + (f"：{receipt}" if receipt else ""))
            return OK
        if "未找到 Thread" in out:
            self.log(f"error: 看板里没有 {what.split()[0]}，{where} 跳过")
            return FAILED
        self.log(f"error: 写入 {what}（{where}）失败：{out[-200:]}")
        return RETRY


class Syncer(PanelWriter):
    def __init__(self, state_path=DEFAULT_STATE, panel=DEFAULT_PANEL, agy_home=DEFAULT_AGY_HOME,
                 dry_run=False, conversation=None, team=None, log=_log, clock=time.time,
                 threads_file=None, threads_dir=None, events_dir=None, super_events_dir=None,
                 prompt_lock=None, claude_home=None,
                 stop_failure_settle_sec=STOP_FAILURE_SETTLE_SEC):
        super().__init__(panel, dry_run, log)
        self.state_path = state_path
        self.agy_home = agy_home
        self.fixed = conversation.lower() if conversation else None
        self._team = team
        self._threads_file = threads_file
        self._threads_dir = threads_dir
        self._events_dir = events_dir
        self._super_events_dir = super_events_dir
        self._prompt_lock = prompt_lock
        self._claude_home = claude_home
        self.stop_failure_settle_sec = (
            STOP_FAILURE_SETTLE_SEC if stop_failure_settle_sec is None else float(stop_failure_settle_sec)
        )
        self.clock = clock
        self.state = load_state(state_path, log)
        self.seen_set = set(self.state["seen"])
        self.started_at = clock()
        self.first_found = True   # 守护启动后还没找到过 Super 会话
        self.current = None       # 正在跟的 Super 会话
        self.pid = self.pid_token = self.pid_start = None
        self.confirmed_at = 0.0
        self.next_lookup = 0.0
        self.idle_reason = None
        self.full_wait = {}       # (会话, 行号) -> 开始等 transcript_full 的时间
        self.attempts = {}        # 去重键 -> 写入失败次数
        self.deliver_wait = (None, 0.0)  # (上次等待原因, 上次打日志时间)
        self.deliver_wait_by_target = {} # super_name -> (上次等待原因, 上次打日志时间)
        self._super_trackers = {}        # super_name -> {current, pid, pid_token, pid_start, confirmed_at, idle_reason}
        self._cfg_cache_key = None
        self._cfg_cache_val = None
        self._board_cache_key = None     # (path, st_mtime_ns, st_size, st_ino)
        self._board_cache_threads = []
        self.dirty = False

    def team(self):
        if self._team is None:
            self._team = load_team()
        return self._team

    def _panel_mod(self):
        return load_panel(self.panel)

    def _board_path(self):
        return self._threads_file or os.environ.get("SUPER_THREADS_FILE") or DEFAULT_THREADS_FILE

    def _threads_root(self):
        return thread_store.threads_root_for(data_path=self._board_path(), threads_dir=self._threads_dir)

    def _spool_dir(self):
        if self._events_dir:
            return self._events_dir
        env_dir = os.environ.get("SUPER_THREAD_EVENTS_DIR")
        if env_dir:
            return env_dir
        sp = os.path.abspath(self.state_path)
        if sp != os.path.abspath(DEFAULT_STATE):
            return os.path.join(os.path.dirname(sp), "thread-events")
        return DEFAULT_EVENTS_DIR

    def _super_spool_dir(self):
        if self._super_events_dir:
            return self._super_events_dir
        env_dir = (os.environ.get("SUPER_SUPER_EVENTS_DIR") or "").strip()
        if env_dir:
            return os.path.abspath(os.path.expanduser(env_dir))
        sp = os.path.abspath(self.state_path)
        if sp != os.path.abspath(DEFAULT_STATE):
            return os.path.join(os.path.dirname(sp), "super-events")
        return DEFAULT_SUPER_EVENTS_DIR

    def _super_home(self):
        bp = os.path.abspath(self._board_path())
        parent = os.path.dirname(bp)
        if os.path.basename(parent) == "state":
            return os.path.dirname(parent)
        return super_config.get_super_home()

    def _load_cfg(self):
        home = self._super_home()
        cfg_path = os.path.join(home, "super.json")
        try:
            st = os.stat(cfg_path)
            key = (cfg_path, st.st_mtime_ns, st.st_size, st.st_ino)
        except OSError:
            key = (cfg_path, None)
        if key == self._cfg_cache_key and self._cfg_cache_val is not None:
            return self._cfg_cache_val
        cfg = super_config.load_config(home)
        self._cfg_cache_key = key
        self._cfg_cache_val = cfg
        return cfg

    def _super_names(self):
        cfg = self._load_cfg()
        names = list(super_config.all_super_names(cfg))
        if SUPER_AGENT_NAME and SUPER_AGENT_NAME not in names:
            names.insert(0, SUPER_AGENT_NAME)
        return tuple(names)

    def _prompt_lock_path(self, super_name=None):
        cfg = self._load_cfg()
        is_primary = super_config._is_primary_super(super_name, super_home=self._super_home(), cfg=cfg)
        if self._prompt_lock:
            base = self._prompt_lock
        else:
            env_lock = os.environ.get("SUPER_PROMPT_LOCK") or os.environ.get("PANEL_PROMPT_LOCK_FILE")
            if env_lock:
                base = env_lock
            else:
                sp = os.path.abspath(self.state_path)
                if sp != os.path.abspath(DEFAULT_STATE):
                    base = os.path.join(os.path.dirname(sp), "super-prompt.lock")
                else:
                    base = DEFAULT_PROMPT_LOCK
        if is_primary:
            return base
        return super_config._suffixed_path(base, str(super_name).strip())

    # ---- 找 super 的会话

    def _idle(self, reason, super_name=None):
        if super_name is None or super_name == SUPER_AGENT_NAME:
            if reason != self.idle_reason:
                self.log(f"等待：{reason}")
                self.idle_reason = reason
            self.current = None
            return
        tr = self._super_trackers.setdefault(super_name, {})
        if reason != tr.get("idle_reason"):
            self.log(f"等待：{reason}")
            tr["idle_reason"] = reason
        tr["current"] = None

    @staticmethod
    def _read_super_session_for(team_mod, super_name):
        fn = getattr(team_mod, "read_super_session_info", None)
        if not callable(fn):
            return {}
        try:
            return fn(super_name=super_name) or {}
        except TypeError:
            return fn() or {}

    @staticmethod
    def _capture_super_session_for(team_mod, pane, *, kind, via, super_name):
        fn = getattr(team_mod, "capture_super_session", None)
        if not callable(fn):
            return None
        try:
            return fn(pane, kind=kind, via=via, super_name=super_name)
        except TypeError:
            return fn(pane, kind=kind, via=via)

    def _lookup_agent(self, t, sname, agent):
        if not agent:
            return None, f"没有名为 {sname} 的 pane"
        if agent.get("agent") == "claude":
            return None, f"{sname} 运行在 claude，改由 Claude Stop Hook 同步"
        if agent.get("agent") == "codex":
            pane = agent.get("pane_id")
            if pane and not self.dry_run:
                info = self._read_super_session_for(t, sname)
                if info.get("kind") != "codex" or info.get("pane_id") != pane:
                    self._capture_super_session_for(t, pane, kind="codex", via="sync", super_name=sname)
            return None, f"{sname} 运行在 codex，由项目 Stop Hook 同步"
        if agent.get("agent") != "agy":
            return None, f"{sname} 不是 agy（{agent.get('agent') or '未知'}），不跟踪"
        proc = t._find_pane_agent_proc(agent.get("pane_id"), "agy")
        pid = (proc or {}).get("pid")
        if not pid:
            return None, f"{sname} pane 里没有 agy 进程"
        cid = t._agy_session_from_pid(pid) or t._session_id_from_argv(
            proc.get("argv"), ("--conversation", "--resume", "-r"))
        if not cid:
            return None, f"{sname} 的 agy 还没打开会话"
        return (int(pid), cid.lower()), ""

    def _lookup(self):
        t = self.team()
        herdr_error = getattr(t, "HerdrError", RuntimeError)
        try:
            agent = t.live_agents().get(SUPER_AGENT_NAME)
        except (herdr_error, OSError, ValueError, KeyError, TypeError) as e:
            return None, f"herdr 暂时不可用（{e}）"
        return self._lookup_agent(t, SUPER_AGENT_NAME, agent)

    def discover(self, now):
        """返回 (会话 ID, agy 进程启动时间)，找不到返回 None。"""
        if self.fixed:
            return self.fixed, None
        # 认得的 agy 进程还活着：直接读它的打开文件，不打扰 herdr；每 CONFIRM_SEC 复核一次。
        cur_token = _proc_identity(self.pid) if self.pid else None
        alive = bool(self.pid) and cur_token is not None and cur_token == self.pid_token
        if alive and now - self.confirmed_at < CONFIRM_SEC:
            cid = self.team()._agy_session_from_pid(self.pid)
            if cid:
                return cid.lower(), self.pid_start
        if now < self.next_lookup:
            return None
        found, why = self._lookup()
        if not found:
            self.pid = self.pid_token = self.pid_start = None
            self.next_lookup = now + RETRY_SEC
            self._idle(why)
            return None
        pid, cid = found
        token = _proc_identity(pid)
        if pid != self.pid or token != self.pid_token:
            self.pid, self.pid_token, self.pid_start = pid, token, _proc_start(pid)
        self.confirmed_at = now
        self.next_lookup = 0.0
        self.idle_reason = None
        return cid, self.pid_start

    def _discover_all(self, now):
        """发现全部已配置 Super 的活跃 AGY 会话，同时自动捕获所有 Codex Super 的会话。"""
        if self.fixed:
            return [(SUPER_AGENT_NAME, self.fixed, None)]
        names = self._super_names()
        if len(names) == 1 and names[0] == SUPER_AGENT_NAME:
            found = self.discover(now)
            return [(SUPER_AGENT_NAME, found[0], found[1])] if found else []

        results = []
        need_lookup = []
        t = self.team()
        for sname in names:
            tr = self._super_trackers.setdefault(sname, {
                "current": None, "pid": None, "pid_token": None, "pid_start": None,
                "confirmed_at": 0.0, "next_lookup": 0.0, "idle_reason": None,
            })
            pid = tr.get("pid")
            cur_token = _proc_identity(pid) if pid else None
            alive = bool(pid) and cur_token is not None and cur_token == tr.get("pid_token")
            if alive and now - float(tr.get("confirmed_at") or 0.0) < CONFIRM_SEC:
                cid = t._agy_session_from_pid(pid)
                if cid:
                    results.append((sname, cid.lower(), tr.get("pid_start")))
                    continue
            if now >= float(tr.get("next_lookup") or 0.0):
                need_lookup.append(sname)

        if not need_lookup:
            return results

        herdr_error = getattr(t, "HerdrError", RuntimeError)
        try:
            agents = t.live_agents()
        except (herdr_error, OSError, ValueError, KeyError, TypeError) as e:
            why = f"herdr 暂时不可用（{e}）"
            for sname in need_lookup:
                tr = self._super_trackers[sname]
                tr["pid"] = tr["pid_token"] = tr["pid_start"] = None
                tr["next_lookup"] = now + RETRY_SEC
                self._idle(why, super_name=sname)
            return results

        for sname in need_lookup:
            tr = self._super_trackers[sname]
            found, why = self._lookup_agent(t, sname, agents.get(sname))
            if not found:
                tr["pid"] = tr["pid_token"] = tr["pid_start"] = None
                tr["next_lookup"] = now + RETRY_SEC
                self._idle(why, super_name=sname)
                continue
            pid, cid = found
            token = _proc_identity(pid)
            if pid != tr.get("pid") or token != tr.get("pid_token"):
                tr["pid"], tr["pid_token"], tr["pid_start"] = pid, token, _proc_start(pid)
            tr["confirmed_at"] = now
            tr["next_lookup"] = 0.0
            tr["idle_reason"] = None
            results.append((sname, cid, tr.get("pid_start")))
        return results

    def _start(self, cid, proc_start):
        """为没记录过的 Super 会话定起点。"""
        path, _ = transcript_paths(self.agy_home, cid)
        watch_from = max(self.started_at, proc_start or 0)
        if self.first_found and (proc_start is None or proc_start <= self.started_at):
            offset, lines = _eof(path)
            conv = {"offset": offset, "lines": lines}
            self.log(f"开始跟踪 {cid}：从文件末尾（第 {lines} 行之后）开始，历史不回放")
        else:
            conv = {"offset": 0, "lines": 0, "min_ts": watch_from - SLACK_SEC}
            since = time.strftime("%H:%M:%S", time.localtime(watch_from))
            self.log(f"开始跟踪 {cid}：运行中出现的会话，只补 {since} 之后的回复")
        self.state["conversations"][cid] = conv
        self.dirty = True
        return conv

    # ---- 主循环一轮（Stage 1 → Stage 2 → Stage 3，全非阻塞）

    def tick(self):
        now = self.clock()
        posted = self._tick_super(now)
        self._tick_workers(now)
        self._reap_done_workers()
        self._tick_deliveries(now)
        if self.dirty:
            self._save()
        return posted

    def _tick_super(self, now):
        posted = 0
        seen_cids = set()
        for sname, cid, proc_start in self._discover_all(now):
            if cid in seen_cids:
                continue
            seen_cids.add(cid)
            conv = self.state["conversations"].get(cid)
            tr = self._super_trackers.get(sname)
            prev_cur = self.current if sname == SUPER_AGENT_NAME and tr is None else (tr or {}).get("current")
            if conv is None:
                conv = self._start(cid, proc_start)
            elif cid != prev_cur:
                self.log(f"继续跟踪 {cid}：从上次的位置（第 {conv['lines']} 行之后）接着读")
            if "turn" not in conv:
                self._rebuild(cid, conv)
            self.first_found = False
            if sname == SUPER_AGENT_NAME:
                self.current = cid
            if tr is not None:
                tr["current"] = cid
            conv["touched"] = now
            posted += self._read(cid, conv, now)
        posted += self._tick_claude_super(now)
        return posted

    def _resolve_claude_transcript(self, ev):
        tpath = str(ev.get("transcript_path") or "").strip()
        if tpath:
            expanded = os.path.abspath(os.path.expanduser(tpath))
            if os.path.isfile(expanded):
                return expanded
        sid = str(ev.get("session_id") or "").strip().lower()
        if not sid or not UUID_RE.match(sid):
            return None
        chome = self._claude_home or super_config.claude_home()
        proj_root = os.path.join(chome, "projects")
        if not os.path.isdir(proj_root):
            return None
        try:
            for entry in sorted(os.listdir(proj_root)):
                cand = os.path.join(proj_root, entry, f"{sid}.jsonl")
                if os.path.isfile(cand):
                    return cand
        except OSError:
            return None
        return None

    def _is_claude_agent_still_working(
        self,
        *,
        tid="",
        agent_name="",
        pane_id="",
        transcript_path="",
        ev_ts=0.0,
        anchor="",
    ):
        """检测主线程 Claude 是否仍在运行或持续产出（Herdr 活跃状态 + transcript 增长/mtime 推进）。"""
        # Check 1: Herdr live agent status
        try:
            agents = self.team().live_agents()
        except Exception:
            agents = None
        if isinstance(agents, dict):
            matched = None
            aname = str(agent_name or "").strip()
            if aname and isinstance(agents.get(aname), dict):
                matched = agents[aname]
            if matched is None and tid:
                norm_tid = str(tid).strip()
                cand_names = [norm_tid, *thread_store.thread_id_candidates(norm_tid)]
                for cname in cand_names:
                    if cname and isinstance(agents.get(cname), dict):
                        matched = agents[cname]
                        break
            pid = str(pane_id or "").strip()
            if matched is None and pid:
                for info in agents.values():
                    if isinstance(info, dict) and str(info.get("pane_id") or "").strip() == pid:
                        matched = info
                        break
            if matched is not None:
                st_str = str(matched.get("agent_status") or "").strip().lower()
                if st_str in WORKING_AGENT_STATUSES:
                    return True

        # Check 2: Transcript activity
        tpath = str(transcript_path or "").strip()
        if tpath and os.path.isfile(tpath):
            try:
                st = os.stat(tpath)
            except OSError:
                st = None
            if st is not None:
                try:
                    ev_ts_f = float(ev_ts or 0)
                except (TypeError, ValueError):
                    ev_ts_f = 0.0
                if ev_ts_f > 0 and st.st_mtime > ev_ts_f + 1.0:
                    return True
                anc = str(anchor or "").strip()
                if anc.startswith("sz:"):
                    parts = anc.split(":")
                    if len(parts) >= 2:
                        try:
                            anchor_sz = int(parts[1])
                        except ValueError:
                            anchor_sz = None
                        if anchor_sz is not None and st.st_size > anchor_sz:
                            return True
        return False

    def _tick_claude_super(self, now):
        spool = self._super_spool_dir()
        if not os.path.isdir(spool):
            return 0
        try:
            names = sorted(fn for fn in os.listdir(spool) if fn.endswith(".json") and not fn.startswith("."))
        except OSError:
            return 0
        if not names:
            return 0
        batch = _load_spool_batch(spool, names)
        posted = 0
        for idx, (fn, fpath, ev, load_err) in enumerate(batch):
            if load_err is not None:
                self.log(f"warning: 读取 Claude Super spool 事件 {fn} 失败（{load_err}），移走跳过")
                if not self.dry_run:
                    try:
                        os.replace(fpath, f"{fpath}.bad")
                    except OSError:
                        pass
                continue
            ev_source = str(ev.get("source") or "").strip().lower() if isinstance(ev, dict) else ""
            if not isinstance(ev, dict) or ev_source != "claude":
                if not self.dry_run:
                    self._unlink_quiet(fpath)
                continue
            src_label = "Claude"
            agent_id = str(ev.get("agent_id") or "").strip()
            if agent_id:
                self.log(f"跳过 {src_label} Super spool 事件 {fn}：子代理事件（agent_id={agent_id}）")
                if not self.dry_run:
                    self._unlink_quiet(fpath)
                continue
            ev_ts = float(ev.get("ts") or 0)
            if ev_ts and now - ev_ts > MAX_AGE_SEC:
                self.log(f"warning: {src_label} Super spool 事件 {fn} 已超过 {MAX_AGE_SEC // 3600} 小时，丢弃")
                if not self.dry_run:
                    self._unlink_quiet(fpath)
                continue

            ev_name = str(ev.get("event") or "Stop")
            if ev_name == "Stop" and (ev.get("background_tasks") or ev.get("session_crons")):
                self.log(f"{src_label} Super：仍有后台任务/定时唤醒，跳过中间暂停回复")
                if not self.dry_run:
                    self._unlink_quiet(fpath)
                continue

            anchor = str(ev.get("anchor") or fn)
            sid = str(ev.get("session_id") or "").strip().lower()
            pane_id = str(ev.get("pane_id") or "").strip()
            is_stop_failure = (ev_name == "StopFailure" or str(ev.get("kind") or "") == "error")
            if is_stop_failure:
                if _is_superseded_by_newer_stop(batch, idx, ev, session_id=sid, pane_id=pane_id, now=now):
                    self.log(f"忽略已被后续 Stop 取代的 Claude Super StopFailure 事件 {fn}")
                    if not self.dry_run:
                        self._unlink_quiet(fpath)
                    continue
                if ev_ts > 0 and self.stop_failure_settle_sec > 0 and (now - ev_ts) < self.stop_failure_settle_sec:
                    continue
                tpath = self._resolve_claude_transcript(ev)
                ev_super = str(ev.get("super_name") or "").strip() or SUPER_AGENT_NAME
                if self._is_claude_agent_still_working(
                    agent_name=ev_super,
                    pane_id=pane_id,
                    transcript_path=tpath,
                    ev_ts=ev_ts,
                    anchor=anchor,
                ):
                    self.log(f"忽略非终态 Claude Super StopFailure 事件 {fn}：{ev_super} 仍在运行或持续产出")
                    if not self.dry_run:
                        self._unlink_quiet(fpath)
                    continue
            else:
                tpath = self._resolve_claude_transcript(ev)
            cutoff = None if anchor.startswith("sz:") else ev_ts
            parsed = parse_claude_super_turn(
                tpath, fallback_text=ev.get("text") or "", anchor=anchor, cutoff=cutoff,
                match_reply=not is_stop_failure, stop_ts=ev_ts,
            )
            if not parsed["ready"] and ev_ts and now - ev_ts < CLAUDE_FLUSH_SEC:
                continue
            if not parsed["ready"]:
                self.log("warning: Claude Super Stop 正文未匹配到本轮会话记录，不推断卡片")

            tid = parsed["tid"]
            binding = parsed["binding"]
            body = parsed["text"]
            ev_kind = str(ev.get("kind") or ("error" if ev_name == "StopFailure" else ("auto" if body else "empty")))
            is_error = (ev_name == "StopFailure" or ev_kind == "error")
            is_fallback = (is_error or body == "")

            if not tid:
                if is_fallback:
                    self.log(f"warning: {src_label} Super 返回空正文/异常（event={ev_name}），{binding}，不写看板")
                else:
                    self.log(f"{src_label} Super：{binding}，这条回复只留终端")
                if not self.dry_run:
                    self._unlink_quiet(fpath)
                continue

            sid_or_pane = str(ev.get("session_id") or ev.get("pane_id") or "")
            err = str(ev.get("error") or "").strip()
            err_details = str(ev.get("error_details") or "").strip()

            if is_fallback:
                if is_error:
                    post_body = f"{body}\n\n{SUPER_ERROR_SUFFIX}" if body else SUPER_ERROR_FALLBACK
                else:
                    post_body = SUPER_EMPTY_FALLBACK
                why = f"空回复兜底（{src_label} {ev_name}" + (f": {err}" if err else "") + f"），{binding}"
                digest = hashlib.sha1(f"{ev_name}\n{err}\n{err_details}\n{body}".encode("utf-8")).hexdigest()[:12]
                key = f"s:{ev_source}|{sid_or_pane}|{anchor}|{digest}|empty"
                self.log(f"warning: {src_label} Super 返回空正文/异常（event={ev_name}，{tid}，{binding}），写入兜底提示并释放进行中")
            else:
                post_body = body
                why = binding
                digest = hashlib.sha1(f"{ev_name}\n{body}".encode("utf-8")).hexdigest()[:12]
                key = f"s:{ev_source}|{sid_or_pane}|{anchor}|{digest}"

            if key in self.seen_set:
                if not self.dry_run:
                    self._unlink_quiet(fpath)
                continue

            result = self._post(tid, post_body, f"{ev_source}:{anchor[:24]}", why, parsed.get("turn"))
            if result == RETRY:
                self.attempts[key] = self.attempts.get(key, 0) + 1
                if self.attempts[key] < POST_RETRIES:
                    break
                self.log(f"error: {tid}（{src_label} Super {anchor[:24]} 整条回复）连续 {POST_RETRIES} 次写不进去，放弃")
            self.attempts.pop(key, None)
            if not self.dry_run:
                self._mark(key)
                self._unlink_quiet(fpath)
            posted += int(result == OK)
        return posted

    def _read(self, cid, conv, now):
        path, full_path = transcript_paths(self.agy_home, cid)
        try:
            f = open(path, "rb")
        except OSError:
            return 0
        with f:
            st = os.fstat(f.fileno())
            if conv.get("ino") not in (None, st.st_ino) or st.st_size < conv["offset"]:
                floor = conv.get("last_ts") or (now - SLACK_SEC)
                self.log(f"warning: {cid} 的 transcript 被替换或截短，从头重读，只认 "
                         f"{time.strftime('%H:%M:%S', time.localtime(floor))} 之后的回复")
                conv.update(offset=0, lines=0, min_ts=max(floor, conv.get("min_ts") or 0), turn=new_turn())
                self.dirty = True
            if conv.get("ino") != st.st_ino:
                conv["ino"] = st.st_ino
                self.dirty = True
            if st.st_size <= conv["offset"]:
                return 0
            f.seek(conv["offset"])
            data = f.read()
        posted = 0
        pos = 0
        while True:
            nl = data.find(b"\n", pos)
            if nl < 0:
                break  # 最后一行还没写完
            raw = data[pos:nl]
            verdict = self._handle(cid, conv, raw, full_path, now)
            if verdict is WAIT:
                break
            posted += verdict
            pos = nl + 1
            conv["offset"] += len(raw) + 1
            conv["lines"] += 1
            self.dirty = True
        return posted

    def _rebuild(self, cid, conv):
        """进度文件里没有本轮绑定（首次见到、老版本升级）：从已读位置往回找到本轮的输入，把绑定重放一遍，只认不写。"""
        turn = new_turn()
        conv["turn"] = turn
        self.dirty = True
        end = conv.get("offset") or 0
        path, full_path = transcript_paths(self.agy_home, cid)
        lines = []
        if end > 0:
            try:
                with open(path, "rb") as f:
                    lines = f.read(end).split(b"\n")[:-1]
            except OSError:
                lines = []
        start = None
        for i in range(len(lines) - 1, -1, -1):
            if b"USER_INPUT" not in lines[i]:
                continue
            try:
                rec = json.loads(lines[i])
            except ValueError:
                continue
            if isinstance(rec, dict) and rec.get("type") == "USER_INPUT":
                start = i
                break
        if start is None:
            if lines:
                self.log(f"恢复本轮上下文：{cid} 已读部分里没有用户输入，{describe_binding(turn)}")
            return
        for i in range(start, len(lines)):
            try:
                rec = json.loads(lines[i])
            except ValueError:
                continue
            if isinstance(rec, dict):
                content = self._content(cid, i, rec, full_path, 0.0, wait=False, want_sys_msg=True)
                track(turn, rec, content)
        self.log(f"恢复本轮上下文：{cid} 第 {start + 1} 行的输入起，{describe_binding(turn)}"
                 f"{'，这一轮还没回完' if turn['open'] else ''}")

    def _content(self, cid, line_no, rec, full_path, now, wait=True, want_generic_cmd=True, want_sys_msg=False):
        """这条记录要用的全文：终态回复、命令输出或含 [Message] 的系统消息被截断时，从 transcript_full 的同一条补齐。

        还没写到时返回 WAIT（最多等 FULL_WAIT_SEC）；wait=False 或等太久就用截断的。
        """
        content = rec.get("content")
        if not isinstance(content, str) or "content" not in (rec.get("truncated_fields") or []):
            return content
        final = is_turn_end(rec)
        need_generic = want_generic_cmd and rec.get("type") == "GENERIC" and "Command output" in content
        need_sys = want_sys_msg and rec.get("type") == "SYSTEM_MESSAGE" and "[Message]" in content
        if not final and not need_generic and not need_sys:
            return content
        full = full_content(full_path, line_no, rec)
        wait_key = (cid, line_no)
        if full is not None:
            self.full_wait.pop(wait_key, None)
            return full
        if wait:
            first = self.full_wait.setdefault(wait_key, now)
            if now - first < FULL_WAIT_SEC:
                return WAIT
            what = "正文" if final else ("系统消息" if need_sys else "命令输出")
            self.log(f"warning: step {rec.get('step_index')} 的{what}被截断，transcript_full 里 "
                     f"{FULL_WAIT_SEC:.0f} 秒都没等到全文，按截断内容处理")
        self.full_wait.pop(wait_key, None)
        return content

    def _handle(self, cid, conv, raw, full_path, now):
        try:
            rec = json.loads(raw)
        except ValueError:
            self.log(f"warning: {cid} 第 {conv['lines'] + 1} 行不是合法 JSON，跳过")
            return 0
        if not isinstance(rec, dict):
            return 0
        content = self._content(cid, conv["lines"], rec, full_path, now, want_sys_msg=True)
        if content is WAIT:
            return WAIT
        turn = conv.setdefault("turn", new_turn())
        before = json.dumps(turn, sort_keys=True)
        track(turn, rec, content)
        if json.dumps(turn, sort_keys=True) != before:
            self.dirty = True
        if not is_turn_end(rec):
            return 0
        step = rec.get("step_index")
        status = rec.get("status")
        ts = parse_ts(rec.get("created_at"))
        if conv.get("min_ts") and (ts is None or ts < conv["min_ts"]):
            return 0
        body = reply_body(content) if isinstance(content, str) else ""
        is_fallback = (status != "DONE" or body == "")
        tid = bound_thread(turn)
        if not tid:
            if is_fallback:
                self.log(f"warning: step {step} 返回空正文/异常（status={status}），{describe_binding(turn)}，不写看板")
            else:
                self.log(f"step {step}：{describe_binding(turn)}，这条回复只留终端")
            return 0
        if ts is not None and now - ts > MAX_AGE_SEC:
            self.log(f"warning: step {step} 已超过 {MAX_AGE_SEC // 3600} 小时，不再补写（{tid}）")
            return 0
        if is_fallback:
            if status == "ERROR":
                post_body = f"{body}\n\n{SUPER_ERROR_SUFFIX}" if body else SUPER_ERROR_FALLBACK
            else:
                post_body = SUPER_EMPTY_FALLBACK
            why = f"空回复兜底（status={status}），{describe_binding(turn)}"
            digest = hashlib.sha1(f"{rec.get('created_at')}\n{status}\n{content}".encode("utf-8")).hexdigest()[:12]
            key = f"{cid}|{step}|{digest}|empty"
            self.log(f"warning: step {step} 返回空正文/异常（status={status}，{tid}，{describe_binding(turn)}），写入兜底提示并释放进行中")
        else:
            post_body = body
            why = describe_binding(turn)
            # 去重键结尾的 |u 沿用旧格式：升级后重读到旧版写过的那几行也认得
            digest = hashlib.sha1(f"{rec.get('created_at')}\n{content}".encode("utf-8")).hexdigest()[:12]
            key = f"{cid}|{step}|{digest}|u"
        posted = 0
        if key not in self.seen_set:
            result = self._post(tid, post_body, step, why, turn)
            if result == RETRY:
                self.attempts[key] = self.attempts.get(key, 0) + 1
                if self.attempts[key] < POST_RETRIES:
                    return WAIT
                self.log(f"error: {tid}（step {step} 整条回复）连续 {POST_RETRIES} 次写不进去，放弃")
            self.attempts.pop(key, None)
            self._mark(key)
            posted = int(result == OK)
        if ts is not None:
            conv["last_ts"] = max(ts, conv.get("last_ts") or 0)
        return posted

    # ---- Stage 2：Worker Spool 消费（Claude Stop/StopFailure + AGY / Codex Headless）

    def _read_board_threads(self):
        bp = self._board_path()
        try:
            st = os.stat(bp)
        except FileNotFoundError:
            self._board_cache_key = None
            self._board_cache_threads = []
            return []
        except OSError as e:
            self.log(f"warning: 读看板失败（{e}），本轮跳过 Thread 自动汇报扫描")
            return []
        key = (bp, st.st_mtime_ns, st.st_size, st.st_ino)
        if key == self._board_cache_key:
            return self._board_cache_threads
        p = self._panel_mod()
        try:
            with p.store_lock(bp, exclusive=False):
                st2 = os.stat(bp)
                key2 = (bp, st2.st_mtime_ns, st2.st_size, st2.st_ino)
                if key2 == self._board_cache_key:
                    return self._board_cache_threads
                store = p.read_store_unlocked(bp)
            threads = [th for th in (store.get("threads") or []) if isinstance(th, dict)]
            self._board_cache_key = key2
            self._board_cache_threads = threads
            return threads
        except (OSError, ValueError) as e:
            self.log(f"warning: 读看板失败（{e}），本轮跳过 Thread 自动汇报扫描")
            return []

    def _tick_workers(self, now):
        self._tick_worker_spool(now)

    def _reap_done_workers(self):
        if self.dry_run:
            return
        for th in self._read_board_threads():
            tid = th.get("id")
            if not tid or not th.get("done"):
                continue
            names = list(th.get("done_worker_panes") or {})
            if th.get("done_pane_id"):
                names.append("")
            for name in names:
                try:
                    target = thread_store.worker_target(tid, name)
                    if self.team().reap_archived_worker(target, self._board_path()):
                        self.log(f"{target} 已回收 Done 卡片的空闲热窗")
                except (OSError, ValueError, self.team().HerdrError) as exc:
                    self.log(f"{tid} 回收热窗失败，稍后重试：{exc}")

    def _match_claude_thread(self, threads, session_id, pane_id):
        sid = (session_id or "").strip().lower()
        pid = (pane_id or "").strip()
        exact, fallback = [], []
        for th in threads:
            for name, meta in thread_store.worker_items(th):
                kind = meta.get("kind") or meta.get("session_kind")
                if kind and kind != "claude":
                    continue
                current = str(meta.get("session_id") or "").strip().lower()
                pane = str(meta.get("pane_id") or "").strip()
                if pid and pane and pane != pid:
                    continue
                if sid and current:
                    if sid == current:
                        exact.append((th, name, meta))
                elif pid and pid == pane and kind == "claude":
                    fallback.append((th, name, meta))
        matches = exact or fallback
        return matches[0] if len(matches) == 1 else None

    def _legacy_agy_progress(self, ev):
        """Project a pre-upgrade runner's partial into its still-current route."""
        tid, name = ev["tid"], ev.get("worker_name") or ""
        bp = self._board_path()
        target = thread_store.worker_target(tid, name)
        with thread_store.store_lock(bp, exclusive=True):
            store = thread_store.read_store_unlocked(bp)
            th = thread_store.find_thread(store, tid)
            meta = thread_store.worker_meta(th, target)
            if (not th or not ev.get("run_id") or meta.get("run_id") != ev["run_id"]
                    or meta.get("run_state") not in ("working", "open")
                    or meta.get("last_output_id") != ev.get("msg_id")):
                return False
            messages = thread_store.read_thread_messages(tid, bp, threads_dir=self._threads_root())
            for msg in reversed(messages):
                if msg.get("id") == ev["msg_id"] and msg.get("role") == "thread_to_super":
                    text = thread_store.agy_progress_text(msg["text"])
                    if not text:
                        return False
                    thread_store.apply_worker_meta(th, target, {
                        "agy_progress": text, "agy_progress_at": msg.get("ts")})
                    thread_store.write_store_atomic_unlocked(bp, store)
                    return text.startswith("【需要决策】")
        return False

    def _tick_worker_spool(self, now):
        spool = self._spool_dir()
        if not os.path.isdir(spool):
            return
        try:
            names = sorted(fn for fn in os.listdir(spool) if fn.endswith(".json") and not fn.startswith("."))
        except OSError:
            return
        if not names:
            return
        batch = _load_spool_batch(spool, names)
        p = self._panel_mod()
        threads = None
        for idx, (fn, fpath, ev, load_err) in enumerate(batch):
            if load_err is not None:
                self.log(f"warning: 读取 Worker spool 事件 {fn} 失败（{load_err}），移走跳过")
                if not self.dry_run:
                    try:
                        os.replace(fpath, f"{fpath}.bad")
                    except OSError:
                        pass
                continue
            if not isinstance(ev, dict):
                if not self.dry_run:
                    self._unlink_quiet(fpath)
                continue
            ev_ts = float(ev.get("ts") or 0)
            if ev_ts and now - ev_ts > MAX_AGE_SEC:
                self.log(f"warning: Worker spool 事件 {fn} 已超过 {MAX_AGE_SEC // 3600} 小时，丢弃")
                if not self.dry_run:
                    self._unlink_quiet(fpath)
                continue

            ev_source = ev.get("source")
            # A running worker must still report even if its kind was disabled mid-turn.
            if ev_source in super_config.HEADLESS_RUNNERS or (ev_source == "codex-pty" and ev.get("already_recorded") is True):
                tid = str(ev.get("tid") or "").strip()
                if not tid:
                    if not self.dry_run:
                        self._unlink_quiet(fpath)
                    continue
                kind = str(ev.get("kind") or "auto")
                if kind not in WORKER_KIND_TAGS:
                    kind = "auto"
                body_short = str(ev.get("body_short") or "")
                msg_id = str(ev.get("msg_id") or "")
                run_id = str(ev.get("run_id") or "")
                name = str(ev.get("worker_name") or "")
                if name and not thread_store.WORKER_NAME_RE.fullmatch(name):
                    continue
                key = str(ev.get("key") or "").strip() or f"w:{ev_source}|{tid}|{name}|{run_id or fn}|{msg_id}"
                if key in self.seen_set:
                    if not self.dry_run:
                        self._unlink_quiet(fpath)
                    continue
                if self.dry_run:
                    self.log(f"[dry-run] 会入队 {tid} 自动汇报（{ev_source}/{kind}，{len(body_short)} 字）")
                    continue
                if ev_source == "agy-headless" and kind == "partial":
                    try:
                        decision = self._legacy_agy_progress(ev)
                    except (OSError, ValueError, KeyError) as exc:
                        self.log(f"warning: {tid} 读取旧版 AGY 进度失败：{exc}")
                        continue
                    if not decision:
                        self._mark(key)
                        self._unlink_quiet(fpath)
                        continue
                    kind = "decision"
                self._enqueue_delivery(key=key, tid=tid, worker_name=name, msg_id=msg_id,
                                       kind=kind, body_short=body_short, now=now)
                self._mark(key)
                self._unlink_quiet(fpath)
                self.log(f"已接收入队 {tid} 自动汇报（{ev_source}/{kind}，msg={msg_id or '-'}）")
                continue

            if ev_source != "claude":
                if not self.dry_run:
                    self._unlink_quiet(fpath)
                continue

            agent_id = str(ev.get("agent_id") or "").strip()
            if agent_id:
                self.log(f"跳过 Claude spool 事件 {fn}：子代理事件（agent_id={agent_id}）")
                if not self.dry_run:
                    self._unlink_quiet(fpath)
                continue

            if threads is None:
                threads = self._read_board_threads()
            match = self._match_claude_thread(threads, ev.get("session_id"), ev.get("pane_id"))
            if match is None:
                self.log(f"跳过 Claude spool 事件 {fn}：未匹配到看板 Thread（session={str(ev.get('session_id') or '')[:8]}）")
                if not self.dry_run:
                    self._unlink_quiet(fpath)
                continue
            th, name, meta = match
            tid = str(th.get("id") or "")
            target = thread_store.worker_target(tid, name)
            ev_name = str(ev.get("event") or "Stop")
            kind = str(ev.get("kind") or ("error" if ev_name == "StopFailure" else "auto"))
            if kind not in WORKER_KIND_TAGS:
                kind = "error" if ev_name == "StopFailure" else "auto"
            body = reply_body(ev.get("text") or "")
            err = str(ev.get("error") or "").strip()
            err_details = str(ev.get("error_details") or "").strip()
            if kind == "auto" and not body:
                kind = "empty"
            anchor = str(ev.get("anchor") or fn)
            sid = str(ev.get("session_id") or "").strip().lower()
            sid_or_pane = sid or str(ev.get("pane_id") or "")
            digest = hashlib.sha1(f"{kind}\n{err}\n{body}".encode("utf-8")).hexdigest()[:12]
            key = f"w:claude|{target}|{sid_or_pane}|{anchor}|{digest}"

            if p.pane_state(meta) != "working":
                if not _can_recover_from_stop_failure(
                    meta, ev_name=ev_name, kind=kind, session_id=sid, now=now
                ):
                    self.log(f"跳过 Claude spool 事件 {fn}：{tid} 当前非 working（run_state={meta.get('run_state')}）")
                    if not self.dry_run:
                        self._unlink_quiet(fpath)
                    continue

            is_stop_failure = (ev_name == "StopFailure" or kind == "error")
            if is_stop_failure:
                eff_sid = sid or str(meta.get("session_id") or "").strip().lower()
                eff_pane = str(ev.get("pane_id") or meta.get("pane_id") or "").strip()
                if _is_superseded_by_newer_stop(batch, idx, ev, session_id=eff_sid, pane_id=eff_pane, now=now):
                    self.log(f"忽略已被后续 Stop 取代的 Claude StopFailure 事件 {fn}（{tid}）")
                    if not self.dry_run:
                        self._mark(key)
                        self._unlink_quiet(fpath)
                    continue
                if ev_ts > 0 and self.stop_failure_settle_sec > 0 and (now - ev_ts) < self.stop_failure_settle_sec:
                    continue
                if self._is_claude_agent_still_working(
                    tid=target,
                    pane_id=eff_pane,
                    transcript_path=self._resolve_claude_transcript(ev),
                    ev_ts=ev_ts,
                    anchor=anchor,
                ):
                    self.log(f"忽略非终态 Claude StopFailure 事件 {fn}（{tid}）：主线程仍在运行或持续产出，保持 working")
                    if not self.dry_run:
                        self._mark(key)
                        self._unlink_quiet(fpath)
                    continue

            bg_tasks = ev.get("background_tasks") if isinstance(ev.get("background_tasks"), list) else []
            crons = ev.get("session_crons") if isinstance(ev.get("session_crons"), list) else []
            err_tag = f"Claude StopFailure（{err or 'unknown'}" + (f": {err_details}" if err_details else "") + "）"
            detail_tag = err_tag if kind == "error" else "Claude Stop"
            status = self._record_claude_worker_turn(
                tid,
                kind=kind,
                body=body,
                key=key,
                anchor_key=f"{anchor}:{digest}",
                detail_tag=detail_tag,
                now=now,
                session_id=sid,
                worker_name=name,
                expected_pane=meta.get("pane_id"),
                expected_turn=meta.get("turn_id"),
                event_name=ev_name,
                bg_tasks=bg_tasks,
                crons=crons,
                err=err,
                err_details=err_details,
            )
            if status == OK:
                threads = None
            if status != RETRY and not self.dry_run:
                self._unlink_quiet(fpath)

    @staticmethod
    def _unlink_quiet(path):
        try:
            os.unlink(path)
        except OSError:
            pass

    @staticmethod
    def _format_bg_hint(tid, msg_id, bg_tasks, crons):
        parts = []
        for task in (bg_tasks or [])[:3]:
            if not isinstance(task, dict):
                continue
            ttype = str(task.get("type") or "task").strip()
            tid_s = str(task.get("id") or "").strip()
            desc = str(task.get("description") or "").strip()
            label = f"{ttype} {tid_s}".strip() if tid_s else ttype
            if desc:
                clipped = desc[:48] + ("…" if len(desc) > 48 else "")
                label = f"{label} ({clipped})"
            parts.append(label)
        total_bg = len(bg_tasks or [])
        if total_bg > 3:
            parts.append(f"…共 {total_bg} 个")
        if crons:
            parts.append(f"{len(crons)} 个定时唤醒")
        summary = "、".join(parts) if parts else "后台任务"
        return (
            f"⏳ 后台仍有未结束任务：{summary}；pane 保持 working，"
            f"后续输出将追加到 {msg_id}（若怀疑卡死可 team peek {tid}）。"
        )

    def _enqueue_delivery(self, *, key, tid, kind, body_short, detail="", msg_id="", now, worker_name=""):
        queue = self.state.setdefault("pending_deliveries", [])
        if msg_id:
            for item in queue:
                if (item.get("tid") == tid and item.get("msg_id") == msg_id
                        and (item.get("worker_name") or "") == worker_name):
                    item["key"] = key
                    item["kind"] = kind
                    item["body_short"] = body_short
                    item["detail"] = detail
                    self.dirty = True
                    return "merged"
        queue.append({
            "key": key,
            "tid": tid,
            "worker_name": worker_name,
            "msg_id": msg_id,
            "kind": kind,
            "body_short": body_short,
            "detail": detail,
            "created_at": now,
            "attempts": 0,
        })
        self.dirty = True
        return "enqueued"

    def _record_claude_worker_turn(
        self,
        tid,
        *,
        kind,
        body,
        key,
        detail_tag,
        now,
        anchor_key="",
        session_id="",
        worker_name="",
        expected_pane=None,
        expected_turn=None,
        event_name="Stop",
        bg_tasks=None,
        crons=None,
        err="",
        err_details="",
    ):
        """Claude Worker 回合写盘：同轮追加到同一 thread_to_super；有后台任务保持 working 并发阶段汇报，清空后置 idle。"""
        if key in self.seen_set:
            return OK
        bg_list = [t for t in (bg_tasks or []) if isinstance(t, dict)]
        cron_list = [c for c in (crons or []) if isinstance(c, dict)]
        has_bg = (event_name != "StopFailure") and bool(bg_list or cron_list)
        if kind == "empty" and has_bg:
            if not self.dry_run:
                self._mark(key)
            self.log(f"跳过 {tid} 静默暂停（claude/empty，仍有后台任务）")
            return OK

        stamp = time.strftime("%Y-%m-%d %H:%M", time.localtime(now))
        stamp_sec = time.strftime("%Y-%m-%d %H:%M:%S", time.localtime(now))
        hms = time.strftime("%H:%M:%S", time.localtime(now))
        separator = f"\n\n---\n\n**[补充 · {hms}]**\n\n"
        if kind == "empty":
            archive_text = f"（本轮模型返回空正文：{detail_tag}）"
            short_hint = f"本轮模型返回空正文（{detail_tag}），请 team peek {tid} 查看终端或 team say 追问。"
        elif kind == "error":
            archive_text = f"{detail_tag}\n{body}".strip() if body else detail_tag
            short_hint = "" if body else f"{detail_tag}，请 team peek {tid} 查看终端。"
        else:
            archive_text = body
            short_hint = ""
        if self.dry_run:
            self.log(f"[dry-run] 会自动汇报 {tid}（claude/{'partial' if has_bg else kind}，{len(archive_text)} 字）")
            return OK
        bp = self._board_path()
        tdir = self._threads_root()
        p = self._panel_mod()
        target = thread_store.worker_target(tid, worker_name)
        msg_meta = thread_store.worker_message(target, {"source": "claude", "status": kind})
        if err:
            msg_meta["error"] = (f"{err}: {err_details}" if err_details else err)[:400]
        msg_id = None
        action = ""
        merged_text = archive_text
        claimed = False
        try:
            with thread_store.store_lock(bp, exclusive=True):
                store = thread_store.read_store_unlocked(bp)
                th = thread_store.find_thread(store, tid)
                if th is None:
                    self.log(f"warning: 自动汇报跳过，看板里没有 {tid}")
                    return FAILED
                meta = thread_store.worker_meta(th, target)
                if ((expected_pane and meta.get("pane_id") != expected_pane)
                        or (expected_turn and meta.get("turn_id") != expected_turn)
                        or (session_id and meta.get("session_id") and meta["session_id"].lower() != session_id)):
                    return FAILED
                recovered_from_stop_failure = False
                if p.pane_state(meta) != "working":
                    if _can_recover_from_stop_failure(
                        meta,
                        ev_name=event_name,
                        kind=kind,
                        session_id=session_id,
                        now=now,
                    ):
                        recovered_from_stop_failure = True
                    else:
                        self.log(f"跳过 {tid} 自动汇报（锁内状态为 {meta.get('run_state')}）")
                        self._mark(key)
                        return FAILED
                eff_sid = session_id or str(meta.get("session_id") or "").strip().lower()
                if eff_sid:
                    msg_meta["session_id"] = eff_sid
                turn_id = str(meta.get("turn_id") or "")
                if recovered_from_stop_failure:
                    msg_meta["recovered_from"] = "stop_failure"
                    if turn_id:
                        msg_meta["turn_id"] = turn_id
                    upsert_turn_id = ""
                    target_msg_id = ""
                    self.log(f"恢复 {tid} 在 StopFailure 之后的延迟最终汇报（session={(eff_sid or '-')[:8]}）")
                else:
                    upsert_turn_id = turn_id
                    target_msg_id = str(meta.get("turn_output_msg_id") or "")
                upsert_status = "partial" if (has_bg and kind == "auto") else kind
                msg, action = thread_store.upsert_turn_output_locked(
                    store,
                    th,
                    bp,
                    text=archive_text,
                    status=upsert_status,
                    turn_id=upsert_turn_id,
                    target_msg_id=target_msg_id,
                    anchor_key=anchor_key,
                    msg_meta=msg_meta,
                    separator=separator,
                    is_empty=(kind == "empty"),
                    threads_dir=tdir,
                )
                msg_id = str(msg["id"])
                if action == "duplicate":
                    self._mark(key)
                    return OK
                thread_store.apply_worker_meta(th, target, {
                    "last_output_id": msg_id, "last_output_status": upsert_status,
                })
                merged_text = str(msg.get("text") or archive_text)
                first_line = (merged_text.splitlines() or [""])[0][:80]
                if has_bg:
                    thread_store.apply_worker_meta(th, target, {
                        "run_state": "working",
                        "turn_output_msg_id": msg_id,
                        "has_pending_bg": True,
                        "bg_tasks": bg_list[:20] if bg_list else None,
                        "last_active": stamp_sec,
                        "last_response_at": stamp_sec,
                        "last_report": f"partial · {stamp} · {first_line}",
                        "last_idle_reason": None,
                        "last_idle_at": None,
                        "last_idle_session_id": None,
                    })
                else:
                    report_kind = "auto" if action == "skipped_empty" else kind
                    idle_patch = {
                        "run_state": "idle",
                        "turn_output_msg_id": None,
                        "has_pending_bg": None,
                        "bg_tasks": None,
                        "last_active": stamp_sec,
                        "last_report": f"{report_kind} · {stamp} · {first_line}",
                    }
                    if event_name == "StopFailure" or kind == "error":
                        idle_patch.update({
                            "last_idle_reason": "stop_failure",
                            "last_idle_at": now,
                            "last_idle_session_id": eff_sid or None,
                        })
                    else:
                        idle_patch.update({
                            "last_idle_reason": None,
                            "last_idle_at": None,
                            "last_idle_session_id": None,
                        })
                    thread_store.apply_worker_meta(th, target, idle_patch)
                thread_store.write_store_atomic_unlocked(bp, store)
                claimed = True
        except (OSError, ValueError) as e:
            self.log(f"error: 更新 {tid} 状态失败（{e}），稍后重试")
            return RETRY
        if not claimed or not msg_id:
            return FAILED
        msg_path = thread_store.messages_file_path(tid, data_path=bp, threads_dir=tdir)
        if action == "skipped_empty":
            delivery_kind = "auto"
            short = thread_store.format_worker_delivery(tid, msg_id, merged_text, msg_path=msg_path)
            detail_msg = f"后台任务已全部结束，pane 已回到 idle；完整输出见 {msg_id}。"
        elif has_bg:
            delivery_kind = "partial"
            short = short_hint or thread_store.format_worker_delivery(tid, msg_id, merged_text, msg_path=msg_path)
            detail_msg = self._format_bg_hint(tid, msg_id, bg_list, cron_list)
        else:
            delivery_kind = kind
            short = short_hint or thread_store.format_worker_delivery(tid, msg_id, merged_text, msg_path=msg_path)
            detail_msg = ""
        if worker_name:
            for_prompt = f"team peek {tid}"
            short = short.replace(for_prompt, f"{for_prompt} --name {worker_name}") if short_hint else short
            detail_msg = detail_msg.replace(for_prompt, f"{for_prompt} --name {worker_name}")
        queued_state = self._enqueue_delivery(
            key=key,
            tid=tid,
            kind=delivery_kind,
            worker_name=worker_name,
            body_short=short,
            detail=detail_msg,
            msg_id=msg_id,
            now=now,
        )
        self._mark(key)
        self.log(
            f"已记录 {tid} 自动汇报（claude/{delivery_kind}/{action}，msg={msg_id}，"
            f"{len(merged_text)} 字），{queued_state} 投递队列"
        )
        return OK

    # ---- Stage 3：非阻塞投递 Super（按目标 Super 独立 FIFO，互不阻塞）

    def _target_super_for_thread(self, tid):
        cfg = self._load_cfg()
        card_id = thread_store.split_target(tid)[0]
        th = None
        for cand in self._read_board_threads():
            if cand.get("id") == card_id or cand.get("id") == tid:
                th = cand
                break
        owner, src = super_config.resolve_thread_super_with_source(th, thread_id=card_id, cfg=cfg)
        if src == "default" and SUPER_AGENT_NAME != str(CFG.get("super_agent_name") or "super"):
            return SUPER_AGENT_NAME
        return owner

    def _super_status(self, target=None):
        eff = str(target or "").strip() or SUPER_AGENT_NAME
        t = self.team()
        fn = getattr(t, "_agent_status", None)
        if callable(fn):
            return fn(eff)
        herdr_error = getattr(t, "HerdrError", RuntimeError)
        try:
            a = t.live_agents().get(eff)
            return a.get("agent_status") if isinstance(a, dict) else None
        except (herdr_error, OSError, ValueError, KeyError, TypeError):
            return None

    def _log_deliver_wait(self, reason, now, target=None, count=None):
        eff = str(target or "").strip() or SUPER_AGENT_NAME
        prev_reason, prev_ts = self.deliver_wait_by_target.get(eff, (None, 0.0))
        if reason != prev_reason or now - prev_ts >= DELIVER_LOG_INTERVAL:
            n = len(self.state.get("pending_deliveries") or []) if count is None else count
            self.log(f"待投递给 {eff}（队列 {n} 条）：{reason}")
            self.deliver_wait_by_target[eff] = (reason, now)
            if eff == SUPER_AGENT_NAME:
                self.deliver_wait = (reason, now)

    def _clear_deliver_wait(self, target):
        self.deliver_wait_by_target.pop(target, None)
        if target == SUPER_AGENT_NAME:
            self.deliver_wait = (None, 0.0)

    def _delivery_context(self, tid, name=""):
        bp = self._board_path()
        if not os.path.exists(bp):
            return name, ""
        p = self._panel_mod()
        try:
            with p.store_lock(bp, exclusive=False):
                th = p.find_thread(p.read_store_unlocked(bp), tid)
            if th and not name and (th.get("meta") or {}).get("workers"):
                name = "default"
            if th and name:
                th = {"meta": thread_store.worker_meta(th, thread_store.worker_target(tid, name))}
            return name, p.context_tag(th, p.REPORT_CONTEXT_KEYS) if th else ""
        except (OSError, ValueError):
            return name, ""

    def _deliver_one(self, item, target_super, target_count, now, cfg):
        """Attempt non-blocking delivery of one head item to `target_super`.

        Returns `"sent"`, `"drop"`, or `"keep"`.
        """
        tid = item["tid"]
        message = f"{tid}/{item['msg_id']}" if item.get("msg_id") else tid
        kind = item.get("kind") or "auto"
        tag_kind = WORKER_KIND_TAGS.get(kind, "汇报")
        if self.dry_run:
            self.log(f"[dry-run] 会通知 {target_super}：【{tid}·{tag_kind}】（{len(item.get('body_short') or '')} 字）")
            return "sent"
        st = self._super_status(target_super)
        if st not in ("idle", "done"):
            self._log_deliver_wait(f"{target_super} 当前为 {st or 'offline'}", now, target=target_super, count=target_count)
            return "keep"
        lock_path = self._prompt_lock_path(target_super)
        os.makedirs(os.path.dirname(lock_path) or ".", exist_ok=True)
        fd = os.open(lock_path, os.O_CREAT | os.O_RDWR, 0o600)
        acquired = False
        try:
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                acquired = True
            except BlockingIOError:
                self._log_deliver_wait("super-prompt.lock 被占用", now, target=target_super, count=target_count)
                return "keep"
            st2 = self._super_status(target_super)
            if st2 not in ("idle", "done"):
                self._log_deliver_wait(f"{target_super} 当前为 {st2 or 'offline'}", now, target=target_super, count=target_count)
                return "keep"
            name = item.get("worker_name") or ""
            name, ctx_tag = self._delivery_context(tid, name)
            source = f"{tid}·{name}" if name else tid
            head = f"【{source}·{tag_kind}】{ctx_tag}\n"
            body = item.get("body_short") or ""
            detail = item.get("detail") or ""
            payload = head + body + (f"\n{detail}" if detail else "")
            p = self._panel_mod()
            old_env = os.environ.get("SUPER_THREADS_FILE")
            bp = os.path.abspath(self._board_path())
            switched_env = bp != os.path.abspath(DEFAULT_THREADS_FILE)
            try:
                if switched_env:
                    os.environ["SUPER_THREADS_FILE"] = bp
                try:
                    p.write_active_thread(tid, "auto-report", super_name=target_super, cfg=cfg)
                except TypeError:
                    p.write_active_thread(tid, "auto-report")
            except OSError as e:
                self.log(f"warning: 切换 active-thread 到 {tid} 失败（{e}）")
            finally:
                if switched_env:
                    if old_env is None:
                        os.environ.pop("SUPER_THREADS_FILE", None)
                    else:
                        os.environ["SUPER_THREADS_FILE"] = old_env
            t = self.team()
            herdr_error = getattr(t, "HerdrError", RuntimeError)
            try:
                t.herdr("agent", "prompt", target_super, payload,
                        "--wait", "--until", "working", "--timeout", str(DELIVER_CONFIRM_MS))
            except (herdr_error, OSError, ValueError, RuntimeError) as e:
                code = getattr(e, "code", "")
                if code == "agent_blocked":
                    self._log_deliver_wait(f"{target_super} 当前为 blocked", now, target=target_super, count=target_count)
                    return "keep"
                if code in ("agent_prompt_stalled", "timeout"):
                    # The PTY may already have received the input. Leave the report
                    # on the board and avoid submitting it a second time.
                    self.log(f"error: {message} 未确认 {target_super} 开始处理（{e}）；汇报留在看板，不自动重发")
                    return "drop"
                item["attempts"] = int(item.get("attempts") or 0) + 1
                self.dirty = True
                if item["attempts"] >= DELIVER_MAX_ATTEMPTS:
                    self.log(f"error: 通知 {target_super}（{tid}·{tag_kind}）连续 {DELIVER_MAX_ATTEMPTS} 次失败（{e}），放弃")
                    return "drop"
                self.log(f"error: 通知 {target_super}（{tid}·{tag_kind}）失败（第 {item['attempts']} 次：{e}），稍后重试")
                return "keep"
            self._clear_deliver_wait(target_super)
            self.log(f"已确认 {target_super} 开始处理：{message}（{tag_kind}，{len(payload)} 字）")
            return "sent"
        finally:
            if acquired:
                try:
                    fcntl.flock(fd, fcntl.LOCK_UN)
                except OSError:
                    pass
            os.close(fd)

    def _tick_deliveries(self, now):
        queue = self.state.setdefault("pending_deliveries", [])
        # Retire pre-upgrade AGY progress already waiting for Super to go idle.
        keep = [item for item in queue if not (item.get("kind") == "partial"
                and str(item.get("key", "")).startswith("w:agy-headless|"))]
        if len(keep) != len(queue):
            queue[:] = keep
            self.dirty = True
        if not queue:
            self.deliver_wait = (None, 0.0)
            self.deliver_wait_by_target.clear()
            return 0
        # 清理超龄积压消息（全队列扫描，避免单目标阻塞导致过期项滞留）
        fresh_queue = []
        for item in queue:
            if now - float(item.get("created_at") or now) > MAX_AGE_SEC:
                self.log(f"warning: {item.get('tid')} 待投递汇报已超过 {MAX_AGE_SEC // 3600} 小时，放弃")
                self.dirty = True
            else:
                fresh_queue.append(item)
        if len(fresh_queue) != len(queue):
            queue[:] = fresh_queue
        if not queue:
            self.deliver_wait = (None, 0.0)
            self.deliver_wait_by_target.clear()
            return 0

        cfg = self._load_cfg()
        # Per-target FIFO heads: one busy Super never blocks another Super's queue.
        head_by_target = {}
        count_by_target = {}
        for idx, item in enumerate(queue):
            target = self._target_super_for_thread(item["tid"])
            count_by_target[target] = count_by_target.get(target, 0) + 1
            if target not in head_by_target:
                head_by_target[target] = idx

        # Clear stale wait states for Supers with empty queues.
        for stale_target in [t for t in self.deliver_wait_by_target if t not in head_by_target]:
            self._clear_deliver_wait(stale_target)

        delivered = 0
        remove_indices = set()
        for target, idx in head_by_target.items():
            verdict = self._deliver_one(queue[idx], target, count_by_target[target], now, cfg)
            if verdict == "sent":
                remove_indices.add(idx)
                delivered += 1
            elif verdict == "drop":
                remove_indices.add(idx)
        if remove_indices:
            queue[:] = [item for i, item in enumerate(queue) if i not in remove_indices]
            self.dirty = True
            self._save()
        return delivered

    # ---- 去重与持久化

    def _mark(self, key):
        if key not in self.seen_set:
            self.state["seen"].append(key)
            self.seen_set.add(key)
            if len(self.state["seen"]) > SEEN_LIMIT:
                for old in self.state["seen"][:-SEEN_LIMIT]:
                    self.seen_set.discard(old)
                self.state["seen"] = self.state["seen"][-SEEN_LIMIT:]
        self.dirty = True
        self._save()  # 写一段记一段：崩在这之后重启也不会重发

    def _save(self):
        if self.dry_run:
            self.dirty = False
            return
        save_state(self.state_path, self.state)
        self.dirty = False


def main(argv=None):
    ap = argparse.ArgumentParser(prog="super-trajectory-sync", description=__doc__,
                                 formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--once", action="store_true", help="只跑一轮就退出")
    ap.add_argument("--dry-run", action="store_true", help="只打印会写什么，不调 panel/herdr、不保存进度")
    ap.add_argument("--interval", type=float, default=POLL_SEC, help=f"轮询间隔（默认 {POLL_SEC} 秒）")
    ap.add_argument("--conversation", help="不经 herdr，直接跟这个 Super 会话（调试用）")
    ap.add_argument("--state", default=DEFAULT_STATE)
    ap.add_argument("--panel", default=DEFAULT_PANEL)
    ap.add_argument("--agy-home", default=DEFAULT_AGY_HOME)
    ap.add_argument("--events-dir", default=None, help="Worker spool 目录（Claude Stop Hook / AGY / Codex notify / 历史 exec）")
    ap.add_argument("--super-events-dir", default=None, help="Claude Super Stop Hook spool 目录")
    ap.add_argument("--threads-dir", default=None, help="Thread 产出根目录（读写 messages.json 用）")
    args = ap.parse_args(argv)

    lock = acquire_lock(f"{args.state}.lock")
    if lock is None:
        sys.exit(f"已经有一个同步进程在用 {args.state}，不重复启动")
    syncer = Syncer(state_path=args.state, panel=args.panel, agy_home=args.agy_home,
                    dry_run=args.dry_run, conversation=args.conversation,
                    events_dir=args.events_dir, super_events_dir=args.super_events_dir,
                    threads_dir=args.threads_dir)
    stop = []
    for sig in (signal.SIGTERM, signal.SIGINT):
        signal.signal(sig, lambda *_: stop.append(True))
    syncer.log(f"启动{'（dry-run）' if args.dry_run else ''}：进度 {args.state}，每 {args.interval:g} 秒读一次")
    last_error = None
    while not stop:
        try:
            syncer.tick()
            last_error = None
        except Exception as e:  # 守护不因单轮意外退出；同样的错只记一次
            msg = f"{type(e).__name__}: {e}"
            if msg != last_error:
                syncer.log(f"error: 本轮出错：{msg}\n{traceback.format_exc().rstrip()}")
                last_error = msg
        if args.once:
            break
        deadline = time.monotonic() + args.interval
        while not stop and time.monotonic() < deadline:
            time.sleep(min(0.25, max(0.0, deadline - time.monotonic())))
    syncer.log("已停止")


if __name__ == "__main__":
    main()

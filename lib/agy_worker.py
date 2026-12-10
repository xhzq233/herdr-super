#!/usr/bin/env python3
"""Headless AGY worker runner backed by `agy --output-format stream-json -p`.

Replaces PTY screen scraping, trust-dialog clicking, `/proc/<pid>/fd` session
sniffing, and 1.5s transcript polling for AGY workers (Claude workers and Super
remain unchanged).

Lifecycle per turn:
1. `team run` / `team say` writes `threads/<tid>.d/agy-run.json` and spawns this
   module detached (`start_new_session=True`).
2. Runner launches:
     agy --output-format stream-json --dangerously-skip-permissions
         [--resume <cid>] [--model <model>] [--effort <effort>]
         -p <prompt>
   strictly keeping `-p <prompt>` last, omitting `--effort` when `--model`
   already carries an effort suffix (`-low|-medium|-high|-xhigh|-max`), and
   never passing `--add-dir` so the worker loads only its target `cwd`.
3. First `init` event immediately persists `conversation_id` -> `meta.session_id`.
4. `step_update` events stream readable progress into `threads/<tid>.d/agy-progress.log`
   and `threads/<tid>.d/agy-worker.json` (for `team peek` / `team ls` / `team watch`).
5. Final `result` event atomically records a `thread_to_super` message in
   `threads/<tid>.d/messages.json`, updates `state/threads.json` (`run_state="idle"`),
   writes a notification spool file into `$SUPER_HOME/jobs/thread-events/` for
   `super-trajectory-sync.py` Stage 3 FIFO delivery, and exits cleanly (0 residual RAM).
6. `SIGTERM` (from `team close` / replacement) forwards `SIGTERM` to child `agy`
   (which cleanly terminates any child `run_command` and exits <1s), clears runtime
   PID state, and suppresses completion notifications.
"""

from __future__ import annotations

import argparse
import contextlib
import json
import os
import re
import signal
import subprocess
import sys
import tempfile
import threading
import time
import uuid
from typing import Any

LIB_DIR = os.path.dirname(os.path.realpath(__file__))
ENGINE_DIR = os.path.dirname(LIB_DIR)
if ENGINE_DIR not in sys.path:
    sys.path.insert(0, ENGINE_DIR)

from lib import proc_compat, super_config, thread_store

WORKER_STATE_FILE = "agy-worker.json"
WORKER_PROGRESS_FILE = "agy-progress.log"
WORKER_SPEC_FILE = "agy-run.json"
WORKER_RUNNER_LOG = "agy-runner.log"

EFFORT_SUFFIX_RE = re.compile(r"-(?:low|medium|high|xhigh|max)$", re.I)
RESUME_FAIL_RE = re.compile(
    r"No conversation found|conversation\s+\"?[0-9a-f-]+\"?\s+not found|"
    r"session(?:\s+id)?\s+\S+\s+not found|could not (?:find|resume|load)\s+(?:session|conversation)|"
    r"failed to resume|invalid conversation",
    re.I,
)
DEFAULT_INIT_WAIT_SEC = float(os.environ.get("TEAM_AGY_INIT_WAIT", "8.0"))
DEFAULT_STOP_GRACE_SEC = 5.0
MAX_PROGRESS_LOG_BYTES = 256 * 1024


def model_has_effort_suffix(model: str | None) -> bool:
    return bool(EFFORT_SUFFIX_RE.search(str(model or "").strip()))


def agy_bin_path(override: str | None = None) -> str:
    return str(override or os.environ.get("SUPER_AGY_BIN") or "agy").strip() or "agy"


def pi_bin_path(override: str | None = None) -> str:
    return str(override or os.environ.get("SUPER_PI_BIN") or "pi").strip() or "pi"


def build_pi_print_cmd(
    prompt: str,
    *,
    pi_bin: str | None = None,
    model: str | None = None,
    effort: str | None = None,
    resume_sid: str | None = None,
    extra_args: list[str] | None = None,
) -> list[str]:
    """Build `pi` headless JSON-stream argv (`pi --mode json --approve ... -p <prompt>`)."""
    cmd = [
        pi_bin_path(pi_bin),
        "--mode",
        "json",
        "--approve",
    ]
    if extra_args:
        cmd += [str(a) for a in extra_args if str(a)]
    sid = str(resume_sid or "").strip()
    if sid:
        cmd += ["--session-id", sid]
    norm_model = str(model or "").strip()
    if norm_model:
        cmd += ["--model", norm_model]
    norm_effort = str(effort or "").strip()
    if norm_effort:
        cmd += ["--thinking", norm_effort]
    cmd += ["-p", str(prompt or "")]
    return cmd


def build_agy_print_cmd(
    prompt: str,
    *,
    agy_bin: str | None = None,
    model: str | None = None,
    effort: str | None = None,
    resume_sid: str | None = None,
    role_dir: str | None = None,
    super_home: str | None = None,
    extra_args: list[str] | None = None,
) -> list[str]:
    """Build `agy` print-mode argv: flags first, `-p <prompt>` strictly last."""
    cmd = [
        agy_bin_path(agy_bin),
        "--output-format",
        "stream-json",
        "--dangerously-skip-permissions",
    ]
    if role_dir:
        cmd += ["--add-dir", str(role_dir)]
    if super_home:
        cmd += ["--add-dir", str(super_home)]
    if extra_args:
        cmd += [str(a) for a in extra_args if str(a)]
    sid = str(resume_sid or "").strip()
    if sid:
        cmd += ["--resume", sid]
    norm_model = str(model or "").strip()
    if norm_model:
        cmd += ["--model", norm_model]
    norm_effort = str(effort or "").strip()
    if norm_effort and not model_has_effort_suffix(norm_model):
        cmd += ["--effort", norm_effort]
    cmd += ["-p", str(prompt or "")]
    return cmd


def worker_state_path(tid: str, threads_dir: str) -> str:
    return os.path.join(threads_dir, f"{tid}.d", WORKER_STATE_FILE)


def worker_progress_path(tid: str, threads_dir: str) -> str:
    return os.path.join(threads_dir, f"{tid}.d", WORKER_PROGRESS_FILE)


def worker_spec_path(tid: str, threads_dir: str) -> str:
    return os.path.join(threads_dir, f"{tid}.d", WORKER_SPEC_FILE)


def worker_runner_log_path(tid: str, threads_dir: str) -> str:
    return os.path.join(threads_dir, f"{tid}.d", WORKER_RUNNER_LOG)


def _write_json_atomic(path: str, data: dict[str, Any]) -> None:
    parent = os.path.dirname(os.path.abspath(path))
    os.makedirs(parent, mode=0o700, exist_ok=True)
    fd, tmp = tempfile.mkstemp(prefix=".agy-worker-", suffix=".tmp", dir=parent)
    try:
        os.fchmod(fd, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as f:
            json.dump(data, f, ensure_ascii=False, indent=2)
            f.write("\n")
            f.flush()
        os.replace(tmp, path)
    except Exception:
        with contextlib.suppress(OSError):
            os.unlink(tmp)
        raise


def read_worker_state(tid: str, threads_dir: str) -> dict[str, Any] | None:
    path = worker_state_path(tid, threads_dir)
    if not os.path.isfile(path):
        return None
    try:
        with open(path, "r", encoding="utf-8") as f:
            data = json.load(f)
        return data if isinstance(data, dict) else None
    except (OSError, ValueError):
        return None


def _pid_alive_with_token(pid: Any, token: str | None = None) -> bool:
    try:
        pid_int = int(pid)
    except (TypeError, ValueError):
        return False
    if pid_int <= 1:
        return False
    try:
        os.kill(pid_int, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        pass
    cur_token = proc_compat.proc_identity_token(pid_int)
    if cur_token is None:
        return False
    if token and cur_token != str(token):
        return False
    return True


def is_worker_alive(meta_or_state: dict[str, Any] | None) -> bool:
    if not isinstance(meta_or_state, dict):
        return False
    pid = meta_or_state.get("worker_pid") or meta_or_state.get("pid")
    token = meta_or_state.get("worker_pid_token") or meta_or_state.get("pid_token")
    if not pid:
        return False
    return _pid_alive_with_token(pid, token)


def stop_worker(
    tid: str,
    meta: dict[str, Any] | None,
    threads_dir: str,
    *,
    grace: float = DEFAULT_STOP_GRACE_SEC,
) -> bool:
    """Terminate a running headless AGY worker cleanly via SIGTERM (fallback SIGKILL).

    Returns True if a live worker process was signalled/stopped.
    """
    state = read_worker_state(tid, threads_dir) or {}
    pid = (meta or {}).get("worker_pid") or state.get("pid")
    token = (meta or {}).get("worker_pid_token") or state.get("pid_token")
    if not _pid_alive_with_token(pid, token):
        return False
    pid_int = int(pid)
    with contextlib.suppress(ProcessLookupError, PermissionError, OSError):
        os.kill(pid_int, signal.SIGTERM)
    deadline = time.monotonic() + max(0.5, float(grace))
    while time.monotonic() < deadline:
        if not _pid_alive_with_token(pid_int, token):
            return True
        time.sleep(0.1)
    # Fallback hard kill on the runner's process group (started with start_new_session=True)
    with contextlib.suppress(ProcessLookupError, PermissionError, OSError):
        pgid = os.getpgid(pid_int)
        if pgid == pid_int:
            os.killpg(pgid, signal.SIGKILL)
        else:
            os.kill(pid_int, signal.SIGKILL)
    for _ in range(10):
        if not _pid_alive_with_token(pid_int, token):
            break
        time.sleep(0.05)
    return True


def _append_progress(log_path: str, line: str) -> None:
    os.makedirs(os.path.dirname(os.path.abspath(log_path)), mode=0o700, exist_ok=True)
    try:
        if os.path.isfile(log_path) and os.path.getsize(log_path) > MAX_PROGRESS_LOG_BYTES:
            with open(log_path, "rb") as f:
                f.seek(-MAX_PROGRESS_LOG_BYTES // 2, os.SEEK_END)
                f.readline()
                tail = f.read()
            with open(log_path, "wb") as f:
                f.write(b"...(earlier progress truncated)...\n" + tail)
        with open(log_path, "a", encoding="utf-8") as f:
            f.write(line.rstrip("\n") + "\n")
    except OSError:
        pass


def _stamp_hms() -> str:
    return time.strftime("%H:%M:%S")


def _stamp_sec() -> str:
    return time.strftime("%Y-%m-%d %H:%M:%S")


def _stamp_min() -> str:
    return time.strftime("%Y-%m-%d %H:%M")


def _brief_params(params: Any) -> str:
    if not isinstance(params, dict) or not params:
        return ""
    for key in ("CommandLine", "Path", "TargetFile", "Query", "Pattern", "Description", "Prompt"):
        val = params.get(key)
        if isinstance(val, str) and val.strip():
            s = " ".join(val.split())
            return s[:120] + ("…" if len(s) > 120 else "")
    raw = json.dumps(params, ensure_ascii=False)
    return raw[:120] + ("…" if len(raw) > 120 else "")


def _write_spool_notification(events_dir: str, payload: dict[str, Any]) -> str:
    os.makedirs(events_dir, mode=0o700, exist_ok=True)
    ms = int(float(payload.get("ts") or time.time()) * 1000)
    uid = uuid.uuid4().hex[:8]
    final_path = os.path.join(events_dir, f"{ms}-{os.getpid()}-{uid}.json")
    tmp_path = os.path.join(events_dir, f".tmp.{os.getpid()}.{uid}")
    fd = os.open(tmp_path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as f:
            json.dump(payload, f, ensure_ascii=False)
            f.write("\n")
            f.flush()
        os.replace(tmp_path, final_path)
    except Exception:
        with contextlib.suppress(OSError):
            os.unlink(tmp_path)
        raise
    return final_path


def _update_board_meta_fenced(
    threads_file: str,
    tid: str,
    run_id: str,
    patch: dict[str, Any],
    *,
    require_working: bool = False,
) -> bool:
    if not threads_file or not os.path.exists(threads_file):
        return False
    try:
        with thread_store.store_lock(threads_file, exclusive=True):
            store = thread_store.read_store_unlocked(threads_file)
            th = thread_store.find_thread(store, tid)
            if th is None:
                return False
            meta = th.get("meta") if isinstance(th.get("meta"), dict) else {}
            if run_id and meta.get("run_id") and meta.get("run_id") != run_id:
                return False
            if require_working and meta.get("run_state") not in ("working", "open"):
                return False
            thread_store.apply_meta(th, patch)
            thread_store.write_store_atomic_unlocked(threads_file, store)
            return True
    except (OSError, ValueError):
        return False


def _record_completion(
    spec: dict[str, Any],
    *,
    kind: str,
    text: str,
    conversation_id: str,
    duration_seconds: float | None,
    usage: dict[str, Any] | None,
    exit_code: int,
    error_detail: str = "",
) -> tuple[str | None, bool]:
    """Atomically write `thread_to_super` to `messages.json`, update `threads.json`, and enqueue Super spool."""
    tid = str(spec["tid"])
    run_id = str(spec.get("run_id") or "")
    threads_file = str(spec["threads_file"])
    threads_dir = str(spec["threads_dir"])
    events_dir = str(spec["events_dir"])

    body = thread_store.reply_body(text)
    if kind == "empty":
        archive_text = "（本轮模型返回空正文：AGY headless）"
        short_hint = f"本轮模型返回空正文（AGY headless），请 team peek {tid} 查看日志或 team say 追问。"
    elif kind == "error":
        prefix = f"AGY headless 异常（exit={exit_code}" + (f": {error_detail}" if error_detail else "") + "）"
        archive_text = f"{prefix}\n{body}".strip() if body else prefix
        short_hint = ""
    else:
        archive_text = body
        short_hint = ""

    msg_meta: dict[str, Any] = {
        "source": "agy",
        "status": kind,
        "model": str(spec.get("model") or ""),
        "exit_code": int(exit_code),
    }
    if spec.get("effort"):
        msg_meta["effort"] = str(spec["effort"])
    if spec.get("level"):
        msg_meta["level"] = str(spec["level"])
    if conversation_id:
        msg_meta["session_id"] = conversation_id
    if isinstance(duration_seconds, (int, float)) and duration_seconds >= 0:
        msg_meta["duration_seconds"] = round(float(duration_seconds), 3)
    if isinstance(usage, dict) and usage:
        msg_meta["usage"] = usage
    if error_detail:
        msg_meta["error"] = error_detail[:400]

    stamp_min = _stamp_min()
    stamp_sec = _stamp_sec()
    first_line = (archive_text.splitlines() or [""])[0][:80]
    msg_id: str | None = None
    claimed = False

    with thread_store.store_lock(threads_file, exclusive=True):
        store = thread_store.read_store_unlocked(threads_file)
        th = thread_store.find_thread(store, tid)
        if th is None:
            return None, False
        meta = th.get("meta") if isinstance(th.get("meta"), dict) else {}
        if run_id and meta.get("run_id") and meta.get("run_id") != run_id:
            return None, False
        if meta.get("run_state") not in ("working", "open"):
            return None, False

        msg = thread_store.append_message_locked(
            store,
            th,
            threads_file,
            role="thread_to_super",
            text=archive_text,
            msg_meta=msg_meta,
            threads_dir=threads_dir,
        )
        msg_id = str(msg["id"])
        meta_patch: dict[str, Any] = {
            "run_state": "idle",
            "worker_pid": None,
            "worker_pid_token": None,
            "last_active": stamp_sec,
            "last_report": f"{kind} · {stamp_min} · {first_line}",
        }
        cli_kind = str(spec.get("cli_kind") or "agy").strip().lower()
        runner_name = "pi-headless" if cli_kind == "pi" else "agy-headless"
        if conversation_id:
            meta_patch["session_id"] = conversation_id
            meta_patch["session_kind"] = cli_kind
            if spec.get("cwd"):
                meta_patch["session_cwd"] = str(spec["cwd"])
        thread_store.apply_meta(th, meta_patch)
        thread_store.write_store_atomic_unlocked(threads_file, store)
        claimed = True

    if not claimed or not msg_id:
        return None, False

    msg_path = thread_store.messages_file_path(tid, data_path=threads_file, threads_dir=threads_dir)
    if short_hint:
        body_short = short_hint
    elif kind == "error" and not body:
        body_short = f"{archive_text}，请 team peek {tid} 查看日志。"
    else:
        body_short = thread_store.format_worker_delivery(tid, msg_id, archive_text, msg_path=msg_path)

    spool_event = {
        "version": 1,
        "source": runner_name,
        "already_recorded": True,
        "tid": tid,
        "run_id": run_id,
        "msg_id": msg_id,
        "kind": kind,
        "body_short": body_short,
        "key": f"w:{runner_name}|{tid}|{run_id or int(time.time())}|{msg_id}",
        "ts": time.time(),
    }
    _write_spool_notification(events_dir, spool_event)
    return msg_id, True


def _run_single_attempt(
    spec: dict[str, Any],
    *,
    prompt: str,
    resume_sid: str | None,
    state: dict[str, Any],
    state_path: str,
    progress_path: str,
    cancel_flag: dict[str, Any],
    child_holder: dict[str, Any],
) -> dict[str, Any]:
    tid = str(spec["tid"])
    run_id = str(spec.get("run_id") or "")
    threads_file = str(spec["threads_file"])
    pane_cwd = str(spec.get("pane_cwd") or spec.get("cwd") or os.getcwd())
    cli_kind = str(spec.get("cli_kind") or "agy").strip().lower()
    if cli_kind == "pi":
        cmd = build_pi_print_cmd(
            prompt,
            pi_bin=spec.get("pi_bin"),
            model=spec.get("model"),
            effort=spec.get("effort"),
            resume_sid=resume_sid,
        )
    else:
        cmd = build_agy_print_cmd(
            prompt,
            agy_bin=spec.get("agy_bin"),
            model=spec.get("model"),
            effort=spec.get("effort"),
            resume_sid=resume_sid,
        )
    attempt_started = time.time()

    mode_label = f"resume={resume_sid[:8]}" if resume_sid else "fresh"
    _append_progress(
        progress_path,
        f"=== [{_stamp_sec()}] {tid} start ({mode_label} model={spec.get('model') or ''} cwd={pane_cwd}) ===",
    )

    proc = subprocess.Popen(
        cmd,
        cwd=pane_cwd,
        stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        bufsize=1,
    )
    child_holder["proc"] = proc
    state["child_pid"] = proc.pid
    state["updated_at"] = _stamp_sec()
    _write_json_atomic(state_path, state)

    stderr_chunks: list[str] = []

    def _drain_stderr() -> None:
        if proc.stderr is None:
            return
        try:
            for chunk in proc.stderr:
                if len(stderr_chunks) < 200:
                    stderr_chunks.append(chunk)
        except OSError:
            pass

    err_thread = threading.Thread(target=_drain_stderr, daemon=True)
    err_thread.start()

    got_init = False
    conv_id = str(resume_sid or "").strip()
    result_obj: dict[str, Any] | None = None
    delta_buf: list[str] = []
    pi_last_text = ""
    pi_error = ""
    pi_turns = 0

    def _flush_delta() -> None:
        if not delta_buf:
            return
        text = "".join(delta_buf).strip()
        delta_buf.clear()
        if text:
            preview = " ".join(text.splitlines())
            if len(preview) > 200:
                preview = preview[:200] + "…"
            _append_progress(progress_path, f"[{_stamp_hms()}] response: {preview}")

    assert proc.stdout is not None
    try:
        for raw_line in proc.stdout:
            line = raw_line.strip()
            if not line:
                continue
            now_s = _stamp_sec()
            state["last_event_at"] = time.time()
            state["updated_at"] = now_s
            try:
                ev = json.loads(line)
            except ValueError:
                _append_progress(progress_path, f"[{_stamp_hms()}] raw: {line[:240]}")
                continue
            if not isinstance(ev, dict):
                continue
            if cli_kind == "pi":
                ptype = ev.get("type")
                if ptype == "session":
                    got_init = True
                    init_sid = str(ev.get("id") or "").strip().lower()
                    if init_sid:
                        conv_id = init_sid
                    state["status"] = "running"
                    state["init_received"] = True
                    state["conversation_id"] = conv_id
                    _write_json_atomic(state_path, state)
                    _append_progress(
                        progress_path,
                        f"[{_stamp_hms()}] init sid={conv_id[:8] if conv_id else '-'} model={state.get('model') or ''}",
                    )
                    if conv_id:
                        patch = {
                            "session_id": conv_id,
                            "session_kind": "pi",
                            "last_active": now_s,
                        }
                        if spec.get("cwd"):
                            patch["session_cwd"] = str(spec["cwd"])
                        _update_board_meta_fenced(threads_file, tid, run_id, patch)
                elif ptype == "tool_execution_start":
                    tname = str(ev.get("toolName") or "tool")
                    state["step_count"] = int(state.get("step_count") or 0) + 1
                    state["last_step_type"] = "tool"
                    state["last_tool"] = tname
                    brief = _brief_params(ev.get("args"))
                    _append_progress(
                        progress_path,
                        f"[{_stamp_hms()}] step {state['step_count']} TOOL START {tname}"
                        + (f" ({brief})" if brief else ""),
                    )
                    _write_json_atomic(state_path, state)
                elif ptype == "tool_execution_end":
                    tname = str(ev.get("toolName") or state.get("last_tool") or "tool")
                    dur_ms = ev.get("durationMs")
                    dur_s = f" ({dur_ms / 1000.0:.1f}s)" if isinstance(dur_ms, (int, float)) else ""
                    _append_progress(
                        progress_path,
                        f"[{_stamp_hms()}] step {state.get('step_count', 0)} TOOL DONE  {tname}{dur_s}",
                    )
                    _write_json_atomic(state_path, state)
                elif ptype == "message_end":
                    msg = ev.get("message") if isinstance(ev.get("message"), dict) else {}
                    if msg.get("role") == "assistant":
                        pi_turns += 1
                        if isinstance(msg.get("usage"), dict):
                            state["usage"] = msg["usage"]
                        if msg.get("stopReason") == "error" or msg.get("errorMessage"):
                            pi_error = str(msg.get("errorMessage") or msg.get("stopReason") or "error")
                        content = msg.get("content")
                        parts: list[str] = []
                        if isinstance(content, str) and content.strip():
                            parts.append(content.strip())
                        elif isinstance(content, list):
                            for blk in content:
                                if isinstance(blk, dict) and blk.get("type") == "text":
                                    txt = blk.get("text")
                                    if isinstance(txt, str) and txt.strip():
                                        parts.append(txt.strip())
                        if parts:
                            pi_last_text = "\n\n".join(parts)
                            preview = " ".join(pi_last_text.splitlines())
                            if len(preview) > 200:
                                preview = preview[:200] + "…"
                            _append_progress(progress_path, f"[{_stamp_hms()}] response: {preview}")
                        _write_json_atomic(state_path, state)
                elif ptype == "agent_end":
                    msgs = ev.get("messages") if isinstance(ev.get("messages"), list) else []
                    for msg in reversed(msgs):
                        if not isinstance(msg, dict) or msg.get("role") != "assistant":
                            continue
                        if msg.get("stopReason") == "error" or msg.get("errorMessage"):
                            pi_error = str(msg.get("errorMessage") or msg.get("stopReason") or pi_error)
                        content = msg.get("content")
                        parts = []
                        if isinstance(content, str) and content.strip():
                            parts.append(content.strip())
                        elif isinstance(content, list):
                            for blk in content:
                                if isinstance(blk, dict) and blk.get("type") == "text":
                                    txt = blk.get("text")
                                    if isinstance(txt, str) and txt.strip():
                                        parts.append(txt.strip())
                        if parts:
                            pi_last_text = "\n\n".join(parts)
                            break
                continue
            etype = ev.get("event")
            if etype == "init":
                got_init = True
                init_cid = str(ev.get("conversation_id") or "").strip().lower()
                init_body = ev.get("init") if isinstance(ev.get("init"), dict) else {}
                if init_cid:
                    conv_id = init_cid
                state["status"] = "running"
                state["init_received"] = True
                state["conversation_id"] = conv_id
                if init_body.get("model"):
                    state["model"] = str(init_body["model"])
                _write_json_atomic(state_path, state)
                _append_progress(
                    progress_path,
                    f"[{_stamp_hms()}] init cid={conv_id[:8] if conv_id else '-'} model={state.get('model') or ''}",
                )
                if conv_id:
                    patch = {
                        "session_id": conv_id,
                        "session_kind": "agy",
                        "last_active": now_s,
                    }
                    if spec.get("cwd"):
                        patch["session_cwd"] = str(spec["cwd"])
                    _update_board_meta_fenced(threads_file, tid, run_id, patch)
            elif etype == "step_update":
                su = ev.get("step_update") if isinstance(ev.get("step_update"), dict) else {}
                st_type = str(su.get("step_type") or "")
                st_state = str(su.get("state") or "")
                st_idx = su.get("step_index")
                if isinstance(st_idx, int):
                    state["step_count"] = max(int(state.get("step_count") or 0), st_idx + 1)
                state["last_step_type"] = st_type
                if st_type == "tool":
                    _flush_delta()
                    tname = str(su.get("tool_name") or (su.get("tool_info") or {}).get("name") or "tool")
                    tinfo = su.get("tool_info") if isinstance(su.get("tool_info"), dict) else {}
                    state["last_tool"] = tname
                    if st_state == "ACTIVE":
                        brief = _brief_params(tinfo.get("parameters"))
                        _append_progress(
                            progress_path,
                            f"[{_stamp_hms()}] step {st_idx} TOOL START {tname}" + (f" ({brief})" if brief else ""),
                        )
                    elif st_state == "DONE":
                        dur = su.get("duration_seconds")
                        dur_s = f" ({dur:.1f}s)" if isinstance(dur, (int, float)) else ""
                        _append_progress(progress_path, f"[{_stamp_hms()}] step {st_idx} TOOL DONE  {tname}{dur_s}")
                    _write_json_atomic(state_path, state)
                elif st_type == "agent_response":
                    delta = su.get("text_delta")
                    if isinstance(delta, str) and delta:
                        delta_buf.append(delta)
                    if st_state == "DONE":
                        _flush_delta()
                        usage = su.get("usage")
                        if isinstance(usage, dict):
                            state["usage"] = usage
                        _write_json_atomic(state_path, state)
            elif etype == "result":
                _flush_delta()
                res = ev.get("result") if isinstance(ev.get("result"), dict) else {}
                result_obj = res
                res_cid = str(res.get("conversation_id") or "").strip().lower()
                if res_cid:
                    conv_id = res_cid
                state["conversation_id"] = conv_id
                if isinstance(res.get("usage"), dict):
                    state["usage"] = res["usage"]
                status_s = str(res.get("status") or "")
                dur = res.get("duration_seconds")
                dur_s = f" {dur:.1f}s" if isinstance(dur, (int, float)) else ""
                err_s = f" err={res.get('error')}" if res.get("error") else ""
                _append_progress(
                    progress_path,
                    f"[{_stamp_hms()}] result status={status_s}{dur_s} turns={res.get('num_turns', '')}{err_s}",
                )
    finally:
        _flush_delta()
        try:
            proc.stdout.close()
        except OSError:
            pass
        rc = proc.wait()
        err_thread.join(timeout=2.0)
        if proc.stderr is not None:
            try:
                proc.stderr.close()
            except OSError:
                pass
        child_holder["proc"] = None

    stderr_text = "".join(stderr_chunks).strip()
    if stderr_text:
        _append_progress(progress_path, f"[{_stamp_hms()}] stderr: {stderr_text[:400]}")

    if cli_kind == "pi" and result_obj is None:
        dur_sec = max(0.0, time.time() - attempt_started)
        ok = (rc == 0 and not pi_error)
        result_obj = {
            "status": "SUCCESS" if ok else "ERROR",
            "response": pi_last_text,
            "conversation_id": conv_id,
            "duration_seconds": dur_sec,
            "num_turns": pi_turns,
            "usage": state.get("usage"),
            "error": pi_error or (stderr_text if rc != 0 else ""),
        }
        _append_progress(
            progress_path,
            f"[{_stamp_hms()}] result status={result_obj['status']} {dur_sec:.1f}s turns={pi_turns}"
            + (f" err={result_obj['error'][:160]}" if result_obj["error"] else ""),
        )

    return {
        "exit_code": rc,
        "got_init": got_init,
        "conversation_id": conv_id,
        "result": result_obj,
        "stderr": stderr_text,
        "cancelled": bool(cancel_flag.get("cancelled")),
    }


def _looks_like_resume_failure(attempt: dict[str, Any]) -> bool:
    if attempt.get("cancelled"):
        return False
    res = attempt.get("result") or {}
    status = str(res.get("status") or "").upper()
    if status == "SUCCESS" and attempt.get("exit_code") == 0:
        return False
    err_blob = f"{res.get('error') or ''}\n{attempt.get('stderr') or ''}"
    if RESUME_FAIL_RE.search(err_blob):
        return True
    if not attempt.get("got_init") and attempt.get("exit_code") != 0 and "conflicts with" not in err_blob.lower():
        return True
    return False


def run_worker_from_spec(spec_path: str) -> int:
    with open(spec_path, "r", encoding="utf-8") as f:
        spec = json.load(f)

    tid = str(spec["tid"])
    run_id = str(spec.get("run_id") or "")
    threads_file = str(spec["threads_file"])
    threads_dir = str(spec["threads_dir"])
    state_path = worker_state_path(tid, threads_dir)
    progress_path = worker_progress_path(tid, threads_dir)

    pid = os.getpid()
    pid_token = proc_compat.proc_identity_token(pid) or ""
    started_ts = time.time()
    state: dict[str, Any] = {
        "version": 1,
        "tid": tid,
        "run_id": run_id,
        "pid": pid,
        "pid_token": pid_token,
        "child_pid": None,
        "status": "starting",
        "init_received": False,
        "conversation_id": str(spec.get("resume_sid") or "").strip().lower(),
        "model": str(spec.get("model") or ""),
        "effort": str(spec.get("effort") or ""),
        "level": str(spec.get("level") or ""),
        "cwd": str(spec.get("cwd") or ""),
        "started_at": _stamp_sec(),
        "started_epoch": started_ts,
        "updated_at": _stamp_sec(),
        "last_event_at": started_ts,
        "step_count": 0,
        "last_step_type": "",
        "last_tool": "",
        "exit_code": None,
        "error": "",
    }
    cli_kind = str(spec.get("cli_kind") or "agy").strip().lower()
    runner_name = "pi-headless" if cli_kind == "pi" else "agy-headless"
    state["runner"] = runner_name
    _write_json_atomic(state_path, state)
    _update_board_meta_fenced(
        threads_file,
        tid,
        run_id,
        {"worker_pid": pid, "worker_pid_token": pid_token, "runner": runner_name},
        require_working=True,
    )

    cancel_flag = {"cancelled": False}
    child_holder: dict[str, Any] = {"proc": None}

    def _handle_term(signum, frame):
        cancel_flag["cancelled"] = True
        child = child_holder.get("proc")
        if child is not None and child.poll() is None:
            with contextlib.suppress(ProcessLookupError, PermissionError, OSError):
                child.terminate()

    signal.signal(signal.SIGTERM, _handle_term)
    signal.signal(signal.SIGINT, _handle_term)

    resume_sid = str(spec.get("resume_sid") or "").strip() or None
    prompt = str(spec.get("prompt") or "")
    fallback_prompt = str(spec.get("fallback_prompt") or prompt)

    try:
        attempt = _run_single_attempt(
            spec,
            prompt=prompt,
            resume_sid=resume_sid,
            state=state,
            state_path=state_path,
            progress_path=progress_path,
            cancel_flag=cancel_flag,
            child_holder=child_holder,
        )
        if resume_sid and spec.get("allow_resume_fallback") and _looks_like_resume_failure(attempt):
            _append_progress(
                progress_path,
                f"[{_stamp_hms()}] resume {resume_sid[:8]} failed; retrying fresh without --resume",
            )
            _update_board_meta_fenced(
                threads_file,
                tid,
                run_id,
                {"session_id": None, "session_kind": None, "session_cwd": None},
            )
            state["conversation_id"] = ""
            state["init_received"] = False
            attempt = _run_single_attempt(
                spec,
                prompt=fallback_prompt,
                resume_sid=None,
                state=state,
                state_path=state_path,
                progress_path=progress_path,
                cancel_flag=cancel_flag,
                child_holder=child_holder,
            )
    except Exception as exc:
        if cancel_flag["cancelled"]:
            attempt = {"exit_code": 143, "cancelled": True, "conversation_id": state.get("conversation_id", ""), "result": None, "stderr": ""}
        else:
            _append_progress(progress_path, f"[{_stamp_hms()}] runner exception: {exc}")
            attempt = {"exit_code": 1, "cancelled": False, "conversation_id": state.get("conversation_id", ""), "result": None, "stderr": str(exc)}

    if cancel_flag["cancelled"] or attempt.get("cancelled"):
        state["status"] = "cancelled"
        state["exit_code"] = attempt.get("exit_code")
        state["child_pid"] = None
        state["updated_at"] = _stamp_sec()
        _write_json_atomic(state_path, state)
        _append_progress(progress_path, f"[{_stamp_hms()}] cancelled by SIGTERM")
        _update_board_meta_fenced(
            threads_file,
            tid,
            run_id,
            {"run_state": "ended", "worker_pid": None, "worker_pid_token": None, "last_active": _stamp_sec()},
        )
        return 0

    res = attempt.get("result") if isinstance(attempt.get("result"), dict) else {}
    rc = int(attempt.get("exit_code") if attempt.get("exit_code") is not None else 1)
    status_str = str(res.get("status") or "").upper()
    response_text = str(res.get("response") or "")
    err_detail = str(res.get("error") or attempt.get("stderr") or "").strip()
    conv_id = str(attempt.get("conversation_id") or state.get("conversation_id") or "").strip().lower()
    dur = res.get("duration_seconds")
    usage = res.get("usage") if isinstance(res.get("usage"), dict) else state.get("usage")

    if status_str == "SUCCESS" and rc == 0:
        kind = "auto" if response_text.strip() else "empty"
    else:
        kind = "error"

    msg_id, recorded = _record_completion(
        spec,
        kind=kind,
        text=response_text,
        conversation_id=conv_id,
        duration_seconds=dur if isinstance(dur, (int, float)) else (time.time() - started_ts),
        usage=usage if isinstance(usage, dict) else None,
        exit_code=rc,
        error_detail=err_detail,
    )
    state["status"] = "done" if kind in ("auto", "empty") else "error"
    state["exit_code"] = rc
    state["child_pid"] = None
    state["conversation_id"] = conv_id
    state["error"] = err_detail[:400] if kind == "error" else ""
    if msg_id:
        state["msg_id"] = msg_id
    state["recorded"] = recorded
    state["finished_at"] = _stamp_sec()
    state["updated_at"] = _stamp_sec()
    _write_json_atomic(state_path, state)
    return 0 if kind in ("auto", "empty") else 1


def start_detached_worker(
    spec: dict[str, Any],
    *,
    wait_init_sec: float | None = None,
) -> tuple[int, str, dict[str, Any]]:
    """Write launch spec and spawn `lib/agy_worker.py` detached; wait briefly for `init`."""
    tid = str(spec["tid"])
    threads_dir = str(spec["threads_dir"])
    os.makedirs(os.path.join(threads_dir, f"{tid}.d"), mode=0o700, exist_ok=True)
    spec_path = worker_spec_path(tid, threads_dir)
    state_path = worker_state_path(tid, threads_dir)
    runner_log = worker_runner_log_path(tid, threads_dir)
    _write_json_atomic(spec_path, spec)

    log_fh = open(runner_log, "a", encoding="utf-8")
    try:
        proc = subprocess.Popen(
            [sys.executable, os.path.realpath(__file__), "--spec", spec_path],
            stdin=subprocess.DEVNULL,
            stdout=log_fh,
            stderr=log_fh,
            start_new_session=True,
            close_fds=True,
        )
    finally:
        log_fh.close()

    pid = proc.pid
    pid_token = proc_compat.proc_identity_token(pid) or ""
    run_id = str(spec.get("run_id") or "")

    wait_limit = DEFAULT_INIT_WAIT_SEC if wait_init_sec is None else max(0.0, float(wait_init_sec))
    deadline = time.monotonic() + wait_limit
    latest_state: dict[str, Any] = {}
    while time.monotonic() < deadline:
        st = read_worker_state(tid, threads_dir)
        if isinstance(st, dict) and st.get("run_id") == run_id:
            latest_state = st
            if st.get("init_received") or st.get("status") in ("done", "error", "cancelled"):
                break
        if proc.poll() is not None:
            st = read_worker_state(tid, threads_dir)
            if isinstance(st, dict) and st.get("run_id") == run_id:
                latest_state = st
            break
        time.sleep(0.05)

    return pid, pid_token, latest_state


def format_peek_output(
    tid: str,
    threads_dir: str,
    *,
    lines: int | None = None,
    meta: dict[str, Any] | None = None,
) -> str:
    state = read_worker_state(tid, threads_dir) or {}
    alive = is_worker_alive(meta or state)
    status = state.get("status") or (meta or {}).get("run_state") or "unknown"
    pid = (meta or {}).get("worker_pid") or state.get("pid") or "-"
    cid = state.get("conversation_id") or (meta or {}).get("session_id") or "-"
    model = state.get("model") or (meta or {}).get("model") or "-"
    last_tool = state.get("last_tool") or "-"
    steps = state.get("step_count", 0)
    runner_label = (meta or {}).get("runner") or state.get("runner") or "agy-headless"
    header = (
        f"[{tid} · {runner_label}] status={status} alive={'yes' if alive else 'no'} "
        f"pid={pid} sid={str(cid)[:8]} model={model} steps={steps} last_tool={last_tool}"
    )
    log_path = worker_progress_path(tid, threads_dir)
    max_lines = 40 if lines is None else max(1, int(lines))
    tail_lines: list[str] = []
    if os.path.isfile(log_path):
        try:
            with open(log_path, "r", encoding="utf-8", errors="replace") as f:
                all_lines = f.read().splitlines()
            tail_lines = all_lines[-max_lines:]
        except OSError:
            pass
    if tail_lines:
        return header + "\n" + "\n".join(tail_lines)
    return header + "\n（暂无进度日志）"


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(prog="agy_worker", description="Headless AGY stream-json worker runner")
    parser.add_argument("--spec", required=True, help="Path to agy-run.json launch spec")
    args = parser.parse_args(argv)
    return run_worker_from_spec(args.spec)


if __name__ == "__main__":
    raise SystemExit(main())

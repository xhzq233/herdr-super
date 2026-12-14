#!/usr/bin/env python3
"""Headless AGY and Codex worker runner.

Lifecycle per turn:
1. `team run` / `team say` writes `threads/<tid>.d/agy-run.json` and spawns this
   module detached (`start_new_session=True`).
2. Team AGY Workers prefer ACP for live steering. Before a prompt has been
   sent, older clients may fall back to:
     agy --output-format stream-json --dangerously-skip-permissions
         [--resume <cid>] [--model <model>] [--effort <effort>]
         -p <prompt>
   strictly keeping `-p <prompt>` last, omitting `--effort` when `--model`
   already carries an effort suffix (`-low|-medium|-high|-xhigh|-max`), and
   never passing `--add-dir` so the worker loads only its target `cwd`.
   Legacy Codex specs still use `codex exec --json` with optional `resume <sid>`.
   New Codex Workers use Herdr TUI and lib/codex_worker.py instead.
3. First `init` or `thread.started` event immediately persists `conversation_id` -> `meta.session_id`.
4. Tool and response events stream readable progress into `threads/<tid>.d/agy-progress.log`
   and `threads/<tid>.d/agy-worker.json` (for `team peek` / `team ls` / `team watch`).
5. Turn completion atomically records a `thread_to_super` message in
   `threads/<tid>.d/messages.json`, updates `state/threads.json` (`run_state="idle"`),
   writes a notification spool file into `$SUPER_HOME/jobs/thread-events/` for
   `super-trajectory-sync.py` Stage 3 FIFO delivery, and exits cleanly (0 residual RAM).
6. `SIGTERM` (from `team close` / replacement) forwards `SIGTERM` to the child, clears runtime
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

from lib import agy_acp, proc_compat, super_config, thread_store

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


RUNNER_NAMES = {runner.removesuffix("-headless"): runner for runner in super_config.HEADLESS_RUNNERS}
WORKER_DISPLAY_LABELS = {"agy": "AGY headless", "codex": "Codex headless"}


def runner_name_for(cli_kind: str | None) -> str:
    kind = str(cli_kind or "agy").strip().lower()
    if kind not in RUNNER_NAMES:
        raise ValueError(f"Unsupported headless CLI: {kind!r}")
    return RUNNER_NAMES[kind]


def _check_worker_kind(spec):
    kind = str(spec.get("cli_kind") or "agy").strip().lower()
    home = os.path.dirname(os.path.abspath(spec["threads_dir"]))
    if kind not in RUNNER_NAMES or kind not in super_config.enabled_kinds(super_config.load_config(home)):
        raise ValueError(f"Worker CLI {kind!r} 不可用，请检查 super.json 的 disabled_kinds")
    return kind


def worker_display_label(cli_kind: str | None) -> str:
    return WORKER_DISPLAY_LABELS[str(cli_kind or "agy").strip().lower()]


def agy_bin_path(override: str | None = None) -> str:
    return str(override or os.environ.get("SUPER_AGY_BIN") or "agy").strip() or "agy"


def codex_bin_path(override: str | None = None) -> str:
    return str(override or os.environ.get("SUPER_CODEX_BIN") or os.environ.get("CODEX_BIN") or "codex").strip() or "codex"


def build_codex_exec_cmd(
    prompt: str,
    *,
    codex_bin: str | None = None,
    model: str | None = None,
    effort: str | None = None,
    resume_sid: str | None = None,
) -> list[str]:
    """Build `codex exec --json` headless argv.

    Fresh:  codex exec --json --skip-git-repo-check --dangerously-bypass-approvals-and-sandbox [-m M] [-c model_reasoning_effort=E] -- <prompt>
    Resume: codex exec ... resume <session_id> -- <prompt>
    """
    cmd = [codex_bin_path(codex_bin), "exec", "--json", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox"]
    m = str(model or "").strip()
    if m:
        cmd += ["-m", m]
    e = str(effort or "").strip()
    if e:
        cmd += ["-c", f"model_reasoning_effort={e}"]
    sid = str(resume_sid or "").strip()
    if sid:
        cmd += ["resume", sid]
    cmd += ["--", str(prompt or "")]
    return cmd


def build_agy_print_cmd(
    prompt: str,
    *,
    agy_bin: str | None = None,
    model: str | None = None,
    effort: str | None = None,
    resume_sid: str | None = None,
    extra_args: list[str] | None = None,
) -> list[str]:
    """Build `agy` print-mode argv: flags first, `-p <prompt>` strictly last."""
    cmd = [
        agy_bin_path(agy_bin),
        "--output-format",
        "stream-json",
        "--dangerously-skip-permissions",
    ]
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
    """Terminate a running headless worker cleanly via SIGTERM (fallback SIGKILL).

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
    for key in ("CommandLine", "command", "Path", "TargetFile", "Query", "Pattern", "Description", "Prompt"):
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
            th = thread_store.find_thread(store, thread_store.split_target(tid)[0])
            if th is None:
                return False
            meta = thread_store.worker_meta(th, tid)
            if run_id and meta.get("run_id") != run_id:
                return False
            if require_working and meta.get("run_state") not in ("working", "open"):
                return False
            thread_store.apply_worker_meta(th, tid, patch)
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
    """Publish a completed turn, or only update progress for an AGY background stop."""
    tid = str(spec["tid"])
    run_id = str(spec.get("run_id") or "")
    threads_file = str(spec["threads_file"])
    threads_dir = str(spec["threads_dir"])
    events_dir = str(spec["events_dir"])

    card, name = thread_store.split_target(tid)
    peek_target = f"{card} --name {name}" if name else card
    body = thread_store.reply_body(text)
    progress = None
    if kind == "partial" and spec.get("cli_kind", "agy") == "agy":
        # No message ID, unread count, delivery or Super turn for a waiting tool.
        progress = thread_store.agy_progress_text(body)
        if not progress:
            return None, False
        if not progress.startswith("【需要决策】"):
            updated = _update_board_meta_fenced(
                threads_file, tid, run_id, {"agy_progress": progress, "agy_progress_at": thread_store.now_iso()},
                require_working=True)
            return None, updated
        kind = "decision"
    display_label = worker_display_label(spec.get("cli_kind"))
    if kind == "empty":
        archive_text = f"（本轮模型返回空正文：{display_label}）"
        short_hint = f"本轮模型返回空正文（{display_label}），请 team peek {peek_target} 查看日志或 team say 追问。"
    elif kind == "error":
        prefix = f"{display_label} 异常（exit={exit_code}" + (f": {error_detail}" if error_detail else "") + ")"
        archive_text = f"{prefix}\n{body}".strip() if body else prefix
        short_hint = ""
    else:
        archive_text = body
        short_hint = ""

    cli_kind = str(spec.get("cli_kind") or "agy").strip().lower()
    msg_meta: dict[str, Any] = {
        "source": cli_kind,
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
        th = thread_store.find_thread(store, thread_store.split_target(tid)[0])
        if th is None:
            return None, False
        meta = thread_store.worker_meta(th, tid)
        if run_id and meta.get("run_id") != run_id:
            return None, False
        if meta.get("run_state") not in ("working", "open"):
            return None, False

        msg = thread_store.append_message_locked(
            store,
            th,
            threads_file,
            role="thread_to_super",
            text=archive_text,
            msg_meta=thread_store.worker_message(tid, msg_meta),
            threads_dir=threads_dir,
        )
        msg_id = str(msg["id"])
        meta_patch: dict[str, Any] = {
            "last_output_id": msg_id, "last_output_status": kind,
            "run_state": "idle",
            "worker_pid": None,
            "worker_pid_token": None,
            "last_active": stamp_sec,
            "last_report": f"{kind} · {stamp_min} · {first_line}",
        }
        meta_patch["agy_progress"] = progress
        meta_patch["agy_progress_at"] = msg["ts"] if progress else None
        if kind in ("partial", "decision"):
            for key in ("run_state", "worker_pid", "worker_pid_token"):
                meta_patch.pop(key)
        if conversation_id:
            meta_patch["session_id"] = conversation_id
            meta_patch["session_kind"] = cli_kind
            if spec.get("cwd"):
                meta_patch["session_cwd"] = str(spec["cwd"])
        thread_store.apply_worker_meta(th, tid, meta_patch)
        thread_store.write_store_atomic_unlocked(threads_file, store)
        claimed = True

    if not claimed or not msg_id:
        return None, False

    msg_path = thread_store.messages_file_path(th["id"], data_path=threads_file, threads_dir=threads_dir)
    if short_hint:
        body_short = short_hint
    elif kind == "error" and not body:
        body_short = f"{archive_text}，请 team peek {peek_target} 查看日志。"
    else:
        body_short = thread_store.format_worker_delivery(card, msg_id, archive_text, msg_path=msg_path)

    runner_name = runner_name_for(spec.get("cli_kind"))

    spool_event = {
        "version": 1,
        "source": runner_name,
        "already_recorded": True,
        "tid": card, "worker_name": name,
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
    cli_kind = _check_worker_kind(spec)
    agy_bin = agy_bin_path(spec.get("agy_bin"))
    if cli_kind == "agy" and spec.get("use_acp") and agy_acp.supported(agy_bin, pane_cwd):
        def log(text):
            _append_progress(progress_path, f"[{_stamp_hms()}] {text}")

        def ready(sid, pid, path):
            state.update(status="running", init_received=True, child_pid=pid, conversation_id=sid,
                         steer_socket=path, last_event_at=time.time(), updated_at=_stamp_sec())
            _update_board_meta_fenced(threads_file, tid, run_id, {
                "session_id": sid, "session_kind": "agy", "session_cwd": spec["cwd"],
                "last_active": _stamp_sec(),
            }, require_working=True)
            _write_json_atomic(state_path, state)
            log(f"ACP init cid={sid[:8]} model={state['model']}")

        def update(event):
            typ = event.get("sessionUpdate")
            if typ == "super_background" and not cancel_flag["cancelled"]:
                log("后台进度 " + thread_store.agy_progress_text(event["body"]))
                _record_completion(spec, kind="partial", conversation_id=event["sid"],
                                   text=event["body"],
                                   duration_seconds=None, usage=None, exit_code=0)
            elif typ == "tool_call":
                state["step_count"] += 1
                state["last_tool"] = str(event.get("title") or "tool")[:140]
                log(f"TOOL START {state['last_tool']}")
            elif typ == "tool_call_update" and event.get("status") in ("completed", "failed"):
                log(f"TOOL {event['status']}")
            elif time.time() - state["last_event_at"] < 1:
                return
            state.update(last_step_type=typ, last_event_at=time.time(), updated_at=_stamp_sec())
            _write_json_atomic(state_path, state)

        try:
            acp_spec = dict(spec, effort="") if model_has_effort_suffix(spec.get("model")) else spec
            result = agy_acp.run(acp_spec, agy_bin, pane_cwd, resume_sid,
                                 prompt, child_holder, cancel_flag, ready, update, log)
        finally:
            state.pop("steer_socket", None)
        if result is not None:
            log("ACP cancelled" if result.get("cancelled") else "ACP result status=SUCCESS")
            return result
        _check_worker_kind(spec)
    if cancel_flag["cancelled"]:
        return {"cancelled": True}
    if cli_kind == "codex":
        cmd = build_codex_exec_cmd(
            prompt,
            codex_bin=spec.get("codex_bin"),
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
    codex_last_text = ""
    codex_error = ""
    codex_turns = 0
    codex_step = -1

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
            if cli_kind == "codex":
                event_type = str(ev.get("type") or "")
                item = ev.get("item") if isinstance(ev.get("item"), dict) else {}
                item_type = str(item.get("type") or "")
                if event_type == "thread.started":
                    got_init = True
                    init_sid = str(ev.get("thread_id") or "").strip().lower()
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
                            "session_kind": cli_kind,
                            "last_active": now_s,
                        }
                        if spec.get("cwd"):
                            patch["session_cwd"] = str(spec["cwd"])
                        _update_board_meta_fenced(threads_file, tid, run_id, patch)
                elif event_type == "error":
                    codex_error = str(ev.get("message") or ev.get("error") or codex_error or "codex error")
                    _append_progress(progress_path, f"[{_stamp_hms()}] error: {codex_error[:200]}")
                elif item_type == "agent_message" and event_type == "item.completed":
                    txt = item.get("text")
                    if isinstance(txt, str) and txt.strip():
                        codex_last_text = txt.strip()
                        preview = " ".join(codex_last_text.splitlines())
                        if len(preview) > 200:
                            preview = preview[:200] + "…"
                        _append_progress(progress_path, f"[{_stamp_hms()}] response: {preview}")
                elif event_type in ("item.started", "item.completed") and item_type not in ("", "reasoning", "agent_message"):
                    start = event_type == "item.started"
                    if start:
                        codex_step += 1
                    tname = item_type or "tool"
                    if tname == "command_execution":
                        tname = "bash"
                    state["step_count"] = max(int(state.get("step_count") or 0), codex_step + 1)
                    state["last_step_type"] = "tool"
                    state["last_tool"] = tname
                    if start:
                        brief = _brief_params({"command": item.get("command")} if item.get("command") else item)
                        _append_progress(
                            progress_path,
                            f"[{_stamp_hms()}] step {codex_step} TOOL START {tname}"
                            + (f" ({brief})" if brief else ""),
                        )
                    else:
                        rc_item = item.get("exit_code")
                        rc_s = f" exit={rc_item}" if isinstance(rc_item, int) else ""
                        _append_progress(
                            progress_path,
                            f"[{_stamp_hms()}] step {codex_step} TOOL DONE  {tname}{rc_s}",
                        )
                    _write_json_atomic(state_path, state)
                elif event_type in ("turn.completed", "turn.failed"):
                    codex_turns += 1
                    usage = ev.get("usage") if isinstance(ev.get("usage"), dict) else {}
                    if usage:
                        state["usage"] = usage
                    err_obj = ev.get("error") if isinstance(ev.get("error"), dict) else {}
                    if event_type == "turn.failed":
                        codex_error = str(err_obj.get("message") or ev.get("message") or codex_error or "turn failed")
                    dur_sec = max(0.0, time.time() - attempt_started)
                    result_obj = {
                        "status": "SUCCESS" if event_type == "turn.completed" else "ERROR",
                        "response": codex_last_text,
                        "conversation_id": conv_id,
                        "duration_seconds": dur_sec,
                        "num_turns": codex_turns,
                        "usage": usage or state.get("usage"),
                        "error": "" if event_type == "turn.completed" else codex_error,
                    }
                    _append_progress(
                        progress_path,
                        f"[{_stamp_hms()}] result status={result_obj['status']} {dur_sec:.1f}s turns={codex_turns}"
                        + (f" err={codex_error[:160]}" if codex_error else ""),
                    )
                    _write_json_atomic(state_path, state)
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

    if cli_kind == "codex" and result_obj is None:
        dur_sec = max(0.0, time.time() - attempt_started)
        ok = (rc == 0 and not codex_error)
        result_obj = {
            "status": "SUCCESS" if ok else "ERROR",
            "response": codex_last_text,
            "conversation_id": conv_id,
            "duration_seconds": dur_sec,
            "num_turns": codex_turns,
            "usage": state.get("usage"),
            "error": codex_error or (stderr_text if rc != 0 else ""),
        }
        _append_progress(
            progress_path,
            f"[{_stamp_hms()}] result status={result_obj['status']} {dur_sec:.1f}s turns={codex_turns}"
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
    runner_name = runner_name_for(cli_kind)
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
            {"run_state": "ended", "worker_pid": None, "worker_pid_token": None, "last_active": _stamp_sec(), "agy_progress": None, "agy_progress_at": None},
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
    _check_worker_kind(spec)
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
    if (meta or {}).get("run_state") == "working" and meta.get("agy_progress"):
        header += "\n最新后台进度：" + meta["agy_progress"]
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
    parser = argparse.ArgumentParser(prog="agy_worker", description="Headless AGY and Codex worker runner")
    parser.add_argument("--spec", required=True, help="Path to agy-run.json launch spec")
    args = parser.parse_args(argv)
    return run_worker_from_spec(args.spec)


if __name__ == "__main__":
    raise SystemExit(main())

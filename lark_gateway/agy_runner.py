"""Optional headless `agy` runner (used only when `backend_mode='headless'`)."""

from __future__ import annotations

import asyncio
import json
import os
import shutil
import signal
import subprocess
from pathlib import Path
from typing import Any

from .storage import GatewayStorage

AGY_STREAM_FLAGS = ["--input-format", "stream-json", "--output-format", "stream-json", "--disable-slash-commands"]


def resolve_agy_binary(explicit: str = "") -> str:
    cand = (explicit or "").strip()
    if cand:
        expanded = os.path.expanduser(cand)
        if os.path.sep in expanded:
            return expanded if (os.path.isfile(expanded) and os.access(expanded, os.X_OK)) else ""
        found = shutil.which(expanded)
        if found:
            return found
    found = shutil.which("agy")
    if found:
        return found
    for p in (Path.home() / ".local" / "bin" / "agy", Path("/usr/local/bin/agy")):
        if p.is_file() and os.access(p, os.X_OK):
            return str(p)
    return ""


def kill_process_tree(proc: Any) -> None:
    if proc.returncode is not None:
        return
    try:
        os.killpg(proc.pid, signal.SIGKILL)
    except Exception:
        pass
    try:
        proc.kill()
    except (ProcessLookupError, OSError):
        pass


def parse_agy_output(stdout: str) -> tuple[str, str]:
    """Parse `agy` stream-json / json output into `(response_text, conversation_id)`."""
    conv_id = ""
    deltas: list[str] = []
    result_obj: dict[str, Any] | None = None
    saw_json = False
    for line in (stdout or "").splitlines():
        line = line.strip()
        if not line or not line.startswith("{"):
            continue
        try:
            ev = json.loads(line)
        except ValueError:
            continue
        if not isinstance(ev, dict):
            continue
        saw_json = True
        kind = ev.get("event")
        if kind == "init":
            conv_id = ev.get("conversation_id") or conv_id
        elif kind == "step_update":
            su = ev.get("step_update") or {}
            conv_id = su.get("conversation_id") or conv_id
            if su.get("step_type") == "agent_response" and su.get("text_delta"):
                deltas.append(str(su["text_delta"]))
        elif kind == "result":
            result_obj = ev.get("result") or {}
            conv_id = result_obj.get("conversation_id") or conv_id
        elif "status" in ev and ("response" in ev or "error" in ev or "structured_output" in ev):
            result_obj = ev
            conv_id = ev.get("conversation_id") or conv_id

    if result_obj is not None:
        status = result_obj.get("status")
        if status and status != "SUCCESS":
            return "", ""
        resp = result_obj.get("response")
        if isinstance(resp, str) and resp.strip():
            return resp.strip(), conv_id
        structured = result_obj.get("structured_output")
        if structured is not None:
            return json.dumps(structured, ensure_ascii=False), conv_id
        if deltas:
            return "".join(deltas).strip(), conv_id
        return "", conv_id

    if deltas:
        return "".join(deltas).strip(), conv_id
    if not saw_json and (stdout or "").strip():
        return stdout.strip(), conv_id
    return "", conv_id


class AgyRunner:
    """Optional headless `agy` executor (no sandbox or plan flags)."""

    def __init__(self, cfg: dict[str, Any], storage: GatewayStorage):
        self.cfg = cfg
        self.storage = storage

    def build_triage_args(
        self,
        *,
        json_schema: str = "",
        timeout: int | None = None,
        model: str = "",
        effort: str = "",
    ) -> list[str]:
        args = list(AGY_STREAM_FLAGS) + ["--dangerously-skip-permissions"]
        m = (model or self.cfg.get("triage_model") or self.cfg.get("agy_model") or "").strip()
        if m:
            args += ["--model", m]
        e = (effort or self.cfg.get("triage_effort") or "").strip()
        if e:
            args += ["--effort", e]
        super_dir = (self.cfg.get("super_dir") or "").strip()
        if super_dir and os.path.isdir(super_dir):
            args += ["--add-dir", super_dir]
        t = int(timeout if timeout is not None else (self.cfg.get("triage_timeout") or 120))
        if t > 0:
            args += ["--print-timeout", f"{t}s"]
        if json_schema:
            args += ["--json-schema", json_schema]
        return args

    def build_session_args(self, sess: dict[str, Any]) -> list[str]:
        args = list(AGY_STREAM_FLAGS) + ["--dangerously-skip-permissions"]
        m = (self.cfg.get("agy_model") or "").strip()
        if m:
            args += ["--model", m]
        e = (self.cfg.get("agy_effort") or "").strip()
        if e:
            args += ["--effort", e]
        super_dir = (self.cfg.get("super_dir") or "").strip()
        if super_dir and os.path.isdir(super_dir):
            args += ["--add-dir", super_dir]
        t = int(self.cfg.get("agy_timeout") or 300)
        if t > 0:
            args += ["--print-timeout", f"{t}s"]
        if sess.get("started") and sess.get("id"):
            args += ["--conversation", str(sess["id"])]
        return args

    async def _exec(self, args: list[str], prompt: str, timeout: int) -> tuple[int, str, str]:
        exe = resolve_agy_binary(str(self.cfg.get("agy_bin") or ""))
        if not exe:
            return -1, "", "未找到 agy 可执行文件"
        cwd = self.cfg.get("super_dir") if os.path.isdir(str(self.cfg.get("super_dir") or "")) else None
        payload = (json.dumps({"event": "user", "message": {"content": prompt}}, ensure_ascii=False) + "\n").encode(
            "utf-8"
        )
        proc = await asyncio.create_subprocess_exec(
            exe,
            *args,
            stdin=asyncio.subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            cwd=cwd,
            start_new_session=True,
        )
        eff_timeout = timeout if (timeout and timeout > 0) else None
        try:
            stdout, stderr = await asyncio.wait_for(proc.communicate(payload), timeout=eff_timeout)
        except asyncio.TimeoutError:
            kill_process_tree(proc)
            try:
                await asyncio.wait_for(proc.wait(), timeout=5)
            except Exception:
                pass
            return -1, "", f"timeout ({timeout}s)"
        except asyncio.CancelledError:
            kill_process_tree(proc)
            try:
                await asyncio.wait_for(proc.wait(), timeout=5)
            except Exception:
                pass
            raise
        return (
            int(proc.returncode or 0),
            stdout.decode("utf-8", errors="replace").strip(),
            stderr.decode("utf-8", errors="replace").strip(),
        )

    async def run_triage(self, prompt: str, *, json_schema: str = "") -> str:
        timeout = int(self.cfg.get("triage_timeout") or 120)
        args = self.build_triage_args(json_schema=json_schema, timeout=timeout)
        rc, out, _ = await self._exec(args, prompt, timeout=timeout)
        if rc != 0:
            return ""
        text, _ = parse_agy_output(out)
        return text

    async def run_session(self, session_key: str, prompt: str) -> str:
        sess = self.storage.session_get(session_key)
        timeout = int(self.cfg.get("agy_timeout") or 300)
        args = self.build_session_args(sess)
        rc, out, _ = await self._exec(args, prompt, timeout=timeout)
        if rc != 0:
            return ""
        text, conv_id = parse_agy_output(out)
        if conv_id and ((not sess["started"]) or conv_id != sess["id"]):
            self.storage.session_upsert(session_key, conv_id, True)
        return text

    def reset_session(self, session_key: str) -> None:
        self.storage.session_reset(session_key)

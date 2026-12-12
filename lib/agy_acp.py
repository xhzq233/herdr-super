"""One AGY ACP process per turn. The runner alone owns its stdin and board writes."""

from __future__ import annotations

import contextlib
import json
import os
import re
import select
import socket
import subprocess
import tempfile
import time

from lib import super_config, thread_store


def supported(executable, cwd):
    # Before 1.5.28 ACP startup could resume unrelated interrupted sessions.
    try:
        probe = subprocess.run([executable, "--version"], cwd=cwd, capture_output=True, timeout=4)
    except (OSError, subprocess.TimeoutExpired):
        return False
    version = re.search(rb"\b(\d+)\.(\d+)\.(\d+)\b", probe.stdout)
    return bool(not probe.returncode and version and tuple(map(int, version.groups())) >= (1, 5, 28))


def steer(state, run_id, text):
    """Acknowledge transport handoff, never retry an ambiguous delivery."""
    path = state.get("steer_socket")
    if not path or not run_id or state.get("run_id") != run_id:
        raise ValueError("当前轮没有可用的 AGY ACP 通道，请等本轮完成")
    with socket.socket(socket.AF_UNIX) as conn:
        conn.settimeout(5)
        conn.connect(path)
        conn.sendall((json.dumps({"run_id": run_id, "text": text}, ensure_ascii=False) + "\n").encode())
        with conn.makefile("rb") as reader:
            reply = json.loads(reader.readline(4096))
        if not reply.get("ok"):
            raise ValueError(reply.get("error") or "AGY 未接收纠偏")


def _accept(listener, spec, sid, submit):
    with listener.accept()[0] as conn:
        conn.settimeout(2)
        try:
            with conn.makefile("rb") as reader:
                req = json.loads(reader.readline(1 << 20))
            text = req["text"]
            if not isinstance(text, str) or not text.strip() or req["run_id"] != spec["run_id"]:
                raise ValueError("纠偏内容为空或已换轮")
            path = spec["threads_file"]
            with thread_store.store_lock(path, exclusive=True):
                store = thread_store.read_store_unlocked(path)
                th = thread_store.find_thread(store, spec["tid"])
                meta = (th or {}).get("meta") or {}
                home = os.path.dirname(os.path.abspath(spec["threads_dir"]))
                if ("agy" not in super_config.enabled_kinds(super_config.load_config(home))
                        or meta.get("kind") != "agy" or meta.get("run_state") != "working"
                        or meta.get("worker_pid") != os.getpid() or meta.get("run_id") != spec["run_id"]):
                    raise ValueError("AGY 已停用或当前轮已变更")
                submit(text)
                msg_meta = {k: meta.get(k) for k in ("level", "model", "effort", "cwd", "machine", "run_id")}
                msg_meta.update(action="say", kind="agy", session_id=sid, resume=False, delivery="steer")
                thread_store.append_message_locked(store, th, path, role="super_to_thread", text=text,
                                                   msg_meta=msg_meta, threads_dir=spec["threads_dir"])
                meta["last_active"] = time.strftime("%Y-%m-%d %H:%M:%S")
                thread_store.write_store_atomic_unlocked(path, store)
            response = {"ok": True}
        except (ValueError, TypeError, KeyError, OSError) as exc:
            response = {"ok": False, "error": str(exc)}
        with contextlib.suppress(OSError):
            conn.sendall((json.dumps(response) + "\n").encode())


class _Client:
    def __init__(self, proc):
        self.proc = proc
        self.buffer = bytearray()
        self.seq = 0

    def send(self, **payload):
        self.proc.stdin.write((json.dumps({"jsonrpc": "2.0", **payload}, ensure_ascii=False) + "\n").encode())
        self.proc.stdin.flush()

    def request(self, method, **params):
        self.seq += 1
        self.send(id=self.seq, method=method, params=params)
        return self.seq

    def receive(self, listener=None, timeout=None):
        while b"\n" not in self.buffer:
            streams = [self.proc.stdout]
            if listener is not None:
                streams.append(listener)
            readable, _, _ = select.select(streams, [], [], timeout)
            if not readable:
                raise TimeoutError("ACP 初始化超时")
            # Consume already available completions before accepting a new correction.
            if self.proc.stdout not in readable:
                return None
            chunk = os.read(self.proc.stdout.fileno(), 65536)
            if not chunk:
                raise EOFError("ACP 进程结束")
            self.buffer.extend(chunk)
        line, _, self.buffer = self.buffer.partition(b"\n")
        msg = json.loads(line)
        if "method" in msg and "id" in msg:
            # Never auto-answer questions or grant client-side permissions.
            if msg["method"] == "session/request_permission":
                self.send(id=msg["id"], result={"outcome": {"outcome": "cancelled"}})
            else:
                self.send(id=msg["id"], error={"code": -32601, "message": "Unsupported client method"})
            return {}
        return msg

    def call(self, method, **params):
        seq = self.request(method, **params)
        deadline = time.monotonic() + 20
        while True:
            msg = self.receive(timeout=max(0, deadline - time.monotonic()))
            if msg.get("id") == seq:
                if "error" in msg:
                    raise ValueError(f"{method}: {msg['error'].get('message', 'failed')}")
                return msg["result"]

    def open_session(self, spec, cwd, resume_sid):
        capabilities = self.call("initialize", protocolVersion=1, clientCapabilities={},
                                 clientInfo={"name": "team", "version": "1"})
        if "resume" not in capabilities.get("agentCapabilities", {}).get("sessionCapabilities", {}):
            raise ValueError("缺少 session/resume")
        if resume_sid:
            self.call("session/resume", sessionId=resume_sid, cwd=cwd, mcpServers=[])
            sid = resume_sid
        else:
            sid = self.call("session/new", cwd=cwd, mcpServers=[])["sessionId"]
        if not sid:
            raise ValueError("缺少 sessionId")
        if spec.get("model"):
            self.call("session/set_model", sessionId=sid, modelId=spec["model"])
        if spec.get("effort"):
            self.call("session/set_config_option", sessionId=sid, configId="thought_level", value=spec["effort"])
        return sid


def run(spec, executable, cwd, resume_sid, prompt, child_holder, cancel, on_ready, on_update, log):
    """Return None only if the old print transport can safely take over before dispatch."""
    start = time.monotonic()
    proc = subprocess.Popen([executable, "acp", "--stdio", "--dangerously-skip-permissions"],
                            cwd=cwd, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                            stderr=subprocess.DEVNULL)
    child_holder["proc"] = proc
    client = _Client(proc)
    sent = False
    try:
        with tempfile.TemporaryDirectory(prefix="team-agy-") as tmp, socket.socket(socket.AF_UNIX) as listener:
            path = os.path.join(tmp, "control")
            listener.bind(path)
            listener.listen(4)
            sid = client.open_session(spec, cwd, resume_sid)
            parts = []

            def submit(text):
                nonlocal current
                current = client.request("session/prompt", sessionId=sid, prompt=[{"type": "text", "text": text}])

            if cancel["cancelled"]:
                return {"cancelled": True}
            current = None
            sent = True
            submit(prompt)
            on_ready(sid, proc.pid, path)
            while not cancel["cancelled"]:
                msg = client.receive(listener)
                if msg is None:
                    previous = current
                    _accept(listener, spec, sid, submit)
                    if previous != current:
                        parts.clear()
                        log("已向运行中的 AGY 提交纠偏")
                    continue
                if msg.get("method") == "session/update":
                    params = msg["params"]
                    if params.get("sessionId") != sid:
                        continue
                    update = params["update"]
                    if update.get("sessionUpdate") == "agent_message_chunk":
                        parts.append(update.get("content", {}).get("text", ""))
                    on_update(update)
                # A steer resolves the *previous* prompt with end_turn. Only
                # the most recently submitted request owns the final answer.
                elif msg.get("id") == current:
                    if "error" in msg:
                        raise RuntimeError(msg["error"].get("message", "ACP prompt failed"))
                    result = msg["result"]
                    if result.get("stopReason") != "end_turn":
                        raise RuntimeError(f"AGY 终止：{result.get('stopReason')}")
                    return {"got_init": True, "conversation_id": sid, "exit_code": 0,
                            "result": {"status": "SUCCESS", "response": "".join(parts).strip(),
                                       "duration_seconds": time.monotonic() - start, "usage": result.get("usage")}}
            return {"cancelled": True}
    except (EOFError, OSError, KeyError, TypeError, ValueError) as exc:
        if cancel["cancelled"]:
            return {"cancelled": True}
        if sent:
            raise
        log(f"ACP 未发送任务，回退到 print 模式：{str(exc)[:160]}")
        return None
    finally:
        if proc.poll() is None:
            with contextlib.suppress(ProcessLookupError):
                proc.terminate()
            try:
                proc.wait(timeout=2)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
        proc.stdout.close()
        with contextlib.suppress(OSError):
            proc.stdin.close()

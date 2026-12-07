"""Pure stdlib async SSH local port-forward supervisor (`SSHTunnelManager`).

Maintains `127.0.0.1:<local_port> -> <host>:<remote_host>:<remote_port>` with
exponential backoff (`2s..15s`) and clean SIGTERM teardown. Never logs secrets.
"""

from __future__ import annotations

import argparse
import asyncio
import signal
import socket
import sys
import time
from typing import Any, Callable, Optional

from .config import load_config


def _default_log(msg: str) -> None:
    ts = time.strftime("%Y-%m-%d %H:%M:%S")
    print(f"[{ts}] [lark-tunnel] {msg}", flush=True)


def _check_tcp_ready(host: str, port: int, timeout: float = 0.5) -> bool:
    try:
        with socket.create_connection((host, int(port)), timeout=timeout):
            return True
    except OSError:
        return False


class SSHTunnelManager:
    """Supervises a local SSH port-forwarding subprocess with automatic reconnect."""

    def __init__(
        self,
        *,
        host: str,
        local_port: int = 18766,
        remote_host: str = "127.0.0.1",
        remote_port: int = 8766,
        extra_args: list[str] | None = None,
        ssh_bin: str = "ssh",
        backoff_initial: float = 2.0,
        backoff_max: float = 15.0,
        stable_reset_seconds: float = 30.0,
        terminate_timeout: float = 5.0,
        subprocess_exec: Any = None,
        probe_fn: Callable[[str, int], bool] | None = None,
        log_fn: Callable[[str], None] | None = None,
    ):
        self.host = str(host or "").strip()
        if not self.host:
            raise ValueError("SSH tunnel requires a non-empty bridge.ssh.host")
        self.local_port = int(local_port)
        self.remote_port = int(remote_port)
        if not (1 <= self.local_port <= 65535):
            raise ValueError(f"Invalid local_port: {local_port}")
        if not (1 <= self.remote_port <= 65535):
            raise ValueError(f"Invalid remote_port: {remote_port}")
        self.remote_host = str(remote_host or "127.0.0.1").strip() or "127.0.0.1"
        self.extra_args = [str(a) for a in (extra_args or ()) if str(a)]
        self.ssh_bin = str(ssh_bin or "ssh").strip() or "ssh"
        self.backoff_initial = max(0.01, float(backoff_initial))
        self.backoff_max = max(self.backoff_initial, float(backoff_max))
        self.stable_reset_seconds = max(0.0, float(stable_reset_seconds))
        self.terminate_timeout = max(0.1, float(terminate_timeout))
        self._subprocess_exec = subprocess_exec or asyncio.create_subprocess_exec
        self._probe_fn = probe_fn
        self._log = log_fn or _default_log

        self._stop_event: Optional[asyncio.Event] = None
        self._task: Optional[asyncio.Task[Any]] = None
        self._proc: Any = None
        self.launch_count = 0
        self.restart_count = 0

    @classmethod
    def from_config(
        cls,
        cfg: dict[str, Any],
        *,
        subprocess_exec: Any = None,
        probe_fn: Callable[[str, int], bool] | None = None,
        log_fn: Callable[[str], None] | None = None,
    ) -> "SSHTunnelManager":
        bridge = cfg.get("bridge") if isinstance(cfg.get("bridge"), dict) else {}
        ssh_cfg = bridge.get("ssh") if isinstance(bridge.get("ssh"), dict) else {}
        return cls(
            host=str(ssh_cfg.get("host") or ""),
            local_port=int(ssh_cfg.get("local_port") or 18766),
            remote_host=str(ssh_cfg.get("remote_host") or "127.0.0.1"),
            remote_port=int(ssh_cfg.get("remote_port") or 8766),
            extra_args=list(ssh_cfg.get("extra_args") or []),
            subprocess_exec=subprocess_exec,
            probe_fn=probe_fn,
            log_fn=log_fn,
        )

    @property
    def is_running(self) -> bool:
        return bool(self._task is not None and not self._task.done())

    @property
    def endpoint_summary(self) -> str:
        return f"127.0.0.1:{self.local_port} -> {self.host}:{self.remote_host}:{self.remote_port}"

    def build_ssh_command(self) -> list[str]:
        return [
            self.ssh_bin,
            "-N",
            "-o",
            "ExitOnForwardFailure=yes",
            "-o",
            "BatchMode=yes",
            "-o",
            "ServerAliveInterval=15",
            "-o",
            "ServerAliveCountMax=3",
            "-o",
            "ConnectTimeout=10",
            "-L",
            f"127.0.0.1:{self.local_port}:{self.remote_host}:{self.remote_port}",
            *self.extra_args,
            self.host,
        ]

    async def start(self) -> None:
        if self._task is not None and not self._task.done():
            return
        self._stop_event = asyncio.Event()
        self._task = asyncio.create_task(self._supervise_loop())

    async def stop(self) -> None:
        if self._stop_event is not None:
            self._stop_event.set()
        await self._terminate_child()
        if self._task is not None:
            if not self._task.done():
                self._task.cancel()
            await asyncio.gather(self._task, return_exceptions=True)
            self._task = None
        self._proc = None

    async def wait_ready(self, timeout: float = 10.0, poll_interval: float = 0.1) -> bool:
        deadline = time.monotonic() + max(0.0, float(timeout))
        while True:
            if self._stop_event is not None and self._stop_event.is_set():
                return False
            if self._probe_fn is not None:
                ok = bool(self._probe_fn("127.0.0.1", self.local_port))
            else:
                ok = await asyncio.to_thread(_check_tcp_ready, "127.0.0.1", self.local_port, 0.5)
            if ok:
                return True
            if time.monotonic() >= deadline:
                return False
            await asyncio.sleep(min(poll_interval, max(0.01, deadline - time.monotonic())))

    async def _terminate_child(self) -> None:
        proc = self._proc
        if proc is None or getattr(proc, "returncode", None) is not None:
            return
        try:
            proc.terminate()
        except ProcessLookupError:
            return
        except Exception:
            pass
        try:
            await asyncio.wait_for(proc.wait(), timeout=self.terminate_timeout)
        except asyncio.TimeoutError:
            try:
                proc.kill()
            except ProcessLookupError:
                return
            except Exception:
                pass
            try:
                await asyncio.wait_for(proc.wait(), timeout=2.0)
            except Exception:
                pass
        except Exception:
            pass

    async def _sleep_or_stop(self, seconds: float) -> None:
        if self._stop_event is None:
            await asyncio.sleep(seconds)
            return
        try:
            await asyncio.wait_for(self._stop_event.wait(), timeout=seconds)
        except asyncio.TimeoutError:
            pass

    async def _supervise_loop(self) -> None:
        backoff = self.backoff_initial
        assert self._stop_event is not None
        while not self._stop_event.is_set():
            cmd = self.build_ssh_command()
            self._log(f"建立 SSH 隧道 {self.endpoint_summary}")
            started_at = time.monotonic()
            rc: Any = None
            try:
                self._proc = await self._subprocess_exec(
                    *cmd,
                    stdin=asyncio.subprocess.DEVNULL,
                    stdout=asyncio.subprocess.DEVNULL,
                    stderr=asyncio.subprocess.PIPE,
                )
                self.launch_count += 1
                rc = await self._proc.wait()
            except asyncio.CancelledError:
                await self._terminate_child()
                raise
            except Exception as exc:
                if self._stop_event.is_set():
                    break
                self.restart_count += 1
                self._log(f"SSH 隧道启动异常 ({exc})，{backoff:.1f}s 后重试")
                await self._sleep_or_stop(backoff)
                backoff = min(backoff * 2.0, self.backoff_max)
                continue
            finally:
                self._proc = None

            if self._stop_event.is_set():
                break

            lived = time.monotonic() - started_at
            if lived >= self.stable_reset_seconds:
                backoff = self.backoff_initial
            self.restart_count += 1
            self._log(f"SSH 隧道断开 (rc={rc})，{backoff:.1f}s 后自动重连")
            await self._sleep_or_stop(backoff)
            backoff = min(backoff * 2.0, self.backoff_max)

        self._log("SSH 隧道已停止")

    async def run_forever(self) -> None:
        await self.start()
        assert self._task is not None
        try:
            await self._task
        finally:
            await self.stop()


def build_parser() -> argparse.ArgumentParser:
    ap = argparse.ArgumentParser(
        prog="herdr-super-lark-tunnel",
        description="Run supervised SSH local port forwarding to a remote Lark Bridge.",
    )
    ap.add_argument("--super-home", default="", help="Optional $SUPER_HOME override")
    ap.add_argument("--host", default="", help="SSH host alias or user@host")
    ap.add_argument("--local-port", type=int, default=0, help="Local loopback listen port")
    ap.add_argument("--remote-host", default="", help="Remote bind host (default: 127.0.0.1)")
    ap.add_argument("--remote-port", type=int, default=0, help="Remote bridge port (default: 8766)")
    return ap


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    overrides: dict[str, Any] = {}
    if args.super_home:
        overrides["super_dir"] = args.super_home
    if args.host:
        overrides["ssh_host"] = args.host
    if args.local_port:
        overrides["local_port"] = args.local_port
    if args.remote_host:
        overrides["remote_host"] = args.remote_host
    if args.remote_port:
        overrides["remote_port"] = args.remote_port

    cfg = load_config(overrides)
    try:
        mgr = SSHTunnelManager.from_config(cfg)
    except ValueError as exc:
        print(f"启动 SSH 隧道失败: {exc}", file=sys.stderr)
        return 1

    async def _runner() -> None:
        loop = asyncio.get_running_loop()

        def _req_stop() -> None:
            loop.create_task(mgr.stop())

        for sig in (signal.SIGINT, signal.SIGTERM):
            try:
                loop.add_signal_handler(sig, _req_stop)
            except NotImplementedError:
                pass
        await mgr.run_forever()

    try:
        asyncio.run(_runner())
    except KeyboardInterrupt:
        return 0
    return 0

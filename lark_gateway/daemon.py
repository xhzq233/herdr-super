"""Resident Lark Gateway daemon (`LarkGatewayDaemon`).

Features:
- Respects `lark_gateway.enabled` toggle (`false` -> clean exit 0 unless `--force`).
- Supports `--check-enabled` (exit 0 when enabled, exit 3 when disabled).
- Automatically supervises `SSHTunnelManager` when `bridge.transport == "ssh_tunnel"`,
  and connects directly with zero SSH subprocesses when `bridge.transport == "direct"`.
- Consumes Bridge SSE `/events` (or long-poll `/events/poll`) with persistent SQLite
  cursor resume (`boot_id`, `last_seq`) and exponential reconnect backoff.
"""

from __future__ import annotations

import argparse
import asyncio
import signal
import sys
import time
from pathlib import Path
from typing import Any, Callable, Optional

from .agy_runner import AgyRunner
from .bridge_client import BridgeClient, BridgeError
from .config import load_config
from .router import LarkGatewayRouter
from .storage import GatewayStorage
from .super_bridge import SuperDeliveryBridge
from .super_context import SuperContextProvider
from .tunnel import SSHTunnelManager

DISABLED_EXIT_CODE = 3


def _default_log(msg: str) -> None:
    ts = time.strftime("%Y-%m-%d %H:%M:%S")
    print(f"[{ts}] [lark-gateway] {msg}", flush=True)


class LarkGatewayDaemon:
    def __init__(
        self,
        cfg: dict[str, Any] | None = None,
        *,
        storage: GatewayStorage | None = None,
        gateway: BridgeClient | None = None,
        agy: AgyRunner | None = None,
        super_ctx: SuperContextProvider | None = None,
        super_bridge: SuperDeliveryBridge | None = None,
        lark_super_bridge: SuperDeliveryBridge | None = None,
        router: LarkGatewayRouter | None = None,
        tunnel_manager: SSHTunnelManager | None = None,
        tunnel_ready_timeout: float = 10.0,
        log_fn: Callable[[str], None] | None = None,
    ):
        self.cfg = cfg if cfg is not None else load_config()
        self._log = log_fn or _default_log
        self._owns_storage = storage is None
        self._storage: Optional[GatewayStorage] = storage
        self._gateway: Optional[BridgeClient] = gateway
        self._agy: Optional[AgyRunner] = agy
        self._super_ctx: Optional[SuperContextProvider] = super_ctx
        self._super_bridge: Optional[SuperDeliveryBridge] = super_bridge or lark_super_bridge
        self._router: Optional[LarkGatewayRouter] = router
        self.tunnel_manager: Optional[SSHTunnelManager] = tunnel_manager
        self._tunnel_ready_timeout = float(tunnel_ready_timeout)
        self._stop_event = asyncio.Event()
        self._active_task: Optional[asyncio.Task[Any]] = None
        self.reconnect_count = 0

        # If caller explicitly provided dependencies (or enabled is True), initialize eagerly.
        if any(x is not None for x in (storage, gateway, agy, super_ctx, super_bridge, lark_super_bridge, router)):
            self._ensure_components()

    def _ensure_components(self) -> None:
        if self._storage is None:
            state_dir = Path(self.cfg["state_dir"])
            state_dir.mkdir(parents=True, exist_ok=True, mode=0o700)
            self._storage = GatewayStorage(state_dir / "state.db")
        if self._gateway is None:
            bridge = self.cfg.get("bridge") if isinstance(self.cfg.get("bridge"), dict) else {}
            url = str(bridge.get("url") or self.cfg.get("gateway_url") or "")
            token = str(bridge.get("token") or self.cfg.get("gateway_token") or "")
            self._gateway = BridgeClient(url, token)
        if self._agy is None:
            self._agy = AgyRunner(self.cfg, self._storage)
        if self._super_ctx is None:
            self._super_ctx = SuperContextProvider(
                Path(self.cfg["super_dir"]),
                team_bin=str(self.cfg.get("team_bin") or ""),
            )
        if self._super_bridge is None:
            self._super_bridge = SuperDeliveryBridge(
                self.cfg,
                self._storage,
                self._gateway,
                log_fn=self._log,
            )
        if self._router is None:
            self._router = LarkGatewayRouter(
                self.cfg,
                self._storage,
                self._gateway,
                self._agy,
                self._super_ctx,
                self._super_bridge,
                log_fn=self._log,
            )

    @property
    def storage(self) -> GatewayStorage:
        self._ensure_components()
        assert self._storage is not None
        return self._storage

    @property
    def gateway(self) -> BridgeClient:
        self._ensure_components()
        assert self._gateway is not None
        return self._gateway

    @property
    def agy(self) -> AgyRunner:
        self._ensure_components()
        assert self._agy is not None
        return self._agy

    @property
    def super_ctx(self) -> SuperContextProvider:
        self._ensure_components()
        assert self._super_ctx is not None
        return self._super_ctx

    @property
    def super_bridge(self) -> SuperDeliveryBridge:
        self._ensure_components()
        assert self._super_bridge is not None
        return self._super_bridge

    @property
    def lark_super_bridge(self) -> SuperDeliveryBridge:
        return self.super_bridge

    @property
    def router(self) -> LarkGatewayRouter:
        self._ensure_components()
        assert self._router is not None
        return self._router

    def request_stop(self) -> None:
        self._stop_event.set()
        if self._active_task and not self._active_task.done():
            self._active_task.cancel()

    async def poll_once(self, timeout: float = 0.0) -> int:
        """Perform a single incremental `/events/poll` fetch and dispatch."""
        boot_id, last_seq = self.storage.get_cursor()
        resp = await self.gateway.poll_events(since=last_seq, boot_id=boot_id, timeout=timeout)
        new_boot = str(resp.get("boot_id") or boot_id)
        events = list(resp.get("events") or [])
        if new_boot != boot_id:
            self.storage.set_cursor(new_boot, 0)
            boot_id, last_seq = new_boot, 0
        for ev in events:
            seq = int(ev.get("seq") or 0)
            await self.router.handle_event(ev)
            if seq > last_seq:
                last_seq = seq
                self.storage.set_cursor(boot_id, last_seq)
        return len(events)

    async def run(self, *, force: bool = False) -> int:
        if not force and not bool(self.cfg.get("enabled", False)):
            self._log(
                "Lark Gateway 已禁用（lark_gateway.enabled=false），安全退出。"
                "如需启用请在 super.json 设 lark_gateway.enabled=true 或传 --force。"
            )
            if self._storage is not None and self._owns_storage:
                self._storage.close()
                self._storage = None
            return 0

        self._ensure_components()
        bridge_cfg = self.cfg.get("bridge") if isinstance(self.cfg.get("bridge"), dict) else {}
        transport = str(bridge_cfg.get("transport") or "direct").strip().lower()
        bridge_url = str(bridge_cfg.get("url") or self.cfg.get("gateway_url") or "")
        token = str(bridge_cfg.get("token") or self.cfg.get("gateway_token") or "")
        token_file = str(bridge_cfg.get("token_file") or self.cfg.get("gateway_token_file") or "")

        if not token:
            raise RuntimeError(
                f"缺少飞书 Bridge 鉴权令牌（请设 SUPER_LARK_GATEWAY_TOKEN 或放置于 {token_file}）"
            )

        skip_tags = (
            "+".join(
                x
                for x, k in (("read", "skip_if_read"), ("reply", "skip_if_replied"), ("reaction", "skip_if_reacted"))
                if self.cfg.get(k, True)
            )
            or "off"
        )
        agent_name = str(self.cfg.get("agent_name") or self.cfg.get("lark_super_agent_name") or "super")
        self._log(
            f"启动 Lark Gateway -> transport={transport} backend={self.cfg.get('backend_mode', 'super')} "
            f"agent={agent_name} batch={float(self.cfg.get('batch_delay', 0)):g}s/{float(self.cfg.get('batch_max_wait', 0)):g}s "
            f"skip={skip_tags} bridge={bridge_url} state={self.cfg['state_dir']}"
        )

        managed_tunnel: Optional[SSHTunnelManager] = None
        if transport == "ssh_tunnel":
            managed_tunnel = self.tunnel_manager or SSHTunnelManager.from_config(self.cfg, log_fn=self._log)
            self.tunnel_manager = managed_tunnel
            await managed_tunnel.start()
            ready = await managed_tunnel.wait_ready(timeout=self._tunnel_ready_timeout)
            if ready:
                self._log(f"SSH 隧道已就绪 ({managed_tunnel.endpoint_summary})")
            else:
                self._log(
                    f"SSH 隧道尚未就绪 ({managed_tunnel.endpoint_summary})，后台继续重连并进入网关重试循环"
                )

        await self.super_bridge.start()
        backoff = 1.0
        try:
            while not self._stop_event.is_set():
                try:
                    if self.cfg.get("use_sse", True):
                        self._active_task = asyncio.create_task(self._consume_sse())
                        await self._active_task
                    else:
                        raw_pt = self.cfg.get("poll_timeout")
                        poll_timeout = 20.0 if raw_pt is None else max(0.0, float(raw_pt))
                        self._active_task = asyncio.create_task(self.poll_once(timeout=poll_timeout))
                        count = await self._active_task
                        if count == 0 and poll_timeout <= 0.0:
                            await self._sleep_or_stop(0.05)
                    backoff = 1.0
                except asyncio.CancelledError:
                    if self._stop_event.is_set():
                        break
                    raise
                except BridgeError as exc:
                    self.reconnect_count += 1
                    self._log(f"Bridge 返回异常({exc.status})，{backoff:.0f}s 后重试: {exc.message[:160]}")
                    await self._sleep_or_stop(backoff)
                    backoff = min(backoff * 2.0, 15.0)
                except Exception as exc:
                    self.reconnect_count += 1
                    self._log(f"与 Bridge 断连（可能对端离线或隧道重连中），{backoff:.0f}s 后自动重连: {exc}")
                    await self._sleep_or_stop(backoff)
                    backoff = min(backoff * 2.0, 15.0)
                finally:
                    self._active_task = None
        finally:
            await self.router.shutdown()
            if managed_tunnel is not None:
                await managed_tunnel.stop()
            if self._storage is not None and self._owns_storage:
                self._storage.close()
                self._storage = None
            self._log("Lark Gateway 已退出")
        return 0

    async def _consume_sse(self) -> None:
        boot_id, last_seq = self.storage.get_cursor()
        async for ev in self.gateway.stream_events(since=last_seq, boot_id=boot_id):
            if self._stop_event.is_set():
                break
            if ev.get("_sse_event") == "ready":
                new_boot = str(ev.get("boot_id") or "")
                if new_boot and new_boot != boot_id:
                    self._log(f"检测到 Bridge 新实例 boot_id={new_boot[:8]}，已重置事件游标")
                    boot_id, last_seq = new_boot, 0
                    self.storage.set_cursor(boot_id, 0)
                else:
                    self._log(f"已连通 Bridge SSE (boot_id={boot_id[:8] or new_boot[:8]}, since={last_seq})")
                continue
            seq = int(ev.get("seq") or 0)
            ev_boot = str(ev.get("boot_id") or boot_id)
            if ev_boot and ev_boot != boot_id:
                boot_id, last_seq = ev_boot, 0
            await self.router.handle_event(ev)
            if seq > last_seq:
                last_seq = seq
                self.storage.set_cursor(boot_id, last_seq)

    async def _sleep_or_stop(self, seconds: float) -> None:
        try:
            await asyncio.wait_for(self._stop_event.wait(), timeout=seconds)
        except asyncio.TimeoutError:
            pass


# Compatibility alias
BrainDaemon = LarkGatewayDaemon


def build_parser() -> argparse.ArgumentParser:
    ap = argparse.ArgumentParser(
        prog="herdr-super-lark-gateway",
        description="Run the Herdr Super Lark Gateway daemon.",
    )
    ap.add_argument(
        "--check-enabled",
        action="store_true",
        help="Check whether lark_gateway.enabled is true (exit 0 if enabled, 3 if disabled).",
    )
    ap.add_argument(
        "--force",
        action="store_true",
        help="Run even when lark_gateway.enabled is false.",
    )
    ap.add_argument("--super-home", default="", help="Optional $SUPER_HOME override")
    ap.add_argument(
        "--transport",
        choices=("direct", "ssh_tunnel"),
        default="",
        help="Optional bridge transport override",
    )
    return ap


def main(argv: list[str] | None = None, cfg: dict[str, Any] | None = None) -> int:
    args = build_parser().parse_args(argv)
    if cfg is None:
        overrides: dict[str, Any] = {}
        if args.super_home:
            overrides["super_dir"] = args.super_home
        if args.transport:
            overrides["transport"] = args.transport
        resolved_cfg = load_config(overrides)
    else:
        resolved_cfg = cfg

    if args.check_enabled:
        return 0 if bool(resolved_cfg.get("enabled", False)) else DISABLED_EXIT_CODE

    if not args.force and not bool(resolved_cfg.get("enabled", False)):
        _default_log(
            "Lark Gateway 已禁用（lark_gateway.enabled=false），安全退出。"
            "如需启用请在 super.json 设 lark_gateway.enabled=true 或传 --force。"
        )
        return 0

    daemon = LarkGatewayDaemon(resolved_cfg)

    async def _runner() -> int:
        loop = asyncio.get_running_loop()
        for sig in (signal.SIGINT, signal.SIGTERM):
            try:
                loop.add_signal_handler(sig, daemon.request_stop)
            except NotImplementedError:
                pass
        return await daemon.run(force=bool(args.force))

    try:
        return int(asyncio.run(_runner()))
    except KeyboardInterrupt:
        return 0
    except Exception as exc:
        print(f"启动失败: {exc}", file=sys.stderr)
        return 1

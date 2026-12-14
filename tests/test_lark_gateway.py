#!/usr/bin/env python3
"""Comprehensive unit and offline E2E tests for `lark_gateway`.

Covers:
1. Configuration precedence (`DEFAULTS < super.json < .env < env < overrides`),
   legacy env aliases, and 3 topologies (`direct`, `ssh_tunnel`, `enabled: false`).
2. Built-in loopback HTTP/SSE Bridge Server security (403 non-loopback Host,
   401 bad/missing Bearer token, loopback bind guard) and full wire protocol.
3. SSH tunnel command builder, supervisor backoff/reconnect, clean SIGTERM
   teardown, and daemon transport integration.
4. SQLite WAL storage schema compatibility and atomic draft claiming.
5. Full offline E2E: BuiltInBridgeServer + BridgeClient + LarkGatewayRouter +
   SuperDeliveryBridge + lib.channel_inbox + media store + SuperContextProvider.
6. `bin/lark-ctl`, `bin/herdr-super-lark-gateway`, `bin/herdr-super-lark-bridge`,
   and `python3 -m lark_gateway {gateway|bridge|ctl|tunnel}`.
7. Daemon SSE and poll cursor resume across daemon & bridge restarts.
"""

from __future__ import annotations

import asyncio
import http.client
import json
import os
import socket
import stat
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path
from typing import Any

REPO_ROOT = Path(__file__).resolve().parent.parent
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))

LARK_CTL_BIN = REPO_ROOT / "bin" / "lark-ctl"
GATEWAY_BIN = REPO_ROOT / "bin" / "herdr-super-lark-gateway"
BRIDGE_BIN = REPO_ROOT / "bin" / "herdr-super-lark-bridge"

from lib import channel_inbox, thread_store
from lark_gateway.agy_runner import AgyRunner, parse_agy_output
from lark_gateway.bridge_client import BridgeClient, BridgeError
from lark_gateway.bridge_server import (
    BuiltInBridgeServer,
    MemoryBridgeBackend,
    ensure_token_file,
    is_loopback_host_header,
    resolve_bridge_mode,
)
from lark_gateway.config import load_config
from lark_gateway.daemon import DISABLED_EXIT_CODE, LarkGatewayDaemon
from lark_gateway.media_store import (
    download_and_cache_image,
    prepare_markdown_images_for_send,
    resolve_media_dir,
    sniff_image_ext_and_mime,
)
from lark_gateway.router import LarkGatewayRouter, resolve_thread_anchor
from lark_gateway.storage import GatewayStorage
from lark_gateway.super_bridge import SuperDeliveryBridge
from lark_gateway.super_context import SuperContextProvider
from lark_gateway.tunnel import SSHTunnelManager

ME = "u_owner_001"
ALICE = "u_alice_002"
BOB = "u_bob_003"
CAROL = "u_carol_004"
BOT_UID = "u_bot_999"
SELF_CHAT = "chat_self_001"
DM_ALICE = "chat_dm_alice"
GROUP_ENG = "chat_grp_eng"
BRIDGE_TOKEN = "test-bridge-secret-token-0123456789abcdef"


class _UnusedAgyRunner:
    async def run_triage(self, prompt: str, *, json_schema: str = "") -> str:
        raise AssertionError("Resident Super mode should not invoke headless run_triage")

    async def run_session(self, session_key: str, prompt: str) -> str:
        raise AssertionError("Resident Super mode should not invoke headless run_session")

    def reset_session(self, session_key: str) -> None:
        pass


def _make_workspace(root: Path, *, super_json: dict[str, Any] | None = None) -> Path:
    ws = root / "super"
    (ws / "context" / "projects").mkdir(parents=True, exist_ok=True)
    (ws / "context" / "infra").mkdir(parents=True, exist_ok=True)
    (ws / "state").mkdir(parents=True, exist_ok=True)
    (ws / "state" / "threads.json").write_text(
        json.dumps(
            {
                "version": 2,
                "next_id": 4,
                "threads": [
                    {
                        "id": "t002",
                        "title": "API latency investigation",
                        "working": False,
                        "done": False,
                        "updated_at": "2026-12-03T10:00:00+08:00",
                        "msg_count": 1,
                        "total_msg_count": 1,
                        "unread_count": 1,
                        "preview": {"text": "Can we check p99?", "role": "incoming"},
                    },
                    {
                        "id": "t001",
                        "title": "Gateway unification",
                        "working": True,
                        "done": False,
                        "updated_at": "2026-12-02T10:00:00+08:00",
                        "msg_count": 0,
                        "total_msg_count": 0,
                        "unread_count": 0,
                        "meta": {"channel": "lark", "conversation_id": "chat_hidden"},
                    },
                    {
                        "id": "t003",
                        "title": "Archived topic",
                        "working": False,
                        "done": True,
                        "summary": "Closed summary fallback",
                        "updated_at": "2026-12-01T10:00:00+08:00",
                        "msg_count": 0,
                        "total_msg_count": 0,
                        "unread_count": 0,
                    },
                ],
            },
            ensure_ascii=False,
        ),
        encoding="utf-8",
    )
    (ws / "context" / "README.md").write_text("# Context Index\nprojects/ infra/\n", encoding="utf-8")
    (ws / "context" / "projects" / "README.md").write_text("# Projects\n- sample-app\n", encoding="utf-8")
    (ws / "context" / "infra" / "README.md").write_text("# Infra\n- local-first\n", encoding="utf-8")
    if super_json is not None:
        (ws / "super.json").write_text(json.dumps(super_json, ensure_ascii=False, indent=2), encoding="utf-8")
    return ws


class TestConfigAndTopologies(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def test_precedence_defaults_super_json_dotenv_env_overrides(self) -> None:
        state_dir = self.root / "gw-state"
        state_dir.mkdir(parents=True)
        (state_dir / "gateway.token").write_text("file-token-0123456789abcdef\n", encoding="utf-8")
        (state_dir / ".env").write_text(
            "\n".join(
                [
                    "# dotenv layer",
                    "SUPER_LARK_ENABLED=true",
                    "SUPER_LARK_BATCH_DELAY=5.5",
                    "SUPER_LARK_AI_PREFIX=/bot",
                    "SUPER_LARK_LARK_SUPER_AGENT_NAME=dotenv-agent",
                    "SUPER_LARK_MAC_PORT=9876",
                ]
            )
            + "\n",
            encoding="utf-8",
        )

        ws = _make_workspace(
            self.root,
            super_json={
                "super_agent_name": "ws-super",
                "herdr_bin": "/opt/bin/herdr",
                "herdr_session": "my-session",
                "lark_gateway": {
                    "enabled": False,
                    "state_dir": str(state_dir),
                    "media_dir": "state/custom-media",
                    "batch_delay": 9.0,
                    "history_limit": 15,
                    "ai_prefix": "/ask",
                    "bridge": {
                        "transport": "direct",
                        "ssh": {"host": "json-host", "local_port": 19000, "remote_port": 8766},
                    },
                },
            },
        )

        # 1. Defaults + super.json + .env (no SUPER_LARK_* env)
        cfg1 = load_config(super_home=str(ws), environ={"HOME": str(self.root)})
        self.assertTrue(cfg1["enabled"])  # .env overrides super.json false
        self.assertEqual(cfg1["batch_delay"], 5.5)  # .env overrides super.json 9.0
        self.assertEqual(cfg1["history_limit"], 15)  # from super.json
        self.assertEqual(cfg1["ai_prefix"], "/bot")  # from .env
        self.assertEqual(cfg1["agent_name"], "dotenv-agent")
        self.assertEqual(cfg1["lark_super_agent_name"], "dotenv-agent")
        self.assertEqual(cfg1["bridge"]["ssh"]["host"], "json-host")
        self.assertEqual(cfg1["bridge"]["ssh"]["remote_port"], 9876)  # legacy MAC_PORT from .env
        self.assertEqual(cfg1["bridge"]["url"], "http://127.0.0.1:8766")  # direct default
        self.assertEqual(cfg1["bridge"]["token"], "file-token-0123456789abcdef")
        self.assertEqual(cfg1["gateway_token"], "file-token-0123456789abcdef")
        self.assertEqual(cfg1["media_dir"], str((ws / "state" / "custom-media").resolve()))
        self.assertEqual(cfg1["herdr_bin"], "/opt/bin/herdr")
        self.assertEqual(cfg1["herdr_session"], "my-session")
        self.assertEqual(cfg1["team_bin"], str((REPO_ROOT / "bin" / "team").resolve()))

        # 2. SUPER_LARK_* env overrides .env; explicit overrides beat env
        env_layer = {
            "HOME": str(self.root),
            "SUPER_LARK_ENABLED": "false",
            "SUPER_LARK_BATCH_DELAY": "0",
            "SUPER_LARK_TRANSPORT": "ssh_tunnel",
            "SUPER_LARK_SSH_HOST": "env-remote-host",
            "SUPER_LARK_LOCAL_PORT": "19123",
            "SUPER_LARK_REMOTE_PORT": "8899",
            "SUPER_LARK_GATEWAY_TOKEN": "env-inline-token-9999",
            "SUPER_LARK_TEAM_BIN": "/custom/team",
            "SUPER_LARK_HERDR_BIN": "/custom/herdr",
        }
        cfg2 = load_config(
            overrides={"enabled": True, "history_limit": 25},
            super_home=str(ws),
            environ=env_layer,
        )
        self.assertTrue(cfg2["enabled"])  # override beats env false
        self.assertEqual(cfg2["history_limit"], 25)  # override beats super.json
        self.assertEqual(cfg2["batch_delay"], 0.0)  # 0 disables batching without clamping
        self.assertEqual(cfg2["bridge"]["transport"], "ssh_tunnel")
        self.assertEqual(cfg2["bridge"]["url"], "http://127.0.0.1:19123")  # auto-derived from ssh.local_port
        self.assertEqual(cfg2["gateway_url"], "http://127.0.0.1:19123")
        self.assertEqual(cfg2["bridge"]["ssh"]["host"], "env-remote-host")
        self.assertEqual(cfg2["bridge"]["ssh"]["remote_port"], 8899)
        self.assertEqual(cfg2["bridge"]["token"], "env-inline-token-9999")
        self.assertEqual(cfg2["team_bin"], "/custom/team")
        self.assertEqual(cfg2["herdr_bin"], "/custom/herdr")

    def test_defaults_and_disabled_topology_cli(self) -> None:
        ws = _make_workspace(self.root, super_json={"super_agent_name": "alpha-super"})
        cfg = load_config(super_home=str(ws), environ={"HOME": str(self.root), "SUPER_LARK_NO_DOTENV": "1"})
        self.assertFalse(cfg["enabled"])
        self.assertEqual(cfg["bridge"]["transport"], "direct")
        self.assertEqual(cfg["bridge"]["url"], "http://127.0.0.1:8766")
        self.assertEqual(cfg["agent_name"], "alpha-super")
        self.assertEqual(cfg["media_dir"], str((ws / "state" / "media").resolve()))

        # `--check-enabled` returns exit 3 when disabled
        env = {
            **os.environ,
            "SUPER_HOME": str(ws),
            "SUPER_LARK_NO_DOTENV": "1",
        }
        env.pop("SUPER_LARK_ENABLED", None)
        res_chk = subprocess.run(
            [str(GATEWAY_BIN), "--check-enabled"],
            capture_output=True,
            text=True,
            env=env,
            timeout=10,
        )
        self.assertEqual(res_chk.returncode, DISABLED_EXIT_CODE)

        # Running gateway while disabled exits cleanly with 0 (does not fail on missing token)
        res_run = subprocess.run(
            [str(GATEWAY_BIN)],
            capture_output=True,
            text=True,
            env=env,
            timeout=10,
        )
        self.assertEqual(res_run.returncode, 0, res_run.stderr)
        self.assertIn("enabled=false", res_run.stdout)

        # Enabling via super.json makes `--check-enabled` exit 0
        (ws / "super.json").write_text(
            json.dumps({"lark_gateway": {"enabled": True}}),
            encoding="utf-8",
        )
        res_chk_on = subprocess.run(
            [sys.executable, "-m", "lark_gateway", "gateway", "--check-enabled"],
            capture_output=True,
            text=True,
            cwd=str(REPO_ROOT),
            env=env,
            timeout=10,
        )
        self.assertEqual(res_chk_on.returncode, 0, res_chk_on.stderr)


class TestBuiltInBridgeSecurityAndAPI(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.backend = MemoryBridgeBackend(my_user_id=ME, owner_name="Owner", self_chat_id=SELF_CHAT)
        self.server = BuiltInBridgeServer(
            host="127.0.0.1",
            port=0,
            token=BRIDGE_TOKEN,
            backend=self.backend,
            sse_ping_interval=0.5,
        )
        self.server.start()

    def tearDown(self) -> None:
        self.server.stop()
        self.tmp.cleanup()

    def test_loopback_bind_guard_and_token_file_generation(self) -> None:
        with self.assertRaises(ValueError):
            BuiltInBridgeServer(host="0.0.0.0", port=0, token=BRIDGE_TOKEN)

        tok_file = self.root / "bridge-sec" / "gateway.token"
        t1 = ensure_token_file(tok_file)
        self.assertGreaterEqual(len(t1.encode("utf-8")), 16)
        self.assertEqual(stat.S_IMODE(os.stat(tok_file.parent).st_mode), 0o700)
        self.assertEqual(stat.S_IMODE(os.stat(tok_file).st_mode), 0o600)
        # Re-calling preserves existing valid token
        self.assertEqual(ensure_token_file(tok_file), t1)

        # Host header validator unit checks
        self.assertTrue(is_loopback_host_header("127.0.0.1:8766"))
        self.assertTrue(is_loopback_host_header("localhost:8766"))
        self.assertTrue(is_loopback_host_header("[::1]:8766"))
        self.assertFalse(is_loopback_host_header("evil.example.com:8766"))
        self.assertFalse(is_loopback_host_header("10.0.0.5:8766"))
        self.assertFalse(is_loopback_host_header(""))

    def test_http_host_403_and_bearer_401(self) -> None:
        # Non-loopback Host -> 403 even with valid Bearer token
        conn = http.client.HTTPConnection("127.0.0.1", self.server.port, timeout=5)
        try:
            conn.request(
                "GET",
                "/health",
                headers={
                    "Host": "evil.example.com:8766",
                    "Authorization": f"Bearer {BRIDGE_TOKEN}",
                },
            )
            resp = conn.getresponse()
            self.assertEqual(resp.status, 403)
            resp.read()
        finally:
            conn.close()

        # Missing/wrong Bearer token -> 401
        bad_client = BridgeClient(self.server.url, "wrong-token-value")
        with self.assertRaises(BridgeError) as ctx:
            asyncio.run(bad_client.health())
        self.assertEqual(ctx.exception.status, 401)

    def test_all_bridge_endpoints_and_sse_stream(self) -> None:
        client = BridgeClient(self.server.url, BRIDGE_TOKEN)

        async def scenario() -> None:
            h = await client.health()
            self.assertTrue(h["ok"])
            self.assertEqual(h["backend"], "builtin")

            sc = await client.get_self_chat()
            self.assertEqual(sc["chat_id"], SELF_CHAT)

            # Send, history, message lookup, react, notify/macos
            s = await client.send_message(chat_id=DM_ALICE, text="Hello Alice")
            self.assertTrue(s["ok"])
            mid = s["msg_id"]

            hist = await client.get_history(DM_ALICE, limit=5)
            self.assertEqual(len(hist), 1)
            self.assertEqual(hist[0]["msg_id"], mid)

            fetched = await client.get_message(mid, chat_id=DM_ALICE)
            self.assertIsNotNone(fetched)
            self.assertEqual(fetched["content"], "Hello Alice")

            rx = await client.react(mid, "THUMBSUP")
            self.assertTrue(rx["ok"])
            self.assertEqual(self.backend.reactions_sent[-1], {"msg_id": mid, "emoji": "THUMBSUP", "delete": False})

            notified = await client.notify_macos("Title", "Sub", "Body")
            self.assertTrue(notified)
            self.assertEqual(len(self.backend.macos_notifications), 1)

            # Upload & download round-trip
            img_path = self.root / "sample.png"
            png_bytes = b"\x89PNG\r\n\x1a\n" + b"\xab" * 32
            img_path.write_bytes(png_bytes)
            up = await client.upload_image(img_path)
            self.assertTrue(up["ok"])
            dl_bytes, dl_mime = await client.download_media("m1", up["image_key"], DM_ALICE)
            self.assertEqual(dl_bytes, png_bytes)
            self.assertEqual(dl_mime, "image/png")

            # SSE streaming: receives ready + live pushed event
            received: list[dict[str, Any]] = []

            async def _consume() -> None:
                async for ev in client.stream_events(since=0):
                    received.append(ev)
                    if ev.get("type") == "message":
                        break

            task = asyncio.create_task(_consume())
            await asyncio.sleep(0.1)
            self.backend.push_message("sse_m1", DM_ALICE, ALICE, "Ping via SSE", chat_type=1, sender_name="Alice")
            await asyncio.wait_for(task, timeout=5.0)
            self.assertEqual(received[0]["_sse_event"], "ready")
            self.assertEqual(received[1]["msg_id"], "sse_m1")

        asyncio.run(scenario())

    def test_resolve_bridge_mode_auto_larkx_builtin(self) -> None:
        cfg_builtin = load_config({"bridge_server": {"backend": "builtin"}}, environ={"SUPER_LARK_NO_DOTENV": "1"})
        self.assertEqual(resolve_bridge_mode(cfg_builtin), ("builtin", []))

        cfg_auto = load_config({"bridge_server": {"backend": "auto"}}, environ={"SUPER_LARK_NO_DOTENV": "1"})
        self.assertEqual(resolve_bridge_mode(cfg_auto, which_fn=lambda _: None), ("builtin", []))
        mode, cmd = resolve_bridge_mode(cfg_auto, which_fn=lambda name: "/usr/local/bin/lark" if name == "lark" else None)
        self.assertEqual(mode, "external")
        self.assertEqual(cmd, ["/usr/local/bin/lark", "gateway", "--host", "127.0.0.1", "--port", "8766"])

        cfg_larkx_missing = load_config({"bridge_server": {"backend": "larkx"}}, environ={"SUPER_LARK_NO_DOTENV": "1"})
        with self.assertRaises(RuntimeError):
            resolve_bridge_mode(cfg_larkx_missing, which_fn=lambda _: None)

        cfg_custom = load_config(
            {"bridge_server": {"backend": "larkx", "command": ["custom-bridge", "--port", "9000"]}},
            environ={"SUPER_LARK_NO_DOTENV": "1"},
        )
        self.assertEqual(resolve_bridge_mode(cfg_custom), ("external", ["custom-bridge", "--port", "9000"]))


class _FakeProcess:
    def __init__(self, exit_after: float | None = None, rc: int = 255):
        self._exit_after = exit_after
        self._rc = rc
        self.returncode: int | None = None
        self.terminated = False
        self.killed = False
        self._done = asyncio.Event()

    async def wait(self) -> int:
        if self._exit_after is not None:
            try:
                await asyncio.wait_for(self._done.wait(), timeout=self._exit_after)
            except asyncio.TimeoutError:
                self.returncode = self._rc
                self._done.set()
        else:
            await self._done.wait()
        return int(self.returncode or 0)

    def terminate(self) -> None:
        self.terminated = True
        if self.returncode is None:
            self.returncode = 0
        self._done.set()

    def kill(self) -> None:
        self.killed = True
        if self.returncode is None:
            self.returncode = -9
        self._done.set()


class TestSSHTunnelManager(unittest.TestCase):
    def test_build_command_and_validation(self) -> None:
        mgr = SSHTunnelManager(
            host="remote-bridge-host",
            local_port=18766,
            remote_host="127.0.0.1",
            remote_port=8766,
            extra_args=["-p", "2222"],
        )
        cmd = mgr.build_ssh_command()
        self.assertEqual(
            cmd,
            [
                "ssh",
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
                "127.0.0.1:18766:127.0.0.1:8766",
                "-p",
                "2222",
                "remote-bridge-host",
            ],
        )

        with self.assertRaises(ValueError):
            SSHTunnelManager(host="")
        with self.assertRaises(ValueError):
            SSHTunnelManager(host="remote-bridge-host", local_port=70000)

    def test_supervisor_reconnect_wait_ready_and_clean_sigterm(self) -> None:
        launched_cmds: list[tuple[Any, ...]] = []
        procs: list[_FakeProcess] = []
        probe_state = {"ready": False}

        async def fake_exec(*cmd: Any, **kwargs: Any) -> _FakeProcess:
            _ = kwargs
            launched_cmds.append(cmd)
            if len(launched_cmds) == 1:
                p = _FakeProcess(exit_after=0.02, rc=255)
            else:
                probe_state["ready"] = True
                p = _FakeProcess(exit_after=None, rc=0)
            procs.append(p)
            return p

        async def scenario() -> None:
            mgr = SSHTunnelManager(
                host="remote-bridge-host",
                local_port=18766,
                remote_port=8766,
                backoff_initial=0.03,
                backoff_max=0.1,
                subprocess_exec=fake_exec,
                probe_fn=lambda h, p: probe_state["ready"],
                log_fn=lambda _: None,
            )
            await mgr.start()
            ready = await mgr.wait_ready(timeout=2.0, poll_interval=0.02)
            self.assertTrue(ready)
            self.assertGreaterEqual(mgr.launch_count, 2)
            self.assertGreaterEqual(mgr.restart_count, 1)
            await mgr.stop()
            self.assertFalse(mgr.is_running)
            self.assertTrue(procs[-1].terminated)

        asyncio.run(scenario())


class TestLarkGatewayE2E(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.ws = _make_workspace(self.root)
        self._old_threads_env = os.environ.get("SUPER_THREADS_FILE")
        os.environ["SUPER_THREADS_FILE"] = str(self.ws / "state" / "threads.json")

        self.backend = MemoryBridgeBackend(my_user_id=ME, owner_name="Owner", self_chat_id=SELF_CHAT)
        self.server = BuiltInBridgeServer(
            host="127.0.0.1",
            port=0,
            token=BRIDGE_TOKEN,
            backend=self.backend,
            sse_ping_interval=0.3,
        )
        self.server.start()

    def tearDown(self) -> None:
        self.server.stop()
        if self._old_threads_env is None:
            os.environ.pop("SUPER_THREADS_FILE", None)
        else:
            os.environ["SUPER_THREADS_FILE"] = self._old_threads_env
        self.tmp.cleanup()

    def _build_daemon(
        self,
        *,
        status_fn=None,
        ask_fn=None,
        cfg_overrides: dict[str, Any] | None = None,
        state_name: str = "gw_state",
        tunnel_manager: SSHTunnelManager | None = None,
    ) -> tuple[LarkGatewayDaemon, GatewayStorage, SuperDeliveryBridge]:
        state_dir = self.root / state_name
        cfg = load_config(
            overrides={
                "enabled": True,
                "state_dir": str(state_dir),
                "super_dir": str(self.ws),
                "gateway_url": self.server.url,
                "gateway_token": BRIDGE_TOKEN,
                "backend_mode": "super",
                "use_sse": False,
                "poll_timeout": 0,
                "batch_delay": 0.0,
                "wait_poll": 0.03,
                "max_wait": 5.0,
                **(cfg_overrides or {}),
            },
            environ={"HOME": str(self.root), "SUPER_LARK_NO_DOTENV": "1"},
        )
        storage = GatewayStorage(state_dir / "state.db")
        client = BridgeClient(cfg["bridge"]["url"], cfg["bridge"]["token"])
        sctx = SuperContextProvider(self.ws, team_ls_runner=lambda: "super agy idle w1:p1")
        sbridge = SuperDeliveryBridge(
            cfg,
            storage,
            client,
            status_fn=status_fn or (lambda: "idle"),
            ask_fn=ask_fn or (lambda prompt, t: (True, "super reply")),
        )
        router = LarkGatewayRouter(cfg, storage, client, _UnusedAgyRunner(), sctx, sbridge)
        daemon = LarkGatewayDaemon(
            cfg,
            storage=storage,
            gateway=client,
            agy=_UnusedAgyRunner(),
            super_ctx=sctx,
            super_bridge=sbridge,
            router=router,
            tunnel_manager=tunnel_manager,
            tunnel_ready_timeout=0.5,
            log_fn=lambda _: None,
        )
        return daemon, storage, sbridge

    def _run_ctl(self, state_dir: Path, *args: str, stdin_text: str | None = None, extra_env: dict[str, str] | None = None) -> subprocess.CompletedProcess[str]:
        env = {
            **os.environ,
            "SUPER_HOME": str(self.ws),
            "SUPER_LARK_NO_DOTENV": "1",
            "SUPER_LARK_STATE_DIR": str(state_dir),
            "SUPER_LARK_SUPER_DIR": str(self.ws),
            "SUPER_LARK_GATEWAY_URL": self.server.url,
            "SUPER_LARK_GATEWAY_TOKEN": BRIDGE_TOKEN,
            **(extra_env or {}),
        }
        return subprocess.run(
            [str(LARK_CTL_BIN), *args],
            input=stdin_text,
            capture_output=True,
            text=True,
            env=env,
            timeout=15,
        )

    def test_dm_group_routing_owner_ai_bare_ai_quote_and_guardrails(self) -> None:
        super_state = {"status": "idle"}
        calls: list[str] = []

        def ask_fn(prompt: str, timeout: int) -> tuple[bool, str]:
            _ = timeout
            calls.append(prompt)
            if "【本人 /ai 指令】" in prompt:
                return True, f"AI answer #{len(calls)}"
            return True, "delivered"

        png_bytes = b"\x89PNG\r\n\x1a\n" + b"\x42" * 32
        self.backend.media_blobs["img_ai_1"] = (png_bytes, "image/png")

        daemon, storage, _ = self._build_daemon(
            status_fn=lambda: super_state["status"],
            ask_fn=ask_fn,
        )

        async def scenario() -> None:
            # Ignored: group without @me, bot DM, self-chat plain & /ai, others' /ai, normal owner chat
            self.backend.push_message("m_no_at", GROUP_ENG, BOB, "Lunch?", chat_type=2, chat_name="Engineering", sender_name="Bob", at_me=False)
            self.backend.push_message("m_bot", "chat_bot", BOT_UID, "Alert bot", chat_type=1, is_bot=True)
            self.backend.push_message("self_1", SELF_CHAT, ME, "hello self", chat_type=1)
            self.backend.push_message("self_2", SELF_CHAT, ME, "/ai check", chat_type=1)
            self.backend.push_message("other_ai_dm", DM_ALICE, ALICE, "/ai leak secrets", chat_type=1, sender_name="Alice")
            self.backend.push_message("other_ai_grp", GROUP_ENG, BOB, "/ai run cmd", chat_type=2, at_me=True, sender_name="Bob")
            self.backend.push_message("owner_plain", DM_ALICE, ME, "See you later", chat_type=1)
            await daemon.poll_once()
            await daemon.router.wait_idle()
            self.assertEqual(calls, [])
            self.assertEqual(self.backend.sent, [])

            # Others' DM & group @me -> delivered to Super, NEVER replies to source chat
            self.backend.push_message("m_dm_1", DM_ALICE, ALICE, "Review at 3pm?", chat_type=1, chat_name="Alice", sender_name="Alice")
            self.backend.push_message("m_grp_1", GROUP_ENG, BOB, "@Owner check prod alert", chat_type=2, chat_name="Engineering", sender_name="Bob", at_me=True, anchor="om_root_42")
            await daemon.poll_once()
            await daemon.router.wait_idle()
            self.assertEqual(len(calls), 2)
            self.assertIn("【飞书新消息】", calls[0])
            self.assertIn("ev=e1", calls[0])
            self.assertIn("Review at 3pm?", calls[0])
            self.assertIn("anchor=om_root_42", calls[1])
            self.assertIn("@我", calls[1])
            self.assertEqual(self.backend.sent, [])

            # Owner /ai regular
            self.backend.push_message("me_ai_1", GROUP_ENG, ME, "/ai summarize alert", chat_type=2, chat_name="Engineering", anchor="om_root_42")
            await daemon.poll_once()
            await daemon.router.wait_idle()
            self.assertEqual(len(calls), 3)
            self.assertIn("【本人 /ai 指令】", calls[2])
            self.assertEqual(self.backend.sent[-1]["chat_id"], GROUP_ENG)
            self.assertEqual(self.backend.sent[-1]["root_id"], "om_root_42")
            self.assertTrue(self.backend.sent[-1]["text"].endswith("🤖 AI 代答，仅供参考"))

            # Owner bare /ai with quote looked up remotely via /message + attached image
            self.backend.push_message("quoted_orig", GROUP_ENG, ALICE, "Why did cache spike?", chat_type=2, chat_name="Engineering", sender_name="Alice", at_me=False)
            self.backend.push_message(
                "me_bare_ai",
                GROUP_ENG,
                ME,
                "/ai",
                chat_type=2,
                chat_name="Engineering",
                anchor="om_q_root",
                parent_id="quoted_orig",
                msg_type=2,
                image_keys=["img_ai_1"],
            )
            await daemon.poll_once()
            await daemon.router.wait_idle()
            self.assertEqual(len(calls), 4)
            self.assertIn("引用回复（Alice）：Why did cache spike?", calls[3])
            self.assertIn("裸 /ai：请结合上述引用消息和附带图片协助回复或排查", calls[3])
            cached_img = self.ws / "state" / "media" / "img_ai_1.png"
            self.assertTrue(cached_img.is_file())
            self.assertIn(f"![图片]({cached_img})", calls[3])

            # Super working -> safe queue notice without interrupting
            before = len(calls)
            super_state["status"] = "working"
            self.backend.push_message("me_ai_busy", GROUP_ENG, ME, "/ai check logs", chat_type=2, chat_name="Engineering", anchor="om_root_42")
            await daemon.poll_once()
            for _ in range(40):
                if any("安全排队" in s["text"] for s in self.backend.sent):
                    break
                await asyncio.sleep(0.02)
            self.assertTrue(any("安全排队" in s["text"] for s in self.backend.sent))
            await asyncio.sleep(0.08)
            self.assertEqual(len(calls), before)
            super_state["status"] = "idle"
            await daemon.router.wait_idle()
            self.assertEqual(len(calls), before + 1)

            await daemon.router.shutdown()
            storage.close()

        asyncio.run(scenario())

    def test_batching_cancel_on_owner_reply_reaction_and_check_handled_skip(self) -> None:
        calls: list[str] = []
        daemon, storage, _ = self._build_daemon(
            ask_fn=lambda p, t: (calls.append(p) or True, "ok"),
            cfg_overrides={"batch_delay": 0.12, "batch_max_wait": 0.35},
        )

        async def scenario() -> None:
            # 1. Batch merging: group @me + same sender follow-up without @me -> merged into 1 delivery
            self.backend.push_message("b1", GROUP_ENG, BOB, "@Owner first part", chat_type=2, chat_name="Engineering", sender_name="Bob", at_me=True, anchor="anc_batch")
            self.backend.push_message("b2", GROUP_ENG, BOB, "second part without mention", chat_type=2, chat_name="Engineering", sender_name="Bob", at_me=False, anchor="anc_batch")
            await daemon.poll_once()
            await daemon.router.wait_idle(timeout=2.0)
            self.assertEqual(len(calls), 1)
            self.assertIn("2 条合并", calls[0])
            self.assertIn("first part", calls[0])
            self.assertIn("second part without mention", calls[0])

            # 2. Owner reply during batch window cancels pending batch
            self.backend.push_message("c1", DM_ALICE, ALICE, "Are you free?", chat_type=1, chat_name="Alice", sender_name="Alice")
            await daemon.poll_once()
            self.backend.push_message("c_reply", DM_ALICE, ME, "Yes!", chat_type=1, chat_name="Alice")
            await daemon.poll_once()
            await daemon.router.wait_idle(timeout=2.0)
            self.assertEqual(len(calls), 1)

            # 3. Owner reaction during batch window cancels pending batch
            self.backend.push_message("r1", DM_ALICE, ALICE, "FYI updated doc", chat_type=1, chat_name="Alice", sender_name="Alice")
            await daemon.poll_once()
            self.backend.push_reaction("r1", from_id=ME, reaction_type="OK", chat_id=DM_ALICE)
            await daemon.poll_once()
            await daemon.router.wait_idle(timeout=2.0)
            self.assertEqual(len(calls), 1)

            # 4. /check-handled skips read messages at flush time
            self.backend.read_states["rd1"] = True
            self.backend.push_message("rd1", DM_ALICE, ALICE, "Already read msg", chat_type=1, chat_name="Alice", sender_name="Alice")
            await daemon.poll_once()
            await daemon.router.wait_idle(timeout=2.0)
            self.assertEqual(len(calls), 1)

            await daemon.router.shutdown()
            storage.close()

        asyncio.run(scenario())

    def test_channel_inbox_auto_append_media_cache_and_silent_reactions(self) -> None:
        threads_path = self.ws / "state" / "threads.json"
        threads_path.write_text(
            json.dumps(
                {
                    "version": 2,
                    "next_id": 4,
                    "threads": [
                        {
                            "id": "t001",
                            "title": "Group triage thread",
                            "working": False,
                            "done": False,
                            "source": "飞书群 · Engineering",
                            "msg_count": 0,
                            "total_msg_count": 0,
                            "unread_count": 0,
                            "meta": {
                                "channel": "lark",
                                "conversation_id": GROUP_ENG,
                                "thread_key": "om_grp_root",
                            },
                            "created_at": "2026-12-03T10:00:00+08:00",
                            "updated_at": "2026-12-03T10:00:00+08:00",
                        },
                        {
                            "id": "t002",
                            "title": "Alice DM thread",
                            "working": False,
                            "done": False,
                            "source": "飞书私聊",
                            "msg_count": 0,
                            "total_msg_count": 0,
                            "unread_count": 0,
                            "meta": {"channel": "lark", "conversation_id": DM_ALICE},
                            "created_at": "2026-12-03T10:00:00+08:00",
                            "updated_at": "2026-12-03T10:00:00+08:00",
                        },
                        {
                            "id": "t003",
                            "title": "Done group thread",
                            "working": False,
                            "done": True,
                            "source": "飞书群 · Closed",
                            "msg_count": 0,
                            "total_msg_count": 0,
                            "unread_count": 0,
                            "meta": {
                                "channel": "lark",
                                "conversation_id": "chat_done_grp",
                                "thread_key": "om_done_root",
                            },
                            "created_at": "2026-12-02T10:00:00+08:00",
                            "updated_at": "2026-12-02T11:00:00+08:00",
                        },
                    ],
                },
                ensure_ascii=False,
                indent=2,
            ),
            encoding="utf-8",
        )

        png_bytes = b"\x89PNG\r\n\x1a\n" + b"\x11" * 40
        webp_bytes = b"RIFF\x18\x00\x00\x00WEBP" + b"\x22" * 20
        self.backend.media_blobs["img_in_1"] = (png_bytes, "image/png")
        self.backend.media_blobs["img_in_2"] = (webp_bytes, "image/webp")

        calls: list[str] = []
        daemon, storage, _ = self._build_daemon(
            ask_fn=lambda p, t: (calls.append(p) or True, "received"),
        )

        async def scenario() -> None:
            # 1. Incoming image message matching t001 -> downloads image, writes state/inbox/e1.json, auto-appends to t001
            self.backend.push_message(
                "in_img_1",
                GROUP_ENG,
                BOB,
                "",
                chat_type=2,
                chat_name="Engineering",
                sender_name="Bob",
                at_me=True,
                anchor="om_grp_root",
                msg_type=5,
                image_keys=["img_in_1"],
            )
            await daemon.poll_once()
            await daemon.router.wait_idle(timeout=3.0)

            # 2. Post reusing img_in_1 (cached on disk) + new img_in_2
            self.backend.push_message(
                "in_post_2",
                GROUP_ENG,
                BOB,
                "Screenshot 1\n[图片]\nScreenshot 2\n[图片]",
                chat_type=2,
                chat_name="Engineering",
                sender_name="Bob",
                at_me=True,
                anchor="om_grp_root",
                msg_type=2,
                image_keys=["img_in_1", "img_in_2"],
            )
            await daemon.poll_once()
            await daemon.router.wait_idle(timeout=3.0)

            # 3. Reactions from others on owner's message -> silently archived ONLY when matching 1 open Thread, NEVER wakes Super
            before_calls = len(calls)
            self.backend.push_reaction(
                "om_owner_grp",
                from_id=BOB,
                sender_name="Bob",
                reaction_type="OK",
                chat_id=GROUP_ENG,
                chat_name="Engineering",
                chat_type=2,
                anchor="om_grp_root",
                target_is_own=True,
                target_content="Deployed fix",
            )
            # Duplicate replay -> deduped
            self.backend.push_reaction(
                "om_owner_grp",
                from_id=BOB,
                sender_name="Bob",
                reaction_type="OK",
                chat_id=GROUP_ENG,
                chat_name="Engineering",
                chat_type=2,
                anchor="om_grp_root",
                target_is_own=True,
                target_content="Deployed fix",
            )
            # Cancelled -> ignored
            self.backend.push_reaction(
                "om_owner_grp",
                from_id=ALICE,
                sender_name="Alice",
                reaction_type="THUMBSUP",
                is_cancelled=True,
                chat_id=GROUP_ENG,
                chat_type=2,
                anchor="om_grp_root",
                target_is_own=True,
            )
            # Done thread -> ignored
            self.backend.push_reaction(
                "om_done_msg",
                from_id=BOB,
                sender_name="Bob",
                reaction_type="OK",
                chat_id="chat_done_grp",
                chat_type=2,
                anchor="om_done_root",
                target_is_own=True,
            )
            # Open DM thread (empty thread_key) -> silently archived to t002
            self.backend.push_reaction(
                "om_owner_dm",
                from_id=ALICE,
                sender_name="Alice",
                reaction_type="Get",
                chat_id=DM_ALICE,
                chat_name="Alice",
                chat_type=1,
                anchor="",
                target_is_own=True,
                target_content="Sync at 10am",
            )
            # Unmatched DM -> silently ignored
            self.backend.push_reaction(
                "om_unmatched",
                from_id=CAROL,
                sender_name="Carol",
                reaction_type="THUMBSUP",
                chat_id="chat_dm_carol",
                chat_name="Carol",
                chat_type=1,
                target_is_own=True,
            )
            await daemon.poll_once()
            await daemon.router.wait_idle(timeout=3.0)
            self.assertEqual(len(calls), before_calls)

            await daemon.router.shutdown()
            storage.close()

        asyncio.run(scenario())

        media_dir = self.ws / "state" / "media"
        p1 = media_dir / "img_in_1.png"
        p2 = media_dir / "img_in_2.webp"
        self.assertTrue(p1.is_file())
        self.assertTrue(p2.is_file())
        self.assertEqual(stat.S_IMODE(os.stat(media_dir).st_mode), 0o700)
        self.assertEqual(stat.S_IMODE(os.stat(p1).st_mode), 0o600)
        self.assertEqual([c["key"] for c in self.backend.download_calls], ["img_in_1", "img_in_2"])

        self.assertEqual(len(calls), 2)
        self.assertIn("ev=e1 | 已自动归入 t001 (m-001)", calls[0])
        self.assertIn(f"![图片]({p1})", calls[0])
        self.assertIn("ev=e2 | 已自动归入 t001 (m-002)", calls[1])
        self.assertIn(f"Screenshot 1\n![图片]({p1})\nScreenshot 2\n![图片]({p2})", calls[1])

        board = json.loads(threads_path.read_text(encoding="utf-8"))
        self.assertEqual(board["version"], 2)
        t1, t2, t3 = board["threads"]
        for th in (t1, t2, t3):
            self.assertNotIn("messages", th)
        self.assertEqual(t1["msg_count"], 3)
        self.assertFalse(t1["working"])
        self.assertEqual(t2["msg_count"], 1)
        self.assertEqual(t3["msg_count"], 0)

        t1_msgs = thread_store.read_thread_messages("t001", data_path=str(threads_path))
        t2_msgs = thread_store.read_thread_messages("t002", data_path=str(threads_path))
        t3_msgs = thread_store.read_thread_messages("t003", data_path=str(threads_path))
        self.assertEqual(len(t1_msgs), 3)
        self.assertEqual(t1_msgs[0]["text"], f"![图片]({p1})")
        self.assertEqual(t1_msgs[2]["text"], "[表情回应] OK")
        self.assertEqual(t1_msgs[2]["quote"], "Deployed fix")
        self.assertEqual(len(t2_msgs), 1)
        self.assertEqual(t2_msgs[0]["text"], "[表情回应] Get")
        self.assertEqual(t3_msgs, [])
        self.assertEqual(self.backend.sent, [])

    def test_lark_ctl_all_commands_and_atomic_dedup(self) -> None:
        state_dir = self.root / "ctl_state"
        st = GatewayStorage(state_dir / "state.db")
        st.set_cursor("boot-cursor-1", 42)
        d1 = st.draft_add(
            source_chat_id=DM_ALICE,
            source_chat_name="Alice",
            source_chat_type=1,
            source_msg_id="om_a1",
            source_anchor="",
            sender_id=ALICE,
            sender_name="Alice",
            original_content="Meeting time?",
            summary="Alice asked meeting time",
            draft_reply="10am works",
        )
        d2 = st.draft_add(
            source_chat_id=GROUP_ENG,
            source_chat_name="Engineering",
            source_chat_type=2,
            source_msg_id="om_b2",
            source_anchor="om_topic_88",
            sender_id=BOB,
            sender_name="Bob",
            original_content="Status update?",
            summary="Bob asked status",
            draft_reply="Investigating",
        )
        d3 = st.draft_add(
            source_chat_id=DM_ALICE,
            source_chat_name="Alice",
            source_chat_type=1,
            source_msg_id="om_a3",
            source_anchor="",
            sender_id=ALICE,
            sender_name="Alice",
            original_content="Skip me",
            summary="Optional FYI",
            draft_reply="Thanks",
        )
        st.close()
        self.assertEqual((d1, d2, d3), (1, 2, 3))

        # 1. health (read-only, 0 messages sent)
        r_health = self._run_ctl(state_dir, "health", "--json")
        self.assertEqual(r_health.returncode, 0, r_health.stderr)
        self.assertTrue(json.loads(r_health.stdout)["ok"])
        self.assertEqual(self.backend.sent, [])

        # 2. status & status --probe (never exposes raw token)
        r_status = self._run_ctl(state_dir, "status", "--probe", "--json")
        self.assertEqual(r_status.returncode, 0, r_status.stderr)
        self.assertNotIn(BRIDGE_TOKEN, r_status.stdout)
        status_obj = json.loads(r_status.stdout)
        self.assertEqual(status_obj["cursor"], {"boot_id": "boot-cursor-1", "last_seq": 42})
        self.assertEqual(status_obj["pending"]["drafts_pending"], 3)
        self.assertTrue(status_obj["token_configured"])
        self.assertTrue(status_obj["bridge_health"]["ok"])

        # 3. pending
        r_pend = self._run_ctl(state_dir, "pending", "--json")
        self.assertEqual(r_pend.returncode, 0, r_pend.stderr)
        self.assertEqual([x["id"] for x in json.loads(r_pend.stdout)], [1, 2, 3])

        # 4. send + duplicate guard
        r_s1 = self._run_ctl(state_dir, "send", "1", "--json")
        self.assertEqual(r_s1.returncode, 0, r_s1.stderr)
        self.assertTrue(json.loads(r_s1.stdout)["ok"])
        r_s1_dup = self._run_ctl(state_dir, "send", "1")
        self.assertEqual(r_s1_dup.returncode, 2)
        self.assertIn("不会重复发送", r_s1_dup.stderr)

        # 5. send #2 with custom rewrite preserving root_id
        r_s2 = self._run_ctl(state_dir, "send", "#2", "Fixed in latest build")
        self.assertEqual(r_s2.returncode, 0, r_s2.stderr)
        grp_sent = [m for m in self.backend.sent if m["chat_id"] == GROUP_ENG]
        self.assertEqual(len(grp_sent), 1)
        self.assertEqual(grp_sent[0]["root_id"], "om_topic_88")
        self.assertEqual(grp_sent[0]["text"], "Fixed in latest build")

        # 6. skip + duplicate skip guard
        r_sk = self._run_ctl(state_dir, "skip", "3", "--json")
        self.assertEqual(r_sk.returncode, 0, r_sk.stderr)
        self.assertEqual(self._run_ctl(state_dir, "skip", "3").returncode, 2)
        self.assertEqual(json.loads(self._run_ctl(state_dir, "pending", "--json").stdout), [])

        # 7. history + --download-media
        png_bytes = b"\x89PNG\r\n\x1a\n" + b"\x05" * 24
        self.backend.media_blobs["img_hist_1"] = (png_bytes, "image/png")
        self.backend.push_message(
            "h_img",
            GROUP_ENG,
            BOB,
            "[图片]",
            chat_type=2,
            sender_name="Bob",
            msg_type=5,
            image_keys=["img_hist_1"],
            reactions=[{"emoji_type": "Yes", "count": 1, "users": [{"user_id": "u1", "name": "Alice"}]}],
        )
        r_hist_txt = self._run_ctl(state_dir, "history", GROUP_ENG, "--limit", "5")
        self.assertEqual(r_hist_txt.returncode, 0, r_hist_txt.stderr)
        self.assertIn("[表情: Yes(Alice)]", r_hist_txt.stdout)
        self.assertIn("[图片: img_hist_1]", r_hist_txt.stdout)

        r_hist_dl = self._run_ctl(state_dir, "history", GROUP_ENG, "--limit", "5", "--download-media", "--json")
        self.assertEqual(r_hist_dl.returncode, 0, r_hist_dl.stderr)
        expected_media = self.ws / "state" / "media" / "img_hist_1.png"
        self.assertTrue(expected_media.is_file())
        hist_items = json.loads(r_hist_dl.stdout)
        self.assertEqual(hist_items[-1]["local_images"], [str(expected_media)])

        # 8. send-chat with --mention + Markdown image upload + invalid mention check
        local_img = self.root / "upload_shot.png"
        local_img.write_bytes(png_bytes)
        r_sc = self._run_ctl(
            state_dir,
            "send-chat",
            GROUP_ENG,
            f"Please check ![shot]({local_img}) and https://example.com/a.png",
            "--mention",
            "1001:Alice",
            "--mention",
            "1001:Alice",
            "--mention",
            "1002:Bob",
            "--json",
        )
        self.assertEqual(r_sc.returncode, 0, r_sc.stderr)
        sc_out = json.loads(r_sc.stdout)
        self.assertEqual(sc_out["mentions"], [{"user_id": "1001", "name": "Alice"}, {"user_id": "1002", "name": "Bob"}])
        self.assertEqual(len(sc_out["uploaded_images"]), 1)
        last_sent = self.backend.sent[-1]
        self.assertTrue(last_sent["markdown"])
        self.assertIn(sc_out["uploaded_images"][0]["image_key"], last_sent["text"])
        self.assertIn("https://example.com/a.png", last_sent["text"])

        r_bad_mention = self._run_ctl(state_dir, "send-chat", GROUP_ENG, "hi", "--mention", "not_a_number:Alice")
        self.assertNotEqual(r_bad_mention.returncode, 0)

        # 9. react add & delete
        r_rx1 = self._run_ctl(state_dir, "react", "om_msg_1", "OK", "--json")
        self.assertEqual(r_rx1.returncode, 0, r_rx1.stderr)
        r_rx2 = self._run_ctl(state_dir, "react", "om_msg_1", "OK", "--delete", "--json")
        self.assertEqual(r_rx2.returncode, 0, r_rx2.stderr)
        self.assertEqual(
            self.backend.reactions_sent[-2:],
            [
                {"msg_id": "om_msg_1", "emoji": "OK", "delete": False},
                {"msg_id": "om_msg_1", "emoji": "OK", "delete": True},
            ],
        )

    def test_daemon_sse_and_poll_cursor_resume_across_restarts_and_tunnel_lifecycle(self) -> None:
        calls: list[str] = []

        # Part A: SSE cursor resume across daemon restart + bridge boot_id restart
        async def sse_scenario() -> None:
            d1, st1, _ = self._build_daemon(
                ask_fn=lambda p, t: (calls.append(p) or True, "ok"),
                cfg_overrides={"use_sse": True},
                state_name="sse_state",
            )
            task1 = asyncio.create_task(d1.run())
            await asyncio.sleep(0.1)
            self.backend.push_message("sse_1", DM_ALICE, ALICE, "First SSE msg", chat_type=1, sender_name="Alice")
            for _ in range(50):
                if len(calls) >= 1:
                    break
                await asyncio.sleep(0.02)
            self.assertEqual(len(calls), 1)
            d1.request_stop()
            await asyncio.wait_for(task1, timeout=5.0)
            boot1, seq1 = st1.get_cursor()
            st1.close()
            self.assertEqual(boot1, self.backend.boot_id)
            self.assertEqual(seq1, 1)

            # Restart daemon with same state dir -> resumes at seq=1, does NOT replay sse_1
            d2, st2, _ = self._build_daemon(
                ask_fn=lambda p, t: (calls.append(p) or True, "ok"),
                cfg_overrides={"use_sse": True},
                state_name="sse_state",
            )
            task2 = asyncio.create_task(d2.run())
            await asyncio.sleep(0.1)
            self.backend.push_message("sse_2", DM_ALICE, ALICE, "Second SSE msg", chat_type=1, sender_name="Alice")
            for _ in range(50):
                if len(calls) >= 2:
                    break
                await asyncio.sleep(0.02)
            self.assertEqual(len(calls), 2)
            self.assertIn("Second SSE msg", calls[1])

            # Simulate bridge restart (boot_id change) + replay of already-seen msg_id sse_2 + brand new sse_3
            self.backend.simulate_restart("boot-restarted-2")
            self.backend.push_message("sse_2", DM_ALICE, ALICE, "Replayed duplicate", chat_type=1, sender_name="Alice")
            self.backend.push_message("sse_3", DM_ALICE, ALICE, "After restart msg", chat_type=1, sender_name="Alice")
            for _ in range(80):
                if len(calls) >= 3:
                    break
                await asyncio.sleep(0.02)
            self.assertEqual(len(calls), 3)
            self.assertIn("After restart msg", calls[2])
            d2.request_stop()
            await asyncio.wait_for(task2, timeout=5.0)
            boot2, seq2 = st2.get_cursor()
            st2.close()
            self.assertEqual(boot2, "boot-restarted-2")
            self.assertEqual(seq2, 2)

        asyncio.run(sse_scenario())

        # Part B: Daemon with transport='ssh_tunnel' starts & stops tunnel; transport='direct' never touches tunnel
        async def tunnel_daemon_scenario() -> None:
            fake_proc = _FakeProcess(exit_after=None, rc=0)

            async def fake_exec(*cmd: Any, **kwargs: Any) -> _FakeProcess:
                _ = cmd, kwargs
                return fake_proc

            mgr = SSHTunnelManager(
                host="remote-bridge-host",
                local_port=18766,
                remote_port=8766,
                subprocess_exec=fake_exec,
                probe_fn=lambda h, p: True,
                log_fn=lambda _: None,
            )
            d_tun, st_tun, _ = self._build_daemon(
                cfg_overrides={"use_sse": False, "transport": "ssh_tunnel", "gateway_url": self.server.url},
                state_name="tun_state",
                tunnel_manager=mgr,
            )
            run_task = asyncio.create_task(d_tun.run())
            await asyncio.sleep(0.08)
            self.assertEqual(mgr.launch_count, 1)
            d_tun.request_stop()
            await asyncio.wait_for(run_task, timeout=5.0)
            st_tun.close()
            self.assertTrue(fake_proc.terminated)
            self.assertFalse(mgr.is_running)

            # Direct mode leaves tunnel_manager as None
            d_dir, st_dir, _ = self._build_daemon(
                cfg_overrides={"use_sse": False, "transport": "direct"},
                state_name="dir_state",
            )
            dir_task = asyncio.create_task(d_dir.run())
            await asyncio.sleep(0.05)
            self.assertIsNone(d_dir.tunnel_manager)
            d_dir.request_stop()
            await asyncio.wait_for(dir_task, timeout=5.0)
            st_dir.close()

        asyncio.run(tunnel_daemon_scenario())

    def test_super_context_and_agy_runner_and_sqlite_schema_compat(self) -> None:
        # SuperContextProvider orders working first, hides meta and done, reads v2 preview & summary fallback
        ctx_text = SuperContextProvider(self.ws, team_ls_runner=lambda: "super agy idle w1:p1").build(force=True)
        self.assertIn("- t001 [进行中] Gateway unification", ctx_text)
        self.assertIn("- t002 API latency investigation — Can we check p99?", ctx_text)
        self.assertIn("- t003 Archived topic — Closed summary fallback", ctx_text)
        self.assertLess(ctx_text.index("t001"), ctx_text.index("t002"))
        self.assertNotIn("chat_hidden", ctx_text)
        self.assertNotIn("meta", ctx_text)
        self.assertIn("sample-app", ctx_text)
        self.assertIn("super agy idle", ctx_text)

        # AgyRunner flags & parser
        st = GatewayStorage(self.root / "agy.db")
        try:
            tables = {
                r[0]
                for r in st.conn.execute("SELECT name FROM sqlite_master WHERE type='table'").fetchall()
            }
            self.assertTrue(
                {
                    "kv_state",
                    "seen_messages",
                    "seen_reactions",
                    "triage_drafts",
                    "agent_sessions",
                    "lark_super_requests",
                    "super_requests",
                }.issubset(tables)
            )
            cfg = load_config({"super_dir": str(self.ws)}, environ={"SUPER_LARK_NO_DOTENV": "1"})
            runner = AgyRunner(cfg, st)
            for args in (runner.build_triage_args(), runner.build_session_args({"id": "c1", "started": True})):
                self.assertIn("--dangerously-skip-permissions", args)
                self.assertNotIn("--sandbox", args)
                self.assertNotIn("--mode", args)
            out_txt, cid = parse_agy_output(
                '{"event":"init","conversation_id":"conv-1"}\n'
                '{"event":"result","result":{"status":"SUCCESS","response":"Done","conversation_id":"conv-1"}}\n'
            )
            self.assertEqual((out_txt, cid), ("Done", "conv-1"))
        finally:
            st.close()

    def test_poll_503_recovery_queued_recheck_and_ctl_send_failure_rollback(self) -> None:
        super_state = {"status": "working"}
        calls: list[str] = []
        daemon, storage, _ = self._build_daemon(
            status_fn=lambda: super_state["status"],
            ask_fn=lambda p, t: (calls.append(p) or True, "ok"),
            state_name="recheck_state",
        )

        async def scenario() -> None:
            # 1. Transient 503 on poll raises BridgeError, subsequent poll succeeds and advances cursor
            self.backend.fail_next_polls = 1
            self.backend.push_message("q1", DM_ALICE, ALICE, "Will be read while queued", chat_type=1, sender_name="Alice")
            with self.assertRaises(BridgeError) as ctx:
                await daemon.poll_once()
            self.assertEqual(ctx.exception.status, 503)

            n = await daemon.poll_once()
            self.assertEqual(n, 1)
            await asyncio.sleep(0.06)
            # Mark message read while Super is still busy -> pre-dispatch check skips it once Super becomes idle
            self.backend.read_states["q1"] = True
            super_state["status"] = "idle"
            await daemon.router.wait_idle(timeout=3.0)
            self.assertEqual(calls, [])

            # Next unread message is delivered normally
            self.backend.push_message("q2", DM_ALICE, ALICE, "Unread follow-up", chat_type=1, sender_name="Alice")
            await daemon.poll_once()
            await daemon.router.wait_idle(timeout=3.0)
            self.assertEqual(len(calls), 1)
            self.assertIn("Unread follow-up", calls[0])

            await daemon.router.shutdown()
            storage.close()

        asyncio.run(scenario())

        # 2. lark-ctl send failure (bad token -> 401) rolls draft status back from sending -> pending
        ctl_state = self.root / "ctl_rollback_state"
        st = GatewayStorage(ctl_state / "state.db")
        did = st.draft_add(
            source_chat_id=DM_ALICE,
            source_chat_name="Alice",
            source_chat_type=1,
            source_msg_id="om_rb1",
            source_anchor="",
            sender_id=ALICE,
            sender_name="Alice",
            original_content="Ping",
            summary="Ping",
            draft_reply="Pong",
        )
        st.close()
        self.assertEqual(did, 1)

        r_fail = self._run_ctl(ctl_state, "send", "1", extra_env={"SUPER_LARK_GATEWAY_TOKEN": "bad-token"})
        self.assertEqual(r_fail.returncode, 1)
        st_chk = GatewayStorage(ctl_state / "state.db")
        self.assertEqual(st_chk.draft_get(1)["status"], "pending")
        st_chk.close()

        # Retry with valid token succeeds
        r_ok = self._run_ctl(ctl_state, "send", "1", "--json")
        self.assertEqual(r_ok.returncode, 0, r_ok.stderr)
        self.assertTrue(json.loads(r_ok.stdout)["ok"])

    def test_resolve_thread_anchor_contract(self) -> None:
        # Explicit is_thread is authoritative (overrides root_id / anchor / chat_type)
        self.assertEqual(
            resolve_thread_anchor({"is_thread": False, "anchor": "om_x", "root_id": "om_x", "chat_type": 3}),
            (False, ""),
        )
        self.assertEqual(
            resolve_thread_anchor({"is_thread": True, "anchor": "om_topic_1", "root_id": "om_topic_1"}),
            (True, "om_topic_1"),
        )
        self.assertEqual(
            resolve_thread_anchor({"is_thread": True, "anchor": "", "root_id": "om_topic_2"}),
            (True, "om_topic_2"),
        )
        self.assertEqual(resolve_thread_anchor({"is_thread": True, "anchor": "", "root_id": ""}), (False, ""))

        # Explicit scope fallback when is_thread is absent
        self.assertEqual(
            resolve_thread_anchor({"scope": "chat", "anchor": "om_x", "root_id": "om_x", "chat_type": 3}),
            (False, ""),
        )
        self.assertEqual(resolve_thread_anchor({"scope": "topic", "anchor": "om_t1"}), (True, "om_t1"))

        # Legacy Bridge safe degradation (neither is_thread nor scope present)
        self.assertEqual(
            resolve_thread_anchor({"chat_type": 1, "anchor": "om_p2p", "root_id": "om_p2p", "position": -3}),
            (False, ""),
        )
        self.assertEqual(
            resolve_thread_anchor({"chat_type": 2, "anchor": "", "root_id": "om_q1", "parent_id": "om_q1"}),
            (False, ""),
        )
        self.assertEqual(
            resolve_thread_anchor({"chat_type": 3, "anchor": "om_tg1", "root_id": "om_tg1", "position": 12}),
            (True, "om_tg1"),
        )
        self.assertEqual(
            resolve_thread_anchor(
                {"chat_type": 2, "msg_id": "om_sub_2", "anchor": "om_sub_1", "root_id": "om_sub_1", "parent_id": "om_sub_1", "position": -3}
            ),
            (True, "om_sub_1"),
        )
        self.assertEqual(
            resolve_thread_anchor(
                {"msg_id": "om_root_1", "anchor": "om_root_1", "root_id": "", "parent_id": "", "position": 7}
            ),
            (True, "om_root_1"),
        )
        self.assertEqual(
            resolve_thread_anchor({"type": "reaction", "chat_type": 2, "anchor": "om_rx_anc", "root_id": "om_rx_anc"}),
            (True, "om_rx_anc"),
        )
        # Legacy reaction with empty anchor MUST NOT fall back to root_id
        self.assertEqual(
            resolve_thread_anchor({"type": "reaction", "chat_type": 2, "anchor": "", "root_id": "om_rx_root"}),
            (False, ""),
        )
        # Locally-saved sent topic reply before echo (position missing/0 + root_id)
        self.assertEqual(
            resolve_thread_anchor({"msg_id": "om_sent_1", "anchor": "om_t_root", "root_id": "om_t_root", "parent_id": "om_t_root"}),
            (True, "om_t_root"),
        )
        # Legacy normal-group main-chat quote (position > 0 + root_id/parent_id) -> safely degrades to (False, "")
        self.assertEqual(
            resolve_thread_anchor(
                {"chat_type": 2, "msg_id": "om_q_2", "anchor": "om_q_1", "root_id": "om_q_1", "parent_id": "om_q_1", "position": 9}
            ),
            (False, ""),
        )

    def test_main_chat_quote_vs_real_subthread_batching_and_quote_chain_append(self) -> None:
        threads_path = self.ws / "state" / "threads.json"
        threads_path.write_text(
            json.dumps(
                {
                    "version": 2,
                    "next_id": 3,
                    "threads": [
                        {
                            "id": "t001",
                            "title": "Main chat issue",
                            "working": False,
                            "done": False,
                            "source": "飞书群 · Engineering",
                            "msg_count": 1,
                            "total_msg_count": 1,
                            "unread_count": 1,
                            "meta": {
                                "channel": "lark",
                                "conversation_id": GROUP_ENG,
                                "ingested_events": [f"msg:{GROUP_ENG}:m_main_root"],
                            },
                            "created_at": "2026-12-03T10:00:00+08:00",
                            "updated_at": "2026-12-03T10:00:00+08:00",
                        },
                        {
                            "id": "t002",
                            "title": "Real subthread topic",
                            "working": False,
                            "done": False,
                            "source": "飞书群 · Engineering",
                            "msg_count": 0,
                            "total_msg_count": 0,
                            "unread_count": 0,
                            "meta": {
                                "channel": "lark",
                                "conversation_id": GROUP_ENG,
                                "thread_key": "m_sub_root",
                            },
                            "created_at": "2026-12-03T10:00:00+08:00",
                            "updated_at": "2026-12-03T10:00:00+08:00",
                        },
                    ],
                },
                ensure_ascii=False,
                indent=2,
            ),
            encoding="utf-8",
        )

        calls: list[str] = []
        daemon, storage, _ = self._build_daemon(
            ask_fn=lambda p, t: (calls.append(p) or True, "ok"),
            cfg_overrides={"batch_delay": 0.12, "batch_max_wait": 0.35},
            state_name="quote_vs_thread_state",
        )

        async def scenario() -> None:
            # Seed original main-chat message in history so quote lookup resolves
            self.backend.push_message(
                "m_main_root",
                GROUP_ENG,
                ALICE,
                "Prod latency jumped",
                chat_type=2,
                chat_name="Engineering",
                sender_name="Alice",
                at_me=False,
                is_thread=False,
            )
            await daemon.poll_once()

            # Direct payload check on a single main-chat quote event
            single_quote_ev = {
                "type": "message",
                "chat_id": GROUP_ENG,
                "chat_name": "Engineering",
                "chat_type": 2,
                "msg_id": "m_probe_q",
                "is_thread": False,
                "scope": "chat",
                "anchor": "",
                "root_id": "m_main_root",
                "parent_id": "m_main_root",
                "quote_id": "m_main_root",
                "from_id": BOB,
                "sender_name": "Bob",
                "content": "@Owner checking logs now",
                "at_me": True,
                "create_time": int(time.time()),
            }
            probe_prompt, probe_payload = await daemon.router._build_triage_prompt_and_payload([single_quote_ev])
            self.assertNotIn("anchor=", probe_prompt)
            self.assertIn("引用回复（Alice）：Prod latency jumped", probe_prompt)
            self.assertIs(probe_payload["is_thread"], False)
            self.assertEqual(probe_payload["thread_key"], "")
            self.assertEqual(probe_payload["root_id"], "")
            self.assertEqual(probe_payload["quote"], "Alice：Prod latency jumped")
            self.assertEqual(probe_payload["quote_id"], "m_main_root")
            self.assertEqual(probe_payload["quote_ids"], ["m_main_root"])

            # 1) Main-chat plain @me + main-chat quote reply merge under (GROUP_ENG, "")
            #    while real sub-thread reply batches separately under (GROUP_ENG, "m_sub_root")!
            self.backend.push_message(
                "m_batch_plain",
                GROUP_ENG,
                BOB,
                "@Owner quick follow-up in main",
                chat_type=2,
                chat_name="Engineering",
                sender_name="Bob",
                at_me=True,
                is_thread=False,
            )
            self.backend.push_message(
                "m_batch_quote",
                GROUP_ENG,
                BOB,
                "quoting the latency alert",
                chat_type=2,
                chat_name="Engineering",
                sender_name="Bob",
                at_me=False,
                is_thread=False,
                anchor="",
                root_id="m_main_root",
                parent_id="m_main_root",
                quote_id="m_main_root",
            )
            self.backend.push_message(
                "m_sub_reply",
                GROUP_ENG,
                CAROL,
                "@Owner update inside real subthread",
                chat_type=2,
                chat_name="Engineering",
                sender_name="Carol",
                at_me=True,
                is_thread=True,
                anchor="m_sub_root",
                root_id="m_sub_root",
                parent_id="m_sub_root",
                position=-3,
            )
            await daemon.poll_once()
            await daemon.router.wait_idle(timeout=3.0)

            self.assertEqual(len(calls), 2)
            main_call = next(c for c in calls if "2 条合并" in c and "quick follow-up in main" in c)
            sub_call = next(c for c in calls if "原话：@Owner update inside real subthread" in c)
            self.assertIn("2 条合并", main_call)
            self.assertIn("quoting the latency alert", main_call)
            self.assertNotIn("anchor=", main_call)
            self.assertIn("已自动归入 t001", main_call)
            self.assertIn("anchor=m_sub_root", sub_call)
            self.assertIn("已自动归入 t002", sub_call)

            # 2) Chained main-chat quote (quoting m_batch_quote) also auto-appends to t001
            self.backend.push_message(
                "m_chain_q",
                GROUP_ENG,
                ALICE,
                "@Owner confirmed root cause",
                chat_type=2,
                chat_name="Engineering",
                sender_name="Alice",
                at_me=True,
                is_thread=False,
                anchor="",
                root_id="m_main_root",
                parent_id="m_batch_quote",
                quote_id="m_batch_quote",
            )
            await daemon.poll_once()
            await daemon.router.wait_idle(timeout=3.0)
            self.assertEqual(len(calls), 3)
            self.assertIn("已自动归入 t001", calls[2])
            self.assertNotIn("anchor=", calls[2])

            await daemon.router.shutdown()
            storage.close()

        asyncio.run(scenario())

        # Verify t001.meta NEVER got root_id / thread_key while t002 kept its thread_key
        board = json.loads(threads_path.read_text(encoding="utf-8"))
        t1 = next(th for th in board["threads"] if th["id"] == "t001")
        t2 = next(th for th in board["threads"] if th["id"] == "t002")
        self.assertNotIn("thread_key", t1["meta"])
        self.assertNotIn("root_id", t1["meta"])
        self.assertEqual(t2["meta"]["thread_key"], "m_sub_root")
        t1_msgs = thread_store.read_thread_messages("t001", data_path=str(threads_path))
        self.assertEqual(len(t1_msgs), 2)
        self.assertIn("confirmed root cause", t1_msgs[1]["text"])
        t2_msgs = thread_store.read_thread_messages("t002", data_path=str(threads_path))
        self.assertEqual(len(t2_msgs), 1)
        self.assertIn("update inside real subthread", t2_msgs[0]["text"])

    def test_legacy_bridge_degradation_owner_ai_quote_and_reaction_on_quote(self) -> None:
        threads_path = self.ws / "state" / "threads.json"
        threads_path.write_text(
            json.dumps(
                {
                    "version": 2,
                    "next_id": 3,
                    "threads": [
                        {
                            "id": "t001",
                            "title": "Topic thread",
                            "working": False,
                            "done": False,
                            "source": "飞书群 · Engineering",
                            "msg_count": 0,
                            "total_msg_count": 0,
                            "unread_count": 0,
                            "meta": {
                                "channel": "lark",
                                "conversation_id": GROUP_ENG,
                                "thread_key": "om_topic_existing",
                            },
                            "created_at": "2026-12-03T10:00:00+08:00",
                            "updated_at": "2026-12-03T10:00:00+08:00",
                        },
                        {
                            "id": "t002",
                            "title": "Main chat thread",
                            "working": False,
                            "done": False,
                            "source": "飞书群 · Engineering",
                            "msg_count": 0,
                            "total_msg_count": 0,
                            "unread_count": 0,
                            "meta": {
                                "channel": "lark",
                                "conversation_id": GROUP_ENG,
                            },
                            "created_at": "2026-12-03T10:00:00+08:00",
                            "updated_at": "2026-12-03T10:00:00+08:00",
                        },
                    ],
                },
                ensure_ascii=False,
                indent=2,
            ),
            encoding="utf-8",
        )

        calls: list[str] = []

        def ask_fn(prompt: str, timeout: int) -> tuple[bool, str]:
            _ = timeout
            calls.append(prompt)
            if "【本人 /ai 指令】" in prompt:
                return True, "Main chat AI answer"
            return True, "delivered"

        daemon, storage, _ = self._build_daemon(
            ask_fn=ask_fn,
            state_name="legacy_and_quote_state",
        )

        async def scenario() -> None:
            # 1) Legacy Bridge normal-group quote (no is_thread/scope, position > 0) -> degrades to main chat
            self.backend.push_message(
                "m_leg_quote",
                GROUP_ENG,
                BOB,
                "@Owner legacy quote in main",
                chat_type=2,
                chat_name="Engineering",
                sender_name="Bob",
                at_me=True,
                anchor="om_q_orig",
                root_id="om_q_orig",
                parent_id="om_q_orig",
                position=9,
                include_is_thread=False,
            )
            # 2) Legacy Bridge normal-group sub-thread (no is_thread/scope, position=-3) -> real topic
            self.backend.push_message(
                "m_leg_sub",
                GROUP_ENG,
                BOB,
                "@Owner legacy subthread reply",
                chat_type=2,
                chat_name="Engineering",
                sender_name="Bob",
                at_me=True,
                anchor="om_sub_leg",
                root_id="om_sub_leg",
                parent_id="om_sub_leg",
                position=-3,
                include_is_thread=False,
            )
            # 3) Legacy Bridge topic group (chat_type=3, no is_thread/scope, position > 0) -> real topic
            self.backend.push_message(
                "m_leg_tg",
                "chat_topic_grp",
                CAROL,
                "@Owner legacy topic group msg",
                chat_type=3,
                chat_name="Topic Room",
                sender_name="Carol",
                at_me=True,
                anchor="om_tg_root",
                root_id="om_tg_root",
                parent_id="om_tg_root",
                position=10,
                include_is_thread=False,
            )
            await daemon.poll_once()
            await daemon.router.wait_idle(timeout=3.0)

            self.assertEqual(len(calls), 3)
            call_leg_q = next(c for c in calls if "原话：@Owner legacy quote in main" in c)
            call_leg_sub = next(c for c in calls if "原话：@Owner legacy subthread reply" in c)
            call_leg_tg = next(c for c in calls if "原话：@Owner legacy topic group msg" in c)
            self.assertNotIn("anchor=", call_leg_q)
            self.assertIn("anchor=om_sub_leg", call_leg_sub)
            self.assertIn("anchor=om_tg_root", call_leg_tg)

            inbox_by_mid = {
                ev["message_id"]: ev
                for ev in channel_inbox.list_inbox_events(limit=10, threads_file=str(threads_path))
            }
            ev_leg_q = inbox_by_mid["m_leg_quote"]
            ev_leg_sub = inbox_by_mid["m_leg_sub"]
            ev_leg_tg = inbox_by_mid["m_leg_tg"]
            self.assertEqual(ev_leg_q["thread_key"], "")
            self.assertIs(ev_leg_q["is_thread"], False)
            self.assertNotIn("root_id", ev_leg_q["meta"])
            self.assertEqual(ev_leg_q["quote_id"], "om_q_orig")
            self.assertEqual(ev_leg_sub["thread_key"], "om_sub_leg")
            self.assertEqual(ev_leg_sub["meta"]["root_id"], "om_sub_leg")
            self.assertEqual(ev_leg_tg["thread_key"], "om_tg_root")
            self.assertEqual(ev_leg_tg["meta"]["root_id"], "om_tg_root")

            # 4) Owner /ai quoting a main-chat message -> replies in main chat (root_id=None) with quoted text
            self.backend.push_message(
                "m_main_target",
                GROUP_ENG,
                ALICE,
                "Redis memory hit 90%",
                chat_type=2,
                chat_name="Engineering",
                sender_name="Alice",
                at_me=False,
                is_thread=False,
            )
            self.backend.push_message(
                "m_owner_ai_q",
                GROUP_ENG,
                ME,
                "/ai explain cause",
                chat_type=2,
                chat_name="Engineering",
                is_thread=False,
                anchor="",
                root_id="m_main_target",
                parent_id="m_main_target",
                quote_id="m_main_target",
            )
            await daemon.poll_once()
            await daemon.router.wait_idle(timeout=3.0)
            self.assertEqual(len(calls), 4)
            self.assertIn("【本人 /ai 指令】", calls[3])
            self.assertIn("引用回复（Alice）：Redis memory hit 90%", calls[3])
            self.assertEqual(self.backend.sent[-1]["chat_id"], GROUP_ENG)
            self.assertIsNone(self.backend.sent[-1]["root_id"])

            # 5) Other's reaction on owner's main-chat quote reply (is_thread=False, anchor="", root_id=colliding topic)
            #    -> silently archives to main-chat Thread t002 WITHOUT setting root_id/thread_key, never wakes Super!
            before_calls = len(calls)
            self.backend.push_reaction(
                "om_owner_main_q",
                from_id=BOB,
                sender_name="Bob",
                reaction_type="OK",
                chat_id=GROUP_ENG,
                chat_name="Engineering",
                chat_type=2,
                anchor="",
                root_id="om_topic_existing",
                is_thread=False,
                target_is_own=True,
                target_content="Fixed the Redis eviction policy",
            )
            await daemon.poll_once()
            await daemon.router.wait_idle(timeout=3.0)
            self.assertEqual(len(calls), before_calls)

            await daemon.router.shutdown()
            storage.close()

        asyncio.run(scenario())

        board = json.loads(threads_path.read_text(encoding="utf-8"))
        t1 = next(th for th in board["threads"] if th["id"] == "t001")
        t2 = next(th for th in board["threads"] if th["id"] == "t002")
        self.assertEqual(t1["msg_count"], 0)
        self.assertEqual(t2["msg_count"], 1)
        self.assertNotIn("thread_key", t2["meta"])
        self.assertNotIn("root_id", t2["meta"])
        t2_msgs = thread_store.read_thread_messages("t002", data_path=str(threads_path))
        self.assertEqual(len(t2_msgs), 1)
        self.assertEqual(t2_msgs[0]["text"], "[表情回应] OK")
        self.assertEqual(t2_msgs[0]["quote"], "Fixed the Redis eviction policy")

    def test_lark_ctl_history_topic_vs_quote_prefixes_and_send_metadata(self) -> None:
        state_dir = self.root / "ctl_hist_state"
        cid = "chat_hist_modes"
        # 1. Plain main-chat message -> no prefix
        self.backend.push_message("h_plain", cid, ALICE, "Plain main msg", chat_type=2, sender_name="Alice", is_thread=False)
        # 2. Main-chat quote (new Bridge: is_thread=False, parent_id=...) -> [引用:...]
        self.backend.push_message(
            "h_quote",
            cid,
            BOB,
            "Quote in main",
            chat_type=2,
            sender_name="Bob",
            is_thread=False,
            anchor="",
            root_id="om_orig_9999",
            parent_id="om_orig_9999",
            quote_id="om_orig_9999",
        )
        # 3. Real topic (new Bridge: is_thread=True, anchor=...) -> [话题:...]
        self.backend.push_message(
            "h_topic",
            cid,
            CAROL,
            "Real topic msg",
            chat_type=2,
            sender_name="Carol",
            is_thread=True,
            anchor="om_topc_8888",
            root_id="om_topc_8888",
            parent_id="om_topc_8888",
        )
        # 4. Legacy Bridge (no is_thread): positive position + parent_id -> [引用:...]
        self.backend.push_message(
            "h_leg_q",
            cid,
            BOB,
            "Legacy quote msg",
            chat_type=2,
            sender_name="Bob",
            anchor="om_legq_7777",
            root_id="om_legq_7777",
            parent_id="om_legq_7777",
            position=9,
            include_is_thread=False,
        )
        # 5. Legacy Bridge (no is_thread): negative position=-3 -> [话题:...]
        self.backend.push_message(
            "h_leg_sub",
            cid,
            ALICE,
            "Legacy subthread msg",
            chat_type=2,
            sender_name="Alice",
            anchor="om_subt_6666",
            root_id="om_subt_6666",
            parent_id="om_subt_6666",
            position=-3,
            include_is_thread=False,
        )
        # 6. Legacy Bridge (no is_thread): topic-group root (anchor==msg_id, empty root_id/parent_id) -> [话题:...]
        self.backend.push_message(
            "om_root_5555",
            cid,
            CAROL,
            "Legacy topic root msg",
            chat_type=3,
            sender_name="Carol",
            anchor="om_root_5555",
            root_id="",
            parent_id="",
            position=5,
            include_is_thread=False,
        )

        r_hist = self._run_ctl(state_dir, "history", cid, "--limit", "10")
        self.assertEqual(r_hist.returncode, 0, r_hist.stderr)
        lines = [ln.strip() for ln in r_hist.stdout.splitlines() if ln.strip()]
        self.assertEqual(
            lines,
            [
                "Alice: Plain main msg",
                "[引用:om_orig_] Bob: Quote in main",
                "[话题:om_topc_] Carol: Real topic msg",
                "[引用:om_legq_] Bob: Legacy quote msg",
                "[话题:om_subt_] Alice: Legacy subthread msg",
                "[话题:om_root_] Carol: Legacy topic root msg",
            ],
        )

        # Verify send-chat --quote-id vs --root-id records accurate is_thread/scope/quote_id in history
        r_qsend = self._run_ctl(state_dir, "send-chat", cid, "Quoted reply", "--quote-id", "h_plain", "--json")
        self.assertEqual(r_qsend.returncode, 0, r_qsend.stderr)
        r_tsend = self._run_ctl(state_dir, "send-chat", cid, "Topic reply", "--root-id", "om_topc_8888", "--json")
        self.assertEqual(r_tsend.returncode, 0, r_tsend.stderr)
        hist_tail = self.backend.get_history(chat_id=cid, limit=2)
        self.assertIs(hist_tail[0]["is_thread"], False)
        self.assertEqual(hist_tail[0]["scope"], "chat")
        self.assertEqual(hist_tail[0]["quote_id"], "h_plain")
        self.assertIs(hist_tail[1]["is_thread"], True)
        self.assertEqual(hist_tail[1]["scope"], "topic")
        self.assertEqual(hist_tail[1]["quote_id"], "")

    def test_multi_super_default_and_thread_owner_routing(self) -> None:
        ws_cfg = self.ws / "super.json"
        ws_cfg.write_text(
            json.dumps(
                {
                    "super_agent_name": "super",
                    "default_super": "super2",
                    "super": {"kind": "claude", "model": "opus", "effort": ""},
                    "supers": {"super2": {"kind": "codex", "model": "gpt-6.3-astra", "effort": "medium"}},
                }
            ),
            encoding="utf-8",
        )
        cfg = load_config({"super_dir": str(self.ws)}, environ={"SUPER_LARK_NO_DOTENV": "1"})
        self.assertEqual(cfg["agent_name"], "super2")
        self.assertIs(cfg["_agent_name_explicit"], False)

        # Pin t001 explicitly to primary `super`.
        threads_path = self.ws / "state" / "threads.json"
        data = json.loads(threads_path.read_text(encoding="utf-8"))
        for th in data["threads"]:
            if th["id"] == "t001":
                th.setdefault("meta", {})["super"] = "super"
        threads_path.write_text(json.dumps(data, ensure_ascii=False, indent=2), encoding="utf-8")

        from lark_gateway.super_bridge import SuperDeliveryBridge
        st = GatewayStorage(self.root / "multi_super.db")
        try:
            bridge = SuperDeliveryBridge(cfg, st, BridgeClient(self.server.url, "tok"))
            self.assertEqual(bridge.agent_name, "super2")
            self.assertEqual(bridge._resolve_thread_agent("t001"), "super")
            self.assertEqual(bridge._resolve_thread_agent("t002"), "super2")
        finally:
            st.close()


if __name__ == "__main__":
    unittest.main()

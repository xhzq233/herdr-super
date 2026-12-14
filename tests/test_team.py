#!/usr/bin/env python3
"""bin/team 的 Thread 调度测试：全部走假的 herdr，绝不碰真实 pane / super。"""

from __future__ import annotations

import datetime
import importlib.machinery
import importlib.util
import io
import json
import os
import re
import sqlite3
import subprocess
import sys
import tempfile
import time
import unittest
import uuid
from contextlib import redirect_stderr, redirect_stdout
from unittest import mock

REPO_ROOT = os.path.dirname(os.path.dirname(os.path.realpath(__file__)))
BIN_DIR = os.path.join(REPO_ROOT, "bin")


def read(path):
    with open(path, encoding="utf-8") as f:
        return f.read()


def load_team():
    loader = importlib.machinery.SourceFileLoader(f"team_under_test_{time.monotonic_ns()}", os.path.join(BIN_DIR, "team"))
    spec = importlib.util.spec_from_loader(loader.name, loader)
    mod = importlib.util.module_from_spec(spec)
    loader.exec_module(mod)
    return mod


IDLE_EMPTY = ("\n" * 5 + "─" * 40 + "\n>\n" + "─" * 40 +
              "\nGemini Pro | ctx 0% (0/1M) | ~/proj\n")


class FakeHerdr:
    """够 team 用的最小 herdr：agent / pane / tab / workspace。"""

    def __init__(self, team):
        self.team = team
        self.agents = {}   # name -> dict
        self.panes = {}    # pane_id -> dict
        self.calls = []
        self.prompts = []
        self.closed = []
        self.started = []
        self.next_pane = 1
        self.on_prompt = None      # (name, text, fake) -> None
        self.on_start = None       # (name, agent) -> None
        self.on_start_args = None  # (name, kind, pane, agent_args, fake) -> None
        self.pane_procs = {}       # pane_id -> list[dict]
        self.pane_screens = {}     # pane_id -> str
        self.workspaces = [{"workspace_id": "w9", "label": "super"}]

    def add_agent(self, name, status="idle", screen=IDLE_EMPTY, kind="agy", ready=True, pane_id=None):
        pane_id = pane_id or self._new_pane("/tmp")
        a = {"name": name, "agent": kind, "agent_status": status, "pane_id": pane_id,
             "interactive_ready": ready, "state_change_seq": 1, "screen": screen}
        self.agents[name] = a
        return a

    def _new_pane(self, cwd):
        pid = f"w9:p{self.next_pane}"
        self.next_pane += 1
        self.panes[pid] = {"pane_id": pid, "tab_id": "w9:t1", "workspace_id": "w9", "cwd": cwd}
        return pid

    def _public(self, a):
        return {k: v for k, v in a.items() if k != "screen"}

    def __call__(self, *args):
        self.calls.append(args)
        H = self.team.HerdrError
        if args[:2] == ("agent", "list"):
            return {"result": {"agents": [self._public(a) for a in self.agents.values()]}}
        if args[:2] == ("agent", "get"):
            a = self.agents.get(args[2]) or next(
                (a for a in self.agents.values() if a["pane_id"] == args[2]), None)
            if not a:
                raise H("not_found", args[2])
            return {"result": {"agent": self._public(a)}}
        if args[:2] == ("agent", "read"):
            a = self.agents.get(args[2])
            if not a:
                raise H("not_found", args[2])
            return a["screen"]
        if args[:2] == ("agent", "prompt"):
            self.prompts.append((args[2], args[3]))
            if self.on_prompt:
                self.on_prompt(args[2], args[3], self)
            return {"ok": True}
        if args[:2] == ("agent", "send-keys"):
            return {"ok": True}
        if args[:2] == ("agent", "rename"):
            a = self.agents.pop(args[2])
            a["name"] = args[3]
            self.agents[args[3]] = a
            return {"ok": True}
        if args[:2] == ("agent", "start"):
            name = args[2]
            pane = args[args.index("--pane") + 1]
            kind = args[args.index("--kind") + 1]
            agent_args = list(args[args.index("--") + 1:])
            self.started.append((name, kind, agent_args))
            if self.on_start_args:
                self.on_start_args(name, kind, pane, agent_args, self)
            a = self.add_agent(name, pane_id=pane, kind=kind)
            if self.on_start:
                self.on_start(name, a)
            return {"ok": True}
        if args[:2] == ("pane", "list"):
            return {"result": {"panes": list(self.panes.values())}}
        if args[:2] == ("pane", "get"):
            if args[2] not in self.panes:
                raise H("pane_not_found", args[2])
            return {"result": {"pane": self.panes[args[2]]}}
        if args[:2] == ("pane", "process-info"):
            pane_id = args[args.index("--pane") + 1]
            return {"result": {"process_info": {"pane_id": pane_id,
                                                "foreground_processes": self.pane_procs.get(pane_id, [])}}}
        if args[:2] == ("pane", "read"):
            pane_id = args[2]
            if pane_id in self.pane_screens:
                return self.pane_screens[pane_id]
            for a in self.agents.values():
                if a["pane_id"] == pane_id:
                    return a["screen"]
            return ""
        if args[:2] == ("pane", "rename"):
            return {"ok": True}
        if args[:2] == ("pane", "close"):
            self.closed.append(args[2])
            for n, a in list(self.agents.items()):
                if a["pane_id"] == args[2]:
                    del self.agents[n]
            self.panes.pop(args[2], None)
            return {"ok": True}
        if args[:2] == ("workspace", "create"):
            cwd = args[args.index("--cwd") + 1]
            pid = self._new_pane(cwd)
            return {"result": {"tab": {"tab_id": "w9:t1"}, "root_pane": {"pane_id": pid}}}
        if args[:2] == ("tab", "rename"):
            return {"ok": True}
        if args[:2] == ("workspace", "list"):
            return {"result": {"workspaces": self.workspaces}}
        if args[:2] == ("tab", "create"):
            cwd = args[args.index("--cwd") + 1]
            return {"result": {"root_pane": {"pane_id": self._new_pane(cwd)}}}
        raise AssertionError(f"unexpected herdr call {args}")


class FakeAgyWorker:
    """够 team 用的最小 AGY headless mock（绝不拉起真实 agy 进程）。"""

    def __init__(self, team):
        self.team = team
        self.launched = []    # list[dict] spec snapshots
        self.stopped = []     # list[tuple[tid, pid]]
        self.alive_pids = {}  # pid -> tid
        self.next_pid = 41000
        self.on_start = None  # optional (spec, pid, fake) -> dict init_st

    def start(self, spec, wait_init_sec=None):
        self.launched.append(dict(spec))
        self.next_pid += 1
        pid = self.next_pid
        token = f"tok-{pid}"
        self.alive_pids[pid] = spec["tid"]
        if self.on_start:
            init_st = self.on_start(spec, pid, self)
        else:
            cid = str(spec.get("resume_sid") or uuid.uuid4()).lower()
            init_st = {
                "version": 1,
                "tid": spec["tid"],
                "run_id": spec.get("run_id") or "",
                "pid": pid,
                "pid_token": token,
                "status": "running",
                "init_received": True,
                "conversation_id": cid,
                "model": spec.get("model") or "",
                "cwd": spec.get("cwd") or "",
                "last_event_at": time.time(),
            }
        if isinstance(init_st, dict) and init_st:
            self.team.agy_worker._write_json_atomic(
                self.team.agy_worker.worker_state_path(spec["tid"], spec["threads_dir"]),
                init_st,
            )
            if init_st.get("status") in ("done", "error", "cancelled"):
                self.alive_pids.pop(pid, None)
        return pid, token, init_st

    def is_alive(self, meta_or_state):
        if not isinstance(meta_or_state, dict):
            return False
        pid = meta_or_state.get("worker_pid") or meta_or_state.get("pid")
        return bool(pid in self.alive_pids)

    def stop(self, tid, meta, threads_dir, *, grace=5.0):
        st = self.team.agy_worker.read_worker_state(tid, threads_dir) or {}
        pid = (meta or {}).get("worker_pid") or st.get("pid")
        if pid in self.alive_pids:
            del self.alive_pids[pid]
            self.stopped.append((tid, pid))
            return True
        return False

    def mark_finished(self, tid, pid=None):
        for p, t in list(self.alive_pids.items()):
            if t == tid and (pid is None or p == pid):
                del self.alive_pids[p]
        self.team.update_board_thread(
            tid,
            {"run_state": "idle", "worker_pid": None, "worker_pid_token": None},
            touch=False,
        )


class TeamTestBase(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        root = self.tmp.name
        self.super = os.path.join(root, "super")
        self.proj = os.path.join(root, "proj")
        os.makedirs(self.super)
        os.makedirs(self.proj)
        self.threads_file = os.path.join(self.super, "state", "threads.json")
        self._env = {
            k: os.environ.get(k)
            for k in ("SUPER_HOME", "SUPER_THREADS_FILE", "SUPER_PROMPT_LOCK", "SUPER_AGY_BIN")
        }
        os.environ["SUPER_HOME"] = self.super
        os.environ["SUPER_THREADS_FILE"] = self.threads_file
        os.environ["SUPER_AGY_BIN"] = "/nonexistent/fake-agy-guard"
        os.environ.pop("SUPER_PROMPT_LOCK", None)
        t = self.team = load_team()
        t.SUPER = self.super
        t.JOBS = os.path.join(self.super, "jobs")
        t.THREADS_DIR = os.path.join(self.super, "threads")
        t.REGISTRY = os.path.join(self.super, "team.jsonl")
        t.WATCH_STATE = os.path.join(self.super, "jobs", "watch-last.txt")
        t.SYNC_LOCK_PATH = os.path.join(self.super, "jobs", "trajectory-sync-state.json.lock")
        t.AGY_HOME = os.path.join(root, "agy_home")
        t.CLAUDE_HOME = os.path.join(root, "claude_home")
        t.RUN_POLL = 0.01
        t.RUN_VERIFY_WAIT = 0.15
        t.RUN_READY_WAIT = 0.5
        t.SESSION_CAPTURE_WAIT = 0.05
        t.SESSION_CAPTURE_POLL = 0.01
        t.SUPER_SAFE_WAIT_SEC = 0.3
        t.SUPER_SAFE_POLL_SEC = 0.01
        t.SUPER_SAFE_SETTLE_SEC = 0
        t.WATCH_RECHECK_SEC = 0
        self.fake = FakeHerdr(t)
        t.herdr = self.fake
        self.fake_agy = FakeAgyWorker(t)
        t.start_agy_worker = self.fake_agy.start
        p_alive = mock.patch.object(t.agy_worker, "is_worker_alive", side_effect=self.fake_agy.is_alive)
        p_stop = mock.patch.object(t.agy_worker, "stop_worker", side_effect=self.fake_agy.stop)
        p_alive.start()
        p_stop.start()
        self.addCleanup(p_stop.stop)
        self.addCleanup(p_alive.stop)
        self.fake.add_agent("super", status="idle", screen="ok\n" + "─" * 40 + "\n>\n" + "─" * 40 + "\n")
        self.planted = set()

    def tearDown(self):
        try:
            tdir = self.team.THREADS_DIR
            found = {f for f in os.listdir(tdir) if re.match(r"^(?:t|th-)\d+\.md$", f)} if os.path.isdir(tdir) else set()
            self.assertEqual(found - self.planted, set(), "team 不该再生成 threads/tNNN.md 或 th-NNN.md")
        finally:
            for k, v in self._env.items():
                if v is None:
                    os.environ.pop(k, None)
                else:
                    os.environ[k] = v
            self.tmp.cleanup()

    def seed(self, threads):
        os.makedirs(os.path.dirname(self.threads_file), exist_ok=True)
        ts = self.team.thread_store
        clean_threads = []
        for raw in threads:
            th = dict(raw)
            msgs = th.pop("messages", None)
            tid = str(th["id"])
            if isinstance(msgs, list):
                mp = ts.messages_file_path(tid, data_path=self.threads_file, threads_dir=self.team.THREADS_DIR)
                doc = ts.default_messages_doc(tid)
                doc["messages"] = list(msgs)
                ts.write_messages_atomic_unlocked(mp, doc)
                ts.refresh_thread_index_stats(th, doc["messages"])
            else:
                existing = ts.read_thread_messages(
                    tid, data_path=self.threads_file, threads_dir=self.team.THREADS_DIR, scope="all"
                )
                ts.refresh_thread_index_stats(th, existing)
            clean_threads.append(th)
        ts.write_store_atomic_unlocked(
            self.threads_file,
            {"version": ts.STORE_VERSION, "next_id": len(clean_threads) + 1, "threads": clean_threads},
        )

    def store(self):
        with open(self.threads_file, encoding="utf-8") as f:
            return {t["id"]: t for t in json.load(f)["threads"]}

    def messages(self, tid="t001", scope="all"):
        return self.team.thread_store.read_thread_messages(
            tid, data_path=self.threads_file, threads_dir=self.team.THREADS_DIR, scope=scope
        )

    def set_fields(self, tid, **kw):
        with open(self.threads_file, encoding="utf-8") as f:
            data = json.load(f)
        for t in data["threads"]:
            if t["id"] == tid:
                t.update(kw)
        with open(self.threads_file, "w", encoding="utf-8") as f:
            json.dump(data, f, ensure_ascii=False)

    def quiet(self, fn, *a, **kw):
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            fn(*a, **kw)
        return out.getvalue(), err.getvalue()

    def thread(self, tid="t001", **kw):
        base = {"id": tid, "title": "修个 bug", "working": False, "done": False, "source": "Slack", "summary": "",
                "draft": "", "reports": [], "created_at": "", "updated_at": "",
                "messages": [{"id": "m-001", "role": "incoming", "sender": "Alice", "text": "线上报错了"}],
                "meta": {"conversation_id": "conv_keep", "thread_key": "tk_keep"}}
        base.update(kw)
        return base

    def header(self, tid="t001", title="修个 bug", machine="local", cwd=None):
        lines = [f"{tid}:"]
        if machine and machine != "local":
            lines.append(f"远端：{machine}:{cwd or self.proj}（经 ssh {machine} 操作）")
        return "\n".join(lines)


class TestThreadIds(TeamTestBase):
    def test_is_tid_and_norm_tid(self):
        t = self.team
        for raw, want in (
            ("t076", "t076"),
            ("t76", "t076"),
            ("t1", "t001"),
            ("t1000", "t1000"),
            ("T076", "t076"),
            ("th-076", "t076"),
            ("th76", "t076"),
            ("TH-1", "t001"),
        ):
            with self.subTest(valid=raw):
                self.assertTrue(t.is_tid(raw), raw)
                self.assertEqual(t.norm_tid(raw), want)
        for bad in ("t-001", "super", "w-001", "", None, "t", "th-", "t001a", "th--001"):
            with self.subTest(invalid=bad):
                self.assertFalse(t.is_tid(bad), repr(bad))
                with self.assertRaises(SystemExit):
                    t.norm_tid(bad)


class TestLevels(TeamTestBase):
    def test_malformed_levels_preserve_help_and_status_without_dispatch(self):
        self.seed([self.thread(meta={"cwd": self.proj, "kind": "claude"})])
        for value in ("deep", ["fast"], 42, None):
            with self.subTest(levels=value):
                with open(os.path.join(self.super, "super.json"), "w") as f:
                    json.dump({"levels": value}, f)
                # Import the CLI again to exercise the startup path.
                self.team = load_team()
                self.team.herdr = self.fake
                for args, expected in [(("--help",), "team run"), (("run", "--help"), "--level"),
                                       (("ls",), "super")]:
                    code, out, err = TestThreadAutoResume._run_main(self, *args)
                    self.assertEqual(code, 0, err)
                    self.assertIn(expected, out)
                    self.assertIn("super.json 的 levels 必须是 JSON 对象", err)
                with self.assertRaisesRegex(SystemExit, "levels"):
                    self.team.thread_run("t001", prompt="blocked")
                self.assertFalse(self.fake.prompts)
                self.assertFalse(self.fake.started)
                self.assertEqual(len(self.messages()), 1)

    def test_two_levels_and_overrides(self):
        r = self.team.resolve_level
        self.assertEqual(r("agy"), ("deep", "gemini-2.5-pro", None))
        self.assertEqual(r("claude"), ("deep", "opus", "max"))
        self.assertEqual(r("agy", "fast"), ("fast", "gemini-2.5-flash", None))
        self.assertEqual(r("claude", "fast"), ("fast", "sonnet", "high"))
        self.assertEqual(r("claude", "deep", model="opus[1m]", effort="xhigh"), ("deep", "opus[1m]", "xhigh"))
        self.assertEqual(r("claude", "deep", model="sonnet", effort=""), ("deep", "sonnet", None))
        with redirect_stderr(io.StringIO()) as err:
            self.assertEqual(r("agy", "std"), ("deep", "gemini-2.5-pro", None))
        self.assertIn("deep", err.getvalue())
        with self.assertRaises(SystemExit):
            r("agy", "turbo")
        self.assertEqual(self.team.JOB_DEFAULT_MODEL, "gemini-2.5-flash")

    def test_start_passes_model_effort_and_dynamic_hooks_without_worker_agents(self):
        self.quiet(self.team.start, "worker-claude", "t001", "w9:p1", "lbl", "opus", "max")
        name, kind, args = self.fake.started[-1]
        self.assertEqual(kind, "claude")
        self.assertEqual(args[:2], ["--model", "opus"])
        self.assertEqual(args[args.index("--effort") + 1], "max")
        self.assertIn("--disallowedTools", args)
        disallowed_idx = args.index("--disallowedTools")
        self.assertEqual(args[disallowed_idx + 1], "AskUserQuestion,EnterPlanMode")
        self.assertTrue(args[disallowed_idx + 2].startswith("-"),
                        "variadic --disallowedTools must be followed by a flag so it cannot swallow positional args")
        self.assertNotIn("--append-system-prompt-file", args)
        self.assertNotIn("--add-dir", args)
        self.assertIn("--settings", args)
        hooks_path = args[args.index("--settings") + 1]
        self.assertTrue(hooks_path.endswith(os.path.join("jobs", "claude-hooks.json")))
        self.assertTrue(os.path.isfile(hooks_path))
        self.quiet(self.team.start, "worker", "t002", "w9:p2", "lbl", "gemini-2.5-flash", None)
        _, kind, args = self.fake.started[-1]
        self.assertEqual((kind, args[1]), ("agy", "gemini-2.5-flash"))
        self.assertNotIn("--effort", args)
        self.assertNotIn("--settings", args)
        self.assertNotIn("--disallowedTools", args)
        self.assertNotIn("--add-dir", args)
        self.assertFalse(os.path.exists(os.path.join(self.super, "jobs", "rendered", "roles", "worker")))


class TestThreadRun(TeamTestBase):
    def test_wrong_or_unidentified_pane_never_receives_thread_text(self):
        self.seed([self.thread(meta={"kind": "claude", "level": "deep", "cwd": self.proj})])
        original = self.store()
        messages = self.messages()
        for actual in ("agy", "codex", ""):
            with self.subTest(actual=actual):
                self.fake.add_agent("t001", kind=actual)
                with self.assertRaisesRegex(SystemExit, "未投递.*--replace"):
                    self.team.thread_run("t001", kind="claude", prompt="private")
                with self.assertRaisesRegex(SystemExit, "未投递"):
                    self.team.thread_say("t001", "private")
                with self.assertRaisesRegex(SystemExit, "未投递"):
                    self.team.ask("t001", "private", no_read=True)
                self.assertEqual(self.store(), original)
                self.assertEqual(self.messages(), messages)
                self.assertFalse(self.fake.prompts or self.fake.closed or self.fake.started)

        # A stale agent list must not override the actual agent at delivery.
        self.fake.add_agent("t001", kind="codex")
        with mock.patch.object(self.team, "live_agents", return_value={"t001": {"agent": "claude"}}):
            with self.assertRaisesRegex(SystemExit, "未投递"):
                self.team.thread_run("t001", kind="claude", prompt="private")
        self.assertFalse(self.fake.prompts)
        self.fake.on_prompt = lambda n, t, f: f.agents[n].update(agent_status="working")
        self.quiet(self.team.thread_run, "t001", kind="claude", replace=True, prompt="new pane")
        self.assertEqual(self.fake.started[-1][1], "claude")
        self.assertEqual(len(self.fake.prompts), 1)
        self.assertEqual(self.messages()[-1]["meta"]["kind"], "claude")

    def test_run_agy_headless_starts_without_pty_records_super_to_thread_and_writes_meta(self):
        os.makedirs(self.team.AGY_HOME, exist_ok=True)
        settings_path = os.path.join(self.team.AGY_HOME, "settings.json")
        with open(settings_path, "w", encoding="utf-8") as f:
            json.dump({"model": "keep-me", "trustedWorkspaces": ["/existing/dir"]}, f)

        self.seed([self.thread()])
        out, err = self.quiet(self.team.thread_run, "t001", cwd=self.proj, prompt="按日志定位根因\n验收：复现并修复")
        self.assertEqual(err, "")
        # AGY headless NEVER opens a herdr PTY pane and NEVER touches AGY settings.json
        self.assertEqual(self.fake.started, [])
        with open(settings_path, encoding="utf-8") as f:
            self.assertEqual(json.load(f), {"model": "keep-me", "trustedWorkspaces": ["/existing/dir"]})

        self.assertEqual(len(self.fake_agy.launched), 1)
        spec = self.fake_agy.launched[0]
        self.assertEqual(spec["tid"], "t001")
        self.assertEqual(spec["action"], "run")
        self.assertEqual(spec["cwd"], self.proj)
        self.assertEqual(spec["pane_cwd"], self.proj)
        self.assertEqual(spec["model"], "gemini-2.5-pro")
        self.assertEqual(spec["effort"], "")
        self.assertEqual(spec["resume_sid"], "")
        self.assertFalse(spec["allow_resume_fallback"])
        self.assertNotIn("role_dir", spec)
        self.assertNotIn("super_home", spec)
        self.assertFalse(os.path.exists(os.path.join(self.super, "jobs", "rendered", "roles", "worker")))
        self.assertEqual(spec["prompt"], "t001: 按日志定位根因\n验收：复现并修复")
        self.assertEqual(spec["fallback_prompt"], "t001: 按日志定位根因\n验收：复现并修复")
        for forbidden in ("t001.md", "th-001.md", "【Super】", "项目：", "## 看板上下文", "## 任务", "run_workflow"):
            self.assertNotIn(forbidden, spec["prompt"])

        th = self.store()["t001"]
        self.assertNotIn("messages", th)  # clean v2 split: no embedded messages in threads.json
        self.assertIs(th["working"], True)
        self.assertEqual(th["msg_count"], 1)
        self.assertEqual(th["total_msg_count"], 2)
        meta = th["meta"]
        self.assertEqual(meta["conversation_id"], "conv_keep")
        self.assertEqual((meta["kind"], meta["level"], meta["model"], meta.get("effort")),
                         ("agy", "deep", "gemini-2.5-pro", None))
        self.assertEqual(meta["runner"], "agy-headless")
        self.assertEqual(meta["run_id"], spec["run_id"])
        self.assertNotIn("pane", meta)
        self.assertNotIn("pane_id", meta)
        self.assertEqual(meta["worker_pid"], 41001)
        self.assertEqual(meta["worker_pid_token"], "tok-41001")
        self.assertTrue(self.team.UUID_RE.match(meta["session_id"]))
        self.assertEqual((meta["session_kind"], meta["session_cwd"]), ("agy", self.proj))
        self.assertEqual(meta["cwd"], self.proj)
        self.assertEqual(meta["machine"], "local")
        self.assertEqual(meta["report_dir"], os.path.join(self.super, "threads", "t001.d"))
        self.assertEqual(meta["run_state"], "working")
        self.assertIsNotNone(self.team._parse_time(meta["run_started"]))
        self.assertNotIn("task_file", meta)

        # Verify super_to_thread recorded in threads/t001.d/messages.json
        all_msgs = self.messages("t001", scope="all")
        vis_msgs = self.messages("t001", scope="visible")
        self.assertEqual([m["role"] for m in vis_msgs], ["incoming"])
        self.assertEqual(vis_msgs[0]["text"], "线上报错了")
        self.assertEqual([m["role"] for m in all_msgs], ["incoming", "super_to_thread"])
        s2t = all_msgs[1]
        self.assertEqual(s2t["text"], "按日志定位根因\n验收：复现并修复")
        self.assertEqual(s2t["meta"], {
            "action": "run",
            "kind": "agy",
            "level": "deep",
            "model": "gemini-2.5-pro",
            "effort": "",
            "cwd": self.proj,
            "machine": "local",
            "session_id": "",
            "resume": False,
        })

        self.assertFalse(os.path.exists(os.path.join(self.super, "threads", "t001.md")))
        self.assertTrue(os.path.isdir(os.path.join(self.super, "threads", "t001.d")))
        self.assertIn(f"t001 已启动（agy/deep · gemini-2.5-pro · sid {meta['session_id'][:8]} · pid=41001）", out)

    def test_run_agy_headless_busy_blocks_and_replaces_on_change_replace_fresh(self):
        self.seed([self.thread()])
        self.quiet(self.team.thread_run, "t001", cwd=self.proj, prompt="首轮任务")
        sid1 = self.store()["t001"]["meta"]["session_id"]

        # Running AGY headless with no change / --replace / --fresh exits cleanly without duplicating messages
        with self.assertRaises(SystemExit) as cm:
            self.quiet(self.team.thread_run, "t001", prompt="重复派单")
        self.assertIn("t001 正在后台执行中（pid=41001）", str(cm.exception.code))
        self.assertEqual(len(self.fake_agy.launched), 1)
        self.assertEqual(len(self.messages("t001")), 2)

        # Level change stops old process and resumes same session with new model & fast prompt (no workflow hint)
        out_lvl, _ = self.quiet(self.team.thread_run, "t001", level="fast", prompt="切 fast 档")
        self.assertIn("已替换旧进程（level/model 变了）", out_lvl)
        self.assertIn(f"t001 已续接（agy/fast · gemini-2.5-flash · resume {sid1[:8]} · pid=41002）", out_lvl)
        self.assertEqual(self.fake_agy.stopped[-1], ("t001", 41001))
        spec2 = self.fake_agy.launched[-1]
        self.assertEqual(spec2["resume_sid"], sid1)
        self.assertTrue(spec2["allow_resume_fallback"])
        self.assertEqual(spec2["model"], "gemini-2.5-flash")
        self.assertEqual(spec2["prompt"], "t001: 切 fast 档")
        self.assertNotIn("workflow", spec2["prompt"])
        s2t2 = self.messages("t001")[-1]
        self.assertEqual((s2t2["role"], s2t2["meta"]["resume"], s2t2["meta"]["session_id"]), ("super_to_thread", True, sid1))

        # --replace stops old process and resumes
        out_rep, _ = self.quiet(self.team.thread_run, "t001", replace=True, prompt="强制替换")
        self.assertIn("已替换旧进程（--replace）", out_rep)
        self.assertIn("已续接", out_rep)
        self.assertEqual(self.fake_agy.stopped[-1], ("t001", 41002))

        # --fresh stops old process and starts a fresh session (no --resume)
        out_fr, _ = self.quiet(self.team.thread_run, "t001", fresh=True, prompt="重头来")
        self.assertIn("已替换旧进程（--fresh）", out_fr)
        self.assertIn("已启动", out_fr)
        self.assertEqual(self.fake_agy.stopped[-1], ("t001", 41003))
        spec4 = self.fake_agy.launched[-1]
        self.assertEqual(spec4["resume_sid"], "")
        self.assertFalse(spec4["allow_resume_fallback"])
        self.assertNotEqual(self.store()["t001"]["meta"]["session_id"], sid1)

    def test_run_claude_delivers_first_message_waits_ready_retries_missed_prompt_and_writes_meta(self):
        self.seed([self.thread()])
        boot = {"n": 0}

        def on_start(name, a):
            a["interactive_ready"] = False
            a["screen"] = "Loading workspace...\n"

        def on_prompt(name, text, fake):
            a = fake.agents[name]
            boot["n"] += 1
            if boot["n"] == 1:
                return
            a["agent_status"] = "working"

        self.fake.on_start = on_start
        self.fake.on_prompt = on_prompt
        orig_get = self.fake.__call__

        ready_after = {"left": 3}

        def herdr(*args):
            if args[:2] == ("agent", "get") and args[2] == "t001" and ready_after["left"] >= 0:
                ready_after["left"] -= 1
                if ready_after["left"] < 0:
                    a = self.fake.agents["t001"]
                    a["interactive_ready"] = True
                    a["screen"] = IDLE_EMPTY
            return orig_get(*args)

        self.team.herdr = herdr
        out, err = self.quiet(self.team.thread_run, "t001", cwd=self.proj, kind="claude",
                              prompt="按日志定位根因\n验收：复现并修复")
        th_prompts = [p for p in self.fake.prompts if p[0] == "t001"]
        self.assertEqual(len(th_prompts), 2, err)
        self.assertIn("重发", err)
        self.assertEqual(th_prompts[0][1], th_prompts[1][1])
        self.assertEqual(th_prompts[0][1], "t001: 按日志定位根因\n验收：复现并修复")
        for forbidden in ("t001.md", "th-001.md", "【Super】", "项目：", "## 看板上下文", "## 任务"):
            self.assertNotIn(forbidden, th_prompts[0][1])
        first_prompt_idx = next(i for i, c in enumerate(self.fake.calls) if c[:2] == ("agent", "prompt"))
        ready_idx = max(i for i, c in enumerate(self.fake.calls[:first_prompt_idx]) if c[:2] == ("agent", "get"))
        self.assertTrue(ready_idx < first_prompt_idx)
        self.assertLess(ready_after["left"], 0)

        th = self.store()["t001"]
        self.assertNotIn("messages", th)
        self.assertIs(th["working"], True)
        meta = th["meta"]
        self.assertEqual(meta["conversation_id"], "conv_keep")
        self.assertEqual((meta["kind"], meta["level"], meta["model"], meta.get("effort")),
                         ("claude", "deep", "opus", "max"))
        self.assertEqual(meta["runner"], "claude-pty")
        self.assertNotIn("worker_pid", meta)
        self.assertNotIn("worker_pid_token", meta)
        self.assertNotIn("run_id", meta)
        self.assertEqual(meta["cwd"], self.proj)
        self.assertEqual(meta["machine"], "local")
        self.assertEqual(meta["pane"], "t001")
        self.assertTrue(meta["pane_id"].startswith("w9:p"))
        self.assertEqual(meta["report_dir"], os.path.join(self.super, "threads", "t001.d"))
        self.assertEqual(meta["run_state"], "working")
        self.assertIsNotNone(self.team._parse_time(meta["run_started"]))
        self.assertNotIn("task_file", meta)

        msgs = self.messages("t001")
        self.assertEqual([m["role"] for m in msgs], ["incoming", "super_to_thread"])
        self.assertEqual(msgs[0]["text"], "线上报错了")
        self.assertEqual(msgs[1]["text"], "按日志定位根因\n验收：复现并修复")
        self.assertTrue(meta.get("turn_id"))
        self.assertEqual(msgs[1]["meta"], {
            "action": "run",
            "kind": "claude",
            "level": "deep",
            "model": "opus",
            "effort": "max",
            "cwd": self.proj,
            "machine": "local",
            "session_id": meta["session_id"],
            "resume": False,
            "turn_id": meta["turn_id"],
        })

        self.assertFalse(os.path.exists(os.path.join(self.super, "threads", "t001.md")))
        self.assertTrue(os.path.isdir(os.path.join(self.super, "threads", "t001.d")))
        reg = [json.loads(l) for l in read(self.team.REGISTRY).splitlines()]
        self.assertEqual(reg[-1]["name"], "t001")
        self.assertIn("已启动", out)

    def test_run_claude_deep_uses_opus_max_and_input_box_gets_enter(self):
        self.seed([self.thread()])
        sent_enter = []

        def on_prompt(name, text, fake):
            fake.agents[name]["screen"] = "\n" + "─" * 40 + "\n> " + text[:30] + "\n" + "─" * 40 + "\n"

        orig = self.fake.__call__

        def herdr(*args):
            if args[:2] == ("agent", "send-keys") and args[-1] == "enter":
                sent_enter.append(args)
                self.fake.agents[args[2]]["agent_status"] = "working"
            return orig(*args)

        self.fake.on_prompt = on_prompt
        self.team.herdr = herdr
        self.quiet(self.team.thread_run, "t001", cwd=self.proj, kind="claude")
        _, kind, args = self.fake.started[-1]
        self.assertEqual(kind, "claude")
        self.assertEqual(args[args.index("--model") + 1], "opus")
        self.assertEqual(args[args.index("--effort") + 1], "max")
        th_prompts = [p for p in self.fake.prompts if p[0] == "t001"]
        self.assertEqual(len(th_prompts), 1)
        self.assertTrue(sent_enter)
        self.assertEqual(self.store()["t001"]["meta"]["effort"], "max")
        self.assertEqual(th_prompts[0][1], self.header())
        self.assertEqual(self.messages("t001")[-1]["role"], "super_to_thread")

    def test_input_box_is_only_the_box_at_the_bottom(self):
        sep = "─" * 40
        box = self.team._input_box
        self.assertEqual(box(f"回显\n{sep}\n> 卡住的话\n  第二行\n{sep}\nGemini Pro | ctx 3%\n\n"), "> 卡住的话\n  第二行")
        self.assertEqual(box(f"> 已经发出去的话\n{sep}\n>\n{sep}\n"), ">")
        self.assertEqual(box(f"{sep}\n> 正文里的分隔线\n{sep}\n" + "正文\n" * 9), "")
        self.assertEqual(box(f"{sep}\n只有一条分隔线\n"), "")
        self.assertEqual(box(""), "")

    def test_echo_above_an_empty_box_counts_as_delivered_without_an_enter(self):
        self.fake.add_agent("t009", screen=IDLE_EMPTY.replace("ctx 0%", "ctx 3%"))

        def on_prompt(name, text, fake):
            fake.agents[name]["screen"] = (f"> {text[:30]}\n" + "─" * 40 + "\n>\n" + "─" * 40 +
                                           "\nGemini Pro | ctx 3% | ~/proj\n")

        self.fake.on_prompt = on_prompt
        self.assertTrue(self.team.deliver_prompt("t009", "继续推进 t009。"))
        self.assertEqual([c for c in self.fake.calls if c[:2] == ("agent", "send-keys")], [])
        self.assertEqual(len(self.fake.prompts), 1)

    def test_run_claude_reuses_live_pane_and_replaces_on_level_change(self):
        self.seed([self.thread(meta={"kind": "claude", "level": "deep", "cwd": self.proj, "machine": "local",
                                     "task_file": "/old/threads/th-001.md"})])
        self.fake.on_prompt = lambda n, t, f: f.agents[n].update(agent_status="working")
        self.quiet(self.team.thread_run, "t001", cwd=self.proj, kind="claude")
        self.assertEqual(len(self.fake.started), 1)
        self.assertNotIn("task_file", self.store()["t001"]["meta"])
        self.team.update_board_thread("t001", {"task_file": "/old/threads/th-001.md"})
        self.fake.agents["t001"]["agent_status"] = "idle"
        out, _ = self.quiet(self.team.thread_run, "t001", prompt="  再补一个单测\n")
        self.assertEqual(len(self.fake.started), 1)
        self.assertEqual(self.fake.prompts[-1], ("t001", "t001:   再补一个单测\n"))
        self.assertIn("已在跑", out)
        self.assertNotIn("task_file", self.store()["t001"]["meta"])
        self.assertEqual(self.messages("t001")[-1]["text"], "  再补一个单测\n")
        self.fake.agents["t001"]["agent_status"] = "idle"
        self.quiet(self.team.thread_run, "t001")
        self.assertEqual(self.fake.prompts[-1], ("t001", "t001:"))
        self.assertEqual(self.store()["t001"]["meta"]["run_state"], "working")
        out, _ = self.quiet(self.team.thread_run, "t001", level="fast")
        self.assertEqual(len(self.fake.started), 2)
        self.assertEqual(len(self.fake.closed), 1)
        self.assertIn("替换", out)
        self.assertEqual(self.fake.started[-1][2][1], "sonnet")
        self.assertEqual(self.store()["t001"]["meta"]["level"], "fast")
        first = self.fake.prompts[-1]
        self.assertEqual(first, ("t001", self.header()))
        self.assertNotIn("workflow", first[1])
        self.fake.agents["t001"]["agent_status"] = "idle"
        self.quiet(self.team.thread_run, "t001", replace=True)
        self.assertEqual(len(self.fake.started), 3)

    def test_run_requires_board_thread_and_cwd(self):
        self.seed([self.thread(meta={})])
        with self.assertRaises(SystemExit):
            self.quiet(self.team.thread_run, "t404", cwd=self.proj)
        with self.assertRaises(SystemExit):
            self.quiet(self.team.thread_run, "t001")
        with self.assertRaises(SystemExit):
            self.quiet(self.team.thread_run, "t001", cwd=os.path.join(self.proj, "nope"))
        self.assertEqual(self.fake.started, [])

    def test_run_prompt_per_kind_preserves_text_and_remote_instructions(self):
        task = "  修掉它\n\n第二行\n"
        for kind in ("agy", "claude", "codex"):
            with self.subTest(kind=kind):
                cfg = {"cwd": self.proj, "machine": "local", "kind": kind}
                self.assertEqual(self.team._thread_run_prompt("t001", cfg, task), f"t001: {task}")
                cfg.update(machine="buildbox", cwd="/Users/alice/dev/x")
                remote = "远端：buildbox:/Users/alice/dev/x（经 ssh buildbox 操作）"
                self.assertEqual(self.team._thread_run_prompt("t001", cfg, task), f"t001: {task}\n\n{remote}")
                self.assertEqual(self.team._thread_run_prompt("t001", cfg, ""), f"t001:\n\n{remote}")
        self.assertEqual(self.team._thread_followup("t001", task), task)
        self.assertEqual(self.team._thread_followup("t001", ""), "继续推进 t001。")

    def test_session_match_trusts_header_over_mentions(self):
        t = self.team
        mine = self.header("t001") + "\n\n和 Thread t099 / th-099 有关，产出在 threads/t099.d/"
        other = self.header("t099") + "\n\n参考 Thread t001 的做法（team report t001 那条）"
        self.assertTrue(t._text_matches_thread(mine, "t001"))
        self.assertFalse(t._text_belongs_to_other_thread(mine, "t001"))
        self.assertFalse(t._text_matches_thread(other, "t001"))
        self.assertTrue(t._text_belongs_to_other_thread(other, "t001"))
        wrapped = json.dumps({"content": "<USER_REQUEST>\n" + mine}, ensure_ascii=False)
        self.assertTrue(t._text_matches_thread(wrapped, "t001"))
        self.assertFalse(t._text_belongs_to_other_thread(wrapped, "t001"))
        self.assertTrue(t._text_matches_thread(f"产出目录：{self.super}/threads/t001.d/", "t001"))
        legacy = f"<USER_REQUEST>\n【Super】你负责 Thread th-001：x。先读 {self.super}/threads/th-001.md，开工。"
        self.assertTrue(t._text_matches_thread(legacy, "t001"))
        self.assertFalse(t._text_matches_thread(legacy, "t002"))
        self.assertTrue(t._text_belongs_to_other_thread(legacy, "t002"))
        self.assertTrue(t._text_matches_thread("请用 team report t001 汇报", "t001"))
        self.assertTrue(t._text_belongs_to_other_thread("看 Thread t002", "t001"))
        self.assertTrue(t._text_belongs_to_other_thread("看 Thread th-002", "t001"))
        self.assertTrue(t._text_matches_thread("自由文本 首行足够长的任务描述", "t001", "自由文本 首行足够长的任务描述"))

    def test_wait_interactive_confirms_trust_prompt(self):
        a = self.fake.add_agent("t009", screen="Do you trust the files in this folder?\n❯ 1. No, exit\n  2. Yes, proceed\n")
        keys = []
        orig = self.fake.__call__

        def herdr(*args):
            if args[:2] == ("agent", "send-keys"):
                keys.append(args[3:])
                a["screen"] = IDLE_EMPTY
            return orig(*args)

        self.team.herdr = herdr
        self.assertTrue(self.team.wait_interactive("t009", seconds=0.3))
        self.assertEqual(keys, [("down", "enter")])
        a["interactive_ready"] = False
        self.assertFalse(self.team.wait_interactive("t009", seconds=0.05))

    def test_agy_trust_prompt_keys_to_yes_and_settle_startup(self):
        screen_project = (
            "╭─────────────────────────────────────────────╮\n"
            "│ Do you trust the contents of this project?  │\n"
            "│ > Yes, I trust this folder                  │\n"
            "│   No, exit                                  │\n"
            "╰─────────────────────────────────────────────╯\n"
        )
        self.assertEqual(self.team.keys_to_yes(screen_project), ["enter"])
        a = self.fake.add_agent("t080", status="blocked", screen=screen_project, kind="agy")
        keys = []
        orig = self.fake.__call__

        def herdr(*args):
            if args[:2] == ("agent", "send-keys"):
                keys.append(args[3:])
                a["agent_status"] = "idle"
                a["screen"] = IDLE_EMPTY
            return orig(*args)

        self.team.herdr = herdr
        self.assertTrue(self.team.wait_interactive("t080", seconds=0.3))
        self.assertEqual(keys, [("enter",)])

        b = self.fake.add_agent("t081", status="idle", screen=screen_project, kind="agy")
        settle_keys = []

        def herdr2(*args):
            if args[:2] == ("agent", "send-keys"):
                settle_keys.append(args[3:])
                b["screen"] = IDLE_EMPTY
            return orig(*args)

        self.team.herdr = herdr2
        self.team.settle_startup("t081")
        self.assertEqual(settle_keys, [("enter",)])


class TestThreadSayReportClose(TeamTestBase):
    def setUp(self):
        super().setUp()
        self.seed([self.thread(meta={"conversation_id": "conv_keep", "kind": "claude", "level": "deep", "cwd": self.proj})])
        self.fake.on_prompt = lambda n, t, f: f.agents[n].update(agent_status="working") if n != "super" else None
        self.quiet(self.team.thread_run, "t001", cwd=self.proj, kind="claude")
        self.fake.prompts.clear()

    def test_claude_send_now_only_for_new_queue_on_same_busy_pane(self):
        def screen(content):
            return "─" * 40 + "\n❯ " + content + "\n" + "─" * 40
        queue = "Press up to edit queued messages"
        agent = self.fake.agents["t001"]
        turn = self.store()["t001"]["meta"]["turn_id"]
        for before, after, changed, text, immediate in (
            ("", queue, False, "纠偏", True),
            (queue, queue, False, "已有队列", False),
            ("draft", queue, False, "已有草稿", False),
            ("", queue, True, "窗口变化", False),
            ("", queue, False, "/status", False),
            ("", "", False, "没有队列提示", False),
        ):
            with self.subTest(text=text):
                agent.update(screen=screen(before), agent_status="working", state_change_seq=1)
                self.fake.on_prompt = lambda n, t, f: agent.update(
                    screen=screen(after), state_change_seq=2 if changed else 1)
                self.fake.calls.clear()
                self.fake.prompts.clear()
                out, _ = self.quiet(self.team.thread_say, "t001", text)
                self.assertEqual(self.fake.prompts, [("t001", text)])
                keys = [c for c in self.fake.calls if c[:2] == ("agent", "send-keys")]
                expected = [("agent", "send-keys", "t001", "ctrl+x", "ctrl+s")] if immediate else []
                self.assertEqual(keys, expected)
                self.assertIn("Send Now" if immediate else "队列", out)
                self.assertEqual(self.store()["t001"]["meta"]["turn_id"], turn)

    def test_agy_headless_say_resumes_pure_followup_and_rejects_while_running(self):
        self.seed([
            self.thread("t001"),
            self.thread("t002", meta={"kind": "agy"}),
        ])
        with self.assertRaises(SystemExit) as cm:
            self.quiet(self.team.thread_say, "t002", "没绑目录")
        self.assertIn("还没绑项目目录", str(cm.exception.code))

        self.quiet(self.team.thread_run, "t001", cwd=self.proj, kind="agy", prompt="首轮查证")
        sid = self.store()["t001"]["meta"]["session_id"]
        with self.assertRaises(SystemExit) as cm_busy:
            self.quiet(self.team.thread_say, "t001", "还在跑不能插话")
        self.assertIn("正在执行中（pid=41001）", str(cm_busy.exception.code))

        # Mark first turn finished -> thread_say launches new headless AGY turn with pure followup & --resume
        self.fake_agy.mark_finished("t001")
        self.set_fields("t001", updated_at="2026-01-01T00:00:00+00:00", done=True, working=False)
        before_vis = self.messages("t001", scope="visible")
        out, _ = self.quiet(self.team.thread_say, "t001", "补充：先别动线上\n第二行原样保留")
        self.assertIn("已投递给 t001（agy-headless · pid=41002）", out)
        spec = self.fake_agy.launched[-1]
        self.assertEqual(spec["action"], "say")
        self.assertEqual(spec["resume_sid"], sid)
        self.assertTrue(spec["allow_resume_fallback"])
        self.assertEqual(spec["prompt"], "补充：先别动线上\n第二行原样保留")
        self.assertNotIn("产出目录：", spec["prompt"])
        self.assertNotIn("workflow", spec["prompt"])

        after = self.store()["t001"]
        self.assertEqual(after["meta"]["run_state"], "working")
        self.assertIs(after["working"], True)
        self.assertIs(after["done"], False)
        self.assertGreater(after["updated_at"], "2026-01-01T00:00:00+00:00")
        self.assertEqual(self.messages("t001", scope="visible"), before_vis)
        last_msg = self.messages("t001")[-1]
        self.assertEqual(last_msg["role"], "super_to_thread")
        self.assertEqual(last_msg["text"], "补充：先别动线上\n第二行原样保留")
        self.assertEqual(last_msg["meta"], {
            "action": "say",
            "kind": "agy",
            "level": "deep",
            "model": "gemini-2.5-pro",
            "effort": "",
            "cwd": self.proj,
            "machine": "local",
            "session_id": sid,
            "resume": True,
        })

        # Second say when already active (done=False) does not bump updated_at
        self.fake_agy.mark_finished("t001")
        self.set_fields("t001", updated_at="2026-02-02T00:00:00+00:00", done=False)
        self.quiet(self.team.thread_say, "t001", "第二句追问")
        after2 = self.store()["t001"]
        self.assertEqual(after2["updated_at"], "2026-02-02T00:00:00+00:00")
        self.assertIs(after2["done"], False)

    def test_claude_pty_say_delivers_raw_text_and_records_super_to_thread(self):
        self.fake.agents["t001"]["agent_status"] = "idle"
        self.team.update_board_thread("t001", {"run_state": "ended", "last_active": "2026-01-01 00:00:00"}, working=False)
        self.set_fields("t001", updated_at="2026-01-01T00:00:00+00:00", done=True)
        before = self.store()["t001"]
        before_vis = self.messages("t001", scope="visible")
        self.assertIs(before["working"], False)
        self.quiet(self.team.thread_say, "t001", "补充：先别动线上\n第二行原样保留")
        self.assertEqual(self.fake.prompts, [("t001", "补充：先别动线上\n第二行原样保留")])
        after = self.store()["t001"]
        self.assertEqual(after["meta"]["run_state"], "working")
        self.assertGreater(after["meta"]["last_active"], "2026-01-01 00:00:00")
        self.assertIs(after["working"], True)
        self.assertIs(after["done"], False)
        self.assertGreater(after["updated_at"], before["updated_at"])
        self.assertEqual(self.messages("t001", scope="visible"), before_vis)
        last_s2t = self.messages("t001")[-1]
        self.assertEqual(last_s2t["role"], "super_to_thread")
        self.assertEqual(last_s2t["text"], "补充：先别动线上\n第二行原样保留")
        self.assertEqual(last_s2t["meta"]["action"], "say")
        self.assertEqual(last_s2t["meta"]["kind"], "claude")
        self.assertIs(last_s2t["meta"]["resume"], False)
        self.set_fields("t001", updated_at="2026-02-02T00:00:00+00:00", done=False)
        self.fake.agents["t001"]["agent_status"] = "idle"
        self.quiet(self.team.thread_say, "t001", "第二句追问")
        after2 = self.store()["t001"]
        self.assertEqual(after2["updated_at"], "2026-02-02T00:00:00+00:00")
        self.assertIs(after2["done"], False)
        self.set_fields("t001", done=True)
        self.quiet(self.team.thread_report, "t001", "progress", "还在查")
        self.assertIs(self.store()["t001"]["done"], True)
        self.fake.agents["t001"]["agent_status"] = "idle"
        self.quiet(self.team.thread_run, "t001", cwd=self.proj, prompt="再查一次")
        after_run = self.store()["t001"]
        self.assertEqual((after_run["working"], after_run["done"]), (True, False))
        self.fake.agents["t001"]["agent_status"] = "blocked"
        with self.assertRaises(SystemExit):
            self.quiet(self.team.thread_say, "t001", "x")
        with self.assertRaises(SystemExit):
            self.quiet(self.team.thread_say, "t002", "x")

    def test_report_not_delivered_keeps_active_thread(self):
        active = os.path.join(os.path.dirname(self.threads_file), "active-thread.json")
        self.fake.agents["super"]["agent_status"] = "working"
        out, _ = self.quiet(self.team.thread_report, "t001", "waiting", "要不要推")
        self.assertEqual(self.fake.prompts, [])
        self.assertIn("暂未打断 super：timeout_working", out)
        self.assertFalse(os.path.exists(active))
        self.fake.agents["super"].update(agent_status="idle", screen="─" * 40 + "\n> 半句话\n" + "─" * 40 + "\n")
        self.fake.calls.clear()
        out, _ = self.quiet(self.team.thread_report, "t001", "waiting", "要不要推")
        self.assertEqual(len(self.fake.prompts), 1)
        self.assertTrue(self.fake.prompts[0][1].startswith(f"【t001·waiting】[cwd={self.proj} | kind=claude]\n"))
        self.assertTrue(os.path.exists(active))
        self.assertEqual([c for c in self.fake.calls if c[:2] == ("agent", "read")], [])

    def test_say_to_super_waits_while_it_is_busy(self):
        self.fake.agents["super"]["agent_status"] = "working"
        with self.assertRaises(SystemExit) as cm:
            self.quiet(self.team._say_pane, "super", "x")
        self.assertEqual(cm.exception.code, "super 暂不可打断（timeout_working），未投递")
        self.fake.agents["super"]["agent_status"] = "blocked"
        with self.assertRaises(SystemExit) as cm:
            self.quiet(self.team._say_pane, "super", "x")
        self.assertEqual(cm.exception.code, "super 暂不可打断（blocked），未投递")
        self.assertEqual(self.fake.prompts, [])
        self.fake.agents["super"].update(agent_status="idle", screen="─" * 40 + "\n> 半句话\n" + "─" * 40 + "\n")
        self.quiet(self.team._say_pane, "super", "x")
        self.assertEqual(self.fake.prompts, [("super", "x")])

    def test_report_records_thread_to_super_updates_meta_and_notifies_super(self):
        t1_dir = os.path.join(self.super, "threads", "t001.d")
        msg_file = os.path.join(t1_dir, "messages.json")
        self.set_fields("t001", updated_at="2026-01-01T00:00:00+00:00")
        before = self.store()["t001"]
        before_vis = self.messages("t001", scope="visible")
        out, _ = self.quiet(self.team.thread_report, "t001", "progress", "跑到一半")
        self.assertEqual(self.fake.prompts, [])
        self.assertEqual(out.strip(), "已记录")
        self.assertFalse(os.path.exists(os.path.join(t1_dir, "reports.md")))
        self.assertFalse(os.path.exists(os.path.join(t1_dir, "last-report.md")))
        self.assertTrue(self.store()["t001"]["meta"]["last_report"].startswith("progress · "))
        active = os.path.join(os.path.dirname(self.threads_file), "active-thread.json")
        self.assertFalse(os.path.exists(active))

        out, _ = self.quiet(self.team.thread_report, "t001", "ready", "已修复\n验证：make check 通过")
        tag = f"[cwd={self.proj} | kind=claude]"
        self.assertEqual(self.fake.prompts, [("super", f"【t001·ready】{tag}\n已修复\n验证：make check 通过")])
        self.assertIn("已记录，并通知 super", out)
        with open(active, encoding="utf-8") as f:
            cur = json.load(f)
        self.assertEqual((cur["thread_id"], cur["by"]), ("t001", "team report"))
        after = self.store()["t001"]
        self.assertRegex(after["meta"]["last_report"], r"^ready · \d{4}-\d\d-\d\d \d\d:\d\d · 已修复$")
        self.assertEqual(after["meta"]["run_state"], "idle")
        self.assertEqual((after["updated_at"], after["working"]), (before["updated_at"], before["working"]))
        self.assertEqual(self.messages("t001", scope="visible"), before_vis)

        long_text = "\n".join(f"第 {i} 行" for i in range(1, 13))
        self.quiet(self.team.thread_report, "t001", "blocked", long_text)
        t2s_msgs = [m for m in self.messages("t001") if m["role"] == "thread_to_super"]
        self.assertEqual([m["text"] for m in t2s_msgs], ["跑到一半", "已修复\n验证：make check 通过", long_text])
        long_id = t2s_msgs[-1]["id"]
        self.assertEqual(
            self.fake.prompts[-1],
            ("super", f"【t001·blocked】{tag}\noutput: panel show t001 --output {long_id} ({msg_file}#{long_id})"),
        )
        self.assertFalse(os.path.exists(os.path.join(t1_dir, "reports.md")))
        self.assertFalse(os.path.exists(os.path.join(t1_dir, "last-report.md")))

        self.quiet(self.team.thread_report, "t001", "dropped", "不用做了")
        self.assertEqual(self.store()["t001"]["meta"]["run_state"], "ended")
        with self.assertRaises(SystemExit):
            self.quiet(self.team.thread_report, "t001", "bogus", "x")
        n_prompts = len(self.fake.prompts)
        with self.assertRaises(SystemExit) as cm:
            self.quiet(self.team.thread_report, "t404", "ready", "x")
        self.assertIn("看板里没有 t404", str(cm.exception.code))
        self.assertFalse(os.path.exists(os.path.join(self.super, "threads", "t404.d")))
        msg_count_before = len(self.messages("t001"))
        with open(self.threads_file, "w", encoding="utf-8") as f:
            f.write("{坏的")
        with self.assertRaises(SystemExit) as cm:
            self.quiet(self.team.thread_report, "t001", "ready", "看板坏了")
        self.assertIn("读不了看板", str(cm.exception.code))
        self.assertEqual(len(self.messages("t001")), msg_count_before)
        self.assertEqual(len(self.fake.prompts), n_prompts)

    def test_report_inline_vs_pointer_thresholds(self):
        msg_file = os.path.join(self.super, "threads", "t001.d", "messages.json")
        tag = f"[cwd={self.proj} | kind=claude]"
        four_lines = "行1\n\n行2\n   \n行3\n行4"
        self.quiet(self.team.thread_report, "t001", "ready", four_lines)
        self.assertEqual(self.fake.prompts[-1], ("super", f"【t001·ready】{tag}\n{four_lines}"))
        five_lines = "\n".join(f"行{i}" for i in range(1, 6))
        self.quiet(self.team.thread_report, "t001", "waiting", five_lines)
        mid5 = self.messages("t001")[-1]["id"]
        self.assertEqual(
            self.fake.prompts[-1],
            ("super", f"【t001·waiting】{tag}\noutput: panel show t001 --output {mid5} ({msg_file}#{mid5})"),
        )
        exact_1200 = "a" * 1200
        self.quiet(self.team.thread_report, "t001", "ready", exact_1200)
        self.assertEqual(self.fake.prompts[-1], ("super", f"【t001·ready】{tag}\n{exact_1200}"))
        over_1200 = "b" * 1201
        self.quiet(self.team.thread_report, "t001", "failed", over_1200)
        mid1201 = self.messages("t001")[-1]["id"]
        self.assertEqual(
            self.fake.prompts[-1],
            ("super", f"【t001·failed】{tag}\noutput: panel show t001 --output {mid1201} ({msg_file}#{mid1201})"),
        )

    def test_run_state_follows_the_pane_working_idle_ended(self):
        state = lambda: self.store()["t001"]["meta"]["run_state"]  # noqa: E731
        self.assertEqual(state(), "working")
        for kind, want in (("progress", "working"), ("ready", "idle"), ("progress", "working"), ("waiting", "idle"),
                           ("blocked", "idle"), ("failed", "idle")):
            self.quiet(self.team.thread_report, "t001", kind, "x")
            self.assertEqual(state(), want, kind)
        self.quiet(self.team.thread_say, "t001", "再看一下")
        self.assertEqual(state(), "working")
        self.quiet(self.team.thread_close, "t001")
        self.assertEqual(state(), "ended")
        for kind in ("ready", "progress"):
            self.quiet(self.team.thread_report, "t001", kind, "晚到")
            self.assertEqual(state(), "ended", kind)
        self.team.update_board_thread("t001", {"run_state": "open"}, touch=False)
        self.quiet(self.team.thread_report, "t001", "ready", "x")
        self.assertEqual(state(), "idle")
        self.team.update_board_thread("t001", {"run_state": "open"}, touch=False)
        self.quiet(self.team.thread_report, "t001", "dropped", "不做了")
        self.assertEqual(state(), "ended")

    def test_report_leaves_legacy_task_file_alone(self):
        legacy = os.path.join(self.super, "threads", "th-001.md")
        with open(legacy, "w", encoding="utf-8") as f:
            f.write("---\nid: th-001\nstatus: open\nlatest: \n---\n旧任务文件\n")
        self.planted.add("th-001.md")
        before = read(legacy)
        self.quiet(self.team.thread_report, "t001", "ready", "交差")
        self.quiet(self.team.thread_say, "t001", "再看一眼")
        self.quiet(self.team.thread_close, "t001")
        self.assertEqual(read(legacy), before)

    def test_close_stops_agy_headless_and_closes_claude_pane_idempotently(self):
        # 1) Claude PTY close
        self.team.update_board_thread("t001", {"task_file": "/old/threads/th-001.md"})
        out, _ = self.quiet(self.team.thread_close, "t001")
        self.assertNotIn("task_file", self.store()["t001"]["meta"])
        self.assertIn("已关闭", out)
        self.assertNotIn("t001", self.fake.agents)
        meta = self.store()["t001"]["meta"]
        self.assertNotIn("pane_id", meta)
        self.assertEqual(meta["conversation_id"], "conv_keep")
        self.assertEqual(meta["run_state"], "ended")
        out, _ = self.quiet(self.team.thread_close, "t001")
        self.assertIn("已经不在", out)
        self.assertEqual(self.store()["t001"]["meta"]["run_state"], "ended")
        out, _ = self.quiet(self.team.down, ["t001"])
        self.assertIn("已经不在", out)
        out, _ = self.quiet(self.team.down, ["th-001"])
        self.assertIn("已经不在", out)

        # 2) AGY headless close stops running process, clears worker_pid/run_id, keeps session_id
        self.seed([self.thread("t002")])
        self.quiet(self.team.thread_run, "t002", cwd=self.proj, kind="agy", prompt="后台跑任务")
        sid2 = self.store()["t002"]["meta"]["session_id"]
        out2, _ = self.quiet(self.team.thread_close, "t002")
        self.assertIn("已停止", out2)
        self.assertEqual(self.fake_agy.stopped[-1], ("t002", 41001))
        meta2 = self.store()["t002"]["meta"]
        self.assertEqual(meta2["run_state"], "ended")
        self.assertNotIn("worker_pid", meta2)
        self.assertNotIn("worker_pid_token", meta2)
        self.assertNotIn("run_id", meta2)
        self.assertNotIn("pane_id", meta2)
        self.assertEqual(meta2["session_id"], sid2)
        out2_again, _ = self.quiet(self.team.thread_close, "t002")
        self.assertIn("已经不在", out2_again)


class TestDoneWorkerReaping(TeamTestBase):
    def setUp(self):
        super().setUp()
        self.pane = self.fake.add_agent("t001", kind="codex")["pane_id"]
        self.other = self.fake.add_agent("t002", kind="codex")["pane_id"]
        self.sid = str(uuid.uuid4())
        self.meta = {"pane_id": self.pane, "run_state": "idle", "kind": "codex", "runner": "codex-pty",
                     "run_id": "worker-instance", "session_id": self.sid, "session_cwd": self.proj}
        for pane in (self.pane, self.other):
            self.fake.pane_procs[pane] = [{"name": "codex", "argv": ["codex", "notify=worker-instance"]}]
        self.team._local_session_missing = mock.Mock(return_value=False)

    def archive(self, **meta_patch):
        self.seed([{"id": "t001", "done": True, "working": True, "done_pane_id": self.pane,
                    "meta": self.meta | meta_patch}])

    def reap(self):
        return self.team.reap_archived_worker("t001", self.threads_file)

    def test_only_reap_verified_idle_pane_and_keep_session(self):
        self.archive(run_state="working")
        self.assertFalse(self.reap())
        self.archive(has_pending_bg=True)
        self.assertFalse(self.reap())
        self.archive()
        for status in ("working", "blocked", "unknown"):
            self.fake.agents["t001"]["agent_status"] = status
            self.assertFalse(self.reap())
        self.fake.agents["t001"]["agent_status"] = "done"
        with self.team._thread_runtime_lock("th-001", self.threads_file):
            self.assertFalse(self.reap())
        self.assertEqual(self.fake.closed, [])
        self.assertTrue(self.reap())
        self.assertFalse(self.reap())
        self.assertEqual(self.fake.closed, [self.pane])
        row = self.team.board_thread("t001")
        self.assertTrue(row["done"])
        self.assertTrue(row["working"])
        self.assertNotIn("done_pane_id", row)
        self.assertNotIn("pane_id", row["meta"])
        self.assertEqual(row["meta"]["run_state"], "ended")
        self.assertEqual(row["meta"]["session_id"], self.sid)
        self.assertEqual(row["meta"]["session_cwd"], self.proj)

    def test_replacement_unrelated_pane_and_reopen_are_safe(self):
        self.archive(pane_id=self.other)
        self.assertFalse(self.reap())
        self.assertNotIn("done_pane_id", self.team.board_thread("t001"))
        self.pane = self.other
        self.archive(pane_id=self.other)
        self.assertFalse(self.reap())
        self.assertEqual(self.fake.closed, [])
        self.seed([{"id": "t001", "done": False, "done_pane_id": self.pane, "meta": self.meta}])
        self.assertFalse(self.reap())

    def test_same_pane_with_new_process_is_preserved(self):
        self.archive()
        self.fake.pane_procs[self.pane][0]["argv"] = ["codex", "notify=another-instance"]
        self.assertFalse(self.reap())
        self.assertEqual(self.fake.closed, [])


class TestMigratedPaneCompat(TeamTestBase):
    def test_migrated_t028_reuses_says_peeks_watches_and_closes_live_th_028(self):
        p28 = self.fake._new_pane(self.proj)
        self.fake.add_agent(
            "th-028", status="idle", kind="claude", pane_id=p28,
            screen="旧热窗屏幕输出\n" + IDLE_EMPTY,
        )
        old_started = time.strftime("%Y-%m-%d %H:%M:%S", time.localtime(time.time() - 600))
        self.seed([self.thread("t028", title="迁移任务", meta={
            "cwd": self.proj, "machine": "local", "kind": "claude", "level": "deep",
            "pane": "th-028", "pane_id": p28,
            "run_state": "working", "run_started": old_started,
            "last_active": old_started, "last_report": "",
        })])

        out_buf = io.StringIO()
        code = 0
        with redirect_stdout(out_buf):
            try:
                self.team.watch(stale_min=45, notify=False)
            except SystemExit as e:
                code = e.code
        self.assertEqual(code, 1)
        self.assertIn("t028：th-028 已经停下（idle）", out_buf.getvalue())
        self.assertNotIn("不在了", out_buf.getvalue())

        self.fake.agents["th-028"]["agent_status"] = "blocked"
        out_buf = io.StringIO()
        code = 0
        with redirect_stdout(out_buf):
            try:
                self.team.watch(stale_min=45, notify=False)
            except SystemExit as e:
                code = e.code
        self.assertEqual(code, 1)
        self.assertIn("t028：th-028 卡在审批或提问框上", out_buf.getvalue())

        self.fake.calls.clear()
        out_peek, _ = self.quiet(self.team.peek, "t028")
        self.assertIn("旧热窗屏幕输出", out_peek)
        self.assertIn(("agent", "read", "th-028", "--source", "visible"), self.fake.calls)
        out_hist, _ = self.quiet(self.team.peek, "t028", 20)
        self.assertIn("旧热窗屏幕输出", out_hist)
        self.assertIn(("agent", "read", "th-028", "--source", "recent-unwrapped", "--lines", "20"), self.fake.calls)

        self.fake.agents["th-028"]["agent_status"] = "idle"
        self.fake.on_prompt = lambda n, t, f: f.agents[n].update(agent_status="working") if n != "super" else None
        out_run, _ = self.quiet(self.team.thread_run, "t028", prompt="继续修剩下一半")
        self.assertIn("已在跑", out_run)
        self.assertEqual(self.fake.started, [])
        self.assertEqual(self.fake.prompts[-1], ("th-028", "t028: 继续修剩下一半"))
        meta = self.store()["t028"]["meta"]
        self.assertEqual((meta["pane"], meta["pane_id"], meta["run_state"]), ("th-028", p28, "working"))

        out_ok, _ = self.quiet(self.team.watch, stale_min=45, notify=False)
        self.assertEqual(out_ok.strip(), "巡检正常")

        self.fake.agents["th-028"]["agent_status"] = "idle"
        out_say, _ = self.quiet(self.team.thread_say, "t028", "再确认一下边界")
        self.assertIn("已投递给 t028", out_say)
        self.assertEqual(self.fake.prompts[-1], ("th-028", "再确认一下边界"))
        self.assertEqual(self.store()["t028"]["meta"]["run_state"], "working")

        out_close, _ = self.quiet(self.team.thread_close, "t028")
        self.assertIn("已关闭 t028", out_close)
        self.assertNotIn("th-028", self.fake.agents)
        self.assertIn(p28, self.fake.closed)
        meta_closed = self.store()["t028"]["meta"]
        self.assertEqual(meta_closed["run_state"], "ended")
        self.assertNotIn("pane_id", meta_closed)

    def test_live_pane_name_resolution_order(self):
        t = self.team
        live = {
            "th-028": {"pane_id": "w9:p28"},
            "custom": {"pane_id": "w9:p99"},
        }
        self.assertEqual(t._live_pane_name("t028", {"pane": "th-028"}, {**live, "t028": {"pane_id": "w9:p1"}}), "t028")
        self.assertEqual(t._live_pane_name("t028", {"pane": "th-028"}, live), "th-028")
        self.assertEqual(t._live_pane_name("t028", {"pane_id": "w9:p99"}, live), "custom")
        self.assertEqual(t._live_pane_name("t028", {}, live), "th-028")
        self.assertIsNone(t._live_pane_name("t029", {}, live))


class TestWatch(TeamTestBase):
    def test_worker_list_shows_actual_aged_progress(self):
        from contextlib import redirect_stdout
        out = io.StringIO()
        with redirect_stdout(out):
            self.team.list_workers("t175", {"build": {
                "kind": "agy", "run_state": "working",
                "last_report": "partial · 以前 · 【后台任务仍在运行】",
                "agy_progress": "【后台任务仍在运行】\n等待 Build 9 导出",
                "agy_progress_at": datetime.datetime.fromtimestamp(time.time()-130).astimezone().isoformat(),
            }})
        self.assertIn("2分钟前 · 等待 Build 9 导出", out.getvalue())
        self.assertNotIn("后台任务仍在运行", out.getvalue())


    def put(self, tid, meta, updated_at=""):
        threads = list(self.store().values()) if os.path.exists(self.threads_file) else []
        threads = [t for t in threads if t["id"] != tid] + [self.thread(tid, meta=meta, updated_at=updated_at)]
        self.seed(threads)

    def write_task(self, tid, started_ago, latest="", run_state="working"):
        started = time.strftime("%Y-%m-%d %H:%M:%S", time.localtime(time.time() - started_ago))
        self.put(tid, {"machine": "buildbox", "cwd": "/x", "pane": tid, "run_state": run_state,
                       "run_started": started, "last_active": started, "last_report": latest})

    def script_samples(self, name, *steps):
        orig, steps = self.team.herdr, list(steps)

        def herdr(*args):
            if args[:3] == ("agent", "get", name) and steps:
                self.fake.agents[name].update(steps.pop(0))
            return orig(*args)

        self.team.herdr = herdr

    def run_watch(self):
        out = io.StringIO()
        code = 0
        with redirect_stdout(out):
            try:
                self.team.watch(stale_min=45, notify=False)
            except SystemExit as e:
                code = e.code
        return code, out.getvalue()

    def test_grace_period_for_new_threads(self):
        self.write_task("t001", 10)
        code, out = self.run_watch()
        self.assertEqual((code, out.strip()), (0, "巡检正常"))
        self.fake.add_agent("t001", status="idle")
        code, out = self.run_watch()
        self.assertEqual(code, 0, out)
        self.write_task("t002", 120)
        code, out = self.run_watch()
        self.assertEqual(code, 1)
        self.assertIn("t002：t002 不在了", out)
        self.assertNotIn("t001", out)

    def test_background_task_exempts_missing_report(self):
        self.write_task("t003", 600)
        a = self.fake.add_agent("t003", status="idle",
                                screen="● [12:03:04] make check running\n" + "─" * 40 + "\n>\n" + "─" * 40 + "\n")
        code, out = self.run_watch()
        self.assertEqual(code, 0, out)
        a["screen"] = "等待工作流完成\n" + "─" * 40 + "\n>\n" + "─" * 40 + "\n? for shortcuts · 2 tasks\n"
        code, out = self.run_watch()
        self.assertEqual(code, 0, out)
        a["screen"] = "全部完成\n" + "─" * 40 + "\n>\n" + "─" * 40 + "\n"
        code, out = self.run_watch()
        self.assertEqual(code, 1)
        self.assertIn("t003：t003 已经停下", out)
        reads = [c for c in self.fake.calls if c[:2] == ("agent", "read") and c[2] == "t003"]
        self.assertTrue(all(c[3:] == ("--source", "visible", "--lines", "10") for c in reads))
        self.write_task("t003", 600, latest="auto · x", run_state="idle")
        code, out = self.run_watch()
        self.assertEqual(code, 0, out)

    def test_a_blink_of_done_between_tool_calls_is_not_reported(self):
        box = "\n" + "─" * 40 + "\n>\n" + "─" * 40 + "\nGemini Pro | ctx 9% | ~/proj\n"
        for second in ({"agent_status": "working", "state_change_seq": 2},
                       {"state_change_seq": 3},
                       {"screen": "● Edit(main.go)\n  新的输出" + box}):
            self.team.herdr = self.fake
            self.write_task("t009", 600)
            self.fake.add_agent("t009", status="done", screen="● Bash(make check)" + box)
            self.script_samples("t009", {}, second)
            code, out = self.run_watch()
            self.assertEqual((code, out.strip()), (0, "巡检正常"), second)
        self.team.herdr = self.fake
        self.fake.add_agent("t009", status="done", screen="● Bash(make check)" + box)
        self.script_samples("t009", {}, {"screen": "● Bash(make check)" + box.replace("ctx 9%", "ctx 9% | 5h 86% (3h12m)")})
        code, out = self.run_watch()
        self.assertEqual(code, 1)
        self.assertIn("t009：t009 已经停下（done），但自动汇报未触发", out)

    def test_blocked_must_still_be_blocked_on_the_second_look(self):
        self.write_task("t010", 600)
        self.fake.add_agent("t010", status="blocked")
        self.script_samples("t010", {}, {"agent_status": "working", "state_change_seq": 2})
        code, out = self.run_watch()
        self.assertEqual((code, out.strip()), (0, "巡检正常"))
        self.team.herdr = self.fake
        self.fake.add_agent("t010", status="blocked")
        code, out = self.run_watch()
        self.assertEqual(code, 1)
        self.assertIn("t010：t010 卡在审批或提问框上", out)

    def test_without_a_change_counter_the_second_status_decides(self):
        for tid, first, second in (("t015", "blocked", "working"), ("t016", "done", "working")):
            self.team.herdr = self.fake
            self.write_task(tid, 600)
            del self.fake.add_agent(tid, status=first)["state_change_seq"]
            self.script_samples(tid, {}, {"agent_status": second})
            code, out = self.run_watch()
            self.assertEqual((code, out.strip()), (0, "巡检正常"), tid)

    def test_one_wait_for_every_suspect_and_none_when_all_is_well(self):
        self.assertTrue(3 <= load_team().WATCH_RECHECK_SEC <= 5)
        self.write_task("t011", 600)
        self.write_task("t012", 600)
        self.fake.add_agent("t011", status="idle")
        self.fake.add_agent("t012", status="blocked")
        with mock.patch.object(self.team.time, "sleep") as sleep:
            code, out = self.run_watch()
        self.assertEqual(code, 1)
        self.assertEqual(sleep.call_args_list, [mock.call(self.team.WATCH_RECHECK_SEC)])
        self.assertIn("t011：t011 已经停下", out)
        self.assertIn("t012：t012 卡在审批或提问框上", out)
        self.fake.agents["t011"]["agent_status"] = "working"
        self.fake.agents["t012"]["agent_status"] = "working"
        with mock.patch.object(self.team.time, "sleep") as sleep:
            code, out = self.run_watch()
        self.assertEqual((code, sleep.call_args_list), (0, []))

    def test_hot_window_after_a_report_is_left_alone_unless_it_is_stuck(self):
        self.write_task("t013", 600, latest="progress · x", run_state="idle")
        self.fake.add_agent("t013", status="idle")
        code, out = self.run_watch()
        self.assertEqual((code, out.strip()), (0, "巡检正常"))
        self.fake.agents["t013"]["agent_status"] = "blocked"
        code, out = self.run_watch()
        self.assertIn("t013：t013 卡在审批或提问框上", out)
        del self.fake.agents["t013"]
        code, out = self.run_watch()
        self.assertEqual((code, out.strip()), (0, "巡检正常"))
        self.write_task("t014", 600, run_state="open")
        self.fake.add_agent("t014", status="idle")
        code, out = self.run_watch()
        self.assertIn("t014：t014 已经停下（idle），但自动汇报未触发", out)

    def test_sync_daemon_down_and_idle_grace_and_turn_started(self):
        old_start = time.strftime("%Y-%m-%d %H:%M:%S", time.localtime(time.time() - 600))
        fresh_act = time.strftime("%Y-%m-%d %H:%M:%S", time.localtime(time.time() - 5))
        self.put("t020", {"machine": "buildbox", "cwd": "/x", "pane": "t020", "run_state": "working",
                          "run_started": old_start, "last_active": fresh_act, "last_report": ""})
        self.fake.add_agent("t020", status="idle")
        code, out = self.run_watch()
        self.assertEqual((code, out.strip()), (0, "巡检正常"))

        import fcntl
        lock_path = self.team.SYNC_LOCK_PATH
        os.makedirs(os.path.dirname(lock_path), exist_ok=True)
        with open(lock_path, "w", encoding="utf-8") as f:
            f.write("")
        code, out = self.run_watch()
        self.assertEqual(code, 1)
        self.assertIn("super-trajectory-sync 未在运行", out)
        fd = os.open(lock_path, os.O_RDWR)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            code, out = self.run_watch()
            self.assertEqual((code, out.strip()), (0, "巡检正常"))
        finally:
            fcntl.flock(fd, fcntl.LOCK_UN)
            os.close(fd)

        self.seed([self.thread("t021")])
        self.quiet(self.team.thread_run, "t021", cwd=self.proj, prompt="开工")
        ts1 = self.store()["t021"]["meta"].get("turn_started")
        self.assertTrue(ts1)
        self.fake_agy.mark_finished("t021")
        self.team.update_board_thread("t021", {"turn_started": "2026-01-01 00:00:00"}, touch=False)
        self.quiet(self.team.thread_say, "t021", "继续")
        ts2 = self.store()["t021"]["meta"].get("turn_started")
        self.assertNotEqual(ts2, "2026-01-01 00:00:00")

    def test_watch_agy_headless_idle_dead_grace_and_stale(self):
        # 1) AGY headless finished naturally (run_state="idle", no herdr pane) -> healthy (0 issues)
        old_started = time.strftime("%Y-%m-%d %H:%M:%S", time.localtime(time.time() - 600))
        self.put("t030", {
            "runner": "agy-headless", "kind": "agy", "cwd": self.proj, "machine": "local",
            "run_state": "idle", "run_started": old_started, "last_active": old_started,
        })
        code, out = self.run_watch()
        self.assertEqual((code, out.strip()), (0, "巡检正常"))

        # 2) AGY headless working & dead within grace period -> healthy
        fresh_started = time.strftime("%Y-%m-%d %H:%M:%S", time.localtime(time.time() - 10))
        self.put("t031", {
            "runner": "agy-headless", "kind": "agy", "cwd": "/remote/x", "machine": "buildbox",
            "run_state": "working", "run_started": fresh_started, "last_active": fresh_started,
            "worker_pid": 99901, "run_id": "run31",
        })
        code, out = self.run_watch()
        self.assertEqual((code, out.strip()), (0, "巡检正常"))

        # 3) AGY headless working & dead past grace period -> reports dead headless process
        self.put("t031", {
            "runner": "agy-headless", "kind": "agy", "cwd": "/remote/x", "machine": "buildbox",
            "run_state": "working", "run_started": old_started, "last_active": old_started,
            "worker_pid": 99901, "run_id": "run31",
        })
        code, out = self.run_watch()
        self.assertEqual(code, 1)
        self.assertIn("t031：agy headless 进程已退出但未切回 idle", out)

        # 4) AGY headless alive with fresh last_event_at -> healthy; stale last_event_at -> warns
        self.seed([self.thread("t032", meta={
            "runner": "agy-headless", "kind": "agy", "cwd": "/remote/x", "machine": "buildbox",
            "run_state": "working", "run_started": old_started, "last_active": old_started,
            "worker_pid": 41999, "run_id": "run32",
        })])
        self.fake_agy.alive_pids[41999] = "t032"
        state_path = self.team.agy_worker.worker_state_path("t032", self.team.THREADS_DIR)
        self.team.agy_worker._write_json_atomic(state_path, {
            "tid": "t032", "run_id": "run32", "pid": 41999, "status": "running",
            "last_event_at": time.time() - 10,
        })
        code, out = self.run_watch()
        self.assertEqual((code, out.strip()), (0, "巡检正常"))

        self.team.agy_worker._write_json_atomic(state_path, {
            "tid": "t032", "run_id": "run32", "pid": 41999, "status": "running",
            "last_event_at": time.time() - 3 * 3600,
        })
        code, out = self.run_watch()
        self.assertEqual(code, 1)
        self.assertRegex(out, r"t032：agy headless 一直在 working，1[78]\d 分钟没事件")

    def test_closed_threads_are_not_watched(self):
        self.write_task("t004", 600)
        self.quiet(self.team.thread_close, "t004")
        code, out = self.run_watch()
        self.assertEqual(code, 0, out)

    def test_reports_and_stale_working_use_board_meta(self):
        self.write_task("t005", 600)
        self.fake.add_agent("t005", status="idle")
        code, out = self.run_watch()
        self.assertIn("t005：t005 已经停下", out)
        self.quiet(self.team.thread_report, "t005", "waiting", "要确认方案")
        code, out = self.run_watch()
        self.assertEqual((code, out.strip()), (0, "巡检正常"))
        self.write_task("t005", 3 * 3600)
        self.fake.agents["t005"]["agent_status"] = "working"
        code, out = self.run_watch()
        self.assertRegex(out, r"t005：t005 一直在 working，1[78]\d 分钟没汇报，项目目录无法检查")

    def test_legacy_threads_watched_by_pane_id_without_report_nag(self):
        old_iso = datetime.datetime.fromtimestamp(time.time() - 2 * 3600).astimezone().isoformat(timespec="seconds")
        self.put("th-006", {"cwd": "/x", "machine": "buildbox", "pane_id": "w9:p77", "task_file": "/old/th-006.md"},
                 updated_at=old_iso)
        self.put("th-007", {"cwd": "/x", "machine": "buildbox"})
        self.put("th-008", {"pane_id": "w9:p78", "run_state": "ended"})
        legacy = os.path.join(self.team.THREADS_DIR, "th-007.md")
        os.makedirs(self.team.THREADS_DIR, exist_ok=True)
        with open(legacy, "w", encoding="utf-8") as f:
            f.write("---\nid: th-007\nstatus: open\npane: th-007\n---\n")
        self.planted.add("th-007.md")
        code, out = self.run_watch()
        self.assertEqual(code, 1)
        self.assertEqual(out.strip().splitlines()[1:], ["- t006：t006 不在了（pane 关了或进程退出）"])
        a = self.fake.add_agent("t006", status="idle")
        code, out = self.run_watch()
        self.assertEqual((code, out.strip()), (0, "巡检正常"))
        a["agent_status"] = "working"
        code, out = self.run_watch()
        self.assertRegex(out, r"t006：t006 一直在 working，1[12]\d 分钟没汇报")

    def test_unreadable_board_skips_thread_watch_gracefully(self):
        os.makedirs(os.path.dirname(self.threads_file), exist_ok=True)
        with open(self.threads_file, "w", encoding="utf-8") as f:
            f.write("{坏的")
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            self.team.watch(stale_min=45, notify=False)
        self.assertIn("读不了看板", err.getvalue())
        self.assertEqual(out.getvalue().strip(), "巡检正常")


class TestCliDispatch(TeamTestBase):
    def run_main(self, *argv):
        old = sys.argv
        sys.argv = ["team", *argv]
        out, err = io.StringIO(), io.StringIO()
        code = 0
        try:
            with redirect_stdout(out), redirect_stderr(err):
                self.team.main()
        except SystemExit as e:
            code = e.code
        finally:
            sys.argv = old
        return code, out.getvalue(), err.getvalue()

    def test_named_workers_independent_of_default_and_other_cards(self):
        self.seed([self.thread(meta={"cwd": self.proj}), self.thread("t002")])
        def ok(*args):
            code, out, err = self.run_main(*args)
            self.assertEqual(code, 0, (args, code, err))
            return out

        ok("run", "t001", "--prompt", "default")
        for card in ("t001", "t002"):
            ok("run", card, "--cwd", self.proj, "--name", "audio", "--prompt", "sound")
        self.assertEqual(set(self.fake_agy.alive_pids.values()), {"t001", "t001-audio", "t002-audio"})
        self.assertEqual(ok("ls", "t001"), ok("peek", "t001"))
        self.assertIn("audio", ok("ls", "t001"))
        for args in (("close", "t001", "--name", "audio", "--all"),
                     ("say", "t001", "--name", "missing", "x"),
                     ("run", "t001", "--name", "../bad", "--prompt", "x")):
            self.assertNotEqual(self.run_main(*args)[0], 0)
        with self.team._thread_runtime_lock("t001"):
            ok("close", "t001", "--name", "audio")
        self.assertEqual(set(self.fake_agy.alive_pids.values()), {"t001", "t002-audio"})
        ok("close", "t002")
        self.assertEqual(set(self.fake_agy.alive_pids.values()), {"t001", "t002-audio"})
        ok("close", "t001", "--name", "default")
        ok("close", "t002", "--all")
        self.assertFalse(self.fake_agy.alive_pids)

    def test_cli_dispatch_for_threads_and_retired_subcommands(self):
        self.seed([self.thread(meta={"cwd": self.proj})])
        code, out, err = self.run_main("run", "th-1", "--level", "std", "--prompt", "干活")
        self.assertEqual(code, 0, err)
        self.assertIn("deep", err + out)
        self.assertEqual(self.store()["t001"]["meta"]["level"], "deep")
        self.assertEqual(self.store()["t001"]["meta"]["runner"], "agy-headless")

        # team peek on AGY headless reads agy-worker state + progress log without herdr
        prog = self.team.agy_worker.worker_progress_path("t001", self.team.THREADS_DIR)
        self.team.agy_worker._append_progress(prog, "[12:00:00] step 0 TOOL START read_file")
        code, out_pk, _ = self.run_main("peek", "t1", "--lines", "10")
        self.assertEqual(code, 0)
        self.assertIn("[t001 · agy-headless]", out_pk)
        self.assertIn("TOOL START read_file", out_pk)

        self.fake_agy.mark_finished("t001")
        code, out, _ = self.run_main("say", "t1", "CLI 原文追问")
        self.assertEqual(code, 0)
        self.assertIn("agy-headless", out)
        self.assertEqual(self.fake_agy.launched[-1]["prompt"], "CLI 原文追问")

        code, out, _ = self.run_main("report", "t001", "ready", "CLI 汇报 Thread")
        self.assertEqual(code, 0)
        self.assertTrue(self.fake.prompts[-1][1].startswith("【t001·ready】"))
        code, out, _ = self.run_main("close", "t001")
        self.assertEqual(code, 0)
        self.assertIn("已停止", out)
        code, out, _ = self.run_main("close", "th-001")
        self.assertEqual(code, 0)
        self.assertIn("已经不在", out)
        for retired in (("worker", "ls"), ("ticket", "ls"), ("spawn", "super", "x", "--cwd", self.proj, "--label", "x")):
            code, _, _ = self.run_main(*retired)
            self.assertEqual(code, 2, retired)
        for attr in ("WORKERS", "LEGACY_TICKETS", "worker_new", "worker_report", "all_workers"):
            self.assertFalse(hasattr(self.team, attr), attr)


class TestThreadAutoResume(TeamTestBase):
    def _make_agy_conv(self, conv_id, tid=None, prompt_text=None, cwd=None, with_summary=False):
        conv_dir = os.path.join(self.team.AGY_HOME, "conversations")
        os.makedirs(conv_dir, exist_ok=True)
        with open(os.path.join(conv_dir, f"{conv_id}.db"), "wb") as f:
            f.write(b"fake-sqlite")
        if tid or prompt_text:
            log_dir = os.path.join(self.team.AGY_HOME, "brain", conv_id, ".system_generated", "logs")
            os.makedirs(log_dir, exist_ok=True)
            content = prompt_text or "<USER_REQUEST>\n" + self.header(tid, "测试") + "\n\n测试"
            with open(os.path.join(log_dir, "transcript.jsonl"), "w", encoding="utf-8") as f:
                f.write(json.dumps({"step_index": 0, "type": "USER_INPUT", "content": content}, ensure_ascii=False) + "\n")
        if with_summary:
            os.makedirs(self.team.AGY_HOME, exist_ok=True)
            dbp = os.path.join(self.team.AGY_HOME, "conversation_summaries.db")
            con = sqlite3.connect(dbp)
            con.execute(
                "CREATE TABLE IF NOT EXISTS conversation_summaries ("
                "conversation_id TEXT, preview TEXT, workspace_uris TEXT, last_modified_time TEXT)"
            )
            ws = json.dumps([f"file://{os.path.abspath(cwd or self.proj)}"])
            prev = prompt_text or f"{tid}：测试"
            con.execute(
                "INSERT INTO conversation_summaries VALUES (?, ?, ?, ?)",
                (conv_id, prev, ws, time.strftime("%Y-%m-%d %H:%M:%S+00:00")),
            )
            con.commit()
            con.close()

    def _make_claude_session_file(self, sid, cwd=None):
        proj_dir = os.path.join(self.team.CLAUDE_HOME, "projects", "-fake-proj")
        os.makedirs(proj_dir, exist_ok=True)
        with open(os.path.join(proj_dir, f"{sid}.jsonl"), "w", encoding="utf-8") as f:
            f.write('{"type":"user"}\n')

    def _run_main(self, *argv):
        old = sys.argv
        sys.argv = ["team", *argv]
        out, err = io.StringIO(), io.StringIO()
        code = 0
        try:
            with redirect_stdout(out), redirect_stderr(err):
                self.team.main()
        except SystemExit as e:
            code = e.code
        finally:
            sys.argv = old
        return code, out.getvalue(), err.getvalue()

    def test_claude_session_id_close_and_auto_resume(self):
        self.seed([self.thread(meta={"conversation_id": "conv_keep"})])

        def on_prompt(name, text, fake):
            if name != "super":
                fake.agents[name]["agent_status"] = "working"

        self.fake.on_prompt = on_prompt
        out1, err1 = self.quiet(self.team.thread_run, "t001", cwd=self.proj, kind="claude", prompt="排查报错")
        self.assertIn("已启动", out1, err1)
        _, kind1, args1 = self.fake.started[-1]
        self.assertEqual(kind1, "claude")
        self.assertIn("--session-id", args1)
        self.assertNotIn("--resume", args1)
        sid = args1[args1.index("--session-id") + 1]
        uuid.UUID(sid)
        self.assertEqual(self.fake.prompts[-1], ("t001", "t001: 排查报错"))
        self.assertNotIn("workflow", self.fake.prompts[-1][1])
        meta1 = self.store()["t001"]["meta"]
        self.assertEqual((meta1["session_id"], meta1["session_kind"], meta1["session_cwd"]),
                         (sid, "claude", self.proj))
        self._make_claude_session_file(sid)

        out_c, _ = self.quiet(self.team.thread_close, "t001")
        self.assertIn("已关闭", out_c)
        meta_c = self.store()["t001"]["meta"]
        self.assertNotIn("pane_id", meta_c)
        self.assertEqual((meta_c["session_id"], meta_c["session_kind"], meta_c["session_cwd"]),
                         (sid, "claude", self.proj))

        out2, err2 = self.quiet(self.team.thread_run, "t001", level="fast", prompt="补一个边界单测\n带第二行")
        self.assertIn("已续接", out2, err2)
        self.assertIn(f"claude/fast · resume {sid[:8]}", out2)
        _, kind2, args2 = self.fake.started[-1]
        self.assertEqual(kind2, "claude")
        self.assertIn("--resume", args2)
        self.assertEqual(args2[args2.index("--resume") + 1], sid)
        self.assertNotIn("--session-id", args2)
        self.assertEqual(args2[args2.index("--model") + 1], "sonnet")
        self.assertEqual(self.fake.prompts[-1], ("t001", "t001: 补一个边界单测\n带第二行"))

        self.quiet(self.team.thread_close, "t001")
        out3, _ = self.quiet(self.team.thread_run, "t001")
        self.assertIn("已续接", out3)
        self.assertEqual(self.fake.prompts[-1], ("t001", self.header()))
        meta3 = self.store()["t001"]["meta"]
        self.assertEqual(meta3["run_state"], "working")
        self.assertNotIn("task_file", meta3)

    def test_agy_headless_init_session_capture_close_and_auto_resume(self):
        self.seed([self.thread(meta={"conversation_id": "conv_keep"})])
        target_cid = str(uuid.uuid4())
        self._make_agy_conv(target_cid, tid="t001", cwd=self.proj)

        def on_agy_start(spec, pid, fake):
            cid = spec.get("resume_sid") or target_cid
            return {
                "tid": spec["tid"], "run_id": spec["run_id"], "pid": pid,
                "status": "running", "init_received": True, "conversation_id": cid,
            }

        self.fake_agy.on_start = on_agy_start
        out1, _ = self.quiet(self.team.thread_run, "t001", cwd=self.proj, kind="agy", prompt="查性能瓶颈")
        self.assertIn("已启动", out1)
        self.assertIn(f"sid {target_cid[:8]}", out1)
        self.assertEqual(self.fake.started, [])
        meta1 = self.store()["t001"]["meta"]
        self.assertEqual((meta1["session_id"], meta1["session_kind"], meta1["session_cwd"]),
                         (target_cid, "agy", self.proj))

        self.quiet(self.team.thread_close, "t001")
        self.assertEqual(self.store()["t001"]["meta"]["session_id"], target_cid)

        out2, _ = self.quiet(self.team.thread_run, "t001", prompt="顺便看下内存曲线")
        self.assertIn("已续接", out2)
        self.assertIn(f"agy/deep · gemini-2.5-pro · resume {target_cid[:8]}", out2)
        spec2 = self.fake_agy.launched[-1]
        self.assertEqual(spec2["resume_sid"], target_cid)
        self.assertTrue(spec2["allow_resume_fallback"])
        self.assertEqual(
            spec2["prompt"],
            "t001: 顺便看下内存曲线",
        )

    def test_close_backfills_missing_session_id_for_claude_pty(self):
        self.seed([self.thread("t002")])
        pane2 = self.fake._new_pane(self.proj)
        self.fake.add_agent("t002", status="idle", kind="claude", pane_id=pane2)
        self.team.update_board_thread("t002", {"cwd": self.proj, "machine": "local", "kind": "claude", "pane_id": pane2})
        claude_sid = str(uuid.uuid4())
        self.fake.pane_procs[pane2] = [{"name": "claude", "pid": 88002, "argv": ["claude", "--model", "opus"]}]
        sess_dir = os.path.join(self.team.CLAUDE_HOME, "sessions")
        os.makedirs(sess_dir, exist_ok=True)
        with open(os.path.join(sess_dir, "88002.json"), "w", encoding="utf-8") as f:
            json.dump({"pid": 88002, "sessionId": claude_sid, "cwd": self.proj}, f)
        self.quiet(self.team.thread_close, "t002")
        meta2 = self.store()["t002"]["meta"]
        self.assertEqual((meta2["session_id"], meta2["session_kind"], meta2["session_cwd"]),
                         (claude_sid, "claude", self.proj))

    def test_agy_headless_missing_local_session_falls_back_cleanly(self):
        os.makedirs(os.path.join(self.team.AGY_HOME, "conversations"), exist_ok=True)
        stale_cid = str(uuid.uuid4())
        self.seed([self.thread(meta={
            "cwd": self.proj, "machine": "local", "kind": "agy", "level": "deep",
            "session_id": stale_cid, "session_kind": "agy", "session_cwd": self.proj,
        })])
        out, err = self.quiet(self.team.thread_run, "t001", prompt="继续排查")
        self.assertIn("本地文件不存在", err)
        self.assertIn("已启动", out)
        spec = self.fake_agy.launched[-1]
        self.assertEqual(spec["resume_sid"], "")
        self.assertFalse(spec["allow_resume_fallback"])
        self.assertEqual(spec["prompt"], "t001: 继续排查")
        new_cid = self.store()["t001"]["meta"]["session_id"]
        self.assertNotEqual(new_cid, stale_cid)
        s2t = self.messages("t001")[-1]
        self.assertEqual((s2t["meta"]["resume"], s2t["meta"]["session_id"]), (False, ""))

    def test_fresh_replace_kind_change_and_cwd_change_open_new_session(self):
        proj2 = os.path.join(self.tmp.name, "proj2")
        os.makedirs(proj2)
        old_sid = str(uuid.uuid4())
        self._make_claude_session_file(old_sid)
        self.seed([self.thread(meta={
            "cwd": self.proj, "machine": "local", "kind": "claude", "level": "deep",
            "session_id": old_sid, "session_kind": "claude", "session_cwd": self.proj,
        })])
        self.fake.on_prompt = lambda n, t, f: f.agents[n].update(agent_status="working") if n != "super" else None

        code, out, err = self._run_main("run", "t001", "--fresh", "--prompt", "重头来")
        self.assertEqual(code, 0, err)
        self.assertIn("已启动", out)
        _, _, args = self.fake.started[-1]
        self.assertNotIn("--resume", args)
        self.assertIn("--session-id", args)
        sid_fresh = args[args.index("--session-id") + 1]
        self.assertNotEqual(sid_fresh, old_sid)
        self._make_claude_session_file(sid_fresh)
        self.quiet(self.team.thread_close, "t001")

        out_r, _ = self.quiet(self.team.thread_run, "t001", replace=True, prompt="replace 续接")
        self.assertIn("已续接", out_r)
        self.assertEqual(self.fake.started[-1][2][self.fake.started[-1][2].index("--resume") + 1], sid_fresh)
        self.assertEqual(self.fake.prompts[-1][1], "t001: replace 续接")
        sid_rep = self.store()["t001"]["meta"]["session_id"]
        self.assertEqual(sid_rep, sid_fresh)
        self.quiet(self.team.thread_close, "t001")

        out_cwd, _ = self.quiet(self.team.thread_run, "t001", cwd=proj2, prompt="切目录")
        self.assertIn("已启动", out_cwd)
        self.assertNotIn("--resume", self.fake.started[-1][2])
        meta_cwd = self.store()["t001"]["meta"]
        self.assertEqual(meta_cwd["session_cwd"], proj2)
        self.assertNotEqual(meta_cwd["session_id"], sid_rep)
        self._make_claude_session_file(meta_cwd["session_id"])
        self.quiet(self.team.thread_close, "t001")

        # Switching closed claude -> agy launches AGY headless fresh without PTY
        started_before = len(self.fake.started)
        out_k, _ = self.quiet(self.team.thread_run, "t001", kind="agy", prompt="换 agy")
        self.assertIn("已启动", out_k)
        self.assertEqual(len(self.fake.started), started_before)
        self.assertEqual(self.fake_agy.launched[-1]["resume_sid"], "")
        meta_k = self.store()["t001"]["meta"]
        self.assertEqual(meta_k["runner"], "agy-headless")
        self.assertEqual((meta_k["session_kind"], meta_k["session_cwd"]), ("agy", proj2))
        self.assertTrue(self.team.UUID_RE.match(meta_k["session_id"]))

    def test_claude_resume_failure_runtime_and_missing_file_fallback(self):
        stale_sid = str(uuid.uuid4())
        self._make_claude_session_file(stale_sid)
        self.seed([self.thread(meta={
            "cwd": self.proj, "machine": "local", "kind": "claude", "level": "deep",
            "session_id": stale_sid, "session_kind": "claude", "session_cwd": self.proj,
        })])

        def on_start_args(name, kind, pane, agent_args, fake):
            if "--resume" in agent_args:
                fake.pane_screens[pane] = f"No conversation found with session ID: {stale_sid}\n"
                raise self.team.HerdrError("start_failed", f"No conversation found with session ID: {stale_sid}")

        self.fake.on_start_args = on_start_args
        self.fake.on_prompt = lambda n, t, f: f.agents[n].update(agent_status="working") if n != "super" else None

        out, err = self.quiet(self.team.thread_run, "t001", prompt="继续上次修改")
        self.assertIn("降级为新会话", err)
        self.assertIn("已启动", out)
        self.assertEqual(len(self.fake.started), 2)
        self.assertIn("--resume", self.fake.started[0][2])
        self.assertIn("--session-id", self.fake.started[1][2])
        new_sid = self.fake.started[1][2][self.fake.started[1][2].index("--session-id") + 1]
        self.assertNotEqual(new_sid, stale_sid)
        self.assertEqual(len(self.fake.closed), 1)
        th_prompts = [p[1] for p in self.fake.prompts if p[0] == "t001"]
        self.assertEqual(th_prompts, ["t001: 继续上次修改"])
        self.assertEqual(self.store()["t001"]["meta"]["session_id"], new_sid)

        self.quiet(self.team.thread_close, "t001")
        self.fake.started.clear()
        self.fake.on_start_args = None
        out2, err2 = self.quiet(self.team.thread_run, "t001", prompt="再追问")
        self.assertIn("本地文件不存在", err2)
        self.assertIn("已启动", out2)
        self.assertEqual(len(self.fake.started), 1)
        self.assertIn("--session-id", self.fake.started[0][2])
        self.assertNotIn("--resume", self.fake.started[0][2])
        self.assertEqual(self.fake.prompts[-1][1], "t001: 再追问")

    def test_agy_headless_level_upgrade_downgrade_and_say_resume(self):
        agy_cid = str(uuid.uuid4())
        self._make_agy_conv(agy_cid, tid="t002", cwd=self.proj)
        self.seed([
            self.thread(tid="t002", meta={
                "cwd": self.proj, "machine": "local", "kind": "agy", "level": "fast",
                "model": "gemini-2.5-flash", "runner": "agy-headless", "run_state": "idle",
                "session_id": agy_cid, "session_kind": "agy", "session_cwd": self.proj,
            }),
        ])
        out_agy, _ = self.quiet(self.team.thread_run, "t002", level="deep", prompt="agy 升档 deep")
        self.assertIn("已续接", out_agy)
        spec_deep = self.fake_agy.launched[-1]
        self.assertEqual(spec_deep["resume_sid"], agy_cid)
        self.assertEqual(spec_deep["model"], "gemini-2.5-pro")
        head_t002 = "t002:"
        self.assertEqual(
            spec_deep["prompt"],
            f"{head_t002} agy 升档 deep",
        )
        self.assertNotIn("run_workflow", spec_deep["prompt"])

        # After finish, team say sends pure text with --resume (no Turn 1 header)
        self.fake_agy.mark_finished("t002")
        self.quiet(self.team.thread_say, "t002", "say 原文")
        self.assertEqual(self.fake_agy.launched[-1]["prompt"], "say 原文")
        self.assertEqual(self.fake_agy.launched[-1]["resume_sid"], agy_cid)

        # Running AGY deep -> fast stops old process, resumes with fast model & no run_workflow hint
        out_agy_fast, _ = self.quiet(self.team.thread_run, "t002", level="fast", prompt="agy 降档 fast")
        self.assertIn("已替换旧进程（level/model 变了）", out_agy_fast)
        self.assertIn("已续接", out_agy_fast)
        self.assertEqual(self.fake_agy.launched[-1]["prompt"], f"{head_t002} agy 降档 fast")
        self.assertNotIn("run_workflow", self.fake_agy.launched[-1]["prompt"])

    def test_live_pane_replace_and_model_effort_level_change_resume_same_cli(self):
        # 1) Claude 热窗无预设 session_id：在关旧窗前通过 _capture_live_session 捕获后 --resume 并保留自定义 model/effort
        live_sid = str(uuid.uuid4())
        self._make_claude_session_file(live_sid)
        sess_dir = os.path.join(self.team.CLAUDE_HOME, "sessions")
        os.makedirs(sess_dir, exist_ok=True)
        with open(os.path.join(sess_dir, "7101.json"), "w", encoding="utf-8") as f:
            json.dump({"sessionId": live_sid}, f)

        p0 = self.fake._new_pane("w1:p0")
        self.fake.pane_procs[p0] = [{"name": "claude", "pid": 7101, "argv": ["claude"]}]
        self.fake.agents["t001"] = {
            "name": "t001", "role": "worker-claude", "agent": "claude",
            "pane_id": p0, "cwd": self.proj, "agent_status": "idle",
        }
        self.seed([self.thread(meta={
            "cwd": self.proj, "machine": "local", "kind": "claude", "level": "deep",
            "model": "opus", "effort": "max", "pane": "t001", "pane_id": p0,
        })])
        self.fake.on_prompt = lambda n, t, f: f.agents[n].update(agent_status="working") if n != "super" else None

        out_m, _ = self.quiet(
            self.team.thread_run, "t001", model="custom-model", effort="low", prompt="切模型和档位"
        )
        self.assertIn("已替换旧 pane（model/effort 变了）", out_m)
        self.assertIn("已续接", out_m)
        self.assertEqual(self.fake.closed, [p0])
        args_m = self.fake.started[-1][2]
        self.assertEqual(args_m[args_m.index("--resume") + 1], live_sid)
        self.assertEqual(args_m[args_m.index("--model") + 1], "custom-model")
        self.assertEqual(args_m[args_m.index("--effort") + 1], "low")
        self.assertEqual(self.fake.prompts[-1][1], "t001: 切模型和档位")
        meta_m = self.store()["t001"]["meta"]
        self.assertEqual((meta_m["model"], meta_m["effort"], meta_m["session_id"]),
                         ("custom-model", "low", live_sid))

        # 2) 不传模型/档位继续追问：必须保留 custom-model/low，不能误判变化而关窗，且走纯原文 _thread_followup
        self.fake.agents["t001"]["agent_status"] = "idle"
        started_before = len(self.fake.started)
        out_keep, _ = self.quiet(self.team.thread_run, "t001", prompt="普通追问")
        self.assertIn("已在跑", out_keep)
        self.assertEqual(len(self.fake.started), started_before)
        self.assertEqual(len(self.fake.closed), 1)
        self.assertEqual(self.fake.prompts[-1][1], "t001: 普通追问")

        # 3) --effort "" 清空 effort：检测 effort 变化 -> 关旧窗 -> 以 --resume 重启且不传 --effort，按新 cfg 拼头部
        out_clr, _ = self.quiet(self.team.thread_run, "t001", effort="", prompt="清空 effort")
        self.assertIn("已替换旧 pane（effort 变了）", out_clr)
        self.assertIn("已续接", out_clr)
        args_clr = self.fake.started[-1][2]
        self.assertEqual(args_clr[args_clr.index("--resume") + 1], live_sid)
        self.assertEqual(args_clr[args_clr.index("--model") + 1], "custom-model")
        self.assertNotIn("--effort", args_clr)
        self.assertEqual(self.fake.prompts[-1][1], "t001: 清空 effort")
        self.assertNotIn("effort", self.store()["t001"]["meta"])

        # 4) 热窗 --replace 与 --level fast 切换：同 CLI 同目录都走 --resume 且按新 cfg 拼前缀
        out_rep, _ = self.quiet(self.team.thread_run, "t001", replace=True, prompt="热窗 replace")
        self.assertIn("已替换旧 pane（--replace）", out_rep)
        self.assertIn("已续接", out_rep)
        self.assertEqual(self.fake.prompts[-1][1], "t001: 热窗 replace")

        out_lvl, _ = self.quiet(self.team.thread_run, "t001", level="fast", prompt="降档 fast")
        self.assertIn("已替换旧 pane（level/model/effort 变了）", out_lvl)
        self.assertIn("已续接", out_lvl)
        args_lvl = self.fake.started[-1][2]
        self.assertEqual(args_lvl[args_lvl.index("--resume") + 1], live_sid)
        self.assertEqual(args_lvl[args_lvl.index("--model") + 1], "sonnet")
        self.assertEqual(args_lvl[args_lvl.index("--effort") + 1], "high")
        self.assertEqual(self.fake.prompts[-1][1], "t001: 降档 fast")

    def test_live_pane_cross_cli_cwd_machine_and_fresh_force_new_session(self):
        proj2 = os.path.join(self.tmp.name, "proj2")
        os.makedirs(proj2)
        self.fake.on_prompt = lambda n, t, f: f.agents[n].update(agent_status="working") if n != "super" else None

        def seed_live_claude(sid, cwd=self.proj, machine="local"):
            self._make_claude_session_file(sid)
            pane = self.fake._new_pane(f"w2:{sid[:4]}")
            self.fake.agents["t001"] = {
                "name": "t001", "role": "worker-claude", "agent": "claude",
                "pane_id": pane, "cwd": cwd, "agent_status": "idle",
            }
            self.seed([self.thread(meta={
                "cwd": cwd, "machine": machine, "kind": "claude", "level": "deep",
                "model": "opus", "effort": "max", "pane": "t001", "pane_id": pane,
                "session_id": sid, "session_kind": "claude", "session_cwd": cwd,
            })])

        # 1) 跨 CLI（claude PTY -> agy headless）：先关旧 Claude pane，再起 AGY headless（绝不开新 PTY）
        seed_live_claude(str(uuid.uuid4()))
        started_before = len(self.fake.started)
        out_cli, _ = self.quiet(self.team.thread_run, "t001", kind="agy", prompt="跨 CLI")
        self.assertIn("已替换旧 pane（kind", out_cli)
        self.assertIn("已启动", out_cli)
        self.assertEqual(len(self.fake.started), started_before)
        self.assertNotIn("t001", self.fake.agents)
        self.assertEqual(self.fake_agy.launched[-1]["resume_sid"], "")
        self.assertIn(self.header(), self.fake_agy.launched[-1]["prompt"])

        # 2) 反向跨 CLI（running agy headless -> claude PTY）：先停旧 AGY 进程，再起 Claude PTY
        agy_pid = self.store()["t001"]["meta"]["worker_pid"]
        out_back, _ = self.quiet(self.team.thread_run, "t001", kind="claude", prompt="切回 claude")
        self.assertIn("已替换旧进程（kind", out_back)
        self.assertIn("已启动", out_back)
        self.assertEqual(self.fake_agy.stopped[-1], ("t001", agy_pid))
        self.assertEqual(self.fake.started[-1][1], "claude")
        self.assertNotIn("--resume", self.fake.started[-1][2])
        meta_back = self.store()["t001"]["meta"]
        self.assertEqual(meta_back["runner"], "claude-pty")
        self.assertNotIn("worker_pid", meta_back)
        self.assertNotIn("run_id", meta_back)

        # 3) 换 cwd
        seed_live_claude(str(uuid.uuid4()))
        out_cwd, _ = self.quiet(self.team.thread_run, "t001", cwd=proj2, prompt="换目录")
        self.assertIn("已替换旧 pane（cwd 变了）", out_cwd)
        self.assertIn("已启动", out_cwd)
        self.assertNotIn("--resume", self.fake.started[-1][2])
        self.assertIn(self.header(), self.fake.prompts[-1][1])

        # 4) 换 machine
        seed_live_claude(str(uuid.uuid4()))
        out_mch, _ = self.quiet(self.team.thread_run, "t001", machine="buildbox", prompt="换主机")
        self.assertIn("已替换旧 pane（machine 变了）", out_mch)
        self.assertIn("已启动", out_mch)
        self.assertNotIn("--resume", self.fake.started[-1][2])
        self.assertIn(f"远端：buildbox:{self.proj}", self.fake.prompts[-1][1])
        self.assertNotIn("产出目录：", self.fake.prompts[-1][1])

        # 5) 显式 --fresh
        sid_old = str(uuid.uuid4())
        seed_live_claude(sid_old)
        out_fr, _ = self.quiet(self.team.thread_run, "t001", fresh=True, prompt="强制重开")
        self.assertIn("已替换旧 pane（--fresh）", out_fr)
        self.assertIn("已启动", out_fr)
        args_fr = self.fake.started[-1][2]
        self.assertNotIn("--resume", args_fr)
        self.assertNotEqual(args_fr[args_fr.index("--session-id") + 1], sid_old)
        self.assertIn(self.header(), self.fake.prompts[-1][1])


class TestSuperUp(TeamTestBase):
    """team up：Super 只跑 agy，默认续回上次的会话，续不上就新开；--fresh 直接新开。"""

    def setUp(self):
        super().setUp()
        t = self.team
        del self.fake.agents["super"]
        self.pane = self.fake._new_pane(self.super)
        self.locks = {}
        self.next_pid = 5000
        self._orig_fds = t._proc_fd_targets
        t._proc_fd_targets = lambda pid: (
            [("9", f"{t.AGY_HOME}/presence/{self.locks[pid]}.lock")] if pid in self.locks else [])
        self._pane_env = os.environ.pop("HERDR_PANE_ID", None)
        self.fresh_ids = []
        self.fake.on_start_args = self._on_start

    def tearDown(self):
        self.team._proc_fd_targets = self._orig_fds
        if self._pane_env is not None:
            os.environ["HERDR_PANE_ID"] = self._pane_env
        super().tearDown()

    def _on_start(self, name, kind, pane, args, fake):
        self.next_pid += 1
        fake.pane_procs[pane] = [{"name": kind, "pid": self.next_pid, "argv": [kind, *args]}]
        if kind == "claude":
            if "--resume" in args:
                sid = args[args.index("--resume") + 1]
            elif "--session-id" in args:
                sid = args[args.index("--session-id") + 1]
            else:
                sid = str(uuid.uuid4())
                self.fresh_ids.append(sid)
            self._write_claude_pid_session(self.next_pid, sid)
        else:
            if "--resume" in args:
                self.locks[self.next_pid] = args[args.index("--resume") + 1]
            else:
                sid = str(uuid.uuid4())
                self.fresh_ids.append(sid)
                self.locks[self.next_pid] = sid

    def _write_claude_pid_session(self, pid, sid):
        sess_dir = os.path.join(self.team.CLAUDE_HOME, "sessions")
        os.makedirs(sess_dir, exist_ok=True)
        with open(os.path.join(sess_dir, f"{pid}.json"), "w", encoding="utf-8") as f:
            json.dump({"sessionId": sid}, f)

    def claude_conv(self, sid):
        proj_dir = os.path.join(self.team.CLAUDE_HOME, "projects", "super-proj")
        os.makedirs(proj_dir, exist_ok=True)
        path = os.path.join(proj_dir, f"{sid}.jsonl")
        with open(path, "w", encoding="utf-8") as f:
            f.write('{"type":"user","message":{"role":"user","content":"hi"}}\n')
        return path

    def conv(self, sid):
        d = os.path.join(self.team.AGY_HOME, "conversations")
        os.makedirs(d, exist_ok=True)
        with open(os.path.join(d, f"{sid}.db"), "wb") as f:
            f.write(b"fake")

    def record(self):
        path = os.path.join(self.super, "state", "super-session.json")
        if not os.path.exists(path):
            return None
        with open(path, encoding="utf-8") as f:
            return json.load(f)

    def run_super(self, name="super", sid=None, kind="agy", argv=None):
        pane = self.fake._new_pane(self.super)
        self.fake.add_agent(name, pane_id=pane, kind=kind)
        self.next_pid += 1
        self.fake.pane_procs[pane] = [{"name": kind, "pid": self.next_pid, "argv": argv or [kind]}]
        if sid:
            if kind == "claude":
                self._write_claude_pid_session(self.next_pid, sid)
            else:
                self.locks[self.next_pid] = sid
        return pane, self.next_pid

    def main(self, *argv):
        return TestThreadAutoResume._run_main(self, *argv)

    def test_codex_super_main_rollout_and_explicit_resume(self):
        t = self.team
        main, child, resumed = (str(uuid.uuid4()) for _ in range(3))
        files = []
        for sid in (child, main):
            path = os.path.join(self.super, f"rollout-2026-12-12-{sid}.jsonl")
            with open(path, "w") as stream:
                source = {"subagent": {}} if sid == child else "cli"
                json.dump({"type": "session_meta", "payload": {"id": sid, "source": source}}, stream)
            files.append(("9", path))
        t._proc_fd_targets = lambda pid: files
        proc = {"name": "codex", "pid": 123, "argv": ["codex"]}
        self.fake.pane_procs[self.pane] = [proc]
        self.assertEqual(t.capture_super_session(self.pane, kind="codex"), main)
        proc["argv"] = ["codex", "resume", resumed]
        self.assertEqual(t.capture_super_session(self.pane, kind="codex"), resumed)
        self.assertFalse(any(arg.startswith("notify=") for arg in t._profile("super-codex")[2]))

    def test_super_profiles_support_agy_and_claude_and_reject_invalid_kind(self):
        t = self.team
        kind, model, agy_args = t._profile("super")
        self.assertEqual((kind, model), ("agy", "gemini-2.5-pro"))
        self.assertEqual(agy_args[0], "--dangerously-skip-permissions")
        with open(agy_args[agy_args.index("--settings") + 1], encoding="utf-8") as fh:
            statusline = json.load(fh)["statusLine"]
        self.assertTrue(statusline["enabled"])
        self.assertIn("scripts/super-statusline.py", statusline["command"])
        self.assertTrue(os.path.isfile(os.path.join(self.super, "AGENTS.md")))
        with open(os.path.join(self.super, ".agents", "hooks.json"), encoding="utf-8") as fh:
            self.assertIn("super-no-ask-question", json.load(fh))
        self.assertEqual(t._profile("super-agy"), (kind, model, agy_args))
        ckind, cmodel, cargs = t._profile("super-claude")
        self.assertEqual((ckind, cmodel), ("claude", "opus"))
        self.assertIn("--permission-mode", cargs)
        self.assertEqual(cargs[cargs.index("--permission-mode") + 1], "bypassPermissions")
        self.assertIn("--disallowedTools", cargs)
        dis_idx = cargs.index("--disallowedTools")
        self.assertEqual(cargs[dis_idx + 1], "AskUserQuestion,EnterPlanMode")
        self.assertTrue(cargs[dis_idx + 2].startswith("-"))
        self.assertNotIn("--append-system-prompt-file", cargs)
        hooks_path = cargs[cargs.index("--settings") + 1]
        self.assertTrue(hooks_path.endswith(os.path.join("jobs", "claude-super-status-settings.json")))
        with open(hooks_path, encoding="utf-8") as fh:
            settings = json.load(fh)
        self.assertIn("Stop", settings["hooks"])
        self.assertIn("scripts/super-statusline.py", settings["statusLine"]["command"])
        self.assertNotIn("--add-dir", cargs)
        self.assertEqual(t._profile("super", kind="claude"), (ckind, cmodel, cargs))
        wkind, _, wargs = t._profile("worker-claude")
        self.assertEqual(wkind, "claude")
        self.assertEqual(wargs[wargs.index("--disallowedTools") + 1], "AskUserQuestion,EnterPlanMode")
        self.assertNotIn("--append-system-prompt-file", wargs)
        self.assertNotIn("--add-dir", wargs)
        self.assertTrue(wargs[wargs.index("--settings") + 1].endswith(os.path.join("jobs", "claude-hooks.json")))
        wagy_kind, _, wagy_args = t._profile("worker")
        self.assertEqual((wagy_kind, wagy_args), ("agy", ["--dangerously-skip-permissions"]))
        self.assertFalse(os.path.exists(os.path.join(self.super, "jobs", "rendered", "roles", "worker")))

        code, _, err = self.main("up", "--kind", "bogus")
        self.assertEqual(code, 2)
        self.assertIn("--kind", err)
        self.assertEqual(self.fake.started, [])

    def test_switch_repairs_disabled_default_and_never_resumes_foreign_cli(self):
        with open(os.path.join(self.super, "super.json"), "w") as f:
            json.dump({"disabled_kinds": ["agy"], "super": {"kind": "agy"}, "keep": 42}, f)
        os.makedirs(os.path.dirname(self.team._super_session_path()), exist_ok=True)
        with open(self.team._super_session_path(), "w") as f:
            json.dump({"kind": "retired", "session_id": str(uuid.uuid4())}, f)
        code, out, err = self.main("switch", "--kind", "claude", "--json")
        self.assertEqual(code, 0, err)
        self.assertTrue(json.loads(out)["forced_fresh"])
        self.assertNotIn("--resume", self.fake.started[-1][-1])
        with open(os.path.join(self.super, "super.json")) as f:
            cfg = json.load(f)
        self.assertEqual(cfg["super"]["kind"], "claude")
        self.assertEqual(cfg["disabled_kinds"], ["agy"])
        self.assertEqual(cfg["keep"], 42)
        with open(os.path.join(self.super, "AGENTS.md")) as f:
            self.assertIn("Super 默认 claude", f.read())

    def test_up_claude_launches_with_super_hooks_model_effort_and_saves_session(self):
        code, out, err = self.main("up", "--kind", "claude", "--model", "opus", "--effort", "max", "--json")
        self.assertEqual(code, 0, err)
        payload = json.loads(out)
        self.assertTrue(payload["ok"])
        self.assertEqual(payload["action"], "started")
        self.assertFalse(payload["forced_fresh"])
        self.assertTrue(payload["fresh"])
        self.assertFalse(payload["resumed"])
        self.assertEqual(payload["current"]["kind"], "claude")
        self.assertEqual(payload["current"]["model"], "opus")
        self.assertEqual(payload["current"]["effort"], "max")
        self.assertTrue(self.team.UUID_RE.match(payload["current"]["session_id"]))

        name, kind, args = self.fake.started[-1]
        self.assertEqual((name, kind), ("super", "claude"))
        self.assertEqual(args[args.index("--model") + 1], "opus")
        self.assertEqual(args[args.index("--effort") + 1], "max")
        self.assertEqual(args[args.index("--permission-mode") + 1], "bypassPermissions")
        self.assertEqual(args[args.index("--disallowedTools") + 1], "AskUserQuestion,EnterPlanMode")
        self.assertNotIn("--append-system-prompt-file", args)
        self.assertNotIn("--add-dir", args)
        self.assertTrue(os.path.isfile(os.path.join(self.super, "AGENTS.md")))
        self.assertTrue(args[args.index("--settings") + 1].endswith(
            os.path.join("jobs", "claude-super-status-settings.json")))
        self.assertNotIn("--resume", args)

        rec = self.record()
        self.assertEqual(rec["kind"], "claude")
        self.assertEqual(rec["model"], "opus")
        self.assertEqual(rec["effort"], "max")
        self.assertEqual(rec["session_id"], rec["conversation_id"])
        self.assertEqual(rec["session_id"], payload["current"]["session_id"])

        # super.json runtime config persisted
        with open(os.path.join(self.super, "super.json"), encoding="utf-8") as fh:
            scfg = json.load(fh)["super"]
        self.assertEqual((scfg["kind"], scfg["model"], scfg["effort"]), ("claude", "opus", "max"))

        # Running `team up --json` while alive without --replace returns already_running
        code2, out2, err2 = self.main("up", "--json")
        self.assertEqual(code2, 0, err2)
        p2 = json.loads(out2)
        self.assertTrue(p2["ok"])
        self.assertEqual(p2["action"], "already_running")
        self.assertEqual(p2["current"]["kind"], "claude")
        self.assertEqual(p2["current"]["model"], "opus")
        self.assertEqual(p2["current"]["effort"], "max")
        self.assertEqual(len(self.fake.started), 1)

    def test_replace_same_cli_resumes_and_cross_cli_forces_fresh(self):
        # 1) Start live agy Super with session sid_agy
        sid_agy = str(uuid.uuid4())
        self.conv(sid_agy)
        pane_agy1, _ = self.run_super(
            sid=sid_agy, kind="agy", argv=["agy", "--model", "gemini-2.5-pro", "--effort", "high"]
        )
        self.team.write_super_session(sid_agy, pane_agy1, via="up", kind="agy", model="gemini-2.5-pro", effort="high")

        # 2) Same-CLI replace (agy -> agy model change + clear effort via --effort "") captures & resumes!
        code, out, err = self.main(
            "up", "--replace", "--kind", "agy", "--model", "gemini-2.5-flash", "--effort", "", "--json"
        )
        self.assertEqual(code, 0, err)
        res1 = json.loads(out)
        self.assertTrue(res1["ok"])
        self.assertEqual(res1["action"], "switched")
        self.assertFalse(res1["forced_fresh"])
        self.assertFalse(res1["fresh"])
        self.assertTrue(res1["resumed"])
        self.assertEqual(res1["previous"]["kind"], "agy")
        self.assertEqual(res1["previous"]["session_id"], sid_agy)
        self.assertEqual(res1["current"]["kind"], "agy")
        self.assertEqual(res1["current"]["model"], "gemini-2.5-flash")
        self.assertEqual(res1["current"]["effort"], "")
        self.assertEqual(res1["current"]["session_id"], sid_agy)
        self.assertIn(pane_agy1, self.fake.closed)
        _, kind1, args1 = self.fake.started[-1]
        self.assertEqual(kind1, "agy")
        self.assertEqual(args1[args1.index("--model") + 1], "gemini-2.5-flash")
        self.assertNotIn("--effort", args1)
        self.assertEqual(args1[args1.index("--resume") + 1], sid_agy)

        # 3) Cross-CLI switch (agy -> claude via `team switch` alias) FORCES fresh, NEVER passes --resume!
        pane_agy2 = res1["current"]["pane_id"]
        code, out, err = self.main(
            "switch", "--kind", "claude", "--model", "opus", "--effort", "max", "--json"
        )
        self.assertEqual(code, 0, err)
        res2 = json.loads(out)
        self.assertTrue(res2["ok"])
        self.assertEqual(res2["action"], "switched")
        self.assertTrue(res2["forced_fresh"])
        self.assertTrue(res2["fresh"])
        self.assertFalse(res2["resumed"])
        self.assertEqual(res2["previous"]["kind"], "agy")
        self.assertEqual(res2["previous"]["pane_id"], pane_agy2)
        self.assertEqual(res2["previous"]["session_id"], sid_agy)
        self.assertEqual(res2["current"]["kind"], "claude")
        self.assertEqual(res2["current"]["model"], "opus")
        self.assertEqual(res2["current"]["effort"], "max")
        sid_claude = res2["current"]["session_id"]
        self.assertNotEqual(sid_claude, sid_agy)
        _, kind2, args2 = self.fake.started[-1]
        self.assertEqual(kind2, "claude")
        self.assertNotIn("--resume", args2)
        self.assertEqual(args2[args2.index("--model") + 1], "opus")
        self.assertEqual(args2[args2.index("--effort") + 1], "max")
        self.assertEqual(self.record()["kind"], "claude")
        self.assertEqual(self.record()["session_id"], sid_claude)

        # 4) Same-CLI replace (claude -> claude model/effort change) captures & resumes!
        self.claude_conv(sid_claude)
        code, out, err = self.main(
            "up", "--replace", "--kind", "claude", "--model", "sonnet", "--effort", "high", "--json"
        )
        self.assertEqual(code, 0, err)
        res3 = json.loads(out)
        self.assertTrue(res3["ok"])
        self.assertEqual(res3["action"], "switched")
        self.assertFalse(res3["forced_fresh"])
        self.assertFalse(res3["fresh"])
        self.assertTrue(res3["resumed"])
        self.assertEqual(res3["previous"]["kind"], "claude")
        self.assertEqual(res3["previous"]["session_id"], sid_claude)
        self.assertEqual(res3["current"]["kind"], "claude")
        self.assertEqual(res3["current"]["model"], "sonnet")
        self.assertEqual(res3["current"]["effort"], "high")
        self.assertEqual(res3["current"]["session_id"], sid_claude)
        _, kind3, args3 = self.fake.started[-1]
        self.assertEqual(kind3, "claude")
        self.assertEqual(args3[args3.index("--resume") + 1], sid_claude)
        self.assertEqual(args3[args3.index("--model") + 1], "sonnet")
        self.assertEqual(args3[args3.index("--effort") + 1], "high")

        # 5) Cross-CLI switch back (claude -> agy) FORCES fresh, NEVER passes --resume!
        code, out, err = self.main("up", "--replace", "--kind", "agy", "--model", "gemini-2.5-pro", "--json")
        self.assertEqual(code, 0, err)
        res4 = json.loads(out)
        self.assertTrue(res4["ok"])
        self.assertEqual(res4["action"], "switched")
        self.assertTrue(res4["forced_fresh"])
        self.assertTrue(res4["fresh"])
        self.assertFalse(res4["resumed"])
        self.assertEqual(res4["previous"]["kind"], "claude")
        self.assertEqual(res4["previous"]["session_id"], sid_claude)
        self.assertEqual(res4["current"]["kind"], "agy")
        self.assertEqual(res4["current"]["model"], "gemini-2.5-pro")
        self.assertNotEqual(res4["current"]["session_id"], sid_claude)
        _, kind4, args4 = self.fake.started[-1]
        self.assertEqual(kind4, "agy")
        self.assertNotIn("--resume", args4)
        self.assertEqual(self.record()["kind"], "agy")

    def test_offline_cross_cli_and_legacy_session_file_compat(self):
        # Legacy super-session.json with only conversation_id (no session_id / kind)
        legacy_sid = str(uuid.uuid4())
        sess_path = os.path.join(self.super, "state", "super-session.json")
        os.makedirs(os.path.dirname(sess_path), exist_ok=True)
        with open(sess_path, "w", encoding="utf-8") as fh:
            json.dump({"conversation_id": legacy_sid, "pane_id": "w9:p1", "via": "up", "at": "2026-11-27 10:00"}, fh)

        info = self.team.read_super_session_info()
        self.assertEqual(info["session_id"], legacy_sid)
        self.assertEqual(info["conversation_id"], legacy_sid)
        self.assertEqual(info["kind"], "agy")
        self.assertEqual(self.team.read_super_session(), legacy_sid)

        # Offline cross-CLI start (saved legacy agy -> target claude) forces fresh & never passes --resume
        code, out, err = self.main("up", "--kind", "claude", "--model", "sonnet", "--json")
        self.assertEqual(code, 0, err)
        res = json.loads(out)
        self.assertTrue(res["ok"])
        self.assertEqual(res["action"], "switched")
        self.assertTrue(res["forced_fresh"])
        self.assertTrue(res["fresh"])
        self.assertFalse(res["resumed"])
        self.assertEqual(res["previous"]["kind"], "agy")
        self.assertEqual(res["previous"]["session_id"], legacy_sid)
        self.assertEqual(res["current"]["kind"], "claude")
        self.assertNotIn("--resume", self.fake.started[-1][2])

        # watch and down also capture Claude Super session cleanly
        claude_sid2 = str(uuid.uuid4())
        live_pane = res["current"]["pane_id"]
        live_pid = self.fake.pane_procs[live_pane][0]["pid"]
        self._write_claude_pid_session(live_pid, claude_sid2)
        out_w, _ = self.quiet(self.team.watch)
        self.assertIn("巡检正常", out_w)
        self.assertEqual((self.record()["session_id"], self.record()["kind"], self.record()["via"]),
                         (claude_sid2, "claude", "watch"))
        out_d, _ = self.quiet(self.team.down, ["super"])
        self.assertIn("已关闭 super", out_d)
        self.assertEqual(self.record()["kind"], "claude")

    def test_claude_same_cli_replace_resume_failure_and_explicit_fresh(self):
        # 1) Live Claude Super with --replace --fresh -> forced_fresh=False, fresh=True, resumed=False, no --resume
        sid1 = str(uuid.uuid4())
        self.claude_conv(sid1)
        self.run_super(sid=sid1, kind="claude", argv=["claude", "--model", "opus", "--effort", "max"])
        self.team.write_super_session(sid1, via="up", kind="claude", model="opus", effort="max")

        code, out, err = self.main("up", "--replace", "--fresh", "--kind", "claude", "--model", "sonnet", "--json")
        self.assertEqual(code, 0, err)
        res = json.loads(out)
        self.assertTrue(res["ok"])
        self.assertFalse(res["forced_fresh"])
        self.assertTrue(res["fresh"])
        self.assertFalse(res["resumed"])
        self.assertNotIn("--resume", self.fake.started[-1][2])
        sid2 = res["current"]["session_id"]
        self.assertNotEqual(sid2, sid1)

        # 2) Claude same-CLI --replace when --resume fails falls back cleanly to fresh
        self.claude_conv(sid2)
        def fail_resume_once(name, kind, pane, args, fake):
            if "--resume" in args:
                fake.pane_screens[pane] = f"No conversation found with session ID: {sid2}\n"
                raise self.team.HerdrError("start_failed", "session not found")
            self._on_start(name, kind, pane, args, fake)

        self.fake.on_start_args = fail_resume_once
        self.fake.started.clear()
        code2, out2, err2 = self.main("up", "--replace", "--kind", "claude", "--model", "opus", "--json")
        self.assertEqual(code2, 0, err2)
        self.assertIn("改为新开会话", err2)
        res2 = json.loads(out2)
        self.assertTrue(res2["ok"])
        self.assertFalse(res2["forced_fresh"])
        self.assertTrue(res2["fresh"])
        self.assertFalse(res2["resumed"])
        self.assertEqual([("--resume" in a) for _, _, a in self.fake.started], [True, False])
        self.assertNotEqual(res2["current"]["session_id"], sid2)

    def test_up_resumes_the_recorded_session(self):
        sid = str(uuid.uuid4())
        self.conv(sid)
        self.team.write_super_session(sid, via="test")
        out, err = self.quiet(self.team.up)
        self.assertIn(f"Super 已续回上次会话 {sid[:8]}", out, err)
        name, kind, args = self.fake.started[-1]
        self.assertEqual((name, kind), ("super", "agy"))
        self.assertEqual(args, ["--model", "gemini-2.5-pro", "--dangerously-skip-permissions",
                                "--settings", os.path.join(self.super, "jobs", "agy-super-status-settings.json"),
                                "--resume", sid])
        self.assertEqual(self.fake.agents["super"]["pane_id"], self.pane)
        self.assertEqual(self.fake.closed, [])
        self.assertEqual((self.record()["conversation_id"], self.record()["via"]), (sid, "up"))

    def test_up_starts_fresh_without_a_record_with_a_lost_one_and_with_fresh(self):
        os.makedirs(os.path.join(self.team.AGY_HOME, "conversations"))
        out, err = self.quiet(self.team.up)
        self.assertIn("Super 就位（新会话", out, err)
        self.assertNotIn("--resume", self.fake.started[-1][2])
        first = self.fresh_ids[-1]
        self.assertEqual(self.record()["conversation_id"], first)
        self.quiet(self.team.close_pane_by_name, "super")
        self.pane = self.fake._new_pane(self.super)
        out, err = self.quiet(self.team.up)
        self.assertIn(f"上次的 Super 会话 {first[:8]} 本地已不在", err)
        self.assertNotIn("--resume", self.fake.started[-1][2])
        second = self.fresh_ids[-1]
        self.assertEqual(self.record()["conversation_id"], second)
        self.conv(second)
        self.quiet(self.team.close_pane_by_name, "super")
        self.pane = self.fake._new_pane(self.super)
        code, out, err = self.main("up", "--fresh")
        self.assertEqual(code, 0, err)
        self.assertIn("新会话", out)
        self.assertNotIn("--resume", self.fake.started[-1][2])
        self.assertEqual(self.record()["conversation_id"], self.fresh_ids[-1])
        self.assertNotEqual(self.fresh_ids[-1], second)
        self.quiet(self.team.close_pane_by_name, "super")
        self.pane = self.fake._new_pane(self.super)
        self.fake.on_start_args = lambda *a: None
        code, out, err = self.main("up", "--fresh")
        self.assertEqual(code, 0, err)
        self.assertIsNone(self.record())

    def test_up_falls_back_to_a_new_session_when_resume_fails(self):
        for case in ("exits", "other-session", "exits-uncaptured"):
            with self.subTest(case=case):
                for n in list(self.fake.agents):
                    self.quiet(self.team.close_pane_by_name, n)
                self.fake.started.clear()
                self.fake.closed.clear()
                for p in [p for p, v in self.fake.panes.items() if v["cwd"] == self.super]:
                    self.fake.panes.pop(p)
                self.pane = self.fake._new_pane(self.super)
                sid = str(uuid.uuid4())
                self.conv(sid)
                self.team.write_super_session(sid, via="test")

                def on_start(name, kind, pane, args, fake, case=case, sid=sid):
                    if "--resume" in args and case.startswith("exits"):
                        fake.pane_screens[pane] = f"No conversation found with session ID: {sid}\n"
                        raise self.team.HerdrError("start_failed", "agent exited")
                    self._on_start(name, kind, pane, args, fake)
                    if "--resume" in args:
                        self.locks[self.next_pid] = str(uuid.uuid4())
                    elif case == "exits-uncaptured":
                        del self.locks[self.next_pid]

                self.fake.on_start_args = on_start
                out, err = self.quiet(self.team.up)
                self.assertIn(f"续接上次的 Super 会话 {sid[:8]} 失败", err)
                self.assertIn("改为新开会话", err)
                self.assertIn("Super 就位（新会话", out)
                self.assertEqual([("--resume" in a) for _, _, a in self.fake.started], [True, False])
                self.assertEqual(self.fake.closed, [self.pane])
                self.assertNotEqual(self.fake.agents["super"]["pane_id"], self.pane)
                if case == "exits-uncaptured":
                    self.assertIsNone(self.record())
                else:
                    self.assertEqual(self.record()["conversation_id"], self.fresh_ids[-1])

    def test_up_picks_a_pane_in_the_super_workspace(self):
        t = self.team
        self.fake.panes.pop(self.pane)
        self.quiet(t.up)
        pane = self.fake.agents["super"]["pane_id"]
        self.assertNotIn(pane, ("w9:p1", self.pane))
        self.assertEqual(self.fake.panes[pane]["cwd"], self.super)
        self.assertTrue(any(c[:2] == ("tab", "create") for c in self.fake.calls))
        self.quiet(t.close_pane_by_name, "super")
        self.fake.workspaces = []
        self.quiet(t.up)
        self.assertTrue(any(c[:2] == ("workspace", "create") for c in self.fake.calls))
        self.assertEqual(self.fake.panes[self.fake.agents["super"]["pane_id"]]["cwd"], self.super)

    def test_garbage_records_are_ignored(self):
        t = self.team
        path = os.path.join(self.super, "state", "super-session.json")
        os.makedirs(os.path.dirname(path), exist_ok=True)
        sid = str(uuid.uuid4())
        for body, want in (("{", None), ("[]", None), ('{"conversation_id": "../../etc/passwd"}', None),
                           ('{"conversation_id": "%s --dangerously"}' % sid, None),
                           ('{"conversation_id": " %s "}' % sid.upper(), sid)):
            with open(path, "w", encoding="utf-8") as f:
                f.write(body)
            self.assertEqual(t.read_super_session(), want, body)
        with open(path, "w", encoding="utf-8") as f:
            f.write('{"conversation_id": "../../etc/passwd"}')
        out, err = self.quiet(t.up)
        self.assertNotIn("--resume", self.fake.started[-1][2], err)
        self.assertEqual(self.record()["conversation_id"], self.fresh_ids[-1])

    def test_new_session_is_captured_once_agy_creates_it(self):
        t = self.team
        calls = {}

        def fds(pid):
            calls[pid] = calls.get(pid, 0) + 1
            if pid not in self.locks or calls[pid] < 3:
                return []
            return [("9", f"{t.AGY_HOME}/presence/{self.locks[pid]}.lock")]

        t._proc_fd_targets = fds
        t.SESSION_CAPTURE_WAIT = 2.0
        out, err = self.quiet(t.up)
        self.assertIn(f"Super 就位（新会话 {self.fresh_ids[-1][:8]}", out, err)
        self.assertEqual(self.record()["conversation_id"], self.fresh_ids[-1])

    def test_up_with_super_running_only_records_its_session(self):
        sid = str(uuid.uuid4())
        pane, _ = self.run_super(sid=sid)
        out, _ = self.quiet(self.team.up)
        self.assertIn(f"super 已在 {pane}（会话 {sid[:8]}）", out)
        self.assertEqual(self.fake.started, [])
        self.assertEqual((self.record()["conversation_id"], self.record()["via"]), (sid, "up"))
        out, _ = self.quiet(self.team.up, fresh=True)
        self.assertIn("--fresh 只在新起 Super 时生效", out)
        self.assertEqual(self.fake.started, [])
        self.assertEqual(self.record()["conversation_id"], sid)

    def test_watch_and_down_keep_the_record_current(self):
        sid1, sid2 = str(uuid.uuid4()), str(uuid.uuid4())
        pane, pid = self.run_super(sid=sid1)
        with open(self.team.REGISTRY, "w", encoding="utf-8") as f:
            f.write(json.dumps({"name": "super", "pane_id": pane}) + "\n")
        out, _ = self.quiet(self.team.watch)
        self.assertIn("巡检正常", out)
        self.assertEqual((self.record()["conversation_id"], self.record()["via"]), (sid1, "watch"))
        self.locks[pid] = sid2
        out, _ = self.quiet(self.team.down, ["super"])
        self.assertIn("已关闭 super", out)
        self.assertEqual((self.record()["conversation_id"], self.record()["via"]), (sid2, "down"))
        self.conv(sid2)
        out, err = self.quiet(self.team.up)
        self.assertIn(f"Super 已续回上次会话 {sid2[:8]}", out, err)
        self.assertIn(sid2, self.fake.started[-1][2])

    def test_up_inside_the_super_pane_execs_agy_resuming_and_adopt_records_it(self):
        t = self.team
        sid = str(uuid.uuid4())
        self.conv(sid)
        t.write_super_session(sid, via="test")
        os.environ["HERDR_PANE_ID"] = self.pane

        class Execd(Exception):
            pass

        try:
            with mock.patch.object(t.os, "execvp", side_effect=Execd) as execvp, \
                    mock.patch.object(t.subprocess, "Popen") as popen, \
                    mock.patch.object(t.os, "chdir") as chdir:
                with self.assertRaises(Execd):
                    self.quiet(t.up)
        finally:
            os.environ.pop("HERDR_PANE_ID", None)
        chdir.assert_called_once_with(self.super)
        execvp.assert_called_once_with("agy", ["agy", "--model", "gemini-2.5-pro", "--dangerously-skip-permissions",
                                               "--settings", os.path.join(self.super, "jobs", "agy-super-status-settings.json"),
                                               "--resume", sid])
        self.assertEqual(popen.call_args[0][0][-2:], ["_adopt", self.pane])
        self.fake.agents[self.pane] = {"name": "", "agent": "agy", "agent_status": "idle", "pane_id": self.pane,
                                       "interactive_ready": True, "state_change_seq": 1, "screen": IDLE_EMPTY}
        self.next_pid += 1
        self.fake.pane_procs[self.pane] = [{"name": "agy", "pid": self.next_pid, "argv": ["agy", "--resume", sid]}]
        self.locks[self.next_pid] = sid
        os.remove(os.path.join(self.super, "state", "super-session.json"))
        with mock.patch.object(t.time, "sleep"):
            code, _, err = self.main("_adopt", self.pane, "agy")
        self.assertEqual(code, 0, err)
        self.assertIn("super", self.fake.agents)
        with open(t.REGISTRY, encoding="utf-8") as f:
            reg = [json.loads(l) for l in f if l.strip()]
        self.assertEqual((reg[-1]["name"], reg[-1]["role"], reg[-1]["pane_id"]), ("super", "super", self.pane))
        self.assertEqual((self.record()["conversation_id"], self.record()["via"]), (sid, "adopt"))

    def test_ls_lists_jobs_agy_headless_workers_and_skips_other_json(self):
        t = self.team
        t.JOBS = os.path.join(self.super, "jobs")
        os.makedirs(t.JOBS, exist_ok=True)
        with open(os.path.join(t.JOBS, "alpha.json"), "w", encoding="utf-8") as f:
            json.dump({"name": "alpha", "status": "SUCCESS", "turns": 2, "model": "m", "cwd": "/x"}, f)
        with open(os.path.join(t.JOBS, "trajectory-sync-state.json"), "w", encoding="utf-8") as f:
            json.dump({"version": 1, "conversations": {}, "seen": []}, f)
        with open(os.path.join(t.JOBS, "broken.json"), "w", encoding="utf-8") as f:
            f.write("{")
        self.seed([
            self.thread("t011", meta={
                "runner": "agy-headless", "kind": "agy", "run_state": "working",
                "worker_pid": 41511, "model": "gemini-2.5-pro", "cwd": self.proj,
            }),
            self.thread("t012", meta={
                "runner": "agy-headless", "kind": "agy", "run_state": "idle",
                "model": "gemini-2.5-flash", "cwd": self.proj,
            }),
        ])
        self.fake_agy.alive_pids[41511] = "t011"
        self.run_super(sid=str(uuid.uuid4()))
        out, _ = self.quiet(t.ls)
        self.assertRegex(out, r"(?m)^alpha\s+job\s+SUCCESS")
        self.assertRegex(out, rf"(?m)^t011\s+agy-p\s+working\s+pid=41511\s+gemini-2\.5-pro\s+{re.escape(self.proj)}")
        self.assertNotIn("t012", out)  # finished & exited headless worker is not cluttering ls
        self.assertNotIn("trajectory", out)
        self.assertNotIn("broken", out)
        self.assertRegex(out, r"(?m)^super\s+agy")


class TestTeamInitAndContext(TeamTestBase):
    def main(self, *argv):
        return TestThreadAutoResume._run_main(self, *argv)

    def test_init_cli_explicit_dir_idempotent_and_no_herdr_needed(self):
        # Ensure team init never touches herdr
        def fail_herdr(*args):
            raise AssertionError(f"herdr should not be called by team init: {args}")

        self.team.herdr = fail_herdr
        target = os.path.join(self.tmp.name, "new-workspace")
        code, out, err = self.main("init", target)
        self.assertEqual(code, 0, err)
        self.assertIn(f"Workspace: {target}", out)
        self.assertIn("[create file] super.json", out)
        self.assertIn("[create file] .gitignore", out)
        self.assertIn("[create file] context/README.md", out)
        self.assertIn("[create file] context/projects/README.md", out)
        self.assertIn("[create file] context/infra/README.md", out)
        self.assertIn("[create file] AGENTS.md", out)
        self.assertIn("[create file] AGENTS.local.md", out)
        self.assertTrue(os.path.islink(os.path.join(target, "AGENTS.md")))
        self.assertNotIn("roles/super/AGENTS.local.md", out)
        self.assertFalse(os.path.exists(os.path.join(target, "roles")))
        self.assertNotIn("roles/worker/AGENTS.local.md", out)
        self.assertIn("完成：", out)

        # Edit a file and re-run init -> never overwrites and prints skip checklist
        custom_doc = os.path.join(target, "context", "projects", "README.md")
        with open(custom_doc, "w", encoding="utf-8") as fh:
            fh.write("# Custom Projects Kept\n")
        code2, out2, err2 = self.main("init", target)
        self.assertEqual(code2, 0, err2)
        self.assertIn("[skip file]   context/projects/README.md", out2)
        self.assertIn("[skip file]   super.json", out2)
        self.assertIn("[skip file]   AGENTS.md", out2)
        self.assertNotIn("[create file]", out2)
        self.assertEqual(read(custom_doc), "# Custom Projects Kept\n")

    def test_init_cli_defaults_to_super_home_and_refuses_engine_dir(self):
        def fail_herdr(*args):
            raise AssertionError(f"herdr should not be called by team init: {args}")

        self.team.herdr = fail_herdr
        default_ws = os.path.join(self.tmp.name, "env-default-ws")
        os.environ["SUPER_HOME"] = default_ws
        code, out, err = self.main("init")
        self.assertEqual(code, 0, err)
        self.assertIn(f"Workspace: {default_ws}", out)
        self.assertTrue(os.path.isfile(os.path.join(default_ws, "super.json")))
        self.assertTrue(os.path.isfile(os.path.join(default_ws, "context", "README.md")))

        # Refuses initializing directly onto engine repo
        code_bad, _, _ = self.main("init", REPO_ROOT)
        self.assertNotEqual(code_bad, 0)
        self.assertIn("engine", str(code_bad).lower())

    def test_profiles_pick_up_context_files_in_rendered_agents_md(self):
        # Populate workspace via init_workspace so default context/*.md exist
        self.team.super_config.init_workspace(self.super, engine_dir=REPO_ROOT)
        ctx_readme = os.path.join(self.super, "context", "README.md")
        ctx_projects = os.path.join(self.super, "context", "projects", "README.md")
        ctx_infra = os.path.join(self.super, "context", "infra", "README.md")

        # 1) super profile
        _, _, super_args = self.team._profile("super")
        self.assertNotIn("--add-dir", super_args)
        super_prompt = os.path.join(self.super, "AGENTS.md")
        self.assertTrue(os.path.islink(super_prompt))
        self.assertEqual(os.path.realpath(super_prompt),
                         os.path.realpath(os.path.join(self.super, "jobs", "rendered", "AGENTS.md")))
        super_md = read(super_prompt)
        self.assertIn("## Workspace Context 入口", super_md)
        for p in (ctx_readme, ctx_projects, ctx_infra):
            self.assertIn(f"- `{p}`", super_md)

        # 2) worker profiles inject NO AGENTS.md and NO --add-dir
        _, _, worker_args = self.team._profile("worker")
        self.assertNotIn("--add-dir", worker_args)
        self.assertFalse(os.path.exists(os.path.join(self.super, "jobs", "rendered", "roles", "worker")))

        # 3) super-claude profile picks up custom context_files from super.json; worker-claude does not
        extra_ctx = os.path.join(self.super, "context", "custom-guide.md")
        with open(extra_ctx, "w", encoding="utf-8") as fh:
            fh.write("# Custom Guide\n")
        with open(os.path.join(self.super, "super.json"), "w", encoding="utf-8") as fh:
            json.dump({"context_files": ["context/custom-guide.md"]}, fh)

        # Every launch re-renders: new context_files take effect immediately
        _, _, claude_args = self.team._profile("super", kind="claude")
        self.assertNotIn("--append-system-prompt-file", claude_args)
        claude_md = read(super_prompt)
        self.assertIn("## Workspace Context 入口", claude_md)
        self.assertIn(f"- `{extra_ctx}`", claude_md)
        self.assertNotIn(f"- `{ctx_infra}`", claude_md)

        _, _, worker_claude_args = self.team._profile("worker-claude")
        self.assertNotIn("--append-system-prompt-file", worker_claude_args)
        self.assertNotIn("--add-dir", worker_claude_args)

        # 4) Explicit empty context_files removes the section
        with open(os.path.join(self.super, "super.json"), "w", encoding="utf-8") as fh:
            json.dump({"context_files": []}, fh)
        self.team._profile("super", kind="claude")
        claude_md2 = read(super_prompt)
        self.assertNotIn("## Workspace Context 入口", claude_md2)

        # AGENTS.local.md private rules are layered into the render
        with open(os.path.join(self.super, "AGENTS.local.md"), "w", encoding="utf-8") as fh:
            fh.write("# My Private Rule XYZ\n")
        kind, _, codex_args = self.team._profile("super-codex")
        self.assertEqual(kind, "codex")
        self.assertNotIn("--add-dir", codex_args)
        self.assertNotIn("--append-system-prompt-file", codex_args)
        self.assertIn("# My Private Rule XYZ", read(super_prompt))
        base = read(os.path.join(REPO_ROOT, "templates", "super", "AGENTS.md")).strip()
        self.assertTrue(read(super_prompt).startswith(base.split("<!-- runtime-kinds -->")[0]))

        # A regular-file AGENTS.md is a user override and is never replaced
        os.remove(super_prompt)
        with open(super_prompt, "w", encoding="utf-8") as fh:
            fh.write("# Hand-written override\n")
        self.team._profile("super")
        self.assertFalse(os.path.islink(super_prompt))
        self.assertEqual(read(super_prompt), "# Hand-written override\n")

    def policy(self, blocked, default="agy"):
        with open(os.path.join(self.super, "super.json"), "w") as f:
            json.dump({"disabled_kinds": blocked, "default_worker_kind": default,
                       "super": {"kind": default, "model": "model"}}, f)

    def test_disabled_defaults_help_render_and_repair(self):
        self.policy(["agy", "claude"])
        self.seed([self.thread()])
        for cmd in ("run", "up", "switch"):
            code, out, _ = self.main(cmd, "--help")
            self.assertEqual(code, 0)
            self.assertIn("--kind {codex}", out)
            self.assertNotIn("claude", out)
            self.assertEqual(self.main(cmd, "--kind", "agy", *(["t001"] if cmd == "run" else []))[0], 2)
        with self.assertRaisesRegex(SystemExit, "disabled_kinds"):
            self.team.up(replace=True)
        self.assertIn("super", self.team.live_agents())
        with self.assertRaisesRegex(SystemExit, "disabled_kinds"):
            self.team.thread_run("t001", cwd=self.proj)
        self.assertEqual(self.fake_agy.launched, [])
        self.team._profile("super-codex")
        with open(os.path.join(self.super, "AGENTS.md")) as f:
            prompt = f.read()
        self.assertIn("可用 CLI 为 codex", prompt)
        self.assertNotIn("claude", prompt)
        self.assertIn("Ask User", prompt)
        self.policy(["agy", "claude", "codex"])
        self.assertIn("没有可用 CLI", self.main("--help")[1])
        self.policy([], "codex")
        self.quiet(self.team.thread_run, "t001", cwd=self.proj, prompt="start")
        self.assertEqual(self.fake.started[-1][1], "codex")
        self.policy(["codex"])
        with self.assertRaisesRegex(SystemExit, "disabled_kinds"):
            self.team.thread_say("t001", "more")
        with self.assertRaisesRegex(SystemExit, "disabled_kinds"):
            self.team.thread_run("t001", replace=True)
        self.assertEqual(self.fake_agy.stopped, [])

    def test_codex_tui_steer_notify_replay_and_reopen(self):
        self.policy(["agy"], "codex")
        self.seed([self.thread()])
        t = self.team
        t.CODEX_HOME = os.path.join(self.tmp.name, "codex")
        self.quiet(t.thread_run, "t001", cwd=self.proj, prompt="initial", model="custom", effort="high")
        self.assertEqual(self.fake.prompts[-1], ("t001", "t001: initial"))
        meta = self.store()["t001"]["meta"]
        args = self.fake.started[-1][2]
        self.assertEqual(self.fake_agy.launched, [])
        self.assertEqual(meta["runner"], "codex-pty")
        self.assertEqual(args[:2], ["--model", "custom"])
        self.assertIn("model_reasoning_effort=high", args)
        self.assertNotIn("--add-dir", args)
        self.assertNotIn("exec", args)
        command = json.loads(next(x.split("=", 1)[1] for x in args if x.startswith("notify=")))
        agent = self.fake.agents["t001"]
        agent["agent_status"] = "working"
        self.quiet(t.thread_say, "t001", "corrected")
        self.assertEqual(len(self.fake.started), 1)
        self.assertEqual(self.fake.prompts[-1], ("t001", "corrected"))
        self.assertEqual(self.store()["t001"]["meta"]["turn_id"], meta["turn_id"])
        self.assertEqual(self.messages()[-1]["meta"]["delivery"], "steer")
        self.assertFalse(any(c[:2] == ("agent", "send-keys") for c in self.fake.calls))
        sid = str(uuid.uuid4())
        payload = {"type": "agent-turn-complete", "thread-id": sid, "turn-id": str(uuid.uuid4()),
                   "input-messages": [self.fake.prompts[0][1], "corrected"], "last-assistant-message": "final"}

        def notify(data, pane=meta["pane_id"]):
            subprocess.run([*command, json.dumps(data)], env=dict(os.environ, HERDR_PANE_ID=pane),
                           check=True, timeout=5)

        notify(dict(payload, **{"input-messages": ["generate a title"]}))
        notify(payload, "wrong-pane")
        self.assertEqual(self.store()["t001"]["meta"]["run_state"], "working")
        notify(payload)
        notify(payload)
        self.assertEqual(self.store()["t001"]["meta"]["session_id"], sid)
        self.assertEqual(self.store()["t001"]["meta"]["run_state"], "idle")
        agent["agent_status"] = "done"
        self.quiet(t.thread_say, "t001", "corrected")
        self.assertEqual(self.messages()[-1]["meta"]["delivery"], "prompt")
        self.assertNotEqual(self.store()["t001"]["meta"]["turn_id"], meta["turn_id"])
        notify(payload)  # same prompt, old native turn
        notify(dict(payload, **{"thread-id": str(uuid.uuid4()), "turn-id": str(uuid.uuid4())}))
        self.assertEqual(self.store()["t001"]["meta"]["run_state"], "working")
        notify(dict(payload, **{"turn-id": str(uuid.uuid4())}))
        outputs = [x for x in self.messages() if x["role"] == "thread_to_super"]
        self.assertEqual([m["text"] for m in outputs], ["final", "final"])
        self.assertEqual(len(os.listdir(command[-1])), 2)
        self.quiet(t.thread_close, "t001")
        closed = self.store()["t001"]["meta"]
        self.assertEqual(closed["run_state"], "ended")
        self.assertEqual(closed["session_id"], sid)
        self.assertNotIn("pane_id", closed)
        self.quiet(t.thread_say, "t001", "next")
        self.assertEqual(self.fake.started[-1][2][-2:], ["resume", sid])
        self.assertEqual(self.fake.prompts[-1][1], "next")
        notify(dict(payload, **{"input-messages": ["next"], "turn-id": str(uuid.uuid4())}))
        self.assertEqual(self.store()["t001"]["meta"]["run_state"], "working")
        self.quiet(t.thread_run, "t001", fresh=True, prompt="fresh")
        self.assertNotIn("resume", self.fake.started[-1][2])
        self.assertNotIn("session_id", self.store()["t001"]["meta"])

    def test_remote_codex_run_and_resume_send_same_ssh_details_but_say_is_verbatim(self):
        self.policy([], "codex")
        self.seed([self.thread(title="标题留在看板")])
        t = self.team
        t.CODEX_HOME = os.path.join(self.tmp.name, "codex")
        task = "继续做对照图\n\n带第二行"
        cwd = "/opt/remote-project"
        expected = f"t001: {task}\n\n远端：buildbox:{cwd}（经 ssh buildbox 操作）"
        self.quiet(t.thread_run, "t001", cwd=cwd, machine="buildbox", prompt=task)
        self.assertEqual(self.fake.prompts[-1], ("t001", expected))
        sid = str(uuid.uuid4())
        root = os.path.join(t.CODEX_HOME, "sessions", "2026", "12", "01")
        os.makedirs(root, exist_ok=True)
        with open(os.path.join(root, f"rollout-{sid}.jsonl"), "w", encoding="utf-8") as fh:
            fh.write("{}\n")
        t.update_board_thread("t001", {"session_id": sid, "session_kind": "codex", "session_cwd": cwd})
        self.quiet(t.thread_run, "t001", prompt=task)
        self.assertEqual(self.fake.prompts[-1], ("t001", expected))
        self.quiet(t.thread_close, "t001")
        self.quiet(t.thread_run, "t001", prompt=task)
        self.assertEqual(self.fake.started[-1][2][-2:], ["resume", sid])
        self.assertEqual(self.fake.prompts[-1], ("t001", expected))
        self.quiet(t.thread_say, "t001", "  原样追问\n")
        self.assertEqual(self.fake.prompts[-1], ("t001", "  原样追问\n"))
        self.assertEqual(self.store()["t001"]["title"], "标题留在看板")

    def test_busy_exec_is_never_replaced_by_implicit_codex_upgrade(self):
        self.policy([], "codex")
        self.seed([self.thread(meta={"kind": "codex", "runner": "codex-headless", "worker_pid": 1234,
                                   "run_state": "working", "cwd": self.proj})])
        self.fake_agy.alive_pids[1234] = "t001"
        with self.assertRaisesRegex(SystemExit, "exec"):
            self.team.thread_run("t001", prompt="next")
        with self.assertRaisesRegex(SystemExit, "exec"):
            self.team.thread_say("t001", "next")
        self.assertEqual(self.fake_agy.stopped, [])
        self.assertEqual(self.fake.started, [])

    def test_codex_external_close_and_stale_agent(self):
        self.seed([self.thread()])
        t = self.team
        t.CODEX_HOME = os.path.join(self.tmp.name, "codex")
        self.quiet(t.thread_run, "t001", cwd=self.proj, kind="codex", prompt="initial")
        agent = self.fake.agents["t001"]
        agent.update(agent_status="blocked")
        with self.assertRaisesRegex(SystemExit, "审批"):
            t.thread_say("t001", "not allowed")
        agent.update(agent_status="idle")
        self.fake.pane_procs[agent["pane_id"]] = [{"argv": ["codex", "-c", "notify=[]"]}]
        with self.assertRaisesRegex(SystemExit, "进程已被替换"):
            t.thread_say("t001", "not allowed")
        self.assertEqual(len(self.fake.prompts), 1)
        old = t.open_threads()[0]
        self.fake.agents.pop("t001")
        issues = t._watch_one("t001", "t001", old, self.fake.agents, 45)
        self.assertTrue(issues)
        self.assertEqual(self.store()["t001"]["meta"]["run_state"], "ended")
        self.assertNotIn("run_id", self.store()["t001"]["meta"])
        self.quiet(t.thread_run, "t001", kind="codex", prompt="next")
        t._watch_one("t001", "t001", old, {}, 45)
        self.assertEqual(self.store()["t001"]["meta"]["run_state"], "working")

    def test_codex_default_model_effort_and_reenabled_followup(self):
        with open(os.path.join(self.super, "super.json"), "w") as f:
            json.dump({"super": {"kind": "codex"}, "default_worker_kind": "codex"}, f)
        t = self.team
        t.CODEX_HOME = os.path.join(self.tmp.name, "codex")
        self.assertEqual(t._profile("super")[1], t.LEVELS["deep"]["codex"][0])
        self.assertEqual(t._effort_from_argv(t._effort_args("codex", "high")), "high")
        sid = str(uuid.uuid4())
        self.seed([self.thread(meta={"kind": "codex", "session_kind": "codex", "cwd": self.proj,
                                    "session_id": sid, "session_cwd": self.proj, "runner": "codex-headless"})])
        self.policy(["codex"])
        with self.assertRaisesRegex(SystemExit, "disabled_kinds"):
            t.thread_say("t001", "continue")
        self.policy([])
        self.quiet(t.thread_say, "t001", "continue")
        self.assertEqual(self.fake.started[-1][1], "codex")
        self.assertEqual(self.fake.started[-1][2][-2:], ["resume", sid])
        self.assertEqual(self.fake.prompts[-1][1], "continue")

    def test_legacy_thread_requires_explicit_kind_without_cross_resume(self):
        self.policy([], "codex")
        self.seed([self.thread(meta={"runner": "retired-headless", "model": "legacy-model",
                                    "session_id": str(uuid.uuid4()), "cwd": self.proj})])
        for fn, args in [(self.team.thread_say, ("t001", "more")), (self.team.thread_run, ("t001",))]:
            with self.assertRaisesRegex(SystemExit, "team run t001 --kind"):
                fn(*args)
        self.assertEqual(self.fake_agy.launched, [])
        self.quiet(self.team.thread_run, "t001", kind="codex", prompt="continue")
        self.assertNotIn("resume", self.fake.started[-1][2])
        self.assertNotIn("legacy-model", self.fake.started[-1][2])
        self.assertEqual(self.messages()[0]["text"], "线上报错了")

    def test_multi_super_up_switch_default_rm_and_watch_routing(self):
        t = self.team
        t.CODEX_HOME = os.path.join(self.tmp.name, "codex")
        self.policy([], "agy")
        # Primary super already running as Claude in w1:p1
        self.fake.agents["super"] = {"name": "super", "agent": "claude", "pane_id": "w1:p1", "agent_status": "idle"}
        t.write_super_session(str(uuid.uuid4()), "w1:p1", via="up", kind="claude", model="opus", super_name="super")
        t.super_config.save_super_runtime_config("claude", "opus", "", super_home=self.super, super_name="super")

        # Bring up a second Codex Super and set it as default_super without touching primary `super`.
        self.quiet(t.up, kind="codex", model="gpt-6.3-astra", effort="medium", super_name="super2", set_default=True)
        self.assertIn("super2", self.fake.agents)
        self.assertEqual(self.fake.agents["super2"]["agent"], "codex")
        self.assertEqual(self.fake.agents["super"]["pane_id"], "w1:p1")
        cfg = t.super_config.load_config(self.super)
        self.assertEqual(t.super_config.default_super_name(cfg), "super2")
        self.assertEqual(t.super_config.super_profile_config(cfg, "super")["kind"], "claude")
        self.assertEqual(t.super_config.super_profile_config(cfg, "super2")["kind"], "codex")

        # `team super ls --json` and `team super owner` reflect bindings.
        self.seed([
            self.thread(tid="t001", title="隔离卡", meta={"super": "super", "pane_id": "w2:p2", "run_state": "working"}),
            self.thread(tid="t002", title="默认卡", meta={"pane_id": "w2:p3", "run_state": "working"}),
        ])
        out_ls, _ = self.quiet(t.super_ls, json_out=True)
        info = json.loads(out_ls)
        self.assertEqual(info["default_super"], "super2")
        self.assertEqual([x["name"] for x in info["supers"]], ["super", "super2"])
        self.assertEqual(self.quiet(t.super_owner, "t001")[0].strip(), "super")
        self.assertEqual(self.quiet(t.super_owner, "t002")[0].strip(), "super2")

        # `watch --notify` routes thread alerts to each thread's owning Super independently.
        t.sync_service_status = lambda: ("active", "running")
        with self.assertRaises(SystemExit) as watch_exc:
            self.quiet(t.watch, notify=True)
        self.assertEqual(watch_exc.exception.code, 1)
        prompted_by = {target: msg for target, msg in self.fake.prompts}
        self.assertIn("super", prompted_by)
        self.assertIn("super2", prompted_by)
        self.assertIn("t001", prompted_by["super"])
        self.assertNotIn("t002", prompted_by["super"])
        self.assertIn("t002", prompted_by["super2"])
        self.assertNotIn("t001", prompted_by["super2"])

        # Stop, switch default back to primary, and remove super2 cleanly.
        self.quiet(t.down, ["super2"])
        self.assertNotIn("super2", self.fake.agents)
        self.assertIn("super", self.fake.agents)
        self.quiet(t.super_set_default, "super")
        self.quiet(t.super_rm, "super2")
        cfg_after = t.super_config.load_config(self.super)
        self.assertEqual(t.super_config.default_super_name(cfg_after), "super")
        self.assertFalse(t.super_config.is_multi_super(cfg_after))


if __name__ == "__main__":
    unittest.main()

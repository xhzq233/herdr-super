#!/usr/bin/env python3
"""scripts/super-trajectory-sync.py 与 scripts/claude-stop-hook.py 的完整单元测试。

全部运行在临时目录中：假的 agy 会话目录、临时看板（真实 bin/panel 经 SUPER_THREADS_FILE 写入）、
假的 team（SUPER_TEAM_BIN）与假的 herdr 视图。绝不触碰宿主机状态或真实 pane。
"""
import contextlib
import datetime
import importlib.machinery
import importlib.util
import io
import json
import os
import subprocess
import sys
import tempfile
import time
import unittest

ENGINE = os.path.dirname(os.path.dirname(os.path.realpath(__file__)))
if ENGINE not in sys.path:
    sys.path.insert(0, ENGINE)
from lib import agy_worker, thread_store  # noqa: E402
SCRIPT = os.path.join(ENGINE, "scripts", "super-trajectory-sync.py")
HOOK_SCRIPT = os.path.join(ENGINE, "scripts", "claude-stop-hook.py")
PANEL = os.path.join(ENGINE, "bin", "panel")

WORK_CWD = "/workspace/my-app"
CID_A = "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa"
CID_B = "bbbbbbbb-2222-4222-8222-bbbbbbbbbbbb"
CID_W1 = "11111111-1111-4111-8111-111111111111"
CID_W2 = "22222222-2222-4222-8222-222222222222"
CID_SUB = "33333333-3333-4333-8333-333333333333"
CID_CLAUDE = "44444444-4444-4444-8444-444444444444"


def load_sync():
    loader = importlib.machinery.SourceFileLoader(f"trajectory_sync_{time.monotonic_ns()}", SCRIPT)
    spec = importlib.util.spec_from_loader(loader.name, loader)
    mod = importlib.util.module_from_spec(spec)
    loader.exec_module(mod)
    return mod


def load_hook():
    loader = importlib.machinery.SourceFileLoader(f"claude_hook_{time.monotonic_ns()}", HOOK_SCRIPT)
    spec = importlib.util.spec_from_loader(loader.name, loader)
    mod = importlib.util.module_from_spec(spec)
    loader.exec_module(mod)
    return mod


def iso(epoch):
    return datetime.datetime.fromtimestamp(epoch, datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def local_sec(epoch):
    return time.strftime("%Y-%m-%d %H:%M:%S", time.localtime(epoch))


class Transcript:
    """往 brain/<cid>/.system_generated/logs/ 里逐行追加，transcript 与 transcript_full 逐行对齐。"""

    def __init__(self, agy_home, cid):
        self.dir = os.path.join(agy_home, "brain", cid, ".system_generated", "logs")
        os.makedirs(self.dir, exist_ok=True)
        self.path = os.path.join(self.dir, "transcript.jsonl")
        self.full = os.path.join(self.dir, "transcript_full.jsonl")
        self.step = 0

    def add(self, rec, full=None, write_full=True):
        if "step_index" not in rec:
            rec["step_index"] = self.step
            self.step += 1
        with open(self.path, "a", encoding="utf-8") as f:
            f.write(json.dumps(rec, ensure_ascii=False) + "\n")
        if write_full:
            self.add_full(rec, full)
        return rec

    def add_full(self, rec, full=None):
        full_rec = dict(rec, **(full or {}))
        full_rec.pop("truncated_fields", None)
        with open(self.full, "a", encoding="utf-8") as f:
            f.write(json.dumps(full_rec, ensure_ascii=False) + "\n")

    def user(self, text, at):
        return self.add({"source": "USER_EXPLICIT", "type": "USER_INPUT", "status": "DONE", "created_at": iso(at),
                         "content": f"<USER_REQUEST>\n{text}\n</USER_REQUEST>"})

    def board(self, tid, at, text="看下"):
        """一轮看板回复：本轮绑定 tid。"""
        return self.user(f"【看板回复】{tid}\n{text}", at)

    def final(self, content, at, **extra):
        rec = {"source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": iso(at),
               "content": content, "model": "gemini-2.5-pro", "output_tokens": 12}
        rec.update(extra)
        return self.add(rec)

    def truncated_final(self, content, at, cut, write_full=True):
        rec = {"source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": iso(at),
               "content": content[:cut] + "\n<truncated 120 bytes>", "truncated_fields": ["content"]}
        return self.add(rec, full={"content": content}, write_full=write_full)

    def output(self, text, at, cut=None, write_full=True, status="DONE"):
        """run_command 的结果记录（GENERIC）；cut 给了就把 content 截断，全文只在 transcript_full 里。"""
        content = (f"Created At: {iso(at)}\nCompleted At: {iso(at)}\nCommand exited with code 0.\n\n"
                   f"Command output:\n{text}")
        rec = {"source": "MODEL", "type": "GENERIC", "status": status, "created_at": iso(at), "content": content}
        if cut is not None:
            rec.update(content=content[:cut] + "\n<truncated 300 bytes>", truncated_fields=["content"])
        return self.add(rec, full={"content": content}, write_full=write_full)

    def task_started(self, task_id, at):
        return self.add({"source": "MODEL", "type": "GENERIC", "status": "RUNNING", "created_at": iso(at),
                         "content": f"Created At: {iso(at)}\nTool is running as a background task with task id: "
                                    f"{task_id}\nTask Description: sleep 60"})

    def task_done(self, task_id, at):
        return self.add({"source": "SYSTEM", "type": "SYSTEM_MESSAGE", "status": "DONE", "created_at": iso(at),
                         "content": "The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n"
                                    f"[Message] timestamp={iso(at)} sender={task_id} priority=MESSAGE_PRIORITY_LOW "
                                    f"content=Task id \"{task_id}\" was completed with result:\nok\n</SYSTEM_MESSAGE>"})

    def reminder(self, at):
        return self.add({"source": "SYSTEM", "type": "SYSTEM_MESSAGE", "status": "DONE", "created_at": iso(at),
                         "content": "The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n"
                                    "Reminder: work efficiently.\n</SYSTEM_MESSAGE>"})

    def tool_step(self, at, content="", command="panel ls"):
        rec = {"source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": iso(at),
               "tool_calls": [{"name": "run_command", "args": {"CommandLine": command}}]}
        if content:
            rec["content"] = content
        return self.add(rec)


class FakeTeam:
    """同步守护从 bin/team 借的函数：super/worker pane、进程持有的会话、以及向 super 投递 prompt。"""

    class HerdrError(Exception):
        pass

    def __init__(self):
        self.super = None      # {"agent": "agy", "pane_id": ..., "agent_status": ...}
        self.agents = {}       # extra live agents: name -> {"agent": ..., "pane_id": ..., "agent_status": ...}
        self.procs = {}        # pane_id -> {"pid": ..., "argv": [...]}
        self.sessions = {}     # pid -> conversation id
        self.fail = None
        self.herdr_calls = 0
        self.prompted = []     # [("super", text), ...]
        self.prompt_options = []
        self.prompt_fail = None

    def live_agents(self):
        self.herdr_calls += 1
        if self.fail:
            raise self.HerdrError(self.fail)
        out = {k: dict(v, name=v.get("name") or k) for k, v in self.agents.items()}
        if self.super:
            out["super"] = dict(self.super, name="super")
        return out

    def _agent_status(self, name):
        if name == "super" and self.super:
            return self.super.get("agent_status", "idle")
        if name in self.agents:
            return self.agents[name].get("agent_status", "idle")
        return None

    def herdr(self, *args):
        self.herdr_calls += 1
        if args[:2] == ("agent", "prompt"):
            self.prompt_options.append(args[4:])
            if self.prompt_fail:
                raise self.prompt_fail
            self.prompted.append((args[2], args[3]))
            return {"ok": True}
        return {"ok": True}

    def _find_pane_agent_proc(self, pane_id, kind):
        self.herdr_calls += 1
        return self.procs.get(pane_id)

    def _agy_session_from_pid(self, pid):
        return self.sessions.get(pid)

    def _session_id_from_argv(self, argv, flags):
        return None


class SyncTestBase(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        root = self.tmp.name
        self.agy_home = os.path.join(root, "agy")
        self.state_path = os.path.join(root, "jobs", "trajectory-sync-state.json")
        self.board = os.path.join(root, "state", "threads.json")
        self.close_log = os.path.join(root, "team-close.log")
        stub = os.path.join(root, "team-stub")
        with open(stub, "w", encoding="utf-8") as f:
            f.write("#!/bin/sh\necho \"$@\" >> \"$TEAM_STUB_LOG\"\necho \"已关闭 $2 的 pane\"\n")
        os.chmod(stub, 0o755)
        self._env_keys = (
            "SUPER_HOME", "SUPER_DIR", "SUPER_THREADS_FILE", "SUPER_THREADS_DIR",
            "SUPER_THREAD_EVENTS_DIR", "SUPER_SUPER_EVENTS_DIR", "SUPER_HOOK_ROLE",
            "CLAUDE_HOME", "SUPER_TEAM_BIN", "TEAM_STUB_LOG",
        )
        self._env = {k: os.environ.get(k) for k in self._env_keys}
        os.environ.pop("SUPER_DIR", None)
        os.environ.pop("SUPER_THREADS_DIR", None)
        os.environ.pop("SUPER_THREAD_EVENTS_DIR", None)
        os.environ.pop("SUPER_SUPER_EVENTS_DIR", None)
        os.environ.pop("SUPER_HOOK_ROLE", None)
        os.environ.pop("CLAUDE_HOME", None)
        os.environ.update(
            SUPER_HOME=root,
            SUPER_THREADS_FILE=self.board,
            SUPER_TEAM_BIN=stub,
            TEAM_STUB_LOG=self.close_log,
        )
        self.mod = load_sync()
        self.now = [time.time()]
        self.logs = []
        self.team = FakeTeam()
        self.seed_board()

    def tearDown(self):
        for k, v in self._env.items():
            if v is None:
                os.environ.pop(k, None)
            else:
                os.environ[k] = v
        self.tmp.cleanup()

    def seed_board(self):
        os.makedirs(os.path.dirname(self.board), exist_ok=True)
        threads = []
        for n, title in ((1, "修个 bug"), (2, "回个消息"), (3, "看个报表")):
            tid = f"t{n:03d}"
            msgs = [{"id": "m-001", "role": "user", "text": "开始", "ts": "2026-11-27T10:00:00-08:00"}]
            th = {
                "id": tid, "title": title, "working": False, "done": False, "source": "本地",
                "created_at": "2026-11-27T10:00:00-08:00", "updated_at": "2026-11-27T10:00:00-08:00",
                "read_msg_id": "m-001", "meta": {"conversation_id": "conv_keep", "pane_id": "w9:p1"},
            }
            mp = thread_store.messages_file_path(tid, data_path=self.board)
            thread_store.write_messages_atomic_unlocked(mp, {
                "version": thread_store.MESSAGES_VERSION,
                "thread_id": tid,
                "next_msg_id": 2,
                "messages": msgs,
            })
            thread_store.refresh_thread_index_stats(th, msgs)
            threads.append(th)
        threads[1]["pinned"] = True
        with open(self.board, "w", encoding="utf-8") as f:
            json.dump({"version": thread_store.STORE_VERSION, "next_id": 4, "threads": threads}, f, ensure_ascii=False)

    def set_thread(self, tid, **fields):
        with open(self.board, encoding="utf-8") as f:
            store = json.load(f)
        for th in store["threads"]:
            if th["id"] == tid:
                meta = fields.pop("meta", None)
                th.update(fields)
                if meta:
                    th.setdefault("meta", {}).update(meta)
        with open(self.board, "w", encoding="utf-8") as f:
            json.dump(store, f, ensure_ascii=False)

    def board_raw(self):
        with open(self.board, "rb") as f:
            return f.read()

    def threads(self):
        with open(self.board, encoding="utf-8") as f:
            return {t["id"]: t for t in json.load(f)["threads"]}

    def messages(self, tid, scope="all"):
        msgs = thread_store.read_thread_messages(tid, data_path=self.board)
        return thread_store.filter_messages(msgs, scope=scope)

    def worker_outputs(self, tid):
        return [m for m in self.messages(tid, scope="all") if m.get("role") == "thread_to_super"]

    def notes(self, tid):
        return [m for m in self.messages(tid, scope="visible") if m.get("role") == "super"]

    def texts(self, tid):
        return [m["text"] for m in self.notes(tid)]

    def syncer(self, **kw):
        kw.setdefault("state_path", self.state_path)
        kw.setdefault("panel", PANEL)
        kw.setdefault("agy_home", self.agy_home)
        kw.setdefault("team", self.team)
        return self.mod.Syncer(log=self.logs.append, clock=lambda: self.now[0], **kw)

    def start(self, **kw):
        """跟一条空会话（从开头跟），返回 (transcript, syncer)。"""
        t = Transcript(self.agy_home, CID_A)
        s = self.syncer(conversation=CID_A, **kw)
        s.tick()
        return t, s

    def later(self, sec):
        self.now[0] += sec
        return self.now[0]

    def state(self):
        with open(self.state_path, encoding="utf-8") as f:
            return json.load(f)


class TestRecords(SyncTestBase):
    def test_final_response_filter(self):
        f = self.mod.is_final_response
        base = {"source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "content": "x"}
        self.assertTrue(f(base))
        for patch in ({"source": "USER_EXPLICIT"}, {"type": "GENERIC"}, {"type": "USER_INPUT"}, {"status": "RUNNING"},
                      {"status": "ERROR"}, {"content": "  \n"}, {"content": None},
                      {"tool_calls": [{"name": "run_command", "args": {}}]}):
            self.assertFalse(f(dict(base, **patch)), patch)
        self.assertTrue(f(dict(base, tool_calls=[])))

    def test_reply_body_only_trims_blank_edges(self):
        self.assertEqual(self.mod.reply_body("\r\n  \n第一行\r\n\n  缩进\n```\n代码\n```\n \n"),
                         "第一行\n\n  缩进\n```\n代码\n```")
        self.assertEqual(self.mod.reply_body("单行"), "单行")
        self.assertEqual(self.mod.reply_body("\n    缩进的代码开头\n"), "    缩进的代码开头", "首行缩进保留")

    def test_full_record_lookup_checks_identity_not_just_the_line(self):
        t = Transcript(self.agy_home, CID_A)
        rec = t.truncated_final("正确的全文", self.now[0], cut=3)
        with open(t.full, "w", encoding="utf-8") as f:
            f.write(json.dumps(dict(rec, created_at=iso(self.now[0] - 99), content="冒名")) + "\n")
            f.write(json.dumps(dict(rec, content="正确的全文", truncated_fields=None)) + "\n")
        self.assertEqual(self.mod.full_content(t.full, 0, rec), "正确的全文")
        self.assertIsNone(self.mod.full_content(os.path.join(t.dir, "nope.jsonl"), 0, rec))
        with open(t.full, "w", encoding="utf-8") as f:
            f.write(json.dumps(dict(rec, content="第一次", truncated_fields=None)) + "\n")
            f.write(json.dumps(dict(rec, content="第二次", truncated_fields=None)) + "\n")
        self.assertEqual([self.mod.full_content(t.full, n, rec) for n in (0, 1, 9)], ["第一次", "第二次", "第二次"])


class TestSync(SyncTestBase):
    def test_cold_start_begins_at_eof_and_never_replays_history(self):
        t = Transcript(self.agy_home, CID_A)
        t0 = self.now[0] - 3600
        for i in range(30):
            t.board("t001", t0 + i * 60, f"问题 {i}")
            t.final(f"历史 {i}", t0 + i * 60 + 5)
        t.add({"source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": iso(t0), "content": "半"},
              write_full=False)
        with open(t.path, "rb+") as f:
            f.seek(-1, os.SEEK_END)
            f.truncate()
        self.team.super = {"agent": "agy", "pane_id": "w8:p1"}
        self.team.procs["w8:p1"] = {"pid": 4242, "argv": ["agy"]}
        self.team.sessions[4242] = CID_A
        self.mod._proc_identity = lambda pid: f"linux:{pid}:100"
        self.mod._proc_start = lambda pid: self.now[0] - 7200
        before = self.board_raw()
        s = self.syncer()
        self.assertEqual(s.tick(), 0)
        self.assertEqual(self.board_raw(), before, "冷启动一条历史都不能补")
        self.assertTrue(any("从文件末尾" in l for l in self.logs), self.logs)
        st = self.state()["conversations"][CID_A]
        self.assertEqual((st["lines"], st["turn"]["trigger"]), (60, "t001"))

        with open(t.path, "a", encoding="utf-8") as f:
            f.write("\n")
        t.final("收到。\n\n已修复并验证。", self.later(2))
        self.assertEqual(s.tick(), 2)
        self.assertEqual(self.texts("t001"), ["半", "收到。\n\n已修复并验证。"])
        th = self.threads()["t001"]
        self.assertEqual((th["working"], th["done"]), (False, False))
        self.assertEqual((th["read_msg_id"], th["meta"]["conversation_id"]), ("m-001", "conv_keep"))
        self.assertEqual(s.tick(), 0)

    def test_truncated_content_is_read_from_transcript_full(self):
        t, s = self.start()
        t.board("t001", self.later(1))
        full = "第一段正文\n" + "很长 " * 50 + "\n第二段在截断之后"
        t.truncated_final(full, self.later(1), cut=40)
        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.texts("t001"), [full])

        t.board("t003", self.later(1))
        lines_before = self.state()["conversations"][CID_A]["lines"]
        rec = t.truncated_final("全文 " * 30 + "结尾", self.later(1), cut=25, write_full=False)
        self.assertEqual(s.tick(), 0)
        self.assertEqual(self.state()["conversations"][CID_A]["lines"], lines_before + 1)
        self.later(5)
        t.add_full(rec, {"content": "全文 " * 30 + "结尾"})
        self.assertEqual(s.tick(), 1)
        self.assertTrue(self.texts("t003")[0].endswith("结尾"))

        t.truncated_final("只剩前半" + "x" * 80, self.later(1), cut=30, write_full=False)
        self.assertEqual(s.tick(), 0)
        self.later(self.mod.FULL_WAIT_SEC + 1)
        self.assertEqual(s.tick(), 1)
        self.assertIn("<truncated 120 bytes>", self.texts("t003")[-1])
        self.assertTrue(any("没等到全文" in l for l in self.logs))

    def test_only_real_final_replies_are_written(self):
        t, s = self.start()
        before = self.board_raw()
        t.final("终端闲聊：本轮没有绑定 Thread，只留终端。", self.later(1))
        t.board("t001", self.later(1))
        at = self.later(1)
        t.tool_step(at, content="带 tool_calls 的不是最终回复")
        t.add({"source": "MODEL", "type": "GENERIC", "status": "DONE", "created_at": iso(at), "content": "工具输出"})
        t.add({"source": "MODEL", "type": "PLANNER_RESPONSE", "status": "RUNNING", "created_at": iso(at), "content": "没完"})
        self.assertEqual(s.tick(), 0)
        self.assertEqual(self.board_raw(), before)
        t.final("这条才是最终回复", self.later(1))
        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.texts("t001"), ["这条才是最终回复"])

    def test_restart_resumes_without_resending_and_crash_window_is_covered(self):
        t, s = self.start()
        t.board("t001", self.later(1))
        t.final("第一条", self.later(1))
        t.final("第二条", self.later(1))
        t.board("t002", self.later(1))
        t.final("第三条", self.later(1))
        self.assertEqual(s.tick(), 3)
        saved = self.state()
        self.assertEqual(len(saved["seen"]), 3)
        self.assertTrue(all(k.startswith(CID_A + "|") and k.endswith("|u") for k in saved["seen"]), saved["seen"])

        t.final("重启后的", self.later(1))
        self.assertEqual(self.syncer(conversation=CID_A).tick(), 1)
        self.assertEqual(self.texts("t001"), ["第一条", "第二条"])
        self.assertEqual(self.texts("t002"), ["第三条", "重启后的"])

        st = self.state()
        st["conversations"][CID_A].update(offset=0, lines=0)
        with open(self.state_path, "w", encoding="utf-8") as f:
            json.dump(st, f)
        self.assertEqual(self.syncer(conversation=CID_A).tick(), 0)
        self.assertEqual(len(self.notes("t001")) + len(self.notes("t002")), 4)

        t.final("挂之前没写成", self.later(1))
        s2 = self.syncer(conversation=CID_A)

        def crash(*a):
            raise RuntimeError("被杀")

        s2._post = crash
        with self.assertRaises(RuntimeError):
            s2.tick()
        self.assertEqual(self.syncer(conversation=CID_A).tick(), 1)
        self.assertEqual(self.texts("t002").count("挂之前没写成"), 1)

    def test_seen_keys_are_a_sliding_window(self):
        self.mod.SEEN_LIMIT = 3
        t, s = self.start()
        t.board("t001", self.later(1))
        for i in range(5):
            t.final(f"第 {i} 条", self.later(1))
        self.assertEqual(s.tick(), 5)
        seen = self.state()["seen"]
        self.assertEqual(len(seen), 3)
        self.assertEqual(len(s.seen_set), 3)
        self.assertEqual(seen, s.state["seen"])

    def test_retried_step_index_and_partial_lines(self):
        t, s = self.start()
        t.board("t001", self.later(1))
        at = self.later(1)
        t.final("第一次提交", at, step_index=107)
        t.final("重试后的回复", at + 1, step_index=107)
        self.assertEqual(s.tick(), 2)
        self.assertEqual(self.texts("t001"), ["第一次提交", "重试后的回复"])
        line = json.dumps({"source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "step_index": 200,
                           "created_at": iso(self.later(1)), "content": "分两次落盘"}, ensure_ascii=False)
        with open(t.path, "a", encoding="utf-8") as f:
            f.write(line[:30])
        self.assertEqual(s.tick(), 0)
        with open(t.path, "a", encoding="utf-8") as f:
            f.write(line[30:] + "\n")
        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.texts("t001")[-1], "分两次落盘")

    def test_missing_thread_is_skipped_and_transient_failures_retry_then_give_up(self):
        t, s = self.start()
        t.board("t404", self.later(1))
        t.final("没有这条", self.later(1))
        t.board("t001", self.later(1))
        t.final("后面的照常", self.later(1))
        self.assertEqual(s.tick(), 1)
        self.assertTrue(any("看板里没有 t404" in l for l in self.logs))
        self.assertEqual(self.texts("t001"), ["后面的照常"])

        flaky = os.path.join(self.tmp.name, "flaky-panel")
        with open(flaky, "w", encoding="utf-8") as f:
            f.write("#!/bin/sh\necho 'store busy' >&2\nexit 1\n")
        os.chmod(flaky, 0o755)
        s.panel = flaky
        t.final("暂时写不进", self.later(1))
        t.board("t002", self.later(1))
        t.final("排在后面", self.later(1))
        self.assertEqual(s.tick(), 0)
        self.assertEqual(s.tick(), 0)
        self.assertEqual(self.notes("t002"), [])
        s.panel = PANEL
        self.assertEqual(s.tick(), 2)
        self.assertEqual(self.texts("t001")[-1], "暂时写不进")
        self.assertEqual(self.texts("t002"), ["排在后面"])

        s.panel = flaky
        t.board("t003", self.later(1))
        t.final("一直失败", self.later(1))
        t.board("t001", self.later(1))
        t.final("不被它拖住", self.later(1))
        for _ in range(self.mod.POST_RETRIES):
            self.assertEqual(s.tick(), 0)
        self.assertTrue(any("放弃" in l for l in self.logs))
        s.panel = PANEL
        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.notes("t003"), [])
        self.assertEqual(self.texts("t001")[-1], "不被它拖住")

    def test_switching_conversations_and_pid_reuse_detection(self):
        ta, tb = Transcript(self.agy_home, CID_A), Transcript(self.agy_home, CID_B)
        ta.board("t001", self.now[0] - 610)
        ta.final("A 的旧历史", self.now[0] - 600)
        tb.board("t002", self.now[0] - 310)
        tb.final("B 的旧历史（--resume 进来的老会话）", self.now[0] - 300)
        procs = {4242: ("linux:4242:100", self.now[0] - 7200)}
        self.mod._proc_identity = lambda pid: procs.get(pid, (None, None))[0]
        self.mod._proc_start = lambda pid: procs.get(pid, (None, None))[1]
        self.team.super = {"agent": "agy", "pane_id": "w8:p1"}
        self.team.procs["w8:p1"] = {"pid": 4242, "argv": ["agy"]}
        self.team.sessions[4242] = CID_A
        s = self.syncer()
        s.tick()
        ta.final("A 的新回复", self.later(2))
        self.assertEqual(s.tick(), 1)
        calls = self.team.herdr_calls
        self.later(2)
        s.tick()
        self.assertEqual(self.team.herdr_calls, calls, "进程还在时直接复用缓存，不打扰 herdr")

        # Super 重启（新 PID）：新 agy 进程 --resume 了老会话 B，只补重启之后的回复
        del procs[4242]
        restart = self.later(3)
        procs[5151] = ("darwin:5151:Mon Jan  1 10:05:00 2026", restart)
        self.team.procs["w8:p1"] = {"pid": 5151, "argv": ["agy", "--conversation", CID_B]}
        self.team.sessions = {5151: CID_B}
        tb.final("重启后很快就写了一条", restart + 1)
        self.later(2)
        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.texts("t002"), ["重启后很快就写了一条"])
        self.assertTrue(any(CID_B in l and "运行中出现" in l for l in self.logs), self.logs)

        # 同一 PID 5151 被系统复用（proc_identity_token 变化）→ 触发重新发现并刷新 pid_token/pid_start
        reuse_ts = self.later(2)
        procs[5151] = ("darwin:5151:Mon Jan  1 10:09:00 2026", reuse_ts)
        calls_before_reuse = self.team.herdr_calls
        ta.final("切回来之前写的", reuse_ts + 1)
        self.team.sessions = {5151: CID_A}
        self.assertEqual(s.tick(), 1)
        self.assertGreater(self.team.herdr_calls, calls_before_reuse, "PID 复用应触发重新查 herdr")
        self.assertEqual(s.pid_token, "darwin:5151:Mon Jan  1 10:09:00 2026")
        self.assertEqual(self.texts("t001"), ["A 的新回复", "切回来之前写的"])
        self.assertEqual(set(self.state()["conversations"]), {CID_A, CID_B})

    def test_no_super_or_herdr_trouble_waits_quietly(self):
        s = self.syncer()
        self.assertEqual(s.tick(), 0)
        self.team.fail = "socket gone"
        self.later(self.mod.RETRY_SEC + 1)
        self.assertEqual(s.tick(), 0)
        self.team.fail = None
        self.team.super = {"agent": "claude", "pane_id": "w8:p1"}
        self.later(self.mod.RETRY_SEC + 1)
        self.assertEqual(s.tick(), 0)
        calls = self.team.herdr_calls
        self.later(1)
        s.tick()
        self.assertEqual(self.team.herdr_calls, calls)
        self.team.super = {"agent": "agy", "pane_id": "w8:p1"}
        self.later(self.mod.RETRY_SEC + 1)
        self.assertEqual(s.tick(), 0)
        waits = [l for l in self.logs if l.startswith("等待：")]
        self.assertEqual(len(waits), 4, waits)
        self.assertFalse(os.path.exists(self.state_path))

    def test_old_backlog_is_not_flooded_and_replaced_files_are_reread_safely(self):
        t, s = self.start()
        t.board("t001", self.now[0] - 13 * 3600 - 10)
        t.final("13 小时前的", self.now[0] - 13 * 3600)
        t.final("刚才的", self.later(1))
        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.texts("t001"), ["刚才的"])
        self.assertTrue(any("不再补写（t001）" in l for l in self.logs), self.logs)

        with open(t.path, encoding="utf-8") as f:
            just_now = json.loads(f.read().splitlines()[-1])
        ask = {"source": "USER_EXPLICIT", "type": "USER_INPUT", "status": "DONE", "step_index": 8,
               "created_at": iso(self.later(1)), "content": "<USER_REQUEST>\n【看板回复】t002\n换了文件\n</USER_REQUEST>"}
        newer = dict(just_now, step_index=9, created_at=iso(self.later(2)), content="替换后新写的")
        tmp = t.path + ".new"
        with open(tmp, "w", encoding="utf-8") as f:
            f.write("".join(json.dumps(r, ensure_ascii=False) + "\n" for r in (just_now, ask, newer)))
        os.replace(tmp, t.path)
        self.assertEqual(s.tick(), 1)
        self.assertEqual(len(self.notes("t001")), 1)
        self.assertEqual(self.texts("t002"), ["替换后新写的"])
        self.assertTrue(any("被替换或截短" in l for l in self.logs))

    def test_dry_run_and_corrupt_state(self):
        t = Transcript(self.agy_home, CID_A)
        s = self.syncer(conversation=CID_A, dry_run=True)
        s.tick()
        t.board("t001", self.later(1))
        t.final("只演练", self.later(1))
        before = self.board_raw()
        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.board_raw(), before)
        self.assertFalse(os.path.exists(self.state_path))
        self.assertTrue(any("[dry-run] 会写入 t001" in l and "整条回复" in l for l in self.logs), self.logs)

        os.makedirs(os.path.dirname(self.state_path), exist_ok=True)
        with open(self.state_path, "w", encoding="utf-8") as f:
            f.write("{broken")
        s2 = self.syncer(conversation=CID_A)
        s2.tick()
        self.assertEqual(self.board_raw(), before)
        self.assertTrue(any(p.startswith("trajectory-sync-state.json.bad-") for p in os.listdir(os.path.dirname(self.state_path))))
        self.assertIn(CID_A, self.state()["conversations"])


class TestRouting(SyncTestBase):
    """最终回复按本轮绑定整条写进 Thread；没绑定的一律只留终端。"""

    def test_board_reply_round_posts_the_whole_reply_and_hands_the_ball_back(self):
        self.set_thread("t001", working=True, meta={"run_state": "ended"})
        t, s = self.start()
        t.user(f"【看板回复】t001 [cwd={WORK_CWD} | kind=agy]\n按这个改", self.later(1))
        t.reminder(self.later(1))
        t.tool_step(self.later(1))
        t.output("ok\r\n", self.later(1))
        reply = "\n已经按你说的改好：\n\n- **第一点** 搞定\n- `第二点` 也好了\n\n```sh\nmake check\n```\n"
        t.final(reply, self.later(1))
        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.texts("t001"), [reply.strip("\n")])
        th = self.threads()["t001"]
        self.assertIs(th["working"], False)
        self.assertEqual((th["pinned"] if "pinned" in th else None, th["meta"]["conversation_id"]), (None, "conv_keep"))
        self.assertEqual(self.notes("t002") + self.notes("t003"), [])
        self.assertEqual(s.tick(), 0)
        self.assertTrue(any("本轮由 t001 触发" in l for l in self.logs), self.logs)

    def test_old_anchor_lines_are_plain_text_now(self):
        t, s = self.start()
        t.board("t001", self.later(1), "两件事一起说")
        reply = ("先说 t001。\n[panel:t002 done close]\n以前这段会进 t002\n[panel:t003 action]\n\n"
                 "```\n[panel:t001]\n```")
        t.final(reply, self.later(1))
        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.texts("t001"), [reply])
        self.assertEqual(self.notes("t002") + self.notes("t003"), [])
        self.assertEqual([(self.threads()[x]["working"], self.threads()[x]["done"]) for x in ("t001", "t002", "t003")],
                         [(False, False)] * 3)
        self.assertFalse(os.path.exists(self.close_log))
        before = self.board_raw()
        t.user("随便聊聊", self.later(1))
        t.final("[panel:t002 done]\n还是只留终端", self.later(1))
        self.assertEqual(s.tick(), 0)
        self.assertEqual(self.board_raw(), before)
        self.assertFalse(any("锚点" in l for l in self.logs), self.logs)

    def test_report_round_keeps_working_while_the_pane_runs_and_done_is_never_touched(self):
        self.set_thread("t002", working=True, meta={"run_state": "working"})
        self.set_thread("t003", working=True, meta={"run_state": "ended"})
        t, s = self.start()
        t.user(f"【t002·ready】[cwd={WORK_CWD} | kind=claude]\n已修复，验证通过", self.later(1))
        t.final("t002 修好了，执行 pane 还开着等你验收。", self.later(1))
        t.board("t003", self.later(1), "先这样")
        t.tool_step(self.later(1))
        self.assertEqual(s.tick(), 1)
        self.assertIs(self.threads()["t002"]["working"], True)
        self.set_thread("t003", done=True)
        t.final("好的，t003 收尾。", self.later(1))
        self.assertEqual(s.tick(), 1)
        th3 = self.threads()["t003"]
        self.assertEqual((th3["working"], th3["done"], self.texts("t003")), (False, True, ["好的，t003 收尾。"]))
        t.board("t001", self.later(1), "再问一句")
        t.final("答：可以。", self.later(1))
        self.assertEqual(s.tick(), 1)
        self.assertEqual((self.threads()["t001"]["working"], self.threads()["t001"]["done"]), (False, False))

    def test_only_a_running_window_keeps_the_thread_working(self):
        self.set_thread("t002", working=True, meta={"run_state": "idle", "kind": "claude"})
        self.set_thread("t003", working=True, meta={"run_state": "working"})
        self.set_thread("t001", working=True, meta={"run_state": "open"})
        t, s = self.start()
        t.user(f"【t002·ready】[cwd={WORK_CWD} | kind=claude]\n已修复，验证通过", self.later(1))
        t.final("t002 修好了，窗口留着等你验收。", self.later(1))
        t.board("t003", self.later(1), "顺便看下日志")
        t.final("t003 还在跑，我盯着。", self.later(1))
        t.board("t001", self.later(1), "进度？")
        t.final("t001 窗口仍在开启中。", self.later(1))
        self.assertEqual(s.tick(), 3)
        self.assertEqual([self.threads()[x]["working"] for x in ("t002", "t003", "t001")], [False, True, True])
        for tid, receipt in (("t002", "t002 已追加 m-002"), ("t003", "t003 [进行中] 已追加 m-002"),
                             ("t001", "t001 [进行中] 已追加 m-002")):
            self.assertTrue(any(l.startswith(f"已写入 {tid}（") and l.endswith(f"：{receipt}") for l in self.logs), self.logs)
        self.set_thread("t001", working=True, meta={"run_state": "ended"})
        t.board("t001", self.later(1), "关了吗？")
        t.final("t001 已结束，交回给你。", self.later(1))
        self.assertEqual(s.tick(), 1)
        self.assertIs(self.threads()["t001"]["working"], False)

    def test_hand_back_is_one_locked_note(self):
        log = os.path.join(self.tmp.name, "panel-args.log")
        wrapper = os.path.join(self.tmp.name, "panel-wrapper")
        with open(wrapper, "w", encoding="utf-8") as f:
            f.write(f"#!/bin/sh\necho \"$@\" >> {log}\nexec {sys.executable} {PANEL} \"$@\"\n")
        os.chmod(wrapper, 0o755)
        self.set_thread("t001", working=True, meta={"run_state": "ended"})
        self.set_thread("t002", working=True, done=True, meta={"run_state": "ended"})
        self.set_thread("t003", working=True, meta={"run_state": "working"})
        t, s = self.start(panel=wrapper)
        for tid in ("t001", "t002", "t003"):
            t.board(tid, self.later(1), "改吧")
            t.final(f"{tid} 改好了", self.later(1))
        self.assertEqual(s.tick(), 3)
        with open(log, encoding="utf-8") as f:
            calls = [l.split() for l in f]
        self.assertEqual(calls, [["note", tid, "--stdin", "--hand-back"] for tid in ("t001", "t002", "t003")])
        self.assertEqual([(self.threads()[x]["working"], self.threads()[x]["done"]) for x in ("t001", "t002", "t003")],
                         [(False, False), (False, True), (True, False)])

    def test_plain_chat_patrol_channel_and_non_thread_reports_never_touch_the_board(self):
        t, s = self.start()
        t.board("t001", self.later(1), "第一轮")
        t.final("第一轮的回复", self.later(1))
        self.assertEqual(s.tick(), 1)
        before = self.board_raw()
        for text in ("帮我看看这个报错", "【巡检】10:00 全部正常？", "【外部消息】私聊 · Alice | 原话：在吗",
                     "【t001·progress】阶段进展不通知", "  【看板回复】t002 开头有空格也不算？ 算：去掉首尾空白后再认",
                     "引用一下【看板回复】t002 不在开头"):
            t.user(text, self.later(1))
            t.tool_step(self.later(1))
            t.output("已追加 m-009\r\n", self.later(1))
            t.final(f"回复：{text}", self.later(1))
        posted = s.tick()
        self.assertEqual(posted, 1)
        self.assertEqual(self.texts("t002"), ["回复：  【看板回复】t002 开头有空格也不算？ 算：去掉首尾空白后再认"])
        self.assertEqual(self.texts("t001"), ["第一轮的回复"])
        self.assertEqual(self.notes("t003"), [])
        self.assertGreaterEqual(sum("只留终端" in l for l in self.logs), 5, self.logs)
        self.assertTrue(any("外部渠道" in l for l in self.logs), self.logs)
        self.assertNotEqual(self.board_raw(), before)

    def test_panel_use_binds_the_round_and_the_last_call_wins(self):
        t, s = self.start()
        t.user("这条外部消息要怎么回", self.later(1))
        t.tool_step(self.later(1), command="panel use t002")
        t.output("已切到工作 Thread t002 回个消息\r\n[conversation_id=conv_keep]\r\n", self.later(1))
        t.final("建议这样回：……", self.later(1))
        t.user("顺便问个别的", self.later(1))
        t.final("别的问题的回答", self.later(1))
        t.board("t001", self.later(1), "顺便看下报表")
        t.tool_step(self.later(1), command="panel use t003")
        t.output("已切到工作 Thread t003 [进行中] 看个报表\r\n", self.later(1))
        t.final("报表看完了", self.later(1))
        t.board("t001", self.later(1), "这轮别上板")
        t.tool_step(self.later(1), command="panel use t002")
        t.output("已切到工作 Thread t002 回个消息\r\n", self.later(1))
        t.tool_step(self.later(1), command="panel use --none")
        t.output("已清空当前工作 Thread：本轮回复只留终端，不上看板\r\n", self.later(1))
        t.final("这轮只在终端说", self.later(1))
        t.user("现在在做哪条", self.later(1))
        t.tool_step(self.later(1))
        t.output("当前工作 Thread：t002 回个消息（panel use 于 2026-11-28T01:00:00-08:00 设置）\r\n"
                 "    已切到工作 Thread t001 修个 bug\r\n"
                 "> 已切到工作 Thread t001 修个 bug\r\n"
                 "已切到工作 Thread t0011修个 bug\r\n"
                 "bin/panel:600: 已切到工作 Thread t001 修个 bug\r\n", self.later(1))
        t.final("在做 t002", self.later(1))
        t.user("随便聊聊", self.later(1))
        t.final("嗯", self.later(1))
        self.assertEqual(s.tick(), 2)
        self.assertEqual(self.texts("t002"), ["建议这样回：……"])
        self.assertEqual(self.texts("t003"), ["报表看完了"])
        self.assertEqual(self.notes("t001"), [])
        self.assertTrue(any("本轮 panel use --none" in l for l in self.logs), self.logs)

    def test_agy_tool_output_cannot_select_another_thread(self):
        t, s = self.start()
        t.board("t001", self.later(1))
        t.tool_step(self.later(1), command="panel show t002")
        t.output("已切到工作 Thread t002", self.later(1))
        t.final("回到来源卡片", self.later(1))
        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.texts("t001"), ["回到来源卡片"])
        self.assertEqual(self.texts("t002"), [])

    def test_background_task_follow_ups(self):
        t, s = self.start()
        task7, task9 = f"{CID_A}/task-7", f"{CID_A}/task-9"
        t.board("t001", self.later(1), "跑一下")
        t.tool_step(self.later(1))
        t.task_started(task7, self.later(1))
        t.tool_step(self.later(1))
        t.task_started(task9, self.later(1))
        t.final("在后台跑着，跑完告诉你", self.later(1))
        t.task_done(task7, self.later(1))
        t.tool_step(self.later(1))
        t.final("task-7 跑完了：通过", self.later(1))
        t.user("今天天气怎样", self.later(1))
        t.final("晴", self.later(1))
        t.task_done(task9, self.later(1))
        t.final("task-9 也跑完了", self.later(1))
        t.board("t002", self.later(1), "再来")
        t.tool_step(self.later(1))
        t.task_done(f"{CID_A}/task-3", self.later(1))
        t.final("t002 的回复", self.later(1))
        t.task_done(f"{CID_A}/task-11", self.later(1))
        t.final("task-11 的结果", self.later(1))
        self.assertEqual(s.tick(), 3)
        self.assertEqual(self.texts("t001"), ["在后台跑着，跑完告诉你", "task-7 跑完了：通过"])
        self.assertEqual(self.texts("t002"), ["t002 的回复"])
        self.assertEqual(self.notes("t003"), [])

    def test_truncated_command_output_is_read_in_full(self):
        t, s = self.start()
        t.user("看下这条", self.later(1))
        t.tool_step(self.later(1), command="panel use t003")
        head = "x" * 200 + "\r\n"
        t.output(head + "已切到工作 Thread t003 看个报表\r\n", self.later(1), cut=150)
        t.final("看完了", self.later(1))
        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.texts("t003"), ["看完了"])
        t.user("再看一条", self.later(1))
        t.tool_step(self.later(1), command="panel use t002")
        rec = t.output(head + "已切到工作 Thread t002 回个消息\r\n", self.later(1), cut=150, write_full=False)
        lines = self.state()["conversations"][CID_A]["lines"]
        self.assertEqual(s.tick(), 0)
        self.assertEqual(self.state()["conversations"][CID_A]["lines"], lines + 2)
        self.later(3)
        t.add_full(rec, {"content": (f"Created At: {rec['created_at']}\nCompleted At: {rec['created_at']}\n"
                                     "Command exited with code 0.\n\nCommand output:\n" + head
                                     + "已切到工作 Thread t002 回个消息\r\n")})
        t.final("也看完了", self.later(1))
        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.texts("t002"), ["也看完了"])

    def test_restart_mid_round_rebuilds_the_binding_and_never_replays(self):
        t = Transcript(self.agy_home, CID_A)
        t0 = self.now[0] - 600
        for i in range(5):
            t.board("t001", t0 + i * 10, f"历史 {i}")
            t.final(f"历史回复 {i}", t0 + i * 10 + 5)
        t.board("t002", self.later(-30), "这一轮刚开始")
        t.tool_step(self.later(1), command="panel use t003")
        t.output("已切到工作 Thread t003 看个报表\r\n", self.later(1))
        before = self.board_raw()
        s = self.syncer(conversation=CID_A)
        self.assertEqual(s.tick(), 0)
        self.assertEqual(self.board_raw(), before)
        self.assertTrue(any("恢复本轮上下文" in l and "本轮 panel use t003" in l for l in self.logs), self.logs)
        self.assertEqual(self.state()["conversations"][CID_A]["turn"]["use"], "t003")
        t.final("本轮的回复", self.later(30))
        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.texts("t003"), ["本轮的回复"])
        self.assertEqual(self.notes("t001") + self.notes("t002"), [])

        t.board("t002", self.later(1), "下一轮")
        t.tool_step(self.later(1))
        self.assertEqual(s.tick(), 0)
        st = self.state()
        del st["conversations"][CID_A]["turn"]
        with open(self.state_path, "w", encoding="utf-8") as f:
            json.dump(st, f)
        self.logs.clear()
        s2 = self.syncer(conversation=CID_A)
        self.assertEqual(s2.tick(), 0)
        self.assertTrue(any("恢复本轮上下文" in l and "本轮由 t002 触发" in l for l in self.logs), self.logs)
        t.final("下一轮的回复", self.later(1))
        self.assertEqual(s2.tick(), 1)
        self.assertEqual(self.texts("t002"), ["下一轮的回复"])
        self.assertEqual(self.texts("t003"), ["本轮的回复"])
        self.assertEqual(s2.tick(), 0)

    def test_missing_thread_dry_run_and_old_replies(self):
        t, s = self.start()
        t.board("t404", self.later(1), "编号不存在")
        t.final("回了个不存在的", self.later(1))
        before = self.board_raw()
        self.assertEqual(s.tick(), 0)
        self.assertEqual(self.board_raw(), before)
        self.assertTrue(any("看板里没有 t404" in l for l in self.logs), self.logs)
        self.assertEqual(s.tick(), 0)

        t2 = Transcript(self.agy_home, CID_B)
        d = self.syncer(conversation=CID_B, dry_run=True)
        d.tick()
        t2.board("t001", self.later(1), "演练")
        t2.final("只演练不写", self.later(1))
        self.assertEqual(d.tick(), 1)
        self.assertEqual(self.board_raw(), before)
        self.assertTrue(any("[dry-run] 会写入 t001" in l and "整条回复" in l for l in self.logs), self.logs)

        t2.board("t001", self.later(1), "很久以前")
        t2.final("太旧了", self.now[0] - self.mod.MAX_AGE_SEC - 60)
        self.assertEqual(d.tick(), 0)
        self.assertTrue(any("不再补写（t001）" in l for l in self.logs), self.logs)

    def test_round_helpers(self):
        m = self.mod
        self.assertEqual(m.trigger_thread(f"<USER_REQUEST>\n【看板回复】t12 [cwd={WORK_CWD} | kind=agy]\n正文\n</USER_REQUEST>\n"
                                          "<ADDITIONAL_METADATA>\n【看板回复】t99\n</ADDITIONAL_METADATA>"), "t012")
        self.assertEqual(m.trigger_thread("【看板回复】t008 · 标题"), "t008")
        self.assertEqual(m.trigger_thread("【t7·blocked】卡住了"), "t007")
        self.assertEqual(m.trigger_thread(f"【t001·汇报】[cwd={WORK_CWD} | kind=agy]\n完工"), "t001")
        self.assertEqual(m.trigger_thread(f"<USER_REQUEST>\n【看板回复】th-12 [cwd={WORK_CWD} | kind=agy]\n正文\n</USER_REQUEST>\n"
                                          "<ADDITIONAL_METADATA>\n【看板回复】th-99\n</ADDITIONAL_METADATA>"), "t012")
        self.assertEqual(m.trigger_thread("【看板回复】th-008 · 旧格式标题"), "t008")
        self.assertEqual(m.trigger_thread("【th-7·blocked】卡住了"), "t007")
        self.assertEqual(m.trigger_thread(f"【th-001·汇报】[cwd={WORK_CWD} | kind=agy]\n旧前缀汇报"), "t001")
        for text in ("【看板回复】t0081x", "【看板回复】th-0081x", "【t7·progress】只记录", "【th-7·progress】只记录",
                     "【t7·ready", "【th-7·ready", "【巡检】", "随便", ""):
            self.assertIsNone(m.trigger_thread(text), text)
        self.assertEqual(m.use_receipt("已切到工作 Thread t5 x\r\n已清空当前工作 Thread：本轮回复只留终端，不上看板"), "none")
        self.assertEqual(m.use_receipt("已清空当前工作 Thread：…\n已切到工作 Thread t0005 [进行中] x"), "t005")
        self.assertEqual(m.use_receipt("已切到工作 Thread t6"), "t006")
        self.assertEqual(m.use_receipt("已切到工作 Thread th-5 x\r\n已清空当前工作 Thread：本轮回复只留终端，不上看板"), "none")
        self.assertEqual(m.use_receipt("已清空当前工作 Thread：…\n已切到工作 Thread th-0005 [进行中] x"), "t005")
        self.assertEqual(m.use_receipt("已切到工作 Thread th-6"), "t006")
        self.assertEqual(m.use_receipt("已切到工作 Thread th-8 [待处理] 升级前那一轮的回执"), "t008")
        for text in ("当前工作 Thread：t5 x", "当前工作 Thread：th-5 x", "已切到工作 Thread t5x",
                     "已切到工作 Thread th-5x", "已切到工作 Thread t", "已切到工作 Thread th-"):
            self.assertIsNone(m.use_receipt(text), text)

    def test_legacy_th_prefix_routes_to_t001_and_load_state_normalizes_legacy_turn(self):
        t, s = self.start()
        t.user(f"【看板回复】th-001 [cwd={WORK_CWD} | kind=agy]\n旧前缀看板回复", self.later(1))
        t.final("收到旧看板回复", self.later(1))
        t.user(f"【th-001·汇报】[cwd={WORK_CWD} | kind=agy]\n旧前缀汇报内容", self.later(1))
        t.final("收到旧汇报", self.later(1))
        t.user("终端直聊切旧号", self.later(1))
        t.tool_step(self.later(1), command="panel use th-001")
        t.output("已切到工作 Thread th-001 修个 bug\r\n", self.later(1))
        t.final("收到旧 panel use", self.later(1))

        self.assertEqual(s.tick(), 3)
        self.assertEqual(self.texts("t001"), ["收到旧看板回复", "收到旧汇报", "收到旧 panel use"])
        self.assertEqual(self.state()["conversations"][CID_A]["turn"]["use"], "t001")

        st = self.state()
        st["conversations"][CID_A]["turn"] = {"trigger": "th-001", "use": "th-002", "open": True, "tasks": []}
        with open(self.state_path, "w", encoding="utf-8") as f:
            json.dump(st, f)
        s2 = self.syncer(conversation=CID_A)
        self.assertEqual(s2.state["conversations"][CID_A]["turn"]["trigger"], "t001")
        self.assertEqual(s2.state["conversations"][CID_A]["turn"]["use"], "t002")
        t.final("迁移后落到 t002", self.later(1))
        self.assertEqual(s2.tick(), 1)
        self.assertEqual(self.texts("t002"), ["迁移后落到 t002"])


class TestCli(SyncTestBase):
    def run_cli(self, *args):
        cmd = [sys.executable, SCRIPT, "--state", self.state_path, "--agy-home", self.agy_home, "--panel", PANEL, *args]
        return subprocess.run(cmd, capture_output=True, text=True, timeout=60)

    def test_once_follows_a_conversation_and_a_second_instance_refuses_to_start(self):
        self.set_thread("t001", working=True, meta={"run_state": "idle"})
        t = Transcript(self.agy_home, CID_A)
        t.board("t001", self.now[0] - 70, "历史")
        t.final("历史", self.now[0] - 60)
        p = self.run_cli("--once", "--conversation", CID_A)
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertIn("从文件末尾", p.stdout)
        t.board("t001", time.time(), "命令行")
        t.final("命令行跑的", time.time())
        p = self.run_cli("--once", "--conversation", CID_A)
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertIn("：t001 已追加 m-002", p.stdout)
        self.assertEqual(self.texts("t001"), ["命令行跑的"])
        self.assertIs(self.threads()["t001"]["working"], False)

        fd = self.mod.acquire_lock(self.state_path + ".lock")
        try:
            p = self.run_cli("--once", "--conversation", CID_A)
        finally:
            os.close(fd)
        self.assertNotEqual(p.returncode, 0)
        self.assertIn("已经有一个同步进程", p.stderr)


class TestSuperEmptyFallback(SyncTestBase):
    """Super 自身空回复 / ERROR 终态防假死兜底。"""

    def test_empty_and_error_final_replies_write_fallback_and_release_working(self):
        self.set_thread("t001", working=True, meta={"run_state": "idle"})
        self.set_thread("t002", working=True, meta={"run_state": "working"})
        self.set_thread("t003", working=True, meta={"run_state": "ended"})
        t, s = self.start()

        t.board("t001", self.later(1), "这点没太听懂")
        t.add({"source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE",
               "created_at": iso(self.later(1)), "content": "\n"})
        t.board("t002", self.later(1), "查下状态")
        t.add({"source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE",
               "created_at": iso(self.later(1)), "content": None})
        t.board("t003", self.later(1), "再试试")
        t.add({"source": "MODEL", "type": "PLANNER_RESPONSE", "status": "ERROR",
               "created_at": iso(self.later(1)), "content": ""})
        t.user("终端直聊", self.later(1))
        t.add({"source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE",
               "created_at": iso(self.later(1)), "content": "  \n"})

        self.assertEqual(s.tick(), 3)
        self.assertEqual(self.texts("t001"), [self.mod.SUPER_EMPTY_FALLBACK])
        self.assertEqual(self.texts("t002"), [self.mod.SUPER_EMPTY_FALLBACK])
        self.assertEqual(self.texts("t003"), [self.mod.SUPER_ERROR_FALLBACK])
        self.assertIs(self.threads()["t001"]["working"], False)
        self.assertIs(self.threads()["t002"]["working"], True)
        self.assertIs(self.threads()["t003"]["working"], False)
        self.assertGreaterEqual(sum("返回空正文/异常" in l for l in self.logs), 4, self.logs)
        self.assertEqual(s.tick(), 0)
        self.assertEqual(len(self.texts("t001")), 1)

    def test_auto_report_headers_bind_super_round(self):
        t, s = self.start()
        for tid, hdr in (("t001", f"【t001·汇报】[cwd={WORK_CWD} | kind=agy]\n已完成"),
                         ("t002", f"【t002·空回复】[cwd={WORK_CWD} | kind=claude]\n空"),
                         ("t003", f"【t003·异常】[cwd={WORK_CWD} | kind=claude]\n挂了")):
            t.user(hdr, self.later(1))
            t.final(f"收到 {tid}", self.later(1))
        self.assertEqual(s.tick(), 3)
        self.assertEqual(self.texts("t001"), ["收到 t001"])
        self.assertEqual(self.texts("t002"), ["收到 t002"])
        self.assertEqual(self.texts("t003"), ["收到 t003"])


class TestAgyHeadlessSpoolDelivery(SyncTestBase):
    """AGY Headless Worker Spool 消费：_record_completion 落盘 messages.json → spool 入队 → Stage 3 投递 Super。"""

    def setUp(self):
        super().setUp()
        self.events_dir = os.path.join(os.path.dirname(self.state_path), "thread-events")
        self.threads_dir = os.path.join(self.tmp.name, "threads")
        self.team.super = {"agent": "agy", "pane_id": "w8:p0", "agent_status": "idle"}

    def _spec(self, tid, run_id, **extra):
        spec = {
            "tid": tid,
            "run_id": run_id,
            "threads_file": self.board,
            "threads_dir": self.threads_dir,
            "events_dir": self.events_dir,
            "cwd": WORK_CWD,
            "model": "gemini-2.5-pro",
            "effort": "high",
            "level": "L2",
        }
        spec.update(extra)
        return spec

    def test_old_agy_partial_spool_and_pending_are_quiet(self):
        self.set_thread("t001", meta={"run_state": "working", "run_id": "old", "kind": "agy",
                                      "last_output_id": "m-002"})
        thread_store.append_message(self.board, "t001", role="thread_to_super", text="【后台任务仍在运行】\n等待旧任务")
        agy_worker._write_spool_notification(self.events_dir, {
            "source": "agy-headless", "tid": "t001", "msg_id": "m-002", "run_id": "old",
            "kind": "partial", "body_short": "等待旧任务"})
        s = self.syncer(conversation=CID_A)
        s._enqueue_delivery(key="w:agy-headless|t002|older|m-002", tid="t002", kind="partial",
                            body_short="等待", now=self.now[0])
        s.tick()
        self.assertEqual(self.team.prompted, [])
        self.assertEqual(self.threads()["t001"]["meta"]["agy_progress"], "等待旧任务")
        self.assertEqual(os.listdir(self.events_dir), [])
        self.assertEqual(self.state()["pending_deliveries"], [])

    def test_agy_progress_is_quiet_and_only_explicit_decisions_interrupt(self):
        self.set_thread("t001", meta={"workers": {"audit": {
            "kind": "agy", "run_state": "working", "run_id": "current", "worker_pid": 9876}}})
        target = thread_store.worker_target("t001", "audit")
        def record(text, kind="partial", run="current"):
            return agy_worker._record_completion(
                self._spec(target, run, cli_kind="agy"), kind=kind, text=text,
                conversation_id=CID_W1, duration_seconds=None, usage=None, exit_code=0)
        s = self.syncer(conversation=CID_A)
        for i in range(12):
            record(f"等待 {i}")
        record("过期", run="old")
        s.tick()
        self.assertEqual(self.team.prompted, [])
        self.assertEqual(self.worker_outputs("t001"), [])
        meta = self.threads()["t001"]["meta"]["workers"]["audit"]
        self.assertEqual(meta["agy_progress"], "等待 11")
        record("【需要决策】请选择 A 或 B")
        s.tick()
        self.assertIn("【t001·audit·需要决策】", self.team.prompted[0][1])
        self.assertEqual(self.mod.trigger_thread(self.team.prompted[0][1]), "t001")
        self.assertEqual(self.mod.trigger_worker(self.team.prompted[0][1]), "audit")
        meta = self.threads()["t001"]["meta"]["workers"]["audit"]
        self.assertEqual((meta["worker_pid"], meta["run_state"]), (9876, "working"))
        record("结束", "auto")
        record("不应回写")
        s.tick()
        self.assertEqual(len(self.team.prompted), 2)
        self.assertIn("【t001·audit·汇报】", self.team.prompted[1][1])
        self.assertNotIn("agy_progress", self.threads()["t001"]["meta"]["workers"]["audit"])

    def test_codex_pty_native_notify_fifo_survives_restart_and_duplicate_spool(self):
        from lib import codex_worker
        self.set_thread("t002", working=True, meta={
            "kind": "codex", "cwd": WORK_CWD, "runner": "codex-pty", "run_id": "binding",
            "pane_id": "w2:p5", "run_state": "working", "turn_id": "dispatch",
            "codex_input": codex_worker.prompt_digest("follow up"),
        })
        data = {"type": "agent-turn-complete", "thread-id": CID_W2, "turn-id": CID_B,
                "input-messages": ["initial", "follow up"], "last-assistant-message": "corrected"}
        args = ("t002", "binding", self.board, self.threads_dir, self.events_dir, "w2:p5")
        codex_worker.complete(*args, data)
        codex_worker.complete(*args, data)
        self.assertEqual(len(self.worker_outputs("t002")), 1)
        self.assertEqual(self.threads()["t002"]["meta"]["run_state"], "idle")
        self.assertEqual(len(os.listdir(self.events_dir)), 1)
        path = os.path.join(self.events_dir, os.listdir(self.events_dir)[0])
        with open(path) as f:
            event = f.read()
        self.team.super["agent_status"] = "working"
        self.syncer(conversation=CID_A).tick()
        self.assertEqual(len(self.state()["pending_deliveries"]), 1)
        self.assertEqual(self.team.prompted, [])
        with open(path, "w") as f:
            f.write(event)
        self.team.super["agent_status"] = "idle"
        s = self.syncer(conversation=CID_A)
        s.tick()
        s.tick()
        self.assertEqual(len(self.team.prompted), 1)
        self.assertIn("【t002·汇报】", self.team.prompted[0][1])
        self.assertTrue(self.team.prompted[0][1].endswith("corrected"))
        self.assertEqual(self.state()["pending_deliveries"], [])

    def test_report_submission_requires_confirmation_and_does_not_repeat_ambiguous_delivery(self):
        s = self.syncer(conversation=CID_A)
        for tid in ("t001", "t002"):
            s._enqueue_delivery(key=tid, tid=tid, msg_id="m-002", kind="auto",
                                body_short="worker result", now=self.now[0])

        failure = self.team.HerdrError("prompt stalled")
        failure.code = "agent_blocked"
        self.team.prompt_fail = failure
        s.tick()
        self.assertEqual(len(self.state()["pending_deliveries"]), 2)
        self.assertEqual(self.state()["pending_deliveries"][0]["attempts"], 0)

        failure.code = "agent_prompt_stalled"
        s.tick()
        self.assertEqual([m["tid"] for m in self.state()["pending_deliveries"]], ["t002"])
        self.assertTrue(any("t001/m-002 未确认" in line for line in self.logs))

        self.team.prompt_fail = None
        self.syncer(conversation=CID_A).tick()
        self.assertEqual(self.state()["pending_deliveries"], [])
        self.assertEqual(len(self.team.prompted), 1)
        self.assertIn("【t002·汇报】", self.team.prompted[0][1])
        self.assertEqual(self.team.prompt_options[-1],
                         ("--wait", "--until", "working", "--timeout", str(self.mod.DELIVER_CONFIRM_MS)))

    def test_agy_and_codex_headless_spool_short_and_long_delivery(self):
        t0 = self.now[0]
        self.set_thread("t001", working=True, meta={
            "kind": "agy", "cwd": WORK_CWD, "run_state": "working", "run_id": "run-short-1",
            "run_started": local_sec(t0), "turn_started": local_sec(t0), "last_active": local_sec(t0),
        })
        self.set_thread("t002", working=True, meta={
            "kind": "codex", "cwd": WORK_CWD, "run_state": "working", "run_id": "run-long-1",
            "run_started": local_sec(t0), "turn_started": local_sec(t0), "last_active": local_sec(t0),
        })

        # Short output (< 5 non-empty lines, <= 1200 chars) -> inline delivery
        msg_id1, recorded1 = agy_worker._record_completion(
            self._spec("t001", "run-short-1"),
            kind="auto",
            text="极快首轮交付：全部通过。",
            conversation_id=CID_W1,
            duration_seconds=4.5,
            usage={"input_tokens": 120, "output_tokens": 45},
            exit_code=0,
        )
        self.assertTrue(recorded1)
        self.assertEqual(msg_id1, "m-002")

        # Long output (>= 5 non-empty lines) -> panel show --output pointer
        long_text = "\n".join([f"检查项 {i}：通过" for i in range(1, 8)])
        msg_id2, recorded2 = agy_worker._record_completion(
            self._spec("t002", "run-long-1", cli_kind="codex"),
            kind="auto",
            text=long_text,
            conversation_id=CID_W2,
            duration_seconds=12.25,
            usage={"input_tokens": 500, "output_tokens": 200},
            exit_code=0,
        )
        self.assertTrue(recorded2)
        self.assertEqual(msg_id2, "m-002")

        # Verify threads.json + messages.json + no legacy reports.md/last-report.md
        th1 = self.threads()["t001"]
        self.assertEqual(th1["meta"]["run_state"], "idle")
        self.assertEqual(th1["meta"]["session_id"], CID_W1)
        self.assertNotIn("messages", th1)
        self.assertFalse(os.path.exists(os.path.join(self.threads_dir, "t001.d", "reports.md")))
        self.assertFalse(os.path.exists(os.path.join(self.threads_dir, "t001.d", "last-report.md")))
        w1 = self.worker_outputs("t001")
        self.assertEqual(len(w1), 1)
        self.assertEqual(w1[0]["id"], msg_id1)
        self.assertEqual(w1[0]["text"], "极快首轮交付：全部通过。")
        self.assertEqual(w1[0]["meta"]["source"], "agy")
        self.assertEqual(w1[0]["meta"]["model"], "gemini-2.5-pro")
        self.assertEqual(w1[0]["meta"]["session_id"], CID_W1)

        s = self.syncer(conversation=CID_A)
        # First tick consumes both spool files into pending_deliveries and delivers the first
        s.tick()
        self.assertEqual(os.listdir(self.events_dir), [])
        self.assertEqual(len(self.team.prompted), 1)
        self.assertEqual(
            self.team.prompted[0][1],
            f"【t001·汇报】[cwd={WORK_CWD} | kind=agy]\n极快首轮交付：全部通过。",
        )
        with open(os.path.join(os.path.dirname(self.board), "active-thread.json"), encoding="utf-8") as f:
            self.assertEqual(json.load(f)["thread_id"], "t001")

        # Second tick delivers the second queued item (long output pointer)
        s.tick()
        self.assertEqual(len(self.team.prompted), 2)
        long_prompt = self.team.prompted[1][1]
        self.assertIn("【t002·汇报】", long_prompt)
        self.assertIn("kind=codex", long_prompt)
        self.assertEqual(len(self.worker_outputs("t002")), 1)
        s.tick()
        self.assertEqual(len(self.team.prompted), 2)
        self.assertIn(f"output: panel show t002 --output {msg_id2}", long_prompt)
        self.assertIn(f"messages.json#{msg_id2}", long_prompt)
        self.assertNotIn("reports.md", long_prompt)
        self.assertNotIn("last-report.md", long_prompt)
        self.assertNotIn("检查项 7", long_prompt)
        self.assertEqual(self.state()["pending_deliveries"], [])

        # Real panel show --output prints full text
        out_res = subprocess.run([sys.executable, PANEL, "show", "t002", "--output", msg_id2],
                                 capture_output=True, text=True, timeout=15)
        self.assertEqual(out_res.returncode, 0, out_res.stderr)
        self.assertEqual(out_res.stdout.rstrip("\n"), long_text)

    def test_agy_headless_spool_dedup_empty_error_fencing_dry_run_corrupt_and_stale(self):
        t0 = self.now[0]
        self.set_thread("t001", working=True, meta={
            "kind": "agy", "cwd": WORK_CWD, "run_state": "working", "run_id": "run-active",
        })
        # Stale run_id is fenced off and does not write or emit spool
        stale_mid, stale_ok = agy_worker._record_completion(
            self._spec("t001", "run-stale"),
            kind="auto",
            text="旧进程迟到结果",
            conversation_id=CID_W1,
            duration_seconds=1.0,
            usage=None,
            exit_code=0,
        )
        self.assertFalse(stale_ok)
        self.assertIsNone(stale_mid)
        self.assertEqual(self.worker_outputs("t001"), [])

        # Empty output
        mid_empty, ok_empty = agy_worker._record_completion(
            self._spec("t001", "run-active"),
            kind="empty",
            text="   ",
            conversation_id=CID_W1,
            duration_seconds=2.0,
            usage=None,
            exit_code=0,
        )
        self.assertTrue(ok_empty)
        self.assertEqual(mid_empty, "m-002")

        # Dry-run leaves spool untouched and does not prompt Super
        s_dry = self.syncer(conversation=CID_A, dry_run=True)
        s_dry.tick()
        self.assertEqual(self.team.prompted, [])
        self.assertEqual(len(os.listdir(self.events_dir)), 1)

        # Normal run consumes empty event
        s = self.syncer(conversation=CID_A)
        s.tick()
        self.assertEqual(len(self.team.prompted), 1)
        self.assertIn("【t001·空回复】", self.team.prompted[0][1])
        self.assertEqual(self.worker_outputs("t001")[-1]["meta"]["status"], "empty")

        # Duplicate spool event with same key is skipped
        dup_key = f"w:agy-headless|t001|run-active|{mid_empty}"
        dup_path = os.path.join(self.events_dir, f"{int(t0 * 1000)}-dup.json")
        with open(dup_path, "w", encoding="utf-8") as f:
            json.dump({
                "version": 1, "source": "agy-headless", "already_recorded": True,
                "tid": "t001", "run_id": "run-active", "msg_id": mid_empty,
                "kind": "empty", "body_short": "duplicate", "key": dup_key, "ts": t0,
            }, f)
        s.tick()
        self.assertEqual(len(self.team.prompted), 1)
        self.assertFalse(os.path.exists(dup_path))

        # Error completion via agy_worker
        self.set_thread("t002", working=True, meta={
            "kind": "agy", "cwd": WORK_CWD, "run_state": "working", "run_id": "run-err",
        })
        mid_err, ok_err = agy_worker._record_completion(
            self._spec("t002", "run-err"),
            kind="error",
            text="",
            conversation_id=CID_W2,
            duration_seconds=1.5,
            usage=None,
            exit_code=2,
            error_detail="quota_exceeded",
        )
        self.assertTrue(ok_err)
        self.assertEqual(mid_err, "m-002")
        s.tick()
        self.assertEqual(len(self.team.prompted), 2)
        self.assertIn("【t002·异常】", self.team.prompted[-1][1])
        self.assertIn("quota_exceeded", self.team.prompted[-1][1])
        self.assertEqual(self.worker_outputs("t002")[-1]["meta"]["status"], "error")
        self.assertEqual(self.worker_outputs("t002")[-1]["meta"]["exit_code"], 2)

        # Corrupt JSON moved to .bad, stale event (>12h) discarded
        bad_path = os.path.join(self.events_dir, "001-corrupt.json")
        with open(bad_path, "w", encoding="utf-8") as f:
            f.write("{broken json")
        stale_path = os.path.join(self.events_dir, "002-stale.json")
        with open(stale_path, "w", encoding="utf-8") as f:
            json.dump({
                "version": 1, "source": "agy-headless", "already_recorded": True,
                "tid": "t001", "kind": "auto", "body_short": "too old",
                "key": "w:agy-headless|t001|old|m-999", "ts": t0 - self.mod.MAX_AGE_SEC - 60,
            }, f)
        s.tick()
        self.assertTrue(os.path.exists(f"{bad_path}.bad"))
        self.assertFalse(os.path.exists(stale_path))
        self.assertEqual(len(self.team.prompted), 2)

class TestClaudeHookAutoReport(SyncTestBase):
    """Claude 进程级 Stop / StopFailure Hook 写 spool → 同步守护统一消费。"""

    def setUp(self):
        super().setUp()
        self.hook = load_hook()
        self.events_dir = os.path.join(os.path.dirname(self.state_path), "thread-events")
        self.team.super = {"agent": "agy", "pane_id": "w8:p0", "agent_status": "idle"}

    def _run_hook(self, payload, env_extra=None):
        env = dict(os.environ, SUPER_THREAD_EVENTS_DIR=self.events_dir)
        env.pop("HERDR_PANE_ID", None)
        if env_extra:
            env.update(env_extra)
        p = subprocess.run([sys.executable, HOOK_SCRIPT], input=json.dumps(payload),
                           capture_output=True, text=True, env=env, timeout=15)
        self.assertEqual(p.returncode, 0, p.stderr)
        return p

    def test_hook_resolve_events_dir_precedence(self):
        h = self.hook
        self.assertEqual(
            h.resolve_events_dir(events_dir="/tmp/explicit-events", env={"SUPER_THREAD_EVENTS_DIR": "/tmp/env-ev"}),
            os.path.abspath("/tmp/explicit-events"),
        )
        self.assertEqual(
            h.resolve_events_dir(env={"SUPER_THREAD_EVENTS_DIR": "/tmp/env-ev", "SUPER_HOME": "/tmp/sh"}),
            os.path.abspath("/tmp/env-ev"),
        )
        self.assertEqual(
            h.resolve_events_dir(env={"SUPER_HOME": "/tmp/sh", "SUPER_DIR": "/tmp/sd"}),
            os.path.abspath("/tmp/sh/jobs/thread-events"),
        )
        self.assertEqual(
            h.resolve_events_dir(env={"SUPER_DIR": "/tmp/sd"}),
            os.path.abspath("/tmp/sd/jobs/thread-events"),
        )
        # SUPER_HOOK_ROLE=super resolves to SUPER_SUPER_EVENTS_DIR > SUPER_HOME/jobs/super-events
        self.assertEqual(
            h.resolve_events_dir(env={
                "SUPER_HOOK_ROLE": "super",
                "SUPER_THREAD_EVENTS_DIR": "/tmp/worker-ignored",
                "SUPER_SUPER_EVENTS_DIR": "/tmp/super-ev",
                "SUPER_HOME": "/tmp/sh",
            }),
            os.path.abspath("/tmp/super-ev"),
        )
        self.assertEqual(
            h.resolve_events_dir(env={
                "SUPER_HOOK_ROLE": "super",
                "SUPER_THREAD_EVENTS_DIR": "/tmp/worker-ignored",
                "SUPER_HOME": "/tmp/sh",
            }),
            os.path.abspath("/tmp/sh/jobs/super-events"),
        )
        ev_w = h.build_event({"hook_event_name": "Stop", "session_id": CID_CLAUDE, "last_assistant_message": "ok"}, env={})
        self.assertEqual(ev_w["role"], "worker")
        ev_s = h.build_event(
            {"hook_event_name": "Stop", "session_id": CID_CLAUDE, "last_assistant_message": "ok"},
            env={"SUPER_HOOK_ROLE": "super"},
        )
        self.assertEqual(ev_s["role"], "super")

    def test_hook_forwards_background_tasks_crons_and_filters_stop_hook_active(self):
        base = {"hook_event_name": "Stop", "session_id": CID_CLAUDE, "last_assistant_message": "等待后台完成"}
        for patch in (
            {"stop_hook_active": True},
            {"hook_event_name": "SubagentStop"},
        ):
            self._run_hook(dict(base, **patch))
        self.assertFalse(os.path.exists(self.events_dir) and os.listdir(self.events_dir))

        self._run_hook(dict(
            base,
            background_tasks=[{"id": "br9rq1bc6", "type": "shell", "status": "running", "description": "Mac probe"}],
            session_crons=[{"id": "c1", "schedule": "*/5 * * * *", "description": "ignored long prompt"}],
        ))
        files = sorted(os.listdir(self.events_dir))
        self.assertEqual(len(files), 1)
        with open(os.path.join(self.events_dir, files[0]), encoding="utf-8") as f:
            ev = json.load(f)
        self.assertEqual(ev["background_tasks"], [{"id": "br9rq1bc6", "type": "shell", "status": "running", "description": "Mac probe"}])
        self.assertEqual(ev["session_crons"], [{"id": "c1", "schedule": "*/5 * * * *", "description": "ignored long prompt"}])

    def test_named_worker_hook_returns_once_to_original_thread(self):
        self.set_thread("t001", working=True, meta={
            "kind": "codex", "run_state": "working",
            "workers": {"audio": {"kind": "claude", "cwd": WORK_CWD, "pane_id": "w8:p10",
                                  "run_state": "working", "session_id": CID_CLAUDE}},
        })
        sync = self.syncer(conversation=CID_A)
        for _ in range(2):
            self._run_hook({"hook_event_name": "Stop", "session_id": CID_CLAUDE,
                            "last_assistant_message": "已修复"})
            sync.tick()
        meta = self.threads()["t001"]["meta"]
        self.assertEqual(meta["run_state"], "working")
        self.assertEqual(meta["workers"]["audio"]["run_state"], "idle")
        self.assertEqual([o["meta"]["worker_name"] for o in self.worker_outputs("t001")], ["audio"])
        self.assertEqual(len(self.team.prompted), 1)
        text = self.team.prompted[0][1]
        self.assertTrue(text.startswith("【t001·audio·汇报】"), text)
        self.assertEqual(self.mod.trigger_thread(text), "t001")
        self.assertEqual(self.mod.trigger_worker(text), "audio")
        self.assertEqual(self.mod.trigger_worker("【t001·audio·异常】"), "audio")
        self.assertEqual(sync._delivery_context("t001")[0], "default")

    def test_claude_stop_empty_failure_dedup_and_idle_gate(self):
        tpath = os.path.join(self.tmp.name, "claude.jsonl")
        with open(tpath, "w", encoding="utf-8") as f:
            f.write(json.dumps({"uuid": "u-1", "type": "assistant"}) + "\n")
        self.set_thread("t001", working=True, meta={
            "kind": "claude", "cwd": WORK_CWD, "pane_id": "w8:p10",
            "run_state": "working", "session_id": CID_CLAUDE,
        })
        self.set_thread("t003", working=True, meta={
            "kind": "claude", "cwd": WORK_CWD, "pane_id": "w8:p28",
            "run_state": "working", "session_id": "be2588b1-040c-429c-975d-cd20297b3f51",
        })

        self._run_hook({"hook_event_name": "Stop", "session_id": CID_CLAUDE,
                        "transcript_path": tpath, "last_assistant_message": "已修复"})
        s = self.syncer(conversation=CID_A)
        s.tick()
        self.assertEqual(self.threads()["t001"]["meta"]["run_state"], "idle")
        self.assertEqual(self.threads()["t003"]["meta"]["run_state"], "working")
        self.assertEqual(os.listdir(self.events_dir), [])
        self.assertEqual(len(self.team.prompted), 1)
        self.assertEqual(self.team.prompted[0][1], f"【t001·汇报】[cwd={WORK_CWD} | kind=claude]\n已修复")
        t1_dir = os.path.join(self.tmp.name, "threads", "t001.d")
        self.assertFalse(os.path.exists(os.path.join(t1_dir, "last-report.md")))
        self.assertFalse(os.path.exists(os.path.join(t1_dir, "reports.md")))
        w1 = self.worker_outputs("t001")
        self.assertEqual(len(w1), 1)
        self.assertEqual(w1[0]["text"], "已修复")
        self.assertEqual(w1[0]["meta"]["source"], "claude")
        self.assertEqual(w1[0]["meta"]["status"], "auto")
        self.assertEqual(w1[0]["meta"]["session_id"], CID_CLAUDE)
        self.assertEqual(w1[0]["meta"]["segments"], 1)
        self.assertEqual(len(w1[0]["meta"]["anchors"]), 1)

        # Idle gate: heat-window chat when run_state is idle must NOT record or deliver
        self._run_hook({"hook_event_name": "Stop", "session_id": CID_CLAUDE,
                        "transcript_path": tpath, "last_assistant_message": "热窗闲聊回复"})
        s.tick()
        self.assertEqual(len(self.team.prompted), 1)
        self.assertEqual(len(self.worker_outputs("t001")), 1)
        self.assertEqual(os.listdir(self.events_dir), [])

        # Long output (>= 5 non-empty lines) delivers panel show --output pointer instead of full inline text
        self.set_thread("t001", working=True, meta={"run_state": "working"})
        with open(tpath, "a", encoding="utf-8") as f:
            f.write(json.dumps({"uuid": "u-2", "type": "assistant"}) + "\n")
        long_text = "\n".join([f"步骤 {i}：验证通过" for i in range(1, 7)])
        self._run_hook({"hook_event_name": "Stop", "session_id": CID_CLAUDE,
                        "transcript_path": tpath, "last_assistant_message": long_text})
        s.tick()
        self.assertEqual(len(self.team.prompted), 2)
        self.assertEqual(self.threads()["t001"]["meta"]["run_state"], "idle")
        w1 = self.worker_outputs("t001")
        self.assertEqual(len(w1), 2)
        long_msg_id = w1[-1]["id"]
        self.assertEqual(w1[-1]["text"], long_text)
        long_prompt = self.team.prompted[-1][1]
        self.assertIn(f"output: panel show t001 --output {long_msg_id}", long_prompt)
        self.assertIn(f"messages.json#{long_msg_id}", long_prompt)
        self.assertNotIn("reports.md", long_prompt)
        self.assertNotIn("last-report.md", long_prompt)
        self.assertNotIn("步骤 6", long_prompt)
        # Real panel show --output retrieves the exact full worker output
        out_res = subprocess.run([sys.executable, PANEL, "show", "t001", "--output", long_msg_id],
                                 capture_output=True, text=True, timeout=15)
        self.assertEqual(out_res.returncode, 0, out_res.stderr)
        self.assertEqual(out_res.stdout.rstrip("\n"), long_text)

        # Empty stop
        self.set_thread("t002", working=True, meta={
            "kind": "claude", "cwd": WORK_CWD, "pane_id": "w8:p20", "run_state": "working",
        })
        self._run_hook({"hook_event_name": "Stop", "session_id": "", "transcript_path": tpath,
                        "last_assistant_message": "  "}, env_extra={"HERDR_PANE_ID": "w8:p20"})
        s.tick()
        self.assertIn("【t002·空回复】", self.team.prompted[-1][1])
        self.assertEqual(self.threads()["t002"]["meta"]["run_state"], "idle")
        w2 = self.worker_outputs("t002")
        self.assertEqual(len(w2), 1)
        self.assertEqual(w2[-1]["meta"]["status"], "empty")

        # StopFailure error: deferred during settle window, consumed once settle passes
        self.set_thread("t002", working=True, meta={"run_state": "working"})
        self._run_hook({"hook_event_name": "StopFailure", "session_id": "", "error": "rate_limit",
                        "error_details": "429 too many requests"}, env_extra={"HERDR_PANE_ID": "w8:p20"})
        prompted_before_sf = len(self.team.prompted)
        self.now[0] = time.time()
        s.tick()
        self.assertEqual(len(self.team.prompted), prompted_before_sf)
        self.assertEqual(self.threads()["t002"]["meta"]["run_state"], "working")
        self.assertEqual(len(os.listdir(self.events_dir)), 1)

        self.now[0] = time.time() + self.mod.STOP_FAILURE_SETTLE_SEC + 1
        s.tick()
        self.assertIn("【t002·异常】", self.team.prompted[-1][1])
        self.assertIn("rate_limit", self.team.prompted[-1][1])
        th2_meta = self.threads()["t002"]["meta"]
        self.assertEqual(th2_meta["run_state"], "idle")
        self.assertEqual(th2_meta["last_idle_reason"], "stop_failure")
        w2 = self.worker_outputs("t002")
        self.assertEqual(len(w2), 2)
        self.assertEqual(w2[-1]["meta"]["status"], "error")
        self.assertIn("rate_limit", w2[-1]["meta"]["error"])

    def test_claude_worker_multi_response_appends_to_same_message_and_bg_lifecycle(self):
        tpath = os.path.join(self.tmp.name, "claude-multi.jsonl")
        with open(tpath, "w", encoding="utf-8") as f:
            f.write(json.dumps({"uuid": "u-1", "type": "assistant"}) + "\n")
        self.set_thread("t001", working=True, meta={
            "kind": "claude", "cwd": WORK_CWD, "pane_id": "w44:p1",
            "run_state": "working", "session_id": CID_CLAUDE, "turn_id": "turn-1",
        })
        s = self.syncer(conversation=CID_A)

        # 1) Stop with active background shell: writes m-001 immediately, keeps working, sends 阶段汇报
        self._run_hook({
            "hook_event_name": "Stop",
            "session_id": CID_CLAUDE,
            "transcript_path": tpath,
            "last_assistant_message": "第一段主评审结论",
            "background_tasks": [{"id": "br9rq1bc6", "type": "shell", "status": "running", "description": "Mac probe"}],
        })
        s.tick()
        th = self.threads()["t001"]
        self.assertEqual(th["meta"]["run_state"], "working")
        self.assertTrue(th["meta"].get("has_pending_bg"))
        outs = self.worker_outputs("t001")
        self.assertEqual(len(outs), 1)
        mid = outs[0]["id"]
        self.assertEqual(th["meta"]["turn_output_msg_id"], mid)
        self.assertEqual(outs[0]["meta"]["status"], "partial")
        self.assertEqual(outs[0]["meta"]["turn_id"], "turn-1")
        self.assertEqual(outs[0]["meta"]["segments"], 1)
        self.assertEqual(len(self.team.prompted), 1)
        self.assertIn("【t001·阶段汇报】", self.team.prompted[0][1])
        self.assertIn("br9rq1bc6", self.team.prompted[0][1])
        self.assertEqual(self.mod.trigger_thread(self.team.prompted[0][1]), "t001")

        # 2) Empty Stop while background work still running: silent (no write, no notify)
        with open(tpath, "a", encoding="utf-8") as f:
            f.write(json.dumps({"uuid": "u-2", "type": "assistant"}) + "\n")
        self._run_hook({
            "hook_event_name": "Stop",
            "session_id": CID_CLAUDE,
            "transcript_path": tpath,
            "last_assistant_message": "   ",
            "background_tasks": [{"id": "br9rq1bc6", "type": "shell", "status": "running"}],
        })
        s.tick()
        self.assertEqual(len(self.worker_outputs("t001")), 1)
        self.assertEqual(self.worker_outputs("t001")[0]["text"], "第一段主评审结论")
        self.assertEqual(len(self.team.prompted), 1)
        self.assertEqual(self.threads()["t001"]["meta"]["run_state"], "working")

        # 3) Follow-up Stop while background work still running: appends into SAME message m-001
        with open(tpath, "a", encoding="utf-8") as f:
            f.write(json.dumps({"uuid": "u-3", "type": "assistant"}) + "\n")
        self._run_hook({
            "hook_event_name": "Stop",
            "session_id": CID_CLAUDE,
            "transcript_path": tpath,
            "last_assistant_message": "第二段补充实测数据",
            "background_tasks": [{"id": "br9rq1bc6", "type": "shell", "status": "running"}],
        })
        s.tick()
        outs = self.worker_outputs("t001")
        self.assertEqual(len(outs), 1)
        self.assertEqual(outs[0]["id"], mid)
        self.assertEqual(outs[0]["meta"]["segments"], 2)
        self.assertIn("第一段主评审结论", outs[0]["text"])
        self.assertIn("第二段补充实测数据", outs[0]["text"])
        self.assertEqual(len(self.team.prompted), 2)

        # 4) Replay same anchor/text even with seen_set cleared -> anchor idempotency blocks duplicate append
        s.seen_set.clear()
        s.state["seen"] = []
        self._run_hook({
            "hook_event_name": "Stop",
            "session_id": CID_CLAUDE,
            "transcript_path": tpath,
            "last_assistant_message": "第二段补充实测数据",
            "background_tasks": [{"id": "br9rq1bc6", "type": "shell", "status": "running"}],
        })
        s.tick()
        outs_after_replay = self.worker_outputs("t001")
        self.assertEqual(outs_after_replay[0]["meta"]["segments"], 2)
        self.assertEqual(outs_after_replay[0]["text"], outs[0]["text"])
        self.assertEqual(len(self.team.prompted), 2)

        # 5) Final empty Stop after background clears -> transitions to idle WITHOUT overwriting m-001
        with open(tpath, "a", encoding="utf-8") as f:
            f.write(json.dumps({"uuid": "u-4", "type": "assistant"}) + "\n")
        self._run_hook({
            "hook_event_name": "Stop",
            "session_id": CID_CLAUDE,
            "transcript_path": tpath,
            "last_assistant_message": "",
            "background_tasks": [],
        })
        s.tick()
        th_done = self.threads()["t001"]
        self.assertEqual(th_done["meta"]["run_state"], "idle")
        self.assertNotIn("has_pending_bg", th_done["meta"])
        self.assertNotIn("turn_output_msg_id", th_done["meta"])
        outs_final = self.worker_outputs("t001")
        self.assertEqual(len(outs_final), 1)
        self.assertEqual(outs_final[0]["meta"]["status"], "auto")
        self.assertIn("第一段主评审结论", outs_final[0]["text"])
        self.assertIn("第二段补充实测数据", outs_final[0]["text"])
        self.assertNotIn("空正文", outs_final[0]["text"])
        self.assertEqual(len(self.team.prompted), 3)
        self.assertIn("【t001·汇报】", self.team.prompted[-1][1])
        self.assertNotIn("空回复", self.team.prompted[-1][1])

    def test_claude_worker_delivery_coalescing_and_turn_isolation(self):
        tpath = os.path.join(self.tmp.name, "claude-coalesce.jsonl")
        with open(tpath, "w", encoding="utf-8") as f:
            f.write(json.dumps({"uuid": "u-1", "type": "assistant"}) + "\n")
        self.team.super = {"agent": "agy", "pane_id": "w8:p0", "agent_status": "working"}
        self.set_thread("t001", working=True, meta={
            "kind": "claude", "cwd": WORK_CWD, "pane_id": "w44:p1",
            "run_state": "working", "session_id": CID_CLAUDE, "turn_id": "turn-A",
        })
        s = self.syncer(conversation=CID_A)

        # While Super is busy, Stop #1 (short, with bg) and Stop #2 (long, bg cleared) coalesce into 1 queue entry
        self._run_hook({
            "hook_event_name": "Stop",
            "session_id": CID_CLAUDE,
            "transcript_path": tpath,
            "last_assistant_message": "短阶段输出",
            "background_tasks": [{"id": "b1", "type": "subagent", "status": "running"}],
        })
        s.tick()
        self.assertEqual(len(self.state()["pending_deliveries"]), 1)

        with open(tpath, "a", encoding="utf-8") as f:
            f.write(json.dumps({"uuid": "u-2", "type": "assistant"}) + "\n")
        long_tail = "\n".join([f"长补充 {i}" for i in range(1, 7)])
        self._run_hook({
            "hook_event_name": "Stop",
            "session_id": CID_CLAUDE,
            "transcript_path": tpath,
            "last_assistant_message": long_tail,
            "background_tasks": [],
        })
        s.tick()
        self.assertEqual(len(self.state()["pending_deliveries"]), 1)
        outs = self.worker_outputs("t001")
        self.assertEqual(len(outs), 1)
        mid = outs[0]["id"]

        self.team.super["agent_status"] = "idle"
        s.tick()
        self.assertEqual(len(self.team.prompted), 1)
        self.assertIn("【t001·汇报】", self.team.prompted[0][1])
        self.assertIn(f"output: panel show t001 --output {mid}", self.team.prompted[0][1])

        # New turn (turn-B) creates a fresh thread_to_super message m-002 rather than appending to m-001
        self.set_thread("t001", working=True, meta={"run_state": "working", "turn_id": "turn-B"})
        with open(tpath, "a", encoding="utf-8") as f:
            f.write(json.dumps({"uuid": "u-3", "type": "assistant"}) + "\n")
        self._run_hook({
            "hook_event_name": "Stop",
            "session_id": CID_CLAUDE,
            "transcript_path": tpath,
            "last_assistant_message": "新一轮独立回复",
            "background_tasks": [],
        })
        s.tick()
        outs2 = self.worker_outputs("t001")
        self.assertEqual(len(outs2), 2)
        self.assertNotEqual(outs2[-1]["id"], mid)
        self.assertEqual(outs2[-1]["text"], "新一轮独立回复")

    def _write_worker_spool(self, filename, ev):
        os.makedirs(self.events_dir, exist_ok=True)
        path = os.path.join(self.events_dir, filename)
        with open(path, "w", encoding="utf-8") as f:
            json.dump(ev, f, ensure_ascii=False)
        return path

    def test_subagent_agent_id_filtered_in_hook_and_spool_defense_in_depth(self):
        h = self.hook
        # 1) Hook build_event drops both StopFailure and Stop when agent_id is non-empty, for worker & super roles
        for role_env in ({}, {"SUPER_HOOK_ROLE": "super"}):
            for ev_name in ("StopFailure", "Stop"):
                self.assertIsNone(h.build_event({
                    "hook_event_name": ev_name,
                    "session_id": CID_CLAUDE,
                    "agent_id": "subagent-1",
                    "last_assistant_message": "subagent msg",
                    "error": "api_error",
                }, env=role_env))
                # Empty / whitespace agent_id belongs to main thread and is NOT dropped
                ev_ok = h.build_event({
                    "hook_event_name": ev_name,
                    "session_id": CID_CLAUDE,
                    "agent_id": "   ",
                    "last_assistant_message": "main msg",
                    "error": "api_error",
                }, env=role_env)
                self.assertIsNotNone(ev_ok)

        # Subprocess execution writes zero spool files for subagent events (worker & super)
        super_events_dir = os.path.join(os.path.dirname(self.state_path), "super-events")
        self._run_hook({
            "hook_event_name": "StopFailure",
            "session_id": CID_CLAUDE,
            "agent_id": "sub-worker-1",
            "error": "invalid_request",
        })
        self._run_hook({
            "hook_event_name": "Stop",
            "session_id": CID_CLAUDE,
            "agent_id": "sub-worker-2",
            "last_assistant_message": "subagent done",
        })
        self._run_hook({
            "hook_event_name": "StopFailure",
            "session_id": CID_CLAUDE,
            "agent_id": "sub-super-1",
            "error": "invalid_request",
        }, env_extra={"SUPER_HOOK_ROLE": "super", "SUPER_SUPER_EVENTS_DIR": super_events_dir})
        self.assertFalse(os.path.exists(self.events_dir) and os.listdir(self.events_dir))
        self.assertFalse(os.path.exists(super_events_dir) and os.listdir(super_events_dir))

        # 2) Sync defense-in-depth skips and unlinks pre-existing spool events containing agent_id
        self.set_thread("t001", working=True, meta={
            "kind": "claude", "cwd": WORK_CWD, "pane_id": "w8:p10",
            "run_state": "working", "session_id": CID_CLAUDE,
        })
        t0 = self.now[0] - 20
        p_w_sf = self._write_worker_spool("1000-sub-sf.json", {
            "version": 1, "source": "claude", "event": "StopFailure", "kind": "error",
            "session_id": CID_CLAUDE, "pane_id": "w8:p10", "agent_id": "agent-xyz",
            "error": "api_error", "anchor": "a-sub-1", "ts": t0,
        })
        p_w_st = self._write_worker_spool("1001-sub-stop.json", {
            "version": 1, "source": "claude", "event": "Stop", "kind": "auto",
            "session_id": CID_CLAUDE, "pane_id": "w8:p10", "agent_id": "agent-xyz",
            "text": "子代理产出", "anchor": "a-sub-2", "ts": t0 + 1,
        })
        os.makedirs(super_events_dir, exist_ok=True)
        p_s_sf = os.path.join(super_events_dir, "1000-super-sub-sf.json")
        with open(p_s_sf, "w", encoding="utf-8") as f:
            json.dump({
                "version": 1, "source": "claude", "role": "super", "event": "StopFailure", "kind": "error",
                "session_id": CID_CLAUDE, "agent_id": "sub-super-9", "error": "api_error",
                "anchor": "a-sup-sub", "ts": t0,
            }, f)

        s = self.syncer(conversation=CID_A)
        self.assertEqual(s.tick(), 0)
        self.assertFalse(os.path.exists(p_w_sf))
        self.assertFalse(os.path.exists(p_w_st))
        self.assertFalse(os.path.exists(p_s_sf))
        self.assertEqual(self.threads()["t001"]["meta"]["run_state"], "working")
        self.assertEqual(self.worker_outputs("t001"), [])
        self.assertEqual(self.team.prompted, [])
        self.assertEqual(self.texts("t001"), [])

    def test_worker_stop_failure_settle_live_working_and_transcript_growth(self):
        tpath = os.path.join(self.tmp.name, "worker-live.jsonl")
        with open(tpath, "w", encoding="utf-8") as f:
            f.write(json.dumps({"uuid": "u-1", "type": "assistant"}) + "\n")
        orig_sz = os.path.getsize(tpath)
        t0 = self.now[0]
        os.utime(tpath, (t0 - 1, t0 - 1))

        self.set_thread("t001", working=True, meta={
            "kind": "claude", "cwd": WORK_CWD, "pane_id": "w8:p10",
            "run_state": "working", "session_id": CID_CLAUDE,
        })
        s = self.syncer(conversation=CID_A)

        # 1) Deferred during settle window (< STOP_FAILURE_SETTLE_SEC)
        sf_path = self._write_worker_spool("1000-sf.json", {
            "version": 1, "source": "claude", "event": "StopFailure", "kind": "error",
            "session_id": CID_CLAUDE, "pane_id": "w8:p10", "transcript_path": tpath,
            "anchor": f"sz:{orig_sz}:u-1", "error": "invalid_request", "error_details": "auto-compact",
            "ts": t0,
        })
        self.now[0] = t0 + 2.0
        s.tick()
        self.assertTrue(os.path.exists(sf_path), "StopFailure should stay spooled during settle window")
        self.assertEqual(self.threads()["t001"]["meta"]["run_state"], "working")
        self.assertEqual(self.team.prompted, [])

        # 2) After settle, live agent still 'working' in herdr -> ignored, stays working -> subsequent Stop succeeds!
        self.team.agents["t001"] = {"agent": "claude", "pane_id": "w8:p10", "agent_status": "working"}
        self.now[0] = t0 + self.mod.STOP_FAILURE_SETTLE_SEC + 1.0
        s.tick()
        self.assertFalse(os.path.exists(sf_path))
        self.assertEqual(self.threads()["t001"]["meta"]["run_state"], "working")
        self.assertEqual(self.worker_outputs("t001"), [])
        self.assertEqual(self.team.prompted, [])

        # Subsequent genuine Stop succeeds immediately because run_state remained working
        self._write_worker_spool("1005-stop.json", {
            "version": 1, "source": "claude", "event": "Stop", "kind": "auto",
            "session_id": CID_CLAUDE, "pane_id": "w8:p10", "transcript_path": tpath,
            "anchor": f"sz:{orig_sz + 40}:u-2", "text": "自动恢复后的最终结论",
            "ts": self.now[0],
        })
        self.team.agents["t001"]["agent_status"] = "idle"
        s.tick()
        self.assertEqual(self.threads()["t001"]["meta"]["run_state"], "idle")
        self.assertEqual(len(self.team.prompted), 1)
        self.assertIn("【t001·汇报】", self.team.prompted[0][1])
        self.assertIn("自动恢复后的最终结论", self.team.prompted[0][1])

        # Also verify legacy th-NNN and pane_id matching plus running/busy/thinking statuses and offline herdr safety
        for agent_key, status_val in (("th-001", "thinking"), ("other-name", "busy"), ("t001", "running")):
            self.team.agents = {agent_key: {"agent": "claude", "pane_id": "w8:p10", "agent_status": status_val}}
            self.assertTrue(s._is_claude_agent_still_working(
                tid="t001", pane_id="w8:p10", transcript_path=tpath, ev_ts=t0, anchor=f"sz:{orig_sz}:u-1"
            ))
        self.team.agents = {}
        self.team.fail = "herdr daemon offline"
        self.assertFalse(s._is_claude_agent_still_working(
            tid="t001", pane_id="w8:p10", transcript_path=tpath, ev_ts=t0, anchor=f"sz:{orig_sz}:u-1"
        ))
        self.team.fail = None

        # 3) Transcript size grew past anchor -> StopFailure ignored even when herdr reports idle
        t1 = self.now[0] + 10.0
        self.set_thread("t002", working=True, meta={
            "kind": "claude", "cwd": WORK_CWD, "pane_id": "w8:p20",
            "run_state": "working", "session_id": CID_W2,
        })
        self.team.agents = {"t002": {"agent": "claude", "pane_id": "w8:p20", "agent_status": "idle"}}
        tpath2 = os.path.join(self.tmp.name, "worker-grow.jsonl")
        with open(tpath2, "w", encoding="utf-8") as f:
            f.write(json.dumps({"uuid": "g-1", "type": "assistant"}) + "\n")
        sz2 = os.path.getsize(tpath2)
        os.utime(tpath2, (t1 - 1, t1 - 1))
        sf_grow = self._write_worker_spool("2000-sf-grow.json", {
            "version": 1, "source": "claude", "event": "StopFailure", "kind": "error",
            "session_id": CID_W2, "pane_id": "w8:p20", "transcript_path": tpath2,
            "anchor": f"sz:{sz2}:g-1", "error": "api_error", "ts": t1,
        })
        # Append new output to transcript while keeping mtime <= ev_ts to isolate the size-growth check
        with open(tpath2, "a", encoding="utf-8") as f:
            f.write(json.dumps({"uuid": "g-2", "type": "assistant", "text": "still working"}) + "\n")
        os.utime(tpath2, (t1 - 1, t1 - 1))
        self.now[0] = t1 + self.mod.STOP_FAILURE_SETTLE_SEC + 1.0
        s.tick()
        self.assertFalse(os.path.exists(sf_grow))
        self.assertEqual(self.threads()["t002"]["meta"]["run_state"], "working")
        self.assertEqual(self.worker_outputs("t002"), [])
        self.assertEqual(len(self.team.prompted), 1)

        # 4) Transcript mtime > ev_ts + 1.0 -> StopFailure ignored even without sz: anchor
        t2 = self.now[0] + 10.0
        sf_mtime = self._write_worker_spool("2001-sf-mtime.json", {
            "version": 1, "source": "claude", "event": "StopFailure", "kind": "error",
            "session_id": CID_W2, "pane_id": "w8:p20", "transcript_path": tpath2,
            "anchor": "ts:999999", "error": "api_error", "ts": t2,
        })
        os.utime(tpath2, (t2 + 3.0, t2 + 3.0))
        self.now[0] = t2 + self.mod.STOP_FAILURE_SETTLE_SEC + 1.0
        s.tick()
        self.assertFalse(os.path.exists(sf_mtime))
        self.assertEqual(self.threads()["t002"]["meta"]["run_state"], "working")
        self.assertEqual(self.worker_outputs("t002"), [])
        self.assertEqual(len(self.team.prompted), 1)

    def test_worker_stop_failure_superseded_by_newer_stop_in_same_batch(self):
        t0 = self.now[0]
        self.set_thread("t001", working=True, meta={
            "kind": "claude", "cwd": WORK_CWD, "pane_id": "w8:p10",
            "run_state": "working", "session_id": CID_CLAUDE,
        })
        sf_path = self._write_worker_spool("1000-sf.json", {
            "version": 1, "source": "claude", "event": "StopFailure", "kind": "error",
            "session_id": CID_CLAUDE, "pane_id": "w8:p10", "anchor": "a-sf-1",
            "error": "invalid_request", "ts": t0,
        })
        st_path = self._write_worker_spool("1001-stop.json", {
            "version": 1, "source": "claude", "event": "Stop", "kind": "auto",
            "session_id": CID_CLAUDE, "pane_id": "w8:p10", "anchor": "a-stop-2",
            "text": "同批后续正常汇报", "ts": t0 + 1.0,
        })
        # Even within settle window (now = t0 + 1.5), superseded StopFailure is dropped immediately and Stop is delivered
        self.now[0] = t0 + 1.5
        s = self.syncer(conversation=CID_A)
        s.tick()
        self.assertFalse(os.path.exists(sf_path))
        self.assertFalse(os.path.exists(st_path))
        self.assertEqual(len(self.team.prompted), 1)
        self.assertIn("【t001·汇报】", self.team.prompted[0][1])
        self.assertIn("同批后续正常汇报", self.team.prompted[0][1])
        self.assertNotIn("异常", self.team.prompted[0][1])
        meta1 = self.threads()["t001"]["meta"]
        self.assertEqual(meta1["run_state"], "idle")
        self.assertNotIn("last_idle_reason", meta1)
        self.assertEqual(len(self.worker_outputs("t001")), 1)
        self.assertEqual(self.worker_outputs("t001")[0]["meta"]["status"], "auto")

        # Pane-id match when session_id is empty also supersedes, while subagent Stop does NOT supersede
        self.set_thread("t002", working=True, meta={
            "kind": "claude", "cwd": WORK_CWD, "pane_id": "w8:p22", "run_state": "working",
        })
        sf2 = self._write_worker_spool("2000-sf2.json", {
            "version": 1, "source": "claude", "event": "StopFailure", "kind": "error",
            "session_id": "", "pane_id": "w8:p22", "anchor": "a-sf-p22",
            "error": "rate_limit", "ts": self.now[0],
        })
        sub_stop = self._write_worker_spool("2001-substop.json", {
            "version": 1, "source": "claude", "event": "Stop", "kind": "auto",
            "session_id": "", "pane_id": "w8:p22", "agent_id": "sub-99",
            "anchor": "a-sub-p22", "text": "子代理停了", "ts": self.now[0] + 0.5,
        })
        # Subagent Stop does NOT supersede sf2 -> sf2 remains deferred during settle window
        s.tick()
        self.assertTrue(os.path.exists(sf2))
        self.assertFalse(os.path.exists(sub_stop))
        # Now a real main-thread Stop for the same pane_id arrives -> supersedes sf2 immediately
        real_stop = self._write_worker_spool("2002-stop2.json", {
            "version": 1, "source": "claude", "event": "Stop", "kind": "auto",
            "session_id": "", "pane_id": "w8:p22", "anchor": "a-real-p22",
            "text": "主线程真正收尾", "ts": self.now[0] + 1.0,
        })
        s.tick()
        self.assertFalse(os.path.exists(sf2))
        self.assertFalse(os.path.exists(real_stop))
        self.assertEqual(len(self.team.prompted), 2)
        self.assertIn("【t002·汇报】", self.team.prompted[-1][1])
        self.assertIn("主线程真正收尾", self.team.prompted[-1][1])

    def test_worker_stop_failure_recovery_gate_and_strict_rejections(self):
        t0 = self.now[0]
        self.set_thread("t001", working=True, meta={
            "kind": "claude", "cwd": WORK_CWD, "pane_id": "w8:p10",
            "run_state": "working", "session_id": CID_CLAUDE, "turn_id": "turn-rec-1",
        })
        s = self.syncer(conversation=CID_A)

        # 1) Terminal StopFailure after settle -> sets idle + breadcrumbs + delivers 【t001·异常】
        self._write_worker_spool("1000-sf.json", {
            "version": 1, "source": "claude", "event": "StopFailure", "kind": "error",
            "session_id": CID_CLAUDE, "pane_id": "w8:p10", "anchor": "a-sf-term",
            "error": "api_error", "error_details": "503 transient", "ts": t0,
        })
        self.now[0] = t0 + self.mod.STOP_FAILURE_SETTLE_SEC + 1.0
        s.tick()
        meta1 = self.threads()["t001"]["meta"]
        self.assertEqual(meta1["run_state"], "idle")
        self.assertEqual(meta1["last_idle_reason"], "stop_failure")
        self.assertEqual(meta1["last_idle_at"], self.now[0])
        self.assertEqual(meta1["last_idle_session_id"], CID_CLAUDE)
        self.assertEqual(len(self.team.prompted), 1)
        self.assertIn("【t001·异常】", self.team.prompted[0][1])

        # 2) Strict rejections while in stop_failure idle:
        # 2a) Empty Stop must be rejected
        self._write_worker_spool("1001-empty.json", {
            "version": 1, "source": "claude", "event": "Stop", "kind": "auto",
            "session_id": CID_CLAUDE, "pane_id": "w8:p10", "anchor": "a-empty",
            "text": "   \n ", "ts": self.now[0] + 1,
        })
        # 2b) Another StopFailure must be rejected
        self._write_worker_spool("1002-sf2.json", {
            "version": 1, "source": "claude", "event": "StopFailure", "kind": "error",
            "session_id": CID_CLAUDE, "pane_id": "w8:p10", "anchor": "a-sf2",
            "error": "rate_limit", "ts": self.now[0] + 1,
        })
        # 2c) Mismatched session_id (on a pane-matched thread) must be rejected
        self.set_thread("t002", working=False, meta={
            "kind": "claude", "cwd": WORK_CWD, "pane_id": "w8:p20",
            "run_state": "idle", "last_idle_reason": "stop_failure",
            "last_idle_at": self.now[0], "last_idle_session_id": CID_CLAUDE,
        })
        self._write_worker_spool("1003-mismatch.json", {
            "version": 1, "source": "claude", "event": "Stop", "kind": "auto",
            "session_id": CID_W2, "pane_id": "w8:p20", "anchor": "a-mismatch",
            "text": "错误会话的输出", "ts": self.now[0] + 1,
        })
        # 2d) Normal idle (no last_idle_reason) must be rejected
        self.set_thread("t003", working=False, meta={
            "kind": "claude", "cwd": WORK_CWD, "pane_id": "w8:p30",
            "run_state": "idle", "session_id": CID_W1,
        })
        self._write_worker_spool("1004-normal-idle.json", {
            "version": 1, "source": "claude", "event": "Stop", "kind": "auto",
            "session_id": CID_W1, "pane_id": "w8:p30", "anchor": "a-norm-idle",
            "text": "热窗闲聊", "ts": self.now[0] + 1,
        })
        self.now[0] += 2.0
        s.tick()
        self.assertEqual(len(self.team.prompted), 1)
        self.assertEqual(len(self.worker_outputs("t001")), 1)
        self.assertEqual(self.worker_outputs("t002"), [])
        self.assertEqual(self.worker_outputs("t003"), [])
        # Breadcrumbs on t001 are still intact after rejected empty/error events
        self.assertEqual(self.threads()["t001"]["meta"]["last_idle_reason"], "stop_failure")

        # 2e) Expired last_idle_at (> MAX_AGE_SEC) rejected by helper
        self.assertFalse(self.mod._can_recover_from_stop_failure(
            {"run_state": "idle", "last_idle_reason": "stop_failure",
             "last_idle_at": self.now[0] - self.mod.MAX_AGE_SEC - 10, "last_idle_session_id": CID_CLAUDE},
            ev_name="Stop", kind="auto", session_id=CID_CLAUDE, now=self.now[0],
        ))

        # 3) Genuine non-empty Stop for same session recovers through idle gate, records & delivers 【t001·汇报】, clears breadcrumbs!
        self._write_worker_spool("1005-recover.json", {
            "version": 1, "source": "claude", "event": "Stop", "kind": "auto",
            "session_id": CID_CLAUDE, "pane_id": "w8:p10", "anchor": "a-recover",
            "text": "延迟恢复的最终报告", "ts": self.now[0],
        })
        s.tick()
        self.assertEqual(len(self.team.prompted), 2)
        self.assertIn("【t001·汇报】", self.team.prompted[-1][1])
        self.assertIn("延迟恢复的最终报告", self.team.prompted[-1][1])
        outs1 = self.worker_outputs("t001")
        self.assertEqual(len(outs1), 2)
        self.assertEqual(outs1[0]["meta"]["status"], "error")
        self.assertEqual(outs1[1]["meta"]["status"], "auto")
        self.assertEqual(outs1[1]["text"], "延迟恢复的最终报告")
        meta1_after = self.threads()["t001"]["meta"]
        self.assertEqual(meta1_after["run_state"], "idle")
        self.assertNotIn("last_idle_reason", meta1_after)
        self.assertNotIn("last_idle_at", meta1_after)
        self.assertNotIn("last_idle_session_id", meta1_after)
        self.assertTrue(any("恢复 t001" in l and "StopFailure" in l for l in self.logs), self.logs)

        # 4) A subsequent Stop after recovery is now rejected by normal idle gate
        self._write_worker_spool("1006-post-recover.json", {
            "version": 1, "source": "claude", "event": "Stop", "kind": "auto",
            "session_id": CID_CLAUDE, "pane_id": "w8:p10", "anchor": "a-after",
            "text": "恢复后再次闲聊", "ts": self.now[0] + 1,
        })
        s.tick()
        self.assertEqual(len(self.team.prompted), 2)
        self.assertEqual(len(self.worker_outputs("t001")), 2)

        # 5) Verify bin/team run & say clear stale last_idle_* breadcrumbs when transitioning to working
        team_mod = self.mod.load_team(os.path.join(ENGINE, "bin", "team"))
        team_mod.THREADS_DIR = os.path.join(self.tmp.name, "threads")
        team_mod.SUPER = self.tmp.name
        team_mod.live_agents = lambda: {"t002": {"agent": "claude", "pane_id": "w8:p20", "agent_status": "idle", "cwd": WORK_CWD}}
        team_mod._agent_info = lambda name: team_mod.live_agents().get(name)
        team_mod.herdr = lambda *args: {"ok": True}
        self.set_thread("t002", working=False, meta={
            "kind": "claude", "cwd": WORK_CWD, "pane_id": "w8:p20",
            "run_state": "idle", "last_idle_reason": "stop_failure",
            "last_idle_at": self.now[0], "last_idle_session_id": CID_CLAUDE,
        })
        with contextlib.redirect_stdout(io.StringIO()):
            team_mod.thread_say("t002", "继续新一轮")
        m2_say = self.threads()["t002"]["meta"]
        self.assertEqual(m2_say["run_state"], "working")
        self.assertNotIn("last_idle_reason", m2_say)
        self.assertNotIn("last_idle_at", m2_say)
        self.assertNotIn("last_idle_session_id", m2_say)

        self.set_thread("t002", working=False, meta={
            "kind": "claude", "cwd": self.tmp.name, "pane_id": "w8:p20", "level": "deep",
            "model": team_mod.LEVELS["deep"]["claude"][0], "effort": team_mod.LEVELS["deep"]["claude"][1],
            "run_state": "idle", "last_idle_reason": "stop_failure",
            "last_idle_at": self.now[0], "last_idle_session_id": CID_CLAUDE,
        })
        with contextlib.redirect_stdout(io.StringIO()):
            team_mod.thread_run("t002", cwd=self.tmp.name, kind="claude", level="deep", prompt="新一轮任务")
        m2_run = self.threads()["t002"]["meta"]
        self.assertEqual(m2_run["run_state"], "working")
        self.assertNotIn("last_idle_reason", m2_run)
        self.assertNotIn("last_idle_at", m2_run)
        self.assertNotIn("last_idle_session_id", m2_run)


class TestClaudeSuperSync(SyncTestBase):
    """Claude Super 进程级 Stop / StopFailure Hook → jobs/super-events/ → 自动上板（含 panel use 与共存）。"""

    CID_SUPER_CLAUDE = "55555555-5555-4555-8555-555555555555"

    def setUp(self):
        super().setUp()
        self.super_events_dir = os.path.join(os.path.dirname(self.state_path), "super-events")
        self.claude_home = os.path.join(self.tmp.name, "claude-home")
        os.environ["CLAUDE_HOME"] = self.claude_home
        self.team.super = {"agent": "claude", "pane_id": "w8:p0", "agent_status": "idle"}

    def _run_super_hook(self, payload, env_extra=None):
        env = dict(os.environ, SUPER_HOOK_ROLE="super")
        env.pop("HERDR_PANE_ID", None)
        env.pop("SUPER_SUPER_EVENTS_DIR", None)
        env.pop("SUPER_THREAD_EVENTS_DIR", None)
        if env_extra:
            env.update(env_extra)
        p = subprocess.run([sys.executable, HOOK_SCRIPT], input=json.dumps(payload),
                           capture_output=True, text=True, env=env, timeout=15)
        self.assertEqual(p.returncode, 0, p.stderr)
        return p

    def _append_jsonl(self, path, records):
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "a", encoding="utf-8") as f:
            for rec in records:
                f.write(json.dumps(rec, ensure_ascii=False) + "\n")

    def test_super_hook_writes_to_super_events_dir_with_role_super(self):
        self._run_super_hook({
            "hook_event_name": "Stop",
            "session_id": self.CID_SUPER_CLAUDE,
            "last_assistant_message": "收到",
        })
        files = sorted(os.listdir(self.super_events_dir))
        self.assertEqual(len(files), 1)
        with open(os.path.join(self.super_events_dir, files[0]), encoding="utf-8") as f:
            ev = json.load(f)
        self.assertEqual(ev["role"], "super")
        self.assertEqual(ev["source"], "claude")
        self.assertEqual(ev["text"], "收到")
        worker_dir = os.path.join(os.path.dirname(self.state_path), "thread-events")
        self.assertFalse(os.path.exists(worker_dir) and os.listdir(worker_dir))

    def test_claude_super_triggers_panel_use_override_and_none(self):
        tpath = os.path.join(self.tmp.name, "claude-super.jsonl")
        self.set_thread("t001", working=True, meta={"run_state": "ended"})
        self.set_thread("t002", working=True, meta={"run_state": "idle"})
        self.set_thread("t003", working=True, meta={"run_state": "working"})
        s = self.syncer()

        # 1) 【看板回复】t001 trigger -> writes final assistant reply via panel note --hand-back
        self._append_jsonl(tpath, [
            {"type": "user", "uuid": "u1", "message": {"role": "user", "content": f"【看板回复】t001 [cwd={WORK_CWD}]\n修一下"}},
            {"type": "assistant", "uuid": "a1", "message": {"role": "assistant", "content": [
                {"type": "text", "text": "先查下代码"},
                {"type": "tool_use", "id": "tu1", "name": "Bash", "input": {"command": "echo hi"}},
            ]}},
            {"type": "user", "uuid": "u2", "message": {"role": "user", "content": [
                {"type": "tool_result", "tool_use_id": "tu1", "content": "hi\n"},
            ]}},
            {"type": "assistant", "uuid": "a2", "message": {"role": "assistant", "content": [
                {"type": "text", "text": "已按要求修好并验完。"},
            ]}},
            {"type": "assistant", "uuid": "side1", "isSidechain": True, "message": {"role": "assistant", "content": [
                {"type": "text", "text": "侧链内容绝不泄露"},
            ]}},
            {"type": "user", "uuid": "meta1", "isMeta": True, "message": {"role": "user", "content": "meta 指令忽略"}},
        ])
        self._run_super_hook({
            "hook_event_name": "Stop",
            "session_id": self.CID_SUPER_CLAUDE,
            "transcript_path": tpath,
            "last_assistant_message": "已按要求修好并验完。",
        })
        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.texts("t001"), ["已按要求修好并验完。"])
        self.assertIs(self.threads()["t001"]["working"], False)
        self.assertEqual(os.listdir(self.super_events_dir), [])
        self.assertTrue(any("运行在 claude，改由 Claude Stop Hook 同步" in l for l in self.logs), self.logs)

        # 2) 【t002·汇报】 trigger (list content prompt + transcript fallback when hook text is empty)
        self._append_jsonl(tpath, [
            {"type": "user", "uuid": "u3", "message": {"role": "user", "content": [
                {"type": "text", "text": f"【t002·汇报】[cwd={WORK_CWD} | kind=claude]\n已完成修复"},
            ]}},
            {"type": "assistant", "uuid": "a3", "message": {"role": "assistant", "content": [
                {"type": "text", "text": "t002 已验收通过，结论回给你。"},
            ]}},
        ])
        self._run_super_hook({
            "hook_event_name": "Stop",
            "session_id": self.CID_SUPER_CLAUDE,
            "transcript_path": tpath,
            "last_assistant_message": "",
        })
        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.texts("t002"), ["t002 已验收通过，结论回给你。"])
        self.assertIs(self.threads()["t002"]["working"], False)

        # 3) panel use t003 receipt in tool_result overrides trigger t001 -> writes to t003 (keeps working=True since pane working)
        self._append_jsonl(tpath, [
            {"type": "user", "uuid": "u4", "message": {"role": "user", "content": "【看板回复】t001\n顺便看下 t003"}},
            {"type": "assistant", "uuid": "a4", "message": {"role": "assistant", "content": [
                {"type": "tool_use", "id": "tu2", "name": "Bash", "input": {"command": "panel use t003"}},
            ]}},
            {"type": "user", "uuid": "u5", "message": {"role": "user", "content": [
                {"type": "tool_result", "tool_use_id": "tu2", "content": [
                    {"type": "text", "text": "已切到工作 Thread t003 [进行中] 看个报表\n"},
                ]},
            ]}, "toolUseResult": {"stdout": "已切到工作 Thread t003 [进行中] 看个报表\n"}},
            {"type": "assistant", "uuid": "a5", "message": {"role": "assistant", "content": [
                {"type": "text", "text": "报表结论：指标正常。"},
            ]}},
        ])
        self._run_super_hook({
            "hook_event_name": "Stop",
            "session_id": self.CID_SUPER_CLAUDE,
            "transcript_path": tpath,
            "last_assistant_message": "报表结论：指标正常。",
        })
        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.texts("t003"), ["报表结论：指标正常。"])
        self.assertEqual(len(self.texts("t001")), 1)
        self.assertIs(self.threads()["t003"]["working"], True)

        # 4) panel use --none in tool_result -> stays terminal-only (no board write)
        before_raw = self.board_raw()
        self._append_jsonl(tpath, [
            {"type": "user", "uuid": "u6", "message": {"role": "user", "content": "【看板回复】t001\n这轮别上板"}},
            {"type": "assistant", "uuid": "a6", "message": {"role": "assistant", "content": [
                {"type": "tool_use", "id": "tu3", "name": "Bash", "input": {"command": "panel use --none"}},
            ]}},
            {"type": "user", "uuid": "u7", "message": {"role": "user", "content": [
                {"type": "tool_result", "tool_use_id": "tu3", "content": "已清空当前工作 Thread：本轮回复只留终端，不上看板\n"},
            ]}},
            {"type": "assistant", "uuid": "a7", "message": {"role": "assistant", "content": [
                {"type": "text", "text": "仅终端回答"},
            ]}},
        ])
        self._run_super_hook({
            "hook_event_name": "Stop",
            "session_id": self.CID_SUPER_CLAUDE,
            "transcript_path": tpath,
            "last_assistant_message": "仅终端回答",
        })
        self.assertEqual(s.tick(), 0)
        self.assertEqual(self.board_raw(), before_raw)
        self.assertTrue(any("本轮 panel use --none，这条回复只留终端" in l for l in self.logs), self.logs)
        self.assertEqual(os.listdir(self.super_events_dir), [])

    def test_claude_super_empty_stop_failure_dedup_transcript_lookup_and_agy_coexistence(self):
        # Put transcript under CLAUDE_HOME/projects/<proj>/<sid>.jsonl so _resolve_claude_transcript finds it without transcript_path
        proj_transcript = os.path.join(self.claude_home, "projects", "ws-super", f"{self.CID_SUPER_CLAUDE}.jsonl")
        self.set_thread("t001", working=True, meta={"run_state": "ended"})
        self.set_thread("t002", working=True, meta={"run_state": "ended"})
        s = self.syncer()

        # 1) Empty Stop reply -> writes SUPER_EMPTY_FALLBACK + --hand-back
        self._append_jsonl(proj_transcript, [
            {"type": "user", "uuid": "u1", "message": {"role": "user", "content": "【看板回复】t001\n在吗"}},
        ])
        self._run_super_hook({
            "hook_event_name": "Stop",
            "session_id": self.CID_SUPER_CLAUDE,
            "last_assistant_message": "  \n ",
        })
        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.texts("t001"), [self.mod.SUPER_EMPTY_FALLBACK])
        self.assertIs(self.threads()["t001"]["working"], False)

        # 2) StopFailure (empty & partial text) -> deferred during settle, then writes SUPER_ERROR_FALLBACK / SUPER_ERROR_SUFFIX + --hand-back
        self.set_thread("t001", working=True)
        self._append_jsonl(proj_transcript, [
            {"type": "user", "uuid": "u2", "message": {"role": "user", "content": "【看板回复】t001\n再试"}},
        ])
        self._run_super_hook({
            "hook_event_name": "StopFailure",
            "session_id": self.CID_SUPER_CLAUDE,
            "transcript_path": proj_transcript,
            "error": "rate_limit",
            "error_details": "429",
            "last_assistant_message": "",
        })
        self.now[0] = time.time()
        self.assertEqual(s.tick(), 0)
        self.assertEqual(len(os.listdir(self.super_events_dir)), 1)
        self.now[0] = time.time() + self.mod.STOP_FAILURE_SETTLE_SEC + 1
        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.texts("t001")[-1], self.mod.SUPER_ERROR_FALLBACK)
        self.assertIs(self.threads()["t001"]["working"], False)

        self.set_thread("t002", working=True)
        self._append_jsonl(proj_transcript, [
            {"type": "user", "uuid": "u3", "message": {"role": "user", "content": "【看板回复】t002\n写报告"}},
        ])
        self._run_super_hook({
            "hook_event_name": "StopFailure",
            "session_id": self.CID_SUPER_CLAUDE,
            "transcript_path": proj_transcript,
            "error": "api_error",
            "last_assistant_message": "写到一半断了",
        })
        self.now[0] = time.time()
        self.assertEqual(s.tick(), 0)
        self.now[0] = time.time() + self.mod.STOP_FAILURE_SETTLE_SEC + 1
        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.texts("t002")[-1], f"写到一半断了\n\n{self.mod.SUPER_ERROR_SUFFIX}")
        self.assertIs(self.threads()["t002"]["working"], False)

        # 3) Duplicate spool events -> deduplicated across duplicate files
        self._append_jsonl(proj_transcript, [
            {"type": "user", "uuid": "u4", "message": {"role": "user", "content": "【看板回复】t003\n去重测试"}},
            {"type": "assistant", "uuid": "a4", "message": {"role": "assistant", "content": [
                {"type": "text", "text": "只写一次"},
            ]}},
        ])
        self._run_super_hook({
            "hook_event_name": "Stop",
            "session_id": self.CID_SUPER_CLAUDE,
            "transcript_path": proj_transcript,
            "last_assistant_message": "只写一次",
        })
        self._run_super_hook({
            "hook_event_name": "Stop",
            "session_id": self.CID_SUPER_CLAUDE,
            "transcript_path": proj_transcript,
            "last_assistant_message": "只写一次",
        })
        self.assertEqual(len(os.listdir(self.super_events_dir)), 2)
        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.texts("t003"), ["只写一次"])
        self.assertEqual(os.listdir(self.super_events_dir), [])

        # 4) Corrupt JSON renamed to .bad & transient panel failure retries without losing spool file
        bad_path = os.path.join(self.super_events_dir, "000-corrupt.json")
        with open(bad_path, "w", encoding="utf-8") as f:
            f.write("{broken")
        self.assertEqual(s.tick(), 0)
        self.assertTrue(os.path.exists(bad_path + ".bad"))

        flaky = os.path.join(self.tmp.name, "flaky-panel-claude")
        with open(flaky, "w", encoding="utf-8") as f:
            f.write("#!/bin/sh\necho 'busy' >&2\nexit 1\n")
        os.chmod(flaky, 0o755)
        self._append_jsonl(proj_transcript, [
            {"type": "user", "uuid": "u5", "message": {"role": "user", "content": "【看板回复】t003\n重试测试"}},
            {"type": "assistant", "uuid": "a5", "message": {"role": "assistant", "content": [
                {"type": "text", "text": "恢复后成功上板"},
            ]}},
        ])
        self._run_super_hook({
            "hook_event_name": "Stop",
            "session_id": self.CID_SUPER_CLAUDE,
            "transcript_path": proj_transcript,
            "last_assistant_message": "恢复后成功上板",
        })
        s.panel = flaky
        self.assertEqual(s.tick(), 0)
        self.assertEqual([fn for fn in os.listdir(self.super_events_dir) if fn.endswith(".json")],
                         [fn for fn in os.listdir(self.super_events_dir) if fn.endswith(".json")])
        self.assertEqual(len([fn for fn in os.listdir(self.super_events_dir) if fn.endswith(".json")]), 1)
        s.panel = PANEL
        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.texts("t003")[-1], "恢复后成功上板")
        self.assertEqual([fn for fn in os.listdir(self.super_events_dir) if fn.endswith(".json")], [])

        # 5) Coexistence with AGY Super in the same Syncer tick
        t_agy, s_both = self.start()
        t_agy.board("t001", self.later(1), "AGY 轮次")
        t_agy.final("来自 AGY Super 的回复", self.later(1))
        self._append_jsonl(proj_transcript, [
            {"type": "user", "uuid": "u6", "message": {"role": "user", "content": "【看板回复】t002\nClaude 轮次"}},
            {"type": "assistant", "uuid": "a6", "message": {"role": "assistant", "content": [
                {"type": "text", "text": "来自 Claude Super 的回复"},
            ]}},
        ])
        self._run_super_hook({
            "hook_event_name": "Stop",
            "session_id": self.CID_SUPER_CLAUDE,
            "transcript_path": proj_transcript,
            "last_assistant_message": "来自 Claude Super 的回复",
        })
        self.assertEqual(s_both.tick(), 2)
        self.assertEqual(self.texts("t001")[-1], "来自 AGY Super 的回复")
        self.assertEqual(self.texts("t002")[-1], "来自 Claude Super 的回复")

        # 6) Claude Super Stop with background_tasks / session_crons is ignored until background completes
        before_t001 = list(self.texts("t001"))
        self._append_jsonl(proj_transcript, [
            {"type": "user", "uuid": "u7", "message": {"role": "user", "content": "【看板回复】t001\n后台查一下"}},
            {"type": "assistant", "uuid": "a7", "message": {"role": "assistant", "content": [
                {"type": "text", "text": "先派后台任务，完成后汇总"},
            ]}},
        ])
        self._run_super_hook({
            "hook_event_name": "Stop",
            "session_id": self.CID_SUPER_CLAUDE,
            "transcript_path": proj_transcript,
            "last_assistant_message": "先派后台任务，完成后汇总",
            "background_tasks": [{"id": "sup-bg-1", "type": "subagent", "status": "running"}],
        })
        self.assertEqual(s_both.tick(), 0)
        self.assertEqual(self.texts("t001"), before_t001)
        self.assertEqual([fn for fn in os.listdir(self.super_events_dir) if fn.endswith(".json")], [])

    def test_claude_stop_reads_its_own_transcript_prefix(self):
        tpath = os.path.join(self.tmp.name, "claude-overlap.jsonl")
        self._append_jsonl(tpath, [
            {"type": "user", "uuid": "u1", "message": {"content": "【看板回复】t001"}},
            {"type": "assistant", "uuid": "a1", "message": {"content": "回复 1"}},
            # A slow hook may take its size snapshot after the next input was appended.
            {"type": "user", "uuid": "u2", "message": {"content": "【看板回复】t002"}},
        ])
        self._run_super_hook({
            "hook_event_name": "Stop", "session_id": self.CID_SUPER_CLAUDE,
            "transcript_path": tpath, "last_assistant_message": "回复 1",
        })
        self._append_jsonl(tpath, [
            {"type": "user", "uuid": "child", "isSidechain": True, "message": {"content": [
                {"type": "tool_result", "tool_use_id": "child", "content": "已切到工作 Thread t003"},
            ]}},
            {"type": "assistant", "uuid": "a2", "message": {"content": "回复 2"}},
        ])
        self._run_super_hook({
            "hook_event_name": "Stop", "session_id": self.CID_SUPER_CLAUDE,
            "transcript_path": tpath, "last_assistant_message": "回复 2",
        })
        self.assertEqual(self.syncer().tick(), 2)
        self.assertEqual(self.texts("t001"), ["回复 1"])
        self.assertEqual(self.texts("t002"), ["回复 2"])
        self.assertEqual(self.texts("t003"), [])

    def test_claude_super_pasted_trigger_and_late_final_flush(self):
        path = os.path.join(self.tmp.name, "interactive.jsonl")
        stamp = datetime.datetime.now(datetime.timezone.utc).isoformat()
        def user(text):
            return {"type": "user", "timestamp": stamp, "message": {"content": text}}
        answer = {"type": "assistant", "timestamp": stamp,
                  "message": {"content": [{"type": "text", "text": "收到"}]}}
        self._append_jsonl(path, [
            user("【看板回复】t002"), answer,
            user('\n\n<pasted_content id="e7f6">\n【看板回复】t001\n正文\n</pasted_content id="e7f6">\n'),
            {"type": "assistant", "message": {"content": [{"type": "tool_use", "name": "Bash"}]}},
            {"type": "user", "message": {"content": [{"type": "tool_result", "content": "ok"}]}},
        ])
        self._run_super_hook({"hook_event_name": "Stop", "session_id": self.CID_SUPER_CLAUDE,
                              "transcript_path": path, "last_assistant_message": "收到"})
        s = self.syncer()
        self.assertEqual(s.tick(), 0)
        self.assertEqual(len(os.listdir(self.super_events_dir)), 1)
        self._append_jsonl(path, [answer, user("【看板回复】t003"), answer])
        self.assertEqual(s.tick(), 1)
        self.assertEqual(s.tick(), 0)
        self.assertEqual(self.texts("t001"), ["收到"])
        self.assertEqual(self.texts("t002"), [])
        self.assertEqual(self.texts("t003"), [])
        self.assertEqual(os.listdir(self.super_events_dir), [])

    def test_claude_late_flush_never_crosses_input_or_stop_time(self):
        path = os.path.join(self.tmp.name, "late.jsonl")
        user = {"type": "user", "message": {"content": "【看板回复】t001"}}
        self._append_jsonl(path, [user])
        self._run_super_hook({"hook_event_name": "Stop", "session_id": self.CID_SUPER_CLAUDE,
                              "transcript_path": path, "last_assistant_message": "相同"})
        answer = {"type": "assistant", "message": {"content": "相同"}}
        self._append_jsonl(path, [
            dict(answer, isSidechain=True, timestamp="2020-01-01T00:00:00Z"),
            dict(answer, timestamp="2099-01-01T00:00:00Z"),
        ])
        s = self.syncer()
        self.later(self.mod.CLAUDE_FLUSH_SEC + 2)
        self.assertEqual(s.tick(), 0)
        self.assertEqual(os.listdir(self.super_events_dir), [])
        anchor = f"sz:{os.stat(path).st_size}"
        self._append_jsonl(path, [
            {"type": "user", "message": {"content": "【看板回复】t002"}},
            dict(answer, timestamp="2020-01-01T00:00:00Z", message={"content": "未命中"}),
        ])
        result = self.mod.parse_claude_super_turn(path, "未命中", anchor=anchor, match_reply=True,
                                                 stop_ts=time.time())
        self.assertIsNone(result["tid"])
        self._append_jsonl(path, [{"type": "user", "message": {"content":
            '引用\n<pasted_content id="a">\n【看板回复】t003\n</pasted_content id="a">'}}, answer])
        self.assertIsNone(self.mod.parse_claude_super_turn(path)["tid"])

    def test_parse_claude_super_turn_edge_cases(self):
        tpath = os.path.join(self.tmp.name, "edge.jsonl")
        with open(tpath, "w", encoding="utf-8") as f:
            f.write("{not valid json\n")
            f.write(json.dumps({"type": "user", "message": {"role": "user", "content": "【看板回复】t001\n第一轮"}}) + "\n")
            f.write(json.dumps({"type": "assistant", "message": {"role": "assistant", "content": [
                {"type": "text", "text": "第一轮答复"},
            ]}}) + "\n")
            # New turn: plain terminal chat must NOT inherit t001
            f.write(json.dumps({"type": "user", "message": {"role": "user", "content": "终端随便聊聊"}}) + "\n")
            f.write(json.dumps({"type": "assistant", "message": {"role": "assistant", "content": [
                {"type": "text", "text": "过渡话语"},
                {"type": "tool_use", "id": "tu1", "name": "Bash", "input": {"command": "panel use t002"}},
            ]}}) + "\n")
            # toolUseResult.stdout carries panel use receipt even if tool_result content is summarized
            f.write(json.dumps({
                "type": "user",
                "message": {"role": "user", "content": [
                    {"type": "tool_result", "tool_use_id": "tu1", "content": "ok"},
                ]},
                "toolUseResult": {"stdout": "已切到工作 Thread t002 回个消息\n"},
            }) + "\n")
            f.write(json.dumps({"type": "assistant", "message": {"role": "assistant", "content": [
                {"type": "text", "text": "最终第一段"},
                {"type": "text", "text": "最终第二段"},
            ]}}) + "\n")
        res = self.mod.parse_claude_super_turn(tpath)
        self.assertEqual(res["tid"], "t002")
        self.assertEqual(res["turn"]["trigger"], None)
        self.assertEqual(res["turn"]["use"], "t002")
        self.assertEqual(res["text"], "最终第一段\n最终第二段")
        self.assertNotIn("过渡话语", res["text"])

        # Missing transcript falls back gracefully
        missing = self.mod.parse_claude_super_turn(os.path.join(self.tmp.name, "missing.jsonl"), fallback_text="\n兜底\n\n")
        self.assertIsNone(missing["tid"])
        self.assertEqual(missing["text"], "兜底")

    def _write_super_spool(self, filename, ev):
        os.makedirs(self.super_events_dir, exist_ok=True)
        path = os.path.join(self.super_events_dir, filename)
        with open(path, "w", encoding="utf-8") as f:
            json.dump(ev, f, ensure_ascii=False)
        return path

    def test_claude_super_stop_failure_settle_live_working_transcript_growth_and_superseded(self):
        tpath = os.path.join(self.tmp.name, "super-sf.jsonl")
        self._append_jsonl(tpath, [
            {"type": "user", "uuid": "u1", "message": {"role": "user", "content": "【看板回复】t001\n处理下"}},
        ])
        orig_sz = os.path.getsize(tpath)
        t0 = self.now[0]
        os.utime(tpath, (t0 - 1, t0 - 1))
        self.set_thread("t001", working=True, meta={"run_state": "ended"})
        s = self.syncer()

        # 1) Deferred during settle window (< STOP_FAILURE_SETTLE_SEC)
        sf1 = self._write_super_spool("1000-sf.json", {
            "version": 1, "source": "claude", "role": "super", "event": "StopFailure", "kind": "error",
            "session_id": self.CID_SUPER_CLAUDE, "pane_id": "w8:p0", "transcript_path": tpath,
            "anchor": f"sz:{orig_sz}:u1", "error": "invalid_request", "ts": t0,
        })
        self.now[0] = t0 + 2.0
        self.assertEqual(s.tick(), 0)
        self.assertTrue(os.path.exists(sf1))
        self.assertEqual(self.texts("t001"), [])
        self.assertIs(self.threads()["t001"]["working"], True)

        # 2) Ignored after settle when Super is still working -> does NOT post SUPER_ERROR_FALLBACK or hand back
        self.team.super["agent_status"] = "working"
        self.now[0] = t0 + self.mod.STOP_FAILURE_SETTLE_SEC + 1.0
        self.assertEqual(s.tick(), 0)
        self.assertFalse(os.path.exists(sf1))
        self.assertEqual(self.texts("t001"), [])
        self.assertIs(self.threads()["t001"]["working"], True)

        # 3) Ignored after settle when Super transcript grew past anchor size even if agent_status is idle
        t1 = self.now[0] + 10.0
        self.team.super["agent_status"] = "idle"
        sf2 = self._write_super_spool("2000-sf-grow.json", {
            "version": 1, "source": "claude", "role": "super", "event": "StopFailure", "kind": "error",
            "session_id": self.CID_SUPER_CLAUDE, "pane_id": "w8:p0", "transcript_path": tpath,
            "anchor": f"sz:{orig_sz}:u1", "error": "api_error", "ts": t1,
        })
        self._append_jsonl(tpath, [
            {"type": "assistant", "uuid": "a1", "message": {"role": "assistant", "content": [
                {"type": "text", "text": "继续工作中"},
            ]}},
        ])
        os.utime(tpath, (t1 - 1, t1 - 1))
        self.now[0] = t1 + self.mod.STOP_FAILURE_SETTLE_SEC + 1.0
        self.assertEqual(s.tick(), 0)
        self.assertFalse(os.path.exists(sf2))
        self.assertEqual(self.texts("t001"), [])
        self.assertIs(self.threads()["t001"]["working"], True)

        # 4) Superseded by newer Stop in same batch -> StopFailure dropped, only real Stop posted + hand-back
        t2 = self.now[0] + 10.0
        self._append_jsonl(tpath, [
            {"type": "assistant", "uuid": "a2", "message": {"role": "assistant", "content": [
                {"type": "text", "text": "Super 真正完成的答复"},
            ]}},
        ])
        sz2 = os.path.getsize(tpath)
        os.utime(tpath, (t2 - 1, t2 - 1))
        sf3 = self._write_super_spool("3000-sf-superseded.json", {
            "version": 1, "source": "claude", "role": "super", "event": "StopFailure", "kind": "error",
            "session_id": self.CID_SUPER_CLAUDE, "pane_id": "w8:p0", "transcript_path": tpath,
            "anchor": f"sz:{sz2}:a2", "error": "invalid_request", "ts": t2,
        })
        st3 = self._write_super_spool("3001-stop.json", {
            "version": 1, "source": "claude", "role": "super", "event": "Stop", "kind": "auto",
            "session_id": self.CID_SUPER_CLAUDE, "pane_id": "w8:p0", "transcript_path": tpath,
            "anchor": f"sz:{sz2}:a2", "text": "Super 真正完成的答复", "ts": t2 + 1.0,
        })
        self.now[0] = t2 + 1.5
        self.assertEqual(s.tick(), 1)
        self.assertFalse(os.path.exists(sf3))
        self.assertFalse(os.path.exists(st3))
        self.assertEqual(self.texts("t001"), ["Super 真正完成的答复"])
        self.assertIs(self.threads()["t001"]["working"], False)

        # 5) Genuinely stopped Super after settle -> posts SUPER_ERROR_FALLBACK + --hand-back
        t3 = self.now[0] + 10.0
        self.set_thread("t002", working=True, meta={"run_state": "ended"})
        self._append_jsonl(tpath, [
            {"type": "user", "uuid": "u2", "message": {"role": "user", "content": "【看板回复】t002\n试试看"}},
        ])
        sz3 = os.path.getsize(tpath)
        os.utime(tpath, (t3 - 1, t3 - 1))
        self._write_super_spool("4000-sf-terminal.json", {
            "version": 1, "source": "claude", "role": "super", "event": "StopFailure", "kind": "error",
            "session_id": self.CID_SUPER_CLAUDE, "pane_id": "w8:p0", "transcript_path": tpath,
            "anchor": f"sz:{sz3}:u2", "error": "rate_limit", "ts": t3,
        })
        self.now[0] = t3 + self.mod.STOP_FAILURE_SETTLE_SEC + 1.0
        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.texts("t002"), [self.mod.SUPER_ERROR_FALLBACK])
        self.assertIs(self.threads()["t002"]["working"], False)


class TestNonBlockingDeliveryAndBugFixes(SyncTestBase):
    """Stage 3 非阻塞投递队列 + 自定义 --panel 加载回归测试。"""

    def test_super_busy_and_lock_contention_never_block_board_sync_and_resume_after_restart(self):
        t_super, s = self.start()
        self.team.super = {"agent": "agy", "pane_id": "w8:p0", "agent_status": "working"}
        t0 = self.now[0]
        events_dir = os.path.join(os.path.dirname(self.state_path), "thread-events")
        threads_dir = os.path.join(self.tmp.name, "threads")

        # t001 completes via agy-headless spool
        self.set_thread("t001", working=True, meta={
            "kind": "agy", "cwd": WORK_CWD, "run_state": "working",
            "run_id": "run-001", "turn_started": local_sec(t0), "last_active": local_sec(t0),
        })
        agy_worker._record_completion(
            {
                "tid": "t001",
                "run_id": "run-001",
                "threads_file": self.board,
                "threads_dir": threads_dir,
                "events_dir": events_dir,
                "cwd": WORK_CWD,
                "model": "gemini-2.5-pro",
            },
            kind="auto",
            text="t001 完工",
            conversation_id=CID_W1,
            duration_seconds=3.2,
            usage={"input_tokens": 10, "output_tokens": 5},
            exit_code=0,
        )

        # t002 completes via Claude Stop spool
        self.set_thread("t002", working=True, meta={
            "kind": "claude", "cwd": WORK_CWD, "pane_id": "w8:p22",
            "run_state": "working", "session_id": CID_CLAUDE,
        })
        ev_t2 = os.path.join(events_dir, f"{int((t0 + 1) * 1000)}-claude-t2.json")
        with open(ev_t2, "w", encoding="utf-8") as f:
            json.dump({
                "version": 1,
                "source": "claude",
                "event": "Stop",
                "kind": "auto",
                "session_id": CID_CLAUDE,
                "pane_id": "w8:p22",
                "anchor": "a-t2",
                "text": "t002 完工",
                "ts": t0 + 1,
            }, f, ensure_ascii=False)

        t_super.board("t003", self.later(1), "看下")
        t_super.final("Super 正常上板，绝不被工作队列堵住", self.later(1))

        self.assertEqual(s.tick(), 1)
        self.assertEqual(self.texts("t003"), ["Super 正常上板，绝不被工作队列堵住"])
        self.assertEqual(self.threads()["t001"]["meta"]["run_state"], "idle")
        self.assertEqual(self.threads()["t002"]["meta"]["run_state"], "idle")
        self.assertEqual(self.worker_outputs("t001")[-1]["text"], "t001 完工")
        self.assertEqual(self.worker_outputs("t002")[-1]["text"], "t002 完工")
        self.assertEqual(self.team.prompted, [])
        self.assertEqual(len(self.state()["pending_deliveries"]), 2)

        s2 = self.syncer(conversation=CID_A)
        self.team.super["agent_status"] = "idle"
        lock_fd = self.mod.acquire_lock(s2._prompt_lock_path())
        try:
            s2.tick()
            self.assertEqual(self.team.prompted, [])
        finally:
            os.close(lock_fd)

        s2.tick()
        self.assertEqual(len(self.team.prompted), 1)
        self.assertIn("【t001·汇报】", self.team.prompted[0][1])
        s2.tick()
        self.assertEqual(len(self.team.prompted), 2)
        self.assertIn("【t002·汇报】", self.team.prompted[1][1])
        self.assertEqual(self.state()["pending_deliveries"], [])

    def test_board_read_cache_skips_reparse_until_file_changes(self):
        _, s = self.start()
        self.set_thread("t001", working=False)
        panel_mod = self.mod.load_panel()
        orig_read = panel_mod.read_store_unlocked
        calls = [0]

        def counting_read(path):
            calls[0] += 1
            return orig_read(path)

        panel_mod.read_store_unlocked = counting_read
        try:
            first = s._read_board_threads()
            second = s._read_board_threads()
            third = s._read_board_threads()
            self.assertEqual(calls[0], 1)
            self.assertEqual(len(first), len(second))
            self.assertEqual(len(second), len(third))

            self.set_thread("t002", working=True)
            fourth = s._read_board_threads()
            self.assertEqual(calls[0], 2)
            by_id = {t["id"]: t for t in fourth}
            self.assertIs(by_id["t002"]["working"], True)
        finally:
            panel_mod.read_store_unlocked = orig_read

    def test_bug2_load_panel_honors_custom_panel_path_and_shell_wrapper_fallback(self):
        """Bug #2 回归测试：load_panel(custom_path) 加载自定义 Python panel，非 Python wrapper 安全回退默认 panel。"""
        custom_panel = os.path.join(self.tmp.name, "custom_panel.py")
        with open(custom_panel, "w", encoding="utf-8") as f:
            f.write(
                "import contextlib\n"
                "CUSTOM_MARKER = 'from-custom-panel'\n"
                "REPORT_CONTEXT_KEYS = ('cwd', 'kind')\n"
                "@contextlib.contextmanager\n"
                "def store_lock(path, exclusive=False):\n"
                "    yield\n"
                "def read_store_unlocked(path):\n"
                "    return {'threads': []}\n"
                "def pane_state(meta):\n"
                "    return (meta or {}).get('run_state')\n"
                "def context_tag(th, keys):\n"
                "    return ''\n"
            )
        s = self.syncer(conversation=CID_A, panel=custom_panel)
        loaded = s._panel_mod()
        self.assertEqual(getattr(loaded, "CUSTOM_MARKER", None), "from-custom-panel")

        shell_wrapper = os.path.join(self.tmp.name, "wrapper.sh")
        with open(shell_wrapper, "w", encoding="utf-8") as f:
            f.write("#!/bin/sh\nexit 0\n")
        os.chmod(shell_wrapper, 0o755)
        s_wrap = self.syncer(conversation=CID_A, panel=shell_wrapper)
        fallback = s_wrap._panel_mod()
        self.assertIs(fallback, self.mod.load_panel())

    def test_codex_super_routes_completed_event_even_when_next_turn_has_started(self):
        tpath = os.path.join(self.tmp.name, "rollout.jsonl")

        def record(kind, **payload):
            return {"timestamp": iso(self.now[0] + 1), "type": kind, "payload": payload}

        def message(role, text, **fields):
            return record("response_item", type="message", role=role, content=[{"text": text}], **fields)

        def start(turn_id, text):
            return [
                record("event_msg", type="task_started", turn_id=turn_id),
                record("turn_context", turn_id=turn_id),
                message("user", text),
            ]

        def finish(turn_id, text):
            return [
                message("assistant", text, phase="final_answer"),
                record("event_msg", type="task_complete", turn_id=turn_id, last_agent_message=text),
            ]

        lines = [
            *start("first", "【t001·汇报】\nWorker 已完成"),
            record("response_item", type="function_call_output", call_id="stale", output="已切到工作 Thread t003"),
            message("user", "【看板回复】t002 运行中追加的输入"),
            *finish("first", "Worker 验收完成"),
            *start("second", "【看板回复】t002 查一下进度"),
            record("response_item", type="custom_tool_call", name="exec", call_id="route",
                   input='text(await tools.exec_command({cmd:"panel new \"新卡\" --ingest"}))'),
            record("response_item", type="custom_tool_call_output", call_id="route",
                   output="已新建 t003\n已切到工作 Thread t003"),
            message("assistant", "处理中", phase="commentary"),
            *finish("second", "已新建并处理"),
            *start("terminal", "终端直聊"),
            record("response_item", type="function_call", name="exec_command", call_id="other",
                   arguments=json.dumps({"cmd": "panel show t003"})),
            record("response_item", type="function_call_output", call_id="other", output="已切到工作 Thread t003"),
            *finish("terminal", "仅终端"),
            *start("manual", "【t001-review·ready】交付"),
            *finish("manual", "显式汇报"),
            *start("next", "【看板回复】t002 下一条尚未完成"),
        ]
        with open(tpath, "w", encoding="utf-8") as fh:
            for item in lines:
                fh.write(json.dumps(item, ensure_ascii=False) + "\n")

        self.team.super = {"agent": "codex", "pane_id": "w8:p47"}
        self.team.read_super_session_info = lambda: {"kind": "codex", "pane_id": "w8:p47", "session_id": CID_A}
        s = self.syncer()
        def stop(turn_id):
            parsed = self.mod.parse_codex_super_turn(tpath, anchor="turn:" + turn_id)
            if parsed["ready"] and parsed["tid"]:
                parsed["turn"]["codex_turn"] = (CID_A, turn_id)
                s._post(parsed["tid"], parsed["text"], turn_id, parsed["binding"], parsed["turn"])
        self.assertEqual(s.tick(), 0)
        for turn in ("first", "second", "terminal", "manual", "next", "first"):
            stop(turn)
        self.assertEqual(self.texts("t001"), ["Worker 验收完成", "显式汇报"])
        self.assertEqual(self.notes("t001")[-1]["sender"], "worker:review")
        self.assertEqual(self.texts("t003"), ["已新建并处理"])
        self.assertEqual(self.texts("t002"), [])
        with open(tpath, "a", encoding="utf-8") as fh:
            for item in finish("next", "现在完成了"):
                fh.write(json.dumps(item, ensure_ascii=False) + "\n")
        self.assertEqual(s.tick(), 0)
        stop("next")
        self.assertEqual(self.texts("t002"), ["现在完成了"])

        child = os.path.join(self.tmp.name, "child.jsonl")
        with open(child, "w", encoding="utf-8") as fh:
            for item in [record("session_meta", source={"subagent": "review"}), *lines]:
                fh.write(json.dumps(item, ensure_ascii=False) + "\n")
        self.assertIsNone(self.mod.parse_codex_super_turn(child, anchor="turn:first")["tid"])

    @unittest.skipUnless(sys.platform.startswith("linux"), "Linux inotify")
    def test_stop_waits_for_exact_turn_and_ignores_hook_text(self):
        import runpy
        from pathlib import Path
        hook = runpy.run_path(os.path.join(ENGINE, "scripts", "codex-super-stop.py"))
        root = Path(self.tmp.name)
        (root / "state/super-session.json").write_text(json.dumps({"kind": "codex", "session_id": CID_A}))
        path = root / "rollout.jsonl"
        lines = [
            {"type": "session_meta", "payload": {"id": CID_A}},
            {"type": "event_msg", "payload": {"type": "task_started", "turn_id": CID_B}},
            {"type": "response_item", "payload": {"type": "message", "role": "user",
              "content": [{"text": "【看板回复】t002 验证"}]}},
        ]
        path.write_text("".join(json.dumps(line) + "\n" for line in lines))
        def completion(turn, text):
            return json.dumps({"type": "event_msg", "payload": {
                "type": "task_complete", "turn_id": turn, "last_agent_message": text}})
        with path.open("rb") as stream:
            fd = hook["watch"](path)
            try:
                events = hook["records"](stream, fd, CID_B, timeout=2)
                for line in lines:
                    self.assertEqual(next(events), line)
                with path.open("a") as writer:
                    writer.write(completion(CID_W1, "别的轮次") + "\n" + completion(CID_B, "x" * 140000))
                self.assertEqual(next(events)["payload"]["turn_id"], CID_W1)
                with path.open("a") as writer:
                    writer.write("\n")
                self.assertEqual(next(events)["payload"]["turn_id"], CID_B)
                for sid in (CID_W1, CID_A, CID_A):
                    stream.seek(0)
                    hook["post"](sid, CID_B, stream, fd)
                self.assertEqual(self.texts("t002"), ["x" * 140000])
                self.assertEqual(self.texts("t001"), [])
            finally:
                os.close(fd)

    def test_legacy_codex_spool_cannot_write(self):
        s = self.syncer()
        os.makedirs(s._super_spool_dir(), exist_ok=True)
        with open(os.path.join(s._super_spool_dir(), "late.json"), "w") as stream:
            json.dump({"source": "codex", "session_id": CID_A, "anchor": "turn:fresh",
                       "text": "late variant", "ts": self.now[0]}, stream)
        s.tick()
        self.assertEqual(self.texts("t001"), [])
        self.assertEqual(os.listdir(s._super_spool_dir()), [])

    def test_claude_mid_turn_auto_compaction_preserves_thread_binding(self):
        """Auto-compaction mid-turn injects isCompactSummary=True user record; binding must survive."""
        tpath = os.path.join(self.tmp.name, "claude-compact.jsonl")
        records = [
            {
                "type": "user",
                "uuid": "u1",
                "message": {"role": "user", "content": "【t001·layers·汇报】第一阶段已完成，请验收"},
            },
            {
                "type": "assistant",
                "uuid": "a1",
                "message": {
                    "id": "msg_01",
                    "role": "assistant",
                    "content": [{"type": "tool_use", "id": "tu_1", "name": "Read", "input": {"file_path": "/tmp/a"}}],
                },
            },
            {
                "type": "system",
                "subtype": "compact_boundary",
                "uuid": "sys1",
                "compactMetadata": {"trigger": "auto", "preTokens": 168000},
            },
            {
                "type": "user",
                "uuid": "u_summary",
                "isCompactSummary": True,
                "isVisibleInTranscriptOnly": True,
                "message": {"role": "user", "content": "This session is being continued from a previous conversation..."},
            },
            {
                "type": "assistant",
                "uuid": "a2",
                "message": {
                    "id": "msg_02",
                    "role": "assistant",
                    "content": [{"type": "text", "text": "压缩后继续验收完成，可以推进下一步。"}],
                },
            },
        ]
        with open(tpath, "w", encoding="utf-8") as fh:
            for rec in records:
                fh.write(json.dumps(rec, ensure_ascii=False) + "\n")

        parsed = self.mod.parse_claude_super_turn(tpath, "", anchor="a2")
        self.assertEqual(parsed["tid"], "t001")
        self.assertEqual(parsed["binding"], "本轮由 t001 触发")
        self.assertEqual(parsed["turn"]["worker_name"], "layers")
        self.assertEqual(parsed["text"], "压缩后继续验收完成，可以推进下一步。")

        # Manual /compact resets the turn so subsequent chat is NOT posted to t001.
        with open(tpath, "a", encoding="utf-8") as fh:
            fh.write(json.dumps({
                "type": "system",
                "subtype": "compact_boundary",
                "uuid": "sys2",
                "compactMetadata": {"trigger": "manual", "preTokens": 120000},
            }) + "\n")
            fh.write(json.dumps({
                "type": "user",
                "uuid": "u_summary2",
                "isCompactSummary": True,
                "isVisibleInTranscriptOnly": True,
                "message": {"role": "user", "content": "This session is being continued..."},
            }) + "\n")
            fh.write(json.dumps({
                "type": "assistant",
                "uuid": "a3",
                "message": {"id": "msg_03", "role": "assistant", "content": [{"type": "text", "text": "手动压缩后的终端闲聊"}]},
            }) + "\n")
        parsed_manual = self.mod.parse_claude_super_turn(tpath, "", anchor="a3")
        self.assertIsNone(parsed_manual["tid"])

    def test_multi_super_delivery_queue_no_head_of_line_blocking_and_secondary_codex_stop(self):
        # Configure two Supers: primary `super` (busy) owns t001, default `super2` (idle) owns t002.
        with open(os.path.join(self.tmp.name, "super.json"), "w", encoding="utf-8") as fh:
            json.dump(
                {
                    "super_agent_name": "super",
                    "default_super": "super2",
                    "super": {"kind": "claude", "model": "opus", "effort": ""},
                    "supers": {"super2": {"kind": "codex", "model": "gpt-6.3-astra", "effort": "medium"}},
                },
                fh,
            )
        # Bind t001 to primary `super`, leave t002 on default `super2`.
        with open(self.board, encoding="utf-8") as fh:
            board = json.load(fh)
        for th in board["threads"]:
            if th["id"] == "t001":
                th.setdefault("meta", {})["super"] = "super"
        with open(self.board, "w", encoding="utf-8") as fh:
            json.dump(board, fh, ensure_ascii=False, indent=2)

        self.team.super = {"agent": "claude", "pane_id": "w1:p1", "agent_status": "working"}
        self.team.agents["super2"] = {"agent": "codex", "pane_id": "w2:p2", "agent_status": "idle"}

        s = self.syncer()
        # Queue t001 FIRST (target=super, busy), then t002 (target=super2, idle).
        s._enqueue_delivery(key="k1", tid="t001", kind="report", body_short="给主 Super", msg_id="m-101", now=self.now[0])
        s._enqueue_delivery(key="k2", tid="t002", kind="report", body_short="给副 Super", msg_id="m-201", now=self.now[0])
        s._tick_deliveries(self.now[0])

        # t002 must deliver immediately to super2 even though t001 is ahead of it and super is busy!
        self.assertEqual(len(self.team.prompted), 1)
        self.assertEqual(self.team.prompted[0][0], "super2")
        self.assertIn("给副 Super", self.team.prompted[0][1])
        self.assertEqual([it["tid"] for it in s.state["pending_deliveries"]], ["t001"])

        # Once super becomes idle, t001 delivers to super.
        self.team.super["agent_status"] = "idle"
        s._tick_deliveries(self.now[0] + 1)
        self.assertEqual([p[0] for p in self.team.prompted], ["super2", "super"])
        self.assertIn("给主 Super", self.team.prompted[1][1])
        self.assertEqual(s.state["pending_deliveries"], [])

        # codex-super-stop.py recognizes secondary Super session file state/super-sessions/super2.json.
        import runpy
        from pathlib import Path
        hook = runpy.run_path(os.path.join(ENGINE, "scripts", "codex-super-stop.py"))
        sec_dir = Path(self.tmp.name) / "state" / "super-sessions"
        sec_dir.mkdir(parents=True, exist_ok=True)
        (sec_dir / "super2.json").write_text(json.dumps({"kind": "codex", "session_id": CID_B, "pane_id": "w2:p2"}))
        self.assertTrue(hook["active"](CID_B))
        self.assertFalse(hook["active"](CID_W1))


if __name__ == "__main__":
    unittest.main()

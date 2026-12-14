#!/usr/bin/env python3
"""Unit tests for bin/panel and bin/panel-deliver."""

from __future__ import annotations

import importlib.machinery
import importlib.util
import json
import os
import stat
import subprocess
import sys
import tempfile
import threading
import time
import unittest

REPO_ROOT = os.path.dirname(os.path.dirname(os.path.realpath(__file__)))
BIN_DIR = os.path.join(REPO_ROOT, "bin")
PANEL_BIN = os.path.join(BIN_DIR, "panel")
DELIVER_BIN = os.path.join(BIN_DIR, "panel-deliver")

if REPO_ROOT not in sys.path:
    sys.path.insert(0, REPO_ROOT)

from lib import channel_inbox, thread_store


def load_module(name, path):
    loader = importlib.machinery.SourceFileLoader(name, path)
    spec = importlib.util.spec_from_loader(name, loader)
    mod = importlib.util.module_from_spec(spec)
    loader.exec_module(mod)
    return mod


panel_deliver = load_module("panel_deliver_mod", DELIVER_BIN)
panel = load_module("panel_mod", PANEL_BIN)


class TestPanelCLI(unittest.TestCase):
    def setUp(self):
        self.tmpdir = tempfile.TemporaryDirectory()
        self.threads_file = os.path.join(self.tmpdir.name, "state", "threads.json")
        self.env = os.environ.copy()
        for key in (
            "SUPER_NO_DELIVER",
            "SUPER_TEST_MODE",
            "HERDR_NO_HOST_DISCOVERY",
            "SUPER_ALLOW_TMP_HOST_HERDR",
            "HERDR_SOCKET_PATH",
            "HERDR_SESSION",
        ):
            self.env.pop(key, None)
        self.env["SUPER_HOME"] = self.tmpdir.name
        self.env["SUPER_THREADS_FILE"] = self.threads_file
        self.env.pop("SUPER_INBOX_DIR", None)

    def tearDown(self):
        self.tmpdir.cleanup()

    def run_panel(self, *args, check=True, json_out=True, stdin=None):
        if json_out and args and args[0] in ("new", "update", "note", "working"):
            args = (*args, "--json")
        proc = subprocess.run(
            [sys.executable, PANEL_BIN, *args],
            env=self.env,
            capture_output=True,
            text=True,
            input=stdin,
        )
        if check and proc.returncode != 0:
            self.fail(f"panel {args} failed ({proc.returncode}): {proc.stderr}")
        return proc

    def load_store(self):
        with open(self.threads_file, encoding="utf-8") as f:
            return json.load(f)

    def messages_path(self, tid):
        return thread_store.messages_file_path(tid, data_path=self.threads_file)

    def messages(self, tid, scope="all"):
        return thread_store.read_thread_messages(tid, data_path=self.threads_file, scope=scope)

    def seed_messages(self, tid, msgs):
        mp = self.messages_path(tid)
        doc = thread_store.default_messages_doc(tid)
        doc["messages"] = list(msgs)
        thread_store.write_messages_atomic_unlocked(mp, doc)
        with panel.store_lock(self.threads_file):
            store = panel.read_store_unlocked(self.threads_file)
            th = panel.find_thread(store, tid)
            thread_store.refresh_thread_index_stats(th, doc["messages"])
            panel.write_store_atomic_unlocked(self.threads_file, store)

    def test_write_receipts_are_one_line_by_default(self):
        out = self.run_panel("new", "极简回执", json_out=False).stdout.strip()
        self.assertEqual(out, "t001 已新建 极简回执")
        out = self.run_panel("working", "t001", "on", json_out=False).stdout.strip()
        self.assertEqual(out, "t001 [进行中] 已标为进行中")
        out = self.run_panel("note", "t001", "第一条", json_out=False).stdout.strip()
        self.assertEqual(out, "t001 [进行中] 已追加 m-001")
        out = self.run_panel("working", "t001", "off", json_out=False).stdout.strip()
        self.assertEqual(out, "t001 已去掉进行中")
        out = self.run_panel("update", "t001", "--summary", "x", json_out=False).stdout.strip()
        self.assertEqual(out, "t001 已更新")

    def test_meta_default_merge_delete_and_preserved(self):
        t = json.loads(self.run_panel("new", "带 meta").stdout)
        self.assertEqual(t["meta"], {})
        t = json.loads(self.run_panel(
            "new", "外部渠道来的", "--meta", "conversation_id=conv_1", "--meta", "thread_key=tk_1",
            "--meta-json", '{"level": "deep", "nested": {"a": [1, 2]}}').stdout)
        self.assertEqual(t["meta"], {"level": "deep", "nested": {"a": [1, 2]}, "conversation_id": "conv_1", "thread_key": "tk_1"})
        u = json.loads(self.run_panel("update", "t002", "--meta", "thread_key=", "--meta", "pane_id=w1:p2",
                                      "--meta-json", '{"nested": null}').stdout)
        self.assertEqual(u["meta"], {"level": "deep", "conversation_id": "conv_1", "pane_id": "w1:p2"})
        # 其他写命令不丢 meta
        self.run_panel("note", "t002", "结论")
        self.run_panel("working", "t002", "on")
        self.run_panel("note", "t002", "收尾", "--hand-back")
        self.run_panel("update", "t002", "--title", "改名")
        th = [x for x in self.load_store()["threads"] if x["id"] == "t002"][0]
        self.assertEqual(th["meta"], {"level": "deep", "conversation_id": "conv_1", "pane_id": "w1:p2"})
        # ls --json 也带 meta 给 Super 自己用；网页侧由网关剥掉
        ls = json.loads(self.run_panel("ls", "--json").stdout)
        self.assertIn("meta", ls["threads"][0])
        bad = self.run_panel("update", "t002", "--meta", "novalue", check=False)
        self.assertNotEqual(bad.returncode, 0)
        bad = self.run_panel("update", "t002", "--meta-json", "[1]", check=False)
        self.assertNotEqual(bad.returncode, 0)

    def test_legacy_thread_without_meta_gets_one_on_update(self):
        os.makedirs(os.path.dirname(self.threads_file), exist_ok=True)
        with open(self.threads_file, "w", encoding="utf-8") as f:
            json.dump({"version": 1, "next_id": 2, "threads": [
                {"id": "th-001", "title": "旧", "status": "working", "messages": [], "reports": []}]}, f)
        t = json.loads(self.run_panel("note", "th-001", "x").stdout)
        self.assertNotIn("meta", t)
        self.assertIs(t["working"], True)
        self.assertNotIn("status", self.load_store()["threads"][0])
        t = json.loads(self.run_panel("update", "th-001", "--meta", "cwd=/tmp").stdout)
        self.assertEqual(t["meta"], {"cwd": "/tmp"})

    def test_stdin_bodies_keep_special_characters(self):
        raw = "第一行 `rm -rf /` $(whoami) \"引号\" 'x'\n\n- 列表\n```sh\necho $HOME\n```"
        t = json.loads(self.run_panel("new", "原文", "--stdin", "--sender", "Alice", stdin=raw).stdout)
        self.assertNotIn("messages", t)
        self.assertEqual(t["msg_count"], 1)
        self.assertTrue(os.path.isfile(self.messages_path("t001")))
        msgs = self.messages("t001")
        self.assertEqual(msgs[0]["text"], raw.strip())
        self.assertEqual(msgs[0]["role"], "incoming")
        draft_path = os.path.join(self.tmpdir.name, "draft.md")
        with open(draft_path, "w", encoding="utf-8") as f:
            f.write("拟回复 $(x)\n第二行\n")
        n = json.loads(self.run_panel("note", "t001", "--stdin", "--draft-file", draft_path,
                                      stdin="结论 `code`\n多行").stdout)
        self.assertNotIn("messages", n)
        self.assertEqual(n["msg_count"], 2)
        self.assertIs(n["has_draft"], True)
        msg = self.messages("t001")[-1]
        self.assertEqual(msg["text"], "结论 `code`\n多行")
        self.assertEqual(msg["draft"], "拟回复 $(x)\n第二行\n")
        conflict = self.run_panel("note", "t001", "参数", "--stdin", stdin="x", check=False)
        self.assertNotEqual(conflict.returncode, 0)
        self.assertIn("三选一", conflict.stderr)
        empty = self.run_panel("note", "t001", "--stdin", stdin="  \n", check=False)
        self.assertNotEqual(empty.returncode, 0)

    def test_json_stdin_note_and_new(self):
        payload = {"text": "结论\n第二行", "draft": "拟回复", "quote": "原话", "reports": ["/abs/r.md"],
                   "meta": {"thread_key": "tk_9"}}
        self.run_panel("new", "json 入口", "--json-stdin",
                       stdin=json.dumps({"text": "对方原话", "sender": "Bob", "meta": {"conversation_id": "conv_9"}}))
        n = json.loads(self.run_panel("note", "t001", "--json-stdin", stdin=json.dumps(payload)).stdout)
        self.assertEqual(n["meta"], {"conversation_id": "conv_9", "thread_key": "tk_9"})
        msgs = self.messages("t001")
        msg = msgs[-1]
        self.assertEqual((msg["text"], msg["draft"], msg["quote"], msg["reports"]),
                         ("结论\n第二行", "拟回复", "原话", ["/abs/r.md"]))
        self.assertEqual(msgs[0]["sender"], "Bob")
        for bad in ('[1]', '{"text": "x", "evil": 1}', '{"text": "x", "status": "done"}', 'not json',
                    '{"text": "x", "meta": "str"}', '{"text": "x", "done": true}', '{"text": "x", "working": true}'):
            r = self.run_panel("note", "t001", "--json-stdin", stdin=bad, check=False)
            self.assertNotEqual(r.returncode, 0, bad)
        self.assertEqual(len(self.messages("t001")), 2)
        self.assertNotIn("messages", self.load_store()["threads"][0])

    def test_done_waits_for_thread_and_all_workers(self):
        self.run_panel("new", "并行执行")
        self.run_panel("working", "t001", "on")

        def rejected():
            before = self.load_store()
            result = self.run_panel("done", "t001", check=False)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("进行中", result.stderr)
            self.assertEqual(self.load_store(), before)

        rejected()
        self.run_panel("working", "t001", "off")
        self.run_panel("update", "t001", "--meta", "run_state=open")
        rejected()
        workers = {"a": {"run_state": "idle", "pane_id": "w1:p1"}, "b": {"run_state": "working"}}
        self.run_panel("update", "t001", "--meta-json", json.dumps({"run_state": "ended", "workers": workers}))
        rejected()
        self.mark_done("t001")
        rejected()
        self.run_panel("reopen", "t001")
        self.assertFalse(self.thread("t001")["done"])
        workers["b"]["run_state"] = "ended"
        self.run_panel("update", "t001", "--meta-json", json.dumps({"workers": workers}))
        self.run_panel("done", "t001")
        self.assertTrue(self.thread("t001")["done"])
        self.assertEqual(self.thread("t001")["done_worker_panes"], {"a": "w1:p1"})

    def test_working_is_the_only_state_and_set_silently(self):
        self.run_panel("new", "要派单的")
        self.age("t001")
        before = self.thread("t001")
        self.assertEqual((before["working"], before["done"]), (False, False))
        on = json.loads(self.run_panel("working", "t001", "on").stdout)
        self.assertIs(on["working"], True)
        self.assertNotIn("done", on)
        self.assertEqual(self.thread("t001"), dict(before, working=True))
        st = os.stat(self.threads_file)
        self.run_panel("working", "t001", "on")
        st2 = os.stat(self.threads_file)
        self.assertEqual((st.st_ino, st.st_mtime_ns), (st2.st_ino, st2.st_mtime_ns))
        self.run_panel("working", "t001", "off")
        self.assertEqual(self.thread("t001"), before)
        for args in (("working", "t001", "maybe"), ("working", "t404", "on"), ("state", "t001", "done"),
                     ("note", "t001", "x", "--status", "done"), ("note", "t001", "x", "--if-status", "working"),
                     ("note", "t001", "x", "--close"), ("new", "x", "--status", "action"),
                     ("update", "t001", "--status", "done"), ("ls", "--status", "done")):
            r = self.run_panel(*args, check=False, json_out=False)
            self.assertNotEqual(r.returncode, 0, args)
        self.assertEqual(self.load_store()["threads"], [before])

    def test_legacy_status_becomes_two_flags_without_losing_anything(self):
        legacy = [
            {"id": "th-001", "title": "做完的", "status": "done", "pinned": True, "read_msg_id": "m-002",
             "unread_count": 0, "msg_count": 2, "meta": {"run_state": "ended", "nested": {"a": [1]}},
             "updated_at": "2026-11-20T10:01:00+08:00"},
            {"id": "th-002", "title": "在跑的", "status": "working", "meta": {"run_state": "working"},
             "unread_count": 0, "updated_at": "2026-11-21T10:00:00+08:00"},
            {"id": "th-003", "title": "待处理的", "status": "action", "unread_count": 0,
             "updated_at": "2026-11-22T10:00:00+08:00"},
            {"id": "th-004", "title": "混合", "status": "action", "working": True, "done": True},
            {"id": "th-005", "title": "新格式", "working": True, "done": True},
            {"id": "th-006", "title": "坏值", "working": "yes", "done": 1},
        ]
        os.makedirs(os.path.dirname(self.threads_file), exist_ok=True)
        with open(self.threads_file, "w", encoding="utf-8") as f:
            json.dump({"version": 1, "next_id": 7, "threads": legacy}, f, ensure_ascii=False)
        self.run_panel("pin", "th-003")
        after = self.load_store()
        self.assertEqual(after["version"], 2)
        want = {"th-001": (False, True), "th-002": (True, False), "th-003": (False, False),
                "th-004": (False, False), "th-005": (True, True), "th-006": (False, False)}
        self.assertEqual({t["id"]: (t["working"], t["done"]) for t in after["threads"]}, want)
        self.assertEqual(after["next_id"], 7)
        for old, new in zip(legacy, after["threads"]):
            self.assertNotIn("status", new)
            self.assertNotIn("messages", new)
            kept = {k: v for k, v in old.items() if k not in ("status", "working", "done", "messages")}
            if old["id"] == "th-003":
                kept["pinned"] = True
            self.assertEqual({k: v for k, v in new.items() if k not in ("working", "done")}, kept, old["id"])
        ls = self.run_panel("ls", json_out=False).stdout
        self.assertEqual([l.split()[0] for l in ls.splitlines()], ["th-002", "th-005", "th-003", "th-001", "th-004", "th-006"])
        self.assertNotIn("Done", ls)
        dump = self.run_panel("ls", "--json").stdout + self.run_panel("show", "th-001", "--json").stdout
        self.assertNotIn('"done"', dump)
        self.assertEqual(json.loads(self.run_panel("ls", "--json").stdout)["counts"], {"working": 2, "unread": 0, "total": 6})

    def test_lifecycle_new_update_note_state_ls_show_rm(self):
        r1 = self.run_panel(
            "new",
            "审批外部回复",
            "--source",
            "Slack DM",
            "--summary",
            "需要确认是否发出",
            "--draft",
            "好的，今天下午处理。",
            "--report",
            "/home/alice/super/threads/t009.d/report.md",
        )
        t1 = json.loads(r1.stdout)
        self.assertEqual(t1["id"], "t001")
        self.assertIs(t1["working"], False)
        self.assertEqual(t1["source"], "Slack DM")
        self.assertEqual(t1["draft"], "好的，今天下午处理。")
        self.assertEqual(t1["reports"], ["/home/alice/super/threads/t009.d/report.md"])

        r2 = self.run_panel("new", "后台巡检", "--summary", "跑测试中")
        t2 = json.loads(r2.stdout)
        self.assertEqual(t2["id"], "t002")
        t2 = json.loads(self.run_panel("working", "t002", "on").stdout)
        self.assertIs(t2["working"], True)

        u1 = json.loads(
            self.run_panel(
                "update",
                "t001",
                "--summary",
                "已补充上下文",
                "--add-report",
                "/home/alice/super/context/projects/my-app.md",
            ).stdout
        )
        self.assertEqual(u1["summary"], "已补充上下文")
        self.assertEqual(len(u1["reports"]), 2)

        u2 = json.loads(self.run_panel("update", "t001", "--clear-draft").stdout)
        self.assertEqual(u2["draft"], "")
        self.assertNotIn("has_draft", u2)

        n1 = json.loads(self.run_panel("note", "t001", "已发送给对方").stdout)
        self.assertIs(n1["working"], False)
        self.assertEqual(n1["msg_count"], 1)
        self.assertNotIn("messages", n1)
        t1_msgs = self.messages("t001")
        self.assertEqual(len(t1_msgs), 1)
        self.assertEqual(t1_msgs[0]["role"], "super")
        self.assertEqual(t1_msgs[0]["id"], "m-001")
        self.assertNotIn("delivered", t1_msgs[0])

        self.mark_done("t001")
        ls_all = json.loads(self.run_panel("ls", "--json").stdout)
        self.assertEqual(ls_all["counts"], {"working": 1, "unread": 1, "total": 2})
        self.assertEqual([t["id"] for t in ls_all["threads"]], ["t002", "t001"])
        self.assertNotIn("done", ls_all["threads"][1])

        show_txt = self.run_panel("show", "t001").stdout
        self.assertIn("审批外部回复", show_txt)
        self.assertIn("已发送给对方", show_txt)
        self.assertIn("进行中: 否", show_txt)
        self.assertIn("进行中: 是", self.run_panel("show", "t002").stdout)
        show_json = json.loads(self.run_panel("show", "t001", "--json").stdout)
        self.assertEqual(show_json["id"], "t001")
        self.assertNotIn("done", show_json)
        self.assertIs(self.thread("t001")["done"], True)

        rm_res = json.loads(self.run_panel("rm", "t001").stdout)
        self.assertEqual(rm_res, {"ok": True, "removed": "t001"})

        t3 = json.loads(self.run_panel("new", "第三条").stdout)
        self.assertEqual(t3["id"], "t003")

        bad = self.run_panel("show", "t999", check=False)
        self.assertNotEqual(bad.returncode, 0)

    def test_streaming_thread_incoming_and_multi_round_super_notes(self):
        t1 = json.loads(
            self.run_panel(
                "new",
                "Alice 私聊追问",
                "--source",
                "Slack DM",
                "--sender",
                "Alice",
                "--incoming",
                "那个只读基线是系统自带挂载的吗？\n链接 https://example.com/doc",
                "--quote",
                "上一条关于部署架构的讨论",
            ).stdout
        )
        self.assertEqual(t1["id"], "t001")
        self.assertEqual(t1["summary"], "")
        self.assertEqual(t1["msg_count"], 1)
        self.assertEqual(t1["preview"]["who"], "Alice")
        msgs = self.messages("t001")
        self.assertEqual(len(msgs), 1)
        m1 = msgs[0]
        self.assertEqual(m1["role"], "incoming")
        self.assertEqual(m1["sender"], "Alice")
        self.assertEqual(m1["quote"], "上一条关于部署架构的讨论")
        self.assertIn("https://example.com/doc", m1["text"])

        t1 = json.loads(
            self.run_panel(
                "note",
                "t001",
                "已核实是自建 bare 仓 + 只读挂载",
                "--draft",
                "不是系统自带挂载，是我们自建的。",
                "--report",
                "/home/alice/super/threads/t008.d/report.md",
                "--report",
                "/home/alice/super/threads/t011.d/report.md",
            ).stdout
        )
        self.assertEqual(t1["msg_count"], 2)
        self.assertIs(t1["has_draft"], True)
        msgs = self.messages("t001")
        m2 = msgs[1]
        self.assertEqual(m2["role"], "super")
        self.assertEqual(m2["draft"], "不是系统自带挂载，是我们自建的。")
        self.assertEqual(
            m2["reports"],
            [
                "/home/alice/super/threads/t008.d/report.md",
                "/home/alice/super/threads/t011.d/report.md",
            ],
        )

        t1 = json.loads(
            self.run_panel(
                "note",
                "t001",
                "明白啦，那改代码的时候怎么办？",
                "--role",
                "incoming",
                "--sender",
                "Alice",
                "--quote",
                "不是系统自带挂载",
            ).stdout
        )
        self.assertEqual(t1["msg_count"], 3)
        msgs = self.messages("t001")
        self.assertEqual(msgs[2]["role"], "incoming")
        self.assertEqual(msgs[2]["sender"], "Alice")

        t1 = json.loads(
            self.run_panel(
                "note",
                "t001",
                "补充 worktree 说明",
                "--draft",
                "改代码时临时拉独立 git worktree。",
            ).stdout
        )
        self.assertEqual(t1["msg_count"], 4)
        msgs = self.messages("t001")
        self.assertEqual(msgs[1]["draft"], "不是系统自带挂载，是我们自建的。")
        self.assertEqual(msgs[3]["draft"], "改代码时临时拉独立 git worktree。")

        ls_txt = self.run_panel("ls").stdout
        self.assertIn("补充 worktree 说明", ls_txt)
        show_txt = self.run_panel("show", "t001").stdout
        self.assertIn("Alice", show_txt)
        self.assertIn("引用: 上一条关于部署架构的讨论", show_txt)
        self.assertIn("拟回复: 改代码时临时拉独立 git worktree。", show_txt)

    def thread(self, tid):
        return [t for t in self.load_store()["threads"] if t["id"] == tid][0]

    def mark_done(self, tid, done=True):
        with panel.store_lock(self.threads_file):
            store = panel.read_store_unlocked(self.threads_file)
            panel.find_thread(store, tid)["done"] = done
            panel.write_store_atomic_unlocked(self.threads_file, store)

    def age(self, tid, ts="2026-01-02T03:04:05+08:00"):
        store = self.load_store()
        for t in store["threads"]:
            if t["id"] == tid:
                t["updated_at"] = ts
        with open(self.threads_file, "w", encoding="utf-8") as f:
            json.dump(store, f, ensure_ascii=False, indent=2)
        return ts

    def test_pin_and_unpin_are_silent_bookkeeping(self):
        self.run_panel("new", "算力与机器每日巡检", "--source", "定时巡检",
                       "--meta", "conversation_id=conv_1", "--meta", "pane_id=w1:p2")
        self.run_panel("new", "另一条")
        self.run_panel("working", "t001", "on")
        self.age("t001")
        before = self.thread("t001")
        self.assertNotIn("pinned", before)

        out = self.run_panel("pin", "t001").stdout.strip()
        self.assertEqual(out, "t001 [进行中] 已置顶")
        after = self.thread("t001")
        self.assertIs(after["pinned"], True)
        self.assertEqual({k: v for k, v in after.items() if k != "pinned"}, before)
        self.assertNotIn("pinned", self.thread("t002"))

        st = os.stat(self.threads_file)
        self.assertEqual(self.run_panel("pin", "t001").stdout.strip(), "t001 [进行中] 已置顶")
        st2 = os.stat(self.threads_file)
        self.assertEqual((st.st_ino, st.st_mtime_ns), (st2.st_ino, st2.st_mtime_ns))

        j = json.loads(self.run_panel("pin", "t001", "--json").stdout)
        self.assertIs(j["pinned"], True)

        out = self.run_panel("unpin", "t001").stdout.strip()
        self.assertEqual(out, "t001 [进行中] 已取消置顶")
        self.assertEqual(self.thread("t001"), before)
        self.assertEqual(self.run_panel("unpin", "t001").stdout.strip(), "t001 [进行中] 已取消置顶")
        self.assertEqual(self.thread("t001"), before)

        for cmd in ("pin", "unpin"):
            bad = self.run_panel(cmd, "t999", check=False)
            self.assertNotEqual(bad.returncode, 0)
            self.assertIn("未找到", bad.stderr)

    def test_pin_flags_on_new_update_note_and_json_stdin(self):
        t = json.loads(self.run_panel("new", "每日简报", "--pin").stdout)
        self.assertIs(t["pinned"], True)
        self.assertEqual(t["meta"], {})
        plain = json.loads(self.run_panel("new", "普通", "--unpin").stdout)
        self.assertNotIn("pinned", plain)

        ts = self.age("t001")
        u = json.loads(self.run_panel("update", "t001", "--unpin").stdout)
        self.assertNotIn("pinned", u)
        self.assertEqual(u["updated_at"], ts)
        u = json.loads(self.run_panel("update", "t001", "--pin", "--summary", "今天的简报").stdout)
        self.assertIs(u["pinned"], True)
        self.assertEqual(u["summary"], "今天的简报")
        self.assertEqual(u["preview"], {"text": "今天的简报", "role": "super"})
        self.assertNotEqual(u["updated_at"], ts)
        self.age("t001")
        u = json.loads(self.run_panel("update", "t001").stdout)
        self.assertNotEqual(u["updated_at"], ts)

        n = json.loads(self.run_panel("note", "t001", "第一期", "--unpin").stdout)
        self.assertNotIn("pinned", n)
        self.assertEqual(self.messages("t001")[-1]["text"], "第一期")
        n = json.loads(self.run_panel("note", "t001", "第二期", "--pin").stdout)
        self.assertIs(n["pinned"], True)

        both = self.run_panel("update", "t001", "--pin", "--unpin", check=False)
        self.assertNotEqual(both.returncode, 0)

        n = json.loads(self.run_panel("note", "t002", "--json-stdin",
                                      stdin=json.dumps({"text": "置顶它", "pinned": True})).stdout)
        self.assertIs(n["pinned"], True)
        n = json.loads(self.run_panel("note", "t002", "--json-stdin",
                                      stdin=json.dumps({"text": "取消", "pinned": False})).stdout)
        self.assertNotIn("pinned", n)
        for bad in ('{"text": "x", "pinned": "yes"}', '{"text": "x", "pinned": 1}'):
            r = self.run_panel("note", "t002", "--json-stdin", stdin=bad, check=False)
            self.assertNotEqual(r.returncode, 0, bad)
            self.assertIn("pinned", r.stderr)
        self.assertEqual(len(self.messages("t002")), 2)

    def test_other_writes_keep_pinned_and_ls_show_mark_it(self):
        self.run_panel("new", "巡检", "--pin")
        self.run_panel("new", "在跑的事")
        self.run_panel("working", "t002", "on")
        self.run_panel("note", "t001", "今日结论", "--meta", "thread_key=tk_1")
        self.run_panel("working", "t001", "on")
        self.run_panel("working", "t001", "off")
        self.run_panel("update", "t001", "--title", "算力与机器每日巡检", "--add-report", "/abs/r.md")
        self.assertIs(self.thread("t001")["pinned"], True)

        lines = self.run_panel("ls", json_out=False).stdout.strip().splitlines()
        self.assertTrue(lines[0].startswith("t002  [进行中]  ("), lines)
        self.assertTrue(lines[1].startswith("t001  [置顶]  ("), lines)
        self.assertNotIn("[置顶]", lines[0])
        ls = json.loads(self.run_panel("ls", "--json").stdout)
        self.assertEqual([(t["id"], t.get("pinned")) for t in ls["threads"]], [("t002", None), ("t001", True)])
        self.assertEqual(ls["counts"], {"working": 1, "unread": 1, "total": 2})
        self.assertIn("| 已置顶", self.run_panel("show", "t001").stdout)
        self.assertNotIn("已置顶", self.run_panel("show", "t002").stdout)

        store = self.load_store()
        store["threads"][1]["pinned"] = False
        with open(self.threads_file, "w", encoding="utf-8") as f:
            json.dump(store, f)
        self.assertNotIn("[置顶]", self.run_panel("ls", json_out=False).stdout.splitlines()[0])
        self.run_panel("unpin", "t002")
        self.assertNotIn("pinned", self.thread("t002"))

    def test_pin_races_with_other_cli_writes(self):
        self.run_panel("new", "被频繁追加")
        self.run_panel("new", "要置顶的")
        errors = []

        def run(*args):
            try:
                self.run_panel(*args)
            except Exception as exc:  # noqa: BLE001
                errors.append(exc)

        jobs = [threading.Thread(target=run, args=("note", "t001", f"第 {i} 条")) for i in range(10)]
        jobs += [threading.Thread(target=run, args=("pin" if i % 2 == 0 else "unpin", "t002")) for i in range(5)]
        jobs.append(threading.Thread(target=run, args=("pin", "t002")))
        for j in jobs[:-1]:
            j.start()
        for j in jobs[:-1]:
            j.join()
        jobs[-1].start()
        jobs[-1].join()
        self.assertEqual(errors, [])
        self.assertEqual(len(self.messages("t001")), 10)
        self.assertEqual(self.thread("t001")["msg_count"], 10)
        self.assertIs(self.thread("t002")["pinned"], True)
        self.assertNotIn("pinned", self.thread("t001"))

    def gateway_mark_read(self, tid, msg_id=None):
        with panel.store_lock(self.threads_file):
            store = panel.read_store_unlocked(self.threads_file)
            th = panel.find_thread(store, tid)
            mp = thread_store.messages_file_path(th["id"], data_path=self.threads_file)
            with thread_store.messages_lock(mp, exclusive=False):
                all_msgs = thread_store.read_messages_unlocked(mp, tid=th["id"])["messages"]
            visible = [m for m in all_msgs if thread_store.is_visible_role(m.get("role"))]
            ids = [m.get("id") for m in visible]
            target = msg_id or (ids[-1] if ids else None)
            cur = th.get("read_msg_id")
            if target in ids and ids.index(target) > (ids.index(cur) if cur in ids else -1):
                th["read_msg_id"] = target
                thread_store.refresh_thread_index_stats(th, all_msgs)
                panel.write_store_atomic_unlocked(self.threads_file, store)
            return th.get("read_msg_id")

    def test_unread_count_follows_the_board_rule(self):
        msgs = [
            {"id": "m-001", "role": "incoming", "text": "a"},
            {"id": "m-002", "role": "super", "text": "b"},
            {"id": "m-003", "role": "user", "text": "c"},
            {"id": "m-004", "role": "super", "text": "d"},
        ]
        self.assertEqual(thread_store.compute_unread(msgs, None)[0], 3)
        self.assertEqual(thread_store.compute_unread(msgs, "m-002")[0], 1)
        self.assertEqual(thread_store.compute_unread(msgs, "m-003")[0], 1)
        self.assertEqual(thread_store.compute_unread(msgs, "m-004")[0], 0)
        self.assertEqual(thread_store.compute_unread(msgs[:3], "m-002")[0], 0)
        self.assertEqual(thread_store.compute_unread(msgs, "m-404")[0], 3)
        self.assertEqual(thread_store.compute_unread(msgs, "")[0], 3)
        self.assertEqual(thread_store.compute_unread([], None)[0], 0)
        # panel.unread_count reads v2 index unread_count directly
        self.assertEqual(panel.unread_count({"unread_count": 3}), 3)
        self.assertEqual(panel.unread_count({"unread_count": 0}), 0)
        self.assertEqual(panel.unread_count({"unread_count": -2}), 0)
        self.assertEqual(panel.unread_count({"unread_count": True}), 0)
        self.assertEqual(panel.unread_count({}), 0)

    def test_read_mark_survives_every_cli_write(self):
        self.run_panel("new", "算力与机器每日巡检", "--incoming", "第一期原话")
        self.run_panel("note", "t001", "第一期结论")
        self.run_panel("new", "另一条")
        self.assertEqual(panel.unread_count(self.thread("t001")), 2)
        self.assertEqual(self.gateway_mark_read("t001"), "m-002")
        self.assertEqual(panel.unread_count(self.thread("t001")), 0)
        self.assertNotIn("[未读", self.run_panel("ls", json_out=False).stdout.splitlines()[-1])

        self.age("t001")
        self.run_panel("working", "t001", "on")
        self.run_panel("update", "t001", "--summary", "换个摘要", "--add-report", "/abs/r.md", "--meta", "k=v")
        self.run_panel("pin", "t001")
        self.run_panel("unpin", "t001")
        self.run_panel("update", "t001", "--pin", "--title", "算力与机器每日巡检 v2")
        self.run_panel("note", "t001", "第二期结论", "--hand-back")
        self.run_panel("note", "t001", "--json-stdin",
                       stdin=json.dumps({"text": "对方又追问", "role": "incoming", "sender": "Carol"}))
        self.run_panel("new", "第三条", "--incoming", "新来的")
        self.run_panel("rm", "t002")
        th = self.thread("t001")
        self.assertEqual(th["read_msg_id"], "m-002")
        self.assertEqual(panel.unread_count(th), 2)
        self.assertIs(th["pinned"], True)
        self.assertNotIn("read_msg_id", self.thread("t003"))

        lines = {l.split()[0]: l for l in self.run_panel("ls", json_out=False).stdout.strip().splitlines()}
        self.assertIn("算力与机器每日巡检 v2 [未读:2] — ", lines["t001"])
        self.assertIn("第三条 [未读:1] — ", lines["t003"])
        self.assertIn("| 已置顶 | 未读 2", self.run_panel("show", "t001").stdout)
        ls = json.loads(self.run_panel("ls", "--json").stdout)
        self.assertEqual({t["id"]: t.get("read_msg_id") for t in ls["threads"]}, {"t001": "m-002", "t003": None})

        self.gateway_mark_read("t001")
        lines = {l.split()[0]: l for l in self.run_panel("ls", json_out=False).stdout.strip().splitlines()}
        self.assertNotIn("[未读", lines["t001"])
        self.assertNotIn("未读", self.run_panel("show", "t001").stdout.splitlines()[1])

        r = self.run_panel("note", "t001", "--json-stdin", stdin='{"text": "x", "read_msg_id": "m-001"}', check=False)
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("read_msg_id", r.stderr)
        self.assertEqual(self.thread("t001")["read_msg_id"], "m-004")

    def test_read_mark_races_with_cli_writes(self):
        self.run_panel("new", "项目每日简报", "--pin", "--incoming", "开个简报")
        notes, marks, errors = 12, [], []

        def note(i):
            try:
                self.run_panel("note", "t001", f"第 {i} 期简报")
            except Exception as exc:  # noqa: BLE001
                errors.append(exc)

        def reader():
            try:
                for _ in range(30):
                    marks.append(self.gateway_mark_read("t001"))
                    time.sleep(0.01)
            except Exception as exc:  # noqa: BLE001
                errors.append(exc)

        jobs = [threading.Thread(target=note, args=(i,)) for i in range(notes)]
        jobs.append(threading.Thread(target=reader))
        for j in jobs:
            j.start()
        for j in jobs:
            j.join()
        self.assertEqual(errors, [])
        th = self.thread("t001")
        ids = [m["id"] for m in self.messages("t001")]
        self.assertEqual(len(ids), 1 + notes)
        self.assertEqual(th["msg_count"], 1 + notes)
        self.assertIs(th["pinned"], True)
        self.assertIn(th["read_msg_id"], ids)
        positions = [ids.index(m) for m in marks if m]
        self.assertEqual(positions, sorted(positions))
        self.assertEqual(ids.index(th["read_msg_id"]), positions[-1])
        self.assertEqual(self.gateway_mark_read("t001"), ids[-1])
        self.assertEqual(panel.unread_count(self.thread("t001")), 0)
        self.assertEqual(self.gateway_mark_read("t001", "m-002"), ids[-1])
        self.run_panel("note", "t001", "明天这一期")
        self.assertEqual(panel.unread_count(self.thread("t001")), 1)

    def test_concurrent_cli_writes_preserve_all_threads(self):
        errors = []
        created_ids = []
        lock = threading.Lock()

        def worker(i):
            try:
                p = self.run_panel("new", f"并发任务 {i}")
                tid = json.loads(p.stdout)["id"]
                with lock:
                    created_ids.append(tid)
            except Exception as exc:
                with lock:
                    errors.append(exc)

        threads = [threading.Thread(target=worker, args=(i,)) for i in range(12)]
        for t in threads:
            t.start()
        for t in threads:
            t.join()

        self.assertEqual(errors, [])
        self.assertEqual(len(set(created_ids)), 12)
        ls = json.loads(self.run_panel("ls", "--json").stdout)
        self.assertEqual(ls["counts"]["total"], 12)

    def active(self):
        path = os.path.join(os.path.dirname(self.threads_file), "active-thread.json")
        if not os.path.exists(path):
            return None
        with open(path, encoding="utf-8") as f:
            return json.load(f)

    def test_use_sets_clears_and_shows_the_active_thread(self):
        self.run_panel("new", "排查发布单", "--source", "Slack DM",
                       "--meta", "cwd=/home/alice/my-app", "--meta", "kind=agy", "--meta", "run_state=working",
                       "--meta", "channel=slack", "--meta", "conversation_id=conv_123", "--meta", "pane_id=w3:p2")
        self.run_panel("working", "t001", "on")
        self.run_panel("new", "另一条")
        self.assertEqual(self.run_panel("use", json_out=False).stdout.strip(), "当前没有工作 Thread")
        before = self.load_store()
        out = self.run_panel("use", "t001", json_out=False).stdout.strip().splitlines()
        self.assertEqual(out, ["已切到工作 Thread t001 [进行中] 排查发布单",
                               "[cwd=~/my-app | kind=agy | pane=working | channel=slack | conversation_id=conv_123]"])
        cur = self.active()
        self.assertEqual((cur["thread_id"], cur["by"]), ("t001", "panel use"))
        self.assertEqual(self.load_store(), before)
        mode = stat.S_IMODE(os.stat(os.path.join(os.path.dirname(self.threads_file), "active-thread.json")).st_mode)
        self.assertEqual(mode, 0o600)
        out = self.run_panel("use", json_out=False).stdout.strip().splitlines()
        self.assertTrue(out[0].startswith("当前工作 Thread：t001 [进行中] 排查发布单（panel use 于 "), out)
        self.assertEqual(out[1], "[cwd=~/my-app | kind=agy | pane=working | channel=slack | conversation_id=conv_123]")
        for run_state, want in (("idle", "pane=idle"), ("open", "pane=working"), ("ended", None), ("bogus", None)):
            self.run_panel("update", "t001", "--meta", f"run_state={run_state}")
            tag = self.run_panel("use", "t001", json_out=False).stdout.strip().splitlines()[1]
            self.assertEqual([f for f in tag.strip("[]").split(" | ") if f.startswith("pane=")], [want] if want else [], run_state)
        self.run_panel("update", "t002", "--meta", "machine=buildbox", "--meta", "cwd=/Users/alice/dev/x")
        out = self.run_panel("use", "t002", json_out=False).stdout.strip().splitlines()
        self.assertEqual(out, ["已切到工作 Thread t002 另一条", "[cwd=buildbox:~/dev/x]"])
        self.mark_done("t002")
        self.assertEqual(self.run_panel("use", "t002", json_out=False).stdout.strip().splitlines(),
                         ["已切到工作 Thread t002 另一条", "[cwd=buildbox:~/dev/x]"])
        self.assertEqual(self.active()["thread_id"], "t002")
        out = self.run_panel("use", "--none", json_out=False).stdout.strip()
        self.assertEqual(out, "已清空当前工作 Thread：本轮回复只留终端，不上看板")
        self.assertIsNone(self.active()["thread_id"])
        self.assertTrue(self.run_panel("use", json_out=False).stdout.startswith("当前没有工作 Thread（panel use 于 "))
        proc = self.run_panel("use", "t404", check=False, json_out=False)
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("未找到 Thread t404", proc.stderr)
        proc = self.run_panel("use", "t001", "--none", check=False, json_out=False)
        self.assertNotEqual(proc.returncode, 0)
        self.assertIsNone(self.active()["thread_id"])
        self.run_panel("use", "t002", json_out=False)
        self.run_panel("rm", "t002", json_out=False)
        self.assertIn("t002 已不在看板上", self.run_panel("use", json_out=False).stdout)

    def test_use_text_and_tag_strip_separators(self):
        self.run_panel("new", "带竖线的 meta", "--meta", "cwd=/tmp/a|b]c", "--meta", "kind=agy\nx\ty")
        out = self.run_panel("use", "t001", json_out=False).stdout.strip().splitlines()
        self.assertEqual(out[1], "[cwd=/tmp/abc | kind=agy x y]")

    def test_note_hand_back_clears_working_unless_the_pane_runs(self):
        self.run_panel("new", "交还")
        self.run_panel("working", "t001", "on")
        self.run_panel("update", "t001", "--meta", "run_state=working")
        out = self.run_panel("note", "t001", "进度", "--hand-back", json_out=False).stdout.strip()
        self.assertEqual(out, "t001 [进行中] 已追加 m-001")
        self.run_panel("update", "t001", "--meta", "run_state=open")
        out = self.run_panel("note", "t001", "仍开着", "--hand-back", json_out=False).stdout.strip()
        self.assertEqual(out, "t001 [进行中] 已追加 m-002")
        for n, run_state in enumerate(("idle", "ended", ""), start=3):
            self.run_panel("working", "t001", "on")
            self.run_panel("update", "t001", "--meta", f"run_state={run_state}")
            out = self.run_panel("note", "t001", f"第 {n} 条", "--hand-back", json_out=False).stdout.strip()
            self.assertEqual(out, f"t001 已追加 m-00{n}", run_state)
        self.run_panel("working", "t001", "on")
        self.run_panel("note", "t001", "补一句")
        self.assertIs(self.thread("t001")["working"], True)
        self.mark_done("t001")
        self.run_panel("note", "t001", "收尾", "--hand-back")
        th = self.thread("t001")
        self.assertEqual((th["working"], th["done"], len(self.messages("t001"))), (False, True, 7))
        self.run_panel("note", "t001", "纯补记")
        self.run_panel("pin", "t001")
        self.run_panel("update", "t001", "--summary", "已归档")
        self.run_panel("working", "t001", "off")
        self.run_panel("use", "t001", json_out=False)
        self.assertIs(self.thread("t001")["done"], True)
        store = self.load_store()
        store["threads"][0]["updated_at"] = "2026-01-01T00:00:00+00:00"
        with open(self.threads_file, "w", encoding="utf-8") as f:
            json.dump(store, f, ensure_ascii=False)
        self.run_panel("working", "t001", "on")
        after_on = self.thread("t001")
        self.assertEqual((after_on["working"], after_on["done"]), (True, False))
        self.assertGreater(after_on["updated_at"], "2026-01-01T00:00:00+00:00")
        self.mark_done("t001")
        self.run_panel("note", "t001", "对方新回复", "--role", "incoming", "--sender", "Alice")
        self.assertIs(self.thread("t001")["done"], False)

    def test_delivery_marks_in_ls_and_show(self):
        self.run_panel("new", "已经做完")
        self.seed_messages("t001", [
            {"id": "m-001", "role": "user", "text": "第一条", "ts": "2026-11-28T00:30:00-08:00", "delivered": True},
            {"id": "m-002", "role": "user", "text": "第二条", "ts": "2026-11-28T00:31:00-08:00", "delivered": False,
             "delivery_error": "Super 一直在忙，等了 5 分钟没投出去"},
            {"id": "m-003", "role": "user", "text": "第三条", "ts": "2026-11-28T00:32:00-08:00", "delivered": False},
        ])
        th = self.thread("t001")
        self.assertEqual(th["pending_count"], 1)
        self.assertEqual(th["failed_count"], 1)
        self.assertEqual(len(th["pending_msgs"]), 1)
        ls_json = json.loads(self.run_panel("ls", "--json").stdout)
        self.assertNotIn("pending_msgs", ls_json["threads"][0])
        self.assertNotIn("done", ls_json["threads"][0])
        self.assertNotIn("messages", ls_json["threads"][0])
        self.assertEqual(ls_json["threads"][0]["pending_count"], 1)
        self.assertEqual(ls_json["threads"][0]["failed_count"], 1)

        line = self.run_panel("ls", json_out=False).stdout.strip()
        self.assertTrue(line.startswith("t001  (本地)  已经做完 [待投递:1] [未送达:1]"), line)
        show = self.run_panel("show", "t001", json_out=False).stdout
        self.assertIn("进行中: 否 | 来源: 本地", show)
        self.assertIn("(m-001) [已发给 Super]: 第一条", show)
        self.assertIn("(m-002) [未送达：Super 一直在忙，等了 5 分钟没投出去]: 第二条", show)
        self.assertIn("(m-003) [排队投递中]: 第三条", show)
        self.run_panel("note", "t001", "Super 回一句")
        msgs = self.messages("t001")
        self.assertEqual(msgs[1]["delivery_error"], "Super 一直在忙，等了 5 分钟没投出去")

    def test_thread_id_allocation_over_999_and_mixed_legacy_store(self):
        os.makedirs(os.path.dirname(self.threads_file), exist_ok=True)
        with open(self.threads_file, "w", encoding="utf-8") as f:
            json.dump({"version": 1, "next_id": 999, "threads": []}, f)
        t999 = json.loads(self.run_panel("new", "第 999 条").stdout)
        self.assertEqual(t999["id"], "t999")
        self.assertEqual(self.load_store()["next_id"], 1000)
        t1000 = json.loads(self.run_panel("new", "第 1000 条").stdout)
        self.assertEqual(t1000["id"], "t1000")
        self.assertEqual(self.load_store()["next_id"], 1001)
        self.assertEqual(json.loads(self.run_panel("show", "t1000", "--json").stdout)["id"], "t1000")
        self.assertEqual(json.loads(self.run_panel("show", "th-1000", "--json").stdout)["id"], "t1000")

        with open(self.threads_file, "w", encoding="utf-8") as f:
            json.dump(
                {
                    "version": 1,
                    "next_id": 1,
                    "threads": [
                        {"id": "th-003", "title": "旧编号", "working": False, "done": False, "messages": []},
                        {"id": "t005", "title": "新编号", "working": False, "done": False, "messages": []},
                    ],
                },
                f,
                ensure_ascii=False,
            )
        t6 = json.loads(self.run_panel("new", "混合后新建").stdout)
        self.assertEqual(t6["id"], "t006")
        self.assertEqual(self.load_store()["next_id"], 7)

        with open(self.threads_file, "w", encoding="utf-8") as f:
            json.dump(
                {
                    "version": 1,
                    "next_id": 1,
                    "threads": [
                        {"id": "th-009", "title": "更大旧编号", "working": False, "done": False, "messages": []},
                        {"id": "t005", "title": "新编号", "working": False, "done": False, "messages": []},
                    ],
                },
                f,
                ensure_ascii=False,
            )
        t10 = json.loads(self.run_panel("new", "紧随旧编号").stdout)
        self.assertEqual(t10["id"], "t010")
        self.assertEqual(self.load_store()["next_id"], 11)

    def test_backward_compat_legacy_and_canonical_id_inputs(self):
        created = json.loads(self.run_panel("new", "新编号线程").stdout)
        self.assertEqual(created["id"], "t001")

        self.assertIn("t001 · 新编号线程", self.run_panel("show", "th-001").stdout)
        self.assertEqual(json.loads(self.run_panel("show", "t1", "--json").stdout)["id"], "t001")
        self.assertEqual(json.loads(self.run_panel("show", "th-1", "--json").stdout)["id"], "t001")

        self.assertEqual(
            self.run_panel("update", "th-001", "--summary", "旧编号更新", json_out=False).stdout.strip(),
            "t001 已更新",
        )
        self.assertEqual(self.thread("t001")["summary"], "旧编号更新")

        self.assertEqual(
            self.run_panel("working", "th-001", "on", json_out=False).stdout.strip(),
            "t001 [进行中] 已标为进行中",
        )
        self.assertIs(self.thread("t001")["working"], True)

        self.assertEqual(
            self.run_panel("pin", "th-001", json_out=False).stdout.strip(),
            "t001 [进行中] 已置顶",
        )
        self.assertIs(self.thread("t001")["pinned"], True)

        self.assertEqual(
            self.run_panel("note", "th-001", "旧编号追加", json_out=False).stdout.strip(),
            "t001 [进行中] 已追加 m-001",
        )
        self.assertEqual(self.messages("t001")[0]["text"], "旧编号追加")

        use_out = self.run_panel("use", "th-001", json_out=False).stdout.strip()
        self.assertEqual(use_out, "已切到工作 Thread t001 [进行中] 新编号线程")
        self.assertEqual(self.active()["thread_id"], "t001")

        rm_res = json.loads(self.run_panel("rm", "th-001").stdout)
        self.assertEqual(rm_res, {"ok": True, "removed": "t001"})
        self.assertEqual(self.load_store()["threads"], [])

        with open(self.threads_file, "w", encoding="utf-8") as f:
            json.dump(
                {
                    "version": 2,
                    "next_id": 2,
                    "threads": [
                        {
                            "id": "th-001",
                            "title": "旧库遗留线程",
                            "working": False,
                            "done": False,
                            "source": "本地",
                            "summary": "",
                            "draft": "",
                            "reports": [],
                            "meta": {},
                            "created_at": "2026-11-20T10:00:00+08:00",
                            "updated_at": "2026-11-20T10:00:00+08:00",
                        }
                    ],
                },
                f,
                ensure_ascii=False,
            )

        self.assertIn("th-001 · 旧库遗留线程", self.run_panel("show", "t001").stdout)
        self.assertEqual(json.loads(self.run_panel("show", "t1", "--json").stdout)["id"], "th-001")

        self.assertEqual(
            self.run_panel("update", "t001", "--summary", "新编号更新", json_out=False).stdout.strip(),
            "th-001 已更新",
        )
        self.assertEqual(self.thread("th-001")["summary"], "新编号更新")

        self.assertEqual(
            self.run_panel("working", "t001", "on", json_out=False).stdout.strip(),
            "th-001 [进行中] 已标为进行中",
        )
        self.assertIs(self.thread("th-001")["working"], True)

        self.assertEqual(
            self.run_panel("pin", "t001", json_out=False).stdout.strip(),
            "th-001 [进行中] 已置顶",
        )
        self.assertIs(self.thread("th-001")["pinned"], True)

        self.assertEqual(
            self.run_panel("note", "t001", "新编号追加", json_out=False).stdout.strip(),
            "th-001 [进行中] 已追加 m-001",
        )
        self.assertEqual(self.messages("th-001")[0]["text"], "新编号追加")

        use_out = self.run_panel("use", "t001", json_out=False).stdout.strip()
        self.assertEqual(use_out, "已切到工作 Thread th-001 [进行中] 旧库遗留线程")
        self.assertEqual(self.active()["thread_id"], "th-001")

        rm_res = json.loads(self.run_panel("rm", "t001").stdout)
        self.assertEqual(rm_res, {"ok": True, "removed": "th-001"})
        self.assertEqual(self.load_store()["threads"], [])

    def test_v2_new_empty_messages_four_roles_show_all_output_ls_and_export(self):
        # 1) panel new creates empty messages.json and writes v2 lightweight index
        t = json.loads(self.run_panel("new", "四角色与导出验证", "--summary", "初始摘要").stdout)
        self.assertEqual(t["id"], "t001")
        self.assertNotIn("messages", t)
        self.assertEqual(t["msg_count"], 0)
        self.assertEqual(t["total_msg_count"], 0)
        self.assertEqual(t["preview"], {"text": "初始摘要", "role": "super"})
        mp = self.messages_path("t001")
        self.assertTrue(os.path.isfile(mp))
        with open(mp, encoding="utf-8") as f:
            doc = json.load(f)
        self.assertEqual(doc["version"], 1)
        self.assertEqual(doc["thread_id"], "t001")
        self.assertEqual(doc["messages"], [])

        # panel show --output fails non-zero when no worker output exists
        no_out = self.run_panel("show", "t001", "--output", check=False, json_out=False)
        self.assertNotEqual(no_out.returncode, 0)

        # panel update refreshes preview & has_draft
        u = json.loads(self.run_panel("update", "t001", "--summary", "更新后摘要", "--draft", "草稿内容").stdout)
        self.assertEqual(u["preview"], {"text": "更新后摘要", "role": "super"})
        self.assertIs(u["has_draft"], True)
        u2 = json.loads(self.run_panel("update", "t001", "--clear-draft").stdout)
        self.assertNotIn("has_draft", u2)

        # 2) Append visible + internal (super_to_thread / thread_to_super) messages
        self.run_panel("note", "t001", "外部问题", "--role", "incoming", "--sender", "Alice")
        self.mark_done("t001")
        aged_ts = self.age("t001", "2026-01-01T00:00:00+08:00")

        # super_to_thread does NOT flip done or bump updated_at or visible msg_count/unread_count
        self.run_panel("note", "t001", "请排查数据库连接池", "--role", "super_to_thread", json_out=False)
        th = self.thread("t001")
        self.assertIs(th["done"], True)
        self.assertEqual(th["updated_at"], aged_ts)
        self.assertEqual(th["msg_count"], 1)
        self.assertEqual(th["total_msg_count"], 2)
        self.assertEqual(th["unread_count"], 1)
        self.assertEqual(th["preview"]["text"], "外部问题")

        # thread_to_super via thread_store with rich meta + via panel note
        thread_store.append_message(
            self.threads_file,
            "t001",
            role="thread_to_super",
            text="首轮定位：连接池耗尽，详见日志。",
            msg_meta={"source": "agy", "status": "auto", "model": "gemini-2.5-pro", "duration_seconds": 4.2},
        )
        self.run_panel("note", "t001", "复验通过：\n1. 已调大上限\n2. 压测全绿", "--role", "thread_to_super", json_out=False)
        th = self.thread("t001")
        self.assertIs(th["done"], True)
        self.assertEqual(th["updated_at"], aged_ts)
        self.assertEqual(th["msg_count"], 1)
        self.assertEqual(th["total_msg_count"], 4)

        self.run_panel("note", "t001", "已定位并修复完成。")

        # 3) panel show default (visible only) vs --all vs --json
        show_vis = self.run_panel("show", "t001", json_out=False).stdout
        self.assertIn("外部问题", show_vis)
        self.assertIn("已定位并修复完成。", show_vis)
        self.assertNotIn("请排查数据库连接池", show_vis)
        self.assertNotIn("首轮定位：连接池耗尽", show_vis)

        show_vis_json = json.loads(self.run_panel("show", "t001", "--json").stdout)
        self.assertNotIn("done", show_vis_json)
        self.assertNotIn("pending_msgs", show_vis_json)
        self.assertEqual([m["role"] for m in show_vis_json["messages"]], ["incoming", "super"])

        show_all = self.run_panel("show", "t001", "--all", json_out=False).stdout
        self.assertIn("Super → Thread", show_all)
        self.assertIn("Thread → Super", show_all)
        self.assertIn("model=gemini-2.5-pro", show_all)
        self.assertIn("请排查数据库连接池", show_all)
        self.assertIn("首轮定位：连接池耗尽", show_all)

        show_all_json = json.loads(self.run_panel("show", "t001", "--all", "--json").stdout)
        self.assertEqual(
            [m["role"] for m in show_all_json["messages"]],
            ["incoming", "super_to_thread", "thread_to_super", "thread_to_super", "super"],
        )

        # 4) panel show --output [MSG_ID] [--json]
        out_latest = self.run_panel("show", "t001", "--output", json_out=False).stdout.strip()
        self.assertEqual(out_latest, "复验通过：\n1. 已调大上限\n2. 压测全绿")
        out_specific = self.run_panel("show", "t001", "--output", "m-003", json_out=False).stdout.strip()
        self.assertEqual(out_specific, "首轮定位：连接池耗尽，详见日志。")
        out_json = json.loads(self.run_panel("show", "t001", "--output", "m-003", "--json").stdout)
        self.assertEqual(out_json["id"], "m-003")
        self.assertEqual(out_json["role"], "thread_to_super")
        self.assertEqual(out_json["meta"]["model"], "gemini-2.5-pro")
        out_missing = self.run_panel("show", "t001", "--output", "m-999", check=False, json_out=False)
        self.assertNotEqual(out_missing.returncode, 0)

        # 5) panel export (md/json, all/visible, stdout/-o FILE)
        exp_md_all = self.run_panel("export", "t001", json_out=False).stdout
        self.assertIn("# t001 · 四角色与导出验证", exp_md_all)
        self.assertIn("Super → Thread", exp_md_all)
        self.assertIn("Thread → Super", exp_md_all)
        self.assertIn("首轮定位：连接池耗尽", exp_md_all)

        exp_md_vis = self.run_panel("export", "t001", "--scope", "visible", json_out=False).stdout
        self.assertIn("外部问题", exp_md_vis)
        self.assertIn("已定位并修复完成。", exp_md_vis)
        self.assertNotIn("请排查数据库连接池", exp_md_vis)

        exp_json_all = json.loads(self.run_panel("export", "t001", "--format", "json").stdout)
        self.assertEqual(exp_json_all["scope"], "all")
        self.assertEqual(exp_json_all["message_count"], 5)
        self.assertEqual(len(exp_json_all["messages"]), 5)

        out_file = os.path.join(self.tmpdir.name, "exports", "t001.json")
        self.run_panel("export", "t001", "--format", "json", "--scope", "visible", "-o", out_file, json_out=False)
        with open(out_file, encoding="utf-8") as f:
            file_exp = json.load(f)
        self.assertEqual(file_exp["scope"], "visible")
        self.assertEqual(file_exp["message_count"], 2)

        # 6) panel ls reads ONLY lightweight state/threads.json index (never reads messages.json)
        with open(mp, "w", encoding="utf-8") as f:
            f.write("{corrupt json that panel ls must never touch")
        ls_out = self.run_panel("ls", json_out=False).stdout
        self.assertIn("t001", ls_out)
        self.assertIn("已定位并修复完成。", ls_out)
        ls_json = json.loads(self.run_panel("ls", "--json").stdout)
        self.assertEqual(ls_json["threads"][0]["msg_count"], 2)
        self.assertEqual(ls_json["threads"][0]["total_msg_count"], 5)


class TestPanelDeliver(unittest.TestCase):
    def setUp(self):
        self.tmpdir = tempfile.TemporaryDirectory()
        self.threads_file = os.path.join(self.tmpdir.name, "state", "threads.json")
        self.fake_herdr = os.path.join(self.tmpdir.name, "fake-herdr")
        self.log_file = os.path.join(self.tmpdir.name, "herdr-calls.jsonl")
        self.state_file = os.path.join(self.tmpdir.name, "herdr-state.json")
        os.makedirs(os.path.dirname(self.threads_file), exist_ok=True)
        self.env = os.environ.copy()
        for key in (
            "SUPER_NO_DELIVER",
            "SUPER_TEST_MODE",
            "HERDR_NO_HOST_DISCOVERY",
            "SUPER_ALLOW_TMP_HOST_HERDR",
            "HERDR_SOCKET_PATH",
            "HERDR_SESSION",
        ):
            self.env.pop(key, None)
        self.env["SUPER_HOME"] = self.tmpdir.name
        self.env["SUPER_THREADS_FILE"] = self.threads_file
        self.env["PANEL_DELIVER_HERDR"] = self.fake_herdr
        self.env["PANEL_DELIVER_POLL"] = "0.05"
        self.env["PANEL_DELIVER_SETTLE"] = "0.05"
        self.env["PANEL_DELIVER_MAX_WAIT"] = "3.0"
        self.env["FAKE_HERDR_LOG"] = self.log_file
        self.env["FAKE_HERDR_STATE"] = self.state_file
        self._write_fake_herdr()

    def tearDown(self):
        self.tmpdir.cleanup()

    def _write_fake_herdr(self):
        script = r"""#!/usr/bin/env python3
import json, os, sys

log_path = os.environ["FAKE_HERDR_LOG"]
state_path = os.environ["FAKE_HERDR_STATE"]
args = sys.argv[1:]
with open(log_path, "a", encoding="utf-8") as f:
    f.write(json.dumps(args, ensure_ascii=False) + "\n")

with open(state_path, "r", encoding="utf-8") as f:
    st = json.load(f)

if args[:2] == ["agent", "get"]:
    statuses = st.get("statuses", ["idle"])
    idx = st.get("get_idx", 0)
    flip = st.get("flip_on_get")
    if flip and idx == 0:
        with open(flip["path"], encoding="utf-8") as f:
            board = json.load(f)
        board["threads"][0].update(flip.get("thread") or {})
        board["threads"][0].setdefault("meta", {}).update(flip.get("meta") or {})
        with open(flip["path"], "w", encoding="utf-8") as f:
            json.dump(board, f, ensure_ascii=False)
    cur = statuses[min(idx, len(statuses) - 1)]
    st["get_idx"] = idx + 1
    with open(state_path, "w", encoding="utf-8") as f:
        json.dump(st, f)
    print(json.dumps({"result": {"agent": {"name": args[2], "agent_status": cur}}}))
    sys.exit(0)

if args[:2] == ["agent", "prompt"]:
    if st.get("prompt_fails"):
        sys.stderr.write(json.dumps({"error": {"code": "pane_gone", "message": "pane closed"}}))
        sys.exit(1)
    print(json.dumps({"result": {"ok": True}}))
    sys.exit(0)

sys.stderr.write(f"unexpected args: {args}\n")
sys.exit(1)
"""
        with open(self.fake_herdr, "w", encoding="utf-8") as f:
            f.write(script)
        os.chmod(self.fake_herdr, 0o755)

    def _write_v2_threads(self, threads_with_msgs, next_id=2):
        index_threads = []
        for raw_th in threads_with_msgs:
            th = {k: v for k, v in raw_th.items() if k != "messages"}
            msgs = list(raw_th.get("messages") or [])
            tid = th["id"]
            mp = thread_store.messages_file_path(tid, data_path=self.threads_file)
            doc = thread_store.default_messages_doc(tid)
            doc["messages"] = msgs
            thread_store.write_messages_atomic_unlocked(mp, doc)
            thread_store.refresh_thread_index_stats(th, msgs)
            index_threads.append(th)
        thread_store.write_store_atomic_unlocked(
            self.threads_file,
            {"version": 2, "next_id": next_id, "threads": index_threads},
        )

    def _seed_thread(self, text="确认发出", delivered=False, tid="th-001"):
        self._seeded_tid = tid
        self._write_v2_threads(
            [
                {
                    "id": tid,
                    "title": "外部回复确认",
                    "working": True,
                    "done": False,
                    "source": "Slack DM",
                    "summary": "等你拍板",
                    "draft": "",
                    "reports": [],
                    "messages": [
                        {
                            "id": "m-001",
                            "role": "user",
                            "text": text,
                            "ts": "2026-11-27T02:00:00-08:00",
                            "delivered": delivered,
                        }
                    ],
                    "created_at": "2026-11-27T01:55:00-08:00",
                    "updated_at": "2026-11-27T02:00:00-08:00",
                }
            ],
            next_id=2,
        )

    def _msgs(self, tid=None):
        use_tid = tid or getattr(self, "_seeded_tid", "th-001")
        return thread_store.read_thread_messages(use_tid, data_path=self.threads_file, scope="all")

    def _read_calls(self):
        if not os.path.exists(self.log_file):
            return []
        with open(self.log_file, "r", encoding="utf-8") as f:
            return [json.loads(line) for line in f if line.strip()]

    def test_waits_until_idle_then_delivers_without_reading_the_screen(self):
        self._seed_thread("发吧，语气客气点")
        self._set_herdr(statuses=["working", "working", "idle"])

        proc = subprocess.run(
            [sys.executable, DELIVER_BIN, "th-001", "m-001"],
            env=self.env,
            capture_output=True,
            text=True,
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)

        with open(self.threads_file, "r", encoding="utf-8") as f:
            store = json.load(f)
        self.assertEqual(store["version"], 2)
        self.assertNotIn("messages", store["threads"][0])
        self.assertNotIn("pending_count", store["threads"][0])
        self.assertNotIn("pending_msgs", store["threads"][0])
        self.assertNotIn("failed_count", store["threads"][0])
        self.assertTrue(self._msg()["delivered"])

        calls = self._read_calls()
        self.assertEqual([c[:2] for c in calls if c[:2] != ["agent", "get"]], [["agent", "prompt"]])
        self.assertEqual(len([c for c in calls if c[:2] == ["agent", "get"]]), 4)

        prompt_calls = [c for c in calls if c[:2] == ["agent", "prompt"]]
        self.assertEqual(len(prompt_calls), 1)
        self.assertEqual(prompt_calls[0][2], "super")
        self.assertEqual(prompt_calls[0][3], "【看板回复】th-001\n发吧，语气客气点")
        self.assertEqual(self._active()["thread_id"], "th-001")
        self.assertEqual(self._active()["by"], "panel-deliver")
        self.assertNotIn("delivery_error", self._msg())

        proc2 = subprocess.run(
            [sys.executable, DELIVER_BIN, "th-001", "m-001"],
            env=self.env,
            capture_output=True,
            text=True,
        )
        self.assertEqual(proc2.returncode, 0)
        prompt_calls_after = [c for c in self._read_calls() if c[:2] == ["agent", "prompt"]]
        self.assertEqual(len(prompt_calls_after), 1)

    def test_timeout_while_super_stays_busy_leaves_undelivered(self):
        self._seed_thread("别撞车")
        self._set_herdr(statuses=["working"])
        env = self.env.copy()
        env["PANEL_DELIVER_MAX_WAIT"] = "0.2"
        proc = subprocess.run(
            [sys.executable, DELIVER_BIN, "th-001", "m-001"],
            env=env,
            capture_output=True,
            text=True,
        )
        self.assertEqual(proc.returncode, 1)
        self.assertIn("timeout_working", proc.stderr)
        with open(self.threads_file, "r", encoding="utf-8") as f:
            store = json.load(f)
        self.assertEqual(store["threads"][0]["failed_count"], 1)
        self.assertNotIn("pending_count", store["threads"][0])
        self.assertEqual(store["threads"][0]["updated_at"], "2026-11-27T02:00:00-08:00")
        msg = self._msg()
        self.assertFalse(msg["delivered"])
        self.assertEqual(msg["delivery_error"], "Super 一直在忙，等了 1 秒没投出去")
        prompt_calls = [c for c in self._read_calls() if c[:2] == ["agent", "prompt"]]
        self.assertEqual(prompt_calls, [])
        self.assertIsNone(self._active())

    def _run_deliver(self, env=None, **kw):
        return subprocess.run([sys.executable, DELIVER_BIN, "th-001", "m-001"], env=env or self.env,
                              capture_output=True, text=True, **kw)

    def _msg(self, tid=None):
        return self._msgs(tid)[0]

    def _active(self):
        path = os.path.join(os.path.dirname(self.threads_file), "active-thread.json")
        if not os.path.exists(path):
            return None
        with open(path, encoding="utf-8") as f:
            return json.load(f)

    def _set_herdr(self, **state):
        with open(self.state_file, "w", encoding="utf-8") as f:
            json.dump(state, f)

    def test_header_carries_meta_read_at_send_time(self):
        self._seed_thread("先别发")
        with open(self.threads_file, encoding="utf-8") as f:
            store = json.load(f)
        store["threads"][0]["meta"] = {
            "cwd": "/home/alice/super",
            "kind": "agy",
            "channel": "slack",
            "conversation_id": "conv_9",
            "thread_key": "tk_1",
            "run_state": "ended",
            "pane_id": "w1:p1",
        }
        with open(self.threads_file, "w", encoding="utf-8") as f:
            json.dump(store, f, ensure_ascii=False)
        self._set_herdr(statuses=["running", "running", "idle"],
                        flip_on_get={"path": self.threads_file, "thread": {"done": True}, "meta": {"run_state": "idle"}})
        proc = self._run_deliver()
        self.assertEqual(proc.returncode, 0, proc.stderr)
        prompts = [c for c in self._read_calls() if c[:2] == ["agent", "prompt"]]
        self.assertEqual(
            prompts[0][3],
            "【看板回复】th-001 [cwd=~/super | kind=agy | pane=idle | channel=slack | conversation_id=conv_9 | thread_key=tk_1]\n先别发",
        )

    def test_blocked_super_fails_fast_with_reason(self):
        self._seed_thread("在审批框上")
        self._set_herdr(statuses=["blocked"])
        proc = self._run_deliver()
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(self._msg()["delivery_error"], "Super 停在审批或提问框上")
        self.assertEqual([c for c in self._read_calls() if c[:2] == ["agent", "prompt"]], [])

    def test_queue_wait_counts_against_the_same_deadline(self):
        import fcntl

        self._seed_thread("排在后面")
        self._set_herdr(statuses=["idle"])
        lock_path = os.path.join(os.path.dirname(self.threads_file), "panel-deliver.lock")
        fd = os.open(lock_path, os.O_CREAT | os.O_RDWR, 0o600)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX)
            env = self.env.copy()
            env["PANEL_DELIVER_MAX_WAIT"] = "0.3"
            t0 = time.monotonic()
            proc = self._run_deliver(env, timeout=15)
            took = time.monotonic() - t0
        finally:
            os.close(fd)
        self.assertEqual(proc.returncode, 1, proc.stderr)
        self.assertLess(took, 5)
        self.assertEqual(self._msg()["delivery_error"], "前面还有消息没投完，等了 1 秒没投出去")
        self.assertEqual(self._read_calls(), [])

    def test_sigterm_before_sending_records_interrupted(self):
        import signal as _signal

        self._seed_thread("被网关叫停")
        self._set_herdr(statuses=["running"])
        env = self.env.copy()
        env["PANEL_DELIVER_MAX_WAIT"] = "30"
        p = subprocess.Popen([sys.executable, DELIVER_BIN, "th-001", "m-001"], env=env,
                             stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, start_new_session=True)
        try:
            for _ in range(200):
                if any(c[:2] == ["agent", "get"] for c in self._read_calls()):
                    break
                time.sleep(0.02)
            p.send_signal(_signal.SIGTERM)
            out, err = p.communicate(timeout=10)
        finally:
            if p.poll() is None:
                os.killpg(p.pid, _signal.SIGKILL)
                p.wait()
        self.assertEqual(p.returncode, 1, err)
        self.assertEqual(self._msg()["delivery_error"], "投递被中止")
        self.assertFalse(self._msg()["delivered"])
        self.assertNotIn("Traceback", err)

    def test_retry_success_clears_error(self):
        self._seed_thread("重试这条")
        mp = thread_store.messages_file_path("th-001", data_path=self.threads_file)
        doc = thread_store.read_messages_unlocked(mp, tid="th-001")
        doc["messages"][0].update(delivery_error="Super 一直在忙，等了 5 分钟没投出去",
                                  retried_at="2026-11-28T01:00:00-08:00")
        thread_store.write_messages_atomic_unlocked(mp, doc)
        self._set_herdr(statuses=["idle"])
        proc = self._run_deliver()
        self.assertEqual(proc.returncode, 0, proc.stderr)
        msg = self._msg()
        self.assertTrue(msg["delivered"])
        self.assertNotIn("delivery_error", msg)
        self.assertNotIn("retried_at", msg)
        with open(self.threads_file, encoding="utf-8") as f:
            th = json.load(f)["threads"][0]
        self.assertNotIn("failed_count", th)
        self.assertNotIn("pending_count", th)

    def test_board_images_reach_super_as_absolute_paths_and_a_retry_keeps_them(self):
        up = "/home/alice/super/threads/uploads"
        text = f"导出报错，见截图\n\n![图片]({up}/20261128-080001-00000000000000a1.png)\n![图片]({up}/20261128-080002-00000000000000a2.webp)"
        self._seed_thread(text)
        self._set_herdr(statuses=["blocked"])
        proc = self._run_deliver()
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(self._msg()["delivery_error"], "Super 停在审批或提问框上")
        self.assertEqual(self._msg()["text"], text)
        mp = thread_store.messages_file_path("th-001", data_path=self.threads_file)
        doc = thread_store.read_messages_unlocked(mp, tid="th-001")
        m = doc["messages"][0]
        del m["delivery_error"]
        m["retried_at"] = "2026-11-28T08:10:00-08:00"
        thread_store.write_messages_atomic_unlocked(mp, doc)
        self._set_herdr(statuses=["idle"])
        proc = self._run_deliver()
        self.assertEqual(proc.returncode, 0, proc.stderr)
        prompts = [c for c in self._read_calls() if c[:2] == ["agent", "prompt"]]
        self.assertEqual(len(prompts), 1)
        self.assertEqual(prompts[0][3], "【看板回复】th-001\n" + text)
        self.assertIn(f"![图片]({up}/20261128-080001-00000000000000a1.png)", prompts[0][3])
        self.assertIn(f"![图片]({up}/20261128-080002-00000000000000a2.webp)", prompts[0][3])
        self.assertTrue(self._msg()["delivered"])
        self.assertEqual(self._msg()["text"], text)

    def test_prompt_error_after_sending_started_says_check_super_first(self):
        self._seed_thread("herdr 出错")
        self._set_herdr(statuses=["idle"], prompt_fails=True)
        proc = self._run_deliver()
        self.assertEqual(proc.returncode, 1)
        self.assertIn("可能已送达，请先看 Super 终端再重试", self._msg()["delivery_error"])
        self.assertFalse(self._msg()["delivered"])

    def test_deliver_legacy_id_against_migrated_t001_thread(self):
        self._seed_thread("按旧编号投递到新线程", tid="t001")
        self._set_herdr(statuses=["idle"])

        proc = subprocess.run(
            [sys.executable, DELIVER_BIN, "th-001", "m-001"],
            env=self.env,
            capture_output=True,
            text=True,
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertTrue(self._msg()["delivered"])
        prompts = [c for c in self._read_calls() if c[:2] == ["agent", "prompt"]]
        self.assertEqual(len(prompts), 1)
        self.assertEqual(prompts[0][2], "super")
        self.assertEqual(prompts[0][3], "【看板回复】t001\n按旧编号投递到新线程")
        self.assertEqual(self._active()["thread_id"], "t001")
        self.assertEqual(self._active()["by"], "panel-deliver")

        proc2 = subprocess.run(
            [sys.executable, DELIVER_BIN, "th-001", "m-001"],
            env=self.env,
            capture_output=True,
            text=True,
        )
        self.assertEqual(proc2.returncode, 0, proc2.stderr)
        self.assertEqual(len([c for c in self._read_calls() if c[:2] == ["agent", "prompt"]]), 1)

    def test_build_herdr_env_resolves_socket_from_herdr_session(self):
        import socket

        with tempfile.TemporaryDirectory() as home:
            sess_dir = os.path.join(home, ".config", "herdr", "sessions", "my-herdr-session")
            os.makedirs(sess_dir, exist_ok=True)
            sock_path = os.path.join(sess_dir, "herdr.sock")
            srv = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
            try:
                srv.bind(sock_path)
                env = panel_deliver.build_herdr_env({"HOME": home, "HERDR_SESSION": "my-herdr-session"})
                self.assertEqual(env.get("HERDR_SOCKET_PATH"), sock_path)
                self.assertEqual(env.get("HERDR_SESSION"), "my-herdr-session")
            finally:
                srv.close()

    def test_same_thread_pending_messages_batch_into_single_prompt(self):
        sync_mod = load_module(
            "super_trajectory_sync_for_panel_test",
            os.path.join(REPO_ROOT, "scripts", "super-trajectory-sync.py"),
        )
        self._write_v2_threads(
            [
                {
                    "id": "t096",
                    "title": "网关未自动触发",
                    "working": True,
                    "done": False,
                    "source": "看板",
                    "summary": "",
                    "draft": "",
                    "reports": [],
                    "meta": {"cwd": "/home/alice/super", "kind": "agy"},
                    "messages": [
                        {"id": "m-001", "role": "user", "text": "已投递旧消息", "ts": "2026-12-03T19:33:55-08:00", "delivered": True},
                        {"id": "m-002", "role": "super", "text": "已查明原因", "ts": "2026-12-03T19:37:26-08:00"},
                        {"id": "m-003", "role": "user", "text": "历史失败未重试", "ts": "2026-12-03T19:37:30-08:00",
                         "delivered": False, "delivery_error": "Super 一直在忙"},
                        {"id": "m-004", "role": "user", "text": "1", "ts": "2026-12-03T19:37:49-08:00", "delivered": False},
                        {"id": "m-005", "role": "user",
                         "text": "请重新触发一下\n\n![图片](/home/alice/super/threads/uploads/a.png)",
                         "ts": "2026-12-03T19:38:06-08:00", "delivered": False},
                    ],
                    "created_at": "2026-12-03T19:33:55-08:00",
                    "updated_at": "2026-12-03T19:38:06-08:00",
                }
            ],
            next_id=2,
        )
        self._set_herdr(statuses=["working", "idle"])

        p1 = subprocess.Popen([sys.executable, DELIVER_BIN, "t096", "m-004"],
                              env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        time.sleep(0.04)
        p2 = subprocess.Popen([sys.executable, DELIVER_BIN, "t096", "m-005"],
                              env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        out1, err1 = p1.communicate(timeout=15)
        out2, err2 = p2.communicate(timeout=15)
        self.assertEqual(p1.returncode, 0, err1)
        self.assertEqual(p2.returncode, 0, err2)

        prompts = [c for c in self._read_calls() if c[:2] == ["agent", "prompt"]]
        self.assertEqual(len(prompts), 1)
        body = prompts[0][3]
        self.assertTrue(body.startswith("【看板回复】t096 [cwd=~/super | kind=agy]\n"))
        self.assertEqual(sync_mod.trigger_thread(body), "t096")
        self.assertIn("连续 2 条待投递回复已合并", body)
        self.assertIn("[1] (19:37:49)\n1", body)
        self.assertIn("[2] (19:38:06)\n请重新触发一下\n\n![图片](/home/alice/super/threads/uploads/a.png)", body)
        self.assertNotIn("已投递旧消息", body)
        self.assertNotIn("历史失败未重试", body)

        by_id = {m["id"]: m for m in self._msgs("t096")}
        self.assertTrue(by_id["m-004"]["delivered"])
        self.assertTrue(by_id["m-005"]["delivered"])
        self.assertNotIn("delivery_error", by_id["m-004"])
        self.assertNotIn("delivery_error", by_id["m-005"])
        self.assertFalse(by_id["m-003"]["delivered"])
        self.assertEqual(by_id["m-003"]["delivery_error"], "Super 一直在忙")
        with open(self.threads_file, encoding="utf-8") as f:
            th_idx = json.load(f)["threads"][0]
        self.assertNotIn("pending_count", th_idx)
        self.assertNotIn("pending_msgs", th_idx)
        self.assertEqual(th_idx["failed_count"], 1)

    def test_batch_does_not_mix_across_different_threads(self):
        self._write_v2_threads(
            [
                {
                    "id": "t096", "title": "线程A", "working": True, "done": False, "source": "看板",
                    "summary": "", "draft": "", "reports": [],
                    "messages": [
                        {"id": "m-001", "role": "user", "text": "A第一条", "ts": "2026-12-03T19:37:00-08:00", "delivered": False},
                        {"id": "m-002", "role": "user", "text": "A第二条", "ts": "2026-12-03T19:37:10-08:00", "delivered": False},
                    ],
                    "created_at": "2026-12-03T19:37:00-08:00", "updated_at": "2026-12-03T19:37:10-08:00",
                },
                {
                    "id": "t097", "title": "线程B", "working": True, "done": False, "source": "看板",
                    "summary": "", "draft": "", "reports": [],
                    "messages": [
                        {"id": "m-001", "role": "user", "text": "B唯一一条", "ts": "2026-12-03T19:37:05-08:00", "delivered": False},
                    ],
                    "created_at": "2026-12-03T19:37:05-08:00", "updated_at": "2026-12-03T19:37:05-08:00",
                },
            ],
            next_id=3,
        )
        self._set_herdr(statuses=["idle"])

        p1 = subprocess.run([sys.executable, DELIVER_BIN, "t096", "m-001"],
                            env=self.env, capture_output=True, text=True)
        p2 = subprocess.run([sys.executable, DELIVER_BIN, "t097", "m-001"],
                            env=self.env, capture_output=True, text=True)
        self.assertEqual(p1.returncode, 0, p1.stderr)
        self.assertEqual(p2.returncode, 0, p2.stderr)

        prompts = [c[3] for c in self._read_calls() if c[:2] == ["agent", "prompt"]]
        self.assertEqual(len(prompts), 2)
        self.assertTrue(prompts[0].startswith("【看板回复】t096\n"))
        self.assertIn("A第一条", prompts[0])
        self.assertIn("A第二条", prompts[0])
        self.assertNotIn("B唯一一条", prompts[0])
        self.assertEqual(prompts[1], "【看板回复】t097\nB唯一一条")

    def test_batch_prompt_failure_marks_all_attempted_failed_not_delivered(self):
        self._write_v2_threads(
            [
                {
                    "id": "t096", "title": "失败不误标", "working": True, "done": False, "source": "看板",
                    "summary": "", "draft": "", "reports": [],
                    "messages": [
                        {"id": "m-001", "role": "user", "text": "第一条", "ts": "2026-12-03T19:37:00-08:00", "delivered": False},
                        {"id": "m-002", "role": "user", "text": "第二条", "ts": "2026-12-03T19:37:05-08:00", "delivered": False},
                    ],
                    "created_at": "2026-12-03T19:37:00-08:00", "updated_at": "2026-12-03T19:37:05-08:00",
                }
            ],
            next_id=2,
        )
        self._set_herdr(statuses=["idle"], prompt_fails=True)

        p1 = subprocess.Popen([sys.executable, DELIVER_BIN, "t096", "m-001"],
                              env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        time.sleep(0.02)
        p2 = subprocess.Popen([sys.executable, DELIVER_BIN, "t096", "m-002"],
                              env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        _, err1 = p1.communicate(timeout=15)
        _, err2 = p2.communicate(timeout=15)
        self.assertEqual(p1.returncode, 1, err1)
        self.assertEqual(p2.returncode, 1, err2)

        prompts = [c for c in self._read_calls() if c[:2] == ["agent", "prompt"]]
        self.assertEqual(len(prompts), 1)
        for m in self._msgs("t096"):
            self.assertFalse(m["delivered"])
            self.assertIn("可能已送达，请先看 Super 终端再重试", m["delivery_error"])
        with open(self.threads_file, encoding="utf-8") as f:
            th_idx = json.load(f)["threads"][0]
        self.assertEqual(th_idx["failed_count"], 2)
        self.assertNotIn("pending_count", th_idx)

    def test_message_added_after_batch_snapshot_stays_undelivered(self):
        self._write_v2_threads(
            [
                {
                    "id": "t096", "title": "快照边界", "working": True, "done": False, "source": "看板",
                    "summary": "", "draft": "", "reports": [],
                    "messages": [
                        {"id": "m-001", "role": "user", "text": "1", "ts": "2026-12-03T19:37:00-08:00", "delivered": False},
                        {"id": "m-002", "role": "user", "text": "2", "ts": "2026-12-03T19:37:05-08:00", "delivered": False},
                    ],
                    "created_at": "2026-12-03T19:37:00-08:00", "updated_at": "2026-12-03T19:37:05-08:00",
                }
            ],
            next_id=2,
        )

        attempted = []
        payload = panel_deliver.current_batch_payload(self.threads_file, "t096", "m-001", attempted)
        self.assertEqual(attempted, ["m-001", "m-002"])
        self.assertIn("连续 2 条待投递回复已合并", payload)

        mp = thread_store.messages_file_path("t096", data_path=self.threads_file)
        doc = thread_store.read_messages_unlocked(mp, tid="t096")
        doc["messages"].append(
            {"id": "m-003", "role": "user", "text": "3", "ts": "2026-12-03T19:37:06-08:00", "delivered": False}
        )
        thread_store.write_messages_atomic_unlocked(mp, doc)

        self.assertTrue(panel_deliver.mark_batch_delivered(self.threads_file, "t096", attempted))
        by_id = {m["id"]: m for m in self._msgs("t096")}
        self.assertTrue(by_id["m-001"]["delivered"])
        self.assertTrue(by_id["m-002"]["delivered"])
        self.assertFalse(by_id["m-003"]["delivered"])
        with open(self.threads_file, encoding="utf-8") as f:
            th_idx = json.load(f)["threads"][0]
        self.assertEqual(th_idx["pending_count"], 1)
        self.assertEqual([p["id"] for p in th_idx["pending_msgs"]], ["m-003"])

    def _write_canary_herdr(self, bin_dir, marker_path):
        os.makedirs(bin_dir, exist_ok=True)
        herdr_path = os.path.join(bin_dir, "herdr")
        with open(herdr_path, "w", encoding="utf-8") as fh:
            fh.write(
                "#!/usr/bin/env python3\n"
                "import json, sys\n"
                f"with open({marker_path!r}, 'a', encoding='utf-8') as f:\n"
                "    f.write(json.dumps(sys.argv[1:]) + '\\n')\n"
                "sys.exit(1)\n"
            )
        os.chmod(herdr_path, 0o755)
        return herdr_path

    def test_super_no_deliver_and_test_mode_skip_without_calling_herdr(self):
        self._seed_thread("跳过投递测试")
        self._set_herdr(statuses=["idle"])

        # 1) SUPER_NO_DELIVER=1 skips even when PANEL_DELIVER_HERDR is set.
        env_no = self.env.copy()
        env_no["SUPER_NO_DELIVER"] = "1"
        proc = self._run_deliver(env=env_no)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("panel-deliver: skipped (SUPER_NO_DELIVER/SUPER_TEST_MODE)", proc.stderr)
        self.assertEqual(self._read_calls(), [])
        self.assertFalse(self._msg()["delivered"])
        self.assertFalse(os.path.exists(os.path.join(os.path.dirname(self.threads_file), "panel-deliver.lock")))

        # 2) SUPER_TEST_MODE=1 without PANEL_DELIVER_HERDR skips and never invokes PATH herdr.
        canary_dir = os.path.join(self.tmpdir.name, "canary-bin")
        canary_marker = os.path.join(self.tmpdir.name, "canary-herdr.log")
        self._write_canary_herdr(canary_dir, canary_marker)
        env_test = self.env.copy()
        env_test.pop("PANEL_DELIVER_HERDR", None)
        env_test["SUPER_TEST_MODE"] = "true"
        env_test["PATH"] = canary_dir + os.pathsep + env_test.get("PATH", "")
        proc2 = self._run_deliver(env=env_test)
        self.assertEqual(proc2.returncode, 0, proc2.stderr)
        self.assertIn("panel-deliver: skipped (SUPER_NO_DELIVER/SUPER_TEST_MODE)", proc2.stderr)
        self.assertFalse(os.path.exists(canary_marker))

        # 3) SUPER_TEST_MODE=1 WITH explicit PANEL_DELIVER_HERDR still works for mock-herdr tests.
        env_mock = self.env.copy()
        env_mock["SUPER_TEST_MODE"] = "1"
        proc3 = self._run_deliver(env=env_mock)
        self.assertEqual(proc3.returncode, 0, proc3.stderr)
        self.assertTrue(self._msg()["delivered"])

    def test_isolated_temp_workspace_refuses_host_herdr_delivery(self):
        self._seed_thread("隔离临时工作区不碰宿主机 Super")
        canary_dir = os.path.join(self.tmpdir.name, "host-canary-bin")
        canary_marker = os.path.join(self.tmpdir.name, "host-canary.log")
        self._write_canary_herdr(canary_dir, canary_marker)

        env = self.env.copy()
        env.pop("PANEL_DELIVER_HERDR", None)
        env["HOME"] = "/home/alice"
        env["SUPER_HOME"] = self.tmpdir.name
        env["PATH"] = canary_dir + os.pathsep + env.get("PATH", "")

        proc = self._run_deliver(env=env)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("panel-deliver: skipped", proc.stderr)
        self.assertIn("isolated temp workspace", proc.stderr)
        self.assertFalse(os.path.exists(canary_marker))
        self.assertFalse(os.path.exists(os.path.join(os.path.dirname(self.threads_file), "panel-deliver.lock")))
        self.assertFalse(self._msg()["delivered"])

        # HERDR_NO_HOST_DISCOVERY=1 and HERDR_SOCKET_PATH=none also skip without invoking herdr.
        for extra in ({"HERDR_NO_HOST_DISCOVERY": "1"}, {"HERDR_SOCKET_PATH": "none"}):
            env_guard = env.copy()
            env_guard["HOME"] = os.path.join(self.tmpdir.name, "tmp-home")
            env_guard.update(extra)
            proc_guard = self._run_deliver(env=env_guard)
            self.assertEqual(proc_guard.returncode, 0, proc_guard.stderr)
            self.assertIn("panel-deliver: skipped", proc_guard.stderr)
            self.assertFalse(os.path.exists(canary_marker))

    def test_multi_super_panel_assign_and_nonblocking_parallel_deliver(self):
        cfg_path = os.path.join(self.tmpdir.name, "super.json")
        with open(cfg_path, "w", encoding="utf-8") as fh:
            json.dump(
                {
                    "super_agent_name": "super",
                    "default_super": "super2",
                    "super": {"kind": "claude", "model": "opus", "effort": ""},
                    "supers": {
                        "super2": {"kind": "codex", "model": "gpt-6.3-astra", "effort": "medium"}
                    },
                },
                fh,
            )
        self._write_v2_threads(
            [
                {
                    "id": "t001", "title": "隔离卡", "working": True, "done": False, "source": "看板",
                    "summary": "", "draft": "", "reports": [], "meta": {"super": "super"},
                    "messages": [{"id": "m-001", "role": "user", "text": "发给 Claude", "ts": "2026-12-03T19:37:00-08:00", "delivered": False}],
                    "created_at": "2026-12-03T19:37:00-08:00", "updated_at": "2026-12-03T19:37:00-08:00",
                },
                {
                    "id": "t002", "title": "默认卡", "working": True, "done": False, "source": "看板",
                    "summary": "", "draft": "", "reports": [], "meta": {},
                    "messages": [{"id": "m-001", "role": "user", "text": "发给 Codex", "ts": "2026-12-03T19:37:01-08:00", "delivered": False}],
                    "created_at": "2026-12-03T19:37:01-08:00", "updated_at": "2026-12-03T19:37:01-08:00",
                },
            ],
            next_id=3,
        )
        self._set_herdr(statuses=["idle"])

        # Holding primary super's prompt lock must NOT block delivery to super2.
        import fcntl
        os.makedirs(os.path.join(self.tmpdir.name, "jobs"), exist_ok=True)
        lock1 = open(os.path.join(self.tmpdir.name, "jobs", "super-prompt.lock"), "a+", encoding="utf-8")
        try:
            fcntl.flock(lock1.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
            p2 = subprocess.run([sys.executable, DELIVER_BIN, "t002", "m-001"], env=self.env, capture_output=True, text=True)
            self.assertEqual(p2.returncode, 0, p2.stderr)
        finally:
            fcntl.flock(lock1.fileno(), fcntl.LOCK_UN)
            lock1.close()

        p1 = subprocess.run([sys.executable, DELIVER_BIN, "t001", "m-001"], env=self.env, capture_output=True, text=True)
        self.assertEqual(p1.returncode, 0, p1.stderr)

        prompts = [c for c in self._read_calls() if c[:2] == ["agent", "prompt"]]
        self.assertEqual([c[2] for c in prompts], ["super2", "super"])
        self.assertIn("发给 Codex", prompts[0][3])
        self.assertIn("发给 Claude", prompts[1][3])

        # Each Super writes its own active-thread file without clobbering the other.
        with open(os.path.join(self.tmpdir.name, "state", "active-thread.json"), encoding="utf-8") as fh:
            self.assertEqual(json.load(fh)["thread_id"], "t001")
        with open(os.path.join(self.tmpdir.name, "state", "active-thread-super2.json"), encoding="utf-8") as fh:
            self.assertEqual(json.load(fh)["thread_id"], "t002")

        # panel assign switches ownership cleanly without bumping updated_at.
        env_panel = self.env.copy()
        res_ls = subprocess.run([sys.executable, PANEL_BIN, "ls"], env=env_panel, capture_output=True, text=True, check=True)
        self.assertIn("[super:super]", res_ls.stdout)
        self.assertIn("[super:super2]", res_ls.stdout)

        res_assign = subprocess.run([sys.executable, PANEL_BIN, "assign", "t002", "super", "--json"], env=env_panel, capture_output=True, text=True, check=True)
        out_a = json.loads(res_assign.stdout)
        self.assertEqual(out_a["meta"]["super"], "super")

        res_def = subprocess.run([sys.executable, PANEL_BIN, "assign", "t002", "--default", "--json"], env=env_panel, capture_output=True, text=True, check=True)
        out_d = json.loads(res_def.stdout)
        self.assertNotIn("super", out_d.get("meta") or {})
        with open(self.threads_file, encoding="utf-8") as fh:
            by_id = {th["id"]: th for th in json.load(fh)["threads"]}
        self.assertEqual(by_id["t002"]["updated_at"], "2026-12-03T19:37:01-08:00")


class TestChannelInboxAndIngest(unittest.TestCase):
    def setUp(self):
        self.tmpdir = tempfile.TemporaryDirectory()
        self.threads_file = os.path.join(self.tmpdir.name, "state", "threads.json")
        self.env = os.environ.copy()
        for key in (
            "SUPER_NO_DELIVER",
            "SUPER_TEST_MODE",
            "HERDR_NO_HOST_DISCOVERY",
            "SUPER_ALLOW_TMP_HOST_HERDR",
            "HERDR_SOCKET_PATH",
            "HERDR_SESSION",
        ):
            self.env.pop(key, None)
        self.env["SUPER_HOME"] = self.tmpdir.name
        self.env["SUPER_THREADS_FILE"] = self.threads_file
        self.env.pop("SUPER_INBOX_DIR", None)
        self.inbox = channel_inbox

    def tearDown(self):
        self.tmpdir.cleanup()

    def _run_panel(self, *args, check=True):
        return subprocess.run(
            [sys.executable, PANEL_BIN, *args],
            env=self.env,
            text=True,
            capture_output=True,
            check=check,
        )

    def _read_store(self):
        with open(self.threads_file, encoding="utf-8") as fh:
            return json.load(fh)

    def test_inbox_record_dedupe_read_and_pruning(self):
        r1 = self.inbox.record_inbox_event(
            {
                "created_at": "2026-11-29T01:00:00-08:00",
                "channel": "slack",
                "source": "Slack DM",
                "sender": "Alice",
                "conversation_id": "conv_dm_1",
                "thread_key": "",
                "quote": "",
                "text": "第一条消息",
                "message_id": "msg_1",
                "message_ids": ["msg_1"],
            },
            threads_file=self.threads_file,
            max_items=2,
        )
        self.assertEqual(r1["id"], "e1")
        r1_dup = self.inbox.record_inbox_event(
            {
                "channel": "slack",
                "source": "Slack DM",
                "sender": "Alice",
                "conversation_id": "conv_dm_1",
                "text": "第一条消息",
                "message_id": "msg_1",
                "message_ids": ["msg_1"],
            },
            threads_file=self.threads_file,
            max_items=2,
        )
        self.assertEqual(r1_dup["id"], "e1")

        r2 = self.inbox.record_inbox_event(
            {
                "channel": "slack",
                "source": "Slack · Oncall",
                "sender": "Bob",
                "conversation_id": "conv_grp_1",
                "thread_key": "tk_root_2",
                "quote": "Alice：旧消息",
                "text": "第二条消息",
                "message_id": "msg_2",
            },
            threads_file=self.threads_file,
            max_items=2,
        )
        self.assertEqual(r2["id"], "e2")

        r3 = self.inbox.record_inbox_event(
            {
                "channel": "slack",
                "source": "Slack DM",
                "sender": "Carol",
                "conversation_id": "conv_dm_3",
                "text": "第三条消息",
                "message_id": "msg_3",
            },
            threads_file=self.threads_file,
            max_items=2,
        )
        self.assertEqual(r3["id"], "e3")

        with self.assertRaises(self.inbox.InboxError):
            self.inbox.load_inbox_event("e1", threads_file=self.threads_file)
        self.assertEqual(self.inbox.load_inbox_event("2", threads_file=self.threads_file)["id"], "e2")
        self.assertEqual(self.inbox.load_inbox_event("ev=e2", threads_file=self.threads_file)["id"], "e2")
        self.assertEqual(self.inbox.load_inbox_event(None, threads_file=self.threads_file)["id"], "e3")

        inbox_dir = os.path.join(self.tmpdir.name, "state", "inbox")
        self.assertEqual(stat.S_IMODE(os.stat(inbox_dir).st_mode), 0o700)
        self.assertEqual(stat.S_IMODE(os.stat(os.path.join(inbox_dir, "e3.json")).st_mode), 0o600)

    def test_panel_new_ingest_and_use_ingest_idempotent(self):
        self.inbox.record_inbox_event(
            {
                "created_at": "2026-11-29T01:10:00-08:00",
                "channel": "slack",
                "source": "Slack · Design",
                "sender": "Alice",
                "conversation_id": "conv_grp_ui",
                "thread_key": "tk_root_ui",
                "quote": "Bob：上文截图",
                "text": "这个按钮点完没反应",
                "message_id": "msg_ui_1",
                "message_ids": ["msg_ui_1"],
            },
            threads_file=self.threads_file,
        )
        self.inbox.record_inbox_event(
            {
                "created_at": "2026-11-29T01:12:00-08:00",
                "channel": "slack",
                "source": "Slack DM",
                "sender": "Carol",
                "conversation_id": "conv_dm_c",
                "thread_key": "",
                "quote": "",
                "text": "麻烦看下导出超时",
                "message_id": "msg_c_1",
                "message_ids": ["msg_c_1"],
            },
            threads_file=self.threads_file,
        )

        res = self._run_panel("new", "UI 按钮无响应", "--ingest", "e1")
        lines = [line.strip() for line in res.stdout.splitlines() if line.strip()]
        self.assertIn("t001 已新建 UI 按钮无响应", lines[0])
        self.assertRegex(lines[1], r"^已切到工作 Thread t001\b")

        active_path = os.path.join(self.tmpdir.name, "state", "active-thread.json")
        with open(active_path, encoding="utf-8") as fh:
            self.assertEqual(json.load(fh)["thread_id"], "t001")

        store = self._read_store()
        th1 = store["threads"][0]
        self.assertEqual(th1["source"], "Slack · Design")
        self.assertEqual(th1["meta"]["conversation_id"], "conv_grp_ui")
        self.assertEqual(th1["meta"]["thread_key"], "tk_root_ui")
        self.assertNotIn("messages", th1)
        self.assertEqual(th1["msg_count"], 1)
        th1_msgs = thread_store.read_thread_messages("t001", data_path=self.threads_file)
        self.assertEqual(len(th1_msgs), 1)
        self.assertEqual(th1_msgs[0]["role"], "incoming")
        self.assertEqual(th1_msgs[0]["sender"], "Alice")
        self.assertEqual(th1_msgs[0]["quote"], "Bob：上文截图")
        self.assertEqual(th1_msgs[0]["text"], "这个按钮点完没反应")

        bad = self._run_panel("new", "冲突测试", "--ingest", "--incoming", "abc", check=False)
        self.assertNotEqual(bad.returncode, 0)

        self._run_panel("new", "导出超时排查", "--meta", "cwd=/tmp/proj")
        res_use = self._run_panel("use", "t002", "--ingest")
        use_lines = [line.strip() for line in res_use.stdout.splitlines() if line.strip()]
        self.assertRegex(use_lines[0], r"^已切到工作 Thread t002\b")
        self.assertTrue(any("已导入 e2 -> m-001" in ln for ln in use_lines), use_lines)

        store = self._read_store()
        th2 = store["threads"][1]
        self.assertEqual(th2["source"], "Slack DM")
        self.assertEqual(th2["meta"]["cwd"], "/tmp/proj")
        self.assertEqual(th2["meta"]["conversation_id"], "conv_dm_c")
        self.assertNotIn("messages", th2)
        self.assertEqual(th2["msg_count"], 1)
        th2_msgs = thread_store.read_thread_messages("t002", data_path=self.threads_file)
        self.assertEqual(len(th2_msgs), 1)
        self.assertEqual(th2_msgs[0]["text"], "麻烦看下导出超时")

        res_dup = self._run_panel("use", "t002", "--ingest", "e2")
        self.assertIn("已跳过重复导入 e2", res_dup.stdout)
        self.assertEqual(len(thread_store.read_thread_messages("t002", data_path=self.threads_file)), 1)

    def test_auto_append_to_matching_open_thread_and_done_reactivation(self):
        self.inbox.record_inbox_event(
            {
                "channel": "slack",
                "source": "Slack · Oncall",
                "sender": "Alice",
                "conversation_id": "conv_oncall",
                "thread_key": "tk_open_root",
                "text": "初始提问",
                "message_id": "msg_open_1",
            },
            threads_file=self.threads_file,
        )
        self._run_panel("new", "未完成线程", "--ingest", "e1")
        self._run_panel("new", "已完成线程", "--source", "Slack · Oncall",
                        "--meta", "channel=slack", "--meta", "conversation_id=conv_oncall", "--meta", "thread_key=tk_done_root")
        store = self._read_store()
        store["threads"][1]["done"] = True
        with open(self.threads_file, "w", encoding="utf-8") as fh:
            json.dump(store, fh, ensure_ascii=False, indent=2)

        r_follow = self.inbox.record_inbox_event(
            {
                "channel": "slack",
                "source": "Slack · Oncall",
                "sender": "Bob",
                "conversation_id": "conv_oncall",
                "thread_key": "tk_open_root",
                "text": "补充日志在这里",
                "message_id": "msg_open_2",
            },
            threads_file=self.threads_file,
        )
        hit = self.inbox.auto_append_to_matching_thread(r_follow, threads_file=self.threads_file)
        self.assertEqual(hit, ("t001", "m-002", True))
        hit_dup = self.inbox.auto_append_to_matching_thread(r_follow, threads_file=self.threads_file)
        self.assertEqual(hit_dup, ("t001", None, False))

        store = self._read_store()
        store["threads"][1]["updated_at"] = "2026-01-01T00:00:00+00:00"
        with open(self.threads_file, "w", encoding="utf-8") as fh:
            json.dump(store, fh, ensure_ascii=False, indent=2)
        r_done = self.inbox.record_inbox_event(
            {
                "channel": "slack",
                "source": "Slack · Oncall",
                "sender": "Bob",
                "conversation_id": "conv_oncall",
                "thread_key": "tk_done_root",
                "text": "已关单后的追问",
                "message_id": "msg_done_2",
            },
            threads_file=self.threads_file,
        )
        self.assertEqual(
            self.inbox.auto_append_to_matching_thread(r_done, threads_file=self.threads_file),
            ("t002", "m-001", True),
        )
        th2 = self._read_store()["threads"][1]
        self.assertIs(th2["done"], False)
        self.assertIs(th2["working"], False)
        self.assertGreater(th2["updated_at"], "2026-01-01T00:00:00+00:00")

        store = self._read_store()
        store["threads"][1]["done"] = True
        with open(self.threads_file, "w", encoding="utf-8") as fh:
            json.dump(store, fh, ensure_ascii=False, indent=2)
        self.assertEqual(
            self.inbox.auto_append_to_matching_thread(r_done, threads_file=self.threads_file),
            ("t002", None, False),
        )
        self.assertIs(self._read_store()["threads"][1]["done"], True)

        r_done_rx = self.inbox.record_inbox_event(
            {
                "channel": "slack",
                "source": "Slack · Oncall",
                "sender": "Bob",
                "conversation_id": "conv_oncall",
                "thread_key": "tk_done_root",
                "target_message_id": "tk_done_root",
                "event_kind": "reaction",
                "text": "[表情回应] OK",
                "message_id": "rx:tk_done_root:u_bob:OK",
            },
            threads_file=self.threads_file,
        )
        self.assertIsNone(self.inbox.auto_append_to_matching_thread(r_done_rx, threads_file=self.threads_file))
        self.assertIs(self._read_store()["threads"][1]["done"], True)

        r_ingest = self.inbox.record_inbox_event(
            {
                "channel": "slack",
                "source": "Slack · Oncall",
                "sender": "Carol",
                "conversation_id": "conv_oncall",
                "thread_key": "tk_done_root",
                "text": "手动导入的新追问",
                "message_id": "msg_done_3",
            },
            threads_file=self.threads_file,
        )
        self._run_panel("use", "t002", "--ingest", r_ingest["id"])
        self.assertIs(self._read_store()["threads"][1]["done"], False)

        r_no_root = self.inbox.record_inbox_event(
            {
                "channel": "slack",
                "source": "Slack · Oncall",
                "sender": "Bob",
                "conversation_id": "conv_oncall",
                "thread_key": "",
                "text": "无 thread_key 新消息",
                "message_id": "msg_noroot",
            },
            threads_file=self.threads_file,
        )
        self.assertIsNone(self.inbox.auto_append_to_matching_thread(r_no_root, threads_file=self.threads_file))

    def test_find_open_threads_and_reaction_auto_append(self):
        self._run_panel("new", "话题线程", "--source", "Slack · 研发群",
                        "--meta", "channel=slack", "--meta", "conversation_id=conv_grp", "--meta", "thread_key=tk_root_1")
        self._run_panel("new", "私聊线程", "--source", "Slack DM",
                        "--meta", "channel=slack", "--meta", "conversation_id=conv_dm")
        self._run_panel("new", "已完结线程", "--source", "Slack · 研发群",
                        "--meta", "channel=slack", "--meta", "conversation_id=conv_grp", "--meta", "thread_key=tk_done")
        store = self._read_store()
        store["threads"][2]["done"] = True
        with open(self.threads_file, "w", encoding="utf-8") as fh:
            json.dump(store, fh, ensure_ascii=False, indent=2)

        m_exact = self.inbox.find_open_threads_for_conversation("conv_grp", thread_key="tk_root_1", threads_file=self.threads_file)
        self.assertEqual(len(m_exact), 1)
        self.assertEqual(m_exact[0]["id"], "t001")
        self.assertTrue(m_exact[0]["exact"])

        m_by_msg = self.inbox.find_open_threads_for_conversation("conv_grp", message_id="tk_root_1", threads_file=self.threads_file)
        self.assertEqual(len(m_by_msg), 1)
        self.assertEqual(m_by_msg[0]["id"], "t001")
        self.assertTrue(m_by_msg[0]["exact"])

        m_dm = self.inbox.find_open_threads_for_conversation("conv_dm", threads_file=self.threads_file)
        self.assertEqual(len(m_dm), 1)
        self.assertEqual(m_dm[0]["id"], "t002")
        self.assertFalse(m_dm[0]["exact"])

        self.assertEqual(
            self.inbox.find_open_threads_for_conversation("conv_grp", thread_key="tk_done", threads_file=self.threads_file),
            [],
        )

        r_rx_root = self.inbox.record_inbox_event(
            {
                "channel": "slack",
                "source": "Slack · 研发群",
                "sender": "Bob",
                "conversation_id": "conv_grp",
                "thread_key": "",
                "target_message_id": "tk_root_1",
                "event_kind": "reaction",
                "text": "[表情回应] OK",
                "message_id": "rx:tk_root_1:u_bob:OK",
            },
            threads_file=self.threads_file,
        )
        self.assertEqual(
            self.inbox.auto_append_to_matching_thread(r_rx_root, threads_file=self.threads_file),
            ("t001", "m-001", True),
        )
        self.assertEqual(
            self.inbox.auto_append_to_matching_thread(r_rx_root, threads_file=self.threads_file),
            ("t001", None, False),
        )

        r_rx_dm = self.inbox.record_inbox_event(
            {
                "channel": "slack",
                "source": "Slack DM",
                "sender": "Alice",
                "conversation_id": "conv_dm",
                "thread_key": "",
                "target_message_id": "msg_dm_1",
                "event_kind": "reaction",
                "text": "[表情回应] Get",
                "message_id": "rx:msg_dm_1:u_alice:Get",
            },
            threads_file=self.threads_file,
        )
        self.assertEqual(
            self.inbox.auto_append_to_matching_thread(r_rx_dm, threads_file=self.threads_file),
            ("t002", "m-001", True),
        )


if __name__ == "__main__":
    unittest.main()

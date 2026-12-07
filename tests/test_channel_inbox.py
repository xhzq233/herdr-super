#!/usr/bin/env python3
"""Unit tests for lib/channel_inbox.py and `bin/panel inbox` / `--ingest` CLI flows."""

from __future__ import annotations

import json
import os
import stat
import subprocess
import sys
import tempfile
import unittest

REPO_ROOT = os.path.dirname(os.path.dirname(os.path.realpath(__file__)))
PANEL_BIN = os.path.join(REPO_ROOT, "bin", "panel")
if REPO_ROOT not in sys.path:
    sys.path.insert(0, REPO_ROOT)

from lib import channel_inbox, thread_store


class TestChannelInbox(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.super_home = os.path.join(self.tmp.name, "super")
        self.threads_file = os.path.join(self.super_home, "state", "threads.json")
        self.inbox_dir = os.path.join(self.super_home, "state", "inbox")
        self.env = os.environ.copy()
        self.env["SUPER_HOME"] = self.super_home
        self.env["SUPER_THREADS_FILE"] = self.threads_file
        self.env.pop("SUPER_INBOX_DIR", None)

    def tearDown(self):
        self.tmp.cleanup()

    def run_panel(self, *args, stdin=None, check=True):
        proc = subprocess.run(
            [sys.executable, PANEL_BIN, *args],
            input=stdin,
            capture_output=True,
            text=True,
            env=self.env,
        )
        if check and proc.returncode != 0:
            self.fail(f"panel {args} failed ({proc.returncode}): {proc.stderr}")
        return proc

    def test_record_dedup_cap_load_list_and_permissions(self):
        rec1 = channel_inbox.record_inbox_event(
            {
                "channel": "slack",
                "source": "Slack DM",
                "conversation_id": "D100",
                "thread_key": "1700.001",
                "message_id": "1700.002",
                "sender": "alice",
                "text": "Please check staging deploy",
                "quote": "Deploying build #42",
                "attachments": [{"type": "image", "path": "/workspace/my-app/shot.png"}],
                "meta": {"workspace": "acme"},
            },
            super_home=self.super_home,
            max_items=3,
        )
        self.assertEqual(rec1["id"], "e1")
        self.assertEqual(rec1["channel"], "slack")
        self.assertEqual(rec1["source"], "Slack DM")
        self.assertEqual(rec1["conversation_id"], "D100")
        self.assertEqual(rec1["thread_key"], "1700.001")
        self.assertEqual(rec1["message_id"], "1700.002")
        self.assertEqual(rec1["attachments"], [{"type": "image", "path": "/workspace/my-app/shot.png"}])

        # Permissions are locked down (0700 dir, 0600 files)
        self.assertEqual(stat.S_IMODE(os.stat(self.inbox_dir).st_mode), 0o700)
        self.assertEqual(stat.S_IMODE(os.stat(os.path.join(self.inbox_dir, "e1.json")).st_mode), 0o600)

        # Dedup on same (channel, conversation_id, message_ids)
        dup = channel_inbox.record_inbox_event(
            {
                "channel": "slack",
                "conversation_id": "D100",
                "message_id": "1700.002",
                "sender": "alice",
                "text": "duplicate",
            },
            super_home=self.super_home,
            max_items=3,
        )
        self.assertEqual(dup["id"], "e1")

        # Rolling cap evicts e1 when 4th unique event arrives
        for i in range(2, 5):
            channel_inbox.record_inbox_event(
                {
                    "channel": "slack",
                    "conversation_id": "D100",
                    "message_id": f"m-{i}",
                    "sender": "bob",
                    "text": f"msg {i}",
                },
                super_home=self.super_home,
                max_items=3,
            )
        self.assertFalse(os.path.exists(os.path.join(self.inbox_dir, "e1.json")))
        listed = channel_inbox.list_inbox_events(limit=10, super_home=self.super_home)
        self.assertEqual([e["id"] for e in listed], ["e4", "e3", "e2"])
        self.assertEqual(channel_inbox.load_inbox_event(super_home=self.super_home)["id"], "e4")
        self.assertEqual(channel_inbox.load_inbox_event("2", super_home=self.super_home)["id"], "e2")
        self.assertEqual(channel_inbox.load_inbox_event("ev=e3", super_home=self.super_home)["id"], "e3")

    def test_legacy_dirs_fallback_and_field_aliases(self):
        os.makedirs(self.super_home, exist_ok=True)
        with open(os.path.join(self.super_home, "super.json"), "w", encoding="utf-8") as fh:
            json.dump({"inbox": {"legacy_dirs": ["state/legacy-inbox"]}}, fh)

        legacy_dir = os.path.join(self.super_home, "state", "legacy-inbox")
        os.makedirs(legacy_dir, exist_ok=True)
        with open(os.path.join(legacy_dir, "e9.json"), "w", encoding="utf-8") as fh:
            json.dump(
                {
                    "event_id": "e9",
                    "ts": "2026-12-03T10:00:00+08:00",
                    "source": "LegacyChat",
                    "sender": "bob",
                    "chat_id": "chat_9",
                    "root_id": "root_9",
                    "msg_id": "msg_9",
                    "msg_ids": ["msg_9"],
                    "text": "hello from legacy inbox",
                },
                fh,
            )

        rec = channel_inbox.load_inbox_event("e9", super_home=self.super_home)
        self.assertEqual(rec["id"], "e9")
        self.assertEqual(rec["conversation_id"], "chat_9")
        self.assertEqual(rec["thread_key"], "root_9")
        self.assertEqual(rec["message_id"], "msg_9")
        payload = channel_inbox.build_ingest_payload(rec)
        self.assertEqual(payload["meta"]["conversation_id"], "chat_9")
        self.assertEqual(payload["meta"]["thread_key"], "root_9")
        self.assertEqual(payload["meta"]["chat_id"], "chat_9")
        self.assertEqual(payload["meta"]["root_id"], "root_9")

    def test_panel_inbox_cli_add_auto_append_ls_and_ingest(self):
        # 1) Create a thread bound to (channel=slack, conversation_id=C42, thread_key=tk-1)
        t1 = json.loads(
            self.run_panel(
                "new",
                "Deploy inquiry",
                "--meta",
                "channel=slack",
                "--meta",
                "conversation_id=C42",
                "--meta",
                "thread_key=tk-1",
                "--json",
            ).stdout
        )
        self.assertEqual(t1["id"], "t001")

        # 2) Push matching event via `panel inbox add --stdin --auto-append --json`
        ev_in = {
            "channel": "slack",
            "source": "Slack",
            "conversation_id": "C42",
            "thread_key": "tk-1",
            "message_id": "m-101",
            "sender": "alice",
            "text": "Any update on rollout?",
        }
        res = json.loads(self.run_panel("inbox", "add", "--stdin", "--auto-append", "--json", stdin=json.dumps(ev_in)).stdout)
        self.assertEqual(res["event"]["id"], "e1")
        self.assertEqual(res["auto_appended"], {"thread_id": "t001", "msg_id": "m-001", "added": True})

        # Repeat with same message_id -> idempotent skip
        res_dup = json.loads(self.run_panel("inbox", "add", "--stdin", "--auto-append", "--json", stdin=json.dumps(ev_in)).stdout)
        self.assertEqual(res_dup["event"]["id"], "e1")
        self.assertEqual(res_dup["auto_appended"], {"thread_id": "t001", "msg_id": None, "added": False})

        # Verify v2 split storage after auto-append
        t1_msgs = thread_store.read_thread_messages("t001", data_path=self.threads_file)
        self.assertEqual(len(t1_msgs), 1)
        self.assertEqual(t1_msgs[0]["id"], "m-001")
        self.assertEqual(t1_msgs[0]["role"], "incoming")
        self.assertEqual(t1_msgs[0]["text"], "Any update on rollout?")
        with open(self.threads_file, encoding="utf-8") as fh:
            store_after_auto = json.load(fh)
        self.assertEqual(store_after_auto["version"], 2)
        self.assertNotIn("messages", store_after_auto["threads"][0])
        self.assertEqual(store_after_auto["threads"][0]["msg_count"], 1)
        self.assertEqual(store_after_auto["threads"][0]["unread_count"], 1)
        self.assertEqual(store_after_auto["threads"][0]["preview"]["who"], "alice")

        # 3) Push a brand-new unmatched event and ingest via `panel new --ingest`
        ev_new = {
            "channel": "email",
            "source": "Email",
            "conversation_id": "mail-7",
            "thread_key": "subj-7",
            "message_id": "mid-7",
            "sender": "carol",
            "text": "Please review release notes",
            "quote": "v1.0 draft",
        }
        add_out = self.run_panel("inbox", "add", "--stdin", stdin=json.dumps(ev_new)).stdout.strip()
        self.assertEqual(add_out, "e2 已入库")

        ls_res = json.loads(self.run_panel("inbox", "ls", "--json").stdout)
        self.assertEqual(ls_res["count"], 2)
        self.assertEqual([e["id"] for e in ls_res["events"]], ["e2", "e1"])

        t2 = json.loads(self.run_panel("new", "Release notes review", "--ingest", "e2", "--json").stdout)
        self.assertEqual(t2["id"], "t002")
        self.assertEqual(t2["source"], "Email")
        self.assertNotIn("messages", t2)
        self.assertEqual(t2["msg_count"], 1)
        self.assertEqual(t2["unread_count"], 1)
        self.assertEqual(t2["preview"]["who"], "carol")
        self.assertEqual(t2["meta"]["channel"], "email")
        self.assertEqual(t2["meta"]["conversation_id"], "mail-7")
        self.assertEqual(t2["meta"]["thread_key"], "subj-7")

        t2_show = json.loads(self.run_panel("show", "t002", "--json").stdout)
        self.assertEqual(len(t2_show["messages"]), 1)
        self.assertEqual(t2_show["messages"][0]["sender"], "carol")
        self.assertEqual(t2_show["messages"][0]["quote"], "v1.0 draft")

        # 4) Ingest a third event into existing thread via `panel use t002 --ingest`
        ev3 = {
            "channel": "email",
            "source": "Email",
            "conversation_id": "mail-7",
            "thread_key": "subj-7",
            "message_id": "mid-8",
            "sender": "carol",
            "text": "Also check changelog link",
        }
        self.run_panel("inbox", "add", "--stdin", stdin=json.dumps(ev3))
        use_out = self.run_panel("use", "t002", "--ingest").stdout
        self.assertIn("已切到工作 Thread t002", use_out)
        self.assertIn("已导入 e3 -> m-002", use_out)
        self.assertIn("channel=email", use_out)
        self.assertIn("conversation_id=mail-7", use_out)

        t2_msgs = thread_store.read_thread_messages("t002", data_path=self.threads_file)
        self.assertEqual([m["id"] for m in t2_msgs], ["m-001", "m-002"])
        self.assertEqual(t2_msgs[1]["text"], "Also check changelog link")

        # Idempotent second ingest of same event
        use_out2 = self.run_panel("use", "t002", "--ingest", "e3").stdout
        self.assertIn("已跳过重复导入 e3", use_out2)
        self.assertEqual(len(thread_store.read_thread_messages("t002", data_path=self.threads_file)), 2)

    def test_find_open_threads_and_done_reactivation_and_legacy_meta(self):
        # Thread created with legacy chat_id / root_id meta
        self.run_panel("new", "Legacy thread", "--meta", "chat_id=c_legacy", "--meta", "root_id=r_legacy", "--json")

        found = channel_inbox.find_open_threads_for_conversation(
            "c_legacy", "r_legacy", threads_file=self.threads_file
        )
        self.assertEqual(len(found), 1)
        self.assertEqual(found[0]["id"], "t001")
        self.assertTrue(found[0]["exact"])

        # Mark t001 done on disk
        with open(self.threads_file, encoding="utf-8") as fh:
            store = json.load(fh)
        store["threads"][0]["done"] = True
        with open(self.threads_file, "w", encoding="utf-8") as fh:
            json.dump(store, fh)

        # Reaction does NOT match or reactivate done thread
        react_rec = channel_inbox.record_inbox_event(
            {
                "chat_id": "c_legacy",
                "root_id": "r_legacy",
                "msg_id": "react-1",
                "event_kind": "reaction",
                "text": "thumbs up",
            },
            threads_file=self.threads_file,
        )
        self.assertIsNone(channel_inbox.auto_append_to_matching_thread(react_rec, threads_file=self.threads_file))

        # Normal message reactivates done thread
        msg_rec = channel_inbox.record_inbox_event(
            {
                "chat_id": "c_legacy",
                "root_id": "r_legacy",
                "msg_id": "m-reopen",
                "sender": "bob",
                "text": "Reopening with new info",
            },
            threads_file=self.threads_file,
        )
        matched = channel_inbox.auto_append_to_matching_thread(msg_rec, threads_file=self.threads_file)
        self.assertEqual(matched, ("t001", "m-001", True))
        with open(self.threads_file, encoding="utf-8") as fh:
            reloaded = json.load(fh)
        self.assertEqual(reloaded["version"], 2)
        self.assertIs(reloaded["threads"][0]["done"], False)
        self.assertNotIn("messages", reloaded["threads"][0])
        self.assertEqual(reloaded["threads"][0]["msg_count"], 1)
        t1_msgs = thread_store.read_thread_messages("t001", data_path=self.threads_file)
        self.assertEqual(len(t1_msgs), 1)
        self.assertEqual(t1_msgs[0]["text"], "Reopening with new info")

        # Multi-channel isolation: different channel must not match thread bound to another channel
        self.run_panel(
            "new", "Slack room",
            "--meta", "channel=slack", "--meta", "conversation_id=same-id", "--meta", "thread_key=k1",
            "--json",
        )
        self.assertEqual(
            channel_inbox.find_open_threads_for_conversation(
                "same-id", "k1", channel="discord", threads_file=self.threads_file
            ),
            [],
        )
        self.assertEqual(
            len(
                channel_inbox.find_open_threads_for_conversation(
                    "same-id", "k1", channel="slack", threads_file=self.threads_file
                )
            ),
            1,
        )

    def test_is_thread_false_protection_quote_chain_and_backfill_guard(self):
        # 1. Explicit is_thread=False must strip root_id/thread_key even if raw payload provides them
        rec_plain = channel_inbox.record_inbox_event(
            {
                "channel": "lark",
                "source": "飞书群 · Eng",
                "conversation_id": "chat_grp_1",
                "chat_id": "chat_grp_1",
                "is_thread": False,
                "thread_key": "",
                "root_id": "",
                "message_id": "m_main_1",
                "sender": "Alice",
                "text": "Can we check staging metrics?",
            },
            threads_file=self.threads_file,
        )
        self.assertEqual(rec_plain["id"], "e1")
        self.assertIs(rec_plain["is_thread"], False)
        self.assertEqual(rec_plain["thread_key"], "")
        self.assertNotIn("root_id", rec_plain["meta"])
        self.assertNotIn("thread_key", rec_plain["meta"])

        # Create main-chat Thread t001 via `panel new --ingest e1`
        t1 = json.loads(self.run_panel("new", "Staging metrics", "--ingest", "e1", "--json").stdout)
        self.assertEqual(t1["id"], "t001")
        self.assertEqual(t1["meta"]["conversation_id"], "chat_grp_1")
        self.assertNotIn("thread_key", t1["meta"])
        self.assertNotIn("root_id", t1["meta"])

        # Also create an unrelated open topic Thread in the same group to confirm isolation
        self.run_panel(
            "new",
            "Separate topic",
            "--meta",
            "channel=lark",
            "--meta",
            "conversation_id=chat_grp_1",
            "--meta",
            "thread_key=m_topic_root",
            "--json",
        )

        # 2. Main-chat quote reply (even with poisoned root_id/anchor/meta.root_id) keeps thread_key=""
        #    and auto-appends to t001 via quote chain WITHOUT backfilling meta.thread_key / meta.root_id.
        rec_q1 = channel_inbox.record_inbox_event(
            {
                "channel": "lark",
                "source": "飞书群 · Eng",
                "conversation_id": "chat_grp_1",
                "chat_id": "chat_grp_1",
                "is_thread": False,
                "anchor": "m_main_1",
                "thread_key": "m_main_1",
                "root_id": "m_main_1",
                "parent_id": "m_main_1",
                "quote_id": "m_main_1",
                "meta": {"root_id": "m_main_1", "thread_key": "m_main_1"},
                "message_id": "m_main_2",
                "sender": "Bob",
                "quote": "Alice：Can we check staging metrics?",
                "text": "CPU spiked at 14:00",
            },
            threads_file=self.threads_file,
        )
        self.assertEqual(rec_q1["thread_key"], "")
        self.assertIs(rec_q1["is_thread"], False)
        self.assertEqual(rec_q1["quote_id"], "m_main_1")
        self.assertEqual(rec_q1["quote_ids"], ["m_main_1"])
        self.assertNotIn("root_id", rec_q1["meta"])
        self.assertNotIn("thread_key", rec_q1["meta"])

        hit1 = channel_inbox.auto_append_to_matching_thread(rec_q1, threads_file=self.threads_file)
        self.assertEqual(hit1, ("t001", "m-002", True))
        # Idempotent re-run
        self.assertEqual(
            channel_inbox.auto_append_to_matching_thread(rec_q1, threads_file=self.threads_file),
            ("t001", None, False),
        )

        # 3. Chained quote reply (m_main_3 quotes m_main_2) also auto-appends to t001
        rec_q2 = channel_inbox.record_inbox_event(
            {
                "channel": "lark",
                "source": "飞书群 · Eng",
                "conversation_id": "chat_grp_1",
                "chat_id": "chat_grp_1",
                "is_thread": False,
                "reply_to_message_id": "m_main_2",
                "message_id": "m_main_3",
                "sender": "Carol",
                "quote": "Bob：CPU spiked at 14:00",
                "text": "Confirmed, GC pause grew",
            },
            threads_file=self.threads_file,
        )
        hit2 = channel_inbox.auto_append_to_matching_thread(rec_q2, threads_file=self.threads_file)
        self.assertEqual(hit2, ("t001", "m-003", True))

        # 4. Plain unrelated message in same chat does NOT auto-append
        rec_unrelated = channel_inbox.record_inbox_event(
            {
                "channel": "lark",
                "source": "飞书群 · Eng",
                "conversation_id": "chat_grp_1",
                "is_thread": False,
                "message_id": "m_other_1",
                "sender": "Dave",
                "text": "Anyone up for coffee?",
            },
            threads_file=self.threads_file,
        )
        self.assertIsNone(channel_inbox.auto_append_to_matching_thread(rec_unrelated, threads_file=self.threads_file))

        # 5. Manual `panel use t001 --ingest` of a legacy quote event (no is_thread, carries root_id)
        #    MUST NOT backfill meta.thread_key or meta.root_id onto an existing main-chat Thread.
        rec_legacy = channel_inbox.record_inbox_event(
            {
                "channel": "lark",
                "source": "飞书群 · Eng",
                "chat_id": "chat_grp_1",
                "root_id": "m_main_1",
                "msg_id": "m_legacy_q",
                "sender": "Bob",
                "text": "Legacy bridge follow-up",
            },
            threads_file=self.threads_file,
        )
        self.run_panel("use", "t001", "--ingest", rec_legacy["id"])

        with open(self.threads_file, encoding="utf-8") as fh:
            store = json.load(fh)
        t1_after = next(th for th in store["threads"] if th["id"] == "t001")
        self.assertEqual(t1_after["meta"]["conversation_id"], "chat_grp_1")
        self.assertNotIn("thread_key", t1_after["meta"])
        self.assertNotIn("root_id", t1_after["meta"])
        t1_msgs = thread_store.read_thread_messages("t001", data_path=self.threads_file)
        self.assertEqual([m["text"] for m in t1_msgs], [
            "Can we check staging metrics?",
            "CPU spiked at 14:00",
            "Confirmed, GC pause grew",
            "Legacy bridge follow-up",
        ])

        # 6. Brand-new Thread from an explicit is_thread=False quote never writes root_id/thread_key
        rec_new_quote = channel_inbox.record_inbox_event(
            {
                "channel": "lark",
                "source": "飞书群 · Eng",
                "conversation_id": "chat_grp_2",
                "is_thread": False,
                "root_id": "m_root_ignored",
                "parent_id": "m_root_ignored",
                "message_id": "m_new_q",
                "sender": "Alice",
                "text": "New thread starting from main-chat quote",
            },
            threads_file=self.threads_file,
        )
        t3 = json.loads(self.run_panel("new", "Quote starter", "--ingest", rec_new_quote["id"], "--json").stdout)
        self.assertEqual(t3["meta"]["conversation_id"], "chat_grp_2")
        self.assertNotIn("thread_key", t3["meta"])
        self.assertNotIn("root_id", t3["meta"])


if __name__ == "__main__":
    unittest.main()

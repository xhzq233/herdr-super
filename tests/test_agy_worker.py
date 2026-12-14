#!/usr/bin/env python3
"""Unit & offline integration tests for `lib/thread_store.py` (v2 split storage)
and `lib/agy_worker.py` (headless `agy --output-format stream-json -p` runner).

All subprocess tests run against a realistic offline fake `agy` executable script
inside a temporary directory — zero network calls, zero live herdr/systemd/agy touches.
"""

from __future__ import annotations

import json
import os
import signal
import stat
import subprocess
import sys
import tempfile
import time
import unittest
import uuid
import warnings

REPO_ROOT = os.path.dirname(os.path.dirname(os.path.realpath(__file__)))
if REPO_ROOT not in sys.path:
    sys.path.insert(0, REPO_ROOT)

from lib import agy_worker, thread_store


FAKE_AGY_SCRIPT = r"""#!/usr/bin/env python3
import json
import os
import re
import signal
import subprocess
import sys
import time

EFFORT_SUFFIX_RE = re.compile(r"-(?:low|medium|high|xhigh|max)$", re.I)


def emit(obj):
    sys.stdout.write(json.dumps(obj, ensure_ascii=False) + "\n")
    sys.stdout.flush()


def flag_val(argv, flag):
    for i, tok in enumerate(argv):
        if tok == flag and i + 1 < len(argv):
            return argv[i + 1]
    return ""


def main():
    argv = sys.argv[1:]
    if argv == ["--version"]:
        print("1.5.27")  # use print mode on this version
        return 0
    log_path = os.environ.get("FAKE_AGY_LOG", "")
    if log_path:
        with open(log_path, "a", encoding="utf-8") as fh:
            fh.write(json.dumps({"argv": argv, "cwd": os.getcwd(), "pid": os.getpid()}, ensure_ascii=False) + "\n")

    # Enforce real agy CLI constraints:
    # 1) -p <prompt> MUST be the last two arguments
    if len(argv) < 2 or argv[-2] != "-p":
        sys.stderr.write("error: -p <prompt> must be strictly last\n")
        sys.stderr.flush()
        return 2
    prompt = argv[-1]

    # 2) --effort conflicts with model suffix (-low/-medium/-high/-xhigh/-max)
    model = flag_val(argv, "--model")
    effort = flag_val(argv, "--effort")
    if model and effort and EFFORT_SUFFIX_RE.search(model):
        sys.stderr.write(f"error: --effort {effort} conflicts with model suffix in {model}\n")
        sys.stderr.flush()
        return 2

    resume_sid = flag_val(argv, "--resume")

    scenario_path = os.environ.get("FAKE_AGY_SCENARIO", "")
    scenario = {}
    if scenario_path and os.path.isfile(scenario_path):
        with open(scenario_path, "r", encoding="utf-8") as fh:
            scenario = json.load(fh)

    mode = scenario.get("mode", "success")

    if mode == "resume_fail_then_succeed" and resume_sid:
        style = scenario.get("resume_fail_style", "stderr_before_init")
        if style == "result_error":
            emit({"event": "init", "conversation_id": resume_sid, "init": {"model": model}})
            emit({
                "event": "result",
                "result": {
                    "status": "ERROR",
                    "conversation_id": resume_sid,
                    "error": f"No conversation found with id {resume_sid}",
                    "response": "",
                },
            })
        else:
            sys.stderr.write(f"No conversation found: {resume_sid}\n")
            sys.stderr.flush()
        return 1

    cid = str(resume_sid or scenario.get("conversation_id") or "11111111-1111-4111-8111-111111111111")

    if mode == "hang_for_cancel":
        child = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)"])
        child_pid_file = scenario.get("child_pid_file")
        if child_pid_file:
            with open(child_pid_file, "w", encoding="utf-8") as fh:
                fh.write(str(child.pid))

        def _on_term(signum, frame):
            try:
                child.terminate()
                child.wait(timeout=2)
            except Exception:
                try:
                    child.kill()
                except Exception:
                    pass
            sys.exit(143)

        signal.signal(signal.SIGTERM, _on_term)
        signal.signal(signal.SIGINT, _on_term)

        emit({"event": "init", "conversation_id": cid, "init": {"model": model or "gemini-2.5-pro"}})
        emit({
            "event": "step_update",
            "step_update": {
                "step_index": 0,
                "step_type": "tool",
                "state": "ACTIVE",
                "tool_name": "run_command",
                "tool_info": {"name": "run_command", "parameters": {"CommandLine": "sleep 60"}},
            },
        })
        ready_file = scenario.get("ready_file")
        if ready_file:
            with open(ready_file, "w", encoding="utf-8") as fh:
                fh.write("ready\n")
        while True:
            time.sleep(0.05)

    emit({"event": "init", "conversation_id": cid, "init": {"model": model or "gemini-2.5-pro"}})

    init_marker = scenario.get("init_marker")
    release_file = scenario.get("release_file")
    if init_marker:
        with open(init_marker, "w", encoding="utf-8") as fh:
            fh.write(cid + "\n")
    if release_file:
        deadline = time.monotonic() + 10.0
        while not os.path.exists(release_file) and time.monotonic() < deadline:
            time.sleep(0.02)

    if scenario.get("emit_steps", True):
        emit({
            "event": "step_update",
            "step_update": {
                "step_index": 0,
                "step_type": "tool",
                "state": "ACTIVE",
                "tool_name": "read_file",
                "tool_info": {"name": "read_file", "parameters": {"Path": "/proj/app.py"}},
            },
        })
        emit({
            "event": "step_update",
            "step_update": {
                "step_index": 0,
                "step_type": "tool",
                "state": "DONE",
                "tool_name": "read_file",
                "duration_seconds": 0.4,
            },
        })
        emit({
            "event": "step_update",
            "step_update": {
                "step_index": 1,
                "step_type": "agent_response",
                "state": "ACTIVE",
                "text_delta": "分析完成，",
            },
        })
        emit({
            "event": "step_update",
            "step_update": {
                "step_index": 1,
                "step_type": "agent_response",
                "state": "DONE",
                "text_delta": "准备汇报结论。",
                "usage": {"input_tokens": 120, "output_tokens": 45, "total_tokens": 165},
            },
        })

    if mode == "empty":
        emit({
            "event": "result",
            "result": {
                "status": "SUCCESS",
                "conversation_id": cid,
                "response": "   \n  ",
                "duration_seconds": 0.6,
                "num_turns": 1,
            },
        })
        return 0

    if mode == "error":
        emit({
            "event": "result",
            "result": {
                "status": "ERROR",
                "conversation_id": cid,
                "error": scenario.get("error_msg", "quota_exceeded"),
                "response": scenario.get("response", ""),
                "duration_seconds": 0.3,
                "num_turns": 1,
            },
        })
        return 1

    response = scenario.get("response", "已修复\n验证：unittest 通过")
    if scenario.get("echo_prompt"):
        response = f"ECHO:{prompt}"
    emit({
        "event": "result",
        "result": {
            "status": "SUCCESS",
            "conversation_id": cid,
            "response": response,
            "duration_seconds": 1.25,
            "num_turns": 2,
            "usage": {"input_tokens": 200, "output_tokens": 80, "total_tokens": 280},
        },
    })
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
"""


def wait_until(predicate, timeout=6.0, interval=0.03):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        val = predicate()
        if val:
            return val
        time.sleep(interval)
    return predicate()


class TestThreadStoreV2(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.ws = os.path.join(self.tmp.name, "super")
        self.threads_file = os.path.join(self.ws, "state", "threads.json")
        self.threads_dir = os.path.join(self.ws, "threads")
        os.makedirs(os.path.dirname(self.threads_file), exist_ok=True)
        thread_store.write_store_atomic_unlocked(
            self.threads_file,
            {
                "version": 2,
                "next_id": 2,
                "threads": [
                    {
                        "id": "t001",
                        "title": "数据库慢查询排查",
                        "working": False,
                        "done": True,
                        "source": "Slack",
                        "summary": "",
                        "draft": "",
                        "reports": [],
                        "created_at": "2026-12-01T08:00:00+08:00",
                        "updated_at": "2026-12-01T08:00:00+08:00",
                        "meta": {
                            "cwd": "/proj/db-app",
                            "machine": "local",
                            "kind": "agy",
                            "level": "deep",
                            "model": "gemini-2.5-pro",
                            "session_id": "secret-internal-sid",
                        },
                    }
                ],
            },
        )

    def tearDown(self):
        self.tmp.cleanup()

    def test_v2_split_four_roles_visible_filtering_and_unread_preview_isolation(self):
        # 1) Incoming visible message -> flips done=False, bumps updated_at, unread=1, preview=Alice
        th, m1 = thread_store.append_message(
            self.threads_file,
            "t001",
            role="incoming",
            sender="alice",
            text="接口延迟飙高到 3s",
            ts="2026-12-01T08:05:00+08:00",
            threads_dir=self.threads_dir,
        )
        self.assertEqual(m1["id"], "m-001")
        self.assertIs(th["done"], False)
        self.assertEqual(th["updated_at"], "2026-12-01T08:05:00+08:00")
        self.assertEqual((th["msg_count"], th["total_msg_count"], th["unread_count"]), (1, 1, 1))
        self.assertEqual(th["first_unread_id"], "m-001")
        self.assertEqual(th["preview"], {"text": "接口延迟飙高到 3s", "role": "incoming", "who": "alice"})

        # Mark done again and record read_msg_id=m-001 to verify internal roles do NOT affect done/unread/preview/updated_at
        with thread_store.store_lock(self.threads_file, exclusive=True):
            st = thread_store.read_store_unlocked(self.threads_file)
            st["threads"][0]["done"] = True
            st["threads"][0]["read_msg_id"] = "m-001"
            thread_store.refresh_thread_index_stats(
                st["threads"][0],
                thread_store.read_thread_messages("t001", data_path=self.threads_file, threads_dir=self.threads_dir, scope="all"),
            )
            thread_store.write_store_atomic_unlocked(self.threads_file, st)

        # 2) Internal role: super_to_thread
        th2, m2 = thread_store.append_message(
            self.threads_file,
            "t001",
            role="super_to_thread",
            text="请查慢查询日志并补索引",
            ts="2026-12-01T08:06:00+08:00",
            msg_meta={"action": "run", "kind": "agy", "level": "deep", "model": "gemini-2.5-pro"},
            threads_dir=self.threads_dir,
        )
        self.assertEqual(m2["id"], "m-002")
        self.assertIs(th2["done"], True)
        self.assertEqual(th2["updated_at"], "2026-12-01T08:05:00+08:00")
        self.assertEqual((th2["msg_count"], th2["total_msg_count"], th2["unread_count"]), (1, 2, 0))
        self.assertEqual(th2["latest_msg_id"], "m-001")
        self.assertEqual(th2["preview"]["text"], "接口延迟飙高到 3s")

        # 3) Internal role: thread_to_super (with draft/reports must NOT leak into has_draft/preview/unread)
        th3, m3 = thread_store.append_message(
            self.threads_file,
            "t001",
            role="thread_to_super",
            text="已定位到缺复合索引 idx_orders_uid_ts，执行计划从全表扫描降到 2ms。",
            ts="2026-12-01T08:08:00+08:00",
            draft="不应暴露的内部草稿",
            msg_meta={"source": "agy", "status": "auto", "duration_seconds": 12.3, "usage": {"total_tokens": 900}},
            threads_dir=self.threads_dir,
        )
        self.assertEqual(m3["id"], "m-003")
        self.assertEqual((th3["msg_count"], th3["total_msg_count"], th3["unread_count"]), (1, 3, 0))
        self.assertNotIn("has_draft", th3)
        self.assertEqual(th3["preview"]["text"], "接口延迟飙高到 3s")

        # 4) Visible role: super reply + user followup
        th4, m4 = thread_store.append_message(
            self.threads_file,
            "t001",
            role="super",
            text="根因确认是缺少索引，已准备迁移脚本。",
            ts="2026-12-01T08:10:00+08:00",
            draft="已定位为索引缺失，稍后上线修复。",
            threads_dir=self.threads_dir,
        )
        self.assertEqual(m4["id"], "m-004")
        self.assertEqual((th4["msg_count"], th4["total_msg_count"], th4["unread_count"]), (2, 4, 1))
        self.assertEqual(th4["first_unread_id"], "m-004")
        self.assertIs(th4["has_draft"], True)
        self.assertEqual(th4["preview"], {"text": "根因确认是缺少索引，已准备迁移脚本。", "role": "super"})

        th5, m5 = thread_store.append_message(
            self.threads_file,
            "t001",
            role="user",
            text="好的，直接发版吧",
            ts="2026-12-01T08:12:00+08:00",
            delivered=True,
            threads_dir=self.threads_dir,
        )
        self.assertEqual(m5["id"], "m-005")
        self.assertEqual((th5["msg_count"], th5["total_msg_count"], th5["unread_count"]), (3, 5, 1))
        self.assertNotIn("has_draft", th5)  # user replied after draft -> draft cleared
        self.assertEqual(th5["preview"], {"who": "我", "text": "好的，直接发版吧", "role": "user"})

        # Verify v2 clean split on disk: state/threads.json has version=2 and NO embedded messages
        with open(self.threads_file, encoding="utf-8") as fh:
            raw_store = json.load(fh)
        self.assertEqual(raw_store["version"], 2)
        self.assertNotIn("messages", raw_store["threads"][0])

        # Verify visible vs all filtering
        all_msgs = thread_store.read_thread_messages("t001", data_path=self.threads_file, threads_dir=self.threads_dir, scope="all")
        vis_msgs = thread_store.read_thread_messages("t001", data_path=self.threads_file, threads_dir=self.threads_dir, scope="visible")
        self.assertEqual([m["role"] for m in all_msgs], ["incoming", "super_to_thread", "thread_to_super", "super", "user"])
        self.assertEqual([m["role"] for m in vis_msgs], ["incoming", "super", "user"])

        # Verify get_worker_output
        _, latest_out = thread_store.get_worker_output(self.threads_file, "t001", threads_dir=self.threads_dir)
        self.assertEqual(latest_out["id"], "m-003")
        _, by_id = thread_store.get_worker_output(self.threads_file, "t001", "m-003", threads_dir=self.threads_dir)
        self.assertEqual(by_id["text"], m3["text"])

        # Verify export JSON & Markdown (both all & visible scopes, private meta stripped)
        exp_all_json = thread_store.build_export_json(th5, all_msgs, scope="all")
        self.assertEqual(exp_all_json["scope"], "all")
        self.assertEqual(exp_all_json["message_count"], 5)
        self.assertNotIn("meta", exp_all_json["thread"])
        self.assertNotIn("session_id", json.dumps(exp_all_json["thread"]))
        self.assertEqual(exp_all_json["thread"]["runtime"]["model"], "gemini-2.5-pro")

        exp_vis_json = thread_store.build_export_json(th5, all_msgs, scope="visible")
        self.assertEqual(exp_vis_json["scope"], "visible")
        self.assertEqual(exp_vis_json["message_count"], 3)
        self.assertEqual([m["role"] for m in exp_vis_json["messages"]], ["incoming", "super", "user"])

        md_all = thread_store.format_export_markdown(th5, all_msgs, scope="all")
        self.assertIn("# t001 · 数据库慢查询排查", md_all)
        self.assertIn("Super → Thread", md_all)
        self.assertIn("Thread → Super", md_all)
        self.assertIn("duration=12.3s", md_all)
        self.assertIn("tokens=900", md_all)
        self.assertIn("已定位到缺复合索引", md_all)

        md_vis = thread_store.format_export_markdown(th5, all_msgs, scope="visible")
        self.assertNotIn("Super → Thread", md_vis)
        self.assertNotIn("Thread → Super", md_vis)
        self.assertNotIn("已定位到缺复合索引", md_vis)
        self.assertIn("外部输入（alice）", md_vis)
        self.assertIn("根因确认是缺少索引", md_vis)

    def test_format_worker_delivery_inline_vs_pointer(self):
        msg_path = "/tmp/ws/threads/t007.d/messages.json"
        # Short (< 5 non-empty lines and <= 1200 chars) -> inline
        four_lines = "\n行1\n\n行2\n   \n行3\n行4\n"
        self.assertEqual(
            thread_store.format_worker_delivery("t007", "m-004", four_lines, msg_path=msg_path),
            "行1\n\n行2\n   \n行3\n行4",
        )
        exact_1200 = "x" * 1200
        self.assertEqual(
            thread_store.format_worker_delivery("t007", "m-005", exact_1200, msg_path=msg_path),
            exact_1200,
        )

        # Long (>= 5 non-empty lines OR > 1200 chars) -> pointer
        five_lines = "\n".join(f"line-{i}" for i in range(1, 6))
        self.assertEqual(
            thread_store.format_worker_delivery("t007", "m-006", five_lines, msg_path=msg_path),
            f"output: panel show t007 --output m-006 ({msg_path}#m-006)",
        )
        over_1200 = "y" * 1201
        self.assertEqual(
            thread_store.format_worker_delivery("t007", "m-007", over_1200, msg_path=msg_path),
            f"output: panel show t007 --output m-007 ({msg_path}#m-007)",
        )
        self.assertEqual(
            thread_store.format_worker_delivery("t007", "m-008", five_lines),
            "output: panel show t007 --output m-008",
        )
        self.assertEqual(thread_store.format_worker_delivery("t007", "m-009", "  \n\t "), "")


class TestAgyWorkerRunner(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = self.tmp.name
        self.ws = os.path.join(self.root, "super")
        self.proj = os.path.join(self.root, "proj")
        self.threads_file = os.path.join(self.ws, "state", "threads.json")
        self.threads_dir = os.path.join(self.ws, "threads")
        self.events_dir = os.path.join(self.ws, "jobs", "thread-events")
        for d in (self.ws, self.proj, os.path.dirname(self.threads_file), self.threads_dir, self.events_dir):
            os.makedirs(d, exist_ok=True)

        # Install executable fake agy binary
        self.fake_agy = os.path.join(self.root, "fake-agy")
        with open(self.fake_agy, "w", encoding="utf-8") as fh:
            fh.write(FAKE_AGY_SCRIPT)
        os.chmod(self.fake_agy, os.stat(self.fake_agy).st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)

        self.scenario_path = os.path.join(self.root, "scenario.json")
        self.log_path = os.path.join(self.root, "invocations.jsonl")

        self._env_backup = {
            k: os.environ.get(k)
            for k in (
                "FAKE_AGY_SCENARIO",
                "FAKE_AGY_LOG",
                "SUPER_AGY_BIN",
                "SUPER_HOME",
                "SUPER_THREADS_FILE",
                "HERDR_BIN",
                "AGY_HOME",
                "CLAUDE_HOME",
            )
        }
        os.environ["FAKE_AGY_SCENARIO"] = self.scenario_path
        os.environ["FAKE_AGY_LOG"] = self.log_path
        os.environ["SUPER_AGY_BIN"] = self.fake_agy
        os.environ["SUPER_HOME"] = self.ws
        os.environ["SUPER_THREADS_FILE"] = self.threads_file
        os.environ["HERDR_BIN"] = "/nonexistent/herdr-disabled"
        os.environ["AGY_HOME"] = os.path.join(self.root, "agy_home")
        os.environ["CLAUDE_HOME"] = os.path.join(self.root, "claude_home")

    def tearDown(self):
        for k, v in self._env_backup.items():
            if v is None:
                os.environ.pop(k, None)
            else:
                os.environ[k] = v
        self.tmp.cleanup()

    def write_scenario(self, data):
        with open(self.scenario_path, "w", encoding="utf-8") as fh:
            json.dump(data, fh, ensure_ascii=False)

    def read_invocations(self):
        if not os.path.isfile(self.log_path):
            return []
        with open(self.log_path, encoding="utf-8") as fh:
            return [json.loads(line) for line in fh if line.strip()]

    def seed_working_thread(self, tid="t001", run_id="run001", extra_meta=None):
        meta = {
            "cwd": self.proj,
            "machine": "local",
            "kind": "agy",
            "level": "deep",
            "model": "gemini-2.5-pro",
            "runner": "agy-headless",
            "run_id": run_id,
            "run_state": "working",
        }
        if extra_meta:
            meta.update(extra_meta)
        thread_store.write_store_atomic_unlocked(
            self.threads_file,
            {
                "version": 2,
                "next_id": 2,
                "threads": [
                    {
                        "id": tid,
                        "title": "修一个 bug",
                        "working": True,
                        "done": False,
                        "source": "本地",
                        "summary": "",
                        "draft": "",
                        "reports": [],
                        "created_at": "2026-12-01T10:00:00+08:00",
                        "updated_at": "2026-12-01T10:00:00+08:00",
                        "meta": meta,
                    }
                ],
            },
        )

    def read_thread(self, tid="t001"):
        store = thread_store.read_store_unlocked(self.threads_file)
        return thread_store.find_thread(store, tid)

    def read_spool_events(self):
        if not os.path.isdir(self.events_dir):
            return []
        out = []
        for fn in sorted(os.listdir(self.events_dir)):
            if fn.endswith(".json") and not fn.startswith("."):
                with open(os.path.join(self.events_dir, fn), encoding="utf-8") as fh:
                    out.append(json.load(fh))
        return out

    def make_spec(self, tid="t001", run_id="run001", **overrides):
        spec = {
            "tid": tid,
            "run_id": run_id,
            "threads_file": self.threads_file,
            "threads_dir": self.threads_dir,
            "events_dir": self.events_dir,
            "cwd": self.proj,
            "pane_cwd": self.proj,
            "level": "deep",
            "model": "gemini-2.5-pro",
            "effort": "",
            "agy_bin": self.fake_agy,
            "resume_sid": "",
            "allow_resume_fallback": False,
            "prompt": "t001：修一个 bug\n\n请排查",
            "fallback_prompt": "t001：修一个 bug\n\n（原会话续不上）\n\n请排查",
        }
        spec.update(overrides)
        return spec

    def test_codex_worker_fresh_and_resume_do_not_inject_super_rules(self):
        for sid in ("", "previous-session"):
            cmd = agy_worker.build_codex_exec_cmd("task", codex_bin="codex", resume_sid=sid)
            self.assertEqual(cmd[:3], ["codex", "exec", "--json"])
            self.assertNotIn("--add-dir", cmd)
            self.assertNotIn("--append-system-prompt-file", cmd)
            self.assertEqual(cmd[-2:], ["--", "task"])
            if sid:
                self.assertEqual(cmd[-4:-2], ["resume", sid])
            else:
                self.assertNotIn("resume", cmd)

    def test_build_agy_print_cmd_flag_ordering_and_effort_suffix_conflict_prevention(self):
        # 1) Plain model keeps --effort, -p <prompt> strictly last
        cmd1 = agy_worker.build_agy_print_cmd(
            "排查超时问题",
            agy_bin="/usr/bin/agy",
            model="gemini-2.5-pro",
            effort="medium",
            resume_sid="aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa",
        )
        self.assertEqual(cmd1[-2:], ["-p", "排查超时问题"])
        self.assertEqual(cmd1[0], "/usr/bin/agy")
        self.assertEqual(cmd1[cmd1.index("--output-format") + 1], "stream-json")
        self.assertNotIn("--add-dir", cmd1)
        self.assertIn("--dangerously-skip-permissions", cmd1)
        self.assertEqual(cmd1[cmd1.index("--resume") + 1], "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa")
        self.assertEqual(cmd1[cmd1.index("--model") + 1], "gemini-2.5-pro")
        self.assertEqual(cmd1[cmd1.index("--effort") + 1], "medium")

        # 2) Effort-suffixed models MUST omit --effort to avoid CLI conflict
        for suffixed in (
            "gemini-2.5-pro-low",
            "gemini-2.5-pro-medium",
            "gemini-2.5-pro-high",
            "gemini-2.5-pro-xhigh",
            "gemini-2.5-pro-max",
        ):
            with self.subTest(model=suffixed):
                self.assertTrue(agy_worker.model_has_effort_suffix(suffixed))
                cmd = agy_worker.build_agy_print_cmd(
                    "执行检查",
                    agy_bin="/usr/bin/agy",
                    model=suffixed,
                    effort="medium",
                )
                self.assertEqual(cmd[-2:], ["-p", "执行检查"])
                self.assertEqual(cmd[cmd.index("--model") + 1], suffixed)
                self.assertNotIn("--effort", cmd)

    def test_init_immediate_session_capture_step_progress_peek_and_completion_spool(self):
        target_cid = str(uuid.uuid4())
        init_marker = os.path.join(self.root, "init.done")
        release_file = os.path.join(self.root, "release.go")
        self.write_scenario({
            "mode": "success",
            "conversation_id": target_cid,
            "init_marker": init_marker,
            "release_file": release_file,
            "response": "已修复空指针\n验证：make test 全绿",
        })
        self.seed_working_thread("t001", "run101")
        spec = self.make_spec("t001", "run101", model="gemini-2.5-pro-high", effort="medium")

        with warnings.catch_warnings():
            warnings.simplefilter("ignore", ResourceWarning)
            pid, pid_token, init_st = agy_worker.start_detached_worker(spec, wait_init_sec=5.0)
        self.assertGreater(pid, 1)
        self.assertTrue(pid_token)
        self.assertTrue(init_st.get("init_received"))
        self.assertEqual(init_st.get("conversation_id"), target_cid)

        # While still paused after init, meta.session_id and worker_pid MUST already be persisted!
        self.assertTrue(wait_until(lambda: os.path.exists(init_marker)))
        mid_meta = self.read_thread("t001")["meta"]
        self.assertEqual(mid_meta["session_id"], target_cid)
        self.assertEqual(mid_meta["session_kind"], "agy")
        self.assertEqual(mid_meta["session_cwd"], self.proj)
        self.assertEqual(mid_meta["worker_pid"], pid)
        self.assertEqual(mid_meta["run_state"], "working")
        self.assertTrue(agy_worker.is_worker_alive(mid_meta))

        # Release worker to emit step_update + result and exit cleanly
        with open(release_file, "w", encoding="utf-8") as fh:
            fh.write("go\n")

        self.assertTrue(wait_until(lambda: self.read_thread("t001")["meta"].get("run_state") == "idle"))

        def _reaped_and_gone():
            try:
                os.waitpid(pid, os.WNOHANG)
            except ChildProcessError:
                pass
            return not agy_worker.is_worker_alive({"worker_pid": pid, "worker_pid_token": pid_token})

        self.assertTrue(wait_until(_reaped_and_gone))

        # Verify fake agy invocation respected flag ordering and omitted --effort for -high model
        invocations = self.read_invocations()
        self.assertEqual(len(invocations), 1)
        argv = invocations[0]["argv"]
        self.assertEqual(argv[-2:], ["-p", spec["prompt"]])
        self.assertNotIn("--effort", argv)
        self.assertNotIn("--add-dir", argv)
        self.assertEqual(invocations[0]["cwd"], self.proj)

        # Verify final threads.json meta
        final_meta = self.read_thread("t001")["meta"]
        self.assertEqual(final_meta["run_state"], "idle")
        self.assertNotIn("worker_pid", final_meta)
        self.assertNotIn("worker_pid_token", final_meta)
        self.assertEqual(final_meta["session_id"], target_cid)
        self.assertIn("已修复空指针", final_meta["last_report"])

        # Verify thread_to_super recorded in messages.json (no legacy reports.md / last-report.md)
        t1_dir = os.path.join(self.threads_dir, "t001.d")
        self.assertFalse(os.path.exists(os.path.join(t1_dir, "reports.md")))
        self.assertFalse(os.path.exists(os.path.join(t1_dir, "last-report.md")))
        msgs = thread_store.read_thread_messages("t001", data_path=self.threads_file, threads_dir=self.threads_dir, scope="all")
        self.assertEqual(len(msgs), 1)
        m = msgs[0]
        self.assertEqual(m["role"], "thread_to_super")
        self.assertEqual(m["text"], "已修复空指针\n验证：make test 全绿")
        self.assertEqual(m["meta"]["source"], "agy")
        self.assertEqual(m["meta"]["status"], "auto")
        self.assertEqual(m["meta"]["session_id"], target_cid)
        self.assertEqual(m["meta"]["exit_code"], 0)
        self.assertEqual(m["meta"]["usage"]["total_tokens"], 280)

        # Verify spool notification written to jobs/thread-events/
        events = self.read_spool_events()
        self.assertEqual(len(events), 1)
        ev = events[0]
        self.assertEqual(ev["source"], "agy-headless")
        self.assertIs(ev["already_recorded"], True)
        self.assertEqual(ev["tid"], "t001")
        self.assertEqual(ev["run_id"], "run101")
        self.assertEqual(ev["msg_id"], m["id"])
        self.assertEqual(ev["kind"], "auto")
        self.assertEqual(ev["body_short"], "已修复空指针\n验证：make test 全绿")

        # Verify live progress log & format_peek_output
        peek_out = agy_worker.format_peek_output("t001", self.threads_dir, lines=20, meta=final_meta)
        self.assertIn("[t001 · agy-headless]", peek_out)
        self.assertIn(f"sid={target_cid[:8]}", peek_out)
        self.assertIn("last_tool=read_file", peek_out)
        self.assertIn("TOOL START read_file (/proj/app.py)", peek_out)
        self.assertIn("TOOL DONE  read_file (0.4s)", peek_out)
        self.assertIn("response: 分析完成，准备汇报结论。", peek_out)
        self.assertIn("result status=SUCCESS", peek_out)

    def test_long_result_writes_pointer_in_spool_and_handles_empty_and_error(self):
        # 1) Long multi-line output -> spool uses panel show --output pointer
        long_resp = "\n".join(f"验证项 {i}: PASS" for i in range(1, 9))
        self.write_scenario({"mode": "success", "response": long_resp})
        self.seed_working_thread("t001", "run-long")
        spec_path = agy_worker.worker_spec_path("t001", self.threads_dir)
        agy_worker._write_json_atomic(spec_path, self.make_spec("t001", "run-long"))
        rc = agy_worker.run_worker_from_spec(spec_path)
        self.assertEqual(rc, 0)
        events = self.read_spool_events()
        self.assertEqual(len(events), 1)
        mid = events[0]["msg_id"]
        msg_path = thread_store.messages_file_path("t001", data_path=self.threads_file, threads_dir=self.threads_dir)
        self.assertEqual(events[0]["body_short"], f"output: panel show t001 --output {mid} ({msg_path}#{mid})")

        # Clear spool for next sub-case
        for fn in os.listdir(self.events_dir):
            os.unlink(os.path.join(self.events_dir, fn))

        # 2) Empty response -> kind="empty"
        self.write_scenario({"mode": "empty"})
        self.seed_working_thread("t001", "run-empty")
        agy_worker._write_json_atomic(spec_path, self.make_spec("t001", "run-empty"))
        rc_empty = agy_worker.run_worker_from_spec(spec_path)
        self.assertEqual(rc_empty, 0)
        ev_empty = self.read_spool_events()
        self.assertEqual(len(ev_empty), 1)
        self.assertEqual(ev_empty[0]["kind"], "empty")
        self.assertIn("空正文", ev_empty[0]["body_short"])
        self.assertEqual(self.read_thread("t001")["meta"]["run_state"], "idle")

        for fn in os.listdir(self.events_dir):
            os.unlink(os.path.join(self.events_dir, fn))

        # 3) Error result -> kind="error", non-zero return code, recorded & spooled
        self.write_scenario({"mode": "error", "error_msg": "rate_limit_exceeded"})
        self.seed_working_thread("t001", "run-err")
        agy_worker._write_json_atomic(spec_path, self.make_spec("t001", "run-err"))
        rc_err = agy_worker.run_worker_from_spec(spec_path)
        self.assertEqual(rc_err, 1)
        ev_err = self.read_spool_events()
        self.assertEqual(len(ev_err), 1)
        self.assertEqual(ev_err[0]["kind"], "error")
        self.assertIn("rate_limit_exceeded", ev_err[0]["body_short"])
        self.assertEqual(self.read_thread("t001")["meta"]["run_state"], "idle")

    def test_resume_failure_automatically_falls_back_to_fresh_with_resume_lost_note(self):
        for style in ("stderr_before_init", "result_error"):
            with self.subTest(style=style):
                if os.path.exists(self.log_path):
                    os.unlink(self.log_path)
                for fn in os.listdir(self.events_dir):
                    os.unlink(os.path.join(self.events_dir, fn))

                stale_sid = str(uuid.uuid4())
                fresh_sid = str(uuid.uuid4())
                note = "（原会话续不上，这是新会话；之前的完整消息记录保存在该 Thread 历史 messages.json 中。）"
                self.write_scenario({
                    "mode": "resume_fail_then_succeed",
                    "resume_fail_style": style,
                    "conversation_id": fresh_sid,
                    "echo_prompt": True,
                })
                self.seed_working_thread(
                    "t001",
                    f"run-fb-{style}",
                    extra_meta={"session_id": stale_sid, "session_kind": "agy", "session_cwd": self.proj},
                )
                spec = self.make_spec(
                    "t001",
                    f"run-fb-{style}",
                    resume_sid=stale_sid,
                    allow_resume_fallback=True,
                    prompt="原始续聊提示词",
                    fallback_prompt=f"t001：修一个 bug\n\n{note}\n\n原始续聊提示词",
                )
                spec_path = agy_worker.worker_spec_path("t001", self.threads_dir)
                agy_worker._write_json_atomic(spec_path, spec)
                rc = agy_worker.run_worker_from_spec(spec_path)
                self.assertEqual(rc, 0)

                invocations = self.read_invocations()
                self.assertEqual(len(invocations), 2)
                self.assertIn("--resume", invocations[0]["argv"])
                self.assertEqual(invocations[0]["argv"][invocations[0]["argv"].index("--resume") + 1], stale_sid)
                self.assertNotIn("--resume", invocations[1]["argv"])
                self.assertIn(note, invocations[1]["argv"][-1])

                meta = self.read_thread("t001")["meta"]
                self.assertEqual(meta["session_id"], fresh_sid)
                self.assertEqual(meta["run_state"], "idle")

                events = self.read_spool_events()
                self.assertEqual(len(events), 1)
                self.assertEqual(events[0]["kind"], "auto")
                self.assertIn(note, events[0]["body_short"])

    def test_sigterm_cancellation_cleans_up_child_and_suppresses_super_notification(self):
        target_cid = str(uuid.uuid4())
        ready_file = os.path.join(self.root, "hang.ready")
        child_pid_file = os.path.join(self.root, "grandchild.pid")
        self.write_scenario({
            "mode": "hang_for_cancel",
            "conversation_id": target_cid,
            "ready_file": ready_file,
            "child_pid_file": child_pid_file,
        })
        self.seed_working_thread("t001", "run-cancel")
        spec = self.make_spec("t001", "run-cancel")

        # Launch via short-lived helper subprocess (just like real `bin/team run`) so the detached
        # worker is reparented to PID 1 / subreaper and never lingers as an unreaped test zombie.
        launcher_code = (
            "import json, sys; sys.path.insert(0, sys.argv[1]); "
            "from lib import agy_worker; "
            "spec = json.loads(sys.argv[2]); "
            "pid, tok, st = agy_worker.start_detached_worker(spec, wait_init_sec=5.0); "
            "print(json.dumps({'pid': pid, 'token': tok, 'state': st}))"
        )
        launched = subprocess.run(
            [sys.executable, "-c", launcher_code, REPO_ROOT, json.dumps(spec, ensure_ascii=False)],
            capture_output=True,
            text=True,
            check=True,
        )
        info = json.loads(launched.stdout.strip().splitlines()[-1])
        pid = info["pid"]
        pid_token = info["token"]
        init_st = info["state"]
        self.assertTrue(init_st.get("init_received"))
        self.assertTrue(wait_until(lambda: os.path.exists(ready_file) and os.path.exists(child_pid_file)))
        with open(child_pid_file, encoding="utf-8") as fh:
            grandchild_pid = int(fh.read().strip())

        meta_live = self.read_thread("t001")["meta"]
        self.assertTrue(agy_worker.is_worker_alive(meta_live))

        t0 = time.monotonic()
        stopped = agy_worker.stop_worker("t001", meta_live, self.threads_dir, grace=4.0)
        elapsed = time.monotonic() - t0
        self.assertTrue(stopped)
        # Clean SIGTERM shutdown completes well before the 4s SIGKILL fallback
        self.assertLess(elapsed, 3.0)
        self.assertFalse(agy_worker.is_worker_alive({"worker_pid": pid, "worker_pid_token": pid_token}))

        # Verify grandchild subprocess was also cleanly terminated (no orphan process)
        def grandchild_dead():
            try:
                os.kill(grandchild_pid, 0)
                return False
            except ProcessLookupError:
                return True
            except PermissionError:
                return False

        self.assertTrue(wait_until(grandchild_dead, timeout=4.0))

        # Verify worker state is cancelled, meta is ended, and ZERO Super spool notifications or thread_to_super written!
        st = agy_worker.read_worker_state("t001", self.threads_dir)
        self.assertEqual(st["status"], "cancelled")
        final_meta = self.read_thread("t001")["meta"]
        self.assertEqual(final_meta["run_state"], "ended")
        self.assertNotIn("worker_pid", final_meta)
        self.assertEqual(final_meta["session_id"], target_cid)
        self.assertEqual(self.read_spool_events(), [])
        msgs = thread_store.read_thread_messages("t001", data_path=self.threads_file, threads_dir=self.threads_dir, scope="all")
        self.assertEqual([m for m in msgs if m["role"] == "thread_to_super"], [])

    def test_fencing_ignores_superseded_run_id_completion(self):
        self.write_scenario({"mode": "success", "response": "迟到的旧轮次输出"})
        # Thread has already moved on to run-new
        self.seed_working_thread("t001", "run-new")
        spec_path = agy_worker.worker_spec_path("t001", self.threads_dir)
        agy_worker._write_json_atomic(spec_path, self.make_spec("t001", "run-old"))
        rc = agy_worker.run_worker_from_spec(spec_path)
        self.assertEqual(rc, 0)

        # Superseded run MUST NOT overwrite threads.json, append messages, or emit spool events
        meta = self.read_thread("t001")["meta"]
        self.assertEqual(meta["run_id"], "run-new")
        self.assertEqual(meta["run_state"], "working")
        self.assertEqual(self.read_spool_events(), [])
        self.assertEqual(
            thread_store.read_thread_messages("t001", data_path=self.threads_file, threads_dir=self.threads_dir, scope="all"),
            [],
        )

    def install_acp(self):
        with open(self.fake_agy, "w", encoding="utf-8") as fh:
            fh.write(r'''#!/usr/bin/env python3
import json, os, sys
if sys.argv[1:] == ["--version"]:
    print("1.5.28")
    sys.exit(0)
with open(os.environ["FAKE_AGY_LOG"], "a") as log:
    print(json.dumps(sys.argv[1:]), file=log)
assert sys.argv[1] == "acp"
sid = os.environ.get("FAKE_ACP_SID", "5aa48210-b51b-46ec-bb76-236a622f6305")
pending = None
resumed = False
def emit(**msg):
    print(json.dumps({"jsonrpc":"2.0", **msg}), flush=True)
def stop(text, body):
    import socket
    from pathlib import Path
    path = Path(os.environ["AGY_HOME"], "brain", sid, ".system_generated", "logs", "transcript_full.jsonl")
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("a") as out:
        for index, value in enumerate(inputs):
            print(json.dumps(dict(step_index=index, type="USER_INPUT", source="USER_EXPLICIT",
                                  status="DONE", content=value)), file=out)
        print(json.dumps(dict(step_index=len(inputs), type="PLANNER_RESPONSE", source="MODEL",
                              status="DONE", content=body)), file=out)
    if "FAKE_ACP_HOOK" in os.environ:
        import subprocess
        for owner in ("foreign", sid):
            event = dict(hookEventName="Stop", conversationId=owner, rootConversationId=owner,
                         terminationReason="NO_TOOL_CALL", continuationActive=False,
                         fullyIdle=True, lastUserInput="")
            subprocess.run([sys.executable, os.environ["FAKE_ACP_HOOK"]], input=json.dumps(event),
                           text=True, stdout=subprocess.PIPE, check=True)
        return
    with socket.socket(socket.AF_UNIX) as sock:
        sock.connect(os.environ["HERDR_AGY_STOP"])
        sock.sendall((json.dumps(dict(stop=sid, idle=True, text=text))+"\n").encode())
        sock.recv(1)

inputs = []
for line in sys.stdin:
    req = json.loads(line)
    method, params = req["method"], req["params"]
    result = {}
    if method == "initialize":
        result = {"agentCapabilities": {"sessionCapabilities": {"resume": {}}}}
    elif method == "session/new":
        result = {"sessionId": sid}
    elif method == "session/resume":
        assert params["sessionId"] == sid
        resumed = True
    elif method == "session/prompt":
        assert params["sessionId"] == sid
        text = params["prompt"][0]["text"]
        inputs.append(text)
        if text == "end-only":
            emit(id=req["id"], result={"stopReason":"end_turn"})
            continue
        if text.startswith("empty-echo-"):
            if text == "empty-echo-rewritten":
                inputs[-1] = "unrelated"
            stop(text, "answer-" + sid)
            emit(id=req["id"], result={"stopReason":"end_turn"})
            continue
        if text.startswith("board-"):
            stop(text.replace("A  B", "A B"), "board-answer")
            emit(id=req["id"], result={"stopReason":"end_turn"})
            continue
        if text == "long-stream":
            for chunk in ("首", "长" * 80000, "尾"):
                emit(method="session/update", params={"sessionId":sid, "update":{
                    "sessionUpdate":"agent_message_chunk", "content":{"type":"text","text":chunk}}})
            stop(text, "首" + "长"*80000 + "尾")
            for _ in range(2):
                emit(id=req["id"], result={"stopReason":"end_turn"})
            continue
        if text.startswith("silent-"):
            from pathlib import Path
            path = Path(os.environ["AGY_HOME"], "brain", sid, ".system_generated", "logs",
                        "transcript_full.jsonl")
            path.parent.mkdir(parents=True, exist_ok=True)
            if text == "silent-new":
                # Delayed idle Stop for the old turn, before the steer reaches disk.
                import socket
                with socket.socket(socket.AF_UNIX) as sock:
                    sock.connect(os.environ["HERDR_AGY_STOP"])
                    sock.sendall((json.dumps(dict(stop=sid, idle=True))+"\n").encode())
                    sock.recv(1)
                import time
                time.sleep(0.1)
            step = 764 if pending else 605
            with path.open("a") as out:
                print(json.dumps(dict(step_index=step, type="USER_INPUT", source="USER_EXPLICIT",
                                      status="DONE", content="<USER_REQUEST>\n" + text + "\n</USER_REQUEST>")), file=out)
                print(json.dumps(dict(step_index=765 if pending else 763, type="PLANNER_RESPONSE",
                                      source="MODEL", status="DONE", content=text * 10000,
                                      tool_calls=[{}] if text == "silent-tool" else [])), file=out)
            if pending:
                emit(id=pending, result={"stopReason":"end_turn"})
                emit(id=pending, result={"stopReason":"end_turn"})
            pending = req["id"]
            import socket
            if text not in ("silent-cancel", "silent-old"):
                for _ in range(2):
                    with socket.socket(socket.AF_UNIX) as sock:
                        sock.connect(os.environ["HERDR_AGY_STOP"])
                        sock.sendall((json.dumps(dict(stop=sid, idle=text != "silent-background", text=text))+"\n").encode())
            if text == "silent-tool":
                sys.exit(1)
            emit(method="session/update", params={"sessionId":sid, "update":{"sessionUpdate":"usage_update"}})
            continue
        if text == "disconnect":
            sys.exit(1)
        if not resumed and not pending:
            pending = req["id"]
            continue
        result = {"stopReason": "end_turn"}
        if not resumed:
            stale = {"sessionUpdate":"agent_message_chunk", "content":{"type":"text","text":"stale"}}
            emit(method="session/update", params={"sessionId": sid, "update": stale})
            emit(id=pending, result=result)
            emit(id=pending, result=result)
            emit(method="session/update", params={"sessionId": "foreign", "update": stale})
        update = {"sessionUpdate": "agent_message_chunk",
                  "content": {"type": "text", "text": ("resume " if resumed else "steer ") + text}}
        emit(method="session/update", params={"sessionId": sid, "update": update})
        stop(text, update["content"]["text"])
    emit(id=req["id"], result=result)
''')

    def start_test_acp(self, text):
        self.install_acp()
        self.seed_working_thread()
        self.write_scenario(self.make_spec(use_acp=True, prompt=text))
        code = ("import sys; from lib import agy_worker as w; "
                "sys.exit(w.run_worker_from_spec(sys.argv[1]))")
        proc = subprocess.Popen([sys.executable, "-c", code, self.scenario_path], cwd=REPO_ROOT)

        def cleanup():
            if proc.poll() is None:
                proc.kill()
                proc.wait()

        self.addCleanup(cleanup)
        return proc

    def test_end_turn_alone_cannot_complete(self):
        proc = self.start_test_acp("end-only")
        self.assertEqual(proc.wait(timeout=5), 1)
        self.assertEqual(self.read_thread()["meta"]["last_output_status"], "error")

    def test_acp_stop_echo_preserves_trailing_newline_from_stdin(self):
        proc = self.start_test_acp("board-task\n第二行\n")
        self.assertEqual(proc.wait(timeout=5), 0)
        self.assertEqual(self.read_thread()["meta"]["run_state"], "idle")
        events = self.read_spool_events()
        self.assertEqual(len(events), 1)
        self.assertEqual(events[0]["kind"], "auto")
        msgs = thread_store.read_thread_messages("t001", data_path=self.threads_file,
                                                 threads_dir=self.threads_dir, scope="all")
        self.assertEqual([(m["id"], m["text"]) for m in msgs], [(events[0]["msg_id"], "board-answer")])

    def test_parallel_named_empty_stop_echo_uses_only_own_transcript(self):
        self.install_acp()
        names = ("one", "two", "rewritten")
        self.seed_working_thread(extra_meta={"workers": {
            name: dict(run_id=name, run_state="working", kind="agy") for name in names}})
        procs = []
        for name in names:
            prompt = "empty-echo-" + name
            if name != "rewritten":
                prompt += "\n「多段派单」\n\n" + "任务" * 800 + "\n"
            spec = self.make_spec(tid="t001-" + name, run_id=name, use_acp=True, prompt=prompt)
            path = os.path.join(self.root, name + ".json")
            with open(path, "w") as file:
                json.dump(spec, file)
            env = dict(os.environ, FAKE_ACP_SID=name,
                       FAKE_ACP_HOOK=os.path.join(REPO_ROOT, "scripts", "agy-stop.py"))
            procs.append(subprocess.Popen([sys.executable, agy_worker.__file__, "--spec", path], env=env))
        self.assertEqual([p.wait(timeout=10) for p in procs], [0, 0, 0])
        events = self.read_spool_events()
        self.assertCountEqual([(e["tid"], e["worker_name"], e["kind"]) for e in events],
                              [("t001", "one", "auto"), ("t001", "two", "auto"), ("t001", "rewritten", "auto")])
        msgs = thread_store.read_thread_messages("t001", data_path=self.threads_file,
                                                 threads_dir=self.threads_dir, scope="all")
        self.assertEqual(len(msgs), 3)
        for msg in msgs:
            name = msg["meta"]["worker_name"]
            self.assertEqual(msg["text"], "answer-" + name)
            self.assertEqual(msg["meta"]["session_id"], name)

    def test_acp_stop_ignores_inner_whitespace_changes(self):
        proc = self.start_test_acp("board-A  B\n")
        self.assertEqual(proc.wait(timeout=5), 0)
        self.assertEqual([e["kind"] for e in self.read_spool_events()], ["auto"])

    def test_acp_stream_long_chunks_duplicate_end(self):
        proc = self.start_test_acp("long-stream")
        self.assertEqual(proc.wait(timeout=5), 0)
        self.assertEqual(len(self.read_spool_events()), 1)
        msgs = thread_store.read_thread_messages("t001", data_path=self.threads_file,
                                                 threads_dir=self.threads_dir, scope="all")
        self.assertEqual([m["text"] for m in msgs], ["首" + "长" * 80000 + "尾"])

    def test_acp_silent_long_answer(self):
        proc = self.start_test_acp("silent-正文")
        self.assertEqual(proc.wait(timeout=5), 0)
        self.assertEqual(self.read_thread()["meta"]["run_state"], "idle")
        self.assertEqual(len(self.read_spool_events()), 1)
        msgs = thread_store.read_thread_messages("t001", data_path=self.threads_file,
                                                 threads_dir=self.threads_dir, scope="all")
        self.assertEqual([m["text"] for m in msgs], ["silent-正文" * 10000])

    def test_acp_silent_steer_only_latest_once(self):
        proc = self.start_test_acp("silent-old")
        self.assertTrue(wait_until(lambda: (agy_worker.read_worker_state("t001", self.threads_dir)
                                            or {}).get("steer_socket")))
        state = agy_worker.read_worker_state("t001", self.threads_dir)
        agy_worker.agy_acp.steer(state, state["run_id"], "silent-new")
        self.assertEqual(proc.wait(timeout=5), 0)
        self.assertEqual(len(self.read_spool_events()), 1)
        msgs = thread_store.read_thread_messages("t001", data_path=self.threads_file,
                                                 threads_dir=self.threads_dir, scope="all")
        self.assertEqual([m["text"] for m in msgs], ["silent-new", "silent-new" * 10000])

    def test_acp_silent_unfinished_fails_once(self):
        proc = self.start_test_acp("silent-tool")
        self.assertEqual(proc.wait(timeout=5), 1)
        self.assertEqual(self.read_thread()["meta"]["run_state"], "idle")
        self.assertEqual(self.read_thread()["meta"]["last_output_status"], "error")
        self.assertEqual(len(self.read_spool_events()), 1)
        self.assertEqual([args[0] for args in self.read_invocations()], ["acp"])

    def test_background_stop_is_progress_only(self):
        proc = self.start_test_acp("silent-background")
        self.assertTrue(wait_until(lambda: self.read_thread()["meta"].get("agy_progress")))
        meta = self.read_thread()["meta"]
        self.assertEqual(meta["run_state"], "working")
        self.assertIsNone(proc.poll())
        self.assertEqual(self.read_spool_events(), [])
        self.assertIn("silent-background", agy_worker.format_peek_output("t001", self.threads_dir, meta=meta))
        proc.terminate()
        self.assertEqual(proc.wait(timeout=5), 0)
        self.assertEqual(self.read_spool_events(), [])
        self.assertNotIn("agy_progress", self.read_thread()["meta"])

    def test_acp_cancel_before_recovery(self):
        proc = self.start_test_acp("silent-cancel")
        path = agy_worker.agy_acp._Transcript("5aa48210-b51b-46ec-bb76-236a622f6305").path
        self.assertTrue(wait_until(lambda: path.exists() and path.stat().st_size > 0))
        proc.terminate()
        self.assertEqual(proc.wait(timeout=5), 0)
        self.assertEqual(self.read_thread()["meta"]["run_state"], "ended")
        self.assertEqual(self.read_spool_events(), [])

    def test_acp_recovery_requires_new_turn_and_complete_tail(self):
        acp = agy_worker.agy_acp
        path = acp._Transcript("local").path
        path.parent.mkdir(parents=True)
        user = dict(type="USER_INPUT", source="USER_EXPLICIT", status="DONE", content="same")
        answer = dict(type="PLANNER_RESPONSE", source="MODEL", status="DONE", content="answer")

        def append(index, row):
            with path.open("a") as out:
                print(json.dumps(dict(row, step_index=index)), file=out)

        append(1, user)
        append(2, answer)
        transcript = acp._Transcript("local")
        append(3, answer)
        self.assertIsNone(transcript.answer())
        append(4, dict(user, content=""))
        append(5, answer)
        self.assertEqual(transcript.answer(), (5, "answer"))
        with path.open("a") as out:
            out.write("{")
        self.assertIsNone(transcript.answer())

    def test_acp_disconnect_after_resume_prompt_never_replays_task(self):
        self.install_acp()
        self.seed_working_thread()
        spec = self.make_spec(use_acp=True, resume_sid="5aa48210-b51b-46ec-bb76-236a622f6305",
                              allow_resume_fallback=True, prompt="disconnect")
        with open(self.scenario_path, "w") as fh:
            json.dump(spec, fh)
        result = subprocess.run([sys.executable, agy_worker.__file__, "--spec", self.scenario_path],
                                capture_output=True, timeout=10)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertEqual(len(self.read_spool_events()), 1)
        state = agy_worker.read_worker_state("t001", self.threads_dir)
        self.assertEqual(state["status"], "error")
        self.assertNotIn("steer_socket", state)
        self.assertEqual([args[0] for args in self.read_invocations()], ["acp"])

    def test_acp_live_correction_and_idle_resume(self):
        self.install_acp()

        def team(*args):
            return subprocess.run([sys.executable, os.path.join(REPO_ROOT, "bin", "team"), *args],
                                  capture_output=True, text=True, timeout=10)

        thread_store.write_store_atomic_unlocked(self.threads_file, {
            "version": 2, "next_id": 2,
            "threads": [{"id": "t001", "title": "ACP", "working": False, "done": False, "meta": {}}],
        })
        start = team("run", "t001", "--cwd", self.proj, "--kind", "agy", "--prompt", "initial")
        self.assertEqual(start.returncode, 0, start.stderr)
        try:
            state = agy_worker.read_worker_state("t001", self.threads_dir)
            path = state["steer_socket"]
            self.assertEqual(os.stat(os.path.dirname(path)).st_mode & 0o077, 0)
            with self.assertRaises(ValueError):
                agy_worker.agy_acp.steer(dict(state, run_id="stale"), "stale", "rejected")
            config = os.path.join(self.ws, "super.json")
            with open(config, "w") as fh:
                json.dump({"disabled_kinds": ["agy"]}, fh)
            with self.assertRaises(ValueError):
                agy_worker.agy_acp.steer(state, state["run_id"], "disabled")
            os.unlink(config)
            correction = team("say", "t001", "纠偏")
            self.assertEqual(correction.returncode, 0, correction.stderr)
            self.assertIn("ACP", correction.stdout)
            self.assertTrue(wait_until(lambda: len(self.read_spool_events()) == 1))
            self.assertFalse(os.path.exists(path))
            self.assertEqual(self.read_thread()["meta"]["run_id"], state["run_id"])
            followup = team("say", "t001", "next")
            self.assertEqual(followup.returncode, 0, followup.stderr)
            self.assertTrue(wait_until(lambda: len(self.read_spool_events()) == 2))
            msgs = thread_store.read_thread_messages("t001", data_path=self.threads_file,
                                                     threads_dir=self.threads_dir, scope="all")
            self.assertEqual([m["text"] for m in msgs], ["initial", "纠偏", "steer 纠偏", "next", "resume next"])
            self.assertEqual(msgs[1]["meta"]["delivery"], "steer")
        finally:
            team("close", "t001")

    def test_end_to_end_team_cli_run_say_peek_close_with_real_agy_worker_subprocess(self):
        """Full vertical integration via real `bin/team` CLI subprocess (even with zero `herdr`)."""
        team_bin = os.path.join(REPO_ROOT, "bin", "team")

        def run_team(*args):
            return subprocess.run(
                [sys.executable, team_bin, *args],
                capture_output=True,
                text=True,
            )

        # Seed fresh thread on board
        thread_store.write_store_atomic_unlocked(
            self.threads_file,
            {
                "version": 2,
                "next_id": 2,
                "threads": [
                    {
                        "id": "t001",
                        "title": "端到端验证",
                        "working": False,
                        "done": False,
                        "source": "本地",
                        "summary": "",
                        "draft": "",
                        "reports": [],
                        "created_at": "2026-12-01T10:00:00+08:00",
                        "updated_at": "2026-12-01T10:00:00+08:00",
                        "meta": {},
                    }
                ],
            },
        )

        # Turn 1: `team run` (fresh)
        cid1 = str(uuid.uuid4())
        self.write_scenario({"mode": "success", "conversation_id": cid1, "response": "首轮完成"})
        r1 = run_team("run", "t001", "--cwd", self.proj, "--kind", "agy", "--prompt", "检查健康状态")
        self.assertEqual(r1.returncode, 0, r1.stderr)
        self.assertIn(f"t001 已启动（agy/deep · gemini-2.5-pro · sid {cid1[:8]}", r1.stdout)
        self.assertTrue(wait_until(lambda: self.read_thread("t001")["meta"].get("run_state") == "idle"))

        # Turn 2: `team say` (resumes cid1 with pure followup text)
        self.write_scenario({"mode": "success", "response": "第二轮追问完成"})
        r2 = run_team("say", "t001", "再确认一下边界")
        self.assertEqual(r2.returncode, 0, r2.stderr)
        self.assertIn("已投递给 t001（agy-headless · pid=", r2.stdout)
        self.assertTrue(wait_until(lambda: len(self.read_spool_events()) == 2))
        self.assertTrue(wait_until(lambda: self.read_thread("t001")["meta"].get("run_state") == "idle"))

        # `team peek` reads headless progress without needing herdr
        r_pk = run_team("peek", "t001", "--lines", "15")
        self.assertEqual(r_pk.returncode, 0, r_pk.stderr)
        self.assertIn("[t001 · agy-headless]", r_pk.stdout)
        self.assertIn("result status=SUCCESS", r_pk.stdout)

        # Verify 2 invocations: Turn 1 has Turn 1 header + no --resume; Turn 2 has --resume cid1 + pure followup
        invocations = self.read_invocations()
        self.assertEqual(len(invocations), 2)
        self.assertNotIn("--resume", invocations[0]["argv"])
        self.assertEqual(invocations[0]["argv"][-1], "t001: 检查健康状态")
        self.assertIn("--resume", invocations[1]["argv"])
        self.assertEqual(invocations[1]["argv"][invocations[1]["argv"].index("--resume") + 1], cid1)
        self.assertEqual(invocations[1]["argv"][-1], "再确认一下边界")

        # Verify full 4-role chronological log in messages.json: s2t -> t2s -> s2t -> t2s
        msgs = thread_store.read_thread_messages("t001", data_path=self.threads_file, threads_dir=self.threads_dir, scope="all")
        self.assertEqual(
            [(m["role"], m["text"]) for m in msgs],
            [
                ("super_to_thread", "检查健康状态"),
                ("thread_to_super", "首轮完成"),
                ("super_to_thread", "再确认一下边界"),
                ("thread_to_super", "第二轮追问完成"),
            ],
        )
        self.assertEqual(msgs[0]["meta"]["action"], "run")
        self.assertFalse(msgs[0]["meta"]["resume"])
        self.assertEqual(msgs[2]["meta"]["action"], "say")
        self.assertTrue(msgs[2]["meta"]["resume"])
        self.assertEqual(msgs[2]["meta"]["session_id"], cid1)

        # Turn 3: hanging turn cancelled cleanly by `team close t001` (no extra spool event!)
        ready_file = os.path.join(self.root, "e2e-hang.ready")
        self.write_scenario({"mode": "hang_for_cancel", "conversation_id": cid1, "ready_file": ready_file})
        r3 = run_team("say", "t001", "启动长任务")
        self.assertEqual(r3.returncode, 0, r3.stderr)
        self.assertTrue(wait_until(lambda: os.path.exists(ready_file)))

        r_close = run_team("close", "t001")
        self.assertEqual(r_close.returncode, 0, r_close.stderr)
        self.assertIn("已停止", r_close.stdout)
        self.assertEqual(self.read_thread("t001")["meta"]["run_state"], "ended")
        self.assertEqual(len(self.read_spool_events()), 2)  # suppressed on cancel!

    def test_headless_launch_rejects_unknown_or_disabled_before_spawn(self):
        with open(os.path.join(os.path.dirname(self.threads_dir), "super.json"), "w") as f:
            json.dump({"disabled_kinds": ["codex"]}, f)
        for kind in ("retired", "codex", "claude"):
            with self.assertRaises(ValueError):
                agy_worker.start_detached_worker({"cli_kind": kind, "threads_dir": self.threads_dir})

    def test_codex_headless_worker_cmd_and_run_lifecycle(self):
        cmd = agy_worker.build_codex_exec_cmd(
            "check status",
            codex_bin="/usr/bin/codex",
            model="gpt-6.3-astra",
            resume_sid="11111111-2222-7777-8888-555555555555",
        )
        self.assertEqual(
            cmd,
            [
                "/usr/bin/codex", "exec", "--json", "--skip-git-repo-check",
                "--dangerously-bypass-approvals-and-sandbox", "-m", "gpt-6.3-astra",
                "resume", "11111111-2222-7777-8888-555555555555",
                "--", "check status",
            ],
        )
        fresh_cmd = agy_worker.build_codex_exec_cmd("fresh task", codex_bin="codex", model="gpt-6.3-astra")
        self.assertNotIn("resume", fresh_cmd)
        self.assertEqual(fresh_cmd[-2:], ["--", "fresh task"])

        fake_codex = os.path.join(self.root, "fake-codex.py")
        sid = "99999999-8888-7777-6666-555555555555"
        with open(fake_codex, "w", encoding="utf-8") as fh:
            fh.write(
                "#!/usr/bin/env python3\n"
                "import json, sys\n"
                f"print(json.dumps({{'type': 'thread.started', 'thread_id': '{sid}'}}), flush=True)\n"
                "print(json.dumps({'type': 'turn.started'}), flush=True)\n"
                "print(json.dumps({'type': 'item.started', 'item': {'id': 'i1', 'type': 'command_execution', 'command': 'echo hi'}}), flush=True)\n"
                "print(json.dumps({'type': 'item.completed', 'item': {'id': 'i1', 'type': 'command_execution', 'command': 'echo hi', 'exit_code': 0, 'status': 'completed'}}), flush=True)\n"
                "print(json.dumps({'type': 'item.completed', 'item': {'id': 'i2', 'type': 'agent_message', 'text': 'Codex worker 完成'}}), flush=True)\n"
                "print(json.dumps({'type': 'turn.completed', 'usage': {'input_tokens': 100, 'output_tokens': 12}}), flush=True)\n"
            )
        os.chmod(fake_codex, 0o755)

        spec_path = os.path.join(self.threads_dir, "t001.d", "codex-run.json")
        os.makedirs(os.path.dirname(spec_path), exist_ok=True)
        with open(spec_path, "w", encoding="utf-8") as fh:
            json.dump(
                {
                    "tid": "t001",
                    "run_id": "run-codex-1",
                    "action": "run",
                    "cli_kind": "codex",
                    "threads_file": self.threads_file,
                    "threads_dir": self.threads_dir,
                    "events_dir": self.events_dir,
                    "cwd": self.root,
                    "pane_cwd": self.root,
                    "machine": "local",
                    "level": "deep",
                    "model": "gpt-6.3-astra",
                    "effort": "",
                    "codex_bin": fake_codex,
                    "resume_sid": "",
                    "allow_resume_fallback": False,
                    "prompt": "跑一下检查",
                    "fallback_prompt": "跑一下检查",
                },
                fh,
            )

        self.seed_working_thread("t001", run_id="run-codex-1", extra_meta={"runner": "codex-headless"})
        rc = agy_worker.run_worker_from_spec(spec_path)
        self.assertEqual(rc, 0)

        th = self.read_thread("t001")
        self.assertEqual(th["meta"]["run_state"], "idle")
        self.assertEqual(th["meta"]["session_id"], sid)
        self.assertEqual(th["meta"]["session_kind"], "codex")
        self.assertEqual(th["meta"]["runner"], "codex-headless")

        spools = self.read_spool_events()
        self.assertEqual(len(spools), 1)
        self.assertEqual(spools[0]["source"], "codex-headless")
        self.assertIn("Codex worker 完成", spools[0]["body_short"])

        peek_out = agy_worker.format_peek_output("t001", self.threads_dir, meta=th["meta"])
        self.assertIn("[t001 · codex-headless]", peek_out)
        self.assertIn("TOOL START bash", peek_out)
        self.assertIn("echo hi", peek_out)


if __name__ == "__main__":
    unittest.main()

#!/usr/bin/env python3
"""Unit tests for lib/proc_compat.py covering both Linux /proc and macOS ps/lsof/pgrep branches."""

from __future__ import annotations

import datetime
import os
import subprocess
import sys
import tempfile
import unittest

REPO_ROOT = os.path.dirname(os.path.dirname(os.path.realpath(__file__)))
if REPO_ROOT not in sys.path:
    sys.path.insert(0, REPO_ROOT)

from lib import proc_compat


class TestProcCompat(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()

    def tearDown(self):
        self.tmp.cleanup()

    def test_platform_helpers_and_pid_alive(self):
        self.assertTrue(proc_compat.is_darwin("darwin"))
        self.assertFalse(proc_compat.is_darwin("linux"))
        self.assertTrue(proc_compat.is_linux("linux"))
        self.assertTrue(proc_compat.is_linux("linux2"))
        self.assertFalse(proc_compat.is_linux("darwin"))

        self.assertTrue(proc_compat.pid_alive(os.getpid()))
        self.assertFalse(proc_compat.pid_alive(None))
        self.assertFalse(proc_compat.pid_alive(-5))
        self.assertFalse(proc_compat.pid_alive("not-a-pid"))
        self.assertFalse(proc_compat.pid_alive(99999999))

    def test_list_open_files_linux_proc(self):
        proc_root = os.path.join(self.tmp.name, "proc")
        fd_dir = os.path.join(proc_root, "4242", "fd")
        os.makedirs(fd_dir, exist_ok=True)
        os.symlink("/home/alice/.gemini/antigravity-cli/presence/abc.lock", os.path.join(fd_dir, "3"))
        os.symlink("/home/alice/.gemini/antigravity-cli/log/cli-1.log", os.path.join(fd_dir, "4"))

        files = proc_compat.list_open_files(4242, platform="linux", proc_root=proc_root)
        self.assertEqual(
            sorted(files),
            [
                "/home/alice/.gemini/antigravity-cli/log/cli-1.log",
                "/home/alice/.gemini/antigravity-cli/presence/abc.lock",
            ],
        )
        self.assertEqual(proc_compat.list_open_files(9999, platform="linux", proc_root=proc_root), [])

    def test_list_open_files_darwin_lsof_and_errors(self):
        seen_cmds = []

        def fake_runner(cmd, **kwargs):
            seen_cmds.append(cmd)
            stdout = "p5150\nn/Users/alice/.gemini/antigravity-cli/presence/11111111-1111-4111-8111-111111111111.lock\nf4\nn/Users/alice/log/cli-2.log\n"
            return subprocess.CompletedProcess(cmd, 0, stdout=stdout, stderr="")

        files = proc_compat.list_open_files(5150, platform="darwin", runner=fake_runner)
        self.assertEqual(seen_cmds, [["lsof", "-Fn", "-p", "5150"]])
        self.assertEqual(
            files,
            [
                "/Users/alice/.gemini/antigravity-cli/presence/11111111-1111-4111-8111-111111111111.lock",
                "/Users/alice/log/cli-2.log",
            ],
        )

        def missing_lsof(cmd, **kwargs):
            raise FileNotFoundError("lsof")

        self.assertEqual(proc_compat.list_open_files(5150, platform="darwin", runner=missing_lsof), [])

        def fail_lsof(cmd, **kwargs):
            return subprocess.CompletedProcess(cmd, 1, stdout="", stderr="no such pid")

        self.assertEqual(proc_compat.list_open_files(5150, platform="darwin", runner=fail_lsof), [])

    def test_proc_start_time_and_identity_linux(self):
        proc_root = os.path.join(self.tmp.name, "proc")
        os.makedirs(os.path.join(proc_root, "777"), exist_ok=True)
        # Field 20 after ") " is starttime (index 19 in 0-based split after ") ").
        # Include spaces and parentheses inside comm to verify rindex(")") parsing.
        fields_after_comm = ["S"] + ["0"] * 18 + ["12345", "999"]
        with open(os.path.join(proc_root, "777", "stat"), "w", encoding="utf-8") as fh:
            fh.write(f"777 (my (weird) proc) {' '.join(fields_after_comm)}\n")
        with open(os.path.join(proc_root, "stat"), "w", encoding="utf-8") as fh:
            fh.write("cpu 1 2 3\nbtime 1700000000\nprocesses 42\n")

        start = proc_compat.proc_start_time(777, platform="linux", proc_root=proc_root, clk_tck=100)
        self.assertAlmostEqual(start, 1700000123.45, places=2)
        tok1 = proc_compat.proc_identity_token(777, platform="linux", proc_root=proc_root)
        self.assertEqual(tok1, "linux:777:12345")

        # PID reuse produces a different token
        fields_after_comm[19] = "99999"
        with open(os.path.join(proc_root, "777", "stat"), "w", encoding="utf-8") as fh:
            fh.write(f"777 (other) {' '.join(fields_after_comm)}\n")
        tok2 = proc_compat.proc_identity_token(777, platform="linux", proc_root=proc_root)
        self.assertEqual(tok2, "linux:777:99999")
        self.assertNotEqual(tok1, tok2)
        self.assertIsNone(proc_compat.proc_identity_token(888, platform="linux", proc_root=proc_root))

    def test_proc_start_time_and_identity_darwin(self):
        captured_envs = []

        def make_ps_runner(lstart_out, rc=0):
            def _run(cmd, **kwargs):
                captured_envs.append(kwargs.get("env") or {})
                return subprocess.CompletedProcess(cmd, rc, stdout=lstart_out, stderr="")
            return _run

        # Single-digit day with extra space (typical macOS `ps -o lstart=`)
        runner1 = make_ps_runner("  Thu Dec  3 08:15:30 2026\n")
        start1 = proc_compat.proc_start_time(321, platform="darwin", runner=runner1)
        expected1 = datetime.datetime(2026, 12, 3, 8, 15, 30).timestamp()
        self.assertAlmostEqual(start1, expected1, places=1)
        self.assertEqual(captured_envs[-1].get("LC_ALL"), "C")

        tok1 = proc_compat.proc_identity_token(321, platform="darwin", runner=runner1)
        self.assertEqual(tok1, "darwin:321:Thu Dec 3 08:15:30 2026")

        # PID reuse at a different lstart produces a distinct identity token
        runner2 = make_ps_runner("Mon Dec 14 23:59:59 2026\n")
        tok2 = proc_compat.proc_identity_token(321, platform="darwin", runner=runner2)
        self.assertEqual(tok2, "darwin:321:Mon Dec 14 23:59:59 2026")
        self.assertNotEqual(tok1, tok2)

        # Missing process returns None
        runner_dead = make_ps_runner("", rc=1)
        self.assertIsNone(proc_compat.proc_start_time(321, platform="darwin", runner=runner_dead))
        self.assertIsNone(proc_compat.proc_identity_token(321, platform="darwin", runner=runner_dead))

    def test_find_pids_by_pattern_and_service_hint(self):
        def fake_pgrep(cmd, **kwargs):
            return subprocess.CompletedProcess(cmd, 0, stdout="400\n120\n400\nbad\n", stderr="")

        self.assertEqual(proc_compat.find_pids_by_pattern("super-trajectory-sync", runner=fake_pgrep), [120, 400])
        self.assertEqual(
            proc_compat.service_status_hint("super-trajectory-sync", platform="linux"),
            "systemctl --user status super-trajectory-sync",
        )
        self.assertEqual(
            proc_compat.service_status_hint("super-trajectory-sync", platform="darwin"),
            "launchctl list | grep super-trajectory-sync",
        )


if __name__ == "__main__":
    unittest.main()

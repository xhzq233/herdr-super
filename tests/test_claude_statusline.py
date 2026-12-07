#!/usr/bin/env python3
"""Unit tests for scripts/claude-statusline.js."""

from __future__ import annotations

import json
import os
import shutil
import stat
import subprocess
import tempfile
import unittest

REPO_ROOT = os.path.dirname(os.path.dirname(os.path.realpath(__file__)))
SCRIPT = os.path.join(REPO_ROOT, "scripts", "claude-statusline.js")
NODE_BIN = shutil.which("node")


def expected_status_line(payload):
    """Pure Python equivalent of the original statusline formatting."""
    model = payload.get("model") if isinstance(payload.get("model"), dict) else {}
    display_name = model.get("display_name")
    name_str = "null" if display_name is None else str(display_name)
    cw = payload.get("context_window") if isinstance(payload.get("context_window"), dict) else {}
    raw_used = cw.get("used_percentage")
    used = 0 if (raw_used is None or raw_used is False) else raw_used
    raw_size = cw.get("context_window_size")
    size_str = "null" if raw_size is None else str(raw_size)
    return f"[{name_str}] {used}% of {size_str}\n"


@unittest.skipUnless(NODE_BIN, "node binary not found in PATH")
class TestClaudeStatusline(unittest.TestCase):
    def run_script(self, payload, env_extra=None):
        env = os.environ.copy()
        env.pop("CLAUDE_STATUSLINE_FILE", None)
        env.pop("SUPER_HOME", None)
        env.pop("SUPER_DIR", None)
        if env_extra:
            env.update(env_extra)
        return subprocess.run(
            [NODE_BIN, SCRIPT],
            input=payload if isinstance(payload, str) else json.dumps(payload),
            capture_output=True,
            text=True,
            env=env,
            timeout=10,
            check=False,
        )

    def test_stdout_formatting_parity(self):
        cases = [
            {
                "model": {"id": "claude-opus-4-5", "display_name": "Opus 4.5"},
                "context_window": {"used_percentage": 23, "context_window_size": 1000000},
            },
            {
                "model": {"display_name": "Sonnet 4.5"},
                "context_window": {"used_percentage": None, "context_window_size": 200000},
            },
            {
                "model": {"display_name": "Haiku 4.5"},
                "context_window": {"used_percentage": 0, "context_window_size": 400000},
            },
            {},
        ]
        with tempfile.TemporaryDirectory() as td:
            target = os.path.join(td, "claude-statusline.json")
            for payload in cases:
                expected = expected_status_line(payload)
                proc = self.run_script(payload, {"CLAUDE_STATUSLINE_FILE": target})
                self.assertEqual(proc.returncode, 0, proc.stderr)
                self.assertEqual(proc.stdout, expected)
            # None of the cases had rate_limits, so no snapshot file should be written.
            self.assertFalse(os.path.exists(target))

    def test_rate_limits_snapshot_whitelist_mode_and_conversions(self):
        payload = {
            "session_id": "secret-session-id",
            "email": "private@example.com",
            "oauth_token": "sk-ant-oat01-super-secret",
            "cwd": "/home/alice/super",
            "model": {"id": "claude-opus-4-5", "display_name": "Opus 4.5"},
            "context_window": {"used_percentage": 31.5, "context_window_size": 1000000},
            "rate_limits": {
                "five_hour": {
                    "used_percentage": 19.6,
                    "resets_at": 1795892400,  # Unix epoch seconds
                },
                "seven_day": {
                    "used_percentage": 40,
                    "resets_at": 1796277600000,  # Unix epoch milliseconds
                },
                "spend_limit": {
                    "used_percentage": 12,
                    "resets_at": 1796277600,
                    "used_usd": 42,
                },
            },
        }
        with tempfile.TemporaryDirectory() as td:
            target = os.path.join(td, "state", "claude-statusline.json")
            proc = self.run_script(payload, {"CLAUDE_STATUSLINE_FILE": target})
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertEqual(proc.stdout, "[Opus 4.5] 31.5% of 1000000\n")

            self.assertTrue(os.path.isfile(target))
            mode = stat.S_IMODE(os.stat(target).st_mode)
            self.assertEqual(mode, 0o600)

            with open(target, encoding="utf-8") as fh:
                raw = fh.read()
            for leaked in ("secret-session", "private@example.com", "sk-ant-", "spend_limit", "used_usd", "/home/"):
                self.assertNotIn(leaked, raw)

            snap = json.loads(raw)
            self.assertEqual(
                set(snap.keys()),
                {"five_hour_pct", "five_hour_reset_ms", "seven_day_pct", "seven_day_reset_ms", "updated_at"},
            )
            self.assertEqual(snap["five_hour_pct"], 80)  # round(100 - 19.6)
            self.assertEqual(snap["five_hour_reset_ms"], 1795892400 * 1000)
            self.assertEqual(snap["seven_day_pct"], 60)  # round(100 - 40)
            self.assertEqual(snap["seven_day_reset_ms"], 1796277600000)
            self.assertTrue(snap["updated_at"].endswith("Z"))
            self.assertEqual(os.listdir(os.path.dirname(target)), ["claude-statusline.json"])

            # Subsequent call without rate_limits must not clobber existing snapshot.
            proc2 = self.run_script(
                {"model": {"display_name": "Opus 4.5"}, "context_window": {"used_percentage": 0, "context_window_size": 1000000}},
                {"CLAUDE_STATUSLINE_FILE": target},
            )
            self.assertEqual(proc2.returncode, 0)
            with open(target, encoding="utf-8") as fh:
                self.assertEqual(json.loads(fh.read())["five_hour_pct"], 80)

    def test_super_home_default_target_path(self):
        payload = {
            "model": {"display_name": "Opus 4.5"},
            "context_window": {"used_percentage": 10, "context_window_size": 200000},
            "rate_limits": {"five_hour": {"used_percentage": 20, "resets_at": "2026-11-28T19:00:00Z"}},
        }
        with tempfile.TemporaryDirectory() as td:
            proc = self.run_script(payload, {"SUPER_HOME": td})
            self.assertEqual(proc.returncode, 0, proc.stderr)
            expected_path = os.path.join(td, "state", "claude-statusline.json")
            self.assertTrue(os.path.isfile(expected_path))
            with open(expected_path, encoding="utf-8") as fh:
                self.assertEqual(json.load(fh)["five_hour_pct"], 80)

    def test_unwritable_target_never_breaks_stdout(self):
        with tempfile.TemporaryDirectory() as td:
            blocker = os.path.join(td, "file-not-dir")
            with open(blocker, "w", encoding="utf-8") as fh:
                fh.write("x")
            bad_target = os.path.join(blocker, "claude-statusline.json")
            payload = {
                "model": {"display_name": "Opus 4.5"},
                "context_window": {"used_percentage": 12, "context_window_size": 1000000},
                "rate_limits": {"five_hour": {"used_percentage": 25, "resets_at": "2026-11-28T19:00:00Z"}},
            }
            proc = self.run_script(payload, {"CLAUDE_STATUSLINE_FILE": bad_target})
            self.assertEqual(proc.returncode, 0)
            self.assertEqual(proc.stdout, "[Opus 4.5] 12% of 1000000\n")


if __name__ == "__main__":
    unittest.main()

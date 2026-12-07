#!/usr/bin/env python3
"""Unit tests for scripts/sanitize-check.py generic security/PII gate."""

from __future__ import annotations

import importlib.util
import io
import json
import os
import subprocess
import sys
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout

REPO_ROOT = os.path.dirname(os.path.dirname(os.path.realpath(__file__)))
SCRIPT_PATH = os.path.join(REPO_ROOT, "scripts", "sanitize-check.py")


def _load_sanitize_module():
    spec = importlib.util.spec_from_file_location("sanitize_check", SCRIPT_PATH)
    assert spec is not None and spec.loader is not None
    mod = importlib.util.module_from_spec(spec)
    sys.modules["sanitize_check"] = mod
    spec.loader.exec_module(mod)
    return mod


sanitize_check = _load_sanitize_module()


def _write_text(root: str, relpath: str, content: str) -> str:
    full = os.path.join(root, relpath)
    os.makedirs(os.path.dirname(full), exist_ok=True)
    with open(full, "w", encoding="utf-8") as f:
        f.write(content)
    return full


class TestSanitizeCheck(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = self.tmp.name
        self.rules = sanitize_check.build_builtin_rules()

    def tearDown(self):
        self.tmp.cleanup()

    def _run_main(self, argv, env=None):
        """Run sanitize_check.main in-process or via subprocess when env overrides are needed."""
        if env is not None:
            merged_env = os.environ.copy()
            merged_env.pop(sanitize_check.PRIVATE_RULES_ENV_VAR, None)
            merged_env.update(env)
            proc = subprocess.run(
                [sys.executable, SCRIPT_PATH, *argv],
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
                env=merged_env,
                check=False,
            )
            return proc.returncode, proc.stdout, proc.stderr

        out_buf = io.StringIO()
        err_buf = io.StringIO()
        prev_env = os.environ.pop(sanitize_check.PRIVATE_RULES_ENV_VAR, None)
        try:
            with redirect_stdout(out_buf), redirect_stderr(err_buf):
                rc = sanitize_check.main(argv)
        finally:
            if prev_env is not None:
                os.environ[sanitize_check.PRIVATE_RULES_ENV_VAR] = prev_env
        return rc, out_buf.getvalue(), err_buf.getvalue()

    def test_script_contains_no_base64_secrets_and_is_self_clean(self):
        with open(SCRIPT_PATH, "r", encoding="utf-8") as f:
            src = f.read()
        self.assertNotIn("base64", src)
        self.assertNotIn("ENCODED_RULES", src)

        hits = sanitize_check.scan_file(SCRIPT_PATH, "scripts/sanitize-check.py", self.rules)
        self.assertEqual(hits, [])

        test_hits = sanitize_check.scan_file(
            os.path.realpath(__file__),
            "tests/test_sanitize_check.py",
            self.rules,
        )
        self.assertEqual(test_hits, [])

    def test_clean_placeholder_content_passes_zero_violations(self):
        clean_lines = [
            "# Clean documentation and test fixtures",
            "home_linux = '/home/alice/super'",
            "home_mac = '/Users/bob/dev/herdr-super'",
            "more_homes = ['/home/charlie', '/home/dev', '/Users/user', '/home/u', '/home/demo']",
            "ci_homes = ['/home/example', '/home/runner', '/home/root', '/home/ubuntu', '/home/admin']",
            "doc_homes = ['/home/yourname', '/home/your-user', '/home/username']",
            "loopback = '127.0.0.1:7682'",
            "wildcard = '0.0.0.0:8080'",
            "rfc5737 = ['192.0.2.1', '198.51.100.10', '203.0.113.254']",
            "private_doc = ['10.0.0.1', '10.0.0.10', '192.168.0.1', '192.168.1.1']",
            "versions = ['v1.2.3.4', 'V9.8.7.6', 'version 1.2.3.4', 'version=\"2.3.4.5\"', '{\"version\": \"3.4.5.6\"}', '1.2.3.4.5']",
            "emails = ['alice@example.com', 'bob@example.org', 'ci@example.net', 'qa@example.test']",
            "more_emails = ['dev@sub.example.com', '12345+alice@users.noreply.github.com']",
            "mock_keys = ['sk-test-secret', 'sk-secret', 'sk-ant-', 'oc_demo_1', 'ghp_short']",
        ]
        _write_text(self.root, "docs/clean.txt", "\n".join(clean_lines) + "\n")

        rc, out, err = self._run_main(["--root", self.root, "--verbose"])
        self.assertEqual(rc, 0, f"expected clean pass, got stdout={out!r} stderr={err!r}")
        self.assertIn("PASS: 0 sanitization violations", out)
        self.assertIn("[verbose] active_rules", out)

    def test_builtin_rules_catch_real_looking_leaks_with_exact_ids(self):
        # Construct synthetic leak fixtures programmatically so this test file stays clean.
        cases = [
            ("secret-github-token", "token = '" + "ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2" + "'"),
            ("secret-github-token", "token = '" + "gho_" + "z9Y8x7W6v5U4t3S2r1Q0p9O8" + "'"),
            ("secret-github-token", "pat = '" + "github_pat_" + "11ABCDEFG_0123456789abcdef" + "'"),
            ("secret-api-key", "gkey = '" + "AIza" + "SyDummyTestKey0123456789abcdef01" + "'"),
            ("secret-api-key", "slack = '" + "xoxb-" + "1234567890-abcdefghij12" + "'"),
            ("secret-api-key", "openai = '" + "sk-proj-" + "TestKey0123456789abcdefghij" + "'"),
            ("secret-api-key", "anthropic = '" + "sk-ant-api03-" + "TestKey0123456789abcdefghij" + "'"),
            ("secret-api-key", "generic_sk = '" + "sk-" + "TestKey0123456789abcdefghij" + "'"),
            ("secret-private-key", "-----BEGIN " + "PRIVATE KEY-----"),
            ("secret-private-key", "-----BEGIN " + "RSA PRIVATE KEY-----"),
            ("secret-private-key", "-----BEGIN " + "OPENSSH PRIVATE KEY-----"),
            ("lark-platform-id", "chat_id = '" + "oc_" + "0123456789abcdef" + "'"),
            ("lark-platform-id", "user_id = '" + "ou_" + "ABCDEF0123456789abcd" + "'"),
            ("lark-platform-id", "msg_id = '" + "om_" + "deadbeefcafebabe" + "'"),
            ("lark-platform-id", "app_id = '" + "cli_" + "a1b2c3d4e5f60718" + "'"),
            ("hardcoded-home-path", "cwd = '" + "/home/" + "jdoe/workspace'"),
            ("hardcoded-home-path", "mac = '" + "/Users/" + "janedoe/super'"),
            ("hardcoded-home-path", "mixed = '/home/alice' + ' " + "/home/" + "jdoe'"),
            ("hardcoded-ipv4", "host = '" + ".".join(("10", "42", "99", "8")) + "'"),
            ("hardcoded-ipv4", "server = '" + ".".join(("172", "16", "5", "9")) + "'"),
            ("hardcoded-ipv4", "lan = '" + ".".join(("192", "168", "1", "112")) + "'"),
            ("hardcoded-ipv4", "out_of_range = '" + ".".join(("10", "0", "0", "11")) + "'"),
            ("non-example-email", "author = '" + "real.person" + "@" + "company.org" + "'"),
            ("non-example-email", "spoof = '" + "alice" + "@" + "example.com.evil.org" + "'"),
            ("legacy-personal-tool", "proxy = '" + "vibe" + "-webterminal'"),
            ("legacy-personal-tool", "title = '" + "Vibe" + "-WebTerminal'"),
        ]

        for idx, (expected_rule, line) in enumerate(cases, start=1):
            rel = f"cases/case_{idx:02d}.txt"
            path = _write_text(self.root, rel, line + "\n")
            hits = sanitize_check.scan_file(path, rel, self.rules)
            self.assertEqual(
                hits,
                [(rel, 1, expected_rule)],
                f"case #{idx} ({expected_rule}) failed for line={line!r}, got={hits!r}",
            )

        rc, out, err = self._run_main(["--root", self.root])
        self.assertEqual(rc, 1)
        self.assertIn("FAILED:", err)
        for idx, (expected_rule, _) in enumerate(cases, start=1):
            self.assertIn(f"cases/case_{idx:02d}.txt:1:{expected_rule}", out)

    def test_private_rules_auto_loaded_from_repo_root_and_not_self_flagged(self):
        private_rules = [
            {"id": "private-sub", "mode": "sub", "pattern": "TopSecretCodename"},
            {"id": "private-word", "mode": "word", "pattern": "internalbox"},
            {"id": "private-regex", "mode": "regex", "pattern": r"ACME-[0-9]{4}"},
        ]
        _write_text(
            self.root,
            sanitize_check.DEFAULT_PRIVATE_RULES_FILENAME,
            json.dumps(private_rules),
        )
        _write_text(
            self.root,
            "clean.txt",
            "myinternalbox99 is not a standalone word, and acme-1234 lowercase does not match case-sensitive regex.\n",
        )

        # Clean file passes AND .sanitize-private-rules.json itself is skipped.
        rc, out, err = self._run_main(["--root", self.root])
        self.assertEqual(rc, 0, f"stdout={out!r} stderr={err!r}")
        self.assertIn("11 rules checked", out)

        # Add file triggering all 3 private rules.
        _write_text(
            self.root,
            "leak.txt",
            "line1: topsecretcodename\nline2: connect internalbox now\nline3: ticket ACME-9876\n",
        )
        rc, out, err = self._run_main(["--root", self.root])
        self.assertEqual(rc, 1)
        lines = set(out.strip().splitlines())
        self.assertEqual(
            lines,
            {
                "leak.txt:1:private-sub",
                "leak.txt:2:private-word",
                "leak.txt:3:private-regex",
            },
        )

    def test_private_rules_via_cli_flag_and_env_var(self):
        rules_file = _write_text(
            self.root,
            "custom-denylist.json",
            json.dumps([{"id": "custom-token", "mode": "sub", "pattern": "ForbiddenProjectX"}]),
        )
        _write_text(self.root, "notes.md", "Mentions forbiddenprojectx here.\n")

        # 1) Explicit --extra-rules flag skips the rules file itself and flags notes.md.
        rc, out, _ = self._run_main(["--root", self.root, "--extra-rules", rules_file])
        self.assertEqual(rc, 1)
        self.assertEqual(out.strip().splitlines(), ["notes.md:1:custom-token"])

        # 2) Environment variable SUPER_SANITIZE_PRIVATE_RULES loads the same rules.
        rc_env, out_env, _ = self._run_main(
            ["--root", self.root],
            env={sanitize_check.PRIVATE_RULES_ENV_VAR: rules_file},
        )
        self.assertEqual(rc_env, 1)
        self.assertEqual(out_env.strip().splitlines(), ["notes.md:1:custom-token"])

    def test_invalid_or_missing_extra_rules_returns_config_error(self):
        missing = os.path.join(self.root, "does-not-exist.json")
        rc, _, err = self._run_main(["--root", self.root, "--extra-rules", missing])
        self.assertEqual(rc, 2)
        self.assertIn("Extra rules file not found", err)

        bad_json = _write_text(self.root, "bad.json", "{not json")
        rc2, _, err2 = self._run_main(["--root", self.root, "--extra-rules", bad_json])
        self.assertEqual(rc2, 2)
        self.assertIn("invalid JSON", err2)

        bad_mode = _write_text(
            self.root,
            "bad-mode.json",
            json.dumps([{"id": "x", "mode": "glob", "pattern": "foo"}]),
        )
        rc3, _, err3 = self._run_main(["--root", self.root, "--extra-rules", bad_mode])
        self.assertEqual(rc3, 2)
        self.assertIn("unsupported mode", err3)


if __name__ == "__main__":
    unittest.main()

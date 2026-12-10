#!/usr/bin/env python3
"""Unit tests for lib/super_config.py."""

from __future__ import annotations

import json
import os
import socket
import stat
import sys
import tempfile
import time
import unittest
from unittest import mock

REPO_ROOT = os.path.dirname(os.path.dirname(os.path.realpath(__file__)))
if REPO_ROOT not in sys.path:
    sys.path.insert(0, REPO_ROOT)

from lib import super_config


class TestSuperConfig(unittest.TestCase):
    ENV_KEYS = (
        "SUPER_HOME",
        "SUPER_DIR",
        "SUPER_THREADS_FILE",
        "SUPER_THREADS_DIR",
        "SUPER_THREAD_EVENTS_DIR",
        "SUPER_SUPER_EVENTS_DIR",
        "SUPER_PROMPT_LOCK",
        "PANEL_PROMPT_LOCK_FILE",
        "PANEL_DELIVER_LOCK_FILE",
        "SUPER_INBOX_DIR",
        "AGY_HOME",
        "CLAUDE_HOME",
        "HERDR_BIN",
        "HERDR_SOCKET_PATH",
        "HERDR_SESSION",
        "HERDR_NO_HOST_DISCOVERY",
        "SUPER_TEST_MODE",
        "SUPER_NO_DELIVER",
        "SUPER_ALLOW_TMP_HOST_HERDR",
        "XDG_CONFIG_HOME",
    )

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self._saved_env = {k: os.environ.get(k) for k in self.ENV_KEYS}
        for k in self.ENV_KEYS:
            os.environ.pop(k, None)

    def tearDown(self):
        for k, v in self._saved_env.items():
            if v is None:
                os.environ.pop(k, None)
            else:
                os.environ[k] = v
        self.tmp.cleanup()

    def test_get_super_home_precedence(self):
        self.assertEqual(super_config.get_super_home(), os.path.abspath(os.path.expanduser("~/super")))
        os.environ["SUPER_DIR"] = os.path.join(self.tmp.name, "dir_ws")
        self.assertEqual(super_config.get_super_home(), os.path.join(self.tmp.name, "dir_ws"))
        os.environ["SUPER_HOME"] = os.path.join(self.tmp.name, "home_ws")
        self.assertEqual(super_config.get_super_home(), os.path.join(self.tmp.name, "home_ws"))
        explicit = os.path.join(self.tmp.name, "arg_ws")
        self.assertEqual(super_config.get_super_home(explicit), explicit)

    def test_load_config_matches_example_and_deep_merges(self):
        example_path = os.path.join(REPO_ROOT, "super.example.json")
        template_path = os.path.join(REPO_ROOT, "templates", "workspace", "super.json")
        with open(example_path, "r", encoding="utf-8") as fh:
            example_cfg = json.load(fh)
        with open(template_path, "r", encoding="utf-8") as fh:
            template_cfg = json.load(fh)
        self.assertEqual(super_config.DEFAULT_CONFIG, example_cfg)
        self.assertEqual(template_cfg, example_cfg)
        defaults = super_config.load_config(os.path.join(self.tmp.name, "empty-ws"))
        self.assertEqual(defaults, example_cfg)

        ws = os.path.join(self.tmp.name, "custom-ws")
        os.makedirs(ws, exist_ok=True)
        with open(os.path.join(ws, "super.json"), "w", encoding="utf-8") as fh:
            json.dump(
                {
                    "local_machine": "workstation",
                    "run_workflow_hint": "legacy custom hint should remain harmless",
                    "levels": {"fast": {"agy": ["gemini-2.5-flash-lite", None]}},
                    "board": {"extra_context_keys": ["ticket_id"]},
                    "inbox": {"max_events": 50, "legacy_dirs": ["state/old-inbox"]},
                },
                fh,
            )
        cfg = super_config.load_config(ws)
        self.assertEqual(cfg["local_machine"], "workstation")
        self.assertEqual(cfg["levels"]["fast"]["agy"], ["gemini-2.5-flash-lite", None])
        self.assertEqual(cfg["levels"]["fast"]["claude"], ["sonnet", "high"])
        self.assertEqual(cfg["levels"]["deep"]["agy"], ["gemini-2.5-pro", None])
        self.assertEqual(cfg["board"]["title"], "Herdr Super")
        self.assertEqual(cfg["board"]["extra_context_keys"], ["ticket_id"])
        self.assertEqual(cfg["inbox"]["max_events"], 50)
        self.assertEqual(cfg["inbox"]["dir"], "state/inbox")
        self.assertEqual(cfg["inbox"]["legacy_dirs"], ["state/old-inbox"])

        os.environ["HERDR_BIN"] = "/opt/bin/custom-herdr"
        cfg2 = super_config.load_config(ws)
        self.assertEqual(cfg2["herdr_bin"], "/opt/bin/custom-herdr")

    def test_is_local_machine(self):
        cfg = {"local_machine": "devbox"}
        self.assertTrue(super_config.is_local_machine(None, cfg))
        self.assertTrue(super_config.is_local_machine("", cfg))
        self.assertTrue(super_config.is_local_machine("local", cfg))
        self.assertTrue(super_config.is_local_machine("LOCAL", cfg))
        self.assertTrue(super_config.is_local_machine("devbox", cfg))
        self.assertTrue(super_config.is_local_machine("DevBox", cfg))
        self.assertFalse(super_config.is_local_machine("build-host", cfg))

    def test_unified_path_helpers_and_env_overrides(self):
        ws = os.path.join(self.tmp.name, "ws")
        os.environ["SUPER_HOME"] = ws
        self.assertEqual(super_config.threads_file(), os.path.join(ws, "state", "threads.json"))
        self.assertEqual(super_config.active_thread_file(), os.path.join(ws, "state", "active-thread.json"))
        self.assertEqual(super_config.super_session_file(), os.path.join(ws, "state", "super-session.json"))
        self.assertEqual(super_config.threads_dir(), os.path.join(ws, "threads"))
        self.assertEqual(super_config.jobs_dir(), os.path.join(ws, "jobs"))
        self.assertEqual(super_config.events_dir(), os.path.join(ws, "jobs", "thread-events"))
        self.assertEqual(super_config.super_events_dir(), os.path.join(ws, "jobs", "super-events"))
        self.assertEqual(super_config.prompt_lock_file(), os.path.join(ws, "jobs", "super-prompt.lock"))
        self.assertEqual(super_config.deliver_lock_file(), os.path.join(ws, "state", "panel-deliver.lock"))
        self.assertEqual(super_config.registry_file(), os.path.join(ws, "team.jsonl"))
        self.assertEqual(super_config.inbox_dir(), os.path.join(ws, "state", "inbox"))
        self.assertEqual(super_config.media_dir(), os.path.join(ws, "state", "media"))

        os.environ["SUPER_THREADS_FILE"] = os.path.join(self.tmp.name, "alt", "threads.json")
        os.environ["SUPER_THREADS_DIR"] = os.path.join(self.tmp.name, "alt-threads")
        os.environ["SUPER_THREAD_EVENTS_DIR"] = os.path.join(self.tmp.name, "alt-events")
        os.environ["SUPER_SUPER_EVENTS_DIR"] = os.path.join(self.tmp.name, "alt-super-events")
        os.environ["PANEL_PROMPT_LOCK_FILE"] = os.path.join(self.tmp.name, "alt-prompt.lock")
        os.environ["PANEL_DELIVER_LOCK_FILE"] = os.path.join(self.tmp.name, "alt-deliver.lock")
        os.environ["SUPER_INBOX_DIR"] = os.path.join(self.tmp.name, "alt-inbox")
        os.environ["AGY_HOME"] = os.path.join(self.tmp.name, "agy")
        os.environ["CLAUDE_HOME"] = os.path.join(self.tmp.name, "claude")

        self.assertEqual(super_config.threads_file(), os.path.join(self.tmp.name, "alt", "threads.json"))
        self.assertEqual(super_config.active_thread_file(), os.path.join(self.tmp.name, "alt", "active-thread.json"))
        self.assertEqual(super_config.threads_dir(), os.path.join(self.tmp.name, "alt-threads"))
        self.assertEqual(super_config.events_dir(), os.path.join(self.tmp.name, "alt-events"))
        self.assertEqual(super_config.super_events_dir(), os.path.join(self.tmp.name, "alt-super-events"))
        self.assertEqual(super_config.super_events_dir(ws), os.path.join(ws, "jobs", "super-events"))
        self.assertEqual(super_config.prompt_lock_file(), os.path.join(self.tmp.name, "alt-prompt.lock"))
        os.environ["SUPER_PROMPT_LOCK"] = os.path.join(self.tmp.name, "super-prompt.lock")
        self.assertEqual(super_config.prompt_lock_file(), os.path.join(self.tmp.name, "super-prompt.lock"))
        self.assertEqual(super_config.deliver_lock_file(), os.path.join(self.tmp.name, "alt-deliver.lock"))
        self.assertEqual(super_config.inbox_dir(), os.path.join(self.tmp.name, "alt-inbox"))
        self.assertEqual(super_config.agy_home(), os.path.join(self.tmp.name, "agy"))
        self.assertEqual(super_config.claude_home(), os.path.join(self.tmp.name, "claude"))

    def test_prepare_role_dir_two_layer_and_override(self):
        eng = os.path.join(self.tmp.name, "engine")
        ws = os.path.join(self.tmp.name, "ws")
        os.makedirs(os.path.join(eng, "roles", "super"), exist_ok=True)
        with open(os.path.join(eng, "roles", "super", "AGENTS.md"), "w", encoding="utf-8") as fh:
            fh.write("# Engine Super\nBase rule.\n")

        # 1) Engine only
        out_dir = super_config.prepare_role_dir("super", super_home=ws, engine_dir=eng)
        self.assertTrue(out_dir.endswith(os.path.join("jobs", "rendered", "roles", "super")))
        with open(os.path.join(out_dir, "AGENTS.md"), encoding="utf-8") as fh:
            self.assertEqual(fh.read(), "# Engine Super\nBase rule.\n")

        # 2) Engine + workspace AGENTS.local.md
        os.makedirs(os.path.join(ws, "roles", "super"), exist_ok=True)
        with open(os.path.join(ws, "roles", "super", "AGENTS.local.md"), "w", encoding="utf-8") as fh:
            fh.write("## Local Addon\nCustom rule.\n")
        out_dir2 = super_config.prepare_role_dir("super", super_home=ws, engine_dir=eng)
        self.assertEqual(out_dir2, out_dir)
        with open(os.path.join(out_dir2, "AGENTS.md"), encoding="utf-8") as fh:
            self.assertEqual(fh.read(), "# Engine Super\nBase rule.\n\n## Local Addon\nCustom rule.\n")

        # 3) Workspace AGENTS.md overrides engine + still appends AGENTS.local.md
        with open(os.path.join(ws, "roles", "super", "AGENTS.md"), "w", encoding="utf-8") as fh:
            fh.write("# Workspace Override\n")
        super_config.prepare_role_dir("super", super_home=ws, engine_dir=eng)
        with open(os.path.join(out_dir2, "AGENTS.md"), encoding="utf-8") as fh:
            self.assertEqual(fh.read(), "# Workspace Override\n\n## Local Addon\nCustom rule.\n")

        with self.assertRaises(ValueError):
            super_config.prepare_role_dir("../evil", super_home=ws, engine_dir=eng)

    def test_resolve_context_files_defaults_custom_and_opt_out(self):
        ws = os.path.join(self.tmp.name, "ctx-ws")
        os.makedirs(os.path.join(ws, "context", "projects"), exist_ok=True)
        os.makedirs(os.path.join(ws, "context", "infra"), exist_ok=True)

        # Empty workspace with no existing default context files -> []
        self.assertEqual(super_config.resolve_context_files(ws), [])

        # Default auto-discovery picks up existing files in default order
        p_readme = os.path.join(ws, "context", "README.md")
        p_infra = os.path.join(ws, "context", "infra", "README.md")
        for p in (p_readme, p_infra):
            with open(p, "w", encoding="utf-8") as fh:
                fh.write("# doc\n")
        self.assertEqual(super_config.resolve_context_files(ws), [p_readme, p_infra])
        self.assertEqual(super_config.resolve_context_files(ws, cfg={}), [p_readme, p_infra])

        p_projects = os.path.join(ws, "context", "projects", "README.md")
        with open(p_projects, "w", encoding="utf-8") as fh:
            fh.write("# projects\n")
        self.assertEqual(
            super_config.resolve_context_files(ws),
            [p_readme, p_projects, p_infra],
        )

        # Explicit context_files: relative, absolute, ~ expansion, deduplication, missing filtered
        fake_home = os.path.join(self.tmp.name, "fake-home")
        tilde_doc = os.path.join(fake_home, "notes.md")
        abs_doc = os.path.join(self.tmp.name, "external.md")
        os.makedirs(fake_home, exist_ok=True)
        for p in (tilde_doc, abs_doc):
            with open(p, "w", encoding="utf-8") as fh:
                fh.write("# extra\n")

        with mock.patch.dict(os.environ, {"HOME": fake_home}):
            resolved = super_config.resolve_context_files(
                ws,
                cfg={
                    "context_files": [
                        "context/projects/README.md",
                        "./context/projects/README.md",
                        "~/notes.md",
                        abs_doc,
                        "context/missing.md",
                        "",
                        "   ",
                        123,
                        abs_doc,
                    ]
                },
            )
        self.assertEqual(resolved, [p_projects, tilde_doc, abs_doc])

        # Single string value is supported
        self.assertEqual(
            super_config.resolve_context_files(ws, cfg={"context_files": " context/README.md "}),
            [p_readme],
        )
        self.assertEqual(super_config.resolve_context_files(ws, cfg={"context_files": "  "}), [])
        self.assertEqual(super_config.resolve_context_files(ws, cfg={"context_files": 42}), [])

        # Explicit empty list opts out (both in-memory cfg and super.json on disk)
        self.assertEqual(super_config.resolve_context_files(ws, cfg={"context_files": []}), [])
        with open(os.path.join(ws, "super.json"), "w", encoding="utf-8") as fh:
            json.dump({"context_files": []}, fh)
        self.assertEqual(super_config.resolve_context_files(ws), [])

    def test_prepare_role_dir_injects_context_files_when_present(self):
        eng = os.path.join(self.tmp.name, "engine")
        ws = os.path.join(self.tmp.name, "ws-ctx")
        os.makedirs(os.path.join(eng, "roles", "super"), exist_ok=True)
        os.makedirs(os.path.join(ws, "roles", "super"), exist_ok=True)
        os.makedirs(os.path.join(ws, "context", "projects"), exist_ok=True)
        with open(os.path.join(eng, "roles", "super", "AGENTS.md"), "w", encoding="utf-8") as fh:
            fh.write("# Engine Super\nBase rule.\n")
        with open(os.path.join(ws, "roles", "super", "AGENTS.local.md"), "w", encoding="utf-8") as fh:
            fh.write("## Local Addon\nPrivate rule.\n")

        p_readme = os.path.join(ws, "context", "README.md")
        p_projects = os.path.join(ws, "context", "projects", "README.md")
        with open(p_readme, "w", encoding="utf-8") as fh:
            fh.write("# Context\n")
        with open(p_projects, "w", encoding="utf-8") as fh:
            fh.write("# Projects\n")

        out_dir = super_config.prepare_role_dir("super", super_home=ws, engine_dir=eng)
        with open(os.path.join(out_dir, "AGENTS.md"), encoding="utf-8") as fh:
            rendered = fh.read()
        expected = (
            "# Engine Super\nBase rule.\n\n"
            "## Local Addon\nPrivate rule.\n\n"
            "## Workspace Context 入口\n\n"
            "当前工作区已配置以下自定义上下文，开工或派单前按需阅读：\n\n"
            f"- `{p_readme}`\n"
            f"- `{p_projects}`\n"
        )
        self.assertEqual(rendered, expected)

        # Opt-out via cfg={"context_files": []} omits the section cleanly
        super_config.prepare_role_dir("super", super_home=ws, engine_dir=eng, cfg={"context_files": []})
        with open(os.path.join(out_dir, "AGENTS.md"), encoding="utf-8") as fh:
            rendered_opt_out = fh.read()
        self.assertEqual(rendered_opt_out, "# Engine Super\nBase rule.\n\n## Local Addon\nPrivate rule.\n")
        self.assertNotIn("Workspace Context 入口", rendered_opt_out)

    def test_init_workspace_fresh_idempotent_partial_and_refuses_engine_dir(self):
        ws = os.path.join(self.tmp.name, "fresh-ws")
        res1 = super_config.init_workspace(ws, engine_dir=REPO_ROOT)
        self.assertEqual(res1["workspace"], os.path.abspath(ws))
        self.assertEqual(res1["created_dirs"], list(super_config.WORKSPACE_DIRS))
        self.assertEqual(res1["skipped_dirs"], [])

        expected_files = [
            ".gitignore",
            "context/README.md",
            "context/infra/README.md",
            "context/projects/README.md",
            "roles/super/AGENTS.local.md",
            "super.json",
        ]
        self.assertEqual(res1["created_files"], expected_files)
        self.assertEqual(res1["skipped_files"], [])

        for rel_dir in super_config.WORKSPACE_DIRS:
            self.assertTrue(os.path.isdir(os.path.join(ws, rel_dir)), rel_dir)
        for rel_file in expected_files:
            dst = os.path.join(ws, rel_file)
            self.assertTrue(os.path.isfile(dst), rel_file)
            mode = stat.S_IMODE(os.stat(dst).st_mode)
            want_mode = 0o600 if rel_file == "super.json" else 0o644
            self.assertEqual(mode, want_mode, f"{rel_file}: got {oct(mode)}, want {oct(want_mode)}")

        # Modify user files, verify second run is idempotent and preserves edits
        cfg_path = os.path.join(ws, "super.json")
        ctx_path = os.path.join(ws, "context", "projects", "README.md")
        with open(cfg_path, "w", encoding="utf-8") as fh:
            fh.write('{"local_machine": "custom-box"}\n')
        with open(ctx_path, "w", encoding="utf-8") as fh:
            fh.write("# My Custom Projects\n")

        res2 = super_config.init_workspace(ws, engine_dir=REPO_ROOT)
        self.assertEqual(res2["created_dirs"], [])
        self.assertEqual(res2["skipped_dirs"], list(super_config.WORKSPACE_DIRS))
        self.assertEqual(res2["created_files"], [])
        self.assertEqual(res2["skipped_files"], expected_files)
        with open(cfg_path, encoding="utf-8") as fh:
            self.assertEqual(fh.read(), '{"local_machine": "custom-box"}\n')
        with open(ctx_path, encoding="utf-8") as fh:
            self.assertEqual(fh.read(), "# My Custom Projects\n")

        # Partial workspace preserves existing files and fills only missing ones
        partial = os.path.join(self.tmp.name, "partial-ws")
        os.makedirs(os.path.join(partial, "roles", "super"), exist_ok=True)
        user_local = os.path.join(partial, "roles", "super", "AGENTS.local.md")
        with open(user_local, "w", encoding="utf-8") as fh:
            fh.write("# Keep My Private Rules\n")
        res3 = super_config.init_workspace(partial, engine_dir=REPO_ROOT)
        self.assertIn("roles/super/AGENTS.local.md", res3["skipped_files"])
        self.assertNotIn("roles/super/AGENTS.local.md", res3["created_files"])
        self.assertIn("super.json", res3["created_files"])
        self.assertIn("context/README.md", res3["created_files"])
        with open(user_local, encoding="utf-8") as fh:
            self.assertEqual(fh.read(), "# Keep My Private Rules\n")

        # Refuses initializing directly onto engine_dir (including via symlink)
        with self.assertRaises(ValueError):
            super_config.init_workspace(REPO_ROOT, engine_dir=REPO_ROOT)
        link_eng = os.path.join(self.tmp.name, "engine-link")
        os.symlink(REPO_ROOT, link_eng)
        with self.assertRaises(ValueError):
            super_config.init_workspace(link_eng, engine_dir=REPO_ROOT)

    def test_prepare_claude_hooks_dynamic_and_env_propagation(self):
        eng = os.path.join(self.tmp.name, "engine")
        ws = os.path.join(self.tmp.name, "custom-super")
        hooks_path = super_config.prepare_claude_hooks(super_home=ws, engine_dir=eng, python_exe="/usr/bin/python3")
        self.assertEqual(hooks_path, os.path.join(ws, "jobs", "claude-hooks.json"))
        with open(hooks_path, encoding="utf-8") as fh:
            data = json.load(fh)
        for ev in ("Stop", "StopFailure"):
            entry = data["hooks"][ev][0]["hooks"][0]
            self.assertEqual(entry["type"], "command")
            self.assertTrue(entry["async"])
            self.assertEqual(entry["timeout"], 10)
            self.assertIn(f"SUPER_HOME={ws}", entry["command"])
            self.assertIn(f"/usr/bin/python3 {eng}/scripts/claude-stop-hook.py", entry["command"])

    def test_prepare_claude_super_hooks_and_default_home(self):
        eng = os.path.join(self.tmp.name, "engine")
        ws = os.path.join(self.tmp.name, "custom-super")
        hooks_path = super_config.prepare_claude_super_hooks(
            super_home=ws, engine_dir=eng, python_exe="/usr/bin/python3"
        )
        self.assertEqual(hooks_path, os.path.join(ws, "jobs", "claude-super-hooks.json"))
        self.assertEqual(stat.S_IMODE(os.stat(hooks_path).st_mode), 0o600)
        with open(hooks_path, encoding="utf-8") as fh:
            data = json.load(fh)
        for ev in ("Stop", "StopFailure"):
            entry = data["hooks"][ev][0]["hooks"][0]
            self.assertEqual(entry["type"], "command")
            self.assertTrue(entry["async"])
            self.assertEqual(entry["timeout"], 10)
            self.assertTrue(entry["command"].startswith("SUPER_HOOK_ROLE=super "))
            self.assertIn(f"SUPER_HOME={ws}", entry["command"])
            self.assertIn(f"/usr/bin/python3 {eng}/scripts/claude-stop-hook.py", entry["command"])

        # Default ~/super omits SUPER_HOME prefix while keeping SUPER_HOOK_ROLE=super
        fake_home = os.path.join(self.tmp.name, "fake-home")
        default_ws = os.path.join(fake_home, "super")
        with mock.patch.dict(os.environ, {"HOME": fake_home}):
            hooks_default = super_config.prepare_claude_super_hooks(
                super_home=default_ws, engine_dir=eng, python_exe="/usr/bin/python3"
            )
        with open(hooks_default, encoding="utf-8") as fh:
            data_default = json.load(fh)
        cmd_default = data_default["hooks"]["Stop"][0]["hooks"][0]["command"]
        self.assertTrue(cmd_default.startswith("SUPER_HOOK_ROLE=super "))
        self.assertNotIn("SUPER_HOME=", cmd_default)

    def test_prepare_role_dir_writes_agy_hooks_only_for_super_and_emits_valid_json(self):
        import subprocess

        eng = os.path.join(self.tmp.name, "engine")
        ws = os.path.join(self.tmp.name, "ws-hooks")
        for role in ("super", "worker"):
            os.makedirs(os.path.join(eng, "roles", role), exist_ok=True)
            with open(os.path.join(eng, "roles", role, "AGENTS.md"), "w", encoding="utf-8") as fh:
                fh.write(f"# Engine {role}\n")

        super_dir = super_config.prepare_role_dir("super", super_home=ws, engine_dir=eng)
        worker_dir = super_config.prepare_role_dir("worker", super_home=ws, engine_dir=eng)

        super_hooks = os.path.join(super_dir, ".agents", "hooks.json")
        worker_hooks = os.path.join(worker_dir, ".agents", "hooks.json")
        self.assertTrue(os.path.isfile(super_hooks))
        self.assertFalse(os.path.exists(worker_hooks))
        self.assertEqual(stat.S_IMODE(os.stat(super_hooks).st_mode), 0o600)

        with open(super_hooks, encoding="utf-8") as fh:
            data = json.load(fh)
        rules = data["super-no-ask-question"]["PreToolUse"]
        self.assertEqual(len(rules), 1)
        self.assertEqual(rules[0]["matcher"], "ask_question")
        handler = rules[0]["hooks"][0]
        self.assertEqual(handler["type"], "command")
        self.assertEqual(handler["timeout"], 5)

        proc = subprocess.run(
            ["sh", "-c", handler["command"]],
            input='{"hookEventName":"PreToolUse","toolCall":{"name":"ask_question"}}',
            text=True,
            capture_output=True,
            check=True,
        )
        decision = json.loads(proc.stdout.strip())
        self.assertEqual(decision["decision"], "deny")
        self.assertIn("plain text", decision["reason"])

    def test_save_super_runtime_config_preserves_unknown_keys_and_0600_perms(self):
        ws = os.path.join(self.tmp.name, "runtime-ws")
        os.makedirs(ws, exist_ok=True)
        cfg_path = os.path.join(ws, "super.json")
        # Legacy super.json without effort/models/efforts + unknown top-level and super.* keys
        with open(cfg_path, "w", encoding="utf-8") as fh:
            json.dump(
                {
                    "local_machine": "workstation",
                    "custom_top": {"keep": True},
                    "super": {
                        "kind": "agy",
                        "model": "gemini-2.5-pro",
                        "extra_args": ["--dangerously-skip-permissions", "--custom-flag"],
                        "custom_super_key": 42,
                    },
                },
                fh,
            )
        os.chmod(cfg_path, 0o644)

        # Backward compat: load_config fills defaults for missing effort/models/efforts/model_filter
        loaded_before = super_config.load_config(ws)
        self.assertEqual(loaded_before["super"]["effort"], "")
        self.assertEqual(loaded_before["super"]["models"]["agy"], ["gemini-2.5-pro"])
        self.assertEqual(loaded_before["super"]["models"]["claude"], ["opus", "sonnet"])
        self.assertEqual(loaded_before["super"]["efforts"]["claude"], ["", "low", "medium", "high", "xhigh", "max"])
        self.assertEqual(loaded_before["super"]["model_filter"]["include_overflow"], False)
        self.assertEqual(loaded_before["super"]["model_filter"]["include_lightweight"], False)

        saved = super_config.save_super_runtime_config("claude", "opus", "max", super_home=ws)
        self.assertEqual(stat.S_IMODE(os.stat(cfg_path).st_mode), 0o600)
        self.assertEqual(saved["super"]["kind"], "claude")
        self.assertEqual(saved["super"]["model"], "opus")
        self.assertEqual(saved["super"]["effort"], "max")
        self.assertEqual(saved["super"]["extra_args"], ["--dangerously-skip-permissions", "--custom-flag"])
        self.assertEqual(saved["super"]["custom_super_key"], 42)
        self.assertEqual(saved["local_machine"], "workstation")
        self.assertEqual(saved["custom_top"], {"keep": True})

        with open(cfg_path, encoding="utf-8") as fh:
            on_disk = json.load(fh)
        self.assertEqual(on_disk, saved)

        # Clearing effort to "" works and preserves 0o600
        super_config.save_super_runtime_config("agy", "gemini-2.5-flash", "", super_home=ws)
        loaded_after = super_config.load_config(ws)
        self.assertEqual(loaded_after["super"]["kind"], "agy")
        self.assertEqual(loaded_after["super"]["model"], "gemini-2.5-flash")
        self.assertEqual(loaded_after["super"]["effort"], "")
        self.assertEqual(loaded_after["super"]["custom_super_key"], 42)
        self.assertEqual(stat.S_IMODE(os.stat(cfg_path).st_mode), 0o600)

        with self.assertRaises(ValueError):
            super_config.save_super_runtime_config("invalid-cli", "m", "", super_home=ws)

    def _bind_unix_socket(self, path):
        os.makedirs(os.path.dirname(path), exist_ok=True)
        sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        sock.bind(path)
        self.addCleanup(sock.close)
        return sock

    def test_build_herdr_env_discovery_order_and_macos_dir(self):
        fake_home = os.path.join(self.tmp.name, "home")
        sock_old = os.path.join(fake_home, ".config", "herdr", "sessions", "older", "herdr.sock")
        sock_new = os.path.join(fake_home, ".config", "herdr", "sessions", "newer", "herdr.sock")
        self._bind_unix_socket(sock_old)
        self._bind_unix_socket(sock_new)
        now = time.time()
        os.utime(sock_old, (now - 100, now - 100))
        os.utime(sock_new, (now, now))

        # 1) Newest session wins when no preferred session is set
        env = super_config.build_herdr_env({"HOME": fake_home}, cfg={"herdr_session": ""})
        self.assertEqual(env["HERDR_SOCKET_PATH"], sock_new)
        self.assertEqual(env["HERDR_SESSION"], "newer")

        # 2) Preferred cfg["herdr_session"] wins over newest
        env2 = super_config.build_herdr_env({"HOME": fake_home}, cfg={"herdr_session": "older"})
        self.assertEqual(env2["HERDR_SOCKET_PATH"], sock_old)
        self.assertEqual(env2["HERDR_SESSION"], "older")

        # 3) Explicit live HERDR_SOCKET_PATH is kept untouched
        explicit = os.path.join(self.tmp.name, "explicit.sock")
        self._bind_unix_socket(explicit)
        env3 = super_config.build_herdr_env({"HOME": fake_home, "HERDR_SOCKET_PATH": explicit}, cfg={"herdr_session": "older"})
        self.assertEqual(env3["HERDR_SOCKET_PATH"], explicit)

        # 4) macOS Application Support fallback works when ~/.config/herdr is absent
        mac_home = os.path.join(self.tmp.name, "mac_home")
        mac_sock = os.path.join(mac_home, "Library", "Application Support", "herdr", "herdr.sock")
        self._bind_unix_socket(mac_sock)
        env4 = super_config.build_herdr_env({"HOME": mac_home}, cfg={"herdr_session": ""})
        self.assertEqual(env4["HERDR_SOCKET_PATH"], mac_sock)

    def test_is_isolated_temp_workspace_and_build_herdr_env_isolation(self):
        ws = os.path.join(self.tmp.name, "e2e-ws")
        fake_home = os.path.join(self.tmp.name, "fake-home")
        non_tmp_home = "/home/alice"
        non_tmp_ws = "/home/alice/super"

        self.assertTrue(super_config.is_isolated_temp_workspace(ws, non_tmp_home))
        self.assertFalse(super_config.is_isolated_temp_workspace(ws, fake_home))
        self.assertFalse(super_config.is_isolated_temp_workspace(non_tmp_ws, non_tmp_home))
        self.assertFalse(super_config.is_isolated_temp_workspace("/tmp2/super", non_tmp_home))

        home_sock = os.path.join(fake_home, ".config", "herdr", "sessions", "live", "herdr.sock")
        self._bind_unix_socket(home_sock)

        # Env guards skip host socket discovery cleanly.
        for label, extra in (
            ("HERDR_NO_HOST_DISCOVERY=1", {"HERDR_NO_HOST_DISCOVERY": "1"}),
            ("HERDR_NO_HOST_DISCOVERY=true", {"HERDR_NO_HOST_DISCOVERY": "true"}),
            ("HERDR_NO_HOST_DISCOVERY=yes", {"HERDR_NO_HOST_DISCOVERY": "yes"}),
            ("SUPER_TEST_MODE=1", {"SUPER_TEST_MODE": "1"}),
            ("SUPER_TEST_MODE=true", {"SUPER_TEST_MODE": "true"}),
            ("HERDR_SOCKET_PATH=none", {"HERDR_SOCKET_PATH": "none"}),
            ("HERDR_SOCKET_PATH=DISABLED", {"HERDR_SOCKET_PATH": "DISABLED"}),
        ):
            base = {"HOME": fake_home, **extra}
            got = super_config.build_herdr_env(base, cfg={"herdr_session": ""})
            self.assertNotIn("HERDR_SOCKET_PATH", got, label)

        # Temp SUPER_HOME under non-tmp HOME skips host socket discovery unless opted in.
        xdg = os.path.join(self.tmp.name, "xdg")
        xdg_sock = os.path.join(xdg, "herdr", "sessions", "live", "herdr.sock")
        self._bind_unix_socket(xdg_sock)

        got_iso = super_config.build_herdr_env(
            {"HOME": non_tmp_home, "XDG_CONFIG_HOME": xdg, "SUPER_HOME": ws},
            cfg={"herdr_session": ""},
        )
        self.assertNotIn("HERDR_SOCKET_PATH", got_iso)

        # Opt-in via SUPER_ALLOW_TMP_HOST_HERDR=1 discovers the socket.
        got_allowed = super_config.build_herdr_env(
            {
                "HOME": non_tmp_home,
                "XDG_CONFIG_HOME": xdg,
                "SUPER_HOME": ws,
                "SUPER_ALLOW_TMP_HOST_HERDR": "1",
            },
            cfg={"herdr_session": ""},
        )
        self.assertEqual(got_allowed.get("HERDR_SOCKET_PATH"), xdg_sock)

        # Explicit herdr_session in cfg opts in.
        got_sess = super_config.build_herdr_env(
            {"HOME": non_tmp_home, "XDG_CONFIG_HOME": xdg, "SUPER_HOME": ws},
            cfg={"herdr_session": "live"},
        )
        self.assertEqual(got_sess.get("HERDR_SOCKET_PATH"), xdg_sock)

        # Explicit live HERDR_SOCKET_PATH is kept untouched.
        explicit_sock = os.path.join(self.tmp.name, "explicit-iso.sock")
        self._bind_unix_socket(explicit_sock)
        got_explicit = super_config.build_herdr_env(
            {
                "HOME": non_tmp_home,
                "XDG_CONFIG_HOME": xdg,
                "SUPER_HOME": ws,
                "HERDR_SOCKET_PATH": explicit_sock,
            },
            cfg={"herdr_session": ""},
        )
        self.assertEqual(got_explicit.get("HERDR_SOCKET_PATH"), explicit_sock)

    def test_prepare_role_dir_ignores_symlink_pointing_to_rendered_output(self):
        eng = os.path.join(self.tmp.name, "engine")
        ws = os.path.join(self.tmp.name, "ws")
        os.makedirs(os.path.join(eng, "roles", "super"), exist_ok=True)
        os.makedirs(os.path.join(ws, "roles", "super"), exist_ok=True)
        with open(os.path.join(eng, "roles", "super", "AGENTS.md"), "w", encoding="utf-8") as fh:
            fh.write("# Engine Super\n")
        with open(os.path.join(ws, "roles", "super", "AGENTS.local.md"), "w", encoding="utf-8") as fh:
            fh.write("## Local Rule\n")

        out_dir = super_config.prepare_role_dir("super", super_home=ws, engine_dir=eng)
        out_file = os.path.join(out_dir, "AGENTS.md")
        os.symlink(out_file, os.path.join(ws, "roles", "super", "AGENTS.md"))

        # Re-rendering must not self-override or duplicate AGENTS.local.md.
        super_config.prepare_role_dir("super", super_home=ws, engine_dir=eng)
        super_config.prepare_role_dir("super", super_home=ws, engine_dir=eng)
        with open(out_file, encoding="utf-8") as fh:
            self.assertEqual(fh.read(), "# Engine Super\n\n## Local Rule\n")

    def test_save_super_runtime_config_supports_pi(self):
        ws = os.path.join(self.tmp.name, "ws-pi")
        os.makedirs(ws, exist_ok=True)
        res = super_config.save_super_runtime_config("pi", "provider/fast-model", "low", super_home=ws)
        self.assertEqual(res["super"]["kind"], "pi")
        self.assertEqual(res["super"]["model"], "provider/fast-model")
        self.assertEqual(res["super"]["effort"], "low")


if __name__ == "__main__":
    unittest.main()

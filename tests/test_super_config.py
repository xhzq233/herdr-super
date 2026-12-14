#!/usr/bin/env python3
"""Unit tests for lib/super_config.py."""

from __future__ import annotations

import json
import os
from pathlib import Path
import socket
import stat
import subprocess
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

    def test_super_prompt_refreshes_base_and_private_rules_without_duplication(self):
        eng = Path(self.tmp.name) / "engine"
        ws = Path(self.tmp.name) / "ws"
        base = eng / "templates/super/AGENTS.md"
        base.parent.mkdir(parents=True)
        base.write_text("# Engine Super\n")
        link = Path(super_config.ensure_super_prompt(str(ws), str(eng)))
        self.assertEqual(link, ws / "AGENTS.md")
        self.assertEqual(os.readlink(link), "jobs/rendered/AGENTS.md")
        self.assertEqual(link.read_text(), "# Engine Super\n")
        self.assertEqual(stat.S_IMODE(link.stat().st_mode), 0o600)

        local = ws / "AGENTS.local.md"
        local.write_text("# Local rule\n")
        base.write_text("# Updated base\n")
        for _ in range(2):
            super_config.ensure_super_prompt(str(ws), str(eng))
            self.assertEqual(link.read_text(), "# Updated base\n\n# Local rule\n")
        local.unlink()
        local.symlink_to("AGENTS.md")
        for _ in range(2):
            super_config.ensure_super_prompt(str(ws), str(eng))
            self.assertEqual(link.read_text(), "# Updated base\n")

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

    def test_render_super_prompt_injects_context_files_when_present(self):
        eng = os.path.join(self.tmp.name, "engine")
        ws = os.path.join(self.tmp.name, "ws-ctx")
        os.makedirs(os.path.join(eng, "templates", "super"), exist_ok=True)
        os.makedirs(os.path.join(ws, "context", "projects"), exist_ok=True)
        with open(os.path.join(eng, "templates", "super", "AGENTS.md"), "w", encoding="utf-8") as fh:
            fh.write("# Engine Super\nBase rule.\n")
        with open(os.path.join(ws, "AGENTS.local.md"), "w", encoding="utf-8") as fh:
            fh.write("## Local Addon\nPrivate rule.\n")

        p_readme = os.path.join(ws, "context", "README.md")
        p_projects = os.path.join(ws, "context", "projects", "README.md")
        with open(p_readme, "w", encoding="utf-8") as fh:
            fh.write("# Context\n")
        with open(p_projects, "w", encoding="utf-8") as fh:
            fh.write("# Projects\n")

        out_file = super_config.render_super_prompt(super_home=ws, engine_dir=eng)
        with open(out_file, encoding="utf-8") as fh:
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
        super_config.render_super_prompt(super_home=ws, engine_dir=eng, cfg={"context_files": []})
        with open(out_file, encoding="utf-8") as fh:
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
            "AGENTS.local.md",
            "context/README.md",
            "context/infra/README.md",
            "context/projects/README.md",
            "super.json",
            "AGENTS.md",
        ]
        self.assertEqual(res1["created_files"], expected_files)
        self.assertFalse(os.path.exists(os.path.join(ws, "roles")))
        prompt_link = os.path.join(ws, "AGENTS.md")
        self.assertTrue(os.path.islink(prompt_link))
        self.assertEqual(os.readlink(prompt_link), os.path.join("jobs", "rendered", "AGENTS.md"))
        with open(os.path.join(ws, "AGENTS.md"), encoding="utf-8") as fh:
            prompt = fh.read()
        self.assertIn("## Workspace Context 入口", prompt)
        self.assertIn(f"- `{os.path.join(os.path.abspath(ws), 'context', 'infra', 'README.md')}`", prompt)
        self.assertEqual(res1["skipped_files"], [])

        for rel_dir in super_config.WORKSPACE_DIRS:
            self.assertTrue(os.path.isdir(os.path.join(ws, rel_dir)), rel_dir)
        for rel_file in expected_files:
            if rel_file == "AGENTS.md":
                continue  # symlink -> jobs/rendered/AGENTS.md
            dst = os.path.join(ws, rel_file)
            self.assertTrue(os.path.isfile(dst), rel_file)
            mode = stat.S_IMODE(os.stat(dst).st_mode)
            want_mode = 0o600 if rel_file in ("super.json", "AGENTS.local.md") else 0o644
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
        os.makedirs(partial, exist_ok=True)
        user_local = os.path.join(partial, "AGENTS.md")
        with open(user_local, "w", encoding="utf-8") as fh:
            fh.write("# Keep My Private Rules\n")
        res3 = super_config.init_workspace(partial, engine_dir=REPO_ROOT)
        self.assertIn("AGENTS.md", res3["skipped_files"])
        self.assertNotIn("AGENTS.md", res3["created_files"])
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

    def test_agy_super_hooks_merge_only_when_requested(self):
        ws = os.path.join(self.tmp.name, "ws-hooks")
        super_config.ensure_super_prompt(ws)
        self.assertFalse(os.path.exists(os.path.join(ws, ".agents", "hooks.json")))

        # AGY Super hooks live in $SUPER_HOME/.agents/hooks.json and merge with existing entries
        super_hooks = os.path.join(ws, ".agents", "hooks.json")
        os.makedirs(os.path.dirname(super_hooks), exist_ok=True)
        with open(super_hooks, "w", encoding="utf-8") as fh:
            json.dump({"user-hook": {"PostToolUse": []}}, fh)
        self.assertEqual(super_config.prepare_agy_super_hooks(super_home=ws), super_hooks)
        self.assertEqual(stat.S_IMODE(os.stat(super_hooks).st_mode), 0o600)

        with open(super_hooks, encoding="utf-8") as fh:
            data = json.load(fh)
        self.assertEqual(data["user-hook"], {"PostToolUse": []})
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

    def test_init_adopts_legacy_local_before_templates_and_preserves_root_edits(self):
        ws = Path(self.tmp.name) / "legacy"
        legacy = ws / "roles/super/AGENTS.local.md"
        legacy.parent.mkdir(parents=True)
        legacy.write_text("PRIVATE LEGACY RULE")
        old_base = legacy.with_name("AGENTS.md")
        old_base.write_text("OBSOLETE OVERRIDE")
        local = ws / "AGENTS.local.md"
        link = ws / "AGENTS.md"
        link.symlink_to("jobs/rendered/roles/super/AGENTS.md")
        super_config.init_workspace(str(ws))
        self.assertFalse(legacy.exists())
        self.assertEqual(old_base.read_text(), "OBSOLETE OVERRIDE")
        self.assertEqual(local.read_text(), "PRIVATE LEGACY RULE")
        self.assertEqual(link.read_text().count("PRIVATE LEGACY RULE"), 1)
        self.assertNotIn("OBSOLETE OVERRIDE", link.read_text())
        local.write_text("NEW PRIVATE RULE")
        legacy.write_text("SHADOWED")
        super_config.init_workspace(str(ws))
        self.assertEqual(legacy.read_text(), "SHADOWED")
        self.assertIn("NEW PRIVATE RULE", link.read_text())
        self.assertNotIn("SHADOWED", link.read_text())

    def test_launch_preserves_relative_legacy_local_symlink(self):
        ws = Path(self.tmp.name) / "legacy"
        legacy = ws / "roles/super/AGENTS.local.md"
        legacy.parent.mkdir(parents=True)
        (ws / "private.md").write_text("RELATIVE PRIVATE RULE")
        legacy.symlink_to("../../private.md")
        link = Path(super_config.ensure_super_prompt(str(ws)))
        self.assertTrue(legacy.is_symlink())
        self.assertEqual((ws / "AGENTS.local.md").resolve(), ws / "private.md")
        self.assertIn("RELATIVE PRIVATE RULE", link.read_text())

    def test_launch_copies_hard_linked_rules_to_private_inode(self):
        ws = Path(self.tmp.name) / "open-workspace"
        legacy = ws / "roles/super/AGENTS.local.md"
        legacy.parent.mkdir(parents=True)
        ws.chmod(0o755)
        legacy.parent.chmod(0o700)
        legacy.write_bytes(b"private rule\r\n")
        legacy.chmod(0o644)
        other = Path(self.tmp.name) / "other"
        os.link(legacy, other)
        local = ws / "AGENTS.local.md"
        entry = Path(super_config.ensure_super_prompt(str(ws)))
        self.assertTrue(legacy.samefile(other))
        self.assertEqual(legacy.stat().st_nlink, 2)
        self.assertFalse(local.is_symlink())
        self.assertFalse(local.samefile(other))
        self.assertEqual(local.read_bytes(), other.read_bytes())
        self.assertEqual(stat.S_IMODE(local.stat().st_mode), 0o600)
        self.assertEqual(stat.S_IMODE(entry.stat().st_mode), 0o600)
        self.assertEqual(stat.S_IMODE(other.stat().st_mode), 0o644)
        local.write_text("workspace edit")
        super_config.ensure_super_prompt(str(ws))
        self.assertIn("workspace edit", entry.read_text())
        self.assertNotIn("private rule", entry.read_text())
        self.assertEqual(other.read_bytes(), b"private rule\r\n")

    def test_legacy_migration_rolls_back_only_unmodified_hard_link_copies(self):
        migrate = Path(REPO_ROOT) / "scripts/migrate-from-legacy.sh"
        for change in ("none", "edit", "replace", "chmod", "source"):
            with self.subTest(change=change):
                root = Path(self.tmp.name) / change
                ws = root / "ws"
                legacy = ws / "roles/super/AGENTS.local.md"
                legacy.parent.mkdir(parents=True)
                legacy.parent.chmod(0o700)
                ws.chmod(0o755)
                legacy.write_text("LEGACY HARD LINK")
                legacy.chmod(0o644)
                other = root / "other"
                os.link(legacy, other)
                original = other.stat()
                local = ws / "AGENTS.local.md"
                args = [migrate, "--legacy-home", ws, "--service", "none"]
                for mode in ("--dry-run", "--apply"):
                    out = subprocess.check_output([*args, mode], text=True, stderr=subprocess.STDOUT)
                    self.assertIn(f"Copy {legacy} -> {local} (0600, preserve hard links)", out)
                    self.assertEqual(local.exists(), mode == "--apply")
                    self.assertTrue(legacy.samefile(other))
                    self.assertEqual(legacy.stat().st_ino, original.st_ino)
                    self.assertEqual(legacy.stat().st_nlink, 2)
                self.assertFalse(local.samefile(other))
                self.assertEqual(stat.S_IMODE(local.stat().st_mode), 0o600)
                self.assertEqual((ws / "AGENTS.md").read_text().count("LEGACY HARD LINK"), 1)
                if change == "edit":
                    local.write_text("LOCAL EDIT")
                elif change == "replace":
                    replacement = root / "replacement"
                    replacement.write_bytes(local.read_bytes())
                    replacement.chmod(0o600)
                    replacement.replace(local)
                elif change == "chmod":
                    local.chmod(0o400)
                elif change == "source":
                    other.write_text("SOURCE EDIT")
                backup = next(ws.glob(".migration-backup-*"))
                subprocess.check_output([migrate, "--rollback", backup])
                self.assertTrue(legacy.samefile(other))
                self.assertEqual(legacy.stat().st_ino, original.st_ino)
                self.assertEqual(legacy.stat().st_nlink, 2)
                self.assertEqual(stat.S_IMODE(legacy.stat().st_mode), 0o644)
                self.assertEqual(legacy.read_text(), "SOURCE EDIT" if change == "source" else "LEGACY HARD LINK")
                if change in ("none", "source"):
                    self.assertFalse(os.path.lexists(local))
                else:
                    self.assertEqual(local.read_text(), "LOCAL EDIT" if change == "edit" else "LEGACY HARD LINK")
                    self.assertEqual(stat.S_IMODE(local.stat().st_mode), 0o400 if change == "chmod" else 0o600)

    def test_shared_legacy_links_survive_launch_migration_and_rollback(self):
        root = Path(self.tmp.name)
        shared = root / "shared"
        source = shared / "super/AGENTS.local.md"
        source.parent.mkdir(parents=True)
        source.write_text("SHARED RULE")
        source.chmod(0o644)
        inode = source.stat().st_ino
        migrate = Path(REPO_ROOT) / "scripts/migrate-from-legacy.sh"
        for level, target in (("roles", shared), ("roles/super", source.parent),
                              ("roles/super/AGENTS.local.md", source)):
            with self.subTest(level=level):
                ws = root / level.replace("/", "-")
                linked_path = ws / level
                linked_path.parent.mkdir(parents=True)
                linked_path.symlink_to(os.path.relpath(target, linked_path.parent))
                local = ws / "AGENTS.local.md"
                args = [migrate, "--legacy-home", ws, "--service", "none"]
                for mode in ("--dry-run", "--apply"):
                    out = subprocess.check_output([*args, mode], text=True, stderr=subprocess.STDOUT)
                    self.assertIn(f"Link {local} -> roles/super/AGENTS.local.md", out)
                    self.assertNotIn("Move ", out)
                    self.assertEqual(os.path.lexists(local), mode == "--apply")
                self.assertTrue(local.samefile(source))
                self.assertIn("SHARED RULE", (ws / "AGENTS.md").read_text())
                subprocess.check_output([migrate, "--rollback", next(ws.glob(".migration-backup-*"))])
                self.assertFalse(os.path.lexists(local))
                self.assertEqual(os.readlink(linked_path), os.path.relpath(target, linked_path.parent))
                entry = Path(super_config.ensure_super_prompt(str(ws)))
                self.assertIn("SHARED RULE", entry.read_text())
                self.assertEqual(source.stat().st_ino, inode)
                self.assertEqual(stat.S_IMODE(source.stat().st_mode), 0o644)
                self.assertEqual(source.read_text(), "SHARED RULE")

    def test_install_preview_and_apply_distinguish_custom_and_generated_links(self):
        install = Path(REPO_ROOT) / "scripts/install.sh"
        for target, managed in (("private.md", False), ("missing.md", False),
                                ("jobs/rendered/roles/super/AGENTS.md", True)):
            with self.subTest(target=target):
                ws = Path(self.tmp.name) / target.replace("/", "-")
                legacy = ws / "roles/super/AGENTS.local.md"
                legacy.parent.mkdir(parents=True)
                legacy.write_text("PRIVATE LOCAL")
                local = ws / "AGENTS.local.md"
                link = ws / "AGENTS.md"
                (ws / "private.md").write_text("HANDWRITTEN")
                link.symlink_to(target)
                args = [install, "--service", "none", "--no-link-bin", "--super-home", ws]
                expected = (f"Update link {link} -> jobs/rendered/AGENTS.md" if managed
                            else f"Preserve existing {link} (user override)")
                for flags in (["--dry-run"], []):
                    out = subprocess.check_output([*args, *flags], text=True, stderr=subprocess.STDOUT)
                    self.assertIn(expected, out)
                    self.assertIn(f"Move {legacy} -> {local} (0600)", out)
                    self.assertEqual(legacy.exists(), bool(flags))
                    self.assertEqual(local.exists(), not flags)
                    if flags:
                        self.assertEqual(os.readlink(link), target)
                self.assertEqual(stat.S_IMODE(local.stat().st_mode), 0o600)
                super_config.ensure_super_prompt(str(ws))
                self.assertEqual(os.readlink(link), "jobs/rendered/AGENTS.md" if managed else target)
                self.assertIn("PRIVATE LOCAL", (ws / "jobs/rendered/AGENTS.md").read_text())
                if target == "private.md":
                    self.assertEqual(link.read_text(), "HANDWRITTEN")

    def test_install_and_legacy_migration_preserve_manual_prompt(self):
        ws = Path(self.tmp.name) / "old workspace"
        scripts = Path(REPO_ROOT) / "scripts"
        legacy = ws / "roles/super/AGENTS.local.md"
        legacy.parent.mkdir(parents=True)
        legacy.write_text("LEGACY PRIVATE RULE")
        manual = ws / "AGENTS.md"
        manual.write_text("Hand-written prompt")
        local = ws / "AGENTS.local.md"
        rendered = ws / "jobs/rendered/AGENTS.md"
        rendered.parent.mkdir(parents=True)
        rendered.write_text("Old render")
        migrate = [scripts / "migrate-from-legacy.sh", "--service", "none", "--legacy-home", ws]
        install = [scripts / "install.sh", "--service", "none", "--no-link-bin", "--super-home", ws]

        def run(*args):
            proc = subprocess.run(args, capture_output=True, text=True)
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)

        run(*install, "--dry-run")
        run(*migrate)
        self.assertFalse(local.exists())
        self.assertEqual(rendered.read_text(), "Old render")
        run(*migrate, "--apply")
        self.assertEqual(manual.read_text(), "Hand-written prompt")
        self.assertIn("LEGACY PRIVATE RULE", rendered.read_text())
        run(migrate[0], "--rollback", next(ws.glob(".migration-backup-*")))
        self.assertEqual(rendered.read_text(), "Old render")
        self.assertFalse(local.exists())
        self.assertEqual(legacy.read_text(), "LEGACY PRIVATE RULE")
        run(*install)
        self.assertEqual(manual.read_text(), "Hand-written prompt")
        self.assertEqual(local.read_text(), "LEGACY PRIVATE RULE")
        self.assertIn("LEGACY PRIVATE RULE", rendered.read_text())

    def test_kind_policy_and_runtime_repair(self):
        ws = self.tmp.name
        for invalid in (None, "codex", ["typo"], [3]):
            self.assertEqual(super_config.enabled_kinds({"disabled_kinds": invalid}), ())
        with open(os.path.join(ws, "super.json"), "w") as f:
            json.dump({"disabled_kinds": [" AGY ", "agy"], "super": {"kind": "agy"}}, f)
        with self.assertRaises(ValueError):
            super_config.save_super_runtime_config("agy", "model", super_home=ws)
        saved = super_config.save_super_runtime_config("codex", "model", super_home=ws)
        self.assertEqual(super_config.enabled_kinds(saved), ("claude", "codex"))
        self.assertEqual(saved["super"]["kind"], "codex")

    def test_save_super_runtime_config_supports_codex(self):
        ws = os.path.join(self.tmp.name, "ws-codex")
        os.makedirs(ws, exist_ok=True)
        res = super_config.save_super_runtime_config("codex", "provider/fast-model", "low", super_home=ws)
        self.assertEqual(res["super"]["kind"], "codex")
        self.assertEqual(res["super"]["model"], "provider/fast-model")
        self.assertEqual(res["super"]["effort"], "low")

    def test_multi_super_config_routing_paths_and_mutators(self):
        ws = os.path.join(self.tmp.name, "ws-multi")
        os.makedirs(ws, exist_ok=True)
        super_config.save_super_runtime_config("claude", "opus", "", super_home=ws)
        super_config.save_super_runtime_config("codex", "gpt-6.3-astra", "medium", super_home=ws, super_name="super2")
        cfg = super_config.save_default_super("super2", super_home=ws)

        self.assertTrue(super_config.is_multi_super(cfg))
        self.assertEqual(super_config.primary_super_name(cfg), "super")
        self.assertEqual(super_config.default_super_name(cfg), "super2")
        self.assertEqual(super_config.all_super_names(cfg), ("super", "super2"))
        self.assertEqual(super_config.super_profile_config(cfg, "super")["kind"], "claude")
        self.assertEqual(super_config.super_profile_config(cfg, "super2")["kind"], "codex")
        self.assertEqual(super_config.super_profile_config(cfg, "super2")["model"], "gpt-6.3-astra")

        # Precedence: thread meta.super > super_routes > default_super
        cfg["super_routes"] = {"t002": "super"}
        self.assertEqual(super_config.resolve_thread_super_with_source({"id": "t001", "meta": {"super": "super"}}, cfg=cfg), ("super", "thread"))
        self.assertEqual(super_config.resolve_thread_super_with_source({"id": "t002", "meta": {}}, cfg=cfg), ("super", "route"))
        self.assertEqual(super_config.resolve_thread_super_with_source({"id": "t003", "meta": {}}, cfg=cfg), ("super2", "default"))
        # Invalid meta.super falls back to route/default instead of breaking
        self.assertEqual(super_config.resolve_thread_super_with_source({"id": "t003", "meta": {"super": "../bad"}}, cfg=cfg), ("super2", "default"))

        # Primary keeps legacy paths; secondary Supers are isolated per-name.
        self.assertEqual(super_config.super_session_file(ws, super_name="super", cfg=cfg), os.path.join(ws, "state", "super-session.json"))
        self.assertEqual(super_config.super_session_file(ws, super_name="super2", cfg=cfg), os.path.join(ws, "state", "super-sessions", "super2.json"))
        self.assertEqual(super_config.active_thread_file(ws, super_name="super", cfg=cfg), os.path.join(ws, "state", "active-thread.json"))
        self.assertEqual(super_config.active_thread_file(ws, super_name="super2", cfg=cfg), os.path.join(ws, "state", "active-thread-super2.json"))
        self.assertEqual(super_config.prompt_lock_file(ws, super_name="super", cfg=cfg), os.path.join(ws, "jobs", "super-prompt.lock"))
        self.assertEqual(super_config.prompt_lock_file(ws, super_name="super2", cfg=cfg), os.path.join(ws, "jobs", "super-prompt-super2.lock"))
        self.assertEqual(super_config.deliver_lock_file(ws, super_name="super", cfg=cfg), os.path.join(ws, "state", "panel-deliver.lock"))
        self.assertEqual(super_config.deliver_lock_file(ws, super_name="super2", cfg=cfg), os.path.join(ws, "state", "panel-deliver-super2.lock"))

        hooks2 = super_config.prepare_claude_super_hooks(super_home=ws, engine_dir=REPO_ROOT, python_exe="/usr/bin/python3", super_name="super2")
        self.assertEqual(hooks2, os.path.join(ws, "jobs", "claude-super-hooks-super2.json"))
        with open(hooks2, encoding="utf-8") as fh:
            cmd = json.load(fh)["hooks"]["Stop"][0]["hooks"][0]["command"]
        self.assertIn("SUPER_AGENT_NAME=super2", cmd)

        # Refuses removing current default_super; succeeds after switching default back to primary.
        with self.assertRaises(ValueError):
            super_config.remove_super_config("super2", super_home=ws)
        super_config.save_default_super("super", super_home=ws)
        after = super_config.remove_super_config("super2", super_home=ws)
        self.assertEqual(super_config.default_super_name(after), "super")
        self.assertFalse(super_config.is_multi_super(after))
        with self.assertRaises(ValueError):
            super_config.remove_super_config("super", super_home=ws)


if __name__ == "__main__":
    unittest.main()

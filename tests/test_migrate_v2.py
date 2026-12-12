#!/usr/bin/env python3
"""Unit and integration tests for scripts/migrate-v2-messages.py and scripts/cutover-v2.sh."""

from __future__ import annotations

import http.server
import json
import os
from pathlib import Path
import re
import socketserver
import stat
import subprocess
import sys
import tempfile
import threading
import unittest
from typing import Any

REPO_ROOT = os.path.dirname(os.path.dirname(os.path.realpath(__file__)))
MIGRATE_SCRIPT = os.path.join(REPO_ROOT, "scripts", "migrate-v2-messages.py")
CUTOVER_SCRIPT = os.path.join(REPO_ROOT, "scripts", "cutover-v2.sh")

if REPO_ROOT not in sys.path:
    sys.path.insert(0, REPO_ROOT)


def _read_bytes(path: str) -> bytes:
    with open(path, "rb") as fh:
        return fh.read()


def _read_text(path: str) -> str:
    with open(path, "r", encoding="utf-8") as fh:
        return fh.read()


def _snapshot_tree(root: str) -> dict[str, bytes]:
    snap: dict[str, bytes] = {}
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames.sort()
        filenames.sort()
        rel_dir = os.path.relpath(dirpath, root)
        for fname in filenames:
            rel = fname if rel_dir == "." else os.path.join(rel_dir, fname)
            snap[rel] = _read_bytes(os.path.join(dirpath, fname))
    return snap


def _sample_v1_store() -> dict[str, Any]:
    return {
        "version": 1,
        "next_id": 4,
        "threads": [
            {
                "id": "t001",
                "title": "Build v2 split storage",
                "source": "lark",
                "working": True,
                "done": False,
                "pinned": True,
                "created_at": "2026-12-01T10:00:00+08:00",
                "updated_at": "2026-12-01T11:30:00+08:00",
                "read_msg_id": "m-002",
                "summary": "Split threads.json into per-thread messages.json",
                "meta": {
                    "cwd": "/tmp/demo-project",
                    "machine": "local",
                    "kind": "agy",
                    "level": "deep",
                    "model": "gemini-2.5-pro",
                    "run_state": "idle",
                },
                "messages": [
                    {
                        "id": "m-001",
                        "role": "incoming",
                        "sender": "alice",
                        "quote": "Can we split storage cleanly?",
                        "text": "Please split threads.json so the index stays lightweight. " + ("detail " * 80),
                        "ts": "2026-12-01T10:00:00+08:00",
                        "custom_tag": "preserve-me",
                    },
                    {
                        "id": "m-002",
                        "role": "user",
                        "text": "Proceed with clean v2 cutover.",
                        "ts": "2026-12-01T10:05:00+08:00",
                        "delivered": True,
                        "attachments": [{"name": "spec.png", "path": "threads/uploads/spec.png"}],
                    },
                    {
                        "id": "m-003",
                        "role": "super_to_thread",
                        "text": "Run migration and verification on staging copy.",
                        "ts": "2026-12-01T10:06:00+08:00",
                        "meta": {"action": "run", "model": "gemini-2.5-pro", "level": "deep"},
                    },
                    {
                        "id": "m-004",
                        "role": "thread_to_super",
                        "text": "Staging migration passed all checks.\n" + ("log line\n" * 40),
                        "ts": "2026-12-01T10:15:00+08:00",
                        "meta": {"source": "agy", "status": "auto", "duration_seconds": 4.5},
                    },
                    {
                        "id": "m-005",
                        "role": "super",
                        "text": "Staging check passed. Ready to cut over when approved.",
                        "draft": "Looks good, let's proceed.",
                        "reports": ["threads/t001.d/last-report.md"],
                        "ts": "2026-12-01T10:16:00+08:00",
                    },
                    {
                        "id": "m-006",
                        "role": "user",
                        "text": "Queued follow-up note",
                        "ts": "2026-12-01T11:00:00+08:00",
                        "delivered": False,
                        "retried_at": "2026-12-01T11:02:00+08:00",
                    },
                    {
                        "id": "m-007",
                        "role": "user",
                        "text": "Failed delivery note",
                        "ts": "2026-12-01T11:30:00+08:00",
                        "delivered": False,
                        "delivery_error": "pane busy timeout",
                    },
                ],
            },
            {
                "id": "t002",
                "title": "Legacy status thread with draft",
                "source": "local",
                "status": "working",
                "created_at": "2026-12-02T09:00:00+08:00",
                "updated_at": "2026-12-02T09:10:00+08:00",
                "summary": "Fallback summary preview",
                "draft": "Pending reply draft",
                "messages": [],
            },
            {
                "id": "t003",
                "title": "Thread without embedded messages key",
                "source": "local",
                "working": False,
                "done": True,
                "created_at": "2026-12-03T08:00:00+08:00",
                "updated_at": "2026-12-03T08:30:00+08:00",
            },
        ],
    }


def _write_json(path: str, obj: Any, *, raw_text: str | None = None) -> bytes:
    os.makedirs(os.path.dirname(path), exist_ok=True)
    payload = raw_text if raw_text is not None else (json.dumps(obj, ensure_ascii=False, indent=2) + "\n")
    data = payload.encode("utf-8")
    with open(path, "wb") as fh:
        fh.write(data)
    return data


def _clean_env() -> dict[str, str]:
    env = dict(os.environ)
    for key in (
        "SUPER_HOME",
        "SUPER_DIR",
        "SUPER_THREADS_FILE",
        "SUPER_THREADS_DIR",
        "SUPER_ENGINE_DIR",
    ):
        env.pop(key, None)
    return env


class TestMigrateV2Messages(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.ws = os.path.join(self.tmp.name, "ws")
        os.makedirs(os.path.join(self.ws, "state"), exist_ok=True)
        os.makedirs(os.path.join(self.ws, "threads", "t001.d"), exist_ok=True)
        self.threads_file = os.path.join(self.ws, "state", "threads.json")
        self.orig_store = _sample_v1_store()
        self.orig_bytes = _write_json(self.threads_file, self.orig_store)

        self.reports_md = os.path.join(self.ws, "threads", "t001.d", "reports.md")
        self.last_report_md = os.path.join(self.ws, "threads", "t001.d", "last-report.md")
        self.user_artifact = os.path.join(self.ws, "threads", "t001.d", "notes.txt")
        with open(self.reports_md, "wb") as fh:
            fh.write(b"# Historical Reports\nTurn 1 output.\n")
        with open(self.last_report_md, "wb") as fh:
            fh.write(b"Turn 1 output.\n")
        with open(self.user_artifact, "wb") as fh:
            fh.write(b"keep this artifact\n")

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def _run(self, *args: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            [sys.executable, MIGRATE_SCRIPT, *args],
            env=_clean_env(),
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            check=False,
        )

    def test_dry_run_is_non_destructive_and_prints_preview(self) -> None:
        before_snap = _snapshot_tree(self.ws)

        # Default mode is --dry-run
        proc = self._run("--super-home", self.ws)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("[migrate-v2][dry-run]", proc.stdout)
        self.assertIn("threads=3", proc.stdout)
        self.assertIn("total=7", proc.stdout)
        self.assertIn("visible=5", proc.stdout)
        self.assertIn("Historical reports preserved read-only: 2 file(s) (1 reports.md, 1 last-report.md)", proc.stdout)
        self.assertIn("ZERO files were modified", proc.stdout)

        # Verify ZERO files created/modified/deleted (not even .lock files!)
        self.assertEqual(_snapshot_tree(self.ws), before_snap)

        # Also test explicit --dry-run --json
        proc_json = self._run("--super-home", self.ws, "--dry-run", "--json")
        self.assertEqual(proc_json.returncode, 0, proc_json.stderr)
        payload = json.loads(proc_json.stdout)
        self.assertEqual(payload["mode"], "dry-run")
        self.assertEqual(payload["thread_count"], 3)
        self.assertEqual(payload["total_messages"], 7)
        self.assertEqual(payload["visible_messages"], 5)
        self.assertEqual(payload["internal_messages"], 2)
        self.assertGreater(payload["index_bytes_saved_est"], 0)
        self.assertEqual(payload["historical_reports"], {"reports_md": 1, "last_report_md": 1, "total": 2})
        self.assertEqual(_snapshot_tree(self.ws), before_snap)

    def test_v1_to_v2_apply_and_verify_preserves_all_fields_and_reports(self) -> None:
        orig_reports = _read_bytes(self.reports_md)
        orig_last_report = _read_bytes(self.last_report_md)
        orig_artifact = _read_bytes(self.user_artifact)

        proc = self._run("--super-home", self.ws, "--apply", "--verify")
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("[migrate-v2][apply]", proc.stdout)
        self.assertIn("[migrate-v2][verify] PASS:", proc.stdout)
        self.assertIn("Historical reports preserved read-only: 2 file(s)", proc.stdout)

        idx = json.loads(_read_text(self.threads_file))
        self.assertEqual(idx["version"], 2)
        self.assertEqual(idx["next_id"], 4)
        self.assertEqual(len(idx["threads"]), 3)
        for th in idx["threads"]:
            self.assertNotIn("messages", th)

        # Verify index shrunk compared to embedded v1 store
        self.assertLess(os.path.getsize(self.threads_file), len(self.orig_bytes))

        # Check t001 index stats and exact message preservation
        t001 = next(t for t in idx["threads"] if t["id"] == "t001")
        self.assertEqual(t001["msg_count"], 5)
        self.assertEqual(t001["total_msg_count"], 7)
        self.assertEqual(t001["unread_count"], 1)
        self.assertEqual(t001["first_unread_id"], "m-005")
        self.assertEqual(t001["latest_msg_id"], "m-007")
        self.assertEqual(t001["pending_count"], 1)
        self.assertEqual(
            t001["pending_msgs"],
            [{"id": "m-006", "ts": "2026-12-01T11:00:00+08:00", "retried_at": "2026-12-01T11:02:00+08:00"}],
        )
        self.assertEqual(t001["failed_count"], 1)
        self.assertEqual(t001["preview"]["role"], "user")
        self.assertNotIn("has_draft", t001)  # latest visible is user

        t001_mp = os.path.join(self.ws, "threads", "t001.d", "messages.json")
        t001_doc = json.loads(_read_text(t001_mp))
        self.assertEqual(t001_doc["version"], 1)
        self.assertEqual(t001_doc["thread_id"], "t001")
        self.assertEqual(t001_doc["next_seq"], 8)
        self.assertEqual(t001_doc["messages"], self.orig_store["threads"][0]["messages"])

        # Check t002 legacy status normalized + summary fallback preview + draft flag
        t002 = next(t for t in idx["threads"] if t["id"] == "t002")
        self.assertNotIn("status", t002)
        self.assertTrue(t002["working"])
        self.assertFalse(t002["done"])
        self.assertTrue(t002["has_draft"])
        self.assertEqual(t002["preview"], {"text": "Fallback summary preview", "role": "super"})
        t002_mp = os.path.join(self.ws, "threads", "t002.d", "messages.json")
        self.assertEqual(json.loads(_read_text(t002_mp)), {"version": 1, "thread_id": "t002", "next_seq": 1, "messages": []})

        # Check t003 created valid empty messages.json
        t003_mp = os.path.join(self.ws, "threads", "t003.d", "messages.json")
        self.assertEqual(json.loads(_read_text(t003_mp)), {"version": 1, "thread_id": "t003", "next_seq": 1, "messages": []})

        # Historical reports and user artifacts untouched
        self.assertEqual(_read_bytes(self.reports_md), orig_reports)
        self.assertEqual(_read_bytes(self.last_report_md), orig_last_report)
        self.assertEqual(_read_bytes(self.user_artifact), orig_artifact)

        # Standalone --verify --json
        vproc = self._run("--super-home", self.ws, "--verify", "--json")
        self.assertEqual(vproc.returncode, 0, vproc.stderr)
        vres = json.loads(vproc.stdout)
        self.assertTrue(vres["ok"])
        self.assertEqual(vres["thread_count"], 3)
        self.assertEqual(vres["total_messages"], 7)
        self.assertEqual(vres["visible_messages"], 5)
        self.assertEqual(
            vres["roles"],
            {"incoming": 1, "user": 3, "super_to_thread": 1, "thread_to_super": 1, "super": 1},
        )

    def test_idempotent_rerun_and_partial_merge(self) -> None:
        # Partial migration: t001 already has messages.json with m-002 (edited) & m-003,
        # while threads.json still has embedded m-001 & m-002.
        partial_ws = os.path.join(self.tmp.name, "partial")
        partial_tf = os.path.join(partial_ws, "state", "threads.json")
        _write_json(
            partial_tf,
            {
                "version": 1,
                "next_id": 3,
                "threads": [
                    {
                        "id": "t001",
                        "title": "Partial thread",
                        "working": False,
                        "done": False,
                        "messages": [
                            {"id": "m-001", "role": "user", "text": "older embedded", "ts": "2026-12-01T10:00:00+08:00", "delivered": True},
                            {"id": "m-002", "role": "super", "text": "stale copy", "ts": "2026-12-01T10:01:00+08:00"},
                        ],
                    },
                    {
                        "id": "t002",
                        "title": "Already v2 thread",
                        "working": False,
                        "done": False,
                    },
                ],
            },
        )
        t001_mp = os.path.join(partial_ws, "threads", "t001.d", "messages.json")
        _write_json(
            t001_mp,
            {
                "version": 1,
                "thread_id": "t001",
                "next_seq": 4,
                "messages": [
                    {"id": "m-002", "role": "super", "text": "newer existing copy", "ts": "2026-12-01T10:01:00+08:00", "edited": True},
                    {"id": "m-003", "role": "thread_to_super", "text": "worker result", "ts": "2026-12-01T10:02:00+08:00"},
                ],
            },
        )
        t002_mp = os.path.join(partial_ws, "threads", "t002.d", "messages.json")
        t002_orig = _write_json(
            t002_mp,
            {
                "version": 1,
                "thread_id": "t002",
                "next_seq": 2,
                "messages": [
                    {"id": "m-001", "role": "super", "text": "kept intact", "ts": "2026-12-01T12:00:00+08:00"},
                ],
            },
        )

        # First apply merges missing m-001 into t001 without clobbering m-002/m-003, keeps t002 intact
        p1 = self._run("--super-home", partial_ws, "--apply", "--verify", "--json")
        self.assertEqual(p1.returncode, 0, p1.stderr)
        res1 = json.loads(p1.stdout)
        self.assertTrue(res1["verify"]["ok"])
        self.assertEqual(res1["apply"]["messages_files_merged"], 1)
        self.assertEqual(res1["apply"]["merged_messages_added"], 1)
        self.assertEqual(res1["apply"]["messages_files_kept"], 1)

        merged_doc = json.loads(_read_text(t001_mp))
        self.assertEqual([m["id"] for m in merged_doc["messages"]], ["m-001", "m-002", "m-003"])
        self.assertTrue(merged_doc["messages"][1]["edited"])
        self.assertEqual(merged_doc["messages"][1]["text"], "newer existing copy")
        self.assertEqual(merged_doc["next_seq"], 4)
        self.assertEqual(_read_bytes(t002_mp), t002_orig)

        # Second apply on already-v2 store is completely idempotent
        tf_after_first = _read_bytes(partial_tf)
        t001_after_first = _read_bytes(t001_mp)
        p2 = self._run("--super-home", partial_ws, "--apply", "--verify", "--json")
        self.assertEqual(p2.returncode, 0, p2.stderr)
        res2 = json.loads(p2.stdout)
        self.assertTrue(res2["verify"]["ok"])
        self.assertEqual(res2["apply"]["messages_files_created"], 0)
        self.assertEqual(res2["apply"]["messages_files_merged"], 0)
        self.assertEqual(res2["apply"]["messages_files_kept"], 2)
        self.assertEqual(_read_bytes(partial_tf), tf_after_first)
        self.assertEqual(_read_bytes(t001_mp), t001_after_first)

    def test_verify_detects_v1_missing_file_and_stat_drift(self) -> None:
        # 1. Fails on v1 store
        p_v1 = self._run("--super-home", self.ws, "--verify")
        self.assertNotEqual(p_v1.returncode, 0)
        self.assertIn("version must be 2", p_v1.stderr)
        self.assertIn("embedded 'messages'", p_v1.stderr)

        # Migrate cleanly first
        self.assertEqual(self._run("--super-home", self.ws, "--apply", "--verify").returncode, 0)

        # 2. Tamper cached index stat -> verify fails
        idx = json.loads(_read_text(self.threads_file))
        idx["threads"][0]["unread_count"] = 99
        _write_json(self.threads_file, idx)
        p_drift = self._run("--super-home", self.ws, "--verify")
        self.assertNotEqual(p_drift.returncode, 0)
        self.assertIn("index stat 'unread_count' mismatch", p_drift.stderr)

        # 3. Repair with re-apply, then remove a messages.json -> verify fails
        self.assertEqual(self._run("--super-home", self.ws, "--apply", "--verify").returncode, 0)
        os.unlink(os.path.join(self.ws, "threads", "t002.d", "messages.json"))
        p_missing = self._run("--super-home", self.ws, "--verify")
        self.assertNotEqual(p_missing.returncode, 0)
        self.assertIn("missing per-thread messages file", p_missing.stderr)

    def test_explicit_threads_file_and_threads_dir_and_arg_validation(self) -> None:
        custom_tf = os.path.join(self.tmp.name, "custom-index.json")
        custom_td = os.path.join(self.tmp.name, "custom-threads")
        _write_json(custom_tf, _sample_v1_store())

        p = self._run("--threads-file", custom_tf, "--threads-dir", custom_td, "--apply", "--verify")
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertTrue(os.path.isfile(os.path.join(custom_td, "t001.d", "messages.json")))

        # --dry-run cannot be combined with --apply
        p_bad = self._run("--threads-file", custom_tf, "--dry-run", "--apply")
        self.assertEqual(p_bad.returncode, 2)


class _CountsHandler(http.server.BaseHTTPRequestHandler):
    def do_GET(self) -> None:  # noqa: N802
        if self.path == "/api/counts":
            body = json.dumps({"active": 2, "done": 1, "unread": 1}).encode("utf-8")
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        self.send_response(404)
        self.end_headers()

    def log_message(self, format: str, *args: Any) -> None:  # noqa: A002
        return


class TestCutoverV2Script(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.ws = os.path.join(self.tmp.name, "staging-super")
        os.makedirs(os.path.join(self.ws, "state"), exist_ok=True)
        os.makedirs(os.path.join(self.ws, "threads", "t001.d"), exist_ok=True)
        os.makedirs(os.path.join(self.ws, "threads", "t003.d"), exist_ok=True)
        os.makedirs(os.path.join(self.ws, "roles", "super"), exist_ok=True)
        os.makedirs(os.path.join(self.ws, "jobs", "rendered", "roles", "super"), exist_ok=True)

        # Deliberate custom spacing in v1 threads.json to prove byte-for-byte rollback!
        raw_v1 = json.dumps(_sample_v1_store(), ensure_ascii=False, indent=4) + "\n\n"
        self.threads_file = os.path.join(self.ws, "state", "threads.json")
        self.orig_threads_bytes = _write_json(self.threads_file, None, raw_text=raw_v1)

        self.active_file = os.path.join(self.ws, "state", "active-thread.json")
        self.orig_active_bytes = _write_json(self.active_file, {"thread_id": "t001", "by": "panel use"})

        self.old_rendered_super = os.path.join(self.ws, "jobs", "rendered", "roles", "super", "AGENTS.md")
        self.orig_rendered_bytes = b"# Old v1 rendered super prompt\n"
        with open(self.old_rendered_super, "wb") as fh:
            fh.write(self.orig_rendered_bytes)

        self.local_overlay = os.path.join(self.ws, "roles", "super", "AGENTS.local.md")
        with open(self.local_overlay, "w", encoding="utf-8") as fh:
            fh.write("# Staging Local Rule\nUse alice as example user.\n")

        self.reports_md = os.path.join(self.ws, "threads", "t001.d", "reports.md")
        self.last_report_md = os.path.join(self.ws, "threads", "t001.d", "last-report.md")
        self.artifact = os.path.join(self.ws, "threads", "t001.d", "artifact.txt")
        with open(self.reports_md, "wb") as fh:
            fh.write(b"# Historical v1 reports\n")
        with open(self.last_report_md, "wb") as fh:
            fh.write(b"Last v1 report\n")
        with open(self.artifact, "wb") as fh:
            fh.write(b"precious user artifact\n")

        # Pre-existing messages.json on t003 to test preservation across cutover & rollback
        self.t003_mp = os.path.join(self.ws, "threads", "t003.d", "messages.json")
        self.orig_t003_mp_bytes = _write_json(
            self.t003_mp,
            {
                "version": 1,
                "thread_id": "t003",
                "next_seq": 2,
                "messages": [
                    {"id": "m-001", "role": "super", "text": "preexisting msg", "ts": "2026-12-03T08:10:00+08:00"}
                ],
            },
        )

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def _run_cutover(
        self,
        *args: str,
        extra_env: dict[str, str] | None = None,
    ) -> subprocess.CompletedProcess[str]:
        env = _clean_env()
        if extra_env:
            env.update(extra_env)
        return subprocess.run(
            [CUTOVER_SCRIPT, *args],
            env=env,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            check=False,
        )

    def test_cutover_dry_run_is_completely_non_destructive(self) -> None:
        before_snap = _snapshot_tree(self.ws)
        proc = self._run_cutover("--super-home", self.ws, "--engine-dir", REPO_ROOT, "--skip-services")
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("Safety check: detected", proc.stdout)
        self.assertIn("NEVER stop, signal, or touch herdr", proc.stdout)
        self.assertIn("Migration preview (read-only)", proc.stdout)
        self.assertIn("jobs/rendered/AGENTS.md", proc.stdout)
        self.assertIn(self.local_overlay, proc.stdout)
        self.assertIn("ZERO files were modified and ZERO services were touched", proc.stdout)
        self.assertEqual(_snapshot_tree(self.ws), before_snap)

    def test_cutover_apply_and_exact_byte_for_byte_rollback(self) -> None:
        orig_local = _read_bytes(self.local_overlay)
        orig_reports = _read_bytes(self.reports_md)
        orig_last_report = _read_bytes(self.last_report_md)
        orig_artifact = _read_bytes(self.artifact)

        # 1. Apply cutover (--skip-services for staging copy)
        apply_proc = self._run_cutover(
            "--super-home", self.ws,
            "--engine-dir", REPO_ROOT,
            "--skip-services",
            "--apply",
        )
        self.assertEqual(apply_proc.returncode, 0, f"STDOUT:\n{apply_proc.stdout}\nSTDERR:\n{apply_proc.stderr}")
        self.assertIn("Cutover to v2 completed cleanly!", apply_proc.stdout)
        self.assertIn("[migrate-v2][verify] PASS:", apply_proc.stdout)
        self.assertIn("CLI health OK: panel ls", apply_proc.stdout)

        # Locate backup directory
        backups = sorted(
            d for d in os.listdir(self.ws)
            if d.startswith(".v2-backup-") and os.path.isdir(os.path.join(self.ws, d))
        )
        self.assertEqual(len(backups), 1)
        backup_dir = os.path.join(self.ws, backups[0])
        manifest_path = os.path.join(backup_dir, "manifest.json")
        self.assertTrue(os.path.isfile(manifest_path))
        manifest = json.loads(_read_text(manifest_path))
        self.assertEqual(manifest["threads_without_messages_json"], ["t001", "t002"])
        self.assertEqual(manifest["threads_without_thread_dir"], ["t002"])
        self.assertEqual(manifest["preexisting_messages_json"], ["t003"])
        self.assertTrue(manifest["had_jobs_rendered"])

        # Verify v2 state after cutover
        v2_store = json.loads(_read_text(self.threads_file))
        self.assertEqual(v2_store["version"], 2)
        for th in v2_store["threads"]:
            self.assertNotIn("messages", th)
        self.assertTrue(os.path.isfile(os.path.join(self.ws, "threads", "t001.d", "messages.json")))
        self.assertTrue(os.path.isfile(os.path.join(self.ws, "threads", "t002.d", "messages.json")))
        self.assertTrue(os.path.isfile(self.t003_mp))

        link = Path(self.ws) / "AGENTS.md"
        local = Path(self.ws) / "AGENTS.local.md"
        self.assertEqual(os.readlink(link), "jobs/rendered/AGENTS.md")
        self.assertEqual(link.read_text().count("# Staging Local Rule"), 1)
        self.assertEqual(local.read_bytes(), orig_local)
        self.assertFalse(os.path.lexists(self.local_overlay))
        self.assertEqual(_read_bytes(self.old_rendered_super), self.orig_rendered_bytes)
        new_worker_prompt = os.path.join(self.ws, "jobs", "rendered", "roles", "worker", "AGENTS.md")
        self.assertFalse(os.path.exists(new_worker_prompt))

        # User artifacts and historical reports untouched
        self.assertEqual(_read_bytes(self.reports_md), orig_reports)
        self.assertEqual(_read_bytes(self.last_report_md), orig_last_report)
        self.assertEqual(_read_bytes(self.artifact), orig_artifact)

        # 2. Roll back cutover -> exact byte-for-byte restoration!
        rb_proc = self._run_cutover("--rollback", backup_dir, "--skip-services")
        self.assertEqual(rb_proc.returncode, 0, f"STDOUT:\n{rb_proc.stdout}\nSTDERR:\n{rb_proc.stderr}")
        self.assertIn("Rollback complete!", rb_proc.stdout)

        # Exact byte-for-byte restoration of state/threads.json, active-thread.json, rendered roles, pre-existing messages.json
        self.assertEqual(_read_bytes(self.threads_file), self.orig_threads_bytes)
        self.assertEqual(_read_bytes(self.active_file), self.orig_active_bytes)
        self.assertEqual(_read_bytes(self.old_rendered_super), self.orig_rendered_bytes)
        self.assertFalse(os.path.exists(new_worker_prompt))
        self.assertEqual(_read_bytes(self.t003_mp), self.orig_t003_mp_bytes)
        self.assertFalse(os.path.lexists(link))
        self.assertFalse(os.path.lexists(local))
        self.assertEqual(_read_bytes(self.local_overlay), orig_local)

        # Newly created messages.json files removed, empty newly created dir removed
        self.assertFalse(os.path.exists(os.path.join(self.ws, "threads", "t001.d", "messages.json")))
        self.assertFalse(os.path.exists(os.path.join(self.ws, "threads", "t002.d", "messages.json")))
        self.assertFalse(os.path.exists(os.path.join(self.ws, "threads", "t002.d")))

        # User artifacts and historical reports STILL intact!
        self.assertEqual(_read_bytes(self.reports_md), orig_reports)
        self.assertEqual(_read_bytes(self.last_report_md), orig_last_report)
        self.assertEqual(_read_bytes(self.artifact), orig_artifact)

    def test_cutover_rolls_back_old_link_without_removing_new_private_edits(self) -> None:
        link = Path(self.ws) / "AGENTS.md"
        old_target = os.path.relpath(self.old_rendered_super, self.ws)
        link.symlink_to(old_target)
        local = Path(self.ws) / "AGENTS.local.md"
        orig_local = _read_bytes(self.local_overlay)
        proc = self._run_cutover("--super-home", self.ws, "--skip-services", "--apply")
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(os.readlink(link), "jobs/rendered/AGENTS.md")
        local.write_text("Updated after migration")
        backup = next(Path(self.ws).glob(".v2-backup-*"))
        rb = self._run_cutover("--rollback", str(backup), "--skip-services")
        self.assertEqual(rb.returncode, 0, rb.stderr)
        self.assertEqual(os.readlink(link), old_target)
        self.assertEqual(link.read_bytes(), self.orig_rendered_bytes)
        self.assertEqual(local.read_text(), "Updated after migration")
        self.assertEqual(_read_bytes(self.local_overlay), orig_local)

    def test_cutover_rollback_keeps_original_hard_links(self):
        legacy = Path(self.local_overlay)
        alias = Path(self.tmp.name) / "other-rules"
        os.link(legacy, alias)
        inode = legacy.stat().st_ino
        local = Path(self.ws) / "AGENTS.local.md"
        proc = self._run_cutover("--super-home", self.ws, "--skip-services", "--apply")
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertTrue(legacy.samefile(alias))
        self.assertFalse(local.samefile(alias))
        self.assertEqual(local.read_bytes(), legacy.read_bytes())
        self.assertEqual(stat.S_IMODE(local.stat().st_mode), 0o600)
        backup = next(Path(self.ws).glob(".v2-backup-*"))
        rb = self._run_cutover("--rollback", str(backup), "--skip-services")
        self.assertEqual(rb.returncode, 0, rb.stderr)
        self.assertFalse(os.path.lexists(local))
        self.assertTrue(legacy.samefile(alias))
        self.assertEqual(legacy.stat().st_ino, inode)
        self.assertEqual(legacy.stat().st_nlink, 2)

    def test_cutover_preserves_custom_entry_and_never_restores_into_shared_directory(self):
        ws = Path(self.ws)
        entry = ws / "AGENTS.md"
        (ws / "private.md").write_text("CUSTOM ENTRY")
        entry.symlink_to("private.md")
        legacy = Path(self.local_overlay)
        local = ws / "AGENTS.local.md"
        for flags in (["--dry-run"], ["--apply"]):
            proc = self._run_cutover("--super-home", self.ws, "--skip-services", *flags)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn(f"Preserve existing {entry} (user override)", proc.stdout)
            self.assertIn(f"Move {legacy} -> {local} (0600)", proc.stdout)
            self.assertEqual(os.readlink(entry), "private.md")
        # The legacy location is shared now. Rollback must not write through it.
        shared = Path(self.tmp.name) / "shared"
        shared.mkdir()
        legacy.parent.rmdir()
        legacy.parent.symlink_to(shared)
        backup = next(ws.glob(".v2-backup-*"))
        proc = self._run_cutover("--rollback", str(backup), "--skip-services")
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(list(shared.iterdir()), [])
        self.assertIn("# Staging Local Rule", local.read_text())
        self.assertEqual(os.readlink(entry), "private.md")
        self.assertEqual(entry.read_text(), "CUSTOM ENTRY")

    def test_cutover_health_url_success_and_failure_recovery_hint(self) -> None:
        # 1. Start a temporary localhost server returning /api/counts
        httpd = socketserver.TCPServer(("127.0.0.1", 0), _CountsHandler)
        port = httpd.server_address[1]
        thread = threading.Thread(target=httpd.serve_forever, daemon=True)
        thread.start()
        try:
            proc = self._run_cutover(
                "--super-home", self.ws,
                "--engine-dir", REPO_ROOT,
                "--skip-services",
                "--health-url", f"http://127.0.0.1:{port}",
                "--apply",
            )
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("HTTP health OK:", proc.stdout)
        finally:
            httpd.shutdown()
            httpd.server_close()

        # 2. Failure after backup (unreachable health URL) must print exact --rollback command
        ws2 = os.path.join(self.tmp.name, "staging-fail")
        os.makedirs(os.path.join(ws2, "state"), exist_ok=True)
        tf2 = os.path.join(ws2, "state", "threads.json")
        orig2 = _write_json(tf2, _sample_v1_store())

        fail_proc = self._run_cutover(
            "--super-home", ws2,
            "--engine-dir", REPO_ROOT,
            "--skip-services",
            "--health-url", f"http://127.0.0.1:{port}",
            "--apply",
        )
        self.assertNotEqual(fail_proc.returncode, 0)
        self.assertIn("[cutover][RECOVERY]", fail_proc.stderr)
        m = re.search(r"--rollback\s+(\S+)", fail_proc.stderr)
        self.assertIsNotNone(m, f"Expected --rollback recovery command in stderr:\n{fail_proc.stderr}")
        rb_dir = m.group(1).strip("'\"")
        self.assertTrue(os.path.isdir(rb_dir))

        # Execute the printed rollback path and verify byte-for-byte restoration
        rb = self._run_cutover("--rollback", rb_dir, "--skip-services")
        self.assertEqual(rb.returncode, 0, rb.stderr)
        self.assertEqual(_read_bytes(tf2), orig2)
        self.assertFalse(os.path.exists(os.path.join(ws2, "jobs", "rendered")))

    def test_cutover_with_mock_systemd_lifecycle(self) -> None:
        """Verify stop -> migrate -> start -> is-active & rollback with an isolated mock systemctl."""
        fake_home = os.path.join(self.tmp.name, "fake-home")
        fake_bin = os.path.join(self.tmp.name, "fake-bin")
        unit_dir = os.path.join(fake_home, ".config", "systemd", "user")
        state_dir = os.path.join(self.tmp.name, "fake-systemd-state")
        log_file = os.path.join(state_dir, "calls.log")
        os.makedirs(unit_dir, exist_ok=True)
        os.makedirs(fake_bin, exist_ok=True)
        os.makedirs(state_dir, exist_ok=True)

        # Install 3 unit files; mark web & sync active initially, lark-gateway inactive
        for svc in ("herdr-super-web.service", "herdr-super-sync.service", "herdr-super-lark-gateway.service"):
            with open(os.path.join(unit_dir, svc), "w", encoding="utf-8") as fh:
                fh.write("[Unit]\nDescription=mock\n")
        for active_svc in ("herdr-super-web.service", "herdr-super-sync.service"):
            with open(os.path.join(state_dir, f"{active_svc}.active"), "w", encoding="utf-8") as fh:
                fh.write("active\n")

        mock_systemctl = os.path.join(fake_bin, "systemctl")
        with open(mock_systemctl, "w", encoding="utf-8") as fh:
            fh.write(
                f"""#!/usr/bin/env bash
set -euo pipefail
STATE_DIR={json.dumps(state_dir)}
LOG_FILE={json.dumps(log_file)}
printf '%s\\n' "$*" >> "${{LOG_FILE}}"
shift  # drop --user
cmd="$1"; shift
case "${{cmd}}" in
  show-environment) exit 0 ;;
  daemon-reload) exit 0 ;;
  cat)
    svc="$1"
    [[ -f "{unit_dir}/${{svc}}" ]]
    ;;
  is-active)
    [[ "$1" == "--quiet" ]] && shift
    svc="$1"
    [[ -f "${{STATE_DIR}}/${{svc}}.active" ]]
    ;;
  is-enabled)
    [[ "$1" == "--quiet" ]] && shift
    svc="$1"
    [[ -f "{unit_dir}/${{svc}}" ]]
    ;;
  stop)
    svc="$1"
    rm -f "${{STATE_DIR}}/${{svc}}.active"
    ;;
  start)
    svc="$1"
    printf 'active\\n' > "${{STATE_DIR}}/${{svc}}.active"
    ;;
  *) exit 0 ;;
esac
"""
            )
        os.chmod(mock_systemctl, os.stat(mock_systemctl).st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)

        env = {
            "HOME": fake_home,
            "PATH": f"{fake_bin}:{os.environ.get('PATH', '/usr/bin:/bin')}",
        }

        # Dry-run detects active services without stopping/starting any
        dr = self._run_cutover("--super-home", self.ws, "--engine-dir", REPO_ROOT, "--service", "systemd", extra_env=env)
        self.assertEqual(dr.returncode, 0, dr.stderr)
        self.assertIn("Services active now              : herdr-super-web.service herdr-super-sync.service", dr.stdout)
        calls_after_dr = _read_text(log_file)
        self.assertNotIn("stop ", calls_after_dr)
        self.assertNotIn("start ", calls_after_dr)

        # Apply stops web & sync, migrates, restarts web & sync, verifies is-active
        ap = self._run_cutover(
            "--super-home", self.ws,
            "--engine-dir", REPO_ROOT,
            "--service", "systemd",
            "--apply",
            extra_env=env,
        )
        self.assertEqual(ap.returncode, 0, f"STDOUT:\n{ap.stdout}\nSTDERR:\n{ap.stderr}")
        self.assertIn("Service health OK: herdr-super-web.service (active)", ap.stdout)
        self.assertIn("Service health OK: herdr-super-sync.service (active)", ap.stdout)
        calls_after_apply = _read_text(log_file)
        self.assertIn("--user stop herdr-super-web.service", calls_after_apply)
        self.assertIn("--user stop herdr-super-sync.service", calls_after_apply)
        self.assertIn("--user start herdr-super-web.service", calls_after_apply)
        self.assertIn("--user start herdr-super-sync.service", calls_after_apply)
        self.assertNotIn("start herdr-super-lark-gateway.service", calls_after_apply)

        backups = [d for d in os.listdir(self.ws) if d.startswith(".v2-backup-")]
        self.assertEqual(len(backups), 1)
        backup_dir = os.path.join(self.ws, backups[0])

        # Rollback stops web & sync, restores v1 bytes, restarts web & sync
        rb = self._run_cutover("--rollback", backup_dir, "--service", "systemd", extra_env=env)
        self.assertEqual(rb.returncode, 0, f"STDOUT:\n{rb.stdout}\nSTDERR:\n{rb.stderr}")
        self.assertEqual(_read_bytes(self.threads_file), self.orig_threads_bytes)
        self.assertTrue(os.path.isfile(os.path.join(state_dir, "herdr-super-web.service.active")))
        self.assertTrue(os.path.isfile(os.path.join(state_dir, "herdr-super-sync.service.active")))


if __name__ == "__main__":
    unittest.main()

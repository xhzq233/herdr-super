#!/usr/bin/env python3
"""Migrate legacy v1 embedded `state/threads.json` messages into v2 split `threads/<tid>.d/messages.json`.

Storage contract (clean v2, no dual-mode embedded messages):
- `$SUPER_HOME/state/threads.json` (`version: 2`) stores lightweight Thread index entries
  with cached visible-message stats and ZERO embedded `"messages"` arrays.
- `$SUPER_HOME/threads/<tid>.d/messages.json` (`version: 1`) stores the full chronological
  message stream for each Thread, preserving 100% of message fields and roles.
- Historical `threads/<tid>.d/reports.md` and `last-report.md` files are never modified
  and remain preserved read-only on disk.

Modes:
- `--dry-run` (default): makes ZERO file or lock changes; prints full preview stats.
- `--apply`: atomically migrates (idempotent — safe to re-run on already-v2 or partially
  migrated workspaces) under `threads.json.lock` -> `messages.json.lock` lock order.
- `--verify`: validates v2 schema, zero embedded `"messages"`, valid per-thread
  `messages.json` files, and exact cached index stat parity. May be combined with
  `--apply` (`--apply --verify`).
"""

from __future__ import annotations

import argparse
import copy
import json
import os
import sys
from collections import Counter
from typing import Any

ENGINE_DIR = os.path.dirname(os.path.dirname(os.path.realpath(__file__)))
if ENGINE_DIR not in sys.path:
    sys.path.insert(0, ENGINE_DIR)

from lib import super_config, thread_store

INDEX_STAT_KEYS: tuple[str, ...] = (
    "msg_count",
    "total_msg_count",
    "unread_count",
    "first_unread_id",
    "latest_msg_id",
    "preview",
    "pending_count",
    "pending_msgs",
    "failed_count",
    "has_draft",
)


def resolve_paths(
    super_home: str | None = None,
    threads_file: str | None = None,
    threads_dir: str | None = None,
) -> tuple[str, str]:
    """Resolve `(threads_file, threads_dir)` consistently with `super_config` & `thread_store`."""
    if threads_file:
        tf = os.path.abspath(os.path.expanduser(threads_file))
    elif super_home:
        tf = super_config.threads_file(super_home)
    else:
        tf = super_config.threads_file()

    if threads_dir:
        td = os.path.abspath(os.path.expanduser(threads_dir))
    elif super_home:
        td = super_config.threads_dir(super_home)
    elif threads_file:
        parent = os.path.dirname(tf)
        if os.path.basename(parent) == "state":
            td = os.path.join(os.path.dirname(parent), "threads")
        else:
            td = os.path.join(parent, "threads")
    else:
        td = thread_store.threads_root_for(tf)
    return tf, td


def _msg_num(msg: dict[str, Any]) -> int | None:
    m = thread_store.MSG_ID_RE.match(str(msg.get("id") or ""))
    return int(m.group(1)) if m else None


def _max_msg_num(messages: list[dict[str, Any]]) -> int:
    best = 0
    for msg in messages:
        if not isinstance(msg, dict):
            continue
        num = _msg_num(msg)
        if num is not None and num > best:
            best = num
    return best


def merge_messages(
    existing_msgs: list[dict[str, Any]],
    embedded_msgs: list[dict[str, Any]],
) -> tuple[list[dict[str, Any]], int]:
    """Merge missing embedded messages into existing messages without losing any existing entries.

    Returns `(merged_messages, added_count)`.
    """
    existing = [copy.deepcopy(m) for m in existing_msgs if isinstance(m, dict)]
    embedded = [copy.deepcopy(m) for m in embedded_msgs if isinstance(m, dict)]
    if not embedded:
        return existing, 0

    existing_ids: set[str] = {
        str(m["id"]).strip()
        for m in existing
        if isinstance(m.get("id"), str) and m["id"].strip()
    }
    existing_fallback_keys: set[str] = {
        json.dumps(m, sort_keys=True, ensure_ascii=False)
        for m in existing
        if not (isinstance(m.get("id"), str) and m["id"].strip())
    }

    added: list[dict[str, Any]] = []
    seen_added_ids: set[str] = set()
    for em in embedded:
        raw_id = em.get("id")
        mid = raw_id.strip() if isinstance(raw_id, str) else ""
        if mid:
            if mid in existing_ids or mid in seen_added_ids:
                continue
            seen_added_ids.add(mid)
            added.append(em)
        else:
            key = json.dumps(em, sort_keys=True, ensure_ascii=False)
            if key in existing_fallback_keys:
                continue
            existing_fallback_keys.add(key)
            added.append(em)

    if not added:
        return existing, 0

    combined = existing + added
    nums = [_msg_num(m) for m in combined]
    if all(n is not None for n in nums):
        combined.sort(key=lambda m: _msg_num(m) or 0)
    return combined, len(added)


def scan_historical_reports(threads_dir: str, thread_ids: list[str] | None = None) -> dict[str, int]:
    """Count historical `reports.md` and `last-report.md` files on disk (strictly read-only)."""
    candidate_dirs: set[str] = set()
    if os.path.isdir(threads_dir):
        try:
            for entry in os.listdir(threads_dir):
                if entry.endswith(".d"):
                    full = os.path.join(threads_dir, entry)
                    if os.path.isdir(full):
                        candidate_dirs.add(os.path.abspath(full))
        except OSError:
            pass
    for tid in thread_ids or []:
        if tid:
            d = os.path.abspath(os.path.join(threads_dir, f"{tid}.d"))
            if os.path.isdir(d):
                candidate_dirs.add(d)

    reports_md = 0
    last_report_md = 0
    for d in sorted(candidate_dirs):
        if os.path.isfile(os.path.join(d, "reports.md")):
            reports_md += 1
        if os.path.isfile(os.path.join(d, "last-report.md")):
            last_report_md += 1
    return {
        "reports_md": reports_md,
        "last_report_md": last_report_md,
        "total": reports_md + last_report_md,
    }


def _read_raw_store_json(threads_file: str) -> tuple[dict[str, Any], int]:
    if not os.path.isfile(threads_file):
        raise FileNotFoundError(f"threads.json not found: {threads_file}")
    before_bytes = os.path.getsize(threads_file)
    with open(threads_file, "r", encoding="utf-8") as fh:
        raw_text = fh.read().strip()
    if not raw_text:
        return {"version": 1, "next_id": 1, "threads": []}, before_bytes
    data = json.loads(raw_text)
    if not isinstance(data, dict):
        raise ValueError(f"threads.json root must be a JSON object: {threads_file}")
    return data, before_bytes


def _serialize_store_payload(store: dict[str, Any]) -> bytes:
    out_threads = []
    for th in store.get("threads") or []:
        if not isinstance(th, dict):
            continue
        item = {k: v for k, v in th.items() if k != "messages"}
        thread_store.normalize_flags(item)
        out_threads.append(item)
    payload = {
        "version": thread_store.STORE_VERSION,
        "next_id": int(store.get("next_id", 1) or 1),
        "threads": out_threads,
    }
    return (json.dumps(payload, ensure_ascii=False, indent=2) + "\n").encode("utf-8")


def _role_counts(messages: list[dict[str, Any]]) -> Counter[str]:
    counts: Counter[str] = Counter()
    for m in messages:
        role = str(m.get("role") or "unknown").strip() or "unknown"
        counts[role] += 1
    return counts


def _format_bytes(n: int) -> str:
    if n < 1024:
        return f"{n} B"
    if n < 1024 * 1024:
        return f"{n / 1024:.1f} KiB ({n} B)"
    return f"{n / (1024 * 1024):.2f} MiB ({n} B)"


def _format_roles(roles: dict[str, int]) -> str:
    ordered_keys = list(thread_store.ALL_ROLES) + sorted(k for k in roles if k not in thread_store.ALL_ROLES)
    parts = [f"{k}={roles.get(k, 0)}" for k in ordered_keys if k in roles or k in thread_store.ALL_ROLES]
    return ", ".join(parts)


def _plan_thread(
    th: dict[str, Any],
    threads_file: str,
    threads_dir: str,
) -> dict[str, Any]:
    tid = str(th.get("id") or "").strip()
    if not tid:
        raise ValueError("Thread entry in threads.json is missing a non-empty 'id'")
    has_embedded_key = "messages" in th
    raw_embedded = th.get("messages") if isinstance(th.get("messages"), list) else []
    embedded_msgs = [copy.deepcopy(m) for m in raw_embedded if isinstance(m, dict)]

    mp = thread_store.messages_file_path(tid, data_path=threads_file, threads_dir=threads_dir)
    mp_exists = os.path.isfile(mp)

    if not mp_exists:
        final_msgs = embedded_msgs
        next_seq = _max_msg_num(final_msgs) + 1
        action = "create"
        added_count = len(final_msgs)
        doc = {
            "version": thread_store.MESSAGES_VERSION,
            "thread_id": tid,
            "next_seq": max(1, next_seq),
            "messages": final_msgs,
        }
    else:
        existing_doc = thread_store.read_messages_unlocked(mp, tid=tid)
        existing_msgs = existing_doc["messages"]
        if embedded_msgs:
            merged_msgs, added_count = merge_messages(existing_msgs, embedded_msgs)
            if added_count > 0:
                action = "merge"
                next_seq = max(existing_doc["next_seq"], _max_msg_num(merged_msgs) + 1)
                doc = {
                    "version": thread_store.MESSAGES_VERSION,
                    "thread_id": existing_doc.get("thread_id") or tid,
                    "next_seq": max(1, next_seq),
                    "messages": merged_msgs,
                }
                final_msgs = merged_msgs
            else:
                action = "keep"
                doc = existing_doc
                final_msgs = existing_msgs
        else:
            action = "keep"
            added_count = 0
            doc = existing_doc
            final_msgs = existing_msgs

    return {
        "tid": tid,
        "msg_path": mp,
        "mp_exists": mp_exists,
        "has_embedded_key": has_embedded_key,
        "embedded_count": len(embedded_msgs),
        "action": action,
        "added_count": added_count,
        "doc": doc,
        "messages": final_msgs,
    }


def run_dry_run(threads_file: str, threads_dir: str) -> dict[str, Any]:
    """Preview migration without creating, modifying, or locking any files."""
    raw_data, before_bytes = _read_raw_store_json(threads_file)
    source_version = int(raw_data.get("version", 1))
    store = thread_store.read_store_unlocked(threads_file)
    threads = store["threads"]

    roles: Counter[str] = Counter()
    total_messages = 0
    visible_messages = 0
    embedded_threads = 0
    to_create = 0
    to_merge = 0
    to_keep = 0
    merged_added_total = 0
    thread_ids: list[str] = []

    preview_store = copy.deepcopy(store)
    for th in preview_store["threads"]:
        plan = _plan_thread(th, threads_file, threads_dir)
        thread_ids.append(plan["tid"])
        if plan["has_embedded_key"]:
            embedded_threads += 1
        if plan["action"] == "create":
            to_create += 1
        elif plan["action"] == "merge":
            to_merge += 1
            merged_added_total += plan["added_count"]
        else:
            to_keep += 1

        msgs = plan["messages"]
        total_messages += len(msgs)
        visible_messages += sum(1 for m in msgs if thread_store.is_visible_role(m.get("role")))
        roles.update(_role_counts(msgs))

        thread_store.refresh_thread_index_stats(th, msgs)
        th.pop("messages", None)

    est_after_bytes = len(_serialize_store_payload(preview_store))
    saved_bytes = before_bytes - est_after_bytes
    saved_pct = (saved_bytes / before_bytes * 100.0) if before_bytes > 0 else 0.0
    reports = scan_historical_reports(threads_dir, thread_ids)

    return {
        "mode": "dry-run",
        "threads_file": threads_file,
        "threads_dir": threads_dir,
        "source_version": source_version,
        "target_version": thread_store.STORE_VERSION,
        "thread_count": len(threads),
        "embedded_threads": embedded_threads,
        "messages_files_to_create": to_create,
        "messages_files_to_merge": to_merge,
        "messages_files_to_keep": to_keep,
        "merged_messages_added": merged_added_total,
        "total_messages": total_messages,
        "visible_messages": visible_messages,
        "internal_messages": total_messages - visible_messages,
        "roles": dict(roles),
        "index_bytes_before": before_bytes,
        "index_bytes_after_est": est_after_bytes,
        "index_bytes_saved_est": saved_bytes,
        "index_saved_pct_est": round(saved_pct, 2),
        "historical_reports": reports,
    }


def run_apply(threads_file: str, threads_dir: str) -> dict[str, Any]:
    """Atomically migrate v1/partial store to v2 split `messages.json` under proper lock order."""
    if not os.path.isfile(threads_file):
        raise FileNotFoundError(f"threads.json not found: {threads_file}")

    before_bytes = os.path.getsize(threads_file)
    roles: Counter[str] = Counter()
    total_messages = 0
    visible_messages = 0
    embedded_threads = 0
    created_count = 0
    merged_count = 0
    kept_count = 0
    merged_added_total = 0
    thread_ids: list[str] = []

    with thread_store.store_lock(threads_file, exclusive=True):
        raw_data, before_bytes = _read_raw_store_json(threads_file)
        source_version = int(raw_data.get("version", 1))
        store = thread_store.read_store_unlocked(threads_file)

        for th in store["threads"]:
            tid = str(th.get("id") or "").strip()
            if not tid:
                raise ValueError("Thread entry in threads.json is missing a non-empty 'id'")
            thread_ids.append(tid)
            has_embedded_key = "messages" in th
            if has_embedded_key:
                embedded_threads += 1
            raw_embedded = th.get("messages") if isinstance(th.get("messages"), list) else []
            embedded_msgs = [copy.deepcopy(m) for m in raw_embedded if isinstance(m, dict)]

            mp = thread_store.messages_file_path(tid, data_path=threads_file, threads_dir=threads_dir)
            mp_existed = os.path.isfile(mp)

            if not mp_existed:
                with thread_store.messages_lock(mp, exclusive=True):
                    # Re-check inside lock in case of concurrent creation
                    if not os.path.isfile(mp):
                        doc = {
                            "version": thread_store.MESSAGES_VERSION,
                            "thread_id": tid,
                            "next_seq": max(1, _max_msg_num(embedded_msgs) + 1),
                            "messages": embedded_msgs,
                        }
                        thread_store.write_messages_atomic_unlocked(mp, doc)
                        final_msgs = doc["messages"]
                        created_count += 1
                    else:
                        existing_doc = thread_store.read_messages_unlocked(mp, tid=tid)
                        merged_msgs, added = merge_messages(existing_doc["messages"], embedded_msgs)
                        if added > 0:
                            existing_doc["messages"] = merged_msgs
                            existing_doc["next_seq"] = max(existing_doc["next_seq"], _max_msg_num(merged_msgs) + 1)
                            thread_store.write_messages_atomic_unlocked(mp, existing_doc)
                            merged_count += 1
                            merged_added_total += added
                        else:
                            kept_count += 1
                        final_msgs = merged_msgs
            else:
                if embedded_msgs:
                    with thread_store.messages_lock(mp, exclusive=True):
                        existing_doc = thread_store.read_messages_unlocked(mp, tid=tid)
                        merged_msgs, added = merge_messages(existing_doc["messages"], embedded_msgs)
                        if added > 0:
                            existing_doc["messages"] = merged_msgs
                            existing_doc["next_seq"] = max(existing_doc["next_seq"], _max_msg_num(merged_msgs) + 1)
                            thread_store.write_messages_atomic_unlocked(mp, existing_doc)
                            merged_count += 1
                            merged_added_total += added
                        else:
                            kept_count += 1
                        final_msgs = merged_msgs
                else:
                    with thread_store.messages_lock(mp, exclusive=False):
                        existing_doc = thread_store.read_messages_unlocked(mp, tid=tid)
                        final_msgs = existing_doc["messages"]
                    kept_count += 1

            total_messages += len(final_msgs)
            visible_messages += sum(1 for m in final_msgs if thread_store.is_visible_role(m.get("role")))
            roles.update(_role_counts(final_msgs))

            thread_store.refresh_thread_index_stats(th, final_msgs)
            th.pop("messages", None)

        thread_store.write_store_atomic_unlocked(threads_file, store)

    after_bytes = os.path.getsize(threads_file)
    saved_bytes = before_bytes - after_bytes
    saved_pct = (saved_bytes / before_bytes * 100.0) if before_bytes > 0 else 0.0
    reports = scan_historical_reports(threads_dir, thread_ids)

    return {
        "mode": "apply",
        "threads_file": threads_file,
        "threads_dir": threads_dir,
        "source_version": source_version,
        "target_version": thread_store.STORE_VERSION,
        "thread_count": len(thread_ids),
        "embedded_threads_stripped": embedded_threads,
        "messages_files_created": created_count,
        "messages_files_merged": merged_count,
        "messages_files_kept": kept_count,
        "merged_messages_added": merged_added_total,
        "total_messages": total_messages,
        "visible_messages": visible_messages,
        "internal_messages": total_messages - visible_messages,
        "roles": dict(roles),
        "index_bytes_before": before_bytes,
        "index_bytes_after": after_bytes,
        "index_bytes_saved": saved_bytes,
        "index_saved_pct": round(saved_pct, 2),
        "historical_reports": reports,
    }


def run_verify(
    threads_file: str,
    threads_dir: str,
    *,
    before_bytes: int | None = None,
) -> dict[str, Any]:
    """Read-only validation of v2 index + per-thread `messages.json` parity."""
    errors: list[str] = []
    roles: Counter[str] = Counter()
    total_messages = 0
    visible_messages = 0
    thread_ids: list[str] = []

    if not os.path.isfile(threads_file):
        return {
            "mode": "verify",
            "ok": False,
            "threads_file": threads_file,
            "threads_dir": threads_dir,
            "errors": [f"threads.json not found: {threads_file}"],
        }

    after_bytes = os.path.getsize(threads_file)
    try:
        with open(threads_file, "r", encoding="utf-8") as fh:
            raw_data = json.load(fh)
    except (OSError, ValueError) as exc:
        return {
            "mode": "verify",
            "ok": False,
            "threads_file": threads_file,
            "threads_dir": threads_dir,
            "errors": [f"Failed to parse threads.json: {exc}"],
        }

    if not isinstance(raw_data, dict):
        errors.append("threads.json root must be a JSON object")
        raw_threads: list[Any] = []
    else:
        ver = raw_data.get("version")
        if ver != thread_store.STORE_VERSION:
            errors.append(f"threads.json version must be {thread_store.STORE_VERSION}, got {ver!r}")
        raw_threads = raw_data.get("threads")
        if not isinstance(raw_threads, list):
            errors.append("threads.json 'threads' must be a JSON array")
            raw_threads = []

    seen_tids: set[str] = set()
    for idx, th in enumerate(raw_threads):
        if not isinstance(th, dict):
            errors.append(f"threads[{idx}] is not a JSON object")
            continue
        tid = str(th.get("id") or "").strip()
        if not tid:
            errors.append(f"threads[{idx}] missing non-empty 'id'")
            continue
        if tid in seen_tids:
            errors.append(f"Duplicate thread id in index: {tid}")
        seen_tids.add(tid)
        thread_ids.append(tid)

        if "messages" in th:
            errors.append(f"{tid}: embedded 'messages' key still present in state/threads.json")

        mp = thread_store.messages_file_path(tid, data_path=threads_file, threads_dir=threads_dir)
        if not os.path.isfile(mp):
            errors.append(f"{tid}: missing per-thread messages file: {mp}")
            continue

        try:
            with open(mp, "r", encoding="utf-8") as fh:
                mdoc = json.load(fh)
        except (OSError, ValueError) as exc:
            errors.append(f"{tid}: invalid JSON in {mp}: {exc}")
            continue

        if not isinstance(mdoc, dict):
            errors.append(f"{tid}: messages.json root must be a JSON object")
            continue
        if mdoc.get("version") != thread_store.MESSAGES_VERSION:
            errors.append(
                f"{tid}: messages.json version must be {thread_store.MESSAGES_VERSION}, got {mdoc.get('version')!r}"
            )
        if str(mdoc.get("thread_id") or "") != tid:
            errors.append(f"{tid}: messages.json thread_id={mdoc.get('thread_id')!r} does not match {tid!r}")
        msgs = mdoc.get("messages")
        if not isinstance(msgs, list) or not all(isinstance(m, dict) for m in msgs):
            errors.append(f"{tid}: messages.json 'messages' must be a list of objects")
            continue
        min_next_seq = _max_msg_num(msgs) + 1
        next_seq = mdoc.get("next_seq")
        if not isinstance(next_seq, int) or next_seq < min_next_seq:
            errors.append(f"{tid}: messages.json next_seq={next_seq!r} must be int >= {min_next_seq}")

        total_messages += len(msgs)
        visible_messages += sum(1 for m in msgs if thread_store.is_visible_role(m.get("role")))
        roles.update(_role_counts(msgs))

        expected = copy.deepcopy(th)
        expected.pop("messages", None)
        thread_store.refresh_thread_index_stats(expected, msgs)
        for key in INDEX_STAT_KEYS:
            in_actual = key in th
            in_expected = key in expected
            if in_actual != in_expected or th.get(key) != expected.get(key):
                errors.append(
                    f"{tid}: index stat '{key}' mismatch (index={th.get(key)!r}, expected={expected.get(key)!r})"
                )

    reports = scan_historical_reports(threads_dir, thread_ids)
    result: dict[str, Any] = {
        "mode": "verify",
        "ok": len(errors) == 0,
        "threads_file": threads_file,
        "threads_dir": threads_dir,
        "thread_count": len(thread_ids),
        "total_messages": total_messages,
        "visible_messages": visible_messages,
        "internal_messages": total_messages - visible_messages,
        "roles": dict(roles),
        "index_bytes_after": after_bytes,
        "historical_reports": reports,
        "errors": errors,
    }
    if before_bytes is not None:
        saved = before_bytes - after_bytes
        result["index_bytes_before"] = before_bytes
        result["index_bytes_saved"] = saved
        result["index_saved_pct"] = round((saved / before_bytes * 100.0) if before_bytes > 0 else 0.0, 2)
    return result


def _print_dry_run(res: dict[str, Any]) -> None:
    rep = res["historical_reports"]
    print(f"[migrate-v2][dry-run] Index file : {res['threads_file']}")
    print(f"[migrate-v2][dry-run] Threads dir: {res['threads_dir']}")
    print(
        f"[migrate-v2][dry-run] Schema     : v{res['source_version']} -> v{res['target_version']} "
        f"(threads={res['thread_count']}, embedded_threads={res['embedded_threads']})"
    )
    print(
        f"[migrate-v2][dry-run] Plan       : create={res['messages_files_to_create']}, "
        f"merge={res['messages_files_to_merge']} (+{res['merged_messages_added']} msg), "
        f"keep={res['messages_files_to_keep']}"
    )
    print(
        f"[migrate-v2][dry-run] Messages   : total={res['total_messages']}, "
        f"visible={res['visible_messages']}, internal={res['internal_messages']}"
    )
    print(f"[migrate-v2][dry-run] Roles      : {_format_roles(res['roles'])}")
    print(
        f"[migrate-v2][dry-run] Index size : {_format_bytes(res['index_bytes_before'])} -> "
        f"~{_format_bytes(res['index_bytes_after_est'])} "
        f"(est. delta {-res['index_bytes_saved_est']:+d} B, saved {res['index_saved_pct_est']:.1f}%)"
    )
    print(
        f"[migrate-v2][dry-run] Historical reports preserved read-only: {rep['total']} file(s) "
        f"({rep['reports_md']} reports.md, {rep['last_report_md']} last-report.md)"
    )
    print("[migrate-v2][dry-run] ZERO files were modified.")


def _print_apply(res: dict[str, Any]) -> None:
    rep = res["historical_reports"]
    print(f"[migrate-v2][apply] Index file : {res['threads_file']}")
    print(f"[migrate-v2][apply] Threads dir: {res['threads_dir']}")
    print(
        f"[migrate-v2][apply] Migrated   : v{res['source_version']} -> v{res['target_version']} "
        f"(threads={res['thread_count']}, embedded_stripped={res['embedded_threads_stripped']})"
    )
    print(
        f"[migrate-v2][apply] Per-thread : created={res['messages_files_created']}, "
        f"merged={res['messages_files_merged']} (+{res['merged_messages_added']} msg), "
        f"kept={res['messages_files_kept']}"
    )
    print(
        f"[migrate-v2][apply] Messages   : total={res['total_messages']}, "
        f"visible={res['visible_messages']}, internal={res['internal_messages']}"
    )
    print(f"[migrate-v2][apply] Roles      : {_format_roles(res['roles'])}")
    print(
        f"[migrate-v2][apply] Index size : {_format_bytes(res['index_bytes_before'])} -> "
        f"{_format_bytes(res['index_bytes_after'])} "
        f"(saved {res['index_bytes_saved']} B / {res['index_saved_pct']:.1f}%)"
    )
    print(
        f"[migrate-v2][apply] Historical reports preserved read-only: {rep['total']} file(s) "
        f"({rep['reports_md']} reports.md, {rep['last_report_md']} last-report.md)"
    )


def _print_verify(res: dict[str, Any]) -> None:
    if not res["ok"]:
        for err in res.get("errors") or []:
            print(f"[migrate-v2][verify][FAIL] {err}", file=sys.stderr)
        print(
            f"[migrate-v2][verify] FAILED: {len(res.get('errors') or [])} error(s) detected.",
            file=sys.stderr,
        )
        return
    rep = res["historical_reports"]
    if "index_bytes_before" in res:
        size_str = (
            f"{_format_bytes(res['index_bytes_before'])} -> {_format_bytes(res['index_bytes_after'])} "
            f"(saved {res['index_bytes_saved']} B / {res['index_saved_pct']:.1f}%)"
        )
    else:
        size_str = _format_bytes(res["index_bytes_after"])
    print(
        f"[migrate-v2][verify] PASS: version=2, embedded_messages=0, "
        f"threads={res['thread_count']}, total_messages={res['total_messages']}, "
        f"visible_messages={res['visible_messages']}, internal_messages={res['internal_messages']}"
    )
    print(f"[migrate-v2][verify] Roles      : {_format_roles(res['roles'])}")
    print(f"[migrate-v2][verify] Index size : {size_str}")
    print(
        f"[migrate-v2][verify] Historical reports preserved read-only: {rep['total']} file(s) "
        f"({rep['reports_md']} reports.md, {rep['last_report_md']} last-report.md)"
    )


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Migrate legacy v1 embedded threads.json messages to v2 per-thread messages.json.",
    )
    parser.add_argument("--super-home", help="Workspace root directory (default: $SUPER_HOME or ~/super)")
    parser.add_argument("--threads-file", help="Explicit path to state/threads.json")
    parser.add_argument("--threads-dir", help="Explicit path to threads/ directory")
    parser.add_argument(
        "--dry-run",
        action="store_true",
        help="Preview migration stats without modifying any files (default when no mode is given)",
    )
    parser.add_argument(
        "--apply",
        action="store_true",
        help="Apply v1 -> v2 split migration atomically (idempotent)",
    )
    parser.add_argument(
        "--verify",
        action="store_true",
        help="Verify v2 index and per-thread messages.json consistency (can be combined with --apply)",
    )
    parser.add_argument(
        "--json",
        action="store_true",
        help="Emit machine-readable JSON summary on stdout",
    )
    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)

    if args.dry_run and (args.apply or args.verify):
        parser.error("--dry-run cannot be combined with --apply or --verify")

    do_apply = bool(args.apply)
    do_verify = bool(args.verify)
    do_dry_run = bool(args.dry_run) or (not do_apply and not do_verify)

    threads_file, threads_dir = resolve_paths(
        super_home=args.super_home,
        threads_file=args.threads_file,
        threads_dir=args.threads_dir,
    )

    try:
        if do_dry_run:
            res = run_dry_run(threads_file, threads_dir)
            if args.json:
                print(json.dumps(res, ensure_ascii=False, indent=2))
            else:
                _print_dry_run(res)
            return 0

        apply_res: dict[str, Any] | None = None
        if do_apply:
            apply_res = run_apply(threads_file, threads_dir)
            if not args.json:
                _print_apply(apply_res)

        if do_verify:
            before_bytes = apply_res["index_bytes_before"] if apply_res else None
            verify_res = run_verify(threads_file, threads_dir, before_bytes=before_bytes)
            if args.json:
                out = {"apply": apply_res, "verify": verify_res} if apply_res else verify_res
                print(json.dumps(out, ensure_ascii=False, indent=2))
            else:
                _print_verify(verify_res)
            return 0 if verify_res["ok"] else 1

        if args.json and apply_res is not None:
            print(json.dumps(apply_res, ensure_ascii=False, indent=2))
        return 0
    except (FileNotFoundError, ValueError, OSError) as exc:
        print(f"[migrate-v2][ERROR] {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())

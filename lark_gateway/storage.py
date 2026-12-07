"""SQLite WAL state store for Herdr Super Lark Gateway.

100% schema-compatible with existing `state.db` files:
- kv_state            persistent bridge event cursor (`boot_id`, `last_seq`)
- seen_messages       message deduplication across reconnects/restarts
- seen_reactions      reaction deduplication
- triage_drafts       atomic pending -> sending -> sent / skipped draft queue
- agent_sessions      optional headless agy conversation tracking
- lark_super_requests FIFO delivery queue for resident Super
- super_requests      secondary request log table
"""

from __future__ import annotations

import json
import os
import sqlite3
import time
from pathlib import Path
from typing import Any, Optional

SCHEMA_SQL = """
CREATE TABLE IF NOT EXISTS kv_state (
    k TEXT PRIMARY KEY,
    v TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS seen_messages (
    chat_id TEXT NOT NULL,
    msg_id TEXT NOT NULL,
    seen_at REAL NOT NULL,
    PRIMARY KEY (chat_id, msg_id)
);

CREATE TABLE IF NOT EXISTS seen_reactions (
    msg_id TEXT NOT NULL,
    from_id TEXT NOT NULL,
    reaction_type TEXT NOT NULL,
    seen_at REAL NOT NULL,
    PRIMARY KEY (msg_id, from_id, reaction_type)
);

CREATE TABLE IF NOT EXISTS triage_drafts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    status TEXT NOT NULL DEFAULT 'pending',
    source_chat_id TEXT NOT NULL,
    source_chat_name TEXT NOT NULL DEFAULT '',
    source_chat_type INTEGER NOT NULL DEFAULT 0,
    source_msg_id TEXT NOT NULL DEFAULT '',
    source_anchor TEXT NOT NULL DEFAULT '',
    sender_id TEXT NOT NULL DEFAULT '',
    sender_name TEXT NOT NULL DEFAULT '',
    original_content TEXT NOT NULL DEFAULT '',
    summary TEXT NOT NULL DEFAULT '',
    draft_reply TEXT NOT NULL DEFAULT '',
    sent_text TEXT NOT NULL DEFAULT '',
    sent_msg_id TEXT NOT NULL DEFAULT '',
    created_at REAL NOT NULL,
    handled_at REAL
);
CREATE INDEX IF NOT EXISTS ix_triage_status ON triage_drafts(status);
CREATE INDEX IF NOT EXISTS ix_triage_source_msg ON triage_drafts(source_chat_id, source_msg_id);

CREATE TABLE IF NOT EXISTS agent_sessions (
    session_key TEXT PRIMARY KEY,
    conversation_id TEXT NOT NULL DEFAULT '',
    started INTEGER NOT NULL DEFAULT 0,
    updated_at REAL NOT NULL
);

CREATE TABLE IF NOT EXISTS lark_super_requests (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    kind TEXT NOT NULL,
    chat_id TEXT NOT NULL,
    anchor TEXT NOT NULL DEFAULT '',
    msg_id TEXT NOT NULL DEFAULT '',
    prompt TEXT NOT NULL,
    event_json TEXT NOT NULL DEFAULT '{}',
    status TEXT NOT NULL DEFAULT 'queued',
    response TEXT NOT NULL DEFAULT '',
    error TEXT NOT NULL DEFAULT '',
    created_at REAL NOT NULL,
    handled_at REAL
);
CREATE INDEX IF NOT EXISTS ix_lark_super_req_status ON lark_super_requests(status);

CREATE TABLE IF NOT EXISTS super_requests (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    chat_id TEXT NOT NULL,
    anchor TEXT NOT NULL DEFAULT '',
    msg_id TEXT NOT NULL DEFAULT '',
    prompt TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'queued',
    response TEXT NOT NULL DEFAULT '',
    error TEXT NOT NULL DEFAULT '',
    created_at REAL NOT NULL,
    handled_at REAL
);
CREATE INDEX IF NOT EXISTS ix_super_req_status ON super_requests(status);
"""


class GatewayStorage:
    """SQLite WAL state store for Lark Gateway."""

    def __init__(self, db_path: Path | str):
        self.db_path = Path(db_path)
        self.db_path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
        self.conn = sqlite3.connect(str(self.db_path), check_same_thread=False)
        self.conn.row_factory = sqlite3.Row
        self.conn.execute("PRAGMA journal_mode=WAL;")
        self.conn.executescript(SCHEMA_SQL)
        self.conn.commit()
        try:
            os.chmod(self.db_path, 0o600)
        except OSError:
            pass

    def close(self) -> None:
        self.conn.close()

    # ---- KV cursor ----
    def kv_get(self, key: str, default: str = "") -> str:
        row = self.conn.execute("SELECT v FROM kv_state WHERE k = ?", (key,)).fetchone()
        return row["v"] if row else default

    def kv_set(self, key: str, val: str) -> None:
        self.conn.execute(
            "INSERT INTO kv_state(k, v) VALUES(?, ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v",
            (key, str(val)),
        )
        self.conn.commit()

    def get_cursor(self) -> tuple[str, int]:
        boot_id = self.kv_get("boot_id", "")
        try:
            seq = int(self.kv_get("last_seq", "0") or 0)
        except ValueError:
            seq = 0
        return boot_id, seq

    def set_cursor(self, boot_id: str, seq: int) -> None:
        self.conn.execute(
            "INSERT INTO kv_state(k, v) VALUES(?, ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v",
            ("boot_id", str(boot_id or "")),
        )
        self.conn.execute(
            "INSERT INTO kv_state(k, v) VALUES(?, ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v",
            ("last_seq", str(int(seq or 0))),
        )
        self.conn.commit()

    def pending_counts(self) -> dict[str, int]:
        drafts = int(
            self.conn.execute("SELECT COUNT(*) FROM triage_drafts WHERE status = 'pending'").fetchone()[0]
        )
        reqs = int(
            self.conn.execute(
                "SELECT COUNT(*) FROM lark_super_requests WHERE status IN ('queued', 'running')"
            ).fetchone()[0]
        )
        super_reqs = int(
            self.conn.execute(
                "SELECT COUNT(*) FROM super_requests WHERE status IN ('queued', 'running')"
            ).fetchone()[0]
        )
        return {
            "drafts_pending": drafts,
            "requests_pending": reqs,
            "super_requests_pending": super_reqs,
        }

    # ---- Message & reaction dedup ----
    def mark_seen(self, chat_id: str, msg_id: str) -> bool:
        """Return True on first observation of `(chat_id, msg_id)`; False if already seen."""
        if not msg_id:
            return True
        cur = self.conn.execute(
            "INSERT OR IGNORE INTO seen_messages(chat_id, msg_id, seen_at) VALUES(?, ?, ?)",
            (str(chat_id), str(msg_id), time.time()),
        )
        self.conn.commit()
        return cur.rowcount == 1

    def mark_reaction_seen(self, msg_id: str, from_id: str, reaction_type: str) -> bool:
        """Return True on first observation of `(msg_id, from_id, reaction_type)`; False otherwise."""
        mid = str(msg_id or "").strip()
        fid = str(from_id or "").strip()
        rtype = str(reaction_type or "").strip()
        if not mid or not fid or not rtype:
            return False
        cur = self.conn.execute(
            "INSERT OR IGNORE INTO seen_reactions(msg_id, from_id, reaction_type, seen_at) VALUES(?, ?, ?, ?)",
            (mid, fid, rtype, time.time()),
        )
        self.conn.commit()
        return cur.rowcount == 1

    # ---- Pending draft queue ----
    def draft_add(
        self,
        *,
        source_chat_id: str,
        source_chat_name: str,
        source_chat_type: int,
        source_msg_id: str,
        source_anchor: str,
        sender_id: str,
        sender_name: str,
        original_content: str,
        summary: str,
        draft_reply: str,
    ) -> Optional[int]:
        chat_id = str(source_chat_id)
        msg_id = str(source_msg_id or "")
        if msg_id:
            dup = self.conn.execute(
                "SELECT id FROM triage_drafts WHERE source_chat_id = ? AND source_msg_id = ?",
                (chat_id, msg_id),
            ).fetchone()
            if dup is not None:
                return None
        cur = self.conn.execute(
            """INSERT INTO triage_drafts(
                status, source_chat_id, source_chat_name, source_chat_type,
                source_msg_id, source_anchor, sender_id, sender_name,
                original_content, summary, draft_reply, created_at
            ) VALUES('pending', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)""",
            (
                chat_id,
                source_chat_name or "",
                int(source_chat_type or 0),
                msg_id,
                source_anchor or "",
                str(sender_id or ""),
                sender_name or "",
                original_content or "",
                summary or "",
                draft_reply or "",
                time.time(),
            ),
        )
        self.conn.commit()
        return int(cur.lastrowid)

    def draft_get(self, draft_id: int) -> Optional[dict[str, Any]]:
        row = self.conn.execute("SELECT * FROM triage_drafts WHERE id = ?", (int(draft_id),)).fetchone()
        return dict(row) if row else None

    def draft_list(self, status: str = "pending", limit: int = 20) -> list[dict[str, Any]]:
        if status:
            rows = self.conn.execute(
                "SELECT * FROM triage_drafts WHERE status = ? ORDER BY id ASC LIMIT ?",
                (status, int(limit)),
            ).fetchall()
        else:
            rows = self.conn.execute(
                "SELECT * FROM triage_drafts ORDER BY id ASC LIMIT ?",
                (int(limit),),
            ).fetchall()
        return [dict(r) for r in rows]

    def draft_claim_for_send(self, draft_id: int) -> tuple[str, Optional[dict[str, Any]]]:
        """Atomically transition `pending -> sending` to prevent concurrent/duplicate sends."""
        cur = self.conn.execute(
            "UPDATE triage_drafts SET status = 'sending' WHERE id = ? AND status = 'pending'",
            (int(draft_id),),
        )
        self.conn.commit()
        row = self.draft_get(draft_id)
        if row is None:
            return "not_found", None
        if cur.rowcount == 1:
            return "ok", row
        return f"already_{row['status']}", row

    def draft_mark_sent(self, draft_id: int, sent_text: str, sent_msg_id: str = "") -> None:
        self.conn.execute(
            "UPDATE triage_drafts SET status = 'sent', sent_text = ?, sent_msg_id = ?, handled_at = ? WHERE id = ?",
            (sent_text or "", str(sent_msg_id or ""), time.time(), int(draft_id)),
        )
        self.conn.commit()

    def draft_release_sending(self, draft_id: int) -> None:
        self.conn.execute(
            "UPDATE triage_drafts SET status = 'pending' WHERE id = ? AND status = 'sending'",
            (int(draft_id),),
        )
        self.conn.commit()

    def draft_skip(self, draft_id: int) -> tuple[str, Optional[dict[str, Any]]]:
        cur = self.conn.execute(
            "UPDATE triage_drafts SET status = 'skipped', handled_at = ? WHERE id = ? AND status = 'pending'",
            (time.time(), int(draft_id)),
        )
        self.conn.commit()
        row = self.draft_get(draft_id)
        if row is None:
            return "not_found", None
        if cur.rowcount == 1:
            return "skipped", row
        return f"already_{row['status']}", row

    # ---- Optional headless agy sessions ----
    def session_get(self, session_key: str) -> dict[str, Any]:
        row = self.conn.execute(
            "SELECT conversation_id, started FROM agent_sessions WHERE session_key = ?",
            (session_key,),
        ).fetchone()
        if not row:
            return {"id": "", "started": False}
        return {"id": row["conversation_id"] or "", "started": bool(row["started"])}

    def session_upsert(self, session_key: str, conversation_id: str, started: bool) -> None:
        self.conn.execute(
            """INSERT INTO agent_sessions(session_key, conversation_id, started, updated_at)
               VALUES(?, ?, ?, ?)
               ON CONFLICT(session_key) DO UPDATE SET
                   conversation_id = excluded.conversation_id,
                   started = excluded.started,
                   updated_at = excluded.updated_at""",
            (session_key, str(conversation_id or ""), 1 if started else 0, time.time()),
        )
        self.conn.commit()

    def session_reset(self, session_key: str) -> None:
        self.conn.execute("DELETE FROM agent_sessions WHERE session_key = ?", (session_key,))
        self.conn.commit()

    # ---- Resident Super delivery queue ----
    def lark_req_add(
        self,
        kind: str,
        chat_id: str,
        anchor: str,
        msg_id: str,
        prompt: str,
        event: dict[str, Any],
    ) -> int:
        cur = self.conn.execute(
            """INSERT INTO lark_super_requests(kind, chat_id, anchor, msg_id, prompt, event_json, status, created_at)
               VALUES(?, ?, ?, ?, ?, ?, 'queued', ?)""",
            (
                str(kind),
                str(chat_id),
                str(anchor or ""),
                str(msg_id or ""),
                prompt,
                json.dumps(event or {}, ensure_ascii=False),
                time.time(),
            ),
        )
        self.conn.commit()
        return int(cur.lastrowid)

    def lark_req_update(self, req_id: int, status: str, response: str = "", error: str = "") -> None:
        handled = time.time() if status in ("done", "failed") else None
        self.conn.execute(
            "UPDATE lark_super_requests SET status = ?, response = ?, error = ?, handled_at = COALESCE(?, handled_at) WHERE id = ?",
            (status, response or "", error or "", handled, int(req_id)),
        )
        self.conn.commit()

    def lark_req_pending(self) -> list[dict[str, Any]]:
        rows = self.conn.execute(
            "SELECT * FROM lark_super_requests WHERE status IN ('queued', 'running') ORDER BY id ASC"
        ).fetchall()
        return [dict(r) for r in rows]

    def lark_req_get(self, req_id: int) -> Optional[dict[str, Any]]:
        row = self.conn.execute("SELECT * FROM lark_super_requests WHERE id = ?", (int(req_id),)).fetchone()
        return dict(row) if row else None

    # ---- Secondary super request queue ----
    def super_req_add(self, chat_id: str, anchor: str, msg_id: str, prompt: str) -> int:
        cur = self.conn.execute(
            "INSERT INTO super_requests(chat_id, anchor, msg_id, prompt, status, created_at) VALUES(?, ?, ?, ?, 'queued', ?)",
            (str(chat_id), str(anchor or ""), str(msg_id or ""), prompt, time.time()),
        )
        self.conn.commit()
        return int(cur.lastrowid)

    def super_req_update(self, req_id: int, status: str, response: str = "", error: str = "") -> None:
        handled = time.time() if status in ("done", "failed") else None
        self.conn.execute(
            "UPDATE super_requests SET status = ?, response = ?, error = ?, handled_at = COALESCE(?, handled_at) WHERE id = ?",
            (status, response or "", error or "", handled, int(req_id)),
        )
        self.conn.commit()

    def super_req_pending(self) -> list[dict[str, Any]]:
        rows = self.conn.execute(
            "SELECT * FROM super_requests WHERE status IN ('queued', 'running') ORDER BY id ASC"
        ).fetchall()
        return [dict(r) for r in rows]

    def super_req_get(self, req_id: int) -> Optional[dict[str, Any]]:
        row = self.conn.execute("SELECT * FROM super_requests WHERE id = ?", (int(req_id),)).fetchone()
        return dict(row) if row else None


# Compatibility alias
BrainStorage = GatewayStorage

"""Read-only loader for Super board summary, configured `context_files`, and `team ls`."""

from __future__ import annotations

import json
import os
import subprocess
import time
from pathlib import Path
from typing import Any, Callable

from lib import super_config

WORKING_LABEL = "进行中"


def _read_bounded(path: Path, max_chars: int) -> str:
    try:
        text = path.read_text(encoding="utf-8").strip()
    except OSError:
        return ""
    if len(text) <= max_chars:
        return text
    return text[:max_chars].rstrip() + "\n...(截断)"


def _threads_summary(path: Path, max_chars: int) -> str:
    """Format board Threads one per line: working first, then newest updated_at; omits meta and done."""
    try:
        data = json.loads(path.read_text(encoding="utf-8") or "{}")
    except (OSError, ValueError):
        return ""
    threads = data.get("threads") if isinstance(data, dict) else None
    if not isinstance(threads, list):
        return ""
    listed = [t for t in threads if isinstance(t, dict)]
    listed.sort(key=lambda t: str(t.get("updated_at", "")), reverse=True)
    listed.sort(key=lambda t: t.get("working") is not True)
    rows = []
    for t in listed:
        preview = ""
        raw_prev = t.get("preview")
        if isinstance(raw_prev, dict):
            text = " ".join(str(raw_prev.get("text") or "").split())
            if text:
                who = str(raw_prev.get("who") or "").strip()
                preview = (f"{who}: {text}" if who else text)[:80]
        elif isinstance(raw_prev, str):
            text = " ".join(raw_prev.split())
            if text:
                preview = text[:80]
        if not preview:
            summary = " ".join(str(t.get("summary") or "").split())
            if summary:
                preview = summary[:80]
        tag = f" [{WORKING_LABEL}]" if t.get("working") is True else ""
        line = f"- {t.get('id')}{tag} {t.get('title', '')}"
        rows.append(line + (f" — {preview}" if preview else ""))
    text = "\n".join(rows)
    if len(text) > max_chars:
        text = text[:max_chars].rstrip() + "\n...(截断)"
    return text


def _default_team_bin(super_dir: Path) -> str:
    engine_team = os.path.join(super_config.ENGINE_DIR, "bin", "team")
    if os.path.isfile(engine_team):
        return engine_team
    ws_team = str(super_dir / "bin" / "team")
    if os.path.isfile(ws_team):
        return ws_team
    return engine_team


class SuperContextProvider:
    def __init__(
        self,
        super_dir: Path | str | None = None,
        team_bin: str = "",
        ttl_seconds: float = 30.0,
        team_ls_runner: Callable[[], str] | None = None,
        cfg: dict[str, Any] | None = None,
    ):
        resolved_home = super_config.get_super_home(str(super_dir) if super_dir else None)
        self.super_dir = Path(resolved_home)
        self.team_bin = str(team_bin or "").strip() or _default_team_bin(self.super_dir)
        self.ttl_seconds = float(ttl_seconds)
        self.team_ls_runner = team_ls_runner
        self._ws_cfg = cfg
        self._cached_at = 0.0
        self._cached_text = ""

    def _run_team_ls(self) -> str:
        if self.team_ls_runner is not None:
            try:
                return str(self.team_ls_runner() or "").strip()
            except Exception:
                return ""
        tb = Path(self.team_bin)
        if not tb.is_file():
            return ""
        try:
            ws_cfg = self._ws_cfg if self._ws_cfg is not None else super_config.load_config(str(self.super_dir))
            env = super_config.build_herdr_env(cfg=ws_cfg)
            env["SUPER_HOME"] = str(self.super_dir)
            proc = subprocess.run(
                [str(tb), "ls"],
                capture_output=True,
                text=True,
                timeout=5,
                cwd=str(self.super_dir),
                env=env,
            )
            if proc.returncode == 0:
                return (proc.stdout or "").strip()[:1500]
        except Exception:
            pass
        return ""

    def build(self, *, force: bool = False) -> str:
        now = time.monotonic()
        if not force and self._cached_text and (now - self._cached_at) < self.ttl_seconds:
            return self._cached_text

        sections: list[str] = []
        threads_path = Path(super_config.threads_file(str(self.super_dir)))
        board = _threads_summary(threads_path, 2600)
        if board:
            sections.append("### Super 看板 Thread（state/threads.json，进行中的在前）\n" + board)

        ws_cfg = self._ws_cfg if self._ws_cfg is not None else super_config.load_config(str(self.super_dir))
        ctx_paths = super_config.resolve_context_files(str(self.super_dir), cfg=ws_cfg)
        for abs_path in ctx_paths:
            p = Path(abs_path)
            if not p.is_file():
                continue
            try:
                rel = os.path.relpath(str(p), str(self.super_dir)).replace(os.sep, "/")
            except ValueError:
                rel = p.name
            if rel.startswith(".."):
                rel = str(p)
            limit = 2200 if rel.endswith("projects/README.md") else (1200 if rel == "context/README.md" else 1800)
            body = _read_bounded(p, limit)
            if body:
                sections.append(f"### 工作区上下文 ({rel})\n{body}")

        live_team = self._run_team_ls()
        if live_team:
            sections.append("### 实时运行中的 Agent 状态 (team ls)\n" + live_team)

        if not sections:
            return ""
        block = "<super_context>\n" + "\n\n".join(sections) + "\n</super_context>"
        self._cached_text = block
        self._cached_at = now
        return block

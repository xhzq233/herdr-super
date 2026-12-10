"""Unified configuration, path resolution, herdr discovery, and role rendering for Herdr Super.

Pure Python 3.8+ standard library with zero third-party dependencies.
"""

from __future__ import annotations

import contextlib
import copy
import json
import os
import re
import shlex
import stat
import sys
import tempfile
from typing import Any

ENGINE_DIR = os.path.dirname(os.path.dirname(os.path.realpath(__file__)))

ROLE_NAME_RE = re.compile(r"^[A-Za-z0-9_-]+$")

DEFAULT_CONTEXT_FILES: tuple[str, ...] = (
    "context/README.md",
    "context/projects/README.md",
    "context/infra/README.md",
)

WORKSPACE_DIRS: tuple[str, ...] = (
    "state",
    "state/inbox",
    "state/media",
    "threads",
    "threads/uploads",
    "jobs",
    "context",
    "context/projects",
    "context/infra",
    "roles",
    "roles/super",
)

DEFAULT_CONFIG: dict[str, Any] = {
    "local_machine": "local",
    "herdr_session": "",
    "herdr_bin": "herdr",
    "super_agent_name": "super",
    "super": {
        "kind": "agy",
        "model": "gemini-2.5-pro",
        "effort": "",
        "extra_args": ["--dangerously-skip-permissions"],
        "models": {
            "agy": ["gemini-2.5-pro"],
            "claude": ["opus", "sonnet"],
        },
        "efforts": {
            "agy": ["", "low", "medium", "high", "xhigh", "max"],
            "claude": ["", "low", "medium", "high", "xhigh", "max"],
        },
        "model_filter": {
            "include_overflow": False,
            "include_lightweight": False,
            "exclude_patterns": [],
            "include_models": [],
        },
    },
    "levels": {
        "deep": {
            "agy": ["gemini-2.5-pro", None],
            "claude": ["opus", "max"],
        },
        "fast": {
            "agy": ["gemini-2.5-flash", None],
            "claude": ["sonnet", "high"],
        },
    },
    "job_default_model": "gemini-2.5-flash",
    "context_files": list(DEFAULT_CONTEXT_FILES),
    "board": {
        "title": "Herdr Super",
        "timezone": "Asia/Shanghai",
        "extra_context_keys": [],
        "extra_image_roots": ["state/media"],
    },
    "inbox": {
        "dir": "state/inbox",
        "legacy_dirs": [],
        "max_events": 200,
    },
    "lark_gateway": {
        "enabled": False,
        "state_dir": "~/.local/share/herdr-super/lark-gateway",
        "media_dir": "state/media",
        "bridge": {
            "repo": "https://github.com/xhzq233/LarkAgentX",
            "transport": "direct",
            "url": "",
            "token_file": "",
            "ssh": {
                "host": "",
                "local_port": 18766,
                "remote_host": "127.0.0.1",
                "remote_port": 8766,
            },
        },
    },
}


def get_super_home(super_home: str | None = None) -> str:
    """Resolve the workspace root: explicit arg > SUPER_HOME > SUPER_DIR > ~/super."""
    raw = (
        super_home
        or os.environ.get("SUPER_HOME")
        or os.environ.get("SUPER_DIR")
        or os.path.expanduser("~/super")
    )
    return os.path.abspath(os.path.expanduser(str(raw).strip() or "~/super"))


def _deep_merge(base: dict[str, Any], override: dict[str, Any]) -> dict[str, Any]:
    out = copy.deepcopy(base)
    for key, val in override.items():
        if isinstance(val, dict) and isinstance(out.get(key), dict):
            out[key] = _deep_merge(out[key], val)
        else:
            out[key] = copy.deepcopy(val)
    return out


def load_config(super_home: str | None = None) -> dict[str, Any]:
    """Load optional `$SUPER_HOME/super.json` and deep-merge with defaults."""
    cfg = copy.deepcopy(DEFAULT_CONFIG)
    home = get_super_home(super_home)
    cfg_path = os.path.join(home, "super.json")
    if os.path.isfile(cfg_path):
        try:
            with open(cfg_path, "r", encoding="utf-8") as fh:
                user_cfg = json.load(fh)
            if isinstance(user_cfg, dict):
                cfg = _deep_merge(cfg, user_cfg)
        except (OSError, ValueError):
            pass

    env_herdr_bin = (os.environ.get("HERDR_BIN") or "").strip()
    if env_herdr_bin:
        cfg["herdr_bin"] = env_herdr_bin
    elif not str(cfg.get("herdr_bin") or "").strip():
        cfg["herdr_bin"] = "herdr"

    if not str(cfg.get("local_machine") or "").strip():
        cfg["local_machine"] = "local"
    if not str(cfg.get("super_agent_name") or "").strip():
        cfg["super_agent_name"] = "super"
    return cfg


def is_local_machine(machine: str | None, cfg: dict[str, Any] | None = None) -> bool:
    """Return True when `machine` refers to the local host."""
    m = str(machine or "").strip().lower()
    if not m:
        return True
    resolved_cfg = cfg if cfg is not None else load_config()
    local_name = str(resolved_cfg.get("local_machine") or "local").strip().lower()
    return m in ("local", local_name)


def _has_explicit_home_env() -> bool:
    return bool((os.environ.get("SUPER_HOME") or "").strip() or (os.environ.get("SUPER_DIR") or "").strip())


def threads_file(super_home: str | None = None) -> str:
    if super_home is None:
        env_tf = (os.environ.get("SUPER_THREADS_FILE") or "").strip()
        if env_tf:
            return os.path.abspath(os.path.expanduser(env_tf))
    return os.path.join(get_super_home(super_home), "state", "threads.json")


def active_thread_file(super_home: str | None = None, threads_path: str | None = None) -> str:
    tp = os.path.abspath(os.path.expanduser(threads_path)) if threads_path else threads_file(super_home)
    return os.path.join(os.path.dirname(tp), "active-thread.json")


def super_session_file(super_home: str | None = None) -> str:
    return os.path.join(get_super_home(super_home), "state", "super-session.json")


def threads_dir(super_home: str | None = None) -> str:
    if super_home is None:
        env_dir = (os.environ.get("SUPER_THREADS_DIR") or "").strip()
        if env_dir:
            return os.path.abspath(os.path.expanduser(env_dir))
    return os.path.join(get_super_home(super_home), "threads")


def jobs_dir(super_home: str | None = None) -> str:
    return os.path.join(get_super_home(super_home), "jobs")


def events_dir(super_home: str | None = None) -> str:
    if super_home is None:
        env_dir = (os.environ.get("SUPER_THREAD_EVENTS_DIR") or "").strip()
        if env_dir:
            return os.path.abspath(os.path.expanduser(env_dir))
    return os.path.join(jobs_dir(super_home), "thread-events")


def super_events_dir(super_home: str | None = None) -> str:
    if super_home is None:
        env_dir = (os.environ.get("SUPER_SUPER_EVENTS_DIR") or "").strip()
        if env_dir:
            return os.path.abspath(os.path.expanduser(env_dir))
    return os.path.join(jobs_dir(super_home), "super-events")


def prompt_lock_file(super_home: str | None = None, threads_path: str | None = None) -> str:
    for key in ("SUPER_PROMPT_LOCK", "PANEL_PROMPT_LOCK_FILE"):
        env_val = (os.environ.get(key) or "").strip()
        if env_val:
            return os.path.abspath(os.path.expanduser(env_val))
    if super_home is None and not _has_explicit_home_env():
        tp = threads_path or (os.environ.get("SUPER_THREADS_FILE") or "").strip()
        if tp:
            return os.path.join(os.path.dirname(os.path.abspath(os.path.expanduser(tp))), "super-prompt.lock")
    return os.path.join(jobs_dir(super_home), "super-prompt.lock")


def deliver_lock_file(super_home: str | None = None, threads_path: str | None = None) -> str:
    env_lock = (os.environ.get("PANEL_DELIVER_LOCK_FILE") or "").strip()
    if env_lock:
        return os.path.abspath(os.path.expanduser(env_lock))
    tp = os.path.abspath(os.path.expanduser(threads_path)) if threads_path else threads_file(super_home)
    return os.path.join(os.path.dirname(tp), "panel-deliver.lock")


def registry_file(super_home: str | None = None) -> str:
    return os.path.join(get_super_home(super_home), "team.jsonl")


def _resolve_rel_to_threads_or_home(
    rel: str,
    *,
    super_home: str | None = None,
    threads_path: str | None = None,
) -> str:
    expanded = os.path.expanduser(rel)
    if os.path.isabs(expanded):
        return os.path.abspath(expanded)
    tp = threads_path
    if not tp and super_home is None and not _has_explicit_home_env():
        tp = (os.environ.get("SUPER_THREADS_FILE") or "").strip() or None
    if tp:
        tp_abs = os.path.abspath(os.path.expanduser(tp))
        tp_dir = os.path.dirname(tp_abs)
        if os.path.basename(tp_dir) == "state":
            return os.path.abspath(os.path.join(os.path.dirname(tp_dir), rel))
        return os.path.abspath(os.path.join(tp_dir, os.path.basename(rel.rstrip("/")) or "inbox"))
    return os.path.abspath(os.path.join(get_super_home(super_home), rel))


def inbox_dir(
    super_home: str | None = None,
    cfg: dict[str, Any] | None = None,
    threads_path: str | None = None,
) -> str:
    env_dir = (os.environ.get("SUPER_INBOX_DIR") or "").strip()
    if env_dir:
        return os.path.abspath(os.path.expanduser(env_dir))
    resolved_cfg = cfg if cfg is not None else load_config(super_home)
    inbox_cfg = resolved_cfg.get("inbox") if isinstance(resolved_cfg.get("inbox"), dict) else {}
    rel = str(inbox_cfg.get("dir") or "state/inbox").strip() or "state/inbox"
    return _resolve_rel_to_threads_or_home(rel, super_home=super_home, threads_path=threads_path)


def legacy_inbox_dirs(
    super_home: str | None = None,
    cfg: dict[str, Any] | None = None,
    threads_path: str | None = None,
) -> list[str]:
    resolved_cfg = cfg if cfg is not None else load_config(super_home)
    inbox_cfg = resolved_cfg.get("inbox") if isinstance(resolved_cfg.get("inbox"), dict) else {}
    raw_dirs = inbox_cfg.get("legacy_dirs")
    if not isinstance(raw_dirs, list):
        return []
    out: list[str] = []
    seen: set[str] = set()
    for item in raw_dirs:
        s = str(item or "").strip()
        if not s:
            continue
        resolved = _resolve_rel_to_threads_or_home(s, super_home=super_home, threads_path=threads_path)
        if resolved not in seen:
            seen.add(resolved)
            out.append(resolved)
    return out


def media_dir(super_home: str | None = None) -> str:
    return os.path.join(get_super_home(super_home), "state", "media")


def agy_home() -> str:
    raw = (os.environ.get("AGY_HOME") or "").strip() or "~/.gemini/antigravity-cli"
    return os.path.abspath(os.path.expanduser(raw))


def claude_home() -> str:
    raw = (os.environ.get("CLAUDE_HOME") or "").strip() or "~/.claude"
    return os.path.abspath(os.path.expanduser(raw))


def pi_home() -> str:
    raw = (os.environ.get("PI_CODING_AGENT_DIR") or "").strip() or "~/.pi/agent"
    return os.path.abspath(os.path.expanduser(raw))


def _is_unix_socket(path: str) -> bool:
    try:
        return stat.S_ISSOCK(os.stat(path).st_mode)
    except OSError:
        return False


def _is_truthy_env(val: str | None) -> bool:
    return str(val or "").strip().lower() in ("1", "true", "yes")


def _is_disabled_sentinel(val: str | None) -> bool:
    return str(val or "").strip().lower() in ("none", "disabled")


def _temp_root_dirs() -> list[str]:
    roots: list[str] = []
    for raw in (tempfile.gettempdir(), "/tmp"):
        if not raw:
            continue
        for candidate in (os.path.abspath(raw), os.path.realpath(raw)):
            norm = os.path.normpath(candidate)
            if norm in ("", "/", "."):
                continue
            if norm not in roots:
                roots.append(norm)
    return roots


def _is_path_within(root: str, candidate: str) -> bool:
    try:
        return os.path.commonpath([root, candidate]) == root
    except ValueError:
        return False


def _is_path_in_temp_dir(path: str | None) -> bool:
    raw = str(path or "").strip()
    if not raw:
        return False
    expanded = os.path.expanduser(raw)
    candidates = (
        os.path.normpath(os.path.abspath(expanded)),
        os.path.normpath(os.path.realpath(expanded)),
    )
    for root in _temp_root_dirs():
        for cand in candidates:
            if _is_path_within(root, cand):
                return True
    return False


def is_isolated_temp_workspace(super_home: str | None, home: str | None = None) -> bool:
    """Return True when `super_home` resolves inside a temp dir while `home` does not."""
    if not _is_path_in_temp_dir(super_home):
        return False
    if home is None:
        resolved_home = (os.environ.get("HOME") or os.path.expanduser("~")).strip()
    else:
        resolved_home = str(home).strip()
    if resolved_home and _is_path_in_temp_dir(resolved_home):
        return False
    return True


def build_herdr_env(
    base_env: dict[str, str] | None = None,
    cfg: dict[str, Any] | None = None,
) -> dict[str, str]:
    """Ensure `HERDR_SOCKET_PATH` points to an active herdr Unix socket.

    Discovery order:
    1. Existing live `HERDR_SOCKET_PATH` in `base_env`
    2. Preferred session from `HERDR_SESSION` or `cfg["herdr_session"]`
    3. Default `herdr.sock` directly under the herdr config dir
    4. Newest live `sessions/*/herdr.sock` (by mtime descending)

    Checks `~/.config/herdr`, `$XDG_CONFIG_HOME/herdr` (when set), and macOS
    `~/Library/Application Support/herdr`.

    Host discovery is skipped when `HERDR_NO_HOST_DISCOVERY` or `SUPER_TEST_MODE`
    is truthy, when `HERDR_SOCKET_PATH` is `"none"`/`"disabled"`, or when running
    against an isolated temp workspace under a non-temp `HOME` without an explicit
    socket/session (unless `SUPER_ALLOW_TMP_HOST_HERDR=1`).
    """
    env = dict(base_env if base_env is not None else os.environ)
    cur_sock = (env.get("HERDR_SOCKET_PATH") or "").strip()
    if _is_disabled_sentinel(cur_sock):
        env.pop("HERDR_SOCKET_PATH", None)
        return env
    if cur_sock and _is_unix_socket(cur_sock):
        return env
    if _is_truthy_env(env.get("HERDR_NO_HOST_DISCOVERY")) or _is_truthy_env(env.get("SUPER_TEST_MODE")):
        return env

    home = (env.get("HOME") or os.path.expanduser("~")).strip()
    super_home = (env.get("SUPER_HOME") or env.get("SUPER_DIR") or "").strip()
    if cfg is not None:
        resolved_cfg = cfg
    else:
        cfg_home = super_home or (os.path.join(home, "super") if home else None)
        resolved_cfg = load_config(cfg_home)
    xdg = (env.get("XDG_CONFIG_HOME") or "").strip()

    preferred_session = (
        (env.get("HERDR_SESSION") or "").strip()
        or str(resolved_cfg.get("herdr_session") or "").strip()
    )
    if (
        not preferred_session
        and (env.get("SUPER_ALLOW_TMP_HOST_HERDR") or "").strip() != "1"
        and super_home
        and is_isolated_temp_workspace(super_home, home)
    ):
        return env

    herdr_dirs: list[str] = []
    for candidate_dir in (
        os.path.join(xdg, "herdr") if xdg else "",
        os.path.join(home, ".config", "herdr"),
        os.path.join(home, "Library", "Application Support", "herdr"),
    ):
        if candidate_dir and candidate_dir not in herdr_dirs:
            herdr_dirs.append(candidate_dir)

    candidates: list[tuple[str, str]] = []
    if preferred_session:
        for hdir in herdr_dirs:
            candidates.append((preferred_session, os.path.join(hdir, "sessions", preferred_session, "herdr.sock")))
    for hdir in herdr_dirs:
        candidates.append(("", os.path.join(hdir, "herdr.sock")))

    extra: list[tuple[float, str, str]] = []
    for hdir in herdr_dirs:
        sess_dir = os.path.join(hdir, "sessions")
        if not os.path.isdir(sess_dir):
            continue
        try:
            for name in os.listdir(sess_dir):
                sock = os.path.join(sess_dir, name, "herdr.sock")
                if _is_unix_socket(sock):
                    try:
                        mtime = os.stat(sock).st_mtime
                    except OSError:
                        mtime = 0.0
                    extra.append((mtime, name, sock))
        except OSError:
            continue
    for _, sname, sock in sorted(extra, reverse=True):
        candidates.append((sname, sock))

    for sname, sock in candidates:
        if _is_unix_socket(sock):
            env["HERDR_SOCKET_PATH"] = sock
            if sname:
                env["HERDR_SESSION"] = sname
            break
    return env


def _write_text_atomic(path: str, content: str, mode: int = 0o600, dir_mode: int = 0o700) -> None:
    parent = os.path.dirname(os.path.abspath(path))
    os.makedirs(parent, mode=dir_mode, exist_ok=True)
    if os.path.isfile(path):
        try:
            with open(path, "r", encoding="utf-8") as fh:
                if fh.read() == content:
                    with contextlib.suppress(OSError):
                        if stat.S_IMODE(os.stat(path).st_mode) != mode:
                            os.chmod(path, mode)
                    return
        except OSError:
            pass
    fd, tmp_path = tempfile.mkstemp(prefix=".tmp-", dir=parent)
    try:
        os.fchmod(fd, mode)
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write(content)
            fh.flush()
            os.fsync(fh.fileno())
        os.replace(tmp_path, path)
    except Exception:
        with contextlib.suppress(OSError):
            os.unlink(tmp_path)
        raise


def resolve_context_files(
    super_home: str | None = None,
    cfg: dict[str, Any] | None = None,
) -> list[str]:
    """Resolve existing workspace context files from config (deduplicated, order-preserving).

    - When `cfg.get("context_files")` is `None`, defaults to `DEFAULT_CONTEXT_FILES`.
    - An explicit empty list `[]` opts out and returns `[]`.
    - Relative paths are resolved against `$SUPER_HOME`; `~` and absolute paths are supported.
    - Only paths that currently exist on disk are returned.
    """
    home = get_super_home(super_home)
    resolved_cfg = cfg if cfg is not None else load_config(home)
    raw = resolved_cfg.get("context_files")
    if raw is None:
        items: list[Any] = list(DEFAULT_CONTEXT_FILES)
    elif isinstance(raw, (list, tuple)):
        items = list(raw)
    elif isinstance(raw, str):
        stripped = raw.strip()
        items = [stripped] if stripped else []
    else:
        items = []

    out: list[str] = []
    seen: set[str] = set()
    for item in items:
        if not isinstance(item, str):
            continue
        s = item.strip()
        if not s:
            continue
        expanded = os.path.expanduser(s)
        if os.path.isabs(expanded):
            resolved = os.path.abspath(expanded)
        else:
            resolved = os.path.abspath(os.path.join(home, expanded))
        if resolved not in seen and os.path.exists(resolved):
            seen.add(resolved)
            out.append(resolved)
    return out


def prepare_role_dir(
    role: str,
    super_home: str | None = None,
    engine_dir: str | None = None,
    cfg: dict[str, Any] | None = None,
) -> str:
    """Render two-layer role prompt into `$SUPER_HOME/jobs/rendered/roles/<role>/AGENTS.md`.

    Precedence:
    1. If `$SUPER_HOME/roles/<role>/AGENTS.md` exists (and is distinct from the engine file),
       it overrides the engine base prompt.
    2. Otherwise, `ENGINE_DIR/roles/<role>/AGENTS.md` is used as the base prompt.
    3. If `$SUPER_HOME/roles/<role>/AGENTS.local.md` exists, its content is appended after
       the base prompt (separated by a blank line).
    4. If `resolve_context_files(home, cfg=cfg)` returns existing files, a
       `## Workspace Context 入口` section listing their absolute paths is appended.

    The returned path always ends with `/roles/<role>` so statusline/process inspection
    can reliably distinguish `super` and `worker` invocations.
    """
    if not role or not ROLE_NAME_RE.match(role):
        raise ValueError(f"Invalid role name: {role!r}")
    home = get_super_home(super_home)
    eng = os.path.abspath(engine_dir) if engine_dir else ENGINE_DIR

    engine_prompt = os.path.join(eng, "roles", role, "AGENTS.md")
    ws_override = os.path.join(home, "roles", role, "AGENTS.md")
    ws_local = os.path.join(home, "roles", role, "AGENTS.local.md")
    out_dir = os.path.join(jobs_dir(home), "rendered", "roles", role)
    out_file = os.path.join(out_dir, "AGENTS.md")

    base_path = engine_prompt
    if os.path.isfile(ws_override):
        override_real = os.path.realpath(ws_override)
        skip_reals = {os.path.realpath(out_file)}
        if os.path.isfile(engine_prompt):
            skip_reals.add(os.path.realpath(engine_prompt))
        if override_real not in skip_reals:
            base_path = ws_override

    parts: list[str] = []
    if os.path.isfile(base_path):
        with open(base_path, "r", encoding="utf-8") as fh:
            text = fh.read().strip()
        if text:
            parts.append(text)
    if os.path.isfile(ws_local):
        with open(ws_local, "r", encoding="utf-8") as fh:
            local_text = fh.read().strip()
        if local_text:
            parts.append(local_text)

    ctx_files = resolve_context_files(home, cfg=cfg)
    if ctx_files:
        ctx_lines = [
            "## Workspace Context 入口",
            "",
            "当前工作区已配置以下自定义上下文，开工或派单前按需阅读：",
            "",
            *(f"- `{path}`" for path in ctx_files),
        ]
        parts.append("\n".join(ctx_lines))

    rendered = ("\n\n".join(parts) + "\n") if parts else ""
    _write_text_atomic(out_file, rendered, mode=0o600, dir_mode=0o700)
    if role == "super":
        prepare_agy_super_hooks(super_home=home)
    return out_dir


def init_workspace(
    target_dir: str | None = None,
    engine_dir: str | None = None,
) -> dict[str, Any]:
    """Initialize a personal `$SUPER_HOME` workspace without overwriting existing files."""
    target = get_super_home(target_dir)
    eng = os.path.abspath(engine_dir) if engine_dir else ENGINE_DIR
    if os.path.realpath(target) == os.path.realpath(eng):
        raise ValueError(
            f"Refusing to initialize workspace directly on top of the engine repository: {target}"
        )

    os.makedirs(target, exist_ok=True)
    created_dirs: list[str] = []
    skipped_dirs: list[str] = []
    for rel_dir in WORKSPACE_DIRS:
        dst_dir = os.path.join(target, rel_dir)
        if os.path.isdir(dst_dir):
            skipped_dirs.append(rel_dir)
        else:
            os.makedirs(dst_dir, exist_ok=True)
            created_dirs.append(rel_dir)

    tmpl_root = os.path.join(eng, "templates", "workspace")
    if not os.path.isdir(tmpl_root):
        raise FileNotFoundError(f"Workspace template directory not found: {tmpl_root}")

    template_entries: list[tuple[str, str, str]] = []
    for dirpath, dirnames, filenames in os.walk(tmpl_root):
        dirnames.sort()
        filenames.sort()
        rel_dir = os.path.relpath(dirpath, tmpl_root)
        for fname in filenames:
            rel_path = fname if rel_dir == "." else os.path.join(rel_dir, fname)
            rel_norm = rel_path.replace(os.sep, "/")
            src = os.path.join(dirpath, fname)
            dst = os.path.join(target, rel_path)
            template_entries.append((rel_norm, src, dst))
    template_entries.sort(key=lambda item: item[0])

    created_files: list[str] = []
    skipped_files: list[str] = []
    for rel_norm, src, dst in template_entries:
        if os.path.lexists(dst):
            skipped_files.append(rel_norm)
            continue
        os.makedirs(os.path.dirname(dst), exist_ok=True)
        mode = 0o600 if rel_norm == "super.json" else 0o644
        with open(src, "rb") as src_fh:
            data = src_fh.read()
        flags = os.O_WRONLY | os.O_CREAT | os.O_EXCL
        if hasattr(os, "O_NOFOLLOW"):
            flags |= os.O_NOFOLLOW
        try:
            fd = os.open(dst, flags, mode)
        except FileExistsError:
            skipped_files.append(rel_norm)
            continue
        dst_fh = None
        try:
            os.fchmod(fd, mode)
            dst_fh = os.fdopen(fd, "wb")
            dst_fh.write(data)
            dst_fh.close()
            dst_fh = None
        except Exception:
            if dst_fh is not None:
                with contextlib.suppress(OSError):
                    dst_fh.close()
            else:
                with contextlib.suppress(OSError):
                    os.close(fd)
            with contextlib.suppress(OSError):
                os.unlink(dst)
            raise
        created_files.append(rel_norm)

    return {
        "workspace": target,
        "created_dirs": created_dirs,
        "skipped_dirs": skipped_dirs,
        "created_files": created_files,
        "skipped_files": skipped_files,
    }


def prepare_claude_hooks(
    super_home: str | None = None,
    engine_dir: str | None = None,
    python_exe: str | None = None,
) -> str:
    """Dynamically write `$SUPER_HOME/jobs/claude-hooks.json` for Claude workers.

    Points both `Stop` and `StopFailure` async hooks to `scripts/claude-stop-hook.py`
    using the active Python interpreter, propagating `SUPER_HOME` when non-default.
    """
    home = get_super_home(super_home)
    eng = os.path.abspath(engine_dir) if engine_dir else ENGINE_DIR
    py = python_exe or sys.executable
    hook_script = os.path.join(eng, "scripts", "claude-stop-hook.py")

    cmd = f"{shlex.quote(py)} {shlex.quote(hook_script)}"
    default_home = os.path.abspath(os.path.expanduser("~/super"))
    if home != default_home:
        cmd = f"SUPER_HOME={shlex.quote(home)} {cmd}"

    hook_entry = {
        "hooks": [
            {
                "type": "command",
                "command": cmd,
                "timeout": 10,
                "async": True,
            }
        ]
    }
    payload = {
        "hooks": {
            "Stop": [hook_entry],
            "StopFailure": [copy.deepcopy(hook_entry)],
        }
    }
    out_path = os.path.join(jobs_dir(home), "claude-hooks.json")
    _write_text_atomic(out_path, json.dumps(payload, ensure_ascii=False, indent=2) + "\n", mode=0o600, dir_mode=0o700)
    return out_path


def prepare_claude_super_hooks(
    super_home: str | None = None,
    engine_dir: str | None = None,
    python_exe: str | None = None,
) -> str:
    """Dynamically write `$SUPER_HOME/jobs/claude-super-hooks.json` for Claude Super.

    Points both `Stop` and `StopFailure` async hooks to `scripts/claude-stop-hook.py`
    using the active Python interpreter, prefixing `SUPER_HOOK_ROLE=super` and
    propagating `SUPER_HOME` when non-default.
    """
    home = get_super_home(super_home)
    eng = os.path.abspath(engine_dir) if engine_dir else ENGINE_DIR
    py = python_exe or sys.executable
    hook_script = os.path.join(eng, "scripts", "claude-stop-hook.py")

    env_prefix = ["SUPER_HOOK_ROLE=super"]
    default_home = os.path.abspath(os.path.expanduser("~/super"))
    if home != default_home:
        env_prefix.append(f"SUPER_HOME={shlex.quote(home)}")
    cmd = f"{' '.join(env_prefix)} {shlex.quote(py)} {shlex.quote(hook_script)}"

    hook_entry = {
        "hooks": [
            {
                "type": "command",
                "command": cmd,
                "timeout": 10,
                "async": True,
            }
        ]
    }
    payload = {
        "hooks": {
            "Stop": [hook_entry],
            "StopFailure": [copy.deepcopy(hook_entry)],
        }
    }
    out_path = os.path.join(jobs_dir(home), "claude-super-hooks.json")
    _write_text_atomic(out_path, json.dumps(payload, ensure_ascii=False, indent=2) + "\n", mode=0o600, dir_mode=0o700)
    return out_path


AGY_SUPER_ASK_QUESTION_DENY_REASON = (
    "ask_question is disabled for Super: ask the user in plain text directly "
    "in your reply instead so Terminal, Web, and Lark users all see it."
)


def prepare_agy_super_hooks(
    super_home: str | None = None,
) -> str:
    """Write `$SUPER_HOME/jobs/rendered/roles/super/.agents/hooks.json` for AGY Super.

    Denies `ask_question` via `PreToolUse` so AGY Super never opens a terminal-only
    interactive picker that stalls Web/Lark/herdr users and instead replies in plain
    text. Uses a pure POSIX `cat` + `printf` command compatible with Linux and macOS
    `/bin/sh` with zero external runtime dependencies.
    """
    home = get_super_home(super_home)
    out_path = os.path.join(jobs_dir(home), "rendered", "roles", "super", ".agents", "hooks.json")
    reply_json = json.dumps(
        {
            "decision": "deny",
            "reason": AGY_SUPER_ASK_QUESTION_DENY_REASON,
        },
        ensure_ascii=True,
    )
    if "'" in reply_json:
        raise ValueError("AGY Super hook response JSON must not contain single quotes")
    payload = {
        "super-no-ask-question": {
            "PreToolUse": [
                {
                    "matcher": "ask_question",
                    "hooks": [
                        {
                            "type": "command",
                            "command": f"cat >/dev/null && printf '%s\\n' '{reply_json}'",
                            "timeout": 5,
                        }
                    ],
                }
            ]
        }
    }
    _write_text_atomic(
        out_path,
        json.dumps(payload, ensure_ascii=False, indent=2) + "\n",
        mode=0o600,
        dir_mode=0o700,
    )
    return out_path


def save_super_runtime_config(
    kind: str,
    model: str,
    effort: str = "",
    super_home: str | None = None,
) -> dict[str, Any]:
    """Atomically update `$SUPER_HOME/super.json` `super.{kind,model,effort}` while preserving all other fields."""
    norm_kind = str(kind or "").strip().lower()
    if norm_kind not in ("agy", "claude", "pi"):
        raise ValueError(f"Unsupported super kind: {kind!r}")
    norm_model = str(model or "").strip()
    norm_effort = str(effort or "").strip()

    home = get_super_home(super_home)
    cfg_path = os.path.join(home, "super.json")
    data: dict[str, Any] = {}
    if os.path.isfile(cfg_path):
        with open(cfg_path, "r", encoding="utf-8") as fh:
            loaded = json.load(fh)
        if not isinstance(loaded, dict):
            raise ValueError(f"Invalid super.json root (expected object): {cfg_path}")
        data = loaded
    existing_super = data.get("super")
    super_obj = dict(existing_super) if isinstance(existing_super, dict) else {}
    super_obj["kind"] = norm_kind
    super_obj["model"] = norm_model
    super_obj["effort"] = norm_effort
    data["super"] = super_obj
    _write_text_atomic(
        cfg_path,
        json.dumps(data, ensure_ascii=False, indent=2) + "\n",
        mode=0o600,
        dir_mode=0o700,
    )
    return data

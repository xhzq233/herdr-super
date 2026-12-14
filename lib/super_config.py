"""Unified configuration, path resolution, herdr discovery, and Super prompt rendering.

Pure Python 3.8+ standard library with zero third-party dependencies.
"""

from __future__ import annotations

import contextlib
import copy
import json
import os
import re
import shlex
import shutil
import stat
import sys
import tempfile
from typing import Any

ENGINE_DIR = os.path.dirname(os.path.dirname(os.path.realpath(__file__)))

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
)

SUPPORTED_KINDS = ("agy", "claude", "codex")
HEADLESS_KINDS = ("agy",)
# Retain the old runner for in-flight completions, status and close.
HEADLESS_RUNNERS = ("agy-headless", "codex-headless")
SAY_WHILE_BUSY = {
    "agy": "AGY 通过 ACP 向当前轮追加纠偏，print 模式忙时拒收。",
    "claude": "Claude 普通文本先入队，确认新队列后请求 Send Now，可能中断当前回复。",
    "codex": "Codex TUI 执行中用 team say 追加 Steer，当前工具可能继续完成。旧 exec 任务等完工再续聊。",
}


def enabled_kinds(cfg: dict[str, Any]) -> tuple[str, ...]:
    """Invalid policies block launches without blocking status, help or config repair."""
    disabled = cfg.get("disabled_kinds", [])
    if not isinstance(disabled, list) or any(
        not isinstance(k, str) or k.strip().lower() not in SUPPORTED_KINDS for k in disabled
    ):
        return ()
    blocked = {k.strip().lower() for k in disabled}
    return tuple(k for k in SUPPORTED_KINDS if k not in blocked)


def kind_summary(cfg: dict[str, Any]) -> str:
    kinds = enabled_kinds(cfg)
    if not kinds:
        return "没有可用 CLI，请检查 super.json 的 disabled_kinds（字符串数组，[] 启用全部）。"

    def default(value):
        kind = str(value).strip().lower()
        return kind if kind in kinds else "不可用，需显式指定 --kind 或修改 super.json"

    return (
        f"可用 CLI 为 {' / '.join(kinds)}。"
        f"Super 默认 {default(cfg.get('super', {}).get('kind', 'agy'))}，"
        f"新 Worker 默认 {default(cfg.get('default_worker_kind', 'agy'))}。"
    )


DEFAULT_CONFIG: dict[str, Any] = {
    "local_machine": "local",
    "default_worker_kind": "agy",
    "disabled_kinds": [],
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
            "codex": ["gpt-6.3-astra"],
        },
        "efforts": {
            "agy": ["", "low", "medium", "high", "xhigh", "max"],
            "claude": ["", "low", "medium", "high", "xhigh", "max"],
            "codex": ["", "low", "medium", "high", "xhigh"],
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
            "codex": ["gpt-6.3-astra", "high"],
        },
        "fast": {
            "agy": ["gemini-2.5-flash", None],
            "claude": ["sonnet", "high"],
            "codex": ["gpt-6.3-astra", "low"],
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
                # A kind override without a model must use that CLI's own defaults.
                profile = user_cfg.get("super")
                if isinstance(profile, dict) and "kind" in profile and "model" not in profile:
                    kind = str(profile["kind"]).strip().lower()
                    if kind in SUPPORTED_KINDS and kind != DEFAULT_CONFIG["super"]["kind"]:
                        cfg["super"]["model"] = ""  # resolved from levels.deep by team
            else:
                cfg["disabled_kinds"] = None
        except (OSError, ValueError):
            # Never dispatch with implicit defaults while the file is being edited.
            cfg["disabled_kinds"] = None

    env_herdr_bin = (os.environ.get("HERDR_BIN") or "").strip()
    if env_herdr_bin:
        cfg["herdr_bin"] = env_herdr_bin
    elif not str(cfg.get("herdr_bin") or "").strip():
        cfg["herdr_bin"] = "herdr"

    if not isinstance(cfg.get("super"), dict):
        cfg["super"] = {"kind": ""}
    if not str(cfg.get("local_machine") or "").strip():
        cfg["local_machine"] = "local"
    if not str(cfg.get("super_agent_name") or "").strip():
        cfg["super_agent_name"] = "super"
    return cfg


SUPER_NAME_RE = re.compile(r"^[a-z][a-z0-9_-]{0,31}$")
_THREAD_OR_WORKER_NAME_RE = re.compile(r"^(?:th-?|t)\d+(?:-[a-z][a-z0-9_-]{0,23})?$", re.I)
_THREAD_ID_NUM_RE = re.compile(r"^(?:th-?|t)(\d+)$", re.I)


def is_valid_super_name(name: Any) -> bool:
    s = str(name or "").strip()
    return bool(SUPER_NAME_RE.fullmatch(s)) and not bool(_THREAD_OR_WORKER_NAME_RE.fullmatch(s))


def _norm_route_tid(raw: Any) -> str:
    m = _THREAD_ID_NUM_RE.fullmatch(str(raw or "").strip())
    return f"t{int(m.group(1)):03d}" if m else ""


def primary_super_name(
    cfg: dict[str, Any] | None = None,
    *,
    super_home: str | None = None,
) -> str:
    resolved = cfg if cfg is not None else load_config(super_home)
    name = str(resolved.get("super_agent_name") or "super").strip()
    return name if is_valid_super_name(name) else "super"


def default_super_name(
    cfg: dict[str, Any] | None = None,
    *,
    super_home: str | None = None,
) -> str:
    resolved = cfg if cfg is not None else load_config(super_home)
    raw = str(resolved.get("default_super") or "").strip()
    return raw if is_valid_super_name(raw) else primary_super_name(resolved)


def _merge_super_entry(base_super: dict[str, Any], override: dict[str, Any]) -> dict[str, Any]:
    merged = _deep_merge(base_super, override)
    if "kind" in override:
        base_kind = str(base_super.get("kind") or "agy").strip().lower()
        new_kind = str(override.get("kind") or "").strip().lower()
        if new_kind in SUPPORTED_KINDS and new_kind != base_kind:
            if "model" not in override:
                merged["model"] = ""
            if "effort" not in override:
                merged["effort"] = ""
    return merged


def configured_supers(
    cfg: dict[str, Any] | None = None,
    *,
    super_home: str | None = None,
) -> dict[str, dict[str, Any]]:
    resolved = cfg if cfg is not None else load_config(super_home)
    base_super = resolved.get("super") if isinstance(resolved.get("super"), dict) else {}
    primary = primary_super_name(resolved)
    out: dict[str, dict[str, Any]] = {primary: copy.deepcopy(base_super)}
    raw_supers = resolved.get("supers")
    if isinstance(raw_supers, dict):
        for raw_name, raw_prof in raw_supers.items():
            name = str(raw_name or "").strip()
            if not is_valid_super_name(name) or not isinstance(raw_prof, dict):
                continue
            out[name] = _merge_super_entry(base_super, raw_prof)
    default_name = default_super_name(resolved)
    if default_name not in out:
        out[default_name] = copy.deepcopy(base_super)
    return out


def all_super_names(
    cfg: dict[str, Any] | None = None,
    *,
    super_home: str | None = None,
) -> tuple[str, ...]:
    return tuple(configured_supers(cfg, super_home=super_home).keys())


def is_multi_super(
    cfg: dict[str, Any] | None = None,
    *,
    super_home: str | None = None,
) -> bool:
    return len(all_super_names(cfg, super_home=super_home)) > 1


def is_super_name(
    name: Any,
    cfg: dict[str, Any] | None = None,
    *,
    super_home: str | None = None,
) -> bool:
    s = str(name or "").strip()
    return bool(s) and s in configured_supers(cfg, super_home=super_home)


def super_profile_config(
    cfg: dict[str, Any] | None = None,
    super_name: str | None = None,
    *,
    super_home: str | None = None,
) -> dict[str, Any]:
    resolved = cfg if cfg is not None else load_config(super_home)
    supers = configured_supers(resolved)
    target = str(super_name or "").strip() or default_super_name(resolved)
    if target in supers:
        return copy.deepcopy(supers[target])
    base_super = resolved.get("super") if isinstance(resolved.get("super"), dict) else {}
    return copy.deepcopy(base_super)


def super_routes(
    cfg: dict[str, Any] | None = None,
    *,
    super_home: str | None = None,
) -> dict[str, str]:
    resolved = cfg if cfg is not None else load_config(super_home)
    raw = resolved.get("super_routes")
    if not isinstance(raw, dict):
        return {}
    out: dict[str, str] = {}
    for raw_tid, raw_super in raw.items():
        tid = _norm_route_tid(raw_tid)
        sname = str(raw_super or "").strip()
        if tid and is_valid_super_name(sname):
            out[tid] = sname
    return out


def resolve_thread_super_with_source(
    thread: dict[str, Any] | None = None,
    *,
    thread_id: str = "",
    cfg: dict[str, Any] | None = None,
    super_home: str | None = None,
) -> tuple[str, str]:
    resolved = cfg if cfg is not None else load_config(super_home)
    meta = thread.get("meta") if isinstance(thread, dict) and isinstance(thread.get("meta"), dict) else {}
    meta_super = str(meta.get("super") or "").strip()
    if is_valid_super_name(meta_super):
        return meta_super, "thread"
    tid = _norm_route_tid(thread_id or (thread.get("id") if isinstance(thread, dict) else ""))
    if tid:
        route_super = super_routes(resolved).get(tid)
        if route_super:
            return route_super, "route"
    return default_super_name(resolved), "default"


def resolve_thread_super(
    thread: dict[str, Any] | None = None,
    *,
    thread_id: str = "",
    cfg: dict[str, Any] | None = None,
    super_home: str | None = None,
) -> str:
    return resolve_thread_super_with_source(
        thread,
        thread_id=thread_id,
        cfg=cfg,
        super_home=super_home,
    )[0]


def _is_primary_super(
    super_name: str | None,
    *,
    super_home: str | None = None,
    cfg: dict[str, Any] | None = None,
) -> bool:
    if super_name is None:
        return True
    s = str(super_name).strip()
    if not s:
        return True
    return s == primary_super_name(cfg, super_home=super_home)


def _suffixed_path(base_path: str, super_name: str) -> str:
    stem, ext = os.path.splitext(base_path)
    return f"{stem}-{super_name}{ext}"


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


def active_thread_file(
    super_home: str | None = None,
    threads_path: str | None = None,
    *,
    super_name: str | None = None,
    cfg: dict[str, Any] | None = None,
) -> str:
    tp = os.path.abspath(os.path.expanduser(threads_path)) if threads_path else threads_file(super_home)
    base = os.path.join(os.path.dirname(tp), "active-thread.json")
    if _is_primary_super(super_name, super_home=super_home, cfg=cfg):
        return base
    name = str(super_name).strip()
    if not is_valid_super_name(name):
        raise ValueError(f"Invalid super name: {super_name!r}")
    return _suffixed_path(base, name)


def super_session_file(
    super_home: str | None = None,
    *,
    super_name: str | None = None,
    cfg: dict[str, Any] | None = None,
) -> str:
    home = get_super_home(super_home)
    if _is_primary_super(super_name, super_home=home, cfg=cfg):
        return os.path.join(home, "state", "super-session.json")
    name = str(super_name).strip()
    if not is_valid_super_name(name):
        raise ValueError(f"Invalid super name: {super_name!r}")
    return os.path.join(home, "state", "super-sessions", f"{name}.json")


def list_super_session_files(
    super_home: str | None = None,
    *,
    cfg: dict[str, Any] | None = None,
) -> dict[str, str]:
    home = get_super_home(super_home)
    resolved = cfg if cfg is not None else load_config(home)
    out: dict[str, str] = {}
    for name in all_super_names(resolved):
        out[name] = super_session_file(home, super_name=name, cfg=resolved)
    sess_dir = os.path.join(home, "state", "super-sessions")
    if os.path.isdir(sess_dir):
        try:
            for fn in sorted(os.listdir(sess_dir)):
                if not fn.endswith(".json") or fn.startswith("."):
                    continue
                stem = fn[:-5]
                if is_valid_super_name(stem) and stem not in out:
                    out[stem] = os.path.join(sess_dir, fn)
        except OSError:
            pass
    return out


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


def prompt_lock_file(
    super_home: str | None = None,
    threads_path: str | None = None,
    *,
    super_name: str | None = None,
    cfg: dict[str, Any] | None = None,
) -> str:
    base = ""
    for key in ("SUPER_PROMPT_LOCK", "PANEL_PROMPT_LOCK_FILE"):
        env_val = (os.environ.get(key) or "").strip()
        if env_val:
            base = os.path.abspath(os.path.expanduser(env_val))
            break
    if not base and super_home is None and not _has_explicit_home_env():
        tp = threads_path or (os.environ.get("SUPER_THREADS_FILE") or "").strip()
        if tp:
            base = os.path.join(os.path.dirname(os.path.abspath(os.path.expanduser(tp))), "super-prompt.lock")
    if not base:
        base = os.path.join(jobs_dir(super_home), "super-prompt.lock")
    if _is_primary_super(super_name, super_home=super_home, cfg=cfg):
        return base
    name = str(super_name).strip()
    if not is_valid_super_name(name):
        raise ValueError(f"Invalid super name: {super_name!r}")
    return _suffixed_path(base, name)


def deliver_lock_file(
    super_home: str | None = None,
    threads_path: str | None = None,
    *,
    super_name: str | None = None,
    cfg: dict[str, Any] | None = None,
) -> str:
    env_lock = (os.environ.get("PANEL_DELIVER_LOCK_FILE") or "").strip()
    if env_lock:
        base = os.path.abspath(os.path.expanduser(env_lock))
    else:
        tp = os.path.abspath(os.path.expanduser(threads_path)) if threads_path else threads_file(super_home)
        base = os.path.join(os.path.dirname(tp), "panel-deliver.lock")
    if _is_primary_super(super_name, super_home=super_home, cfg=cfg):
        return base
    name = str(super_name).strip()
    if not is_valid_super_name(name):
        raise ValueError(f"Invalid super name: {super_name!r}")
    return _suffixed_path(base, name)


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
    if not os.path.islink(path) and os.path.isfile(path):
        try:
            with open(path, "r", encoding="utf-8") as fh:
                # Never chmod an existing inode that another path may share.
                if fh.read() == content and stat.S_IMODE(os.fstat(fh.fileno()).st_mode) == mode:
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


def super_prompt_path(super_home: str | None = None) -> str:
    return os.path.join(get_super_home(super_home), "AGENTS.md")


def rendered_super_prompt_path(super_home: str | None = None) -> str:
    return os.path.join(jobs_dir(get_super_home(super_home)), "rendered", "AGENTS.md")


def legacy_super_local_path(home: str) -> str:
    return os.path.join(home, "roles", "super", "AGENTS.local.md")


def legacy_super_local_is_linked(home: str) -> bool:
    """A link anywhere below the workspace root may name a shared source."""
    path = home
    for part in ("roles", "super", "AGENTS.local.md"):
        path = os.path.join(path, part)
        if os.path.islink(path):
            return True
    return False


def super_local_action(home: str) -> str:
    legacy = legacy_super_local_path(home)
    if os.path.lexists(os.path.join(home, "AGENTS.local.md")) or not os.path.isfile(legacy):
        return "keep"
    if legacy_super_local_is_linked(home):
        return "link"
    # An ordinary backup cannot reconstruct hard links to unknown paths.
    if os.stat(legacy).st_nlink > 1:
        return "copy"
    # A hand-written entry may itself refer to the old local file.
    entry = super_prompt_path(home)
    if os.path.islink(entry) and os.path.realpath(entry) == os.path.realpath(legacy):
        return "link"
    return "move"


def super_prompt_link_action(home: str) -> str:
    """Only direct links to known generated paths belong to the engine."""
    link = super_prompt_path(home)
    if not os.path.islink(link):
        return "override" if os.path.lexists(link) else "create"
    target = os.readlink(link)
    rendered = rendered_super_prompt_path(home)
    if target == os.path.relpath(rendered, home):
        return "keep"
    old_render = os.path.join(os.path.dirname(rendered), "roles", "super", "AGENTS.md")
    # Do not follow a custom link chain, even if it ends at a generated file.
    if os.path.normpath(os.path.join(home, target)) in (rendered, old_render):
        return "update"
    return "override"


def super_prompt_steps(home: str) -> list[str]:
    """Describe the same actions for installer and migration previews and applies."""
    steps = []
    action = super_local_action(home)
    local = os.path.join(home, "AGENTS.local.md")
    legacy = legacy_super_local_path(home)
    if action == "link":
        steps.append(f"Link {local} -> {os.path.relpath(legacy, home)} (preserve source)")
    elif action == "copy":
        steps.append(f"Copy {legacy} -> {local} (0600, preserve hard links)")
    elif action == "move":
        steps.append(f"Move {legacy} -> {local} (0600)")
    rendered = rendered_super_prompt_path(home)
    steps.append(f"Render Super prompt -> {rendered}")
    link = super_prompt_path(home)
    entry = super_prompt_link_action(home)
    if entry == "override":
        steps.append(f"Preserve existing {link} (user override)")
    else:
        steps.append(f"{entry.capitalize()} link {link} -> {os.path.relpath(rendered, home)}")
    return steps


def copy_super_local(home: str) -> os.stat_result:
    """Publish an independent 0600 copy without replacing an existing file."""
    local = os.path.join(home, "AGENTS.local.md")
    legacy = legacy_super_local_path(home)
    with tempfile.TemporaryDirectory(dir=home) as tmp:
        staged = os.path.join(tmp, "AGENTS.local.md")
        with open(legacy, "rb") as src, open(staged, "xb") as dst:
            os.fchmod(dst.fileno(), 0o600)
            shutil.copyfileobj(src, dst)
            dst.flush()
            os.fsync(dst.fileno())
            os.link(staged, local)
            os.unlink(staged)
            return os.fstat(dst.fileno())


def _migrate_super_local(home: str) -> None:
    """Adopt private rules without changing shared files or exposing their contents."""
    action = super_local_action(home)
    if action == "keep":
        return
    local = os.path.join(home, "AGENTS.local.md")
    legacy = legacy_super_local_path(home)
    try:
        if action == "link":
            os.symlink(os.path.relpath(legacy, home), local)
            return
        copy_super_local(home)
    except FileExistsError:
        return
    if action == "move":
        os.unlink(legacy)


def render_super_prompt(
    super_home: str | None = None,
    engine_dir: str | None = None,
    cfg: dict[str, Any] | None = None,
) -> str:
    """Render Super prompt into `$SUPER_HOME/jobs/rendered/AGENTS.md`.

    Layers: engine `templates/super/AGENTS.md` (generic base, public) + workspace
    `$SUPER_HOME/AGENTS.local.md` (private rules) + `## Workspace Context 入口`.
    """
    home = get_super_home(super_home)
    eng = os.path.abspath(engine_dir) if engine_dir else ENGINE_DIR
    base = os.path.join(eng, "templates", "super", "AGENTS.md")
    local = os.path.join(home, "AGENTS.local.md")
    out_file = rendered_super_prompt_path(home)
    with open(base, encoding="utf-8") as fh:
        template = fh.read().strip()
    if cfg is None:
        cfg = load_config(home)
    kinds = enabled_kinds(cfg)
    notes = [kind_summary(cfg)]
    for kind in kinds:
        runtime = "无头后台进程" if kind in HEADLESS_KINDS else "热窗 pane"
        notes.append(f"- `{kind}` Worker 使用{runtime}。{SAY_WHILE_BUSY[kind]}")
    parts = [template.replace("<!-- runtime-kinds -->", "\n".join(notes))]
    if os.path.isfile(local) and os.path.realpath(local) not in (
        os.path.realpath(base), os.path.realpath(out_file)
    ):
        with open(local, encoding="utf-8") as fh:
            text = fh.read().strip()
        if text:
            parts.append(text)
    ctx_files = resolve_context_files(home, cfg=cfg)
    if ctx_files:
        parts.append("\n".join([
            "## Workspace Context 入口",
            "",
            "当前工作区已配置以下自定义上下文，开工或派单前按需阅读：",
            "",
            *(f"- `{path}`" for path in ctx_files),
        ]))
    _write_text_atomic(out_file, "\n\n".join(parts) + "\n")
    return out_file


def ensure_super_prompt(
    super_home: str | None = None,
    engine_dir: str | None = None,
    cfg: dict[str, Any] | None = None,
) -> str:
    """Re-render the Super prompt and point `$SUPER_HOME/AGENTS.md` at it (symlink).

    CLI runtimes read the workspace entry natively. Preserve regular files and
    custom links, including dangling links. Refresh only known engine links.
    """
    home = get_super_home(super_home)
    _migrate_super_local(home)
    rendered = render_super_prompt(super_home=home, engine_dir=engine_dir, cfg=cfg)
    link = super_prompt_path(home)
    target = os.path.relpath(rendered, home)
    action = super_prompt_link_action(home)
    if action == "create":
        with contextlib.suppress(FileExistsError):
            os.symlink(target, link)
    elif action == "update":
        with tempfile.TemporaryDirectory(dir=home) as tmp:
            staged = os.path.join(tmp, "AGENTS.md")
            os.symlink(target, staged)
            os.replace(staged, link)
    return link


def init_workspace(
    target_dir: str | None = None,
    engine_dir: str | None = None,
    *,
    dry_run: bool = False,
) -> dict[str, Any]:
    """Initialize a personal `$SUPER_HOME` workspace without overwriting existing files."""
    target = get_super_home(target_dir)
    eng = os.path.abspath(engine_dir) if engine_dir else ENGINE_DIR
    if os.path.realpath(target) == os.path.realpath(eng):
        raise ValueError(
            f"Refusing to initialize workspace directly on top of the engine repository: {target}"
        )

    if not dry_run:
        os.makedirs(target, exist_ok=True)
    created_dirs: list[str] = []
    skipped_dirs: list[str] = []
    for rel_dir in WORKSPACE_DIRS:
        dst_dir = os.path.join(target, rel_dir)
        if os.path.isdir(dst_dir):
            skipped_dirs.append(rel_dir)
        else:
            if not dry_run:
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
    updated_files: list[str] = []
    prompt_steps = super_prompt_steps(target)
    for rel_norm, src, dst in template_entries:
        if os.path.lexists(dst):
            skipped_files.append(rel_norm)
            continue
        # Leave the destination free for ensure_super_prompt to adopt the old rules.
        if dry_run or (rel_norm == "AGENTS.local.md" and super_local_action(target) != "keep"):
            created_files.append(rel_norm)
            continue
        os.makedirs(os.path.dirname(dst), exist_ok=True)
        mode = 0o600 if rel_norm in ("super.json", "AGENTS.local.md") else 0o644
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

    entry = super_prompt_link_action(target)
    if not dry_run:
        ensure_super_prompt(super_home=target, engine_dir=eng)
    if entry == "create":
        created_files.append("AGENTS.md")
    elif entry == "update":
        updated_files.append("AGENTS.md")
    else:
        skipped_files.append("AGENTS.md")

    return {
        "workspace": target,
        "created_dirs": created_dirs,
        "skipped_dirs": skipped_dirs,
        "created_files": created_files,
        "skipped_files": skipped_files,
        "updated_files": updated_files,
        "prompt_steps": prompt_steps,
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


def _statusline_settings_from_file(path: str) -> dict[str, Any]:
    try:
        with open(path, encoding="utf-8") as fh:
            data = json.load(fh)
        return data if isinstance(data, dict) else {}
    except (OSError, ValueError):
        return {}


def _statusline_override(kind: str, home: str, engine_dir: str, settings: dict[str, Any], python_exe: str) -> None:
    if kind == "agy":
        paths = [os.path.join(agy_home(), "settings.json")]
    else:
        claude_dir = os.environ.get("CLAUDE_CONFIG_DIR") or os.path.expanduser("~/.claude")
        paths = [os.path.join(claude_dir, "settings.json"), os.path.join(home, ".claude", "settings.json"),
                 os.path.join(home, ".claude", "settings.local.json")]
    sources = [_statusline_settings_from_file(path) for path in paths] + [settings]
    existing = next((layer["statusLine"] for layer in reversed(sources) if "statusLine" in layer), {})
    if not isinstance(existing, dict) or existing.get("enabled") is False:
        return
    command = existing.get("command", "")
    if not isinstance(command, str) or existing.get("type", "command") != "command":
        return
    args = [python_exe, os.path.join(engine_dir, "scripts", "super-statusline.py"), kind, home, command]
    settings["statusLine"] = {**existing, "type": "command", "command": shlex.join(args)}
    if kind == "agy":
        settings["statusLine"]["enabled"] = True


def prepare_super_statusline_args(
    kind: str,
    home: str,
    engine_dir: str,
    args: list[str],
    *,
    super_name: str | None = None,
    cfg: dict[str, Any] | None = None,
) -> list[str]:
    """Wrap the effective statusLine in session settings, preserving user settings files."""
    args = list(args)
    index = next((i for i in range(len(args)-1, -1, -1)
                  if args[i] == "--settings" or args[i].startswith("--settings=")), None)
    settings = {}
    if index is not None:
        inline_flag = args[index].startswith("--settings=")
        end = index + (1 if inline_flag else 2)
        if end > len(args):
            return args
        source = args[index].partition("=")[2] if inline_flag else args[index + 1]
        try:
            if source.lstrip().startswith("{"):
                settings = json.loads(source)
            else:
                path = os.path.expanduser(source)
                if not os.path.isabs(path):
                    path = os.path.join(home, path)
                with open(path, encoding="utf-8") as fh:
                    settings = json.load(fh)
        except (OSError, ValueError):
            return args
        if not isinstance(settings, dict):
            return args
    old = settings.get("statusLine")
    _statusline_override(kind, home, engine_dir, settings, sys.executable)
    if settings.get("statusLine") == old:
        return args
    # Keep CLI values with secrets in a private file, never on the command line.
    if _is_primary_super(super_name, super_home=home, cfg=cfg):
        fname = f"{kind}-super-status-settings.json"
    else:
        name = str(super_name).strip()
        if not is_valid_super_name(name):
            raise ValueError(f"Invalid super name: {super_name!r}")
        fname = f"{kind}-super-status-settings-{name}.json"
    path = os.path.join(jobs_dir(home), fname)
    _write_text_atomic(path, json.dumps(settings, ensure_ascii=False, indent=2) + "\n", mode=0o600, dir_mode=0o700)
    if index is None:
        return [*args, "--settings", path]
    return [*args[:index], "--settings", path, *args[end:]]


def prepare_claude_super_hooks(
    super_home: str | None = None,
    engine_dir: str | None = None,
    python_exe: str | None = None,
    *,
    super_name: str | None = None,
    cfg: dict[str, Any] | None = None,
) -> str:
    """Dynamically write `$SUPER_HOME/jobs/claude-super-hooks[-<name>].json` for Claude Super.

    Points both `Stop` and `StopFailure` async hooks to `scripts/claude-stop-hook.py`
    using the active Python interpreter, prefixing `SUPER_HOOK_ROLE=super` and
    propagating `SUPER_HOME` when non-default.
    """
    home = get_super_home(super_home)
    eng = os.path.abspath(engine_dir) if engine_dir else ENGINE_DIR
    py = python_exe or sys.executable
    hook_script = os.path.join(eng, "scripts", "claude-stop-hook.py")

    env_prefix = ["SUPER_HOOK_ROLE=super"]
    is_primary = _is_primary_super(super_name, super_home=home, cfg=cfg)
    if not is_primary:
        name = str(super_name).strip()
        if not is_valid_super_name(name):
            raise ValueError(f"Invalid super name: {super_name!r}")
        env_prefix.append(f"SUPER_AGENT_NAME={shlex.quote(name)}")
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
    fname = "claude-super-hooks.json" if is_primary else f"claude-super-hooks-{str(super_name).strip()}.json"
    out_path = os.path.join(jobs_dir(home), fname)
    _write_text_atomic(out_path, json.dumps(payload, ensure_ascii=False, indent=2) + "\n", mode=0o600, dir_mode=0o700)
    return out_path


AGY_SUPER_ASK_QUESTION_DENY_REASON = (
    "ask_question is disabled for Super: ask the user in plain text directly "
    "in your reply instead so Terminal, Web, and Lark users all see it."
)


def prepare_agy_super_hooks(
    super_home: str | None = None,
) -> str:
    """Merge the Super hook into `$SUPER_HOME/.agents/hooks.json` (AGY loads it from its cwd workspace).

    Denies `ask_question` via `PreToolUse` so AGY Super never opens a terminal-only
    interactive picker that stalls Web/Lark/herdr users and instead replies in plain
    text. Uses a pure POSIX `cat` + `printf` command compatible with Linux and macOS
    `/bin/sh` with zero external runtime dependencies.
    """
    home = get_super_home(super_home)
    out_path = os.path.join(home, ".agents", "hooks.json")
    reply_json = json.dumps(
        {
            "decision": "deny",
            "reason": AGY_SUPER_ASK_QUESTION_DENY_REASON,
        },
        ensure_ascii=True,
    )
    if "'" in reply_json:
        raise ValueError("AGY Super hook response JSON must not contain single quotes")
    existing: dict[str, Any] = {}
    if os.path.isfile(out_path):
        try:
            with open(out_path, "r", encoding="utf-8") as fh:
                loaded = json.load(fh)
            if isinstance(loaded, dict):
                existing = loaded
        except (OSError, ValueError):
            existing = {}
    payload = {
        **existing,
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


def _read_raw_super_json(home: str) -> tuple[str, dict[str, Any]]:
    cfg_path = os.path.join(home, "super.json")
    data: dict[str, Any] = {}
    if os.path.isfile(cfg_path):
        with open(cfg_path, "r", encoding="utf-8") as fh:
            loaded = json.load(fh)
        if not isinstance(loaded, dict):
            raise ValueError(f"Invalid super.json root (expected object): {cfg_path}")
        data = loaded
    return cfg_path, data


def save_super_runtime_config(
    kind: str,
    model: str,
    effort: str = "",
    super_home: str | None = None,
    *,
    super_name: str | None = None,
) -> dict[str, Any]:
    """Atomically update `$SUPER_HOME/super.json` runtime config for primary or named Super."""
    norm_kind = str(kind or "").strip().lower()
    if norm_kind not in SUPPORTED_KINDS:
        raise ValueError(f"Unsupported super kind: {kind!r}")
    norm_model = str(model or "").strip()
    norm_effort = str(effort or "").strip()

    home = get_super_home(super_home)
    cfg_path, data = _read_raw_super_json(home)
    if norm_kind not in enabled_kinds(data):
        raise ValueError(f"{norm_kind} 不可用，请检查 super.json 的 disabled_kinds")

    primary = str(data.get("super_agent_name") or "super").strip() or "super"
    target = str(super_name or "").strip() or primary
    if not is_valid_super_name(target):
        raise ValueError(f"Invalid super name: {super_name!r}")

    if target == primary:
        existing_super = data.get("super")
        super_obj = dict(existing_super) if isinstance(existing_super, dict) else {}
        super_obj["kind"] = norm_kind
        super_obj["model"] = norm_model
        super_obj["effort"] = norm_effort
        data["super"] = super_obj
        existing_supers = data.get("supers")
        if isinstance(existing_supers, dict) and isinstance(existing_supers.get(primary), dict):
            p_obj = dict(existing_supers[primary])
            p_obj["kind"] = norm_kind
            p_obj["model"] = norm_model
            p_obj["effort"] = norm_effort
            existing_supers[primary] = p_obj
    else:
        existing_supers = data.get("supers")
        supers_obj = dict(existing_supers) if isinstance(existing_supers, dict) else {}
        existing_entry = supers_obj.get(target)
        entry = dict(existing_entry) if isinstance(existing_entry, dict) else {}
        entry["kind"] = norm_kind
        entry["model"] = norm_model
        entry["effort"] = norm_effort
        supers_obj[target] = entry
        data["supers"] = supers_obj

    _write_text_atomic(
        cfg_path,
        json.dumps(data, ensure_ascii=False, indent=2) + "\n",
        mode=0o600,
        dir_mode=0o700,
    )
    return data


def save_default_super(
    super_name: str,
    super_home: str | None = None,
) -> dict[str, Any]:
    """Atomically update `default_super` in `$SUPER_HOME/super.json`."""
    target = str(super_name or "").strip()
    if not is_valid_super_name(target):
        raise ValueError(f"Invalid super name: {super_name!r}")
    home = get_super_home(super_home)
    cfg_path, data = _read_raw_super_json(home)
    primary = str(data.get("super_agent_name") or "super").strip() or "super"
    if target == primary:
        data.pop("default_super", None)
    else:
        data["default_super"] = target
    _write_text_atomic(
        cfg_path,
        json.dumps(data, ensure_ascii=False, indent=2) + "\n",
        mode=0o600,
        dir_mode=0o700,
    )
    return data


def remove_super_config(
    super_name: str,
    super_home: str | None = None,
) -> dict[str, Any]:
    """Atomically remove a secondary Super entry from `$SUPER_HOME/super.json`."""
    target = str(super_name or "").strip()
    if not is_valid_super_name(target):
        raise ValueError(f"Invalid super name: {super_name!r}")
    home = get_super_home(super_home)
    cfg_path, data = _read_raw_super_json(home)
    primary = str(data.get("super_agent_name") or "super").strip() or "super"
    cur_default = str(data.get("default_super") or "").strip() or primary
    if target == primary:
        raise ValueError(f"不能移除主 Super：{primary}")
    if target == cur_default:
        raise ValueError(f"不能移除当前默认 Super：{target}，请先切换默认 Super")
    existing_supers = data.get("supers")
    if isinstance(existing_supers, dict) and target in existing_supers:
        supers_obj = dict(existing_supers)
        supers_obj.pop(target, None)
        if supers_obj:
            data["supers"] = supers_obj
        else:
            data.pop("supers", None)
    _write_text_atomic(
        cfg_path,
        json.dumps(data, ensure_ascii=False, indent=2) + "\n",
        mode=0o600,
        dir_mode=0o700,
    )
    return data

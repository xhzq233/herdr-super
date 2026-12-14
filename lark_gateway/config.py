"""Configuration loader for Herdr Super Lark Gateway & Bridge.

Precedence (lowest to highest):
  DEFAULTS < $SUPER_HOME/super.json["lark_gateway"] < <state_dir>/.env < SUPER_LARK_* env vars < overrides

Pure Python 3 standard library. Resolves workspace paths via `lib.super_config` so
no personal paths or machine-specific settings are hardcoded.
"""

from __future__ import annotations

import copy
import os
import shlex
from pathlib import Path
from typing import Any, Mapping

from lib import super_config

DEFAULT_STATE_DIR = "~/.local/share/herdr-super/lark-gateway"
DEFAULT_BRIDGE_TOKEN_FILE = "~/.local/share/herdr-super/lark-bridge/gateway.token"
DEFAULT_DIRECT_URL = "http://127.0.0.1:8766"
DEFAULT_SSH_LOCAL_PORT = 18766
DEFAULT_SSH_REMOTE_HOST = "127.0.0.1"
DEFAULT_SSH_REMOTE_PORT = 8766
VALID_TRANSPORTS = ("direct", "ssh_tunnel")
VALID_BRIDGE_BACKENDS = ("auto", "larkx", "builtin")

DEFAULTS: dict[str, Any] = {
    "enabled": False,
    "state_dir": DEFAULT_STATE_DIR,
    "super_dir": "",
    "media_dir": "state/media",
    "team_bin": "",
    "herdr_bin": "herdr",
    "herdr_session": "",
    "threads_file": "",
    "bridge": {
        "repo": "https://github.com/xhzq233/LarkAgentX",
        "transport": "direct",
        "url": "",
        "token": "",
        "token_file": "",
        "ssh": {
            "host": "",
            "local_port": DEFAULT_SSH_LOCAL_PORT,
            "remote_host": DEFAULT_SSH_REMOTE_HOST,
            "remote_port": DEFAULT_SSH_REMOTE_PORT,
            "extra_args": [],
        },
    },
    "bridge_server": {
        "host": "127.0.0.1",
        "port": 8766,
        "token_file": "",
        "backend": "auto",
        "command": [],
    },
    # Routing & delivery behavior
    "agent_name": "super",
    "backend_mode": "super",
    "auto_up_lark_super": True,
    "ask_timeout": 300,
    "wait_poll": 2.0,
    "max_wait": 600.0,
    "triage_enabled": True,
    "triage_ignore_bots": True,
    "dm_enabled": True,
    "group_at_only": True,
    "ai_prefix": "/ai",
    "ai_signature": "🤖 AI 代答，仅供参考",
    "batch_delay": 12.0,
    "batch_max_wait": 45.0,
    "skip_if_read": True,
    "skip_if_replied": True,
    "skip_if_reacted": True,
    "history_limit": 10,
    "triage_history_limit": 6,
    "poll_timeout": 20,
    "use_sse": True,
    "auto_download_media": True,
    "notify_channel": "none",
    "notify_macos": False,
    "notify_lark_cli_bin": "",
    "notify_lark_cli_user_id": "",
    # Optional headless agy runner
    "agy_bin": "",
    "agy_model": "",
    "agy_effort": "",
    "agy_timeout": 300,
    "triage_model": "",
    "triage_effort": "",
    "triage_timeout": 120,
}

BOOL_KEYS = {
    "enabled",
    "auto_up_lark_super",
    "triage_enabled",
    "triage_ignore_bots",
    "dm_enabled",
    "group_at_only",
    "skip_if_read",
    "skip_if_replied",
    "skip_if_reacted",
    "use_sse",
    "auto_download_media",
    "notify_macos",
}

INT_KEYS = {
    "ask_timeout",
    "agy_timeout",
    "triage_timeout",
    "history_limit",
    "triage_history_limit",
    "poll_timeout",
}

FLOAT_KEYS = {
    "wait_poll",
    "max_wait",
}

NONNEG_FLOAT_KEYS = {
    "batch_delay",
    "batch_max_wait",
}

STRING_KEYS = {
    "state_dir",
    "super_dir",
    "media_dir",
    "team_bin",
    "herdr_bin",
    "herdr_session",
    "threads_file",
    "agent_name",
    "backend_mode",
    "ai_prefix",
    "ai_signature",
    "notify_channel",
    "notify_lark_cli_bin",
    "notify_lark_cli_user_id",
    "agy_bin",
    "agy_model",
    "agy_effort",
    "triage_model",
    "triage_effort",
}

ALLOW_EMPTY_STRING_KEYS = {
    "media_dir",
    "herdr_session",
    "threads_file",
    "agy_bin",
    "agy_model",
    "agy_effort",
    "triage_model",
    "triage_effort",
    "notify_lark_cli_bin",
    "notify_lark_cli_user_id",
}

# Flat legacy key -> canonical top-level key
_FLAT_KEY_ALIASES: dict[str, str] = {
    "lark_super_agent_name": "agent_name",
    "super_agent_name": "agent_name",
    "lark_super_ask_timeout": "ask_timeout",
    "lark_super_wait_poll": "wait_poll",
    "lark_super_max_wait": "max_wait",
}


def _as_bool(value: Any) -> bool:
    if isinstance(value, bool):
        return value
    return str(value).strip().lower() in ("1", "true", "yes", "on")


def _as_int(value: Any, *, minimum: int = 0) -> int | None:
    try:
        return max(minimum, int(float(value)))
    except (TypeError, ValueError):
        return None


def _as_port(value: Any) -> int | None:
    parsed = _as_int(value, minimum=0)
    if parsed is None or parsed < 1 or parsed > 65535:
        return None
    return parsed


def _as_float(value: Any, *, minimum: float = 0.0) -> float | None:
    try:
        return max(minimum, float(value))
    except (TypeError, ValueError):
        return None


def _as_str_list(value: Any) -> list[str]:
    if value is None:
        return []
    if isinstance(value, str):
        stripped = value.strip()
        return shlex.split(stripped) if stripped else []
    if isinstance(value, (list, tuple)):
        return [str(item) for item in value if str(item)]
    return []


def _parse_dotenv(path: Path) -> dict[str, str]:
    out: dict[str, str] = {}
    if not path.is_file():
        return out
    try:
        content = path.read_text(encoding="utf-8")
    except OSError:
        return out
    for raw in content.splitlines():
        line = raw.strip()
        if not line or line.startswith("#") or "=" not in line:
            continue
        key, _, val = line.partition("=")
        key = key.strip()
        val = val.strip()
        if len(val) >= 2 and ((val[0] == val[-1] == '"') or (val[0] == val[-1] == "'")):
            val = val[1:-1]
        out[key] = val
    return out


def _resolve_team_bin(super_dir: str) -> str:
    engine_team = os.path.join(super_config.ENGINE_DIR, "bin", "team")
    if os.path.isfile(engine_team):
        return engine_team
    ws_team = os.path.join(super_dir, "bin", "team")
    if os.path.isfile(ws_team):
        return ws_team
    return engine_team


def _set_scalar(cfg: dict[str, Any], key: str, value: Any) -> None:
    if value is None:
        return
    if key in BOOL_KEYS:
        cfg[key] = _as_bool(value)
    elif key in INT_KEYS:
        parsed = _as_int(value, minimum=0)
        if parsed is not None:
            cfg[key] = parsed
    elif key in FLOAT_KEYS:
        parsed = _as_float(value, minimum=0.02)
        if parsed is not None:
            cfg[key] = parsed
    elif key in NONNEG_FLOAT_KEYS:
        parsed = _as_float(value, minimum=0.0)
        if parsed is not None:
            cfg[key] = parsed
    elif key in STRING_KEYS:
        sval = str(value)
        if sval != "" or key in ALLOW_EMPTY_STRING_KEYS:
            cfg[key] = sval


def _apply_structured_layer(cfg: dict[str, Any], layer: Mapping[str, Any], state: dict[str, bool]) -> None:
    if not isinstance(layer, Mapping):
        return

    # Legacy flat aliases first, then canonical keys so canonical wins within the same dict.
    for legacy_key, canon_key in _FLAT_KEY_ALIASES.items():
        if legacy_key in layer and layer[legacy_key] is not None:
            _set_scalar(cfg, canon_key, layer[legacy_key])

    for key, val in layer.items():
        if val is None or key in _FLAT_KEY_ALIASES:
            continue
        if key == "bridge" and isinstance(val, Mapping):
            bridge = cfg["bridge"]
            if "repo" in val and val["repo"] is not None:
                r = str(val["repo"]).strip()
                if r:
                    bridge["repo"] = r
            if "transport" in val and val["transport"] is not None:
                t = str(val["transport"]).strip().lower()
                if t in VALID_TRANSPORTS:
                    bridge["transport"] = t
            if "url" in val and val["url"] is not None:
                u = str(val["url"]).strip()
                if u:
                    bridge["url"] = u
                    state["url_explicit"] = True
                elif "url" in val and u == "":
                    bridge["url"] = ""
                    state["url_explicit"] = False
            if "token" in val and val["token"] is not None:
                bridge["token"] = str(val["token"]).strip()
            if "token_file" in val and val["token_file"] is not None:
                bridge["token_file"] = str(val["token_file"]).strip()
            if isinstance(val.get("ssh"), Mapping):
                ssh = bridge["ssh"]
                ssh_in = val["ssh"]
                if "host" in ssh_in and ssh_in["host"] is not None:
                    ssh["host"] = str(ssh_in["host"]).strip()
                if "local_port" in ssh_in and ssh_in["local_port"] is not None:
                    p = _as_port(ssh_in["local_port"])
                    if p is not None:
                        ssh["local_port"] = p
                if "remote_host" in ssh_in and ssh_in["remote_host"] is not None:
                    rh = str(ssh_in["remote_host"]).strip()
                    if rh:
                        ssh["remote_host"] = rh
                if "remote_port" in ssh_in and ssh_in["remote_port"] is not None:
                    p = _as_port(ssh_in["remote_port"])
                    if p is not None:
                        ssh["remote_port"] = p
                if "extra_args" in ssh_in and ssh_in["extra_args"] is not None:
                    ssh["extra_args"] = _as_str_list(ssh_in["extra_args"])
        elif key == "bridge_server" and isinstance(val, Mapping):
            bs = cfg["bridge_server"]
            if "host" in val and val["host"] is not None:
                h = str(val["host"]).strip()
                if h:
                    bs["host"] = h
            if "port" in val and val["port"] is not None:
                p = _as_port(val["port"])
                if p is not None:
                    bs["port"] = p
            if "token_file" in val and val["token_file"] is not None:
                bs["token_file"] = str(val["token_file"]).strip()
            if "backend" in val and val["backend"] is not None:
                b = str(val["backend"]).strip().lower()
                if b in VALID_BRIDGE_BACKENDS:
                    bs["backend"] = b
            if "command" in val and val["command"] is not None:
                bs["command"] = _as_str_list(val["command"])
        elif key == "gateway_url":
            u = str(val).strip()
            if u:
                cfg["bridge"]["url"] = u
                state["url_explicit"] = True
        elif key == "gateway_token":
            cfg["bridge"]["token"] = str(val).strip()
        elif key == "gateway_token_file":
            cfg["bridge"]["token_file"] = str(val).strip()
        elif key == "transport":
            t = str(val).strip().lower()
            if t in VALID_TRANSPORTS:
                cfg["bridge"]["transport"] = t
        elif key == "ssh_host":
            cfg["bridge"]["ssh"]["host"] = str(val).strip()
        elif key == "local_port":
            p = _as_port(val)
            if p is not None:
                cfg["bridge"]["ssh"]["local_port"] = p
        elif key in ("remote_port", "mac_port"):
            p = _as_port(val)
            if p is not None:
                cfg["bridge"]["ssh"]["remote_port"] = p
        elif key == "remote_host":
            rh = str(val).strip()
            if rh:
                cfg["bridge"]["ssh"]["remote_host"] = rh
        elif key in BOOL_KEYS or key in INT_KEYS or key in FLOAT_KEYS or key in NONNEG_FLOAT_KEYS or key in STRING_KEYS:
            _set_scalar(cfg, key, val)


def _apply_env_layer(cfg: dict[str, Any], env_map: Mapping[str, str], state: dict[str, bool]) -> None:
    if not env_map:
        return

    def _first(*names: str) -> str | None:
        for name in names:
            if name in env_map:
                return env_map[name]
        return None

    # Bridge & SSH transport env vars (canonical names take precedence over legacy within same layer)
    v = _first("SUPER_LARK_TRANSPORT", "SUPER_LARK_BRIDGE_TRANSPORT")
    if v is not None:
        t = v.strip().lower()
        if t in VALID_TRANSPORTS:
            cfg["bridge"]["transport"] = t

    v = _first("SUPER_LARK_GATEWAY_URL", "SUPER_LARK_BRIDGE_URL")
    if v is not None and v.strip():
        cfg["bridge"]["url"] = v.strip()
        state["url_explicit"] = True

    v = _first("SUPER_LARK_GATEWAY_TOKEN", "SUPER_LARK_BRIDGE_TOKEN")
    if v is not None:
        cfg["bridge"]["token"] = v.strip()

    v = _first("SUPER_LARK_GATEWAY_TOKEN_FILE", "SUPER_LARK_BRIDGE_TOKEN_FILE")
    if v is not None:
        cfg["bridge"]["token_file"] = v.strip()

    v = _first("SUPER_LARK_SSH_HOST")
    if v is not None:
        cfg["bridge"]["ssh"]["host"] = v.strip()

    v = _first("SUPER_LARK_LOCAL_PORT")
    if v is not None:
        p = _as_port(v)
        if p is not None:
            cfg["bridge"]["ssh"]["local_port"] = p

    v = _first("SUPER_LARK_REMOTE_HOST")
    if v is not None and v.strip():
        cfg["bridge"]["ssh"]["remote_host"] = v.strip()

    v = _first("SUPER_LARK_REMOTE_PORT", "SUPER_LARK_MAC_PORT")
    if v is not None:
        p = _as_port(v)
        if p is not None:
            cfg["bridge"]["ssh"]["remote_port"] = p

    v = _first("SUPER_LARK_SSH_EXTRA_ARGS")
    if v is not None:
        cfg["bridge"]["ssh"]["extra_args"] = _as_str_list(v)

    # Bridge server env vars
    v = _first("SUPER_LARK_BRIDGE_HOST")
    if v is not None and v.strip():
        cfg["bridge_server"]["host"] = v.strip()

    v = _first("SUPER_LARK_BRIDGE_PORT")
    if v is not None:
        p = _as_port(v)
        if p is not None:
            cfg["bridge_server"]["port"] = p

    v = _first("SUPER_LARK_BRIDGE_SERVER_TOKEN_FILE")
    if v is not None:
        cfg["bridge_server"]["token_file"] = v.strip()

    v = _first("SUPER_LARK_BRIDGE_BACKEND")
    if v is not None:
        b = v.strip().lower()
        if b in VALID_BRIDGE_BACKENDS:
            cfg["bridge_server"]["backend"] = b

    v = _first("SUPER_LARK_BRIDGE_COMMAND")
    if v is not None:
        cfg["bridge_server"]["command"] = _as_str_list(v)

    # Aliased routing/delivery env vars
    aliased_env: dict[str, tuple[str, ...]] = {
        "agent_name": (
            "SUPER_LARK_AGENT_NAME",
            "SUPER_LARK_LARK_SUPER_AGENT_NAME",
            "SUPER_LARK_SUPER_AGENT_NAME",
        ),
        "ask_timeout": ("SUPER_LARK_ASK_TIMEOUT", "SUPER_LARK_LARK_SUPER_ASK_TIMEOUT"),
        "wait_poll": ("SUPER_LARK_WAIT_POLL", "SUPER_LARK_LARK_SUPER_WAIT_POLL"),
        "max_wait": ("SUPER_LARK_MAX_WAIT", "SUPER_LARK_LARK_SUPER_MAX_WAIT"),
    }
    for key, env_names in aliased_env.items():
        val = _first(*env_names)
        if val is not None:
            _set_scalar(cfg, key, val)

    # Direct SUPER_LARK_<KEY> env vars
    all_scalar_keys = BOOL_KEYS | INT_KEYS | FLOAT_KEYS | NONNEG_FLOAT_KEYS | STRING_KEYS
    for key in sorted(all_scalar_keys):
        if key in aliased_env:
            continue
        env_name = "SUPER_LARK_" + key.upper()
        if env_name in env_map:
            _set_scalar(cfg, key, env_map[env_name])


def _resolve_path_maybe_relative(raw: str, base_dir: str) -> str:
    expanded = os.path.expanduser(str(raw).strip())
    if os.path.isabs(expanded):
        return os.path.abspath(expanded)
    return os.path.abspath(os.path.join(base_dir, expanded))


def load_config(
    overrides: dict[str, Any] | None = None,
    *,
    super_home: str | None = None,
    environ: Mapping[str, str] | None = None,
) -> dict[str, Any]:
    """Load effective Lark Gateway & Bridge configuration.

    Priority:
      DEFAULTS < $SUPER_HOME/super.json["lark_gateway"] < <state_dir>/.env < SUPER_LARK_* env vars < overrides
    """
    env = os.environ if environ is None else environ
    ovr = dict(overrides or {})

    # 1. Resolve workspace root (`super_dir`) to read `$SUPER_HOME/super.json`.
    explicit_super_dir = (
        ovr.get("super_dir")
        or super_home
        or (env.get("SUPER_LARK_SUPER_DIR") or "").strip()
        or ((env.get("SUPER_HOME") or env.get("SUPER_DIR") or "").strip() if environ is not None else "")
        or None
    )
    resolved_super_dir = super_config.get_super_home(
        str(explicit_super_dir) if explicit_super_dir else None
    )
    ws_cfg = super_config.load_config(resolved_super_dir)
    lg_from_json = ws_cfg.get("lark_gateway") if isinstance(ws_cfg.get("lark_gateway"), dict) else {}

    # 2. Initialize from DEFAULTS + workspace-level defaults from super.json.
    cfg = copy.deepcopy(DEFAULTS)
    cfg["super_dir"] = resolved_super_dir
    cfg["herdr_bin"] = str(ws_cfg.get("herdr_bin") or "herdr").strip() or "herdr"
    cfg["herdr_session"] = str(ws_cfg.get("herdr_session") or "").strip()
    cfg["agent_name"] = super_config.default_super_name(ws_cfg)
    cfg["team_bin"] = _resolve_team_bin(resolved_super_dir)
    base_agent_name = cfg["agent_name"]

    state = {"url_explicit": False}

    # 3. Apply $SUPER_HOME/super.json["lark_gateway"]
    _apply_structured_layer(cfg, lg_from_json, state)

    # 4. Determine state_dir to locate optional `<state_dir>/.env`
    dotenv_state_dir = (
        str(ovr.get("state_dir") or "").strip()
        or str(env.get("SUPER_LARK_STATE_DIR") or "").strip()
        or str(cfg.get("state_dir") or DEFAULT_STATE_DIR).strip()
        or DEFAULT_STATE_DIR
    )
    no_dotenv_raw = (env.get("SUPER_LARK_NO_DOTENV") or "").strip()
    no_dotenv = _as_bool(no_dotenv_raw) if no_dotenv_raw else False
    dotenv_vals: dict[str, str] = {}
    if not no_dotenv:
        dotenv_vals = _parse_dotenv(Path(os.path.expanduser(dotenv_state_dir)) / ".env")

    # 5. Apply <state_dir>/.env
    _apply_env_layer(cfg, dotenv_vals, state)

    # 6. Apply SUPER_LARK_* environment variables
    _apply_env_layer(cfg, env, state)

    # 7. Apply explicit caller overrides
    _apply_structured_layer(cfg, ovr, state)

    # 8. Finalize normalized paths & derived fields
    cfg["state_dir"] = os.path.abspath(os.path.expanduser(str(cfg["state_dir"] or DEFAULT_STATE_DIR)))
    cfg["super_dir"] = os.path.abspath(os.path.expanduser(str(cfg["super_dir"] or resolved_super_dir)))

    raw_media = str(cfg.get("media_dir") or "").strip() or "state/media"
    cfg["media_dir"] = _resolve_path_maybe_relative(raw_media, cfg["super_dir"])

    if not str(cfg.get("team_bin") or "").strip():
        cfg["team_bin"] = _resolve_team_bin(cfg["super_dir"])
    else:
        cfg["team_bin"] = os.path.expanduser(str(cfg["team_bin"]).strip())

    cfg["herdr_bin"] = os.path.expanduser(str(cfg.get("herdr_bin") or "herdr").strip() or "herdr")
    cfg["agent_name"] = str(cfg.get("agent_name") or "super").strip() or "super"
    cfg["backend_mode"] = str(cfg.get("backend_mode") or "super").strip() or "super"

    bridge = cfg["bridge"]
    transport = str(bridge.get("transport") or "direct").strip().lower()
    if transport not in VALID_TRANSPORTS:
        transport = "direct"
    bridge["transport"] = transport

    ssh = bridge["ssh"]
    ssh["local_port"] = _as_port(ssh.get("local_port")) or DEFAULT_SSH_LOCAL_PORT
    ssh["remote_port"] = _as_port(ssh.get("remote_port")) or DEFAULT_SSH_REMOTE_PORT
    ssh["remote_host"] = str(ssh.get("remote_host") or DEFAULT_SSH_REMOTE_HOST).strip() or DEFAULT_SSH_REMOTE_HOST
    ssh["host"] = str(ssh.get("host") or "").strip()
    ssh["extra_args"] = _as_str_list(ssh.get("extra_args"))

    if not state["url_explicit"] or not str(bridge.get("url") or "").strip():
        if transport == "ssh_tunnel":
            bridge["url"] = f"http://127.0.0.1:{ssh['local_port']}"
        else:
            bridge["url"] = DEFAULT_DIRECT_URL
    bridge["url"] = str(bridge["url"]).strip().rstrip("/")

    raw_tok_file = str(bridge.get("token_file") or "").strip()
    if raw_tok_file:
        bridge["token_file"] = _resolve_path_maybe_relative(raw_tok_file, cfg["state_dir"])
    else:
        bridge["token_file"] = os.path.join(cfg["state_dir"], "gateway.token")

    bridge["token"] = str(bridge.get("token") or "").strip()
    if not bridge["token"]:
        tok_path = Path(bridge["token_file"])
        if tok_path.is_file():
            try:
                bridge["token"] = tok_path.read_text(encoding="utf-8").strip()
            except OSError:
                bridge["token"] = ""

    bs = cfg["bridge_server"]
    bs["host"] = str(bs.get("host") or "127.0.0.1").strip() or "127.0.0.1"
    bs["port"] = _as_port(bs.get("port")) or 8766
    raw_bs_tok = str(bs.get("token_file") or "").strip() or DEFAULT_BRIDGE_TOKEN_FILE
    bs["token_file"] = os.path.abspath(os.path.expanduser(raw_bs_tok))
    backend = str(bs.get("backend") or "auto").strip().lower()
    if backend not in VALID_BRIDGE_BACKENDS:
        backend = "auto"
    bs["backend"] = backend
    bs["command"] = _as_str_list(bs.get("command"))

    # Keep flat compatibility aliases strictly synchronized
    cfg["_agent_name_explicit"] = (
        any(k in lg_from_json for k in ("agent_name", "lark_super_agent_name", "super_agent_name"))
        or any(k in ovr for k in ("agent_name", "lark_super_agent_name", "super_agent_name"))
        or any(
            (env.get(ek) or dotenv_vals.get(ek) or "").strip()
            for ek in (
                "SUPER_LARK_AGENT_NAME",
                "SUPER_LARK_LARK_SUPER_AGENT_NAME",
                "SUPER_LARK_SUPER_AGENT_NAME",
            )
        )
        or cfg["agent_name"] != base_agent_name
    )
    cfg["gateway_url"] = bridge["url"]
    cfg["gateway_token"] = bridge["token"]
    cfg["gateway_token_file"] = bridge["token_file"]
    cfg["lark_super_agent_name"] = cfg["agent_name"]
    cfg["super_agent_name"] = cfg["agent_name"]
    cfg["lark_super_ask_timeout"] = cfg["ask_timeout"]
    cfg["lark_super_wait_poll"] = cfg["wait_poll"]
    cfg["lark_super_max_wait"] = cfg["max_wait"]

    return cfg

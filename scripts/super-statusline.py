#!/usr/bin/env python3
"""Collect the AGY/Claude Super's native status-line payload locally."""
from __future__ import annotations

import datetime as dt
import json
import math
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile


SESSION_ID = re.compile(r"[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}")


def obj(value):
    return value if isinstance(value, dict) else {}


def number(value, low, high):
    if type(value) in (float, int) and low <= value <= high:
        return value
    return None


def reset_ms(value):
    try:
        value = float(value)
        value *= 1000 if value < 1e12 else 1
    except (ValueError, TypeError):
        try:
            value = dt.datetime.fromisoformat(value.replace("Z", "+00:00")).timestamp() * 1000
        except (AttributeError, ValueError, OverflowError, OSError):
            return None
    return int(value) if 86400000 < value < 253402300800000 else None


def quota(data, kind, now):
    if kind == "agy":
        rates = obj(data.get("quota"))
        windows = {"5h": "gemini-5h", "week": "gemini-weekly", "3p_5h": "3p-5h", "3p_week": "3p-weekly"}
    else:
        rates = obj(data.get("rate_limits"))
        windows = {"5h": "five_hour", "week": "seven_day"}
    result = {}
    for suffix, name in windows.items():
        bucket = obj(rates.get(name))
        if kind == "agy":
            fraction = number(bucket.get("remaining_fraction"), 0, 1)
            pct = fraction * 100 if fraction is not None else None
            reset = reset_ms(bucket.get("reset_time"))
            delay = number(bucket.get("reset_in_seconds"), 0, 31536000)
            if reset is None and delay is not None:
                reset = int((now.timestamp() + delay) * 1000)
        else:
            used = number(bucket.get("used_percentage"), 0, 100)
            pct = 100 - used if used is not None else None
            reset = reset_ms(bucket.get("resets_at"))
        if pct is not None:
            result[f"quota_{suffix}_pct"] = math.floor(pct + 0.5)
            if reset is not None:
                result[f"quota_{suffix}_reset_ms"] = reset
    return result


def collect(data, kind, home):
    sid = str(data.get("conversation_id") or data.get("session_id") or "").lower()
    if not SESSION_ID.fullmatch(sid):
        return
    state = home / "state" / "super-status"
    now = dt.datetime.now(dt.timezone.utc)
    ctx = obj(data.get("context_window"))
    pct = number(ctx.get("used_percentage"), 0, 100)
    size = number(ctx.get("context_window_size"), 1, 10**12)
    status = quota(data, kind, now)
    if pct is not None:
        status["ctx_pct"] = pct
    if size is not None:
        status["ctx_size"] = int(size)
    if not status:
        return
    if size is not None and pct is not None:
        status["ctx_used"] = int(size * pct / 100 + 0.5)
    status.update(session_id=sid, updated_at=now.isoformat())
    state.mkdir(mode=0o700, parents=True, exist_ok=True)
    temporary = None
    try:
        with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=state, delete=False) as output:
            temporary = output.name
            json.dump(status, output)
        os.replace(temporary, state / f"{kind}-{sid}.json")
        temporary = None
    finally:
        if temporary:
            os.unlink(temporary)


def main(kind, home, command=""):
    raw = sys.stdin.buffer.read()
    try:
        data = obj(json.loads(raw))
    except (UnicodeError, ValueError):
        data = {}
    try:
        collect(data, kind, Path(home))
    except (OSError, ValueError, OverflowError):
        pass
    # Preserve the existing command's output, input, and exit status. The
    # command is the user's configured statusLine.command, passed as one arg.
    if command:
        return subprocess.run(command, shell=True, input=raw, check=False).returncode
    model = obj(data.get("model"))
    ctx = obj(data.get("context_window"))
    name = model.get("display_name") or model.get("id") or kind
    pct = number(ctx.get("used_percentage"), 0, 100)
    print(f"{name} · ctx {pct:g}%" if pct is not None else name)
    return 0


if __name__ == "__main__":
    sys.exit(main(*sys.argv[1:]))

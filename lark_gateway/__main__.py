"""CLI module entrypoint: `python3 -m lark_gateway {gateway|bridge|ctl|tunnel}`."""

from __future__ import annotations

import sys

_USAGE = (
    "Usage: python3 -m lark_gateway {gateway|bridge|ctl|tunnel} [args...]\n"
    "\n"
    "Subcommands:\n"
    "  gateway   Run the Lark Gateway daemon\n"
    "  bridge    Run the Lark Bridge (external adapter or built-in loopback server)\n"
    "  ctl       Run lark-ctl CLI (health/status/pending/send/skip/history/send-chat/react)\n"
    "  tunnel    Run the standalone SSH local port-forward supervisor\n"
)


def main(argv: list[str] | None = None) -> int:
    args = list(sys.argv[1:] if argv is None else argv)
    if not args or args[0] in ("-h", "--help"):
        print(_USAGE, end="")
        return 0
    cmd, rest = args[0], args[1:]
    if cmd == "gateway":
        from .daemon import main as gateway_main

        return int(gateway_main(rest))
    if cmd == "bridge":
        from .bridge_server import main as bridge_main

        return int(bridge_main(rest))
    if cmd == "ctl":
        from .ctl import main as ctl_main

        return int(ctl_main(rest))
    if cmd == "tunnel":
        from .tunnel import main as tunnel_main

        return int(tunnel_main(rest))

    print(f"Unknown subcommand: {cmd!r}\n\n{_USAGE}", file=sys.stderr, end="")
    return 2


if __name__ == "__main__":
    raise SystemExit(main())

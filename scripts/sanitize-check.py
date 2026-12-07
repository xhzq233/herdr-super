#!/usr/bin/env python3
"""Open-source-safe, zero-PII sanitization gate for the herdr-super repository.

Scans every tracked and non-ignored text file in the repository (skipping
.git/, bin/herdr-super-web, bin/super-web, dist/, vendor/photoswipe/,
.sanitize-private-rules.json, and binary files) using generic security and
PII detectors, plus an optional local-only private denylist that is never
committed to git.

Exit codes:
  0  Clean (0 violations)
  1  One or more violations found (printed as file:line:rule)
  2  Configuration or extra-rules error
"""
from __future__ import annotations

import argparse
from dataclasses import dataclass
import json
import os
import re
import subprocess
import sys
from typing import Callable, Iterable, List, Mapping, Optional, Sequence, Tuple

DEFAULT_PRIVATE_RULES_FILENAME = ".sanitize-private-rules.json"
PRIVATE_RULES_ENV_VAR = "SUPER_SANITIZE_PRIVATE_RULES"

SKIP_EXACT_RELPATHS = {
    "bin/herdr-super-web",
    "bin/super-web",
    DEFAULT_PRIVATE_RULES_FILENAME,
}

SKIP_DIR_SEGMENTS = {
    ".git",
    "dist",
    "__pycache__",
    ".pytest_cache",
}

SKIP_PATH_FRAGMENTS = (
    "vendor/photoswipe/",
)

FALLBACK_IGNORED_TOP_DIRS = {
    "state",
    "threads",
    "jobs",
    "context",
}

ALLOWED_HOME_USERS = frozenset({
    "alice",
    "bob",
    "charlie",
    "dev",
    "user",
    "u",
    "demo",
    "example",
    "runner",
    "root",
    "ubuntu",
    "admin",
    "yourname",
    "your-user",
    "username",
})

ALLOWED_IPV4_EXACT = frozenset(
    {
        "127.0.0.1",
        "0.0.0.0",
        "192.168.0.1",
        "192.168.1.1",
    }
    | {f"10.0.0.{i}" for i in range(1, 11)}
)

# RFC 5737 TEST-NET-1, TEST-NET-2, TEST-NET-3 documentation prefixes
ALLOWED_IPV4_PREFIXES = (
    "192.0.2.",
    "198.51.100.",
    "203.0.113.",
)

ALLOWED_EMAIL_DOMAINS = frozenset({
    "example.com",
    "example.org",
    "example.net",
    "example.test",
    "localhost",
    "users.noreply.github.com",
})

ALLOWED_EMAIL_SUFFIX_DOMAINS = (
    "example.com",
    "example.org",
    "example.net",
    "example.test",
    "localhost",
)

_GITHUB_TOKEN_RE = re.compile(
    r"\b(?:(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})\b"
)
_API_KEY_RE = re.compile(
    r"\b(?:AIza[0-9A-Za-z_-]{30,}|xox[baprs]-[A-Za-z0-9-]{10,}|"
    r"sk-(?:proj-|ant-api\d+-|live-|)[A-Za-z0-9_-]{24,})\b"
)
_PRIVATE_KEY_RE = re.compile(r"-----BEGIN (?:[A-Z0-9 ]+ )?PRIVATE KEY-----")
_LARK_ID_RE = re.compile(r"\b(?:oc|ou|om|on|cli)_[0-9a-f]{16,}\b", re.IGNORECASE)
_HOME_PATH_RE = re.compile(r"(?<![A-Za-z0-9_.-])/(?:home|Users)/([A-Za-z0-9._-]+)")
_IPV4_RE = re.compile(
    r"(?<![A-Za-z0-9_.])(?:(?:25[0-5]|2[0-4]\d|1?\d?\d)\.){3}"
    r"(?:25[0-5]|2[0-4]\d|1?\d?\d)(?![A-Za-z0-9_.])"
)
_IPV4_VERSION_PREFIX_RE = re.compile(
    r"(?:^|[^A-Za-z0-9_])(?:version|ver)(?:\\?[\"'])?\s*[:=\-/]?\s*(?:\\?[\"'])?$",
    re.IGNORECASE,
)
_EMAIL_RE = re.compile(
    r"(?<![A-Za-z0-9._%+-])[A-Za-z0-9._%+-]+@([A-Za-z0-9.-]+\.[A-Za-z]{2,})(?![A-Za-z0-9.-])"
)
# Split literal to prevent self-matching when this script scans itself.
_LEGACY_PERSONAL_TOOL_RE = re.compile(
    r"\b" + "vibe" + "-" + "webterminal" + r"\b",
    re.IGNORECASE,
)


@dataclass(frozen=True)
class Rule:
    """Single sanitization rule returning True if text contains a violation."""

    rule_id: str
    matcher: Callable[[str], bool]
    description: str = ""

    def matches(self, text: str) -> bool:
        return self.matcher(text)


def _match_regex(pattern: re.Pattern[str]) -> Callable[[str], bool]:
    return lambda text: pattern.search(text) is not None


def _match_hardcoded_home_path(text: str) -> bool:
    for match in _HOME_PATH_RE.finditer(text):
        username = match.group(1).lower()
        if username not in ALLOWED_HOME_USERS:
            return True
    return False


def is_allowed_ipv4(ip: str) -> bool:
    if ip in ALLOWED_IPV4_EXACT:
        return True
    return ip.startswith(ALLOWED_IPV4_PREFIXES)


def _match_hardcoded_ipv4(text: str) -> bool:
    for match in _IPV4_RE.finditer(text):
        prefix = text[: match.start()]
        if _IPV4_VERSION_PREFIX_RE.search(prefix):
            continue
        if not is_allowed_ipv4(match.group(0)):
            return True
    return False


def is_allowed_email_domain(domain: str) -> bool:
    norm = domain.lower().rstrip(".")
    if norm in ALLOWED_EMAIL_DOMAINS:
        return True
    return any(norm.endswith("." + suffix) for suffix in ALLOWED_EMAIL_SUFFIX_DOMAINS)


def _match_non_example_email(text: str) -> bool:
    for match in _EMAIL_RE.finditer(text):
        if not is_allowed_email_domain(match.group(1)):
            return True
    return False


def build_builtin_rules() -> List[Rule]:
    """Return built-in zero-PII generic security and sanitization rules."""
    return [
        Rule(
            "secret-github-token",
            _match_regex(_GITHUB_TOKEN_RE),
            "GitHub personal/OAuth/fine-grained access token",
        ),
        Rule(
            "secret-api-key",
            _match_regex(_API_KEY_RE),
            "API key (Google AIza / Slack xox* / OpenAI or Anthropic sk-*)",
        ),
        Rule(
            "secret-private-key",
            _match_regex(_PRIVATE_KEY_RE),
            "PEM private key header",
        ),
        Rule(
            "lark-platform-id",
            _match_regex(_LARK_ID_RE),
            "Lark/Feishu platform ID (oc_/ou_/om_/on_/cli_)",
        ),
        Rule(
            "hardcoded-home-path",
            _match_hardcoded_home_path,
            "Hardcoded /home/<user> or /Users/<user> outside placeholder allowlist",
        ),
        Rule(
            "hardcoded-ipv4",
            _match_hardcoded_ipv4,
            "Hardcoded IPv4 address outside loopback/RFC-5737/doc allowlist",
        ),
        Rule(
            "non-example-email",
            _match_non_example_email,
            "Email address outside example.*/localhost/users.noreply.github.com",
        ),
        Rule(
            "legacy-personal-tool",
            _match_regex(_LEGACY_PERSONAL_TOOL_RE),
            "Legacy personal tool name reference",
        ),
    ]


def compile_extra_rule_entry(entry: object, index: int) -> Rule:
    """Validate and compile one JSON rule entry from an optional private denylist."""
    if not isinstance(entry, dict):
        raise ValueError(f"extra rule #{index} must be a JSON object")
    rule_id = entry.get("id")
    pattern = entry.get("pattern")
    mode = entry.get("mode", "sub")

    if not isinstance(rule_id, str) or not rule_id.strip():
        raise ValueError(f"extra rule #{index} missing non-empty string 'id'")
    if not isinstance(pattern, str) or not pattern:
        raise ValueError(f"extra rule '{rule_id}' missing non-empty string 'pattern'")
    if not isinstance(mode, str) or mode not in ("sub", "word", "regex"):
        raise ValueError(
            f"extra rule '{rule_id}' has unsupported mode {mode!r} (expected 'sub', 'word', or 'regex')"
        )

    ignore_case_raw = entry.get("ignore_case")
    if ignore_case_raw is not None and not isinstance(ignore_case_raw, bool):
        raise ValueError(f"extra rule '{rule_id}' field 'ignore_case' must be boolean")

    if mode == "sub":
        flags = re.IGNORECASE if (ignore_case_raw is not False) else 0
        compiled = re.compile(re.escape(pattern), flags)
    elif mode == "word":
        flags = re.IGNORECASE if (ignore_case_raw is not False) else 0
        compiled = re.compile(rf"(?<![A-Za-z0-9]){re.escape(pattern)}(?![A-Za-z0-9])", flags)
    else:
        flags = re.IGNORECASE if (ignore_case_raw is True) else 0
        try:
            compiled = re.compile(pattern, flags)
        except re.error as exc:
            raise ValueError(f"extra rule '{rule_id}' invalid regex {pattern!r}: {exc}") from exc

    return Rule(rule_id.strip(), _match_regex(compiled), f"private denylist ({mode})")


def load_extra_rules(path: str) -> List[Rule]:
    """Load optional local-only private denylist JSON rules from path."""
    try:
        with open(path, "r", encoding="utf-8") as f:
            raw = json.load(f)
    except OSError as exc:
        raise ValueError(f"unable to read extra rules file {path}: {exc}") from exc
    except json.JSONDecodeError as exc:
        raise ValueError(f"invalid JSON in extra rules file {path}: {exc}") from exc

    if isinstance(raw, dict) and isinstance(raw.get("rules"), list):
        entries = raw["rules"]
    elif isinstance(raw, list):
        entries = raw
    else:
        raise ValueError(
            f"extra rules file {path} must contain a JSON array of rule objects (or {{\"rules\": [...]}})"
        )

    return [compile_extra_rule_entry(entry, idx) for idx, entry in enumerate(entries)]


def resolve_extra_rules_path(
    root: str,
    cli_path: Optional[str] = None,
    env: Optional[Mapping[str, str]] = None,
) -> Tuple[Optional[str], bool]:
    """Resolve optional private denylist path.

    Precedence:
      1. --extra-rules <path> (required to exist)
      2. env SUPER_SANITIZE_PRIVATE_RULES (loaded if file exists)
      3. <root>/.sanitize-private-rules.json (loaded if file exists)

    Returns (resolved_path_or_None, required_flag).
    """
    if cli_path:
        return os.path.abspath(os.path.expanduser(cli_path)), True

    environ = env if env is not None else os.environ
    env_path = (environ.get(PRIVATE_RULES_ENV_VAR) or "").strip()
    if env_path:
        resolved = os.path.abspath(os.path.expanduser(env_path))
        if os.path.isfile(resolved):
            return resolved, False
        print(
            f"[sanitize][WARN] {PRIVATE_RULES_ENV_VAR} points to missing file: {resolved}",
            file=sys.stderr,
        )
        return None, False

    default_path = os.path.join(root, DEFAULT_PRIVATE_RULES_FILENAME)
    if os.path.isfile(default_path):
        return default_path, False

    return None, False


def should_skip_relpath(relpath: str) -> bool:
    norm = relpath.replace("\\", "/").lstrip("./")
    if norm in SKIP_EXACT_RELPATHS:
        return True
    if norm.startswith("bin/super-web-") or norm.startswith("bin/herdr-super-web-"):
        return True
    parts = norm.split("/")
    if any(seg in SKIP_DIR_SEGMENTS for seg in parts):
        return True
    for frag in SKIP_PATH_FRAGMENTS:
        if frag in norm:
            return True
    return False


def list_candidate_files(root: str) -> List[str]:
    """Return sorted relative file paths (tracked + non-ignored untracked)."""
    try:
        proc = subprocess.run(
            ["git", "-C", root, "rev-parse", "--is-inside-work-tree"],
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            text=True,
            check=False,
        )
        if proc.returncode == 0 and proc.stdout.strip() == "true":
            ls_proc = subprocess.run(
                ["git", "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard"],
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                check=True,
            )
            paths = [
                raw.decode("utf-8", errors="surrogateescape")
                for raw in ls_proc.stdout.split(b"\x00")
                if raw
            ]
            return sorted(set(p for p in paths if not should_skip_relpath(p)))
    except (OSError, subprocess.SubprocessError):
        pass

    results: List[str] = []
    for dirpath, dirnames, filenames in os.walk(root):
        rel_dir = os.path.relpath(dirpath, root)
        rel_dir_norm = "" if rel_dir == "." else rel_dir.replace("\\", "/")
        dirnames[:] = sorted(
            d
            for d in dirnames
            if d not in SKIP_DIR_SEGMENTS
            and not (rel_dir_norm == "" and d in FALLBACK_IGNORED_TOP_DIRS)
            and not should_skip_relpath(f"{rel_dir_norm}/{d}/" if rel_dir_norm else f"{d}/")
        )
        for fname in sorted(filenames):
            rel = f"{rel_dir_norm}/{fname}" if rel_dir_norm else fname
            if not should_skip_relpath(rel):
                results.append(rel)
    return results


def is_binary_file(path: str) -> bool:
    try:
        with open(path, "rb") as f:
            chunk = f.read(8192)
    except OSError:
        return True
    return b"\x00" in chunk


def scan_line(line: str, rules: Sequence[Rule]) -> List[str]:
    """Return list of rule IDs triggered by a single line of text."""
    return [rule.rule_id for rule in rules if rule.matches(line)]


def scan_file(
    abs_path: str,
    relpath: str,
    rules: Sequence[Rule],
) -> List[Tuple[str, int, str]]:
    hits: List[Tuple[str, int, str]] = []
    for rule_id in scan_line(relpath, rules):
        hits.append((relpath, 0, rule_id))

    try:
        with open(abs_path, "r", encoding="utf-8", errors="replace") as f:
            for lineno, line in enumerate(f, start=1):
                for rule_id in scan_line(line, rules):
                    hits.append((relpath, lineno, rule_id))
    except OSError as exc:
        print(f"[sanitize][WARN] Unable to read {relpath}: {exc}", file=sys.stderr)
    return hits


def main(argv: Optional[List[str]] = None) -> int:
    default_root = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
    parser = argparse.ArgumentParser(
        description="Scan repository for secrets, personal paths/IPs/emails, and optional local private rules."
    )
    parser.add_argument(
        "--root",
        default=default_root,
        help="Repository root directory to scan (default: repo root)",
    )
    parser.add_argument(
        "--extra-rules",
        default=None,
        help=(
            "Optional JSON file with local-only private denylist rules "
            f"(default: ${PRIVATE_RULES_ENV_VAR} or <root>/{DEFAULT_PRIVATE_RULES_FILENAME} if present)"
        ),
    )
    parser.add_argument(
        "-v",
        "--verbose",
        action="store_true",
        help="Print active rule details and scanned file diagnostics",
    )
    args = parser.parse_args(argv)
    root = os.path.abspath(args.root)

    rules: List[Rule] = build_builtin_rules()
    extra_rules_real: Optional[str] = None
    extra_path, required = resolve_extra_rules_path(root, cli_path=args.extra_rules)
    extra_count = 0
    if extra_path is not None:
        if required and not os.path.isfile(extra_path):
            print(f"[sanitize][ERROR] Extra rules file not found: {extra_path}", file=sys.stderr)
            return 2
        try:
            extra_rules = load_extra_rules(extra_path)
        except ValueError as exc:
            print(f"[sanitize][ERROR] {exc}", file=sys.stderr)
            return 2
        rules.extend(extra_rules)
        extra_count = len(extra_rules)
        extra_rules_real = os.path.realpath(extra_path)

    if args.verbose:
        rule_names = ", ".join(r.rule_id for r in rules)
        print(f"[verbose] root={root}")
        if extra_path is not None:
            print(f"[verbose] extra_rules={extra_path} ({extra_count} rule(s))")
        else:
            print("[verbose] extra_rules=none")
        print(f"[verbose] active_rules ({len(rules)}): {rule_names}")

    candidates = list_candidate_files(root)

    scanned = 0
    skipped_binary = 0
    violations: List[Tuple[str, int, str]] = []

    for rel in candidates:
        abs_path = os.path.join(root, rel)
        if not os.path.isfile(abs_path) or os.path.islink(abs_path):
            continue
        if extra_rules_real is not None and os.path.realpath(abs_path) == extra_rules_real:
            if args.verbose:
                print(f"[verbose] skip extra-rules file: {rel}")
            continue
        if is_binary_file(abs_path):
            skipped_binary += 1
            if args.verbose:
                print(f"[verbose] skip binary: {rel}")
            continue
        scanned += 1
        file_hits = scan_file(abs_path, rel, rules)
        if args.verbose:
            status = f"{len(file_hits)} hit(s)" if file_hits else "ok"
            print(f"[verbose] scan {rel}: {status}")
        violations.extend(file_hits)

    if violations:
        for rel, lineno, rule_id in violations:
            print(f"{rel}:{lineno}:{rule_id}")
        print(
            f"FAILED: {len(violations)} sanitization violation(s) across {scanned} scanned file(s) "
            f"({len(rules)} rules, {skipped_binary} binary skipped).",
            file=sys.stderr,
        )
        return 1

    print(
        f"PASS: 0 sanitization violations ({scanned} text file(s) scanned, "
        f"{skipped_binary} binary skipped, {len(rules)} rules checked)."
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())

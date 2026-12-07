#!/usr/bin/env bash
# One-command atomic v1 -> v2 cutover and rollback helper for herdr-super.
#
# Safety guarantees:
#   - Defaults to --dry-run (modifies ZERO files and touches ZERO services).
#   - Explicitly inspects running `herdr` processes and NEVER stops, signals,
#     or touches `herdr`, the `super` pane, or any active Thread worker pane.
#   - Creates a complete backup in `$SUPER_HOME/.v2-backup-<timestamp>/` with a
#     `manifest.json` recording pre-existing state and newly created `messages.json`
#     paths for exact one-command `--rollback <backup_dir>`.
#   - Never deletes user artifacts or historical `reports.md` / `last-report.md`.
set -Eeuo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DEFAULT_ENGINE_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"

SUPER_HOME_ARG="${SUPER_HOME:-${HOME}/super}"
ENGINE_DIR="${DEFAULT_ENGINE_DIR}"
PYTHON_BIN=""
MODE="dry-run"
MODE_EXPLICIT=0
ROLLBACK_DIR=""
SERVICE_MODE="auto"
SKIP_SERVICES=0
DO_BUILD=0
HEALTH_URL=""

BACKUP_DIR=""
BACKUP_CREATED=0
SUPER_HOME_DIR=""

SYSTEMD_SERVICES=(
  "herdr-super-web.service"
  "herdr-super-sync.service"
  "herdr-super-lark-gateway.service"
)

LAUNCHD_CORE_LABELS=(
  "com.herdr-super.web"
  "com.herdr-super.sync"
  "com.herdr-super.lark-gateway"
)

usage() {
  cat <<'EOF'
Usage: scripts/cutover-v2.sh [options]

Atomically cut over a herdr-super workspace ($SUPER_HOME) from v1 embedded
`state/threads.json` messages to v2 split `threads/<tid>.d/messages.json`
storage, re-render role prompts, and verify health, with one-command rollback.

Modes (mutually exclusive; default is --dry-run):
  --dry-run                Preview all steps without modifying any file or service (default)
  --apply                  Execute backup, v2 migration, role re-render, and health checks
  --rollback <backup_dir>  Restore state/, jobs/rendered/, and remove newly created messages.json

Options:
  --super-home <dir>       Workspace root (default: ${SUPER_HOME:-$HOME/super})
  --engine-dir <dir>       herdr-super engine repository root (default: repo root)
  --python <path>          Python 3 binary path (default: auto-detected python3)
  --service <mode>         Service manager: auto | systemd | launchd | none (default: auto)
  --skip-services          Skip stopping/starting user services (e.g. staging copy in /tmp)
  --build                  Build bin/herdr-super-web via `make build` during --apply
  --health-url <url>       Optional HTTP base URL (or /api/counts URL) for health check
  -h, --help               Show this help message
EOF
}

log_info() {
  printf '[cutover] %s\n' "$*"
}

log_warn() {
  printf '[cutover][WARN] %s\n' "$*" >&2
}

log_step() {
  if [[ "${MODE}" == "dry-run" ]]; then
    printf '[dry-run] %s\n' "$*"
  else
    printf '[%s]   %s\n' "${MODE}" "$*"
  fi
}

print_recovery_hint() {
  if [[ "${MODE}" == "apply" && "${BACKUP_CREATED}" -eq 1 && -n "${BACKUP_DIR}" ]]; then
    echo >&2
    printf '[cutover][RECOVERY] To roll back cleanly, run:\n' >&2
    if [[ "${SKIP_SERVICES}" -eq 1 ]]; then
      printf '  %s --rollback %q --skip-services\n' "$0" "${BACKUP_DIR}" >&2
    else
      printf '  %s --rollback %q\n' "$0" "${BACKUP_DIR}" >&2
    fi
  fi
}

die() {
  trap - ERR
  printf '[cutover][ERROR] %s\n' "$*" >&2
  print_recovery_hint
  exit 1
}

on_err() {
  local rc=$?
  local line_no="${1:-?}"
  trap - ERR
  printf '[cutover][ERROR] Command failed at line %s (exit code %s).\n' "${line_no}" "${rc}" >&2
  print_recovery_hint
  exit "${rc}"
}

set_mode() {
  local next="$1"
  if [[ "${MODE_EXPLICIT}" -eq 1 && "${MODE}" != "${next}" ]]; then
    die "Conflicting modes: --${MODE} and --${next} cannot be combined"
  fi
  MODE="${next}"
  MODE_EXPLICIT=1
}

resolve_abs() {
  local target="$1"
  if [[ -n "${PYTHON_BIN}" ]]; then
    "${PYTHON_BIN}" -c 'import os, sys; print(os.path.abspath(os.path.expanduser(sys.argv[1])))' "${target}"
  elif command -v python3 >/dev/null 2>&1; then
    python3 -c 'import os, sys; print(os.path.abspath(os.path.expanduser(sys.argv[1])))' "${target}"
  else
    case "${target}" in
      ~/*) target="${HOME}/${target#~/}" ;;
      ~) target="${HOME}" ;;
    esac
    if [[ "${target}" == /* ]]; then
      printf '%s\n' "${target}"
    else
      printf '%s/%s\n' "$(pwd)" "${target}"
    fi
  fi
}

check_running_herdr() {
  local count="0"
  if command -v pgrep >/dev/null 2>&1; then
    count="$(pgrep -x herdr 2>/dev/null | wc -l | tr -d ' ' || echo 0)"
  fi
  log_info "Safety check: detected ${count} running 'herdr' process(es) — will NEVER stop, signal, or touch herdr or any super/worker pane."
}

is_lark_gateway_enabled() {
  local ws="$1"
  "${PYTHON_BIN}" - "${ws}" <<'PY'
import json, os, sys
cfg_path = os.path.join(sys.argv[1], "super.json")
enabled = False
if os.path.isfile(cfg_path):
    try:
        with open(cfg_path, "r", encoding="utf-8") as fh:
            data = json.load(fh)
        lg = data.get("lark_gateway") if isinstance(data, dict) else None
        if isinstance(lg, dict) and lg.get("enabled") is True:
            enabled = True
    except (OSError, ValueError):
        pass
raise SystemExit(0 if enabled else 1)
PY
}

detect_service_mode() {
  if [[ "${SKIP_SERVICES}" -eq 1 ]]; then
    SERVICE_MODE="none"
    return 0
  fi
  if [[ "${SERVICE_MODE}" == "auto" ]]; then
    case "$(uname -s)" in
      Linux)  SERVICE_MODE="systemd" ;;
      Darwin) SERVICE_MODE="launchd" ;;
      *)      SERVICE_MODE="none" ;;
    esac
  fi
  case "${SERVICE_MODE}" in
    systemd|launchd|none) ;;
    *) die "Invalid --service mode '${SERVICE_MODE}' (expected: auto, systemd, launchd, or none)" ;;
  esac
}

# Populates global arrays: DETECTED_SERVICES, ACTIVE_SERVICES, TARGET_SERVICES
detect_user_services() {
  DETECTED_SERVICES=()
  ACTIVE_SERVICES=()
  TARGET_SERVICES=()

  if [[ "${SKIP_SERVICES}" -eq 1 || "${SERVICE_MODE}" == "none" ]]; then
    return 0
  fi

  if [[ "${SERVICE_MODE}" == "systemd" ]]; then
    if ! command -v systemctl >/dev/null 2>&1; then
      log_warn "systemctl not found; skipping systemd service detection."
      return 0
    fi
    if ! systemctl --user show-environment >/dev/null 2>&1; then
      log_warn "systemd --user session is unavailable; no active user services detected."
      return 0
    fi
    local enabled_candidates=()
    local svc
    for svc in "${SYSTEMD_SERVICES[@]}"; do
      local unit_file="${HOME}/.config/systemd/user/${svc}"
      local exists=0
      if [[ -f "${unit_file}" ]] || systemctl --user cat "${svc}" >/dev/null 2>&1; then
        exists=1
        DETECTED_SERVICES+=("${svc}")
      fi
      if [[ "${exists}" -eq 1 ]]; then
        if systemctl --user is-active --quiet "${svc}" 2>/dev/null; then
          ACTIVE_SERVICES+=("${svc}")
        fi
        if systemctl --user is-enabled --quiet "${svc}" 2>/dev/null; then
          if [[ "${svc}" == "herdr-super-lark-gateway.service" ]]; then
            if is_lark_gateway_enabled "${SUPER_HOME_DIR}"; then
              enabled_candidates+=("${svc}")
            fi
          else
            enabled_candidates+=("${svc}")
          fi
        fi
      fi
    done
    if [[ "${#ACTIVE_SERVICES[@]}" -gt 0 ]]; then
      TARGET_SERVICES=("${ACTIVE_SERVICES[@]}")
    elif [[ "${#enabled_candidates[@]}" -gt 0 ]]; then
      TARGET_SERVICES=("${enabled_candidates[@]}")
    fi
  elif [[ "${SERVICE_MODE}" == "launchd" ]]; then
    if ! command -v launchctl >/dev/null 2>&1; then
      log_warn "launchctl not found; skipping launchd service detection."
      return 0
    fi
    local uid_num
    uid_num="$(id -u)"
    local agents_dir="${HOME}/Library/LaunchAgents"
    local seen_labels=()
    local label plist

    # Check core labels first, then any extra com.herdr-super.*.plist
    local candidate_labels=("${LAUNCHD_CORE_LABELS[@]}")
    if [[ -d "${agents_dir}" ]]; then
      while IFS= read -r plist; do
        [[ -n "${plist}" ]] || continue
        local base
        base="$(basename "${plist}" .plist)"
        local dup=0
        for label in "${candidate_labels[@]}"; do
          if [[ "${label}" == "${base}" ]]; then
            dup=1
            break
          fi
        done
        if [[ "${dup}" -eq 0 ]]; then
          candidate_labels+=("${base}")
        fi
      done < <(find "${agents_dir}" -maxdepth 1 -name 'com.herdr-super.*.plist' 2>/dev/null | sort)
    fi

    local installed_core=()
    for label in "${candidate_labels[@]}"; do
      plist="${agents_dir}/${label}.plist"
      if [[ -f "${plist}" ]]; then
        DETECTED_SERVICES+=("${label}")
        if launchctl print "gui/${uid_num}/${label}" >/dev/null 2>&1; then
          ACTIVE_SERVICES+=("${label}")
        fi
        if [[ "${label}" == "com.herdr-super.lark-gateway" ]]; then
          if is_lark_gateway_enabled "${SUPER_HOME_DIR}"; then
            installed_core+=("${label}")
          fi
        elif [[ "${label}" == "com.herdr-super.web" || "${label}" == "com.herdr-super.sync" ]]; then
          installed_core+=("${label}")
        fi
      fi
    done
    if [[ "${#ACTIVE_SERVICES[@]}" -gt 0 ]]; then
      TARGET_SERVICES=("${ACTIVE_SERVICES[@]}")
    elif [[ "${#installed_core[@]}" -gt 0 ]]; then
      TARGET_SERVICES=("${installed_core[@]}")
    fi
  fi
}

stop_services() {
  if [[ $# -eq 0 ]]; then
    return 0
  fi
  local svcs=("$@")
  if [[ "${SKIP_SERVICES}" -eq 1 || "${SERVICE_MODE}" == "none" ]]; then
    return 0
  fi

  local svc
  if [[ "${SERVICE_MODE}" == "systemd" ]]; then
    for svc in "${svcs[@]}"; do
      log_step "Stopping systemd user service: ${svc}"
      systemctl --user stop "${svc}"
      local i
      for i in $(seq 1 40); do
        if ! systemctl --user is-active --quiet "${svc}" 2>/dev/null; then
          break
        fi
        sleep 0.25
      done
    done
  elif [[ "${SERVICE_MODE}" == "launchd" ]]; then
    local uid_num
    uid_num="$(id -u)"
    for svc in "${svcs[@]}"; do
      local plist="${HOME}/Library/LaunchAgents/${svc}.plist"
      log_step "Stopping launchd agent: ${svc}"
      launchctl bootout "gui/${uid_num}" "${plist}" 2>/dev/null || true
    done
    sleep 0.5
  fi
}

start_services() {
  if [[ $# -eq 0 ]]; then
    return 0
  fi
  local svcs=("$@")
  if [[ "${SKIP_SERVICES}" -eq 1 || "${SERVICE_MODE}" == "none" ]]; then
    return 0
  fi

  local svc
  if [[ "${SERVICE_MODE}" == "systemd" ]]; then
    systemctl --user daemon-reload
    for svc in "${svcs[@]}"; do
      log_step "Starting systemd user service: ${svc}"
      systemctl --user start "${svc}"
    done
    for svc in "${svcs[@]}"; do
      local ok=0
      local i
      for i in $(seq 1 40); do
        if systemctl --user is-active --quiet "${svc}" 2>/dev/null; then
          ok=1
          break
        fi
        sleep 0.25
      done
      if [[ "${ok}" -ne 1 ]]; then
        die "Service failed health check (not active): ${svc}"
      fi
      log_info "Service health OK: ${svc} (active)"
    done
  elif [[ "${SERVICE_MODE}" == "launchd" ]]; then
    local uid_num
    uid_num="$(id -u)"
    for svc in "${svcs[@]}"; do
      local plist="${HOME}/Library/LaunchAgents/${svc}.plist"
      [[ -f "${plist}" ]] || die "LaunchAgent plist missing: ${plist}"
      log_step "Starting launchd agent: ${svc}"
      launchctl bootstrap "gui/${uid_num}" "${plist}"
    done
    for svc in "${svcs[@]}"; do
      local ok=0
      local i
      for i in $(seq 1 20); do
        if launchctl print "gui/${uid_num}/${svc}" >/dev/null 2>&1; then
          ok=1
          break
        fi
        sleep 0.25
      done
      if [[ "${ok}" -ne 1 ]]; then
        die "LaunchAgent failed health check: ${svc}"
      fi
      log_info "Service health OK: ${svc} (loaded)"
    done
  fi
}

probe_health_url() {
  local raw_url="$1"
  local attempts="${2:-10}"
  "${PYTHON_BIN}" - "${raw_url}" "${attempts}" <<'PY'
import json, sys, time, urllib.error, urllib.request

raw_url = sys.argv[1].strip().rstrip("/")
attempts = max(1, int(sys.argv[2]))
url = raw_url if raw_url.endswith("/api/counts") else f"{raw_url}/api/counts"

last_err = ""
for attempt in range(1, attempts + 1):
    try:
        req = urllib.request.Request(url, headers={"Accept": "application/json"})
        with urllib.request.urlopen(req, timeout=5) as resp:
            status = getattr(resp, "status", resp.getcode())
            body = resp.read().decode("utf-8", errors="replace")
            if status != 200:
                last_err = f"HTTP {status}"
            else:
                data = json.loads(body)
                if not isinstance(data, dict):
                    last_err = "Response is not a JSON object"
                else:
                    print(f"[cutover] HTTP health OK: {url} -> {json.dumps(data, ensure_ascii=False)}")
                    raise SystemExit(0)
    except (urllib.error.URLError, OSError, ValueError) as exc:
        last_err = str(exc)
    if attempt < attempts:
        time.sleep(0.5)

print(f"[cutover][ERROR] HTTP health check failed for {url} after {attempts} attempt(s): {last_err}", file=sys.stderr)
raise SystemExit(1)
PY
}

render_roles() {
  "${PYTHON_BIN}" - "${ENGINE_DIR}" "${SUPER_HOME_DIR}" <<'PY'
import os, sys

engine_dir, super_home = sys.argv[1:3]
sys.path.insert(0, engine_dir)
from lib import super_config

for role in ("super", "worker"):
    out_dir = super_config.prepare_role_dir(role, super_home=super_home, engine_dir=engine_dir)
    print(f"[cutover] Rendered role '{role}' -> {os.path.join(out_dir, 'AGENTS.md')}")
PY
}

create_backup() {
  local backup_dir="$1"
  local ts="$2"
  shift 2
  local stopped_list=""
  if [[ $# -gt 0 ]]; then
    stopped_list="$(printf '%s\n' "$@")"
  fi

  "${PYTHON_BIN}" - \
    "${backup_dir}" "${ts}" "${SUPER_HOME_DIR}" "${ENGINE_DIR}" \
    "${SERVICE_MODE}" "${stopped_list}" <<'PY'
import json, os, shutil, sys, tempfile

backup_dir, ts, super_home, engine_dir, service_mode, stopped_raw = sys.argv[1:7]
stopped_services = [line.strip() for line in stopped_raw.splitlines() if line.strip()]

state_src = os.path.join(super_home, "state")
threads_json = os.path.join(state_src, "threads.json")
if not os.path.isfile(threads_json):
    raise SystemExit(f"threads.json not found in workspace: {threads_json}")

with open(threads_json, "r", encoding="utf-8") as fh:
    raw_text = fh.read().strip()
store_data = json.loads(raw_text) if raw_text else {"threads": []}
threads = store_data.get("threads") if isinstance(store_data, dict) else []
if not isinstance(threads, list):
    threads = []

os.makedirs(backup_dir, mode=0o700, exist_ok=True)
os.chmod(backup_dir, 0o700)

shutil.copytree(state_src, os.path.join(backup_dir, "state"), symlinks=True)

rendered_src = os.path.join(super_home, "jobs", "rendered")
had_jobs_rendered = os.path.isdir(rendered_src)
if had_jobs_rendered:
    os.makedirs(os.path.join(backup_dir, "jobs"), mode=0o700, exist_ok=True)
    shutil.copytree(rendered_src, os.path.join(backup_dir, "jobs", "rendered"), symlinks=True)

threads_root = os.path.join(super_home, "threads")
threads_without_messages: list[str] = []
threads_without_dir: list[str] = []
preexisting_messages: list[str] = []
existing_msg_backup_dir = os.path.join(backup_dir, "existing_messages")

seen_tids: set[str] = set()
for th in threads:
    if not isinstance(th, dict):
        continue
    tid = str(th.get("id") or "").strip()
    if not tid or tid in seen_tids:
        continue
    seen_tids.add(tid)
    tdir = os.path.join(threads_root, f"{tid}.d")
    mp = os.path.join(tdir, "messages.json")
    if os.path.isfile(mp):
        os.makedirs(existing_msg_backup_dir, mode=0o700, exist_ok=True)
        shutil.copy2(mp, os.path.join(existing_msg_backup_dir, f"{tid}.json"))
        preexisting_messages.append(tid)
    else:
        threads_without_messages.append(tid)
        if not os.path.isdir(tdir):
            threads_without_dir.append(tid)

manifest = {
    "version": 1,
    "created_at": ts,
    "super_home": super_home,
    "engine_dir": engine_dir,
    "service_mode": service_mode,
    "stopped_services": stopped_services,
    "had_state_dir": True,
    "had_jobs_rendered": had_jobs_rendered,
    "threads_without_messages_json": threads_without_messages,
    "threads_without_thread_dir": threads_without_dir,
    "preexisting_messages_json": preexisting_messages,
}

manifest_path = os.path.join(backup_dir, "manifest.json")
fd, tmp_path = tempfile.mkstemp(prefix=".manifest-", suffix=".tmp", dir=backup_dir)
try:
    os.fchmod(fd, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as fh:
        json.dump(manifest, fh, ensure_ascii=False, indent=2)
        fh.write("\n")
        fh.flush()
        os.fsync(fh.fileno())
    os.replace(tmp_path, manifest_path)
except Exception:
    try:
        os.unlink(tmp_path)
    except OSError:
        pass
    raise

print(
    f"[cutover] Backup created: {backup_dir} "
    f"(threads_without_messages={len(threads_without_messages)}, "
    f"preexisting_messages={len(preexisting_messages)}, "
    f"had_jobs_rendered={had_jobs_rendered})"
)
PY
}

run_rollback() {
  local bdir
  bdir="$(resolve_abs "${ROLLBACK_DIR}")"
  local manifest="${bdir}/manifest.json"
  [[ -d "${bdir}" ]] || die "Backup directory not found: ${bdir}"
  [[ -f "${manifest}" ]] || die "Backup manifest not found: ${manifest}"

  log_info "Rolling back v2 cutover from backup: ${bdir}"
  check_running_herdr

  local manifest_super_home
  local manifest_service_mode
  local manifest_stopped_raw
  manifest_super_home="$("${PYTHON_BIN}" -c 'import json, sys; print(json.load(open(sys.argv[1]))["super_home"])' "${manifest}")"
  manifest_service_mode="$("${PYTHON_BIN}" -c 'import json, sys; print(json.load(open(sys.argv[1])).get("service_mode", "auto"))' "${manifest}")"
  manifest_stopped_raw="$("${PYTHON_BIN}" -c 'import json, sys; print("\n".join(json.load(open(sys.argv[1])).get("stopped_services", [])))' "${manifest}")"

  SUPER_HOME_DIR="${manifest_super_home}"
  if [[ "${SERVICE_MODE}" == "auto" && -n "${manifest_service_mode}" && "${manifest_service_mode}" != "none" ]]; then
    SERVICE_MODE="${manifest_service_mode}"
  fi
  detect_service_mode

  local rollback_services=()
  if [[ "${SKIP_SERVICES}" -eq 0 && "${SERVICE_MODE}" != "none" ]]; then
    if [[ -n "${manifest_stopped_raw}" ]]; then
      while IFS= read -r svc; do
        [[ -n "${svc}" ]] && rollback_services+=("${svc}")
      done <<< "${manifest_stopped_raw}"
    else
      detect_user_services
      if [[ "${#TARGET_SERVICES[@]}" -gt 0 ]]; then
        rollback_services=("${TARGET_SERVICES[@]}")
      fi
    fi
  fi

  # 1. Stop services cleanly
  if [[ "${#rollback_services[@]}" -gt 0 ]]; then
    stop_services "${rollback_services[@]}"
  elif [[ "${SKIP_SERVICES}" -eq 1 ]]; then
    log_info "Services: skipped (--skip-services)"
  else
    log_info "Services: none detected to stop/restart"
  fi

  # 2. Restore state/, jobs/rendered/, and remove newly created messages.json
  "${PYTHON_BIN}" - "${bdir}" "${manifest}" <<'PY'
import contextlib, json, os, shutil, sys, tempfile

bdir, manifest_path = sys.argv[1:3]
with open(manifest_path, "r", encoding="utf-8") as fh:
    meta = json.load(fh)

super_home = meta["super_home"]
backup_state = os.path.join(bdir, "state")
if not os.path.isfile(os.path.join(backup_state, "threads.json")):
    raise SystemExit(f"Backup state/threads.json missing in {bdir}")

def replace_dir_safely(src_dir: str, dst_dir: str) -> None:
    parent = os.path.dirname(os.path.abspath(dst_dir))
    os.makedirs(parent, exist_ok=True)
    stage = tempfile.mkdtemp(prefix=".rollback-stage-", dir=parent)
    os.rmdir(stage)
    old_holder = None
    try:
        shutil.copytree(src_dir, stage, symlinks=True)
        if os.path.lexists(dst_dir):
            old_holder = tempfile.mkdtemp(prefix=".rollback-old-", dir=parent)
            os.rmdir(old_holder)
            os.replace(dst_dir, old_holder)
        os.replace(stage, dst_dir)
        if old_holder and os.path.exists(old_holder):
            shutil.rmtree(old_holder)
    except Exception:
        if old_holder and os.path.exists(old_holder) and not os.path.exists(dst_dir):
            with contextlib.suppress(OSError):
                os.replace(old_holder, dst_dir)
        if os.path.exists(stage):
            with contextlib.suppress(OSError):
                shutil.rmtree(stage)
        raise

# Restore state/
dst_state = os.path.join(super_home, "state")
replace_dir_safely(backup_state, dst_state)
print(f"[rollback] Restored {dst_state}")

# Restore jobs/rendered/
dst_rendered = os.path.join(super_home, "jobs", "rendered")
backup_rendered = os.path.join(bdir, "jobs", "rendered")
if meta.get("had_jobs_rendered") and os.path.isdir(backup_rendered):
    replace_dir_safely(backup_rendered, dst_rendered)
    print(f"[rollback] Restored {dst_rendered}")
elif not meta.get("had_jobs_rendered"):
    if os.path.isdir(dst_rendered):
        shutil.rmtree(dst_rendered)
        print(f"[rollback] Removed newly created {dst_rendered}")

# Remove newly created threads/<tid>.d/messages.json (never delete user artifacts!)
threads_root = os.path.join(super_home, "threads")
dirs_created = set(meta.get("threads_without_thread_dir") or [])
removed_msgs = 0
for tid in meta.get("threads_without_messages_json") or []:
    tdir = os.path.join(threads_root, f"{tid}.d")
    for fname in ("messages.json", "messages.json.lock"):
        fpath = os.path.join(tdir, fname)
        if os.path.lexists(fpath):
            os.unlink(fpath)
            if fname == "messages.json":
                removed_msgs += 1
    if tid in dirs_created and os.path.isdir(tdir):
        with contextlib.suppress(OSError):
            os.rmdir(tdir)

# Restore any pre-existing messages.json backed up before cutover
restored_preexisting = 0
for tid in meta.get("preexisting_messages_json") or []:
    src_mp = os.path.join(bdir, "existing_messages", f"{tid}.json")
    dst_mp = os.path.join(threads_root, f"{tid}.d", "messages.json")
    if os.path.isfile(src_mp):
        os.makedirs(os.path.dirname(dst_mp), mode=0o700, exist_ok=True)
        shutil.copy2(src_mp, dst_mp)
        restored_preexisting += 1

print(
    f"[rollback] Removed {removed_msgs} newly created messages.json file(s), "
    f"restored {restored_preexisting} pre-existing messages.json file(s). "
    "User artifacts and historical reports were untouched."
)
PY

  # 3. Restart services
  if [[ "${#rollback_services[@]}" -gt 0 ]]; then
    start_services "${rollback_services[@]}"
  fi

  log_info "Rollback complete! Active herdr sessions were untouched."
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --dry-run)
      set_mode "dry-run"
      shift
      ;;
    --apply)
      set_mode "apply"
      shift
      ;;
    --rollback)
      [[ $# -ge 2 ]] || die "--rollback requires <backup_dir>"
      set_mode "rollback"
      ROLLBACK_DIR="$2"
      shift 2
      ;;
    --super-home)
      [[ $# -ge 2 ]] || die "--super-home requires a value"
      SUPER_HOME_ARG="$2"
      shift 2
      ;;
    --engine-dir)
      [[ $# -ge 2 ]] || die "--engine-dir requires a value"
      ENGINE_DIR="$2"
      shift 2
      ;;
    --python)
      [[ $# -ge 2 ]] || die "--python requires a value"
      PYTHON_BIN="$2"
      shift 2
      ;;
    --service)
      [[ $# -ge 2 ]] || die "--service requires a value"
      SERVICE_MODE="$2"
      shift 2
      ;;
    --skip-services)
      SKIP_SERVICES=1
      shift
      ;;
    --build)
      DO_BUILD=1
      shift
      ;;
    --health-url)
      [[ $# -ge 2 ]] || die "--health-url requires a value"
      HEALTH_URL="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      die "Unknown option: $1 (run with --help for usage)"
      ;;
  esac
done

if [[ -z "${PYTHON_BIN}" ]]; then
  PYTHON_BIN="$(command -v python3 || true)"
  [[ -n "${PYTHON_BIN}" ]] || die "python3 not found in PATH; specify --python <path>"
fi

ENGINE_DIR="$(resolve_abs "${ENGINE_DIR}")"

if [[ "${MODE}" == "rollback" ]]; then
  run_rollback
  exit 0
fi

SUPER_HOME_DIR="$(resolve_abs "${SUPER_HOME_ARG}")"
if [[ "${ENGINE_DIR}" == "${SUPER_HOME_DIR}" ]]; then
  die "--super-home and --engine-dir resolve to the same directory (${ENGINE_DIR})"
fi

MIGRATE_SCRIPT="${ENGINE_DIR}/scripts/migrate-v2-messages.py"
PANEL_BIN="${ENGINE_DIR}/bin/panel"
WEB_BIN="${ENGINE_DIR}/bin/herdr-super-web"

[[ -f "${MIGRATE_SCRIPT}" ]] || die "Migration script not found: ${MIGRATE_SCRIPT}"
[[ -d "${SUPER_HOME_DIR}" ]] || die "Workspace directory not found: ${SUPER_HOME_DIR}"
[[ -f "${SUPER_HOME_DIR}/state/threads.json" ]] || die "threads.json not found: ${SUPER_HOME_DIR}/state/threads.json"

detect_service_mode
detect_user_services

TS="$(date +%Y%m%d-%H%M%S)"
BACKUP_DIR="${SUPER_HOME_DIR}/.v2-backup-${TS}"
if [[ -e "${BACKUP_DIR}" ]]; then
  BACKUP_DIR="${SUPER_HOME_DIR}/.v2-backup-${TS}-$$"
fi

log_info "Mode          : ${MODE}"
log_info "Workspace     : ${SUPER_HOME_DIR}"
log_info "Engine dir    : ${ENGINE_DIR}"
log_info "Python bin    : ${PYTHON_BIN}"
log_info "Service mode  : ${SERVICE_MODE}$([[ "${SKIP_SERVICES}" -eq 1 ]] && printf ' (--skip-services)' || true)"
log_info "Backup path   : ${BACKUP_DIR}"
if [[ -n "${HEALTH_URL}" ]]; then
  log_info "Health URL    : ${HEALTH_URL}"
fi
echo

# Step 2: Explicit herdr safety check
check_running_herdr

# Report detected services
if [[ "${SKIP_SERVICES}" -eq 1 ]]; then
  log_info "Services      : skipped (--skip-services)"
elif [[ "${#DETECTED_SERVICES[@]}" -eq 0 ]]; then
  log_info "Services      : none installed/detected for mode=${SERVICE_MODE}"
else
  log_info "Services detected (${SERVICE_MODE}): ${DETECTED_SERVICES[*]}"
  if [[ "${#ACTIVE_SERVICES[@]}" -gt 0 ]]; then
    log_info "Services active now              : ${ACTIVE_SERVICES[*]}"
  else
    log_info "Services active now              : (none)"
  fi
  if [[ "${#TARGET_SERVICES[@]}" -gt 0 ]]; then
    log_info "Services planned for stop/start  : ${TARGET_SERVICES[*]}"
  else
    log_info "Services planned for stop/start  : (none)"
  fi
fi
echo

# ======================== DRY-RUN PHASE ========================
if [[ "${MODE}" == "dry-run" ]]; then
  log_step "Backup target : ${BACKUP_DIR} (copies state/, jobs/rendered/, pre-existing messages.json, and writes manifest.json)"
  echo
  log_step "Migration preview (read-only):"
  "${PYTHON_BIN}" "${MIGRATE_SCRIPT}" --super-home "${SUPER_HOME_DIR}" --dry-run
  echo
  log_step "Role re-render targets (via super_config.prepare_role_dir):"
  for role in super worker; do
    target_role="${SUPER_HOME_DIR}/jobs/rendered/roles/${role}/AGENTS.md"
    local_overlay="${SUPER_HOME_DIR}/roles/${role}/AGENTS.local.md"
    if [[ -f "${local_overlay}" ]]; then
      printf '  [dry-run] %s (engine base + %s)\n' "${target_role}" "${local_overlay}"
    else
      printf '  [dry-run] %s (engine base)\n' "${target_role}"
    fi
  done
  echo
  if [[ "${DO_BUILD}" -eq 1 ]]; then
    log_step "Web binary    : would run 'make -C ${ENGINE_DIR} build' -> ${WEB_BIN}"
  elif [[ -x "${WEB_BIN}" ]]; then
    log_step "Web binary    : present (${WEB_BIN})"
  else
    log_warn "Web binary not built yet at ${WEB_BIN} (run 'make build' in ${ENGINE_DIR} or pass --build)."
  fi
  echo
  log_step "Health probes after cutover:"
  if [[ "${SKIP_SERVICES}" -eq 0 && "${#TARGET_SERVICES[@]}" -gt 0 ]]; then
    printf '  [dry-run] Service active check: %s\n' "${TARGET_SERVICES[*]}"
  fi
  printf '  [dry-run] CLI check           : SUPER_HOME=%q %q ls\n' "${SUPER_HOME_DIR}" "${PANEL_BIN}"
  if [[ -n "${HEALTH_URL}" ]]; then
    printf '  [dry-run] HTTP /api/counts    : %s\n' "${HEALTH_URL}"
  fi
  echo
  log_step "Dry-run complete. ZERO files were modified and ZERO services were touched."
  printf '[dry-run] To execute cutover, re-run with --apply:\n'
  if [[ "${SKIP_SERVICES}" -eq 1 ]]; then
    printf '            %s --super-home %q --engine-dir %q --skip-services --apply\n' \
      "$0" "${SUPER_HOME_DIR}" "${ENGINE_DIR}"
  else
    printf '            %s --super-home %q --engine-dir %q --apply\n' \
      "$0" "${SUPER_HOME_DIR}" "${ENGINE_DIR}"
  fi
  exit 0
fi

# ======================== APPLY PHASE ========================
trap 'on_err "${LINENO}"' ERR

log_info "Starting atomic v2 cutover..."

# 3. Stop services cleanly (unless --skip-services)
if [[ "${SKIP_SERVICES}" -eq 0 && "${#TARGET_SERVICES[@]}" -gt 0 ]]; then
  stop_services "${TARGET_SERVICES[@]}"
fi

# 4. Create full backup + manifest.json
if [[ "${#TARGET_SERVICES[@]}" -gt 0 ]]; then
  create_backup "${BACKUP_DIR}" "${TS}" "${TARGET_SERVICES[@]}"
else
  create_backup "${BACKUP_DIR}" "${TS}"
fi
BACKUP_CREATED=1

# 5. Run v2 migration + verification
log_step "Running v2 message migration + verification..."
"${PYTHON_BIN}" "${MIGRATE_SCRIPT}" --super-home "${SUPER_HOME_DIR}" --apply --verify

# 6. Re-render super and worker role prompts
log_step "Re-rendering role prompts into ${SUPER_HOME_DIR}/jobs/rendered/roles/..."
render_roles

# 7. Ensure herdr-super-web binary exists
if [[ "${DO_BUILD}" -eq 1 ]]; then
  log_step "Building herdr-super-web via make build..."
  make -C "${ENGINE_DIR}" build
  [[ -x "${WEB_BIN}" ]] || die "herdr-super-web binary still missing after make build: ${WEB_BIN}"
  log_info "Web binary built: ${WEB_BIN}"
elif [[ -x "${WEB_BIN}" ]]; then
  log_info "Web binary OK: ${WEB_BIN}"
else
  log_warn "herdr-super-web binary not found at ${WEB_BIN}. Build with 'make -C ${ENGINE_DIR} build' or pass --build."
fi

# 8. Restart services & run health checks
if [[ "${SKIP_SERVICES}" -eq 0 && "${#TARGET_SERVICES[@]}" -gt 0 ]]; then
  start_services "${TARGET_SERVICES[@]}"
fi

if [[ -f "${PANEL_BIN}" ]]; then
  log_step "Running CLI health check (panel ls)..."
  panel_out="$(SUPER_HOME="${SUPER_HOME_DIR}" "${PYTHON_BIN}" "${PANEL_BIN}" ls)"
  panel_lines="$(printf '%s\n' "${panel_out}" | sed '/^$/d' | wc -l | tr -d ' ')"
  log_info "CLI health OK: panel ls returned ${panel_lines} line(s)"
else
  log_warn "panel CLI not found at ${PANEL_BIN}; skipping CLI health check."
fi

if [[ -n "${HEALTH_URL}" ]]; then
  log_step "Running HTTP /api/counts health check..."
  if [[ "${SKIP_SERVICES}" -eq 1 ]]; then
    probe_health_url "${HEALTH_URL}" 3
  else
    probe_health_url "${HEALTH_URL}" 12
  fi
fi

trap - ERR

cat <<EOF

Cutover to v2 completed cleanly!
  Workspace      : ${SUPER_HOME_DIR}
  Backup dir     : ${BACKUP_DIR}
  herdr sessions : UNTOUCHED

One-command rollback (if needed):
  $0 --rollback "${BACKUP_DIR}"$([[ "${SKIP_SERVICES}" -eq 1 ]] && printf ' --skip-services' || true)
EOF

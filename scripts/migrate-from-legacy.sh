#!/usr/bin/env bash
# Zero-downtime migration helper from a legacy single-directory workspace
# (default: $HOME/super) to the separated Engine (herdr-super) + Workspace
# ($SUPER_HOME) layout.
#
# Safety guarantees:
#   - Defaults to --dry-run (never mutates any file unless --apply is passed).
#   - Never kills, restarts, or interferes with running herdr sessions/panes.
#   - Keeps state/, threads/, context/, jobs/ completely untouched in place.
#   - Backs up every replaced entrypoint & service file to
#     $LEGACY_HOME/.migration-backup-<timestamp>/ with a manifest for
#     one-command --rollback <backup_dir>.
#   - Never automatically runs systemctl restart / launchctl kickstart.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DEFAULT_ENGINE_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"

LEGACY_HOME="${HOME}/super"
ENGINE_DIR="${DEFAULT_ENGINE_DIR}"
MODE="dry-run"
MODE_EXPLICIT=0
ROLLBACK_DIR=""
SERVICE_MODE="auto"
SERVICE_DIR=""
LISTEN_ADDR="127.0.0.1:7682"
AUTH_MODE="local"
PYTHON_BIN=""
SUPER_WEB_BIN=""

MANAGED_ENTRIES=(
  "bin/team"
  "bin/panel"
  "bin/panel-deliver"
  "scripts/super-trajectory-sync.py"
  "scripts/claude-stop-hook.py"
)

usage() {
  cat <<'EOF'
Usage: scripts/migrate-from-legacy.sh [options]

Safely migrate a legacy single-directory Super workspace (e.g. $HOME/super)
to use the herdr-super Engine repository while preserving all runtime state,
active herdr panes, and private workspace data in place.

Modes (mutually exclusive; default is --dry-run):
  --dry-run                Preview checks and planned actions without modifying files (default)
  --apply                  Execute backup, wrapper installation, config init, and service rendering
  --rollback <backup_dir>  Restore files from a previous .migration-backup-<ts> directory

Options:
  --legacy-home <dir>      Legacy workspace directory to migrate (default: $HOME/super)
  --engine-dir <dir>       herdr-super engine repository root (default: repo root)
  --service <mode>         Service mode: auto | systemd | launchd | none (default: auto)
  --service-dir <dir>      Destination for rendered service files
                           (default: ~/.config/systemd/user or ~/Library/LaunchAgents)
  --listen <addr>          super-web listen address (default: 127.0.0.1:7682)
  --auth <mode>            super-web auth mode: none | local | form (default: local)
  --python <path>          Python 3 binary path (default: auto-detected python3)
  --super-web <path>       super-web binary path (default: <engine-dir>/bin/super-web)
  -h, --help               Show this help message
EOF
}

log_info() {
  printf '[migrate] %s\n' "$*"
}

log_warn() {
  printf '[migrate][WARN] %s\n' "$*" >&2
}

log_step() {
  if [[ "${MODE}" == "dry-run" ]]; then
    printf '[dry-run] %s\n' "$*"
  else
    printf '[%s]   %s\n' "${MODE}" "$*"
  fi
}

die() {
  printf '[migrate][ERROR] %s\n' "$*" >&2
  exit 1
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
  if command -v python3 >/dev/null 2>&1; then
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

render_template() {
  local tmpl="$1"
  local dest="$2"
  [[ -f "${tmpl}" ]] || die "Template not found: ${tmpl}"
  "${PYTHON_BIN}" - "${tmpl}" "${dest}" \
    "${ENGINE_DIR}" "${LEGACY_HOME}" "${PYTHON_BIN}" "${SUPER_WEB_BIN}" \
    "${SERVICE_PATH}" "${LISTEN_ADDR}" "${AUTH_MODE}" <<'PY'
import os, sys, tempfile

tmpl, dest, engine_dir, super_home, python_bin, super_web_bin, svc_path, listen, auth = sys.argv[1:10]
with open(tmpl, "r", encoding="utf-8") as f:
    content = f.read()

replacements = {
    "__ENGINE_DIR__": engine_dir,
    "__SUPER_HOME__": super_home,
    "__PYTHON_BIN__": python_bin,
    "__SUPER_WEB_BIN__": super_web_bin,
    "__PATH__": svc_path,
    "__LISTEN__": listen,
    "__AUTH__": auth,
}
for key, val in replacements.items():
    content = content.replace(key, val)

dest_dir = os.path.dirname(os.path.abspath(dest))
os.makedirs(dest_dir, exist_ok=True)
fd, tmp_path = tempfile.mkstemp(prefix=".herdr-super-svc-", dir=dest_dir)
try:
    with os.fdopen(fd, "w", encoding="utf-8") as f:
        f.write(content)
    os.chmod(tmp_path, 0o644)
    os.replace(tmp_path, dest)
except Exception:
    try:
        os.unlink(tmp_path)
    except OSError:
        pass
    raise
PY
}

write_py_wrapper() {
  local wrapper_path="$1"
  local target_path="$2"
  local super_home_val="$3"
  local engine_dir_val="$4"
  "${PYTHON_BIN}" - "${wrapper_path}" "${target_path}" "${super_home_val}" "${engine_dir_val}" <<'PY'
import json, os, sys, tempfile

wrapper_path, target_path, super_home, engine_dir = sys.argv[1:5]
wrapper_body = f"""#!/usr/bin/env python3
# Managed by herdr-super scripts/migrate-from-legacy.sh
# Thin exec wrapper that injects SUPER_HOME and delegates to the Engine repo.
# Works both when executed directly and when invoked via `python3 <wrapper>`.
import os
import sys

os.environ.setdefault("SUPER_HOME", {json.dumps(super_home)})
os.environ.setdefault("SUPER_ENGINE_DIR", {json.dumps(engine_dir)})
target = {json.dumps(target_path)}
os.execv(sys.executable, [sys.executable, target, *sys.argv[1:]])
"""

parent = os.path.dirname(os.path.abspath(wrapper_path))
os.makedirs(parent, exist_ok=True)
fd, tmp_path = tempfile.mkstemp(prefix=".herdr-super-wrap-", dir=parent)
try:
    with os.fdopen(fd, "w", encoding="utf-8") as f:
        f.write(wrapper_body)
    os.chmod(tmp_path, 0o755)
    os.replace(tmp_path, wrapper_path)
except Exception:
    try:
        os.unlink(tmp_path)
    except OSError:
        pass
    raise
PY
}

check_running_herdr() {
  local count="0"
  if command -v pgrep >/dev/null 2>&1; then
    count="$(pgrep -x herdr 2>/dev/null | wc -l | tr -d ' ' || echo 0)"
  fi
  log_info "Safety check: detected ${count} running 'herdr' process(es) — will NOT stop, signal, or touch any herdr session or pane."
}

run_rollback() {
  local bdir
  bdir="$(resolve_abs "${ROLLBACK_DIR}")"
  local manifest="${bdir}/manifest.json"
  [[ -d "${bdir}" ]] || die "Backup directory not found: ${bdir}"
  [[ -f "${manifest}" ]] || die "Backup manifest not found: ${manifest}"

  log_info "Rolling back from backup: ${bdir}"
  check_running_herdr

  "${PYTHON_BIN}" - "${bdir}" "${manifest}" <<'PY'
import json, os, shutil, sys

bdir, manifest_path = sys.argv[1:3]
with open(manifest_path, "r", encoding="utf-8") as f:
    meta = json.load(f)

legacy_home = meta["legacy_home"]
service_dir = meta.get("service_dir") or ""

def restore_entry(src, dst):
    os.makedirs(os.path.dirname(dst), exist_ok=True)
    if os.path.lexists(dst):
        if os.path.isdir(dst) and not os.path.islink(dst):
            shutil.rmtree(dst)
        else:
            os.unlink(dst)
    if os.path.islink(src):
        os.symlink(os.readlink(src), dst)
    else:
        shutil.copy2(src, dst)

for rel in meta.get("backed_up_entries", []):
    src = os.path.join(bdir, "files", rel)
    dst = os.path.join(legacy_home, rel)
    if not os.path.lexists(src):
        print(f"[rollback][WARN] Missing backup payload for {rel}: {src}", file=sys.stderr)
        continue
    restore_entry(src, dst)
    print(f"[rollback] Restored {dst}")

for rel in meta.get("created_entries", []):
    dst = os.path.join(legacy_home, rel)
    if os.path.lexists(dst):
        os.unlink(dst)
        print(f"[rollback] Removed newly created wrapper {dst}")

for name in meta.get("backed_up_services", []):
    if not service_dir:
        continue
    src = os.path.join(bdir, "services", name)
    dst = os.path.join(service_dir, name)
    if not os.path.lexists(src):
        print(f"[rollback][WARN] Missing service backup: {src}", file=sys.stderr)
        continue
    restore_entry(src, dst)
    print(f"[rollback] Restored service {dst}")

for name in meta.get("created_services", []):
    if not service_dir:
        continue
    dst = os.path.join(service_dir, name)
    if os.path.lexists(dst):
        os.unlink(dst)
        print(f"[rollback] Removed newly created service {dst}")

if meta.get("created_super_json"):
    cfg = os.path.join(legacy_home, "super.json")
    if os.path.exists(cfg):
        kept = os.path.join(bdir, "super.json.preserved-on-rollback")
        shutil.move(cfg, kept)
        print(f"[rollback] Moved generated super.json aside -> {kept}")

print("[rollback] Rollback finished cleanly. Active herdr sessions were untouched.")
PY

  cat <<'EOF'

Manual follow-up after rollback (services were NOT restarted automatically):
  - Linux systemd:
      systemctl --user daemon-reload
      systemctl --user restart super-trajectory-sync.service
  - macOS launchd:
      launchctl kickstart -k "gui/$(id -u)/com.herdr-super.trajectory-sync"
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --legacy-home)
      [[ $# -ge 2 ]] || die "--legacy-home requires a value"
      LEGACY_HOME="$2"
      shift 2
      ;;
    --engine-dir)
      [[ $# -ge 2 ]] || die "--engine-dir requires a value"
      ENGINE_DIR="$2"
      shift 2
      ;;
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
    --service)
      [[ $# -ge 2 ]] || die "--service requires a value"
      SERVICE_MODE="$2"
      shift 2
      ;;
    --service-dir)
      [[ $# -ge 2 ]] || die "--service-dir requires a value"
      SERVICE_DIR="$2"
      shift 2
      ;;
    --listen)
      [[ $# -ge 2 ]] || die "--listen requires a value"
      LISTEN_ADDR="$2"
      shift 2
      ;;
    --auth)
      [[ $# -ge 2 ]] || die "--auth requires a value"
      AUTH_MODE="$2"
      shift 2
      ;;
    --python)
      [[ $# -ge 2 ]] || die "--python requires a value"
      PYTHON_BIN="$2"
      shift 2
      ;;
    --super-web)
      [[ $# -ge 2 ]] || die "--super-web requires a value"
      SUPER_WEB_BIN="$2"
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

if [[ "${MODE}" == "rollback" ]]; then
  run_rollback
  exit 0
fi

case "${AUTH_MODE}" in
  none|local|form) ;;
  *) die "Invalid --auth mode '${AUTH_MODE}' (expected: none, local, or form)" ;;
esac

ENGINE_DIR="$(resolve_abs "${ENGINE_DIR}")"
LEGACY_HOME="$(resolve_abs "${LEGACY_HOME}")"

if [[ "${ENGINE_DIR}" == "${LEGACY_HOME}" ]]; then
  die "--legacy-home and --engine-dir resolve to the same directory (${ENGINE_DIR}); refusing to migrate engine onto itself."
fi

if [[ -z "${SUPER_WEB_BIN}" ]]; then
  SUPER_WEB_BIN="${ENGINE_DIR}/bin/super-web"
else
  SUPER_WEB_BIN="$(resolve_abs "${SUPER_WEB_BIN}")"
fi

UNAME_S="$(uname -s)"
if [[ "${SERVICE_MODE}" == "auto" ]]; then
  case "${UNAME_S}" in
    Linux)  SERVICE_MODE="systemd" ;;
    Darwin) SERVICE_MODE="launchd" ;;
    *)      SERVICE_MODE="none" ;;
  esac
fi

case "${SERVICE_MODE}" in
  systemd)
    [[ -n "${SERVICE_DIR}" ]] || SERVICE_DIR="${HOME}/.config/systemd/user"
    SERVICE_PATH="${ENGINE_DIR}/bin:${HOME}/.local/bin:/usr/local/bin:/usr/bin:/bin"
    SERVICE_SPECS=(
      "super-trajectory-sync.service:${ENGINE_DIR}/templates/systemd/super-trajectory-sync.service.tmpl"
      "super-web.service:${ENGINE_DIR}/templates/systemd/super-web.service.tmpl"
    )
    ;;
  launchd)
    [[ -n "${SERVICE_DIR}" ]] || SERVICE_DIR="${HOME}/Library/LaunchAgents"
    SERVICE_PATH="${ENGINE_DIR}/bin:${HOME}/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"
    SERVICE_SPECS=(
      "com.herdr-super.trajectory-sync.plist:${ENGINE_DIR}/templates/launchd/com.herdr-super.trajectory-sync.plist.tmpl"
      "com.herdr-super.web.plist:${ENGINE_DIR}/templates/launchd/com.herdr-super.web.plist.tmpl"
    )
    ;;
  none)
    SERVICE_PATH="${ENGINE_DIR}/bin:${HOME}/.local/bin:/usr/local/bin:/usr/bin:/bin"
    SERVICE_SPECS=()
    ;;
  *)
    die "Invalid --service mode '${SERVICE_MODE}' (expected: auto, systemd, launchd, or none)"
    ;;
esac

if [[ -n "${SERVICE_DIR}" ]]; then
  SERVICE_DIR="$(resolve_abs "${SERVICE_DIR}")"
fi

TS="$(date +%Y%m%d-%H%M%S)"
BACKUP_DIR="${LEGACY_HOME}/.migration-backup-${TS}"

log_info "Mode         : ${MODE}"
log_info "Legacy home  : ${LEGACY_HOME}"
log_info "Engine dir   : ${ENGINE_DIR}"
log_info "Python bin   : ${PYTHON_BIN}"
log_info "super-web    : ${SUPER_WEB_BIN}"
log_info "Service mode : ${SERVICE_MODE}"
if [[ "${SERVICE_MODE}" != "none" ]]; then
  log_info "Service dir  : ${SERVICE_DIR}"
fi
log_info "Backup dir   : ${BACKUP_DIR}"
echo

check_running_herdr

# Pre-flight validation
if [[ ! -d "${LEGACY_HOME}" ]]; then
  if [[ "${MODE}" == "apply" ]]; then
    die "Legacy workspace directory does not exist: ${LEGACY_HOME}"
  else
    log_warn "Legacy workspace directory does not exist yet: ${LEGACY_HOME}"
  fi
fi

if [[ ! -f "${ENGINE_DIR}/super.example.json" ]]; then
  die "Engine repository looks incomplete (missing ${ENGINE_DIR}/super.example.json)"
fi

for rel in "${MANAGED_ENTRIES[@]}"; do
  if [[ ! -e "${ENGINE_DIR}/${rel}" ]]; then
    log_warn "Engine target not present yet: ${ENGINE_DIR}/${rel}"
  fi
done

if [[ ! -x "${SUPER_WEB_BIN}" ]]; then
  log_warn "super-web binary not built yet at ${SUPER_WEB_BIN}. Build with: (cd ${ENGINE_DIR} && make build)"
fi

# Inspect untouched runtime assets
log_info "In-place assets that will remain UNTOUCHED:"
for keep in state/threads.json threads context jobs team.jsonl roles/super/AGENTS.local.md roles/worker/AGENTS.local.md; do
  if [[ -e "${LEGACY_HOME}/${keep}" ]]; then
    printf '  [keep]    %s/%s\n' "${LEGACY_HOME}" "${keep}"
  else
    printf '  [absent]  %s/%s\n' "${LEGACY_HOME}" "${keep}"
  fi
done
echo

# Check backup & wrapper plan
log_info "Planned entrypoint migration (backup -> thin SUPER_HOME exec wrapper):"
BACKED_UP_ENTRIES=()
CREATED_ENTRIES=()

for rel in "${MANAGED_ENTRIES[@]}"; do
  src="${LEGACY_HOME}/${rel}"
  dst_backup="${BACKUP_DIR}/files/${rel}"
  engine_target="${ENGINE_DIR}/${rel}"
  if [[ -e "${src}" || -L "${src}" ]]; then
    log_step "Backup  ${src} -> ${dst_backup}"
    BACKED_UP_ENTRIES+=("${rel}")
  else
    log_step "New     ${src} (not present in legacy workspace; will create wrapper)"
    CREATED_ENTRIES+=("${rel}")
  fi
  log_step "Wrapper ${src} -> ${engine_target} (injecting SUPER_HOME=${LEGACY_HOME})"
done
echo

# Check super.json plan
TARGET_CFG="${LEGACY_HOME}/super.json"
CREATED_SUPER_JSON=0
if [[ -f "${TARGET_CFG}" ]]; then
  log_info "Preserving existing ${TARGET_CFG}"
else
  log_step "Generate ${TARGET_CFG} from ${ENGINE_DIR}/super.example.json"
  CREATED_SUPER_JSON=1
fi

# Check service rendering plan
BACKED_UP_SERVICES=()
CREATED_SERVICES=()
if [[ "${#SERVICE_SPECS[@]}" -gt 0 ]]; then
  echo
  log_info "Planned user service rendering (NO automatic restart):"
  for spec in "${SERVICE_SPECS[@]}"; do
    svc_name="${spec%%:*}"
    svc_tmpl="${spec#*:}"
    svc_dest="${SERVICE_DIR}/${svc_name}"
    if [[ -e "${svc_dest}" || -L "${svc_dest}" ]]; then
      log_step "Backup  ${svc_dest} -> ${BACKUP_DIR}/services/${svc_name}"
      BACKED_UP_SERVICES+=("${svc_name}")
    else
      CREATED_SERVICES+=("${svc_name}")
    fi
    log_step "Render  ${svc_tmpl} -> ${svc_dest}"
  done
fi

# Check legacy AGENTS.md prompt layering hint
for role in super worker; do
  if [[ -f "${LEGACY_HOME}/roles/${role}/AGENTS.md" && ! -f "${LEGACY_HOME}/roles/${role}/AGENTS.local.md" ]]; then
    log_warn "Found ${LEGACY_HOME}/roles/${role}/AGENTS.md without AGENTS.local.md."
    log_warn "Keep your private rules in ${LEGACY_HOME}/roles/${role}/AGENTS.local.md so the Engine's generic roles/${role}/AGENTS.md overlays cleanly."
  fi
done

if [[ "${MODE}" == "dry-run" ]]; then
  cat <<EOF

[dry-run] Dry-run complete. ZERO files were created, modified, or deleted.
[dry-run] To apply this migration, re-run with --apply:
            $0 --legacy-home "${LEGACY_HOME}" --engine-dir "${ENGINE_DIR}" --apply
EOF
  exit 0
fi

# ======================== APPLY PHASE ========================
echo
log_info "Applying migration..."

# Verify all engine targets exist before replacing legacy files
for rel in "${MANAGED_ENTRIES[@]}"; do
  [[ -e "${ENGINE_DIR}/${rel}" ]] || die "Refusing to --apply: engine file missing: ${ENGINE_DIR}/${rel}"
done

mkdir -p "${BACKUP_DIR}/files" "${BACKUP_DIR}/services"
chmod 0700 "${BACKUP_DIR}"

# 1. Backup existing entrypoints and install thin wrappers
for rel in "${MANAGED_ENTRIES[@]}"; do
  src="${LEGACY_HOME}/${rel}"
  dst_backup="${BACKUP_DIR}/files/${rel}"
  engine_target="${ENGINE_DIR}/${rel}"
  if [[ -e "${src}" || -L "${src}" ]]; then
    mkdir -p "$(dirname "${dst_backup}")"
    cp -a "${src}" "${dst_backup}"
  fi
  write_py_wrapper "${src}" "${engine_target}" "${LEGACY_HOME}" "${ENGINE_DIR}"
done

# 2. Ensure workspace subdirectories exist
mkdir -p \
  "${LEGACY_HOME}/state/inbox" \
  "${LEGACY_HOME}/state/media" \
  "${LEGACY_HOME}/threads/uploads" \
  "${LEGACY_HOME}/jobs" \
  "${LEGACY_HOME}/roles/super" \
  "${LEGACY_HOME}/roles/worker"

# 3. Generate super.json if absent
if [[ "${CREATED_SUPER_JSON}" -eq 1 ]]; then
  cp "${ENGINE_DIR}/super.example.json" "${TARGET_CFG}"
  chmod 0600 "${TARGET_CFG}"
fi

# 4. Backup & render user service files
if [[ "${#SERVICE_SPECS[@]}" -gt 0 ]]; then
  mkdir -p "${SERVICE_DIR}"
  for spec in "${SERVICE_SPECS[@]}"; do
    svc_name="${spec%%:*}"
    svc_tmpl="${spec#*:}"
    svc_dest="${SERVICE_DIR}/${svc_name}"
    if [[ -e "${svc_dest}" || -L "${svc_dest}" ]]; then
      cp -a "${svc_dest}" "${BACKUP_DIR}/services/${svc_name}"
    fi
    render_template "${svc_tmpl}" "${svc_dest}"
  done
fi

join_lines() {
  if [[ $# -eq 0 ]]; then
    return 0
  fi
  printf '%s\n' "$@"
}

# 5. Write rollback manifest
"${PYTHON_BIN}" - \
  "${BACKUP_DIR}/manifest.json" "${TS}" "${LEGACY_HOME}" "${ENGINE_DIR}" "${SERVICE_DIR}" \
  "${CREATED_SUPER_JSON}" \
  "$(join_lines ${BACKED_UP_ENTRIES[@]+"${BACKED_UP_ENTRIES[@]}"})" \
  "$(join_lines ${CREATED_ENTRIES[@]+"${CREATED_ENTRIES[@]}"})" \
  "$(join_lines ${BACKED_UP_SERVICES[@]+"${BACKED_UP_SERVICES[@]}"})" \
  "$(join_lines ${CREATED_SERVICES[@]+"${CREATED_SERVICES[@]}"})" <<'PY'
import json, sys

(
    manifest_path, ts, legacy_home, engine_dir, service_dir,
    created_cfg, backed_entries, created_entries, backed_svcs, created_svcs
) = sys.argv[1:11]

def split_lines(raw):
    return [line for line in raw.splitlines() if line.strip()]

manifest = {
    "created_at": ts,
    "legacy_home": legacy_home,
    "engine_dir": engine_dir,
    "service_dir": service_dir,
    "created_super_json": created_cfg == "1",
    "backed_up_entries": split_lines(backed_entries),
    "created_entries": split_lines(created_entries),
    "backed_up_services": split_lines(backed_svcs),
    "created_services": split_lines(created_svcs),
}
with open(manifest_path, "w", encoding="utf-8") as f:
    json.dump(manifest, f, indent=2, ensure_ascii=False)
    f.write("\n")
PY

cat <<EOF

Migration applied cleanly!
  Backup saved to : ${BACKUP_DIR}
  herdr sessions  : UNTOUCHED
  Services        : Rendered ONLY (NOT restarted automatically)

Required review & manual activation steps:
  1. Edit ${TARGET_CFG} to match your machine name, herdr session, models, and
     any custom board/inbox keys (e.g. local_machine, herdr_session, super, levels,
     board.extra_context_keys, board.extra_image_roots, inbox.legacy_dirs).
  2. Move any private prompt rules into:
       ${LEGACY_HOME}/roles/super/AGENTS.local.md
       ${LEGACY_HOME}/roles/worker/AGENTS.local.md
  3. Verify CLI wrappers against your existing board (read-only):
       ${LEGACY_HOME}/bin/panel ls
       ${LEGACY_HOME}/bin/team ls
EOF

case "${SERVICE_MODE}" in
  systemd)
    cat <<EOF
  4. Reload and restart user services when ready:
       systemctl --user daemon-reload
       systemctl --user restart super-trajectory-sync.service
       systemctl --user status super-trajectory-sync.service
       # Optional standalone web board:
       systemctl --user enable --now super-web.service
     Check daemon logs:
       journalctl --user -u super-trajectory-sync -n 50 --no-pager
EOF
    ;;
  launchd)
    cat <<EOF
  4. Reload user LaunchAgents when ready:
       launchctl bootout "gui/\$(id -u)" "${SERVICE_DIR}/com.herdr-super.trajectory-sync.plist" 2>/dev/null || true
       launchctl bootstrap "gui/\$(id -u)" "${SERVICE_DIR}/com.herdr-super.trajectory-sync.plist"
       # Optional standalone web board:
       launchctl bootstrap "gui/\$(id -u)" "${SERVICE_DIR}/com.herdr-super.web.plist"
EOF
    ;;
esac

cat <<EOF

One-command rollback (if anything looks off):
  $0 --rollback "${BACKUP_DIR}"
EOF

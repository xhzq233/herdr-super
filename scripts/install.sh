#!/usr/bin/env bash
# Initialize a fresh herdr-super workspace ($SUPER_HOME), optionally link CLI
# entrypoints, and render Linux systemd or macOS launchd user service files.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DEFAULT_ENGINE_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"

SUPER_HOME_ARG="${SUPER_HOME:-${HOME}/super}"
ENGINE_DIR="${DEFAULT_ENGINE_DIR}"
LINK_BIN_DIR=""
NO_LINK_BIN=0
SERVICE_MODE="auto"
SERVICE_DIR=""
LISTEN_ADDR="127.0.0.1:7682"
AUTH_MODE="local"
PYTHON_BIN=""
SUPER_WEB_BIN=""
DRY_RUN=0

usage() {
  cat <<'EOF'
Usage: scripts/install.sh [options]

Initialize a fresh herdr-super workspace ($SUPER_HOME), link CLI commands, and
render Linux (systemd --user) or macOS (launchd) service definitions.

Options:
  --super-home <dir>     Workspace directory (default: ${SUPER_HOME:-$HOME/super})
  --engine-dir <dir>     herdr-super engine repo path (default: repo root)
  --link-bin <dir>       Symlink bin/{team,panel,panel-deliver,lark-ctl,herdr-super-lark-*}
                         (and herdr-super-web if built) into <dir>
                         (default: <super-home>/bin; e.g. ~/.local/bin)
  --no-link-bin          Skip creating CLI symlinks
  --service <mode>       Service template mode: auto | systemd | launchd | none
                         (default: auto)
  --service-dir <dir>    Override destination directory for rendered service files
                         (default: ~/.config/systemd/user or ~/Library/LaunchAgents)
  --listen <addr>        herdr-super-web listen address (default: 127.0.0.1:7682)
  --auth <mode>          herdr-super-web auth mode: none | local | form (default: local)
  --python <path>        Python 3 binary path (default: auto-detected python3)
  --super-web <path>     herdr-super-web binary path (default: <engine-dir>/bin/herdr-super-web)
  --dry-run              Preview every planned action without changing any files
  -h, --help             Show this help message
EOF
}

log_info() {
  printf '[install] %s\n' "$*"
}

log_warn() {
  printf '[install][WARN] %s\n' "$*" >&2
}

log_plan() {
  if [[ "${DRY_RUN}" -eq 1 ]]; then
    printf '[dry-run] %s\n' "$*"
  else
    printf '[apply]   %s\n' "$*"
  fi
}

die() {
  printf '[install][ERROR] %s\n' "$*" >&2
  exit 1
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
  if [[ ! -f "${tmpl}" ]]; then
    die "Template not found: ${tmpl}"
  fi
  log_plan "Render ${tmpl} -> ${dest}"
  if [[ "${DRY_RUN}" -eq 1 ]]; then
    return 0
  fi
  mkdir -p "$(dirname "${dest}")"
  "${PYTHON_BIN}" - "${tmpl}" "${dest}" \
    "${ENGINE_DIR}" "${SUPER_HOME_DIR}" "${PYTHON_BIN}" "${SUPER_WEB_BIN}" \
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
fd, tmp_path = tempfile.mkstemp(prefix=".herdr-super-tmpl-", dir=dest_dir)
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

link_one() {
  local src="$1"
  local dst="$2"
  if [[ ! -e "${src}" ]]; then
    log_warn "Skipping link (source not found yet): ${src}"
    return 0
  fi
  if [[ -e "${dst}" && ! -L "${dst}" ]]; then
    die "Refusing to overwrite regular file ${dst}. If migrating an existing legacy workspace, run scripts/migrate-from-legacy.sh instead."
  fi
  log_plan "Symlink ${dst} -> ${src}"
  if [[ "${DRY_RUN}" -eq 1 ]]; then
    return 0
  fi
  mkdir -p "$(dirname "${dst}")"
  ln -sfn "${src}" "${dst}"
}

while [[ $# -gt 0 ]]; do
  case "$1" in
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
    --link-bin)
      [[ $# -ge 2 ]] || die "--link-bin requires a value"
      LINK_BIN_DIR="$2"
      NO_LINK_BIN=0
      shift 2
      ;;
    --no-link-bin)
      NO_LINK_BIN=1
      shift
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
    --dry-run)
      DRY_RUN=1
      shift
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

case "${AUTH_MODE}" in
  none|local|form) ;;
  *) die "Invalid --auth mode '${AUTH_MODE}' (expected: none, local, or form)" ;;
esac

ENGINE_DIR="$(resolve_abs "${ENGINE_DIR}")"
SUPER_HOME_DIR="$(resolve_abs "${SUPER_HOME_ARG}")"

if [[ "${ENGINE_DIR}" == "${SUPER_HOME_DIR}" ]]; then
  die "Workspace (--super-home) must be separate from Engine repo (--engine-dir): ${ENGINE_DIR}"
fi

if [[ -z "${LINK_BIN_DIR}" ]]; then
  LINK_BIN_DIR="${SUPER_HOME_DIR}/bin"
else
  LINK_BIN_DIR="$(resolve_abs "${LINK_BIN_DIR}")"
fi

if [[ -z "${PYTHON_BIN}" ]]; then
  PYTHON_BIN="$(command -v python3 || true)"
  [[ -n "${PYTHON_BIN}" ]] || die "python3 not found in PATH; specify --python <path>"
fi
if [[ -z "${SUPER_WEB_BIN}" ]]; then
  if [[ -x "${ENGINE_DIR}/bin/herdr-super-web" || ! -x "${ENGINE_DIR}/bin/super-web" ]]; then
    SUPER_WEB_BIN="${ENGINE_DIR}/bin/herdr-super-web"
  else
    SUPER_WEB_BIN="${ENGINE_DIR}/bin/super-web"
  fi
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
    ;;
  launchd)
    [[ -n "${SERVICE_DIR}" ]] || SERVICE_DIR="${HOME}/Library/LaunchAgents"
    SERVICE_PATH="${ENGINE_DIR}/bin:${HOME}/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"
    ;;
  none)
    SERVICE_PATH="${ENGINE_DIR}/bin:${HOME}/.local/bin:/usr/local/bin:/usr/bin:/bin"
    ;;
  *)
    die "Invalid --service mode '${SERVICE_MODE}' (expected: auto, systemd, launchd, or none)"
    ;;
esac

if [[ -n "${SERVICE_DIR}" ]]; then
  SERVICE_DIR="$(resolve_abs "${SERVICE_DIR}")"
fi

log_info "Engine dir      : ${ENGINE_DIR}"
log_info "Workspace       : ${SUPER_HOME_DIR}"
log_info "Python bin      : ${PYTHON_BIN}"
log_info "herdr-super-web : ${SUPER_WEB_BIN}"
log_info "Service mode    : ${SERVICE_MODE}"
if [[ "${SERVICE_MODE}" != "none" ]]; then
  log_info "Service dir     : ${SERVICE_DIR}"
fi
if [[ "${DRY_RUN}" -eq 1 ]]; then
  log_info "Mode            : DRY-RUN (no files will be created or modified)"
fi

# Prerequisite checks (non-fatal warnings so setup can proceed cleanly)
command -v herdr >/dev/null 2>&1 || log_warn "'herdr' not found in PATH yet. Install herdr before running 'team up'."
command -v ttyd >/dev/null 2>&1 || log_warn "'ttyd' not found in PATH yet. Install ttyd to enable the built-in /terminal view."
if ! command -v agy >/dev/null 2>&1 && ! command -v claude >/dev/null 2>&1; then
  log_warn "Neither 'agy' nor 'claude' found in PATH yet."
fi
if [[ ! -x "${SUPER_WEB_BIN}" ]]; then
  log_warn "herdr-super-web binary not built yet at ${SUPER_WEB_BIN}. Build it with: (cd ${ENGINE_DIR} && make build)"
fi

# 1. Create workspace directory tree
WORKSPACE_DIRS=(
  "${SUPER_HOME_DIR}"
  "${SUPER_HOME_DIR}/state"
  "${SUPER_HOME_DIR}/state/inbox"
  "${SUPER_HOME_DIR}/state/media"
  "${SUPER_HOME_DIR}/threads"
  "${SUPER_HOME_DIR}/threads/uploads"
  "${SUPER_HOME_DIR}/jobs"
  "${SUPER_HOME_DIR}/context"
  "${SUPER_HOME_DIR}/context/projects"
  "${SUPER_HOME_DIR}/context/infra"
  "${SUPER_HOME_DIR}/roles"
  "${SUPER_HOME_DIR}/roles/super"
  "${SUPER_HOME_DIR}/roles/worker"
)

for d in "${WORKSPACE_DIRS[@]}"; do
  if [[ ! -d "${d}" ]]; then
    log_plan "Create directory ${d}"
    if [[ "${DRY_RUN}" -eq 0 ]]; then
      mkdir -p "${d}"
    fi
  fi
done

# 2. Initialize missing workspace templates from templates/workspace/ (never overwrite)
WORKSPACE_TMPL_DIR="${ENGINE_DIR}/templates/workspace"
TARGET_CFG="${SUPER_HOME_DIR}/super.json"
[[ -d "${WORKSPACE_TMPL_DIR}" ]] || die "Missing workspace templates directory: ${WORKSPACE_TMPL_DIR}"

while IFS= read -r rel_file; do
  [[ -n "${rel_file}" ]] || continue
  src_file="${WORKSPACE_TMPL_DIR}/${rel_file}"
  dst_file="${SUPER_HOME_DIR}/${rel_file}"
  if [[ -e "${dst_file}" || -L "${dst_file}" ]]; then
    log_info "Preserving existing ${dst_file}"
    continue
  fi
  log_plan "Copy ${src_file} -> ${dst_file}"
  if [[ "${DRY_RUN}" -eq 0 ]]; then
    mkdir -p "$(dirname "${dst_file}")"
    cp "${src_file}" "${dst_file}"
    if [[ "${rel_file}" == "super.json" ]]; then
      chmod 0600 "${dst_file}"
    else
      chmod 0644 "${dst_file}"
    fi
  fi
done < <(
  "${PYTHON_BIN}" - "${WORKSPACE_TMPL_DIR}" <<'PY'
import os, sys

root = sys.argv[1]
rels = []
for dirpath, dirnames, filenames in os.walk(root):
    dirnames.sort()
    filenames.sort()
    rel_dir = os.path.relpath(dirpath, root)
    for fname in filenames:
        rel = fname if rel_dir == "." else os.path.join(rel_dir, fname)
        rels.append(rel.replace(os.sep, "/"))
for rel in sorted(rels):
    print(rel)
PY
)

# 3. Symlink CLI binaries
if [[ "${NO_LINK_BIN}" -eq 0 ]]; then
  for tool in team panel panel-deliver herdr-super-lark-gateway herdr-super-lark-bridge lark-ctl; do
    link_one "${ENGINE_DIR}/bin/${tool}" "${LINK_BIN_DIR}/${tool}"
  done
  if [[ -x "${SUPER_WEB_BIN}" ]]; then
    link_one "${SUPER_WEB_BIN}" "${LINK_BIN_DIR}/herdr-super-web"
  fi
else
  log_info "Skipping CLI symlinks (--no-link-bin)"
fi

# 4. Render user service definitions (never auto-start)
case "${SERVICE_MODE}" in
  systemd)
    render_template \
      "${ENGINE_DIR}/templates/systemd/herdr-super-web.service.tmpl" \
      "${SERVICE_DIR}/herdr-super-web.service"
    render_template \
      "${ENGINE_DIR}/templates/systemd/herdr-super-sync.service.tmpl" \
      "${SERVICE_DIR}/herdr-super-sync.service"
    render_template \
      "${ENGINE_DIR}/templates/systemd/herdr-super-lark-gateway.service.tmpl" \
      "${SERVICE_DIR}/herdr-super-lark-gateway.service"
    render_template \
      "${ENGINE_DIR}/templates/systemd/herdr-super-lark-bridge.service.tmpl" \
      "${SERVICE_DIR}/herdr-super-lark-bridge.service"
    ;;
  launchd)
    render_template \
      "${ENGINE_DIR}/templates/launchd/com.herdr-super.web.plist.tmpl" \
      "${SERVICE_DIR}/com.herdr-super.web.plist"
    render_template \
      "${ENGINE_DIR}/templates/launchd/com.herdr-super.sync.plist.tmpl" \
      "${SERVICE_DIR}/com.herdr-super.sync.plist"
    render_template \
      "${ENGINE_DIR}/templates/launchd/com.herdr-super.lark-gateway.plist.tmpl" \
      "${SERVICE_DIR}/com.herdr-super.lark-gateway.plist"
    render_template \
      "${ENGINE_DIR}/templates/launchd/com.herdr-super.lark-bridge.plist.tmpl" \
      "${SERVICE_DIR}/com.herdr-super.lark-bridge.plist"
    ;;
  none)
    log_info "Skipping service template rendering (--service none)"
    ;;
esac

# 5. Print next steps
cat <<EOF

Next steps:
  1. Review and customize your workspace config:
       ${TARGET_CFG}
  2. Customize your personal context & private role overrides (optional: 'git init' inside ${SUPER_HOME_DIR}):
       ${SUPER_HOME_DIR}/context/projects/README.md
       ${SUPER_HOME_DIR}/context/infra/README.md
       ${SUPER_HOME_DIR}/roles/super/AGENTS.local.md
       ${SUPER_HOME_DIR}/roles/worker/AGENTS.local.md
  3. Export SUPER_HOME in your shell profile (optional if using default ~/super):
       export SUPER_HOME="${SUPER_HOME_DIR}"
       export PATH="${LINK_BIN_DIR}:\$PATH"
  4. Start Super inside a herdr session:
       team up
EOF

case "${SERVICE_MODE}" in
  systemd)
    cat <<EOF
  5. Enable and start user services (Linux systemd):
       systemctl --user daemon-reload
       systemctl --user enable --now herdr-super-web.service
       systemctl --user enable --now herdr-super-sync.service
       # Optional (after setting lark_gateway.enabled=true in super.json and running Bridge from https://github.com/xhzq233/LarkAgentX):
       # systemctl --user enable --now herdr-super-lark-gateway.service
     Inspect logs:
       journalctl --user -u herdr-super-web -f
       journalctl --user -u herdr-super-sync -f
EOF
    ;;
  launchd)
    cat <<EOF
  5. Load user LaunchAgents (macOS launchd):
       launchctl bootstrap "gui/\$(id -u)" "${SERVICE_DIR}/com.herdr-super.web.plist"
       launchctl bootstrap "gui/\$(id -u)" "${SERVICE_DIR}/com.herdr-super.sync.plist"
       # Optional (after setting lark_gateway.enabled=true in super.json and running Bridge from https://github.com/xhzq233/LarkAgentX):
       # launchctl bootstrap "gui/\$(id -u)" "${SERVICE_DIR}/com.herdr-super.lark-gateway.plist"
     Inspect logs:
       tail -f "${SUPER_HOME_DIR}/jobs/herdr-super-web.stderr.log"
       tail -f "${SUPER_HOME_DIR}/jobs/herdr-super-sync.stderr.log"
EOF
    ;;
esac

#!/usr/bin/env bash

set -Eeuo pipefail

readonly REPOSITORY="404-git-404/404-probe"
readonly DEFAULT_VERSION="v2.0.0"
readonly INSTALL_HELPER="/usr/local/sbin/404-probe-install"
readonly SERVER_BINARY="/usr/local/bin/404-probe-server"
readonly AGENT_BINARY="/usr/local/bin/404-probe-agent"
readonly CONFIG_DIRECTORY="/etc/404-probe"
readonly STATE_DIRECTORY="/var/lib/404-probe"
readonly SELECTOR_ORDER_FILE="${CONFIG_DIRECTORY}/selector-order.json"
readonly SERVER_DATABASE="${STATE_DIRECTORY}/404-probe.db"
readonly SERVER_UNIT="/etc/systemd/system/404-probe-server.service"
readonly AGENT_UNIT="/etc/systemd/system/404-probe-agent.service"
readonly AGENT_UPDATER_UNIT="/etc/systemd/system/404-probe-agent-updater.service"
readonly AGENT_UPDATER_STATE="/var/lib/404-probe-updater"
readonly AGENT_UPDATER_SOCKET="/run/404-probe/agent-updater.sock"
readonly AGENT_REMOVAL_WORKER_UNIT="/etc/systemd/system/404-probe-agent-removal.service"
readonly AGENT_REMOVAL_FINALIZER_UNIT="/etc/systemd/system/404-probe-agent-removal-finalize.service"
readonly AGENT_REMOVAL_STATE_DIRECTORY="${AGENT_UPDATER_STATE}/removal"
readonly AGENT_REMOVAL_REQUEST_FILE="${AGENT_REMOVAL_STATE_DIRECTORY}/request.json"
readonly AGENT_REMOVAL_FINISHED_MARKER="${AGENT_REMOVAL_STATE_DIRECTORY}/agent-uninstalled"
readonly AGENT_REMOVAL_WORKER_BINARY="/usr/local/bin/.404-probe-agent-removal-worker"
readonly SECURITY_STATE_DIRECTORY="/var/lib/404-probe-security"
readonly SECURITY_EXPORT_DIRECTORY="${SECURITY_STATE_DIRECTORY}/export"
readonly SECURITY_SERVICE_UNIT="/etc/systemd/system/404-probe-security-collect.service"
readonly SECURITY_TIMER_UNIT="/etc/systemd/system/404-probe-security-collect.timer"
readonly SERVICE_USER="404-probe"

readonly LOCAL_AGENT_USER="404-probe-local"
readonly LOCAL_AGENT_BINARY="/usr/local/bin/404-probe-local-agent"
readonly LOCAL_AGENT_CONFIG="/etc/404-probe-local-agent"
readonly LOCAL_AGENT_STATE="/var/lib/404-probe-local-agent"
readonly LOCAL_AGENT_UNIT="/etc/systemd/system/404-probe-local-agent.service"
readonly LOCAL_ROOT_STATE="/var/lib/404-probe-local-root-collector"
readonly ROOT_COLLECTOR_STATE="/var/lib/404-probe-root-collector"
readonly HA_CONFIG_FILE="/etc/404-probe/ha/ha.json"
# The nearby panel program of a primary/standby pair.
readonly PANEL_USER="404-probe-panel"
readonly PANEL_CONFIG_DIRECTORY="/etc/404-probe-panel"
readonly PANEL_STATE_DIRECTORY="/var/lib/404-probe-panel"
readonly ENROLLMENT_PREFIX="404p1_"
readonly SERVER_UPGRADE_DIRECTORY="/var/lib/404-probe-upgrade"
readonly SERVER_UPGRADE_STATE="${SERVER_UPGRADE_DIRECTORY}/pending"
readonly SERVER_UPGRADE_BACKUP="${SERVER_UPGRADE_DIRECTORY}/backup"
readonly SERVER_UPGRADE_CANDIDATE="/usr/local/bin/.404-probe-server.candidate"
readonly SERVER_UPGRADE_HELPER_CANDIDATE="${INSTALL_HELPER}.candidate"
readonly SERVER_UPGRADE_LOCK_DIRECTORY="/run/404-probe-upgrade"
readonly SERVER_BACKUP_RECOVERY_DIRECTORY="/var/lib/404-probe-backup-recovery"
readonly SERVER_UPGRADE_LOCK="${SERVER_UPGRADE_LOCK_DIRECTORY}/server.lock"
readonly DOWNLOAD_CONNECT_TIMEOUT_SECONDS=10
readonly DOWNLOAD_STALL_SECONDS=60
readonly DOWNLOAD_SPEED_LIMIT=1024
readonly DOWNLOAD_RETRY_MAX_SECONDS=1800
readonly DOWNLOAD_RETRIES=4

INSTALL_TRANSACTION_ACTIVE=0
INSTALL_TRANSACTION_ROLE=""
INSTALL_TRANSACTION_UNIT=""
INSTALL_TRANSACTION_CONFIG_DIRECTORY_CREATED=0
INSTALL_TRANSACTION_STATE_DIRECTORY_CREATED=0
INSTALL_TRANSACTION_USER_CREATED=0
INSTALL_TRANSACTION_UPDATER_STATE_CREATED=0
INSTALL_TRANSACTION_SECURITY_STATE_CREATED=0
INSTALL_TRANSACTION_AGENT_SBIN_CREATED=0
INSTALL_TRANSACTION_PATHS=()

oneclick_consumed_hint() {
  if [[ -n "${ONECLICK_REATTACH:-}" ]]; then
    printf '404-probe installer: 重新接入命令已使用，请在面板重新生成。\n' >&2
  else
    printf '404-probe installer: 注册 token 已被使用，请在面板重新生成命令 (the registration token was already used; generate a new command in the panel).\n' >&2
  fi
}

oneclick_die() {
  local enrollment_message="$1" reattach_message="$2"
  if [[ -n "${ONECLICK_REATTACH:-}" ]]; then die "${reattach_message}"; fi
  die "${enrollment_message}"
}

die() {
  printf '404-probe installer: %s\n' "$*" >&2
  # A one-click registration token that was redeemed is spent, whatever happens next; outside the install
  # transaction (which prints the same hint when it rolls back) say so here.
  if [[ "${ONECLICK_REDEEMED:-0}" == 1 && "${INSTALL_TRANSACTION_ACTIVE:-0}" != 1 ]]; then
    oneclick_consumed_hint
  fi
  exit 1
}

note() {
  printf '\n%s\n' "$*"
}

report_download_failure() {
  local status="$1" diagnostic="$2"
  if [[ -n "${diagnostic}" ]]; then printf '%s\n' "${diagnostic}" >&2; fi
  if (( status == 124 )); then
    printf '404-probe installer: 超过总上限 30 分钟；请参阅 README“网络慢时的升级办法”。\n' >&2
  fi
}

forward_curl_progress() {
  local segment
  # The progress bar emits CR-delimited updates. Its final segment can end
  # with a newline and a curl diagnostic. Forward the progress bytes only.
  while IFS= read -r -d $'\r' segment; do
    printf '%s\r' "${segment}"
  done
  case "${segment}" in
    curl:\ \(*) ;;
    *$'\n'curl:\ \(*) printf '%s\n' "${segment%%$'\n'curl: (*}" ;;
    *) printf '%s' "${segment}" ;;
  esac
}

curl_with_retry() {
  local deadline="${DOWNLOAD_DEADLINE_SECONDS:-$((SECONDS + DOWNLOAD_RETRY_MAX_SECONDS))}"
  local remaining attempt=0 delay=1 status error_text=""
  local show_progress=0
  local -a display_args=(--silent --show-error)
  if [[ -t 1 && -t 2 ]]; then
    show_progress=1
    display_args=(--progress-bar --show-error)
  fi
  while :; do
    remaining=$((deadline - SECONDS))
    if (( remaining <= 0 )); then
      status=124
      break
    fi
    # Keep curl's stdout on the caller's stdout and capture stderr in memory.
    # When interactive, tee also streams the original progress bytes.
    if { error_text="$(
      progress_output=()
      if (( show_progress )); then
        exec {progress_fd}> >(forward_curl_progress >&2)
        progress_pid=$!
        progress_output=("/dev/fd/${progress_fd}")
      fi
      if LC_ALL=C curl --fail "${display_args[@]}" --location --proto '=https' --tlsv1.2 \
        --connect-timeout "${DOWNLOAD_CONNECT_TIMEOUT_SECONDS}" \
        --speed-limit "${DOWNLOAD_SPEED_LIMIT}" --speed-time "${DOWNLOAD_STALL_SECONDS}" \
        --max-time "${remaining}" "$@" 2>&1 >&3 | tee "${progress_output[@]}"; then
        exit_status=0
      else
        exit_status="${PIPESTATUS[0]}"
      fi
      if (( show_progress )); then
        exec {progress_fd}>&-
        wait "${progress_pid}"
      fi
      exit "${exit_status}"
    )"; } 3>&1; then
      return 0
    else
      status=$?
    fi
    if (( show_progress )); then
      error_text="${error_text##*$'\r'}"
      case "${error_text}" in
        curl:\ \(*) ;;
        *$'\n'curl:\ \(*) error_text="curl: (${error_text##*$'\n'curl: (}" ;;
        *) error_text="" ;;
      esac
    fi
    if (( SECONDS >= deadline )); then
      status=124
      break
    fi
    if [[ "${status}" == 33 && -n "${DOWNLOAD_PARTIAL_FILE:-}" ]]; then
      # The endpoint rejected Range. Retry the full object.
      rm -f -- "${DOWNLOAD_PARTIAL_FILE}" || break
    elif [[ "${status}" == 28 && "${error_text}" == *'Operation too slow'* ]]; then
      printf '404-probe installer: 下载卡住（60 秒低于 1 KB/s）；请参阅 README“网络慢时的升级办法”。\n' >&2
    elif [[ "${status}" == 5 || "${status}" == 6 || "${status}" == 7 || "${status}" == 28 ]]; then
      printf '404-probe installer: 连接失败；请参阅 README“网络慢时的升级办法”。\n' >&2
    fi
    if (( attempt >= DOWNLOAD_RETRIES )); then
      break
    fi
    attempt=$((attempt + 1))
    remaining=$((deadline - SECONDS))
    (( delay <= remaining )) || delay="${remaining}"
    sleep "${delay}"
    (( delay >= 16 )) || delay=$((delay * 2))
  done
  # 124 is reserved here for expiration of the shared deadline.
  if [[ "${DOWNLOAD_DEFER_ERRORS:-0}" == 1 ]]; then
    curl_diagnostic="${error_text}"
  else
    report_download_failure "${status}" "${error_text}"
  fi
  return "${status}"
}

# Download to a sibling partial file so curl can resume bytes received before a
# transient timeout. The rename is atomic and callers authenticate the finished
# file before use. Multiple URLs here are different sources. The validated API
# fallback for the same release asset is a separate call that keeps the partial.
download_to_file() {
  local destination="$1" url partial deadline status=1 previous_url="" curl_diagnostic=""
  local -a extra_args=()
  shift
  partial="${destination}.partial"
  deadline="${DOWNLOAD_DEADLINE_SECONDS:-$((SECONDS + DOWNLOAD_RETRY_MAX_SECONDS))}"
  [[ -z "${DOWNLOAD_ACCEPT_HEADER:-}" ]] || extra_args+=(--header "Accept: ${DOWNLOAD_ACCEPT_HEADER}")
  [[ ! -L "${partial}" && ( ! -e "${partial}" || -f "${partial}" ) ]] \
    || die "unsafe partial download path: ${partial}"
  for url in "$@"; do
    [[ -z "${previous_url}" || "${previous_url}" == "${url}" ]] || rm -f -- "${partial}" || return 1
    previous_url="${url}"
    if DOWNLOAD_DEADLINE_SECONDS="${deadline}" DOWNLOAD_DEFER_ERRORS=1 DOWNLOAD_PARTIAL_FILE="${partial}" \
      curl_with_retry "${extra_args[@]}" --continue-at - --output "${partial}" "${url}"; then
      [[ -f "${partial}" && ! -L "${partial}" ]] || die "download did not create a regular file"
      mv -f -- "${partial}" "${destination}"
      return 0
    else
      status=$?
    fi
    note "Download entry failed; trying the next official entry for the same asset."
    (( status != 124 )) || break
  done
  [[ "${DOWNLOAD_PRESERVE_PARTIAL:-0}" == 1 ]] || rm -f -- "${partial}"
  if [[ "${DOWNLOAD_DEFER_ERRORS:-0}" == 1 ]]; then
    download_error="${curl_diagnostic}"
  else
    report_download_failure "${status}" "${curl_diagnostic}"
  fi
  return "${status}"
}

release_version() {
  local version="$1" part
  [[ ${#version} -le 64 && "${version}" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(beta|rc)\.[1-9][0-9]*)?$ ]] || return 1
  version="${version#v}"; version="${version/-beta./.}"; version="${version/-rc./.}"
  local -a parts; IFS=. read -r -a parts <<<"${version}"
  for part in "${parts[@]}"; do
    [[ ${#part} -lt 20 || ( ${#part} -eq 20 && ! "${part}" > 18446744073709551615 ) ]] || return 1
  done
}

download_release_asset() {
  local version="$1" name="$2" destination="$3" api_document api_url tag deadline status
  local download_error="" curl_diagnostic=""
  release_version "${version}" || die "release asset version must be stable or explicit beta.N/rc.N"
  [[ "${name}" =~ ^[A-Za-z0-9._-]+$ ]] || die "release asset name is invalid"
  deadline=$((SECONDS + DOWNLOAD_RETRY_MAX_SECONDS))
  if DOWNLOAD_DEADLINE_SECONDS="${deadline}" DOWNLOAD_PRESERVE_PARTIAL=1 DOWNLOAD_DEFER_ERRORS=1 \
    download_to_file "${destination}" "https://github.com/${REPOSITORY}/releases/download/${version}/${name}"; then
    return 0
  else
    status=$?
  fi
  if (( status == 124 || SECONDS >= deadline )); then
    rm -f -- "${destination}.partial"
    report_download_failure 124 "${download_error}"
    return 1
  fi
  api_document="${destination}.release-api.json"
  DOWNLOAD_DEADLINE_SECONDS="${deadline}" DOWNLOAD_DEFER_ERRORS=1 curl_with_retry --header 'Accept: application/vnd.github+json' \
    --output "${api_document}" "https://api.github.com/repos/${REPOSITORY}/releases/tags/${version}" \
    || { status=$?; rm -f -- "${destination}.partial" "${api_document}"; report_download_failure "${status}" "${curl_diagnostic:-${download_error}}"; return 1; }
	tag="$(sed -n 's/^[[:space:]]*"tag_name":[[:space:]]*"\([^"]*\)".*/\1/p' "${api_document}")"
	[[ "${tag}" == "${version}" ]] || { rm -f -- "${destination}.partial" "${api_document}"; report_download_failure 1 "${download_error}"; return 1; }
	api_url="$(awk -v wanted="${name}" '
	  /^[[:space:]]*"url":[[:space:]]*"https:\/\/api\.github\.com\/repos\/404-git-404\/404-probe\/releases\/assets\/[0-9]+"/ {
	    candidate=$0; sub(/^[^"]*"url":[[:space:]]*"/, "", candidate); sub(/".*/, "", candidate)
	  }
	  /^[[:space:]]*"name":[[:space:]]*"/ {
	    asset=$0; sub(/^[^"]*"name":[[:space:]]*"/, "", asset); sub(/".*/, "", asset)
	    if (asset == wanted && candidate != "") { count++; result=candidate }
	  }
	  END { if (count == 1) print result }
	' "${api_document}")"
	rm -f -- "${api_document}"
	[[ "${api_url}" =~ ^https://api\.github\.com/repos/404-git-404/404-probe/releases/assets/[0-9]+$ ]] \
	  || { rm -f -- "${destination}.partial"; report_download_failure 1 "${download_error}"; return 1; }
	DOWNLOAD_DEADLINE_SECONDS="${deadline}" DOWNLOAD_ACCEPT_HEADER='application/octet-stream' \
	  download_to_file "${destination}" "${api_url}"
}

canonical_version() {
  release_version "$1" && [[ "$1" != *-* ]]
}

target_version() {
  local version="${PROBE_404_VERSION:-${DEFAULT_VERSION}}"
  release_version "${version}" || die "target version must be stable or explicit beta.N/rc.N"
  printf '%s\n' "${version}"
}

bootstrap_latest_installer() (
  local effective latest release_base temporary_directory installer checksum_line status
  local supplied_token="${PROBE_404_ENROLL_TOKEN:-}" supplied_file="${PROBE_404_ENROLL_TOKEN_FILE:-}"
  unset PROBE_404_ENROLL_TOKEN PROBE_404_ENROLL_TOKEN_FILE
  if [[ -n "${PROBE_404_VERSION:-}" ]]; then
    latest="${PROBE_404_VERSION}"
    release_version "${latest}" || die "explicit target version must be stable or beta.N/rc.N"
  elif [[ "${1:-}" == --reattach || ( -z "${1:-}" && -n "${PROBE_404_ROLE:-}${supplied_token}${supplied_file}" ) ]]; then
    # The panel's command fetches this installer from the Server's own release; keep that version.
    latest="${DEFAULT_VERSION}"
  else
    effective="$(curl_with_retry \
      --output /dev/null --write-out '%{url_effective}' "https://github.com/${REPOSITORY}/releases/latest")" \
      || die "could not resolve the latest stable release"
    latest="${effective##*/}"
    canonical_version "${latest}" || die "latest stable release returned a non-canonical version"
    [[ "${effective}" == "https://github.com/${REPOSITORY}/releases/tag/${latest}" ]] \
      || die "latest stable release redirected outside the official repository"
  fi
  release_base="https://github.com/${REPOSITORY}/releases/download/${latest}"
  temporary_directory="$(mktemp -d)"
  trap 'rm -rf -- "${temporary_directory}"' EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
  installer="${temporary_directory}/install.sh"
  download_to_file "${installer}" \
    "${release_base}/install.sh" \
    "https://raw.githubusercontent.com/${REPOSITORY}/${latest}/install.sh" \
    || die "could not download the ${latest} installer from official entries"
  download_release_asset "${latest}" SHA256SUMS "${temporary_directory}/SHA256SUMS" \
    || die "could not download the ${latest} checksum manifest from official entries"
  checksum_line="$(grep -E '^[[:xdigit:]]{64}  install\.sh$' "${temporary_directory}/SHA256SUMS" || true)"
  [[ "$(printf '%s\n' "${checksum_line}" | grep -c .)" -eq 1 ]] || die "latest release does not authenticate install.sh exactly once"
  (cd "${temporary_directory}" && printf '%s\n' "${checksum_line}" | sha256sum --check --strict -) \
    || die "latest release installer checksum verification failed"
  if LC_ALL=C grep -q $'\r' "${installer}"; then
    die "latest release installer contains carriage returns"
  fi
  bash -n "${installer}" || die "latest release installer failed syntax validation"
  if [[ -n "${supplied_token}" ]]; then export PROBE_404_ENROLL_TOKEN="${supplied_token}"; fi
  if [[ -n "${supplied_file}" ]]; then export PROBE_404_ENROLL_TOKEN_FILE="${supplied_file}"; fi
  PROBE_404_INSTALLER_BOOTSTRAPPED=1 PROBE_404_BOOTSTRAP_SHA256SUMS="${temporary_directory}/SHA256SUMS" \
    PROBE_404_VERSION="${latest}" bash "${installer}" "$@"
  status=$?
  exit "${status}"
)

usage() {
  cat <<'EOF'
Usage:
  404-probe-install                 install, or offer a protected existing-Server upgrade
  404-probe-install agent --server <origin>
  PROBE_404_ROLE=agent PROBE_404_SERVER=<origin> PROBE_404_ENROLL_TOKEN=<token> bash install.sh --reattach
  404-probe-install setup-local-agent      monitor this Server over loopback
  404-probe-install setup-root-collector   enable Debian root checks
  404-probe-install setup-security  enable V0.9 local security audit on an existing Agent
  404-probe-install selector-order <absolute-sing-box-config.json>
  404-probe-install enroll <name>   create one Agent enrollment token
  404-probe-install oneclick-token <name> [--output <absolute-path>]
                                    test machines: one-click registration token into a root-only file
  404-probe-install database verify
  404-probe-install ha init         turn this Server into the first node of a primary/standby pair
  404-probe-install ha join         join a machine without a Server as the standby
  404-probe-install ha join-code|status|takeover [--force]|auto on|off|leave|forget-standby
  404-probe-install ha r2-key       replace this machine's R2 access key
  404-probe-install ha nearby on|status|off   nearby access to the panel through Cloudflare (off --local without a token)
  404-probe-install ha leave --r2-lost   leave the pair when R2 is gone for good
  404-probe-install backup-now
  404-probe-install database restore-backup --key PATH (--file PATH | --from-r2 NAME [--r2-config PATH]) [--extract-to NEW_DIRECTORY]
    --r2-config PATH reads R2 connection settings from a private JSON file for --from-r2 only.
    If omitted, restore reads the saved R2 settings from /var/lib/404-probe/404-probe.db.
  404-probe-install uninstall <server|agent|local-agent> [--confirm-delete-data]

Uninstall permanently removes the selected role's services, binaries,
configuration, credentials, database/state, updater, and managed backups.
Systemd journal history and unrecognized files are preserved.
EOF
}

# OpenRC template structure: Komari Agent (MIT), fixed commit
# 828afafe7fb5b1b58c1232094e1e46320719016e. Standard supervision:
# OpenRC aec5dedb1ce30f8188b8ef1042e518651cc0fe33 (BSD-2-Clause).
# Full notices: docs/os1b-openrc-third-party-notices-20261004.md.
detect_install_platform() {
  [[ "${EUID}" -eq 0 && "$(uname -s)" == Linux ]] || die "root on Linux is required"
  local id version runlevel pid1
  [[ -f /etc/os-release && "$(stat -Lc '%U' /etc/os-release)" == root ]] || die "a root-managed OS identity file is required"
  case "$(readlink -f /etc/os-release)" in /etc/os-release|/usr/lib/os-release) ;; *) die "unexpected OS identity link target" ;; esac
  id="$(awk -F= '$1 == "ID" { gsub(/["\047]/,"",$2); print $2 }' /etc/os-release)"
  case "${id}" in
    alpine)
      [[ -f /etc/alpine-release && ! -L /etc/alpine-release ]] || die "Alpine identity is unavailable"
      version="$(</etc/alpine-release)"
      [[ "${version}" =~ ^3\.24\.[0-9]+$ ]] || die "Alpine v1.0 requires stable 3.24.x"
      for command_name in rc-service rc-update rc-status openrc-run supervise-daemon; do
        command -v "${command_name}" >/dev/null || die "OpenRC runtime is required: ${command_name}"
      done
      [[ -d /run/openrc && ! -L /run/openrc && -r /run/openrc/softlevel ]] || die "OpenRC has not booted"
      runlevel="$(rc-status --runlevel)" || die "cannot query the running OpenRC runlevel"
      [[ "${runlevel}" =~ ^[a-zA-Z0-9_-]+$ && "$(</run/openrc/softlevel)" == "${runlevel}" ]] || die "OpenRC runlevel is inconsistent"
      pid1="$(</proc/1/comm)"
      [[ "${pid1}" == init || "${pid1}" == openrc-init ]] || die "a complete OpenRC boot environment is required, not a process-only container"
      rc-status sysinit >/dev/null || die "OpenRC sysinit state is unavailable"
      INSTALL_INIT=openrc
      ;;
    debian)
      version="$(awk -F= '$1 == "VERSION_ID" { gsub(/["\047]/,"",$2); print $2 }' /etc/os-release)"
      [[ "${version}" == 12 || "${version}" == 13 ]] || die "supported Debian versions are 12 and 13"
      [[ ! -e /etc/alpine-release ]] || die "contradictory platform identity"
      INSTALL_INIT=systemd
      ;;
    *) die "supported platforms are Debian 12/13 and Alpine 3.24.x" ;;
  esac
}

require_openrc_tools() {
  local command_name
  (( BASH_VERSINFO[0] >= 4 )) || die "Bash 4 or newer is required"
  for command_name in bash awk base64 basename cmp cp curl df dirname find flock getent grep head id install mktemp mountpoint readlink rm rmdir runuser sed sha256sum sort stat sync tar tee tr useradd userdel groupdel; do
    command -v "${command_name}" >/dev/null || die "missing ${command_name}; install bash, coreutils, util-linux, shadow, curl, ca-certificates and GNU tar in the isolated Alpine guest first"
  done
  for command_name in cp stat sync sha256sum install readlink; do
    "${command_name}" --version 2>/dev/null | grep 'GNU coreutils' >/dev/null || die "GNU coreutils ${command_name} is required; BusyBox aliases are not sufficient"
  done
  sha256sum --help | grep -- '--strict' >/dev/null || die "strict checksum verification is required"
  cp --help | grep -- '--preserve' >/dev/null || die "metadata-preserving copy is required"
  sync --help | grep -- '--file-system' >/dev/null || die "filesystem sync support is required"
  tar --version | grep 'GNU tar' >/dev/null || die "GNU tar is required"
  runuser --version | grep 'util-linux' >/dev/null || die "util-linux runuser is required"
  flock --version | grep 'util-linux' >/dev/null || die "util-linux flock is required"
  [[ -r /etc/ssl/certs/ca-certificates.crt ]] || die "CA certificates are required"
}

reject_openrc_deferred() {
  [[ "${INSTALL_INIT:-systemd}" != openrc ]] || die "$1 is unsupported on Alpine v1.0 (not supported yet; 暂不支持); no managed files were changed"
}
reject_deferred_command_on_host() {
  case "$1" in setup-security|finalize-agent-removal-account|recover-agent-removal)
    local id
    id="$(awk -F= '$1 == "ID" { gsub(/["\047]/,"",$2); print $2 }' /etc/os-release 2>/dev/null || true)"
    [[ "${id}" != alpine ]] || die "$1 is unsupported on Alpine v1.0 (not supported yet; 暂不支持); no managed files were changed"
    ;;
  esac
}

openrc_unit() { printf '/etc/init.d/404-probe-%s\n' "$1"; }
business_unit() {
  if [[ "${INSTALL_INIT:-systemd}" == openrc ]]; then openrc_unit "$1"
  elif [[ "$1" == server ]]; then printf '%s\n' "${SERVER_UNIT}"
  else printf '%s\n' "${AGENT_UNIT}"; fi
}
openrc_wrapper() { printf '/usr/local/sbin/404-probe-%s-openrc\n' "$1"; }
openrc_role_residue() {
  local path
  for path in "$(openrc_unit "$1")" "$(openrc_wrapper "$1")" "/run/404-probe-$1-openrc" "/var/log/404-probe/$1.log" "/var/log/404-probe/$1.log.1" "/var/log/404-probe/$1.log.lock"; do
    [[ ! -e "${path}" && ! -L "${path}" ]] || return 0
  done
  return 1
}
openrc_regular_or_absent() {
  local path="$1" owner="${2:-root}" permissions="${3:-755}"
  [[ -e "${path}" || -L "${path}" ]] || return 0
  [[ -f "${path}" && ! -L "${path}" && "$(stat -c '%U:%a' -- "${path}")" == "${owner}:${permissions}" ]] || die "unsafe managed regular file; no deletion was performed"
}
openrc_safe_parents() {
  local path="${1%/*}" permissions
  while [[ "${path}" != / ]]; do
    [[ -d "${path}" && ! -L "${path}" && "$(stat -c '%U' -- "${path}")" == root ]] || die "unsafe managed path parent"
    permissions="$(stat -c '%a' -- "${path}")"
    [[ "${permissions}" =~ ^[0-7]{3,4}$ ]] && (( (8#${permissions} & 022) == 0 )) || die "writable managed path parent"
    path="${path%/*}"; [[ -n "${path}" ]] || path=/
  done
}
openrc_origin_valid() {
  local origin="$1" port
  [[ "${origin}" =~ ^https?://([A-Za-z0-9.-]+|\[[0-9A-Fa-f:]+\])(:[0-9]{1,5})?$ ]] || return 1
  port="${BASH_REMATCH[2]#:}"
  if [[ -n "${port}" ]]; then (( 10#${port} > 0 && 10#${port} <= 65535 )) || return 1; fi
  [[ "${origin}" != http://* || "${origin}" =~ ^http://(127\.0\.0\.1|localhost|\[::1\])(:[0-9]{1,5})?$ ]]
}
load_openrc_env() {
  local role="$1" file="${CONFIG_DIRECTORY}/$1.env" line key value count=0 name carriage_return
  printf -v carriage_return '\r'
  local -A seen=()
  [[ "${role}" == server || "${role}" == agent ]] || die "invalid wrapper role"
  [[ -f "${file}" && ! -L "${file}" && "$(stat -c '%U:%G:%a' -- "${file}")" == "root:${SERVICE_USER}:640" ]] || die "unsafe service environment"
  [[ "$(stat -c '%s' -- "${file}")" -le 16384 ]] || die "service environment is oversized"
  cmp -s "${file}" <(LC_ALL=C tr -d '\000' <"${file}") || die "invalid service environment bytes"
  for name in $(compgen -A variable PROBE_404_); do unset "${name}"; done
  while IFS= read -r line || [[ -n "${line}" ]]; do
    count=$((count+1)); (( count <= 32 && ${#line} <= 1024 )) || die "service environment exceeds limits"
    [[ "${line}" == *=* && "${line}" != *"${carriage_return}"* ]] || die "invalid service environment record"
    key="${line%%=*}"; value="${line#*=}"
    [[ "${key}" =~ ^PROBE_404_[A-Z_]+$ && -z "${seen[${key}]:-}" ]] || die "unknown or duplicate service environment key"
    seen["${key}"]=1
    case "${role}:${key}" in
      server:PROBE_404_WEB_PUBLIC_ORIGIN|agent:PROBE_404_SERVER) openrc_origin_valid "${value}" || die "invalid service origin" ;;
      agent:PROBE_404_AGENT_ID) [[ "${value}" =~ ^[0-9a-f]{32}$ ]] || die "invalid Agent identity" ;;
      agent:PROBE_404_TOKEN) [[ "${value}" =~ ^[A-Za-z0-9_-]{43}$ ]] || die "invalid Agent credential" ;;
      agent:PROBE_404_STATE) [[ "${value}" == "${STATE_DIRECTORY}/agent.epoch" ]] || die "invalid state path" ;;
      agent:PROBE_404_COUNTRY_CODE) [[ -z "${value}" || "${value}" =~ ^[A-Z]{2}$ ]] || die "invalid country code" ;;
      agent:PROBE_404_SELECTOR_ORDER) [[ "${value}" == "${SELECTOR_ORDER_FILE}" ]] || die "invalid selector path" ;;
      agent:PROBE_404_SECURITY_EXPORT) [[ "${value}" == "${SECURITY_EXPORT_DIRECTORY}" ]] || die "invalid legacy export path" ;;
      agent:PROBE_404_SECURITY_ACKS) [[ "${value}" == "${STATE_DIRECTORY}/agent.security-acks.json" ]] || die "invalid legacy ack path" ;;
      agent:PROBE_404_SING_BOX_CLASH_API) [[ "${value}" =~ ^http://(127\.0\.0\.1|localhost|\[::1\])(:[0-9]{1,5})?$ ]] && openrc_origin_valid "${value}" || die "Clash API must be valid loopback HTTP" ;;
      *) die "unrecognized service environment key" ;;
    esac
    printf -v "${key}" '%s' "${value}"
    export "${key}"
  done <"${file}"
  if [[ "${role}" == server ]]; then
    [[ -n "${seen[PROBE_404_WEB_PUBLIC_ORIGIN]:-}" ]] || die "missing Server origin"
  else
    for key in PROBE_404_SERVER PROBE_404_AGENT_ID PROBE_404_TOKEN PROBE_404_STATE PROBE_404_COUNTRY_CODE PROBE_404_SELECTOR_ORDER; do
      [[ -n "${seen[${key}]:-}" ]] || die "missing required Agent environment key"
    done
  fi
}
openrc_business_pids() {
  local role="$1" binary uid process executable owner record start_before start_after readable
  local -a fields=()
  binary="/usr/local/bin/404-probe-${role}"; uid="$(id -u "${SERVICE_USER}" 2>/dev/null || true)"
  for process in /proc/[0-9]*; do
    [[ -d "${process}" ]] || continue
    executable="$(readlink "${process}/exe" 2>/dev/null || true)"
    if [[ "${role}" == agent && -z "${executable}" && -n "${uid}" ]]; then
      owner="$(stat -c '%u' -- "${process}" 2>/dev/null || true)"
      if [[ "${owner}" == "${uid}" ]]; then
        if ! IFS= read -r record <"${process}/stat" 2>/dev/null; then
          [[ ! -d "${process}" ]] && continue
          die "cannot verify Agent process identity"
        fi
        read -r -a fields <<<"${record##*) }"; start_before="${fields[19]:-}"
        [[ "${start_before}" =~ ^[0-9]+$ ]] || die "invalid Agent process identity"
        readable=1
        executable="$(runuser -u "${SERVICE_USER}" -- readlink "${process}/exe" 2>/dev/null)" || readable=0
        owner="$(stat -c '%u' -- "${process}" 2>/dev/null || true)"
        if ! IFS= read -r record <"${process}/stat" 2>/dev/null; then
          [[ ! -d "${process}" ]] && continue
          die "cannot recheck Agent process identity"
        fi
        read -r -a fields <<<"${record##*) }"; start_after="${fields[19]:-}"
        [[ "${owner}" == "${uid}" && "${start_after}" == "${start_before}" ]] || die "Agent process identity changed during executable verification"
        (( readable != 0 )) && [[ -n "${executable}" ]] || die "cannot verify live Agent executable"
      fi
    fi
    if [[ "${executable}" == "${binary}" || "${executable}" == "${binary} (deleted)" ]]; then
      [[ -n "${uid}" && "$(stat -c '%u' -- "${process}")" == "${uid}" ]] || die "business binary has an unexpected process owner"
      printf '%s\n' "${process##*/}"
    fi
  done
}
openrc_wait() {
  local role="$1" attempts=20 pids
  while (( attempts > 0 )); do
    if rc-service "404-probe-${role}" status >/dev/null 2>&1; then
      pids="$(openrc_business_pids "${role}")" || die "cannot verify business process"
      [[ -z "${pids}" ]] || return 0
    fi
    attempts=$((attempts-1)); (( attempts == 0 )) || sleep 0.5
  done
  die "OpenRC service did not establish a verified business process"
}
openrc_stop() {
  local role="$1" service="404-probe-$1" pids attempts=20
  if [[ -e "$(openrc_unit "${role}")" ]]; then
    openrc_regular_or_absent "$(openrc_unit "${role}")"
    rc-service "${service}" stop || die "could not stop OpenRC service; nothing was removed"
    rc-service "${service}" status >/dev/null 2>&1 && die "service remains active; nothing was removed"
  fi
  if [[ -r "/run/404-probe-${role}-openrc/supervisor.pid" ]]; then
    local supervisor_pid
    [[ "$(stat -c '%s' "/run/404-probe-${role}-openrc/supervisor.pid")" -le 16 ]] || die "supervisor PID file exceeds limits"
    IFS= read -r supervisor_pid <"/run/404-probe-${role}-openrc/supervisor.pid"
    [[ "${supervisor_pid}" =~ ^[1-9][0-9]{0,9}$ ]] || die "invalid supervisor PID"
    kill -0 "${supervisor_pid}" 2>/dev/null && die "supervisor remains; nothing was removed"
  fi
  while (( attempts > 0 )); do
      pids="$(openrc_business_pids "${role}")" || die "cannot verify process exit"
      [[ -n "${pids}" ]] || break
      attempts=$((attempts-1)); (( attempts == 0 )) || sleep 0.5
  done
  [[ -z "${pids}" ]] || die "business process remains; nothing was removed"
  if [[ -e "/etc/runlevels/default/${service}" || -L "/etc/runlevels/default/${service}" ]]; then
    [[ -L "/etc/runlevels/default/${service}" && "$(readlink -f "/etc/runlevels/default/${service}")" == "$(openrc_unit "${role}")" ]] || die "unrecognized runlevel entry"
    rc-update del "${service}" default || die "could not disable OpenRC service"
  fi
}
openrc_append_log() {
  local file="$1" line="$2" newline="$3"
  flock -x 9 || die "log lock failed"
  if (( $(stat -c '%s' -- "${file}") + ${#line} + newline > 1048576 )); then
    cp -- "${file}" "${file}.1" || die "log rotation failed"
    : >"${file}"
  fi
  printf '%s' "${line}" >>"${file}"
  (( newline == 0 )) || printf '\n' >>"${file}"
  flock -u 9
}
openrc_log() {
  export LC_ALL=C
  local role="$1" file="/var/log/404-probe/$1.log" line pending="" secret="${PROBE_404_TOKEN:-}" control="" cut eof
  [[ "${EUID}" -eq "$(id -u "${SERVICE_USER}")" ]] || die "logger must use the service account"
  if [[ "${role}" == server ]]; then
    openrc_regular_or_absent "${CONFIG_DIRECTORY}/control.token" "${SERVICE_USER}" 400
    [[ -f "${CONFIG_DIRECTORY}/control.token" && "$(stat -c '%s' "${CONFIG_DIRECTORY}/control.token")" -le 44 ]] || die "invalid control credential file"
    IFS= read -r control <"${CONFIG_DIRECTORY}/control.token"
    [[ "${control}" =~ ^[A-Za-z0-9_-]{43}$ ]] || die "invalid control credential"
  fi
  local path
  for path in "${file}" "${file}.1" "${file}.lock"; do openrc_regular_or_absent "${path}" "${SERVICE_USER}" 600; [[ -f "${path}" ]] || die "log file missing"; done
  exec 9>>"${file}.lock"
  # Retain 42 bytes so a 43-byte credential spanning read boundaries cannot leak.
  # -n returns promptly on newline. A newline is a safe credential boundary;
  # only full chunks need a carried tail. Preserve newlines and final EOF bytes.
  while true; do
    line=""; eof=0
    IFS= read -r -n 4096 line || eof=1
    pending+="${line}"
    [[ -z "${secret}" ]] || pending="${pending//"${secret}"/[REDACTED]}"
    [[ -z "${control}" ]] || pending="${pending//"${control}"/[REDACTED]}"
    if (( ${#line} < 4096 || eof != 0 )); then
      if [[ -n "${pending}" ]] || (( eof == 0 )); then openrc_append_log "${file}" "${pending}" "$((1-eof))"; fi
      pending=""
    else
      cut=$(( ${#pending} - 42 ))
      if (( cut > 0 )); then
        openrc_append_log "${file}" "${pending:0:cut}" 0
        pending="${pending:cut}"
      fi
    fi
    (( eof == 0 )) || break
  done
}
render_openrc_wrapper() {
  local role="$1" insecure="$2"
  [[ "${role}" == server || "${role}" == agent ]] || die "invalid role"
  [[ "${insecure}" == 0 || "${insecure}" == 1 ]] || die "invalid wrapper mode"
  printf '#!/usr/bin/env bash\nset -Eeuo pipefail\n'
  printf 'readonly ROLE=%q INSECURE=%q\n' "${role}" "${insecure}"
  printf 'readonly CONFIG_DIRECTORY=%q STATE_DIRECTORY=%q SELECTOR_ORDER_FILE=%q SECURITY_EXPORT_DIRECTORY=%q SERVICE_USER=%q\n' "${CONFIG_DIRECTORY}" "${STATE_DIRECTORY}" "${SELECTOR_ORDER_FILE}" "${SECURITY_EXPORT_DIRECTORY}" "${SERVICE_USER}"
  printf 'die() { printf "404-probe service: %%s\\n" "$*" >&2; exit 1; }\n'
  declare -f load_openrc_env openrc_origin_valid openrc_regular_or_absent openrc_append_log openrc_log
  cat <<'WRAPPER'
[[ $# -le 1 && ( "${1:-run}" == run || "${1:-run}" == log || "${1:-run}" == log-user ) ]] || die "unsupported wrapper mode"
if [[ "${1:-run}" == log && "${EUID}" == 0 ]]; then
  exec runuser -u "${SERVICE_USER}" -- "/usr/local/sbin/404-probe-${ROLE}-openrc" log-user
fi
[[ "${EUID}" -eq "$(id -u "${SERVICE_USER}")" && "${EUID}" -ne 0 ]] || die "ordinary service must not run as root"
load_openrc_env "${ROLE}"
if [[ "${1:-run}" == log || "${1:-run}" == log-user ]]; then openrc_log "${ROLE}"; exit; fi
umask 0077
if [[ "${ROLE}" == agent ]]; then
  args=(--interval 10s --job-interval 10s --timeout 8s)
  (( INSECURE == 0 )) || args+=(--allow-insecure-http)
  exec /usr/local/bin/404-probe-agent "${args[@]}"
else
  args=(serve --listen 127.0.0.1:8080 --db "${STATE_DIRECTORY}/404-probe.db" --offline-timeout 30s --control-token-file "${CONFIG_DIRECTORY}/control.token" --web-password-hash-file "${CONFIG_DIRECTORY}/web-password.hash" --web-public-origin "${PROBE_404_WEB_PUBLIC_ORIGIN}")
  (( INSECURE == 0 )) || args+=(--web-allow-insecure-http)
  exec /usr/local/bin/404-probe-server "${args[@]}"
fi
WRAPPER
}
render_openrc_service() {
  local role="$1"
  [[ "${role}" == server || "${role}" == agent ]] || die "invalid role"
  cat <<EOF
#!/sbin/openrc-run
# Portions copyright (c) 2025 komari-monitor, MIT. See installer notices.
description="404-probe ${role} (Alpine v1.0 basic support)"
command="$(openrc_wrapper "${role}")"
command_user="${SERVICE_USER}:${SERVICE_USER}"
directory="${STATE_DIRECTORY}"
pidfile="/run/404-probe-${role}-openrc/supervisor.pid"
supervisor=supervise-daemon
respawn_delay=5
respawn_max=3
# No resetting window: finite restarts across the supervisor lifetime.
respawn_period=0
retry="SIGTERM/15/SIGKILL/5"
stopgroup=yes
output_logger="$(openrc_wrapper "${role}") log"
error_logger="$(openrc_wrapper "${role}") log"
depend() { need net; after network; }
start_pre() {
  [ ! -L /run/404-probe-${role}-openrc ] || return 1
  if [ -e /run/404-probe-${role}-openrc ]; then
    [ "\$(stat -c '%U:%G:%a' /run/404-probe-${role}-openrc)" = root:root:755 ] || return 1
  fi
  checkpath --directory --mode 0755 --owner root:root /run/404-probe-${role}-openrc || return 1
  [ "\$(stat -c '%U:%G:%a' /run/404-probe-${role}-openrc)" = root:root:755 ] || return 1
  [ ! -L /usr/local/bin/404-probe-${role} ] && [ ! -L $(openrc_wrapper "${role}") ] || return 1
  [ "\$(stat -c '%U:%G:%a' /usr/local/bin/404-probe-${role})" = root:root:755 ] || return 1
  [ "\$(stat -c '%U:%G:%a' $(openrc_wrapper "${role}"))" = root:root:755 ] || return 1
}
EOF
}
install_openrc_business() {
  local role="$1" insecure="$2" path unit wrapper
  unit="$(openrc_unit "${role}")"; wrapper="$(openrc_wrapper "${role}")"
  for path in "${unit}" "${wrapper}"; do
    openrc_safe_parents "${path}"
    [[ ! -e "${path}" && ! -L "${path}" ]] || die "OpenRC managed path already exists"
    track_install_path "${path}"
  done
  [[ ! -e /var/log/404-probe || ( -d /var/log/404-probe && ! -L /var/log/404-probe && "$(stat -c '%U:%G:%a' /var/log/404-probe)" == "root:${SERVICE_USER}:750" ) ]] || die "unsafe log directory"
  openrc_safe_parents /var/log/404-probe
  openrc_safe_parents "/run/404-probe-${role}-openrc"
  [[ ! -e "/run/404-probe-${role}-openrc" && ! -L "/run/404-probe-${role}-openrc" ]] || die "runtime residue already exists"
  install -d -m 0750 -o root -g "${SERVICE_USER}" /var/log/404-probe
  install -d -m 0755 -o root -g root "/run/404-probe-${role}-openrc"
  for path in "/var/log/404-probe/${role}.log" "/var/log/404-probe/${role}.log.1" "/var/log/404-probe/${role}.log.lock"; do
    [[ ! -e "${path}" && ! -L "${path}" ]] || die "log residue already exists"
    track_install_path "${path}"; install -m 0600 -o "${SERVICE_USER}" -g "${SERVICE_USER}" /dev/null "${path}"
  done
  render_openrc_wrapper "${role}" "${insecure}" >"${wrapper}"
  render_openrc_service "${role}" >"${unit}"
  chown root:root "${wrapper}" "${unit}"; chmod 0755 "${wrapper}" "${unit}"
  bash -n "${wrapper}" || die "wrapper syntax failed"
  (load_openrc_env "${role}")
  INSTALL_TRANSACTION_UNIT="404-probe-${role}"
  rc-update add "404-probe-${role}" default || die "could not enable service"
  rc-service "404-probe-${role}" start || die "could not start service"
  openrc_wait "${role}"
}

remove_update_check_cache() {
  local path
  for path in "${STATE_DIRECTORY}/update-check.json" "${STATE_DIRECTORY}"/.update-check-*.tmp; do
    if [[ -L "${path}" || -f "${path}" ]]; then rm -f -- "${path}"; fi
  done
}

remove_disk_probe_file() {
  local path="${STATE_DIRECTORY}/.disk-probe"
  if [[ -L "${path}" || -f "${path}" ]]; then rm -f -- "${path}"; fi
}

openrc_uninstall() {
  local role="$1" binary="/usr/local/bin/404-probe-$1" path owner permissions
  confirm_uninstall "${role}" "${2:-}"
  path="${AGENT_UNIT}"; [[ "${role}" != server ]] || path="${SERVER_UNIT}"
  [[ ! -e "${path}" && ! -L "${path}" ]] || die "mixed systemd/OpenRC role residue; nothing was removed"
  if id "${SERVICE_USER}" >/dev/null 2>&1; then
    if declare -F validate_service_user >/dev/null; then validate_service_user; else validate_removable_service_user; fi
  fi
  preflight_uninstall_trees "${role}" "${2:-}"
  validate_owned_tree "/run/404-probe-${role}-openrc"
  validate_owned_tree /var/log/404-probe
  [[ ! -d "/run/404-probe-${role}-openrc" || "$(stat -c '%U:%G:%a' "/run/404-probe-${role}-openrc")" == root:root:755 ]] || die "unsafe runtime directory"
  [[ ! -d /var/log/404-probe || "$(stat -c '%U:%G:%a' /var/log/404-probe)" == "root:${SERVICE_USER}:750" ]] || die "unsafe log directory"
  # Delayed v1.1 resources are never adopted or silently wiped by basic support.
  if [[ "${role}" == agent ]]; then
    for path in "${AGENT_UPDATER_UNIT}" "${AGENT_UPDATER_STATE}" "${AGENT_REMOVAL_WORKER_UNIT}" "${AGENT_REMOVAL_FINALIZER_UNIT}" "${SECURITY_SERVICE_UNIT}" "${SECURITY_TIMER_UNIT}" "${SECURITY_STATE_DIRECTORY}"; do
      [[ ! -e "${path}" && ! -L "${path}" ]] || die "deferred resource residue requires manual review; nothing was removed"
    done
  else
    [[ ! -e "${SERVER_UPGRADE_DIRECTORY}" && ! -L "${SERVER_UPGRADE_DIRECTORY}" ]] || die "deferred upgrade residue requires manual review"
  fi
  for path in "$(openrc_unit "${role}")" "$(openrc_wrapper "${role}")" "${binary}"; do
    if [[ "${role}" == agent && "${path}" == "$(openrc_wrapper agent)" && ! -e /usr/local/sbin && ! -L /usr/local/sbin && ! -e "${INSTALL_HELPER:-/usr/local/sbin/404-probe-install}" && ! -L "${INSTALL_HELPER:-/usr/local/sbin/404-probe-install}" ]] \
      && ! agent_residue_exists && ! server_residue_exists; then
      openrc_safe_parents /usr/local/sbin
    else
      openrc_safe_parents "${path}"
    fi
    openrc_regular_or_absent "${path}"
  done
  for path in "${CONFIG_DIRECTORY}/${role}.env"; do openrc_regular_or_absent "${path}" root 640; done
  if [[ "${role}" == server ]]; then
    for path in "${CONFIG_DIRECTORY}/control.token" "${CONFIG_DIRECTORY}/web-password.hash"; do openrc_regular_or_absent "${path}" "${SERVICE_USER}" 400; done
    for path in "${SERVER_DATABASE}" "${SERVER_DATABASE}-wal" "${SERVER_DATABASE}-shm"; do
      [[ ! -e "${path}" && ! -L "${path}" ]] || [[ -f "${path}" && ! -L "${path}" && "$(stat -c '%U' -- "${path}")" == "${SERVICE_USER}" ]] || die "unsafe database residue"
    done
  else
    for path in "${STATE_DIRECTORY}/agent.epoch" "${STATE_DIRECTORY}/agent.epoch.lock"; do
      [[ ! -e "${path}" && ! -L "${path}" ]] || [[ -f "${path}" && ! -L "${path}" && "$(stat -c '%U' -- "${path}")" == "${SERVICE_USER}" ]] || die "unsafe epoch residue"
    done
    openrc_regular_or_absent "${SELECTOR_ORDER_FILE}" root 640
  fi
  for path in "/var/log/404-probe/${role}.log" "/var/log/404-probe/${role}.log.1" "/var/log/404-probe/${role}.log.lock"; do openrc_regular_or_absent "${path}" "${SERVICE_USER}" 600; done
  path="/run/404-probe-${role}-openrc/supervisor.pid"
  if [[ -e "${path}" || -L "${path}" ]]; then
    [[ -f "${path}" && ! -L "${path}" && "$(stat -c '%U' "${path}")" == root ]] || die "unsafe supervisor PID file"
    permissions="$(stat -c '%a' "${path}")"; (( (8#${permissions} & 022) == 0 )) || die "writable supervisor PID file"
  fi
  openrc_stop "${role}"
  rm -f -- "$(openrc_unit "${role}")" "$(openrc_wrapper "${role}")" "${binary}" "${CONFIG_DIRECTORY}/${role}.env" "/run/404-probe-${role}-openrc/supervisor.pid" "/var/log/404-probe/${role}.log" "/var/log/404-probe/${role}.log.1" "/var/log/404-probe/${role}.log.lock"
  if [[ "${role}" == server ]]; then
    rm -f -- "${SERVER_DATABASE}" "${SERVER_DATABASE}-wal" "${SERVER_DATABASE}-shm" "${CONFIG_DIRECTORY}/control.token" "${CONFIG_DIRECTORY}/web-password.hash"
    rm -f -- "${STATE_DIRECTORY}/restore-result.json" "${STATE_DIRECTORY}/restore-outcome.json"
    remove_update_check_cache
    if [[ "${2:-}" == "--confirm-delete-data" ]]; then remove_owned_tree "${SERVER_BACKUP_RECOVERY_DIRECTORY}"; fi
  else
    rm -f -- "${STATE_DIRECTORY}/agent.epoch" "${STATE_DIRECTORY}/agent.epoch.lock" "${STATE_DIRECTORY}/benchmark.json" "${SELECTOR_ORDER_FILE}"
    remove_benchmark_temporary_files "${STATE_DIRECTORY}"
    remove_disk_probe_file
  fi
  rmdir --ignore-fail-on-non-empty "${CONFIG_DIRECTORY}" "${STATE_DIRECTORY}" "/run/404-probe-${role}-openrc" /var/log/404-probe 2>/dev/null || true
  if ! server_residue_exists && ! agent_residue_exists && [[ ! -d "${CONFIG_DIRECTORY}" && ! -d "${STATE_DIRECTORY}" && ! -d /var/log/404-probe ]]; then
    remove_service_account_for_uninstall
    if [[ -e "${INSTALL_HELPER:-/usr/local/sbin/404-probe-install}" ]]; then
      openrc_regular_or_absent "${INSTALL_HELPER:-/usr/local/sbin/404-probe-install}"
      rm -f -- "${INSTALL_HELPER:-/usr/local/sbin/404-probe-install}"
    fi
  fi
  printf 'Uninstalled %s basic OpenRC resources; unknown files and other-role residue were preserved.\n' "${role}"
}

openrc_validate_agent_install() {
  openrc_regular_or_absent "${AGENT_BINARY}"; [[ -f "${AGENT_BINARY}" ]] || die "Agent binary missing"
  openrc_regular_or_absent "$(openrc_unit agent)"; [[ -f "$(openrc_unit agent)" ]] || die "Agent service missing"
  openrc_regular_or_absent "$(openrc_wrapper agent)"; [[ -f "$(openrc_wrapper agent)" ]] || die "Agent wrapper missing"
  cmp -s "$(openrc_unit agent)" <(render_openrc_service agent) || die "unrecognized OpenRC Agent service"
  (load_openrc_env agent)
}

render_platform_functions() {
  declare -f detect_install_platform require_openrc_tools reject_openrc_deferred reject_deferred_command_on_host openrc_unit business_unit openrc_wrapper openrc_role_residue openrc_regular_or_absent openrc_safe_parents openrc_origin_valid load_openrc_env openrc_business_pids openrc_wait openrc_stop openrc_uninstall openrc_validate_agent_install render_openrc_service agent_residue_exists remove_benchmark_temporary_files
}

require_root_linux_systemd() {
  [[ "${EUID}" -eq 0 ]] || die "run this installer as root (for example, with sudo)"
  [[ "$(uname -s)" == "Linux" ]] || die "only Linux is supported"
  detect_install_platform
  if [[ "${INSTALL_INIT}" == openrc ]]; then require_openrc_tools; return; fi
  command -v systemctl >/dev/null 2>&1 || die "systemd is required"
  [[ -d /run/systemd/system ]] || die "systemd is not running"
  for command_name in awk base64 basename cmp curl df dirname flock getent install mktemp readlink runuser sha256sum sort stat sync tar tee; do
    command -v "${command_name}" >/dev/null 2>&1 || die "required command not found: ${command_name}"
  done
}

detect_architecture() {
  case "$(uname -m)" in
    x86_64|amd64) printf 'amd64\n' ;;
    aarch64|arm64) printf 'arm64\n' ;;
    *) die "unsupported architecture: $(uname -m) (supported: amd64, arm64)" ;;
  esac
}

validate_service_user() {
  local passwd_entry shadow_entry group_entry uid_min
  local name _ uid gid home shell password group_name members other_primary_users
  passwd_entry="$(getent passwd "${SERVICE_USER}" || true)"
  [[ -n "${passwd_entry}" ]] || die "existing ${SERVICE_USER} account has no passwd entry"
  IFS=: read -r name _ uid gid _ home shell <<<"${passwd_entry}"
  [[ "${name}" == "${SERVICE_USER}" && "${uid}" =~ ^[0-9]+$ && "${gid}" =~ ^[0-9]+$ ]] \
    || die "existing ${SERVICE_USER} account has an invalid passwd entry"
  uid_min="$(awk '$1 == "UID_MIN" { print $2; exit }' /etc/login.defs 2>/dev/null || true)"
  [[ "${uid_min}" =~ ^[0-9]+$ ]] || uid_min=1000
  (( uid > 0 && uid < uid_min )) \
    || die "existing ${SERVICE_USER} account UID ${uid} is not a system UID below ${uid_min}"
  case "${shell##*/}" in
    nologin|false) ;;
    *) die "existing ${SERVICE_USER} account shell ${shell} is interactive" ;;
  esac
  [[ "${home}" == "${STATE_DIRECTORY}" ]] \
    || die "existing ${SERVICE_USER} account home must be ${STATE_DIRECTORY}, not ${home}"

  shadow_entry="$(getent shadow "${SERVICE_USER}" || true)"
  [[ -n "${shadow_entry}" ]] || die "cannot verify that the existing ${SERVICE_USER} password is locked"
  IFS=: read -r _ password _ <<<"${shadow_entry}"
  [[ "${password}" == '!'* || "${password}" == '*'* ]] \
    || die "existing ${SERVICE_USER} account password is not locked"

  group_entry="$(getent group "${gid}" || true)"
  [[ -n "${group_entry}" ]] || die "existing ${SERVICE_USER} primary group was not found"
  IFS=: read -r group_name _ _ members <<<"${group_entry}"
  [[ "${group_name}" == "${SERVICE_USER}" ]] \
    || die "existing ${SERVICE_USER} primary group must be named ${SERVICE_USER}"
  [[ -z "${members}" ]] || die "existing ${SERVICE_USER} primary group has supplementary members"
  other_primary_users="$(getent passwd | awk -F: -v gid="${gid}" -v user="${SERVICE_USER}" '$4 == gid && $1 != user { print $1 }')"
  [[ -z "${other_primary_users}" ]] \
    || die "existing ${SERVICE_USER} primary group is also used by: ${other_primary_users//$'\n'/, }"
}

remove_service_account_for_uninstall() {
  local passwd_entry group_entry name _ uid gid group_name group_gid members other_primary_users
  passwd_entry="$(getent passwd "${SERVICE_USER}" || true)"
  if [[ -n "${passwd_entry}" ]]; then
    validate_service_user
    IFS=: read -r name _ uid gid _ _ _ <<<"${passwd_entry}"
    userdel "${SERVICE_USER}" || die "managed files were removed but the service account could not be removed"
    id "${SERVICE_USER}" >/dev/null 2>&1 && die "service account remains after userdel"
  else
    group_entry="$(getent group "${SERVICE_USER}" || true)"
    [[ -z "${group_entry}" ]] || die "orphan or unrecognized service group remains; refusing to remove it"
    return 0
  fi
  group_entry="$(getent group "${SERVICE_USER}" || true)"
  if [[ -n "${group_entry}" ]]; then
    IFS=: read -r group_name _ group_gid members <<<"${group_entry}"
    [[ "${group_name}" == "${SERVICE_USER}" && "${group_gid}" == "${gid}" && -z "${members}" ]] \
      || die "service group changed or is shared during account cleanup"
    other_primary_users="$(getent passwd | awk -F: -v gid="${gid}" '$4 == gid { print $1 }')"
    [[ -z "${other_primary_users}" ]] || die "service group remains in use by another account"
    groupdel "${SERVICE_USER}" || die "service group could not be removed"
  fi
  ! id "${SERVICE_USER}" >/dev/null 2>&1 || die "service account remains after removal"
  ! getent group "${SERVICE_USER}" >/dev/null 2>&1 || die "service group remains after removal"
}

create_service_user() {
  if id "${SERVICE_USER}" >/dev/null 2>&1; then
    validate_service_user
    return
  fi
  command -v useradd >/dev/null 2>&1 || die "useradd is required"
  command -v userdel >/dev/null 2>&1 || die "userdel is required"
  command -v groupdel >/dev/null 2>&1 || die "groupdel is required"
  if getent group "${SERVICE_USER}" >/dev/null 2>&1; then
    die "group ${SERVICE_USER} already exists without a compatible ${SERVICE_USER} account"
  fi
  local nologin_shell
  nologin_shell="$(command -v nologin || true)"
  [[ -n "${nologin_shell}" ]] || nologin_shell="/usr/sbin/nologin"
  useradd --system --user-group --home-dir "${STATE_DIRECTORY}" --shell "${nologin_shell}" --password '!' "${SERVICE_USER}"
  INSTALL_TRANSACTION_USER_CREATED=1
  if ! (validate_service_user); then
    userdel "${SERVICE_USER}" >/dev/null 2>&1 || true
    groupdel "${SERVICE_USER}" >/dev/null 2>&1 || true
    INSTALL_TRANSACTION_USER_CREATED=0
    die "new ${SERVICE_USER} account failed service-account validation and was removed"
  fi
}

begin_install_transaction() {
  INSTALL_TRANSACTION_ACTIVE=1
  INSTALL_TRANSACTION_AGENT_SBIN_CREATED=0
  INSTALL_TRANSACTION_ROLE="$1"
  [[ -d "${CONFIG_DIRECTORY}" ]] || INSTALL_TRANSACTION_CONFIG_DIRECTORY_CREATED=1
  [[ -d "${STATE_DIRECTORY}" ]] || INSTALL_TRANSACTION_STATE_DIRECTORY_CREATED=1
  trap 'rollback_install_transaction $?' EXIT
  trap 'exit 130' HUP INT TERM
}

track_install_path() {
  INSTALL_TRANSACTION_PATHS+=("$1")
}

openrc_agent_sbin_unmounted() {
  if awk -v directory=/usr/local/sbin '
    NF < 10 || $1 !~ /^[0-9]+$/ || $2 !~ /^[0-9]+$/ || $3 !~ /^[0-9]+:[0-9]+$/ || $4 !~ /^\// || $5 !~ /^\// { bad=1 }
    { separator=0; for (i=7; i<=NF; i++) if ($i == "-") { separator=i; break }; if (!separator || separator+3>NF) bad=1 }
    $5 == directory { mounted=1 }
    END { if (NR == 0 || bad) exit 2; if (mounted) exit 10 }
  ' /proc/self/mountinfo; then
    return 0
  else
    local status="$?"
    [[ "${status}" != 10 ]] || die "mounted Agent helper directory"
    die "cannot verify Agent helper directory mounts"
  fi
}

prepare_openrc_agent_sbin() {
  [[ "${INSTALL_INIT:-systemd}" == openrc ]] || return 0
  openrc_safe_parents /usr/local/sbin
  openrc_agent_sbin_unmounted
  if [[ -e /usr/local/sbin || -L /usr/local/sbin ]]; then
    openrc_safe_parents "${INSTALL_HELPER}"
    return 0
  fi
  install -d -m 0755 -o root -g root /usr/local/sbin
  INSTALL_TRANSACTION_AGENT_SBIN_CREATED=1
  [[ ! -L /usr/local/sbin && "$(stat -c '%U:%G:%a' /usr/local/sbin)" == root:root:755 ]] \
    || die "unsafe newly created Agent helper directory"
}

rollback_install_transaction() {
  local status="$1"
  local index
  trap - EXIT HUP INT TERM
  if (( INSTALL_TRANSACTION_ACTIVE == 0 )); then
    exit "${status}"
  fi
  printf '\n404-probe installer: installation failed; rolling back new artifacts...\n' >&2
  if [[ "${ONECLICK_REDEEMED:-0}" == 1 ]]; then
    oneclick_consumed_hint
  fi
  if [[ "${INSTALL_INIT:-systemd}" == openrc ]]; then
    if [[ -n "${INSTALL_TRANSACTION_UNIT}" ]]; then openrc_stop "${INSTALL_TRANSACTION_ROLE}"; fi
    for (( index=${#INSTALL_TRANSACTION_PATHS[@]}-1; index>=0; index-- )); do rm -f -- "${INSTALL_TRANSACTION_PATHS[index]}"; done
    if [[ "${INSTALL_TRANSACTION_ROLE}" == server ]]; then
      rm -f -- "${SERVER_DATABASE}" "${SERVER_DATABASE}-wal" "${SERVER_DATABASE}-shm"
      [[ -z "${INSTALL_TRANSACTION_UNIT}" ]] || remove_update_check_cache
    else
      rm -f -- "${STATE_DIRECTORY}/agent.epoch" "${STATE_DIRECTORY}/agent.epoch.lock"
      [[ -z "${INSTALL_TRANSACTION_UNIT}" ]] || remove_disk_probe_file
    fi
    rm -f -- "/run/404-probe-${INSTALL_TRANSACTION_ROLE}-openrc/supervisor.pid"
    rmdir --ignore-fail-on-non-empty "/run/404-probe-${INSTALL_TRANSACTION_ROLE}-openrc" /var/log/404-probe 2>/dev/null || true
    (( INSTALL_TRANSACTION_CONFIG_DIRECTORY_CREATED == 0 )) || rmdir -- "${CONFIG_DIRECTORY}" 2>/dev/null || true
    (( INSTALL_TRANSACTION_STATE_DIRECTORY_CREATED == 0 )) || rmdir -- "${STATE_DIRECTORY}" 2>/dev/null || true
    if (( INSTALL_TRANSACTION_AGENT_SBIN_CREATED != 0 )) && [[ -d /usr/local/sbin && ! -L /usr/local/sbin && "$(stat -c '%U:%G:%a' /usr/local/sbin)" == root:root:755 ]] \
      && (openrc_agent_sbin_unmounted) && (openrc_safe_parents /usr/local/sbin); then
      rmdir -- /usr/local/sbin 2>/dev/null || true
    fi
    (( INSTALL_TRANSACTION_USER_CREATED == 0 )) || printf 'Preserved locked service account for a safe retry.\n' >&2
    exit "${status}"
  fi
  if [[ -n "${INSTALL_TRANSACTION_UNIT}" ]]; then
    systemctl stop "${INSTALL_TRANSACTION_UNIT}" >/dev/null 2>&1 || true
    if systemctl is-active --quiet "${INSTALL_TRANSACTION_UNIT}"; then
      printf '404-probe installer: service is still active; unit and binary were preserved for recovery\n' >&2
      exit "${status}"
    fi
    systemctl disable "${INSTALL_TRANSACTION_UNIT}" >/dev/null 2>&1 || true
  fi
  if [[ "${INSTALL_TRANSACTION_ROLE}" == "server" ]]; then
    if [[ -n "${INSTALL_TRANSACTION_UNIT}" ]]; then
      systemctl disable --now 404-probe-server-restore.path >/dev/null 2>&1 || true
    fi
    rm -f -- "${SERVER_DATABASE}" "${SERVER_DATABASE}-wal" "${SERVER_DATABASE}-shm"
    [[ -z "${INSTALL_TRANSACTION_UNIT}" ]] || remove_update_check_cache
  elif [[ "${INSTALL_TRANSACTION_ROLE}" == "agent" ]]; then
	 systemctl stop 404-probe-agent-updater.service >/dev/null 2>&1 || true
	 systemctl disable 404-probe-agent-updater.service >/dev/null 2>&1 || true
    rm -f -- "${STATE_DIRECTORY}/agent.epoch" "${STATE_DIRECTORY}/agent.epoch.lock" "${STATE_DIRECTORY}/agent.security-acks.json" "${AGENT_REMOVAL_WORKER_BINARY}"
    [[ -z "${INSTALL_TRANSACTION_UNIT}" ]] || remove_disk_probe_file
	 systemctl stop 404-probe-security-collect.timer 404-probe-security-collect.service >/dev/null 2>&1 || true
	 systemctl disable 404-probe-security-collect.timer >/dev/null 2>&1 || true
  fi
  for (( index=${#INSTALL_TRANSACTION_PATHS[@]}-1; index>=0; index-- )); do
    rm -f -- "${INSTALL_TRANSACTION_PATHS[index]}"
  done
  systemctl daemon-reload >/dev/null 2>&1 || true
  (( INSTALL_TRANSACTION_CONFIG_DIRECTORY_CREATED == 0 )) || rmdir -- "${CONFIG_DIRECTORY}" 2>/dev/null || true
  (( INSTALL_TRANSACTION_STATE_DIRECTORY_CREATED == 0 )) || rmdir -- "${STATE_DIRECTORY}" 2>/dev/null || true
  (( INSTALL_TRANSACTION_UPDATER_STATE_CREATED == 0 )) || rmdir -- "${AGENT_UPDATER_STATE}" 2>/dev/null || true
  (( INSTALL_TRANSACTION_SECURITY_STATE_CREATED == 0 )) || rm -rf -- "${SECURITY_STATE_DIRECTORY}"
  if (( INSTALL_TRANSACTION_USER_CREATED != 0 )); then
    printf '404-probe installer: preserved the new locked service account for a safe retry\n' >&2
  fi
  exit "${status}"
}

commit_install_transaction() {
  INSTALL_TRANSACTION_ACTIVE=0
  INSTALL_TRANSACTION_AGENT_SBIN_CREATED=0
  INSTALL_TRANSACTION_PATHS=()
  trap - EXIT HUP INT TERM
}

prepare_directories() {
  local actual
  if [[ -e "${CONFIG_DIRECTORY}" ]]; then
    [[ -d "${CONFIG_DIRECTORY}" ]] || die "${CONFIG_DIRECTORY} exists and is not a directory"
    actual="$(stat -c '%U:%G:%a' "${CONFIG_DIRECTORY}")"
    [[ "${actual}" == "root:${SERVICE_USER}:750" ]] \
      || die "existing ${CONFIG_DIRECTORY} must be root:${SERVICE_USER} mode 0750, found ${actual}"
  else
    install -d -m 0750 -o root -g "${SERVICE_USER}" "${CONFIG_DIRECTORY}"
  fi
  if [[ -e "${STATE_DIRECTORY}" ]]; then
    [[ -d "${STATE_DIRECTORY}" ]] || die "${STATE_DIRECTORY} exists and is not a directory"
    actual="$(stat -c '%U:%G:%a' "${STATE_DIRECTORY}")"
    [[ "${actual}" == "${SERVICE_USER}:${SERVICE_USER}:700" ]] \
      || die "existing ${STATE_DIRECTORY} must be ${SERVICE_USER}:${SERVICE_USER} mode 0700, found ${actual}"
  else
    install -d -m 0700 -o "${SERVICE_USER}" -g "${SERVICE_USER}" "${STATE_DIRECTORY}"
  fi
}

download_binary() (
  local role="$1"
  local destination="$2"
  local architecture version asset temporary_directory checksum_line
  architecture="$(detect_architecture)"
  version="$(target_version)"
  asset="404-probe-${role}-linux-${architecture}"
  temporary_directory="$(mktemp -d)"
  trap 'rm -rf -- "${temporary_directory}"' EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM

  note "Downloading ${asset} (${version})..."
  if [[ -n "${PROBE_404_LOCAL_ASSET_DIRECTORY:-}" ]]; then
    [[ -f "${PROBE_404_LOCAL_ASSET_DIRECTORY}/${asset}" ]] || die "local release asset not found: ${asset}"
    [[ -f "${PROBE_404_LOCAL_ASSET_DIRECTORY}/SHA256SUMS" ]] || die "local SHA256SUMS not found"
    cp -- "${PROBE_404_LOCAL_ASSET_DIRECTORY}/${asset}" "${temporary_directory}/${asset}"
    cp -- "${PROBE_404_LOCAL_ASSET_DIRECTORY}/SHA256SUMS" "${temporary_directory}/SHA256SUMS"
  else
    download_release_asset "${version}" "${asset}" "${temporary_directory}/${asset}" \
      || die "could not download ${asset} (${version}) from official entries"
		if [[ "${PROBE_404_INSTALLER_BOOTSTRAPPED:-}" == 1 && -n "${PROBE_404_BOOTSTRAP_SHA256SUMS:-}" ]]; then
		  [[ -f "${PROBE_404_BOOTSTRAP_SHA256SUMS}" && ! -L "${PROBE_404_BOOTSTRAP_SHA256SUMS}" ]] \
		    || die "verified bootstrap checksum manifest is unavailable"
		  cp -- "${PROBE_404_BOOTSTRAP_SHA256SUMS}" "${temporary_directory}/SHA256SUMS"
		else
		  download_release_asset "${version}" SHA256SUMS "${temporary_directory}/SHA256SUMS" \
		    || die "could not download SHA256SUMS (${version}) from official entries"
		fi
  fi

  checksum_line="$(grep -E "^[[:xdigit:]]{64}  ${asset}$" "${temporary_directory}/SHA256SUMS" || true)"
  [[ "$(printf '%s\n' "${checksum_line}" | grep -c .)" -eq 1 ]] || die "SHA256SUMS does not contain exactly one checksum for ${asset}"
  (cd "${temporary_directory}" && printf '%s\n' "${checksum_line}" | sha256sum --check --strict -) \
    || die "SHA256 verification failed for ${asset}"
  install -m 0755 "${temporary_directory}/${asset}" "${destination}"
)


validate_local_agent_account() {
  local entry group password name uid gid home shell
  entry="$(getent passwd "${LOCAL_AGENT_USER}")" || return 1
  IFS=: read -r name _ uid gid _ home shell <<<"${entry}"
  [[ "${name}" == "${LOCAL_AGENT_USER}" && "${uid}" =~ ^[1-9][0-9]*$ && "${gid}" =~ ^[1-9][0-9]*$ &&
     "${home}" == "${LOCAL_AGENT_STATE}" && "${shell}" == */nologin ]] || return 1
  group="$(getent group "${gid}")" || return 1
  [[ "${group}" == "${LOCAL_AGENT_USER}":*:${gid}: ]] || return 1
  entry="$(getent shadow "${LOCAL_AGENT_USER}")" || return 1
  IFS=: read -r _ password _ <<<"${entry}"
  [[ "${password}" == '!'* || "${password}" == '*'* ]]
}

validate_local_agent_directory() {
  local path="$1" identity="$2"
  [[ ! -L "${path}" ]] || die "unsafe local Agent path: ${path}"
  if [[ -e "${path}" ]]; then
    [[ -d "${path}" && "$(stat -c '%U:%G:%a' -- "${path}")" == "${identity}" ]] || die "unexpected local Agent directory: ${path}"
    if mountpoint -q -- "${path}"; then die "refusing mounted local Agent directory: ${path}"; fi
  fi
}

validate_installed_binary() {
  [[ -f "$1" && ! -L "$1" && "$(stat -c '%U:%G:%a' -- "$1")" == root:root:755 ]]
}

prepare_local_agent_binary() {
  local version="$1" destination="$2"
  PROBE_404_VERSION="${version}" download_binary agent "${destination}" || return 1
  [[ "$("${destination}" version)" == "${version}" ]]
}

render_local_agent_unit() {
  local envfile="${LOCAL_AGENT_CONFIG}/agent.env"
  cat <<EOF
[Unit]
Description=404-probe Server local Agent
After=network-online.target

[Service]
User=${LOCAL_AGENT_USER}
Group=${LOCAL_AGENT_USER}
EnvironmentFile=${envfile}
ExecStart=${LOCAL_AGENT_BINARY} --allow-insecure-http
UMask=0077
Restart=on-failure
RestartSec=5s
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=${LOCAL_AGENT_STATE}
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictSUIDSGID=true
LockPersonality=true
MemoryDenyWriteExecute=true
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK

[Install]
WantedBy=multi-user.target
EOF
}

# What the other commands may do on a machine of a HA pair. Only the machine
# that is serving has the database.
ha_mode() { [[ -e "${HA_CONFIG_FILE}" ]]; }
# The account of the nearby panel program. "ha nearby" asks for it and gives it back.
nearby_account() {
  [[ $# -eq 1 && ( "$1" == add || "$1" == remove ) ]] || die "usage: 404-probe-install internal-nearby-account add|remove"
  local entry home shell
  entry="$(getent passwd "${PANEL_USER}" || true)"
  if [[ -n "${entry}" ]]; then
    IFS=: read -r _ _ _ _ _ home shell <<<"${entry}"
    [[ "${home}" == "${PANEL_STATE_DIRECTORY}" && ( "${shell##*/}" == nologin || "${shell##*/}" == false ) ]] \
      || die "账户 ${PANEL_USER} 不是本程序建的，没有改动"
    [[ "$1" == remove ]] || return 0
    userdel "${PANEL_USER}" || die "删不掉账户 ${PANEL_USER}"
    if getent group "${PANEL_USER}" >/dev/null 2>&1; then groupdel "${PANEL_USER}" || die "删不掉组 ${PANEL_USER}"; fi
    return 0
  fi
  [[ "$1" == add ]] || return 0
  ! getent group "${PANEL_USER}" >/dev/null 2>&1 || die "组 ${PANEL_USER} 已经存在，没有建账户"
  shell="$(command -v nologin || true)"
  useradd --system --user-group --no-create-home --home-dir "${PANEL_STATE_DIRECTORY}" \
    --shell "${shell:-/usr/sbin/nologin}" --password '!' "${PANEL_USER}"
}
# "ha leave" already cleans up; this catches what an unfinished one left.
remove_nearby_leftovers() {
  local unit_dir="${SERVER_UNIT%/*}" leftover found=0
  for leftover in 404-probe-nearby.timer 404-probe-panel-tunnel.service 404-probe-panel.service; do
    [[ -e "${unit_dir}/${leftover}" ]] || continue
    found=1
    systemctl disable --now "${leftover}" >/dev/null 2>&1 || die "could not stop ${leftover}"
  done
  rm -f -- "${unit_dir}/404-probe-nearby.timer" "${unit_dir}/404-probe-nearby.service" \
    "${unit_dir}/404-probe-panel-tunnel.service" "${unit_dir}/404-probe-panel.service" \
    "${unit_dir}/404-probe-server.service.d/20-panel.conf" "${CONFIG_DIRECTORY}/panel-server.json"
  rm -rf -- "${PANEL_CONFIG_DIRECTORY}" "${PANEL_STATE_DIRECTORY}" /var/lib/404-probe-ha/nearby
  nearby_account remove
  (( found == 0 )) || systemctl daemon-reload
}
ha_require_on_duty() {
  ha_mode || return 0
  [[ -f "${SERVER_DATABASE}" ]] && systemctl is-active --quiet 404-probe-server.service \
    || die "本机现在不是当班机，没有改动。请在当班机上运行；用 404-probe-install ha status 查看是哪一台"
}
ha_use_panel() { ! ha_mode || die "主备模式下请在面板里$1，这里没有改动"; }

# In a HA pair both local Agents report to the public address, so whichever
# machine is primary receives them.
ha_public_origin() {
  local origin
  origin="$(sed -n 's/^PROBE_404_WEB_PUBLIC_ORIGIN=//p' "${CONFIG_DIRECTORY}/server.env")"
  [[ "${origin}" == https://* ]] && valid_agent_server_url "${origin}" || die "找不到面板的公网地址"
  printf '%s' "${origin%/}"
}

# Points the local Agent at another address, keeping its identity.
local_agent_address() {
  local url="$1" envfile="${LOCAL_AGENT_CONFIG}/agent.env" token stage previous
  [[ -f "${envfile}" && ! -L "${envfile}" && "$(stat -c '%U:%G:%a' -- "${envfile}")" == root:root:600 ]] \
    || die "本机 Agent 的配置文件不对，没有改动"
  if grep -Fxq "PROBE_404_SERVER=${url}" "${envfile}" && systemctl is-active --quiet "${LOCAL_AGENT_UNIT##*/}"; then return 0; fi
  token="$(sed -n 's/^PROBE_404_TOKEN=//p' "${envfile}")"
  (verify_agent_authentication "${url}" "${token}") || die "本机 Agent 用现在的身份连不上 ${url}，没有改动"
  previous="$(cat -- "${envfile}")"
  stage="$(mktemp "${LOCAL_AGENT_CONFIG}/.agent-env.XXXXXXXX")"
  if ! { grep -v -e '^PROBE_404_SERVER=' -e '^PROBE_404_HA_AGENT=' "${envfile}"
    printf 'PROBE_404_SERVER=%s\nPROBE_404_HA_AGENT=1\n' "${url}"; } >"${stage}" \
    || ! chmod 0600 "${stage}" || ! mv -fT -- "${stage}" "${envfile}"; then
    rm -f -- "${stage}"
    die "无法更新本机 Agent 配置"
  fi
  if ! { systemctl restart "${LOCAL_AGENT_UNIT##*/}" && systemctl is-active --quiet "${LOCAL_AGENT_UNIT##*/}"; }; then
    printf '%s\n' "${previous}" >"${envfile}"
    systemctl restart "${LOCAL_AGENT_UNIT##*/}" || true
    die "本机 Agent 没有启动，已换回原来的地址"
  fi
}

local_agent_loopback() {
  local listen
  listen="$(sed -n "s#^ExecStart=${SERVER_BINARY} serve --listen \([^ ]*\) .*#\1#p" "${SERVER_UNIT}")"
  [[ "${listen}" =~ ^127\.0\.0\.1:[0-9]{1,5}$ ]] || die "读不到 Server 的监听地址"
  local_agent_address "http://${listen}"
}

local_agent_account() {
  if ! id "${LOCAL_AGENT_USER}" >/dev/null 2>&1; then
    ! getent group "${LOCAL_AGENT_USER}" >/dev/null || die "local Agent group already exists without a managed account"
    useradd --system --user-group --home-dir "${LOCAL_AGENT_STATE}" --shell /usr/sbin/nologin "${LOCAL_AGENT_USER}"
  fi
  validate_local_agent_account || die "unrecognized local Agent account"
  install -d -m 0700 -o root -g root "${LOCAL_AGENT_CONFIG}"
  install -d -m 0700 -o "${LOCAL_AGENT_USER}" -g "${LOCAL_AGENT_USER}" "${LOCAL_AGENT_STATE}"
}

# Downloads the Agent that matches this Server, unless it is already in place.
local_agent_program() {
  local version stage
  version="$("${SERVER_BINARY}" version)"
  release_version "${version}" || die "Server requires an identified release version"
  if [[ -x "${LOCAL_AGENT_BINARY}" && "$("${LOCAL_AGENT_BINARY}" version)" == "${version}" ]]; then return 0; fi
  stage="$(mktemp "${LOCAL_AGENT_BINARY}.XXXXXXXX")"
  prepare_local_agent_binary "${version}" "${stage}" || { rm -f -- "${stage}"; die "无法准备同版本的本机 Agent"; }
  mv -fT -- "${stage}" "${LOCAL_AGENT_BINARY}"
}

# Writes the HA local Agent's configuration and starts it. Callers test the
# result, which turns errexit off here, so every step checks its own.
start_ha_local_agent() {
  local url="$1" id="$2" token="$3" country="$4" stage unit_stage
  stage="$(mktemp "${LOCAL_AGENT_CONFIG}/.agent-env.XXXXXXXX")" || return 1
  if ! cat >"${stage}" <<EOF || ! chmod 0600 "${stage}" || ! mv -fT -- "${stage}" "${LOCAL_AGENT_CONFIG}/agent.env"; then
PROBE_404_AGENT_ID=${id}
PROBE_404_TOKEN=${token}
PROBE_404_SERVER=${url}
PROBE_404_HA_AGENT=1
PROBE_404_LOCAL_SERVER_AGENT=1
PROBE_404_COUNTRY_CODE=${country}
PROBE_404_STATE=${LOCAL_AGENT_STATE}/agent.epoch
PROBE_404_SECURITY_ACKS=${LOCAL_AGENT_STATE}/security-acks.json
PROBE_404_SECURITY_EXPORT=${LOCAL_AGENT_STATE}/security-export
PROBE_404_SELECTOR_ORDER=${LOCAL_AGENT_CONFIG}/selector-order.json
PROBE_404_UPDATER_SOCKET=/run/404-probe-local-agent/updater-disabled.sock
EOF
    rm -f -- "${stage}"
    return 1
  fi
  unit_stage="$(mktemp "${LOCAL_AGENT_UNIT}.XXXXXXXX")" || return 1
  if ! render_local_agent_unit >"${unit_stage}" || ! chmod 0644 "${unit_stage}" \
    || ! mv -fT -- "${unit_stage}" "${LOCAL_AGENT_UNIT}"; then
    rm -f -- "${unit_stage}"
    return 1
  fi
  systemctl daemon-reload && systemctl enable "${LOCAL_AGENT_UNIT##*/}" && systemctl restart "${LOCAL_AGENT_UNIT##*/}" \
    && systemctl is-active --quiet "${LOCAL_AGENT_UNIT##*/}"
}

# Turns the ordinary Agent on a standby into its local Agent with the same
# identity and history. The old one is stopped first and comes back on failure.
# Its configuration is removed last, so a rerun after an interruption repeats.
convert_agent_to_local() {
  local url="$1" legacy="${CONFIG_DIRECTORY}/agent.env" id token country file
  [[ -f "${legacy}" && ! -L "${legacy}" ]] || die "读不到原来的 Agent 配置"
  id="$(sed -n 's/^PROBE_404_AGENT_ID=//p' "${legacy}")"
  token="$(sed -n 's/^PROBE_404_TOKEN=//p' "${legacy}")"
  country="$(sed -n 's/^PROBE_404_COUNTRY_CODE=//p' "${legacy}")"
  [[ "${id}" =~ ^[0-9a-f]{32}$ && "${token}" =~ ^[A-Za-z0-9_-]{43}$ ]] || die "原来的 Agent 配置无法识别"
  (verify_agent_authentication "${url}" "${token}") || die "现在的 Agent 身份连不上公网面板，保持原样"
  local_agent_account
  local_agent_program
  systemctl stop 404-probe-agent.service 404-probe-agent-updater.service 2>/dev/null || true
  ! systemctl is-active --quiet 404-probe-agent.service || die "原来的 Agent 停不下来，没有改动"
  for file in agent.epoch:agent.epoch agent.security-acks.json:security-acks.json; do
    if [[ -f "${STATE_DIRECTORY}/${file%%:*}" && ! -e "${LOCAL_AGENT_STATE}/${file##*:}" ]]; then
      # A half-written copy would be kept by the next run.
      install -m 0600 -o "${LOCAL_AGENT_USER}" -g "${LOCAL_AGENT_USER}" -- "${STATE_DIRECTORY}/${file%%:*}" "${LOCAL_AGENT_STATE}/.copy"
      mv -fT -- "${LOCAL_AGENT_STATE}/.copy" "${LOCAL_AGENT_STATE}/${file##*:}"
    fi
  done
  if [[ -f "${SELECTOR_ORDER_FILE}" ]]; then
    install -m 0640 -o root -g "${LOCAL_AGENT_USER}" -- "${SELECTOR_ORDER_FILE}" "${LOCAL_AGENT_CONFIG}/selector-order.json"
  fi
  if ! start_ha_local_agent "${url}" "${id}" "${token}" "${country}"; then
    # After an interrupted removal there is no old Agent left to return to.
    [[ -e "${AGENT_UNIT}" && -e "${AGENT_BINARY}" ]] || die "本机 Agent 没有启动。排查后重新运行 404-probe-install setup-local-agent"
    systemctl disable --now "${LOCAL_AGENT_UNIT##*/}" >/dev/null 2>&1 || true
    if [[ -f "${LOCAL_AGENT_STATE}/agent.epoch" ]]; then
      install -m 0600 -o "${SERVICE_USER}" -g "${SERVICE_USER}" -- "${LOCAL_AGENT_STATE}/agent.epoch" "${STATE_DIRECTORY}/agent.epoch"
    fi
    rm -f -- "${LOCAL_AGENT_UNIT}" "${LOCAL_AGENT_CONFIG}/agent.env" "${LOCAL_AGENT_STATE}/agent.epoch" "${LOCAL_AGENT_STATE}/security-acks.json"
    systemctl daemon-reload
    systemctl start 404-probe-agent.service 404-probe-agent-updater.service || true
    die "本机 Agent 没有启动，已换回原来的 Agent"
  fi
  # The new Agent is running: keep root collection on before removing the old one.
  if systemctl is-enabled --quiet "${ROOT_COLLECTOR_STATE##*/}.timer" 2>/dev/null; then
    # Not tested with ||, which would turn errexit off inside it. The old
    # configuration is still there, so a rerun repeats this.
    setup_root_collector --local-agent
    uninstall_root_collector "${ROOT_COLLECTOR_STATE}" "${SERVICE_USER}"
  fi
  systemctl disable 404-probe-agent.service 404-probe-agent-updater.service \
    "${AGENT_REMOVAL_WORKER_UNIT##*/}" "${AGENT_REMOVAL_FINALIZER_UNIT##*/}" >/dev/null 2>&1 || true
  systemctl disable --now 404-probe-security-collect.timer >/dev/null 2>&1 || true
  rm -f -- "${AGENT_UNIT}" "${AGENT_UPDATER_UNIT}" "${AGENT_REMOVAL_WORKER_UNIT}" "${AGENT_REMOVAL_FINALIZER_UNIT}" \
    "${AGENT_REMOVAL_WORKER_BINARY}" "${SECURITY_SERVICE_UNIT}" "${SECURITY_TIMER_UNIT}" "${AGENT_BINARY}" \
    "${CONFIG_DIRECTORY}/sandbox.conf" "${SELECTOR_ORDER_FILE}" "${STATE_DIRECTORY}/agent.epoch" \
    "${STATE_DIRECTORY}/agent.epoch.lock" "${STATE_DIRECTORY}/agent.security-acks.json" "${STATE_DIRECTORY}/benchmark.json"
  remove_owned_tree "${AGENT_UPDATER_STATE}"
  remove_owned_tree "${SECURITY_STATE_DIRECTORY}"
  rm -f -- "${legacy}"
  systemctl daemon-reload
  note "原来的 Agent 已转为本机 Agent，设备身份和历史不变。"
}

# Registers a new local Agent with a one-time token from the panel.
enroll_local_agent() {
  local url="$1" token="" name="" credentials
  if [[ ! -r /dev/tty || ! -w /dev/tty ]]; then return 0; fi
  printf '粘贴面板「添加 Agent」生成的一次性令牌来监控本机（回车跳过）：' >/dev/tty
  IFS= read -r -s token </dev/tty || true
  printf '\n' >/dev/tty
  if [[ -z "${token}" ]]; then
    note "跳过本机 Agent。以后运行 404-probe-install setup-local-agent 可以补装。"
    return 0
  fi
  [[ "${token}" =~ ^[A-Za-z0-9_-]{43}$ ]] || die "令牌格式不对，重新运行 404-probe-install setup-local-agent"
  printf '生成令牌时填写的名字：' >/dev/tty
  IFS= read -r name </dev/tty
  valid_oneclick_agent_name "${name}" || die "名字不对，重新运行 404-probe-install setup-local-agent"
  local_agent_account
  local_agent_program
  local ONECLICK_SERVER="${url}" ONECLICK_TOKEN="${token}" ONECLICK_NAME="${name}" ONECLICK_REATTACH=""
  credentials="$(oneclick_redeem_token)" || exit 1
  start_ha_local_agent "${url}" "${credentials%%$'\n'*}" "${credentials#*$'\n'}" "" \
    || die "本机 Agent 没有启动（journalctl -u 404-probe-local-agent）"
  note "本机 Agent 已接入。"
}

ha_local_agent() (
  set +ax
  local origin
  origin="$(ha_public_origin)"
  if [[ -e "${CONFIG_DIRECTORY}/agent.env" ]]; then
    convert_agent_to_local "${origin}"
  elif [[ -e "${LOCAL_AGENT_CONFIG}/agent.env" ]]; then
    local_agent_address "${origin}"
  else
    enroll_local_agent "${origin}"
  fi
)

setup_local_agent() (
  set +ax
  [[ $# -eq 0 ]] || die "usage: 404-probe-install setup-local-agent"
  [[ "${INSTALL_INIT:-systemd}" == systemd ]] || die "local Agent requires Debian systemd"
  acquire_server_operation_lock
  if [[ -e "${HA_CONFIG_FILE}" ]]; then ha_local_agent; return; fi
  validate_installed_binary "${SERVER_BINARY}" || die "a safe installed Server binary is required"
  [[ -f "${SERVER_UNIT}" && ! -L "${SERVER_UNIT}" && "$(stat -c '%U:%G:%a' -- "${SERVER_UNIT}")" == root:root:644 ]] || die "a safe installed Server unit is required"
  [[ -f "${SERVER_DATABASE}" && ! -L "${SERVER_DATABASE}" && ! -e "${SERVER_UPGRADE_DIRECTORY}/pending" ]] || die "Server database is unavailable or an upgrade is pending"
  local listen version envfile="${LOCAL_AGENT_CONFIG}/agent.env" current_id configured_id="" stage=""
  listen="$(sed -n "s#^ExecStart=${SERVER_BINARY} serve --listen \([^ ]*\) .*#\1#p" "${SERVER_UNIT}")"
  [[ "${listen}" =~ ^(127\.0\.0\.1|localhost):[0-9]{1,5}$ || "${listen}" =~ ^\[::1\]:[0-9]{1,5}$ ]] || die "Server must listen on a loopback address"
  version="$("${SERVER_BINARY}" version)"
  release_version "${version}" || die "Server requires an identified release version"
  validate_local_agent_directory "${LOCAL_AGENT_CONFIG}" root:root:700
  validate_local_agent_directory "${LOCAL_AGENT_STATE}" "${LOCAL_AGENT_USER}:${LOCAL_AGENT_USER}:700"
  if [[ -e "${LOCAL_AGENT_UNIT}" || -L "${LOCAL_AGENT_UNIT}" ]]; then
    [[ -f "${LOCAL_AGENT_UNIT}" && ! -L "${LOCAL_AGENT_UNIT}" && "$(stat -c '%U:%G:%a' -- "${LOCAL_AGENT_UNIT}")" == root:root:644 ]] || die "unsafe local Agent service unit"
    grep -Fxq "ExecStart=${LOCAL_AGENT_BINARY} --allow-insecure-http" "${LOCAL_AGENT_UNIT}" || die "unrecognized local Agent service"
  fi
  if [[ -e "${LOCAL_AGENT_BINARY}" || -L "${LOCAL_AGENT_BINARY}" ]]; then
    validate_installed_binary "${LOCAL_AGENT_BINARY}" || die "unsafe local Agent binary"
  fi
  local unit_stage="" env_stage=""
  trap '[[ -z "${stage}" ]] || rm -f -- "${stage}"; [[ -z "${unit_stage}" ]] || rm -f -- "${unit_stage}"; [[ -z "${env_stage}" ]] || rm -f -- "${env_stage}"' EXIT
  if [[ ! -e "${LOCAL_AGENT_BINARY}" || "$("${LOCAL_AGENT_BINARY}" version)" != "${version}" ]]; then
    stage="$(mktemp "${LOCAL_AGENT_BINARY}.XXXXXXXX")"
    prepare_local_agent_binary "${version}" "${stage}" || die "could not prepare the matching local Agent release"
  fi
  if ! id "${LOCAL_AGENT_USER}" >/dev/null 2>&1; then
    ! getent group "${LOCAL_AGENT_USER}" >/dev/null || die "local Agent group already exists without a managed account"
    useradd --system --user-group --home-dir "${LOCAL_AGENT_STATE}" --shell /usr/sbin/nologin "${LOCAL_AGENT_USER}"
  fi
  validate_local_agent_account || die "unrecognized local Agent account"
  install -d -m 0700 -o root -g root "${LOCAL_AGENT_CONFIG}"
  install -d -m 0700 -o "${LOCAL_AGENT_USER}" -g "${LOCAL_AGENT_USER}" "${LOCAL_AGENT_STATE}"
  if [[ -e "${envfile}" || -L "${envfile}" ]]; then
    [[ -f "${envfile}" && ! -L "${envfile}" && "$(stat -c '%U:%G:%a' -- "${envfile}")" == root:root:600 ]] || die "unsafe local Agent environment"
    configured_id="$(sed -n 's/^PROBE_404_AGENT_ID=//p' "${envfile}")"
  fi
  current_id="$(runuser -u "${SERVICE_USER}" -- "${SERVER_BINARY}" agent local-id --db "${SERVER_DATABASE}")"
  if [[ -z "${configured_id}" || "${configured_id}" != "${current_id}" ]] || ! grep -Fxq "PROBE_404_SERVER=http://${listen}" "${envfile}"; then
    env_stage="$(mktemp "${LOCAL_AGENT_CONFIG}/.agent-env.XXXXXXXX")"
    # An Agent that joined a HA pair keeps the identity this machine already has.
    if [[ -n "${current_id}" && "${configured_id}" == "${current_id}" ]] || grep -Fxqs PROBE_404_HA_AGENT=1 "${envfile}"; then
      grep -E '^PROBE_404_(AGENT_ID|TOKEN|LOCAL_AGENT_EPOCH_FLOOR|HA_AGENT|COUNTRY_CODE)=' "${envfile}" >"${env_stage}"
    else
      runuser -u "${SERVICE_USER}" -- "${SERVER_BINARY}" agent register-local --db "${SERVER_DATABASE}" >"${env_stage}"
    fi
    cat >>"${env_stage}" <<EOF
PROBE_404_SERVER=http://${listen}
PROBE_404_LOCAL_SERVER_AGENT=1
PROBE_404_STATE=${LOCAL_AGENT_STATE}/agent.epoch
PROBE_404_SECURITY_ACKS=${LOCAL_AGENT_STATE}/security-acks.json
PROBE_404_SECURITY_EXPORT=${LOCAL_AGENT_STATE}/security-export
PROBE_404_SELECTOR_ORDER=${LOCAL_AGENT_CONFIG}/selector-order.json
PROBE_404_UPDATER_SOCKET=/run/404-probe-local-agent/updater-disabled.sock
EOF
    chmod 0600 "${env_stage}"
    mv -fT -- "${env_stage}" "${envfile}"
  fi
  [[ -z "${stage}" ]] || mv -fT -- "${stage}" "${LOCAL_AGENT_BINARY}"
  unit_stage="$(mktemp "${LOCAL_AGENT_UNIT}.XXXXXXXX")"
  render_local_agent_unit >"${unit_stage}"
  chmod 0644 "${unit_stage}"
  mv -fT -- "${unit_stage}" "${LOCAL_AGENT_UNIT}"
  systemctl daemon-reload
  systemctl enable "${LOCAL_AGENT_UNIT##*/}"
  systemctl restart "${LOCAL_AGENT_UNIT##*/}"
  systemctl is-active --quiet "${LOCAL_AGENT_UNIT##*/}" || die "local Agent did not start"
  printf '404-probe local Agent is installed.\n'
)

setup_root_collector() (
  [[ "${INSTALL_INIT:-systemd}" == systemd ]] || die "root collector requires Debian systemd"
  [[ $# -eq 0 || ( $# -eq 1 && "$1" == --local-agent ) ]] || die "usage: 404-probe-install setup-root-collector [--local-agent]"
  local binary="${AGENT_BINARY}" unit="${AGENT_UNIT}" group="${SERVICE_USER}" state="${ROOT_COLLECTOR_STATE}" command=root-collect
  if [[ "${1:-}" == --local-agent || ( ! -e "${AGENT_UNIT}" && -e "${LOCAL_AGENT_UNIT}" ) ]]; then
    binary="${LOCAL_AGENT_BINARY}"; unit="${LOCAL_AGENT_UNIT}"; group="${LOCAL_AGENT_USER}"
    state="${LOCAL_ROOT_STATE}"; command=local-root-collect
  fi
  validate_installed_binary "${binary}" && [[ -f "${unit}" && ! -L "${unit}" ]] || die "an installed Debian Agent is required"
  validate_local_agent_directory "${state}" "root:${group}:750"
  local name="${state##*/}" service="/etc/systemd/system/${state##*/}.service" timer="/etc/systemd/system/${state##*/}.timer" file
  for file in "${service}" "${timer}"; do
    [[ ! -L "${file}" && ( ! -e "${file}" || ( -f "${file}" && "$(stat -c '%U:%G:%a' -- "${file}")" == root:root:644 ) ) ]] || die "unsafe root collector unit"
  done
  install -d -m 0750 -o root -g "${group}" "${state}"
  (umask 022; cat >"${service}" <<EOF
[Unit]
Description=404-probe read-only root checks
After=network-online.target

[Service]
Type=oneshot
User=root
Group=${group}
ExecStart=${binary} ${command}
UMask=0077
TimeoutStartSec=4min
PrivateTmp=true
NoNewPrivileges=true
ProtectSystem=strict
ReadWritePaths=${state} /var/lib/apt/lists
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK
EOF
  cat >"${timer}" <<EOF
[Unit]
Description=Run 404-probe root checks every five minutes

[Timer]
OnBootSec=1min
OnUnitActiveSec=5min
AccuracySec=15s

[Install]
WantedBy=timers.target
EOF
  )
  systemctl daemon-reload
  systemctl start "${name}.service" || die "root collector did not start; see its systemd journal"
  [[ "$(stat -c '%U:%G:%a' -- "${state}/checks.json")" == "root:${group}:640" ]] || die "root collector export permissions are incorrect"
  systemctl enable --now "${name}.timer"
  local update_command=install-system-update-units
  if [[ "${command}" == local-root-collect ]]; then update_command=install-local-system-update-units; fi
  "${binary}" "${update_command}" || die "system update units could not be enabled"
  printf '404-probe root collector is enabled.\n'
)

uninstall_root_collector() {
  local state="$1" group="$2" name="${1##*/}"
  local update=404-probe-system-update request_dir="${STATE_DIRECTORY}"
  local media_unit=404-probe-disk-media.service media_binary="${AGENT_BINARY}" media_known=0
  if [[ "${state}" == "${LOCAL_ROOT_STATE}" ]]; then
    update=404-probe-local-system-update
    request_dir="${LOCAL_AGENT_STATE}"
    media_unit=404-probe-local-disk-media.service
    media_binary="${LOCAL_AGENT_BINARY}"
  fi
  validate_local_agent_directory "${state}" "root:${group}:750"
  if [[ -e "/etc/systemd/system/${update}.path" || -L "/etc/systemd/system/${update}.path" || -e "/etc/systemd/system/${update}.service" || -L "/etc/systemd/system/${update}.service" ]]; then
    if [[ -f "/etc/systemd/system/${update}.path" && ! -L "/etc/systemd/system/${update}.path" ]]; then
      systemctl stop "${update}.path" || die "could not stop system update path"
      systemctl disable "${update}.path" >/dev/null 2>&1 || true
    fi
    if [[ -f "/etc/systemd/system/${update}.service" && ! -L "/etc/systemd/system/${update}.service" ]]; then
      systemctl stop "${update}.service" || die "could not stop system update service"
    fi
    rm -f -- "/etc/systemd/system/${update}.path" "/etc/systemd/system/${update}.service" \
      "/etc/systemd/system/multi-user.target.wants/${update}.path"
  fi
  rm -f -- "${request_dir}/system-update-request.json" "${request_dir}/system-update-disk-fault" \
    "${state}/system-update-result.json" "${state}/system-update-attempt.json"
  if [[ -e "/etc/systemd/system/${name}.timer" || -e "/etc/systemd/system/${name}.service" ]]; then
    systemctl stop "${name}.timer" "${name}.service" || die "could not stop root collector"
    systemctl disable "${name}.timer" >/dev/null 2>&1 || true
    rm -f -- "/etc/systemd/system/${name}.timer" "/etc/systemd/system/${name}.service"
  fi
  if systemctl is-active --quiet "${media_unit}"; then
    media_known=1
    systemctl stop "${media_unit}" || die "could not stop disk media test"
  fi
  if (( media_known != 0 )) || { [[ -f "${state}/disk-media.json" ]] && grep -Eq '"version"[[:space:]]*:[[:space:]]*[23]([^0-9]|$)' "${state}/disk-media.json"; }; then
    validate_installed_binary "${media_binary}" || die "disk media cleanup requires the installed Agent"
    "${media_binary}" disk-media-cleanup || die "could not clean up disk media test files"
  elif disk_media_cleanup_supported "${media_binary}"; then
    # Test files can exist without a cache, for example left by a v1.8.0
    # uninstall and not adopted since. Only files with our marker are removed.
    "${media_binary}" disk-media-cleanup || note "Disk media test files could not be removed; run the uninstall again to retry." >&2
  fi
  rm -f -- "${state}/checks.json" "${state}/certificate-cache.json" "${state}/apt-refresh.json" "${state}/disk-media.json" \
    "${state}/security-baseline.json" "${state}/singbox-structure.json" "${state}/singbox-structure-cache.json" "${state}"/.system-checks-*
  if [[ -d "${state}" ]]; then rmdir --ignore-fail-on-non-empty -- "${state}"; fi
}

# Disk media test files (/.404-probe-disktype and the like) exist since v1.8.0,
# whose Agent also has the disk-media-cleanup command.
disk_media_cleanup_supported() {
  local binary="$1" version
  [[ -f "${binary}" && ! -L "${binary}" && "$(stat -c '%U:%G:%a' -- "${binary}")" == root:root:755 ]] || return 1
  version="$("${binary}" version 2>/dev/null)" || return 1
  [[ "${version}" =~ ^v([0-9]+)\.([0-9]+)\.[0-9]+ ]] || return 1
  (( BASH_REMATCH[1] > 1 || ( BASH_REMATCH[1] == 1 && BASH_REMATCH[2] >= 8 ) ))
}

# A fresh Agent without root collection never adopts test files an earlier
# uninstall left behind (v1.8.0 did), so they are removed at install time.
remove_disk_media_leftovers() {
  [[ "${INSTALL_INIT:-systemd}" == systemd ]] || return 0
  disk_media_cleanup_supported "$1" || return 0
  "$1" disk-media-cleanup >/dev/null 2>&1 \
    || note "Disk media test files left by an earlier installation could not be removed; the next uninstall retries."
}

remove_benchmark_temporary_files() {
  local dir="$1" file
  for file in "${dir}/.benchmark-"*; do
    if [[ -f "${file}" && ! -L "${file}" ]]; then rm -f -- "${file}"; fi
  done
}

uninstall_local_agent() {
  [[ $# -le 1 ]] || die "usage: 404-probe-install uninstall local-agent [--confirm-delete-data]"
  [[ "${INSTALL_INIT:-systemd}" == systemd ]] || die "local Agent requires Debian systemd"
  confirm_uninstall local-agent "${1:-}"
  if [[ -e "${SERVER_UNIT}" ]]; then acquire_server_operation_lock; fi
  validate_local_agent_directory "${LOCAL_AGENT_CONFIG}" root:root:700
  validate_local_agent_directory "${LOCAL_AGENT_STATE}" "${LOCAL_AGENT_USER}:${LOCAL_AGENT_USER}:700"
  if id "${LOCAL_AGENT_USER}" >/dev/null 2>&1; then validate_local_agent_account || die "unrecognized local Agent account"; fi
  uninstall_root_collector "${LOCAL_ROOT_STATE}" "${LOCAL_AGENT_USER}"
  if [[ -e "${LOCAL_AGENT_UNIT}" ]]; then
    systemctl stop "${LOCAL_AGENT_UNIT##*/}" || die "could not stop local Agent"
    systemctl disable "${LOCAL_AGENT_UNIT##*/}" >/dev/null 2>&1 || true
  fi
  rm -f -- "${LOCAL_AGENT_UNIT}" "${LOCAL_AGENT_BINARY}" "${LOCAL_AGENT_CONFIG}/agent.env" \
    "${LOCAL_AGENT_STATE}/agent.epoch" "${LOCAL_AGENT_STATE}/agent.epoch.lock" "${LOCAL_AGENT_STATE}/security-acks.json" \
    "${LOCAL_AGENT_STATE}/root-collector-request.json" "${LOCAL_AGENT_STATE}/benchmark.json" "${LOCAL_AGENT_STATE}/.disk-probe"
  remove_benchmark_temporary_files "${LOCAL_AGENT_STATE}"
  local path
  for path in "${LOCAL_AGENT_CONFIG}" "${LOCAL_AGENT_STATE}"; do
    if [[ -d "${path}" ]]; then rmdir --ignore-fail-on-non-empty -- "${path}"; fi
  done
  if [[ ! -d "${LOCAL_AGENT_STATE}" ]] && id "${LOCAL_AGENT_USER}" >/dev/null 2>&1; then userdel "${LOCAL_AGENT_USER}"; fi
  systemctl daemon-reload
  if [[ ! -e "${SERVER_UNIT}" && ! -e "${AGENT_UNIT}" ]] && ! server_residue_exists && ! agent_residue_exists; then
    rm -f -- /usr/local/sbin/404-probe-install
  fi
  printf 'Uninstalled the 404-probe local Agent and its managed files.\n'
}

render_local_helper() {
  printf '#!/usr/bin/env bash\n'
  render_platform_functions
  declare -f acquire_server_operation_lock write_private_file generate_token run_web_password_hasher \
    tty_write tty_read tty_read_secret utf8_length utf8_valid obtain_web_password_hash
  declare -f note detect_architecture release_version target_version download_binary download_release_asset \
    download_to_file curl_with_retry forward_curl_progress report_download_failure \
    validate_local_agent_account validate_local_agent_directory validate_installed_binary prepare_local_agent_binary \
    setup_local_agent setup_root_collector uninstall_root_collector uninstall_local_agent \
    disk_media_cleanup_supported remove_disk_media_leftovers
  declare -f render_local_agent_unit ha_public_origin local_agent_address local_agent_loopback local_agent_account \
    local_agent_program start_ha_local_agent convert_agent_to_local enroll_local_agent ha_local_agent \
    ha_mode ha_require_on_duty ha_use_panel \
    oneclick_consumed_hint oneclick_die oneclick_token_body oneclick_redeem_token valid_oneclick_agent_name \
    valid_agent_server_url verify_agent_authentication
  declare -f validate_service_user create_service_user prepare_directories install_server_restore_units \
    render_server_unit internal_standby_server internal_remove_standby_server ha_with_download ha_join ha_command \
    nearby_account remove_nearby_leftovers
  declare -p REPOSITORY DEFAULT_VERSION LOCAL_AGENT_USER LOCAL_AGENT_BINARY LOCAL_AGENT_CONFIG LOCAL_AGENT_STATE \
    LOCAL_AGENT_UNIT LOCAL_ROOT_STATE ROOT_COLLECTOR_STATE HA_CONFIG_FILE DOWNLOAD_CONNECT_TIMEOUT_SECONDS \
    DOWNLOAD_STALL_SECONDS DOWNLOAD_SPEED_LIMIT DOWNLOAD_RETRY_MAX_SECONDS DOWNLOAD_RETRIES \
    PANEL_USER PANEL_CONFIG_DIRECTORY PANEL_STATE_DIRECTORY
  cat <<'HELPER'
#!/usr/bin/env bash
set -Eeuo pipefail

readonly SERVER_BINARY="/usr/local/bin/404-probe-server"
readonly AGENT_BINARY="/usr/local/bin/404-probe-agent"
readonly SERVER_DATABASE="/var/lib/404-probe/404-probe.db"
readonly SERVER_UNIT="/etc/systemd/system/404-probe-server.service"
readonly INSTALL_HELPER="/usr/local/sbin/404-probe-install"
readonly AGENT_UNIT="/etc/systemd/system/404-probe-agent.service"
readonly AGENT_UPDATER_UNIT="/etc/systemd/system/404-probe-agent-updater.service"
readonly AGENT_UPDATER_STATE="/var/lib/404-probe-updater"
readonly AGENT_UPDATER_SOCKET="/run/404-probe/agent-updater.sock"
readonly AGENT_REMOVAL_WORKER_UNIT="/etc/systemd/system/404-probe-agent-removal.service"
readonly AGENT_REMOVAL_FINALIZER_UNIT="/etc/systemd/system/404-probe-agent-removal-finalize.service"
readonly AGENT_REMOVAL_STATE_DIRECTORY="${AGENT_UPDATER_STATE}/removal"
readonly AGENT_REMOVAL_REQUEST_FILE="${AGENT_REMOVAL_STATE_DIRECTORY}/request.json"
readonly AGENT_REMOVAL_FINISHED_MARKER="${AGENT_REMOVAL_STATE_DIRECTORY}/agent-uninstalled"
readonly AGENT_REMOVAL_WORKER_BINARY="/usr/local/bin/.404-probe-agent-removal-worker"
readonly SECURITY_STATE_DIRECTORY="/var/lib/404-probe-security"
readonly SECURITY_EXPORT_DIRECTORY="${SECURITY_STATE_DIRECTORY}/export"
readonly SECURITY_SERVICE_UNIT="/etc/systemd/system/404-probe-security-collect.service"
readonly SECURITY_TIMER_UNIT="/etc/systemd/system/404-probe-security-collect.timer"
readonly SERVER_UPGRADE_DIRECTORY="/var/lib/404-probe-upgrade"
readonly SERVER_UPGRADE_LOCK_DIRECTORY="/run/404-probe-upgrade"
readonly SERVER_BACKUP_RECOVERY_DIRECTORY="/var/lib/404-probe-backup-recovery"
readonly SERVER_UPGRADE_CANDIDATE="/usr/local/bin/.404-probe-server.candidate"
readonly SERVER_UPGRADE_PREVIOUS="/usr/local/bin/.404-probe-server.previous"
readonly SERVER_UPGRADE_HELPER_CANDIDATE="/usr/local/sbin/404-probe-install.candidate"
readonly SERVER_UPGRADE_LOCK="${SERVER_UPGRADE_LOCK_DIRECTORY}/server.lock"
readonly CONFIG_DIRECTORY="/etc/404-probe"
readonly STATE_DIRECTORY="/var/lib/404-probe"
readonly SELECTOR_ORDER_FILE="${CONFIG_DIRECTORY}/selector-order.json"
readonly SERVICE_USER="404-probe"
readonly ENROLLMENT_PREFIX="404p1_"

die() { printf '404-probe helper: %s\n' "$*" >&2; exit 1; }
ha_write_helper() { install -m 0755 -- "$0" "$1"; }
server_residue_exists() {
  # An update-check cache left by an older uninstall does not indicate an installation.
  openrc_role_residue server && return 0
  local path
  for path in "${SERVER_UNIT}" "${SERVER_BINARY}" "${SERVER_DATABASE}" "${SERVER_DATABASE}-wal" "${SERVER_DATABASE}-shm" \
    "${CONFIG_DIRECTORY}/server.env" "${CONFIG_DIRECTORY}/control.token" "${CONFIG_DIRECTORY}/web-password.hash" \
    "${SERVER_UPGRADE_DIRECTORY}" "${SERVER_UPGRADE_CANDIDATE}" "${SERVER_UPGRADE_PREVIOUS}" \
    "${SERVER_UPGRADE_HELPER_CANDIDATE}" "${SERVER_UPGRADE_LOCK_DIRECTORY}" "${SERVER_UPGRADE_LOCK}"; do
    [[ ! -e "${path}" && ! -L "${path}" ]] || return 0
  done
  return 1
}
usage() {
  printf 'Usage: 404-probe-install enroll <name> | oneclick-token <name> [--output /absolute/path] | domains [list|add|remove|disable] | web-password reset | selector-order <sing-box-config.json> | setup-security | setup-local-agent | setup-root-collector | uninstall <server|agent|local-agent> [--confirm-delete-data] | recover-agent-removal\n'
  printf '       404-probe-install ha init|join|join-code|status|takeover [--force]|auto on|off|leave [--r2-lost]|r2-key|forget-standby\n'
  printf '       404-probe-install backup-now\n'
  printf '       404-probe-install database verify [--timeout DURATION]\n'
  printf '       404-probe-install database restore-backup --key PATH (--file PATH | --from-r2 NAME [--r2-config PATH]) [--extract-to NEW_DIRECTORY]\n'
  printf '         --r2-config PATH reads R2 connection settings from a private JSON file for --from-r2 only.\n'
  printf '         If omitted, restore reads the saved R2 settings from /var/lib/404-probe/404-probe.db.\n'
}
require_root() {
  [[ "${EUID}" -eq 0 ]] || die "run this helper as root"
  detect_install_platform
  if [[ "${INSTALL_INIT}" == openrc ]]; then require_openrc_tools; return; fi
  command -v systemctl >/dev/null 2>&1 || die "systemd is required"
}
validate_removable_service_user() {
  local passwd_entry shadow_entry group_entry name _ uid gid home shell password group_name members other_primary_users uid_min
  id "${SERVICE_USER}" >/dev/null 2>&1 || return 0
  passwd_entry="$(getent passwd "${SERVICE_USER}" || true)"
  shadow_entry="$(getent shadow "${SERVICE_USER}" || true)"
  [[ -n "${passwd_entry}" && -n "${shadow_entry}" ]] || die "cannot safely verify the service account"
  IFS=: read -r name _ uid gid _ home shell <<<"${passwd_entry}"
  IFS=: read -r _ password _ <<<"${shadow_entry}"
  [[ "${name}" == "${SERVICE_USER}" && "${uid}" =~ ^[0-9]+$ && "${gid}" =~ ^[0-9]+$ \
    && "${home}" == "${STATE_DIRECTORY}" ]] \
    || die "service account identity is not owned by this installation"
  uid_min="$(awk '$1 == "UID_MIN" { print $2; exit }' /etc/login.defs 2>/dev/null || true)"
  [[ "${uid_min}" =~ ^[0-9]+$ ]] || uid_min=1000
  (( uid > 0 && uid < uid_min && gid > 0 )) \
    || die "service account UID/GID is outside the expected system-account range"
  case "${shell##*/}" in nologin|false) ;; *) die "service account has an interactive shell" ;; esac
  [[ "${password}" == '!'* || "${password}" == '*'* ]] || die "service account password is not locked"
  group_entry="$(getent group "${gid}" || true)"
  IFS=: read -r group_name _ _ members <<<"${group_entry}"
  [[ "${group_name}" == "${SERVICE_USER}" && -z "${members}" ]] || die "service group is shared or unexpected"
  other_primary_users="$(getent passwd | awk -F: -v gid="${gid}" -v user="${SERVICE_USER}" '$4 == gid && $1 != user { print $1 }')"
  [[ -z "${other_primary_users}" ]] || die "service group is used by another account"
}
remove_service_account_for_uninstall() {
  local passwd_entry group_entry name _ uid gid group_name group_gid members other_primary_users
  passwd_entry="$(getent passwd "${SERVICE_USER}" || true)"
  if [[ -n "${passwd_entry}" ]]; then
    validate_removable_service_user
    IFS=: read -r name _ uid gid _ _ _ <<<"${passwd_entry}"
    userdel "${SERVICE_USER}" || die "managed files were removed but the service account could not be removed"
    id "${SERVICE_USER}" >/dev/null 2>&1 && die "service account remains after userdel"
  else
    group_entry="$(getent group "${SERVICE_USER}" || true)"
    [[ -z "${group_entry}" ]] || die "orphan or unrecognized service group remains; refusing to remove it"
    return 0
  fi
  group_entry="$(getent group "${SERVICE_USER}" || true)"
  if [[ -n "${group_entry}" ]]; then
    IFS=: read -r group_name _ group_gid members <<<"${group_entry}"
    [[ "${group_name}" == "${SERVICE_USER}" && "${group_gid}" == "${gid}" && -z "${members}" ]] \
      || die "service group changed or is shared during account cleanup"
    other_primary_users="$(getent passwd | awk -F: -v gid="${gid}" '$4 == gid { print $1 }')"
    [[ -z "${other_primary_users}" ]] || die "service group remains in use by another account"
    groupdel "${SERVICE_USER}" || die "service group could not be removed"
  fi
  ! id "${SERVICE_USER}" >/dev/null 2>&1 || die "service account remains after removal"
  ! getent group "${SERVICE_USER}" >/dev/null 2>&1 || die "service group remains after removal"
}
finalize_agent_removal_account() {
  [[ $# -eq 2 && "$1" =~ ^[1-9][0-9]{0,9}$ && "$2" =~ ^[1-9][0-9]{0,9}$ ]] \
    || die "usage: finalize-agent-removal-account <recorded-uid> <recorded-gid>"
  local expected_uid="$1" expected_gid="$2" passwd_entry group_entry name _ uid gid home shell members other_primary_users
  if server_residue_exists; then
    passwd_entry="$(getent passwd "${SERVICE_USER}" || true)"
    group_entry="$(getent group "${SERVICE_USER}" || true)"
    [[ -n "${passwd_entry}" && -n "${group_entry}" ]] \
      || die "protected Server residue exists but its shared service account is missing"
    IFS=: read -r name _ uid gid _ home shell <<<"${passwd_entry}"
    [[ "${name}" == "${SERVICE_USER}" && "${uid}" == "${expected_uid}" && "${gid}" == "${expected_gid}" ]] \
      || die "protected Server service account no longer matches the recorded UID/GID"
    IFS=: read -r name _ gid members <<<"${group_entry}"
    [[ "${name}" == "${SERVICE_USER}" && "${gid}" == "${expected_gid}" ]] \
      || die "protected Server service group no longer matches the recorded GID"
    return 0
  fi

  local path other_users other_groups
  for path in "${AGENT_UNIT}" "${AGENT_BINARY}" "${AGENT_UPDATER_UNIT}" "${AGENT_UPDATER_SOCKET}" \
    "${SECURITY_SERVICE_UNIT}" \
    "${SECURITY_TIMER_UNIT}" "${CONFIG_DIRECTORY}/agent.env" "${STATE_DIRECTORY}/agent.epoch" \
    "${STATE_DIRECTORY}/agent.epoch.lock" "${STATE_DIRECTORY}/agent.security-acks.json" \
    "${SELECTOR_ORDER_FILE}" "${SECURITY_STATE_DIRECTORY}"; do
    [[ ! -e "${path}" && ! -L "${path}" ]] || die "Agent business resource remains before account cleanup: ${path}"
  done

  passwd_entry="$(getent passwd "${SERVICE_USER}" || true)"
  if [[ -n "${passwd_entry}" ]]; then
    validate_removable_service_user
    IFS=: read -r name _ uid gid _ home shell <<<"${passwd_entry}"
    [[ "${name}" == "${SERVICE_USER}" && "${uid}" == "${expected_uid}" && "${gid}" == "${expected_gid}" ]] \
      || die "service account does not match the recorded UID/GID"
    userdel "${SERVICE_USER}" || die "service account removal failed; no success receipt will be sent"
  else
    other_users="$(getent passwd | awk -F: -v uid="${expected_uid}" '$3 == uid { print $1 }')"
    [[ -z "${other_users}" ]] || die "recorded service UID now belongs to another account"
  fi
  id "${SERVICE_USER}" >/dev/null 2>&1 && die "service account remains after userdel"

  group_entry="$(getent group "${SERVICE_USER}" || true)"
  if [[ -n "${group_entry}" ]]; then
    IFS=: read -r name _ gid members <<<"${group_entry}"
    [[ "${name}" == "${SERVICE_USER}" && "${gid}" == "${expected_gid}" && -z "${members}" ]] \
      || die "service group is shared or no longer matches the recorded GID"
    other_primary_users="$(getent passwd | awk -F: -v gid="${expected_gid}" '$4 == gid { print $1 }')"
    [[ -z "${other_primary_users}" ]] || die "service group is still a primary group for another account"
    groupdel "${SERVICE_USER}" || die "service group removal failed; no success receipt will be sent"
  else
    other_groups="$(getent group | awk -F: -v gid="${expected_gid}" '$3 == gid { print $1 }')"
    [[ -z "${other_groups}" ]] || die "recorded service GID now belongs to another group"
  fi
  ! getent group "${SERVICE_USER}" >/dev/null 2>&1 || die "service group remains after groupdel"
  other_groups="$(getent group | awk -F: -v gid="${expected_gid}" '$3 == gid { print $1 }')"
  [[ -z "${other_groups}" ]] || die "recorded service GID remains in use after groupdel"
}
recover_agent_removal() {
  [[ $# -eq 0 ]] || die "usage: 404-probe-install recover-agent-removal"
  local path
  [[ ! -L "${AGENT_UPDATER_STATE}" ]] || die "Agent updater recovery state is a symlink: ${AGENT_UPDATER_STATE}"
  for path in "${AGENT_REMOVAL_REQUEST_FILE}" "${AGENT_REMOVAL_WORKER_BINARY}"; do
    [[ ! -L "${path}" ]] || die "Agent removal recovery path is a symlink: ${path}"
  done
  if [[ -e "${AGENT_REMOVAL_REQUEST_FILE}" ]]; then
    [[ -f "${AGENT_REMOVAL_REQUEST_FILE}" && "$(stat -c '%U:%G:%a' "${AGENT_REMOVAL_REQUEST_FILE}")" == root:root:600 ]] \
      || die "Agent removal recovery state is unsafe"
    if [[ -x "${AGENT_REMOVAL_WORKER_BINARY}" ]]; then
      systemctl reset-failed "${AGENT_REMOVAL_WORKER_UNIT##*/}" "${AGENT_REMOVAL_FINALIZER_UNIT##*/}" >/dev/null 2>&1 || true
      if [[ -f "${AGENT_REMOVAL_WORKER_UNIT}" ]]; then
        systemctl start "${AGENT_REMOVAL_WORKER_UNIT##*/}" || die "fixed receipt worker could not resume; state was preserved"
      else
        systemctl enable "${AGENT_REMOVAL_FINALIZER_UNIT##*/}" >/dev/null 2>&1 || true
        systemctl start "${AGENT_REMOVAL_FINALIZER_UNIT##*/}" || die "fixed finalizer could not resume; state was preserved"
      fi
      return 0
    fi
    die "fixed removal executor is missing; preserve state and reinstall the same official version before retrying"
  fi
  for path in "${AGENT_UNIT}" "${AGENT_UPDATER_UNIT}" "${AGENT_BINARY}" \
    "${CONFIG_DIRECTORY}/agent.env" "${STATE_DIRECTORY}/agent.epoch" "${STATE_DIRECTORY}/agent.epoch.lock" \
    "${STATE_DIRECTORY}/agent.security-acks.json" "${SECURITY_STATE_DIRECTORY}"; do
    [[ ! -e "${path}" && ! -L "${path}" ]] || die "business or protocol state remains; fixed finalizer must run first: ${path}"
  done
  if [[ -e "${AGENT_UPDATER_STATE}" || -e "${AGENT_REMOVAL_WORKER_UNIT}" \
    || -e "${AGENT_REMOVAL_FINALIZER_UNIT}" || -e "${AGENT_REMOVAL_WORKER_BINARY}" ]]; then
    [[ -x "${AGENT_REMOVAL_WORKER_BINARY}" ]] || die "recovery units remain but their fixed executor is missing"
    "${AGENT_REMOVAL_WORKER_BINARY}" updater removal-finalize \
      || die "fixed local finalizer could not clear its own recovery tail"
    return 0
  fi
  if ! server_residue_exists; then
    ! id "${SERVICE_USER}" >/dev/null 2>&1 || die "service account remains after Agent removal"
    ! getent group "${SERVICE_USER}" >/dev/null 2>&1 || die "service group remains after Agent removal"
    rm -f -- "${INSTALL_HELPER}"
  fi
  printf 'Agent removal recovery found no unfinished managed cleanup.\n'
}
enroll() {
  [[ $# -eq 1 ]] || die "usage: 404-probe-install enroll <agent-name>"
  local name="$1" output agent_id agent_token payload
  ha_use_panel "用「添加 Agent」添加设备"
  [[ -n "${name//[[:space:]]/}" && "${name}" != -* && "${name}" != *$'\n'* && "${name}" != *$'\r'* ]] \
    || die "Agent name must be non-empty, contain no newline, and not begin with a hyphen"
  [[ -x "${SERVER_BINARY}" && -f "${SERVER_DATABASE}" && -f "$(business_unit server)" ]] \
    || die "a local 404-probe Server installation was not found"
  output="$(runuser -u "${SERVICE_USER}" -- "${SERVER_BINARY}" agent add "${name}" --db "${SERVER_DATABASE}")" \
    || die "could not create Agent"
  agent_id="$(printf '%s\n' "${output}" | sed -n 's/^Agent ID: //p')"
  agent_token="$(printf '%s\n' "${output}" | sed -n 's/^Token: //p')"
  [[ "${agent_id}" =~ ^[0-9a-f]{32}$ && "${agent_token}" =~ ^[A-Za-z0-9_-]{43}$ ]] \
    || die "Server returned unexpected Agent credentials"
  payload="$(printf '%s:%s' "${agent_id}" "${agent_token}" | base64 | tr '+/' '-_' | tr -d '=\n')"
  unset output agent_id agent_token
  printf '\nAgent %s was created.\n' "${name}"
  printf 'Enrollment token (shown once; store it securely):\n%s%s\n' "${ENROLLMENT_PREFIX}" "${payload}"
  printf '\nPaste this value only at the hidden Agent installer prompt.\n'
  unset payload
}
run_server_enroll_token() { runuser -u "${SERVICE_USER}" -- "${SERVER_BINARY}" agent enroll-token "$1" --db "${SERVER_DATABASE}"; }

# Test machines only: creates a one-click registration token (the kind the panel's install command carries:
# single use, 30 minutes, bound to the name, counted in the pending limit) and writes it to a root-only
# file. The token is never printed; only the file path, the name and the expiry are.
oneclick_token() {
  local name="" output_path="" result token expires sanitized
  ha_use_panel "用「添加 Agent」添加设备"
  while (( $# > 0 )); do
    case "$1" in
      --output)
        [[ $# -ge 2 ]] || die "--output needs an absolute file path"
        output_path="$2"
        shift 2
        ;;
      -*) die "usage: 404-probe-install oneclick-token <agent-name> [--output /absolute/path]" ;;
      *)
        [[ -z "${name}" ]] || die "usage: 404-probe-install oneclick-token <agent-name> [--output /absolute/path]"
        name="$1"
        shift
        ;;
    esac
  done
  [[ -n "${name}" ]] || die "usage: 404-probe-install oneclick-token <agent-name> [--output /absolute/path]"
  [[ "${#name}" -le 128 && "${name}" != *[[:cntrl:]]* && "${name}" != [[:space:]]* && "${name}" != *[[:space:]] ]] \
    || die "Agent name must be 1-128 characters without control characters or surrounding spaces"
  [[ -x "${SERVER_BINARY}" && -f "${SERVER_DATABASE}" && -f "$(business_unit server)" ]] \
    || die "a local 404-probe Server installation was not found"
  if [[ -z "${output_path}" ]]; then
    sanitized="$(printf '%s' "${name}" | tr -c 'A-Za-z0-9._-' '_')"
    output_path="/root/oneclick-token-${sanitized}.token"
  fi
  [[ "${output_path}" == /* ]] || die "--output must be an absolute path"
  [[ -d "$(dirname "${output_path}")" ]] || die "the directory for the token file does not exist"
  [[ ! -e "${output_path}" && ! -L "${output_path}" ]] || die "${output_path} already exists; refusing to overwrite it"
  result="$(run_server_enroll_token "${name}")" || die "could not create the registration token"
  token="$(printf '%s\n' "${result}" | sed -n 's/^Token: //p')"
  expires="$(printf '%s\n' "${result}" | sed -n 's/^Expires: //p')"
  unset result
  [[ "${token}" =~ ^[A-Za-z0-9_-]{43}$ && -n "${expires}" ]] || die "the Server returned an unexpected registration token"
  ( umask 077; set -o noclobber; printf '%s\n' "${token}" >"${output_path}" ) || die "could not write the token file"
  unset token
  chown root:root "${output_path}" && chmod 600 "${output_path}" || die "could not secure the token file"
  printf 'Token file: %s\nName: %s\nExpires: %s\n' "${output_path}" "${name}" "${expires}"
}
server_origin() {
  local count
  [[ -f "${CONFIG_DIRECTORY}/server.env" && ! -L "${CONFIG_DIRECTORY}/server.env" ]] \
    || die "a safe local Server environment was not found"
  count="$(grep -c '^PROBE_404_WEB_PUBLIC_ORIGIN=' "${CONFIG_DIRECTORY}/server.env" || true)"
  [[ "${count}" -eq 1 ]] || die "the local Server public origin is missing or ambiguous"
  sed -n 's/^PROBE_404_WEB_PUBLIC_ORIGIN=//p' "${CONFIG_DIRECTORY}/server.env"
}
run_domain_command() {
  local action="$1"
  shift
  [[ -x "${SERVER_BINARY}" && -f "${SERVER_DATABASE}" && -f "${SERVER_UNIT}" ]] \
    || die "a local 404-probe Server installation was not found"
  runuser -u "${SERVICE_USER}" -- "${SERVER_BINARY}" web-domain "${action}" --db "${SERVER_DATABASE}" "$@"
}
show_domain_policy() {
  printf 'Configured exact origin: %s\n' "$(server_origin)"
  run_domain_command list
}
https_suffix_mode_supported() {
  [[ "$(server_origin)" == https://* ]] || {
    printf 'Domain suffix mode requires an HTTPS public origin.\n' >&2
    return 1
  }
}
require_https_suffix_mode() {
  https_suffix_mode_supported || die "domain suffix mode is unavailable"
}
menu_domain_command() {
  if ! "$@"; then
    printf 'Domain policy was not changed; choose another action or exit.\n' >&2
    return 0
  fi
}
domains_menu() {
  local choice suffix answer
  while true; do
    cat >/dev/tty <<'EOF'

404-probe login domain management

  1) View policy and registered suffixes
  2) Add a root domain suffix
  3) Remove a root domain suffix
  4) Disable suffix mode and return to the exact origin
  5) Exit

EOF
    printf 'Choose [1-5]: ' >/dev/tty
    IFS= read -r choice </dev/tty
    case "${choice}" in
      1) menu_domain_command show_domain_policy ;;
      2)
        printf 'Root domain suffix to add: ' >/dev/tty
        IFS= read -r suffix </dev/tty
        if https_suffix_mode_supported; then
          menu_domain_command run_domain_command add "${suffix}"
        fi
        ;;
      3)
        printf 'Root domain suffix to remove: ' >/dev/tty
        IFS= read -r suffix </dev/tty
        printf 'Removing it immediately rejects Web requests and sessions on that suffix. Continue? [y/N]: ' >/dev/tty
        IFS= read -r answer </dev/tty
        [[ "${answer}" == y || "${answer}" == Y ]] || { printf 'No change.\n'; continue; }
        menu_domain_command run_domain_command remove "${suffix}"
        ;;
      4) menu_domain_command domains_disable ;;
      5) return ;;
      *) printf 'Choose a number from 1 to 5.\n' >&2 ;;
    esac
  done
}
domains_disable() {
  local origin answer
  origin="$(server_origin)"
  printf 'Disabling suffix mode will allow only the exact origin %s. Continue? [y/N]: ' "${origin}" >/dev/tty
  IFS= read -r answer </dev/tty
  [[ "${answer}" == y || "${answer}" == Y ]] || { printf 'No change.\n'; return; }
  run_domain_command disable
}
domains() {
  ha_use_panel "管理域名"
  if [[ $# -eq 0 ]]; then
    domains_menu
    return
  fi
  case "$1" in
    list) [[ $# -eq 1 ]] || die "usage: 404-probe-install domains list"; show_domain_policy ;;
    add) [[ $# -eq 2 ]] || die "usage: 404-probe-install domains add <root-domain>"; require_https_suffix_mode; run_domain_command add "$2" ;;
    remove) [[ $# -eq 2 ]] || die "usage: 404-probe-install domains remove <root-domain>"; run_domain_command remove "$2" ;;
    disable) [[ $# -eq 1 ]] || die "usage: 404-probe-install domains disable"; domains_disable ;;
    *) die "usage: 404-probe-install domains [list|add <root-domain>|remove <root-domain>|disable]" ;;
  esac
}
selector_order() {
  [[ $# -eq 1 ]] || die "usage: 404-probe-install selector-order <sing-box-config.json>"
  local config="$1" size owner permissions
  [[ -d "${CONFIG_DIRECTORY}" && ! -L "${CONFIG_DIRECTORY}" \
    && "$(stat -c '%U:%G:%a' "${CONFIG_DIRECTORY}")" == "root:${SERVICE_USER}:750" ]] \
    || die "selector metadata directory must be root:${SERVICE_USER} mode 0750"
  if [[ -e "${SELECTOR_ORDER_FILE}" || -L "${SELECTOR_ORDER_FILE}" ]]; then
    [[ -f "${SELECTOR_ORDER_FILE}" && ! -L "${SELECTOR_ORDER_FILE}" \
      && "$(stat -c '%U:%G:%a' "${SELECTOR_ORDER_FILE}")" == "root:${SERVICE_USER}:640" ]] \
      || die "existing selector order metadata is unsafe"
  fi
  [[ "${config}" == /* && -f "${config}" && ! -L "${config}" ]] \
    || die "sing-box config must be an absolute regular non-symlink file"
  size="$(stat -c '%s' "${config}")"
  owner="$(stat -c '%U' "${config}")"
  permissions="$(stat -c '%a' "${config}")"
  [[ "${size}" =~ ^[0-9]+$ && "${size}" -gt 0 && "${size}" -le 8388608 ]] \
    || die "sing-box config must be non-empty and no larger than 8 MiB"
  [[ "${owner}" == root && "${permissions}" =~ ^[0-7]{3,4}$ ]] \
    || die "sing-box config must be root-owned with ordinary file permissions"
  (( (8#${permissions} & 022) == 0 )) || die "sing-box config must not be group- or world-writable"
  [[ -x "${AGENT_BINARY}" && -f "$(business_unit agent)" && ! -L "$(business_unit agent)" ]] \
    || die "a safe local 404-probe Agent installation was not found"
  if [[ "${INSTALL_INIT:-systemd}" == openrc ]]; then openrc_validate_agent_install; fi
  "${AGENT_BINARY}" selector-order extract --config "${config}" --output "${SELECTOR_ORDER_FILE}" \
    || die "could not extract selector order; only standard JSON with a top-level outbounds array is supported"
  [[ -f "${SELECTOR_ORDER_FILE}" && ! -L "${SELECTOR_ORDER_FILE}" ]] \
    || die "selector order extractor did not create a regular file"
  chown -h root:"${SERVICE_USER}" "${SELECTOR_ORDER_FILE}"
  chmod 0640 "${SELECTOR_ORDER_FILE}"
  [[ "$(stat -c '%U:%G:%a' "${SELECTOR_ORDER_FILE}")" == "root:${SERVICE_USER}:640" ]] \
    || die "selector order metadata ownership or mode is unsafe"
  runuser -u "${SERVICE_USER}" -- test -r "${SELECTOR_ORDER_FILE}" \
    || die "Agent service account cannot read selector order metadata"
  if runuser -u "${SERVICE_USER}" -- test -w "${CONFIG_DIRECTORY}" \
    || runuser -u "${SERVICE_USER}" -- test -w "${SELECTOR_ORDER_FILE}"; then
    die "Agent service account can modify selector order metadata"
  fi
  printf 'Selector order metadata refreshed. The Agent will use it on its next discovery interval.\n'
}
confirm_uninstall() {
  local role="$1" confirmation="${2:-}" typed
  [[ -z "${confirmation}" || "${confirmation}" == "--confirm-delete-data" ]] \
    || die "unknown uninstall confirmation option: ${confirmation}"
  if [[ "${confirmation}" == "--confirm-delete-data" ]]; then return; fi
  [[ -r /dev/tty && -w /dev/tty ]] \
    || die "uninstall deletes all ${role} data; rerun with --confirm-delete-data for non-interactive use"
  printf 'This permanently deletes all 404-probe %s data. Type DELETE 404-probe %s: ' "${role}" "${role}" >/dev/tty
  IFS= read -r typed </dev/tty
  [[ "${typed}" == "DELETE 404-probe ${role}" ]] || die "uninstall confirmation did not match; nothing was removed"
}
remove_owned_tree() {
  local path="$1"
	validate_owned_tree "${path}"
  [[ ! -d "${path}" ]] || rm -rf -- "${path}"
}
validate_owned_tree() {
  local path="$1" component="" part owner
  local -a parts=()
  [[ "${path}" == /* && "${path}" != "/" ]] || die "managed directory path is unsafe: ${path}"
  IFS=/ read -r -a parts <<<"${path#/}"
  for part in "${parts[@]}"; do
    [[ -n "${part}" && "${part}" != "." && "${part}" != ".." ]] || die "managed directory path is unsafe: ${path}"
    component="${component}/${part}"
    [[ ! -L "${component}" ]] || die "refusing to traverse symlinked managed path: ${component}"
  done
  [[ ! -e "${path}" || -d "${path}" ]] || die "managed directory path is not a directory: ${path}"
  if [[ -d "${path}" ]]; then
    mountpoint -q -- "${path}" && die "refusing to remove mounted managed directory: ${path}"
    owner="$(stat -c '%U' -- "${path}")"
    [[ "${owner}" == root || "${owner}" == "${SERVICE_USER}" ]] || die "managed directory has unexpected owner: ${path}"
  fi
}
preflight_uninstall_trees() {
  local role="$1" path
	for path in "${CONFIG_DIRECTORY}" "${STATE_DIRECTORY}"; do validate_owned_tree "${path}"; done
  if [[ "${role}" == agent ]]; then
    for path in "${AGENT_UPDATER_STATE}" "${AGENT_REMOVAL_STATE_DIRECTORY}" "${SECURITY_STATE_DIRECTORY}" /run/404-probe; do validate_owned_tree "${path}"; done
  else
    for path in "${SERVER_UPGRADE_DIRECTORY}" "${SERVER_UPGRADE_LOCK_DIRECTORY}" "${STATE_DIRECTORY}/restore-staging"; do validate_owned_tree "${path}"; done
    if [[ "${2:-}" == "--confirm-delete-data" ]]; then validate_owned_tree "${SERVER_BACKUP_RECOVERY_DIRECTORY}"; fi
  fi
}
remove_update_check_cache() {
  local path
  for path in "${STATE_DIRECTORY}/update-check.json" "${STATE_DIRECTORY}"/.update-check-*.tmp; do
    if [[ -L "${path}" || -f "${path}" ]]; then rm -f -- "${path}"; fi
  done
}
remove_disk_probe_file() {
  local path="${STATE_DIRECTORY}/.disk-probe"
  if [[ -L "${path}" || -f "${path}" ]]; then rm -f -- "${path}"; fi
}

uninstall() {
  if [[ "${1:-}" == local-agent || ( "${1:-}" == agent && ! -e "${AGENT_UNIT}" && -e "${LOCAL_AGENT_UNIT}" ) ]]; then shift; uninstall_local_agent "$@"; return; fi
  [[ $# -ge 1 && $# -le 2 && ( "$1" == "server" || "$1" == "agent" ) ]] \
    || die "usage: 404-probe-install uninstall <server|agent> [--confirm-delete-data]"
  [[ ! -e "${HA_CONFIG_FILE:-}" ]] || die "这台机器开着主备，没有卸载。先运行 404-probe-install ha leave，再卸载"
  if [[ "${INSTALL_INIT:-systemd}" == openrc ]]; then openrc_uninstall "$@"; return; fi
  local role="$1" unit="404-probe-$1.service" unit_path binary_path removal_pending=0
  confirm_uninstall "${role}" "${2:-}"
  validate_removable_service_user
	preflight_uninstall_trees "${role}" "${2:-}"
  if [[ "${role}" == agent && ( -e "${AGENT_REMOVAL_REQUEST_FILE}" || -L "${AGENT_REMOVAL_REQUEST_FILE}" ) ]]; then
    [[ -d "${AGENT_REMOVAL_STATE_DIRECTORY}" && ! -L "${AGENT_REMOVAL_STATE_DIRECTORY}" \
      && "$(stat -c '%U:%G:%a' "${AGENT_REMOVAL_STATE_DIRECTORY}")" == "root:root:700" \
      && -f "${AGENT_REMOVAL_REQUEST_FILE}" && ! -L "${AGENT_REMOVAL_REQUEST_FILE}" \
      && "$(stat -c '%U:%G:%a' "${AGENT_REMOVAL_REQUEST_FILE}")" == "root:root:600" ]] \
      || die "Agent removal receipt state is unsafe; nothing was removed"
    removal_pending=1
  fi
  if [[ "${role}" == "server" ]]; then
    unit_path="${SERVER_UNIT}"; binary_path="${SERVER_BINARY}"
    local restore_path="${SERVER_UNIT%/*}/404-probe-server-restore.path"
    local restore_service="${SERVER_UNIT%/*}/404-probe-server-restore.service"
    if [[ -e "${restore_path}" || -L "${restore_path}" || -e "${restore_service}" || -L "${restore_service}" ]]; then
      systemctl stop 404-probe-server-restore.path || die "could not stop the Server restore watcher"
      case "$(systemctl show -p ActiveState --value 404-probe-server-restore.service)" in
        inactive|failed) ;;
        *)
          systemctl start 404-probe-server-restore.path || true
          die "Server restore helper is busy; retry uninstall after it finishes"
          ;;
      esac
      systemctl disable 404-probe-server-restore.path || die "could not disable the Server restore watcher"
      rm -f -- "${restore_path}" "${restore_service}"
    fi
  else
    unit_path="${AGENT_UNIT}"; binary_path="${AGENT_BINARY}"
  fi
	if [[ "${role}" == "agent" ]]; then
	  if (( removal_pending == 0 )); then
	    if systemctl is-active --quiet "${AGENT_REMOVAL_WORKER_UNIT##*/}" \
	      || systemctl is-active --quiet "${AGENT_REMOVAL_FINALIZER_UNIT##*/}"; then
	      die "Agent removal executor is active without a receipt request; run recover-agent-removal first"
	    fi
	    systemctl disable "${AGENT_REMOVAL_WORKER_UNIT##*/}" "${AGENT_REMOVAL_FINALIZER_UNIT##*/}" >/dev/null 2>&1 || true
	  fi
	  systemctl stop 404-probe-security-collect.timer 404-probe-security-collect.service >/dev/null 2>&1 || true
	  systemctl disable 404-probe-security-collect.timer >/dev/null 2>&1 || true
	  if systemctl is-active --quiet 404-probe-agent-updater.service; then
	    systemctl stop 404-probe-agent-updater.service || die "could not stop Agent updater; nothing was removed"
	  fi
	  systemctl disable 404-probe-agent-updater.service >/dev/null 2>&1 || true
	fi
  if systemctl is-active --quiet "${unit}"; then
    systemctl stop "${unit}" || die "could not stop ${unit}; nothing was removed"
  fi
  systemctl disable "${unit}" >/dev/null 2>&1 || true
  if systemctl is-active --quiet "${unit}"; then
    die "${unit} is still active; nothing was removed"
  fi
  if [[ "${role}" == agent ]]; then uninstall_root_collector "${ROOT_COLLECTOR_STATE}" "${SERVICE_USER}"; fi
  rm -f -- "${unit_path}"
  rm -f -- "${binary_path}"
  if [[ "${role}" == "agent" ]]; then
    rm -f -- "${STATE_DIRECTORY}/root-collector-request.json" "${STATE_DIRECTORY}/benchmark.json"
    remove_benchmark_temporary_files "${STATE_DIRECTORY}"
    rm -f -- "${CONFIG_DIRECTORY}/agent.env" "${CONFIG_DIRECTORY}/sandbox.conf" \
      "${STATE_DIRECTORY}/agent.epoch" "${STATE_DIRECTORY}/agent.epoch.lock" "${STATE_DIRECTORY}/agent.security-acks.json" "${SELECTOR_ORDER_FILE}" \
	  "${AGENT_UPDATER_UNIT}" "${AGENT_UPDATER_SOCKET}" \
	  "${SECURITY_SERVICE_UNIT}" "${SECURITY_TIMER_UNIT}" \
	  "/usr/local/bin/.404-probe-agent.bootstrap" "/usr/local/bin/.404-probe-agent.candidate" "/usr/local/bin/.404-probe-agent.previous"
	if (( removal_pending == 0 )); then
	  systemctl disable "${AGENT_REMOVAL_WORKER_UNIT##*/}" "${AGENT_REMOVAL_FINALIZER_UNIT##*/}" >/dev/null 2>&1 || true
	  rm -f -- "${AGENT_REMOVAL_WORKER_UNIT}" "${AGENT_REMOVAL_FINALIZER_UNIT}" "${AGENT_REMOVAL_WORKER_BINARY}"
	  remove_owned_tree "${AGENT_UPDATER_STATE}"
	fi
	remove_owned_tree "${SECURITY_STATE_DIRECTORY}"
	remove_owned_tree /run/404-probe
    remove_disk_probe_file
  else
    rm -f -- "${CONFIG_DIRECTORY}/server.env" "${CONFIG_DIRECTORY}/control.token" "${CONFIG_DIRECTORY}/web-password.hash" \
      "${SERVER_DATABASE}" "${SERVER_DATABASE}-wal" "${SERVER_DATABASE}-shm" \
      /usr/local/bin/.404-probe-server.candidate /usr/local/bin/.404-probe-server.previous \
      /usr/local/sbin/404-probe-install.candidate
    rm -f -- "${STATE_DIRECTORY}/restore-result.json" "${STATE_DIRECTORY}/restore-outcome.json"
    remove_owned_tree "${STATE_DIRECTORY}/restore-staging"
    remove_update_check_cache
    remove_owned_tree "${SERVER_UPGRADE_DIRECTORY}"
    remove_owned_tree "${SERVER_UPGRADE_LOCK_DIRECTORY}"
    if [[ "${2:-}" == "--confirm-delete-data" ]]; then remove_owned_tree "${SERVER_BACKUP_RECOVERY_DIRECTORY}"; fi
    remove_nearby_leftovers
  fi
  rmdir --ignore-fail-on-non-empty "${CONFIG_DIRECTORY}" "${STATE_DIRECTORY}" 2>/dev/null || true
  systemctl daemon-reload
    if ! server_residue_exists && [[ ! -e "${AGENT_UNIT}" && ! -d "${CONFIG_DIRECTORY}" && ! -d "${STATE_DIRECTORY}" \
      && ! -d "${AGENT_UPDATER_STATE}" && ! -d "${SECURITY_STATE_DIRECTORY}" ]]; then
      remove_service_account_for_uninstall
  fi
	if [[ ! -e "${SERVER_UNIT}" && ! -e "${AGENT_UNIT}" && ! -e "${LOCAL_AGENT_UNIT}" ]] && (( removal_pending == 0 )); then
	  rm -f -- /usr/local/sbin/404-probe-install
	fi
  printf 'Uninstalled %s and removed its managed data. Re-running the official version-pinned uninstall is safe.\n' "${role}"
  printf 'Preserved systemd journal history and any unrecognized files.\n'
}
setup_security() {
  [[ $# -eq 0 ]] || die "usage: 404-probe-install setup-security"
  [[ -f "${AGENT_BINARY}" && ! -L "${AGENT_BINARY}" && -f "${AGENT_UNIT}" && ! -L "${AGENT_UNIT}" ]] \
    || die "a safe existing Agent installation was not found"
  [[ -f "${CONFIG_DIRECTORY}/agent.env" && ! -L "${CONFIG_DIRECTORY}/agent.env" ]] \
    || die "a safe existing Agent environment was not found"
  [[ -f "${SECURITY_SERVICE_UNIT}" && ! -L "${SECURITY_SERVICE_UNIT}" && -f "${SECURITY_TIMER_UNIT}" && ! -L "${SECURITY_TIMER_UNIT}" ]] \
    || die "Security units are not installed; rerun the version-pinned V0.9 install.sh setup-security command"
  grep -Fxq "PROBE_404_SECURITY_EXPORT=${SECURITY_EXPORT_DIRECTORY}" "${CONFIG_DIRECTORY}/agent.env" \
    && grep -Fxq "PROBE_404_SECURITY_ACKS=${STATE_DIRECTORY}/agent.security-acks.json" "${CONFIG_DIRECTORY}/agent.env" \
    && grep -Fxq "ReadOnlyPaths=-${SECURITY_EXPORT_DIRECTORY}" "${AGENT_UNIT}" \
    || die "Security configuration is incomplete; rerun the version-pinned V0.9 install.sh setup-security command"
  local agent_was_active=0
  systemctl is-active --quiet 404-probe-agent.service && agent_was_active=1
  systemctl daemon-reload
  systemctl start 404-probe-security-collect.service
  [[ -f "${SECURITY_EXPORT_DIRECTORY}/current.json" && ! -L "${SECURITY_EXPORT_DIRECTORY}/current.json" ]] \
    || die "security collector did not create its aggregate export"
  runuser -u "${SERVICE_USER}" -- test -r "${SECURITY_EXPORT_DIRECTORY}/current.json" \
    || die "Agent service account cannot read the security aggregate export"
  if runuser -u "${SERVICE_USER}" -- test -w "${SECURITY_EXPORT_DIRECTORY}/current.json"; then
    die "Agent service account can write the security aggregate export"
  fi
  systemctl enable --now 404-probe-security-collect.timer
  # The collector works now: an earlier "unavailable" marker must not keep the Agent reporting it.
  rm -f -- "${SECURITY_EXPORT_DIRECTORY}/collector-unavailable"
  (( agent_was_active == 0 )) || systemctl restart 404-probe-agent.service
  printf '404-probe local security audit is enabled.\n'
}

ha_restart_for_password() {
  printf '正在重启 Server 让新密码生效，面板会停几秒。\n'
  # The daemon may act while the unit is down, so the result is what counts.
  systemctl restart 404-probe-server.service || true
  local try
  for ((try = 0; try < ${HA_RESTART_WAIT_SECONDS:-90}; try++)); do
    if systemctl is-active --quiet 404-probe-server.service && systemctl is-active --quiet cloudflared.service; then
      printf '新密码已经生效，所有网页登录已退出。一分钟内同步到备机。\n'
      return
    fi
    sleep 1
  done
  die "密码文件已换好，但面板还没有恢复。用 404-probe-install ha status 查看原因；Server 启动后新密码生效"
}

reset_web_password() (
  set +ax
  [[ $# -eq 1 && "$1" == reset ]] || die "usage: 404-probe-install web-password reset"
  ha_require_on_duty
  local hash_file="${CONFIG_DIRECTORY}/web-password.hash" hash
  [[ -f "${SERVER_BINARY}" && ! -L "${SERVER_BINARY}" \
    && "$(stat -c '%U:%G:%a' "${SERVER_BINARY}")" == 'root:root:755' \
    && -d "${CONFIG_DIRECTORY}" && ! -L "${CONFIG_DIRECTORY}" \
    && "$(stat -c '%U:%G:%a' "${CONFIG_DIRECTORY}")" == "root:${SERVICE_USER}:750" \
    && -f "${hash_file}" && ! -L "${hash_file}" ]] || die "a safe existing Server installation was not found"
  command -v runuser >/dev/null || die "runuser is required"
  acquire_server_operation_lock
  [[ ! -e "${SERVER_UPGRADE_DIRECTORY}/pending" ]] || die "recover the pending Server upgrade before resetting the Web password"
  runuser -u "${SERVICE_USER}" -- test -f "${SERVER_DATABASE}" \
    && runuser -u "${SERVICE_USER}" -- test ! -L "${SERVER_DATABASE}" \
    || die "a safe existing Server database was not found"
  hash="$(obtain_web_password_hash)" || die "Web password setup failed"
  write_private_file "${hash_file}" "${hash}" || die "could not replace the Web password hash file"
  unset hash
  # The running HA Server owns the database, so it reads the new file at start.
  if ha_mode; then ha_restart_for_password; return; fi
  if ! runuser -u "${SERVICE_USER}" -- "${SERVER_BINARY}" web-credential adopt --db "${SERVER_DATABASE}" --hash-file "${hash_file}"; then
    die "password file replaced, but the running Server could not adopt it; restart 404-probe-server.service to apply it"
  fi
  printf 'Web administrator password reset. All existing Web sessions have been signed out.\n'
)

reject_deferred_command_on_host "${1:-}"
require_root
case "${1:-}" in setup-security|web-password|finalize-agent-removal-account|recover-agent-removal) reject_openrc_deferred "${1}" ;; esac
case "${1:-}" in
  -h|--help|help) usage ;;
  enroll) shift; enroll "$@" ;;
  oneclick-token) shift; oneclick_token "$@" ;;
  domains) shift; domains "$@" ;;
  web-password) shift; reset_web_password "$@" ;;
  ha) shift; ha_command "$@" ;;
  internal-standby-server) shift; internal_standby_server "$@" ;;
  internal-remove-standby-server) shift; internal_remove_standby_server "$@" ;;
  internal-ha-local-agent) ha_local_agent ;;
  internal-nearby-account) shift; nearby_account "$@" ;;
  internal-local-agent-loopback) local_agent_loopback ;;
  backup-now)
    [[ $# -eq 1 ]] || die "usage: 404-probe-install backup-now"
    ha_require_on_duty
    exec runuser -u "${SERVICE_USER}" -- "${SERVER_BINARY}" database backup-now --db "${SERVER_DATABASE}" --config "${CONFIG_DIRECTORY}"
    ;;
  database)
    shift
    case "${1:-}" in
      verify) shift; exec runuser -u "${SERVICE_USER}" -- "${SERVER_BINARY}" database verify "$@" --db "${SERVER_DATABASE}" ;;
      restore-backup) shift; exec "${SERVER_BINARY}" database restore-backup "$@" --installed-init "${INSTALL_INIT}" ;;
      *) usage >&2; exit 2 ;;
    esac
    ;;
  selector-order) shift; selector_order "$@" ;;
  setup-security) shift; setup_security "$@" ;;
  setup-local-agent) shift; setup_local_agent "$@" ;;
  setup-root-collector) shift; setup_root_collector "$@" ;;
  uninstall) shift; uninstall "$@" ;;
  finalize-agent-removal-account) shift; finalize_agent_removal_account "$@" ;;
  recover-agent-removal) shift; recover_agent_removal "$@" ;;
  *) usage >&2; exit 2 ;;
esac
HELPER
}

install_local_helper() (
  local temporary_file
  temporary_file="$(mktemp)"
  trap 'rm -f -- "${temporary_file}"' EXIT
  render_local_helper >"${temporary_file}"
  chmod 0600 "${temporary_file}"
  bash -n "${temporary_file}" || die "generated installer helper failed its shell syntax check"
  if [[ -e "${INSTALL_HELPER}" ]]; then
    [[ -f "${INSTALL_HELPER}" && ! -L "${INSTALL_HELPER}" ]] \
      || die "existing ${INSTALL_HELPER} is not a regular non-symlink file"
    [[ "$(stat -c '%U:%G:%a' "${INSTALL_HELPER}")" == "root:root:755" ]] \
      || die "existing ${INSTALL_HELPER} must be root:root mode 0755"
    cmp --silent "${temporary_file}" "${INSTALL_HELPER}" \
      || die "existing ${INSTALL_HELPER} does not match this reviewed installer"
    return
  fi
  install -m 0755 "${temporary_file}" "${INSTALL_HELPER}"
)

write_private_file() (
  local path="$1"
  local value="$2"
  local temporary_file
  temporary_file="$(mktemp "${CONFIG_DIRECTORY}/.404-probe.XXXXXX")" || exit 1
  trap 'rm -f -- "${temporary_file}"' EXIT
  chmod 0600 "${temporary_file}" || exit 1
  printf '%s\n' "${value}" >"${temporary_file}" || exit 1
  if [[ "${INSTALL_INIT:-systemd}" == openrc && "${path}" != "${CONFIG_DIRECTORY}/control.token" && "${path}" != "${CONFIG_DIRECTORY}/web-password.hash" ]]; then
    chown "root:${SERVICE_USER}" "${temporary_file}" || exit 1
    chmod 0640 "${temporary_file}" || exit 1
  else
    chown "${SERVICE_USER}:${SERVICE_USER}" "${temporary_file}" || exit 1
    chmod 0400 "${temporary_file}" || exit 1
  fi
  mv -f -- "${temporary_file}" "${path}"
)

generate_token() {
  head -c 32 /dev/urandom | base64 | tr '+/' '-_' | tr -d '=\n'
}

run_web_password_hasher() { "${SERVER_BINARY}" web password-hash; }
tty_write() { printf '%s' "$1" >/dev/tty; }
tty_read() { IFS= read -r "$1" </dev/tty; }
tty_read_secret() { IFS= read -r -s "$1" </dev/tty; }

# Number of characters (Unicode code points) of a UTF-8 string, whatever the locale: it counts the bytes
# that are not continuation bytes. (${#var} counts bytes in the C locale, which would let a short
# multi-byte password through to the hasher.)
utf8_length() { printf '%s' "$1" | LC_ALL=C tr -d '\200-\277' | wc -c | tr -d ' \n'; }

# Validate UTF-8 with Bash builtins only. The first continuation-byte bounds reject
# overlong encodings, surrogate code points and values above U+10FFFF.
utf8_valid() {
  local LC_ALL=C value="$1" index=0 byte remaining=0 minimum=128 maximum=191
  while (( index < ${#value} )); do
    printf -v byte '%d' "'${value:index:1}"
    index=$((index + 1))
    if (( remaining > 0 )); then
      (( byte >= minimum && byte <= maximum )) || return 1
      remaining=$((remaining - 1))
      minimum=128; maximum=191
    elif (( byte <= 127 )); then
      :
    elif (( byte >= 194 && byte <= 223 )); then
      remaining=1
    elif (( byte >= 224 && byte <= 239 )); then
      remaining=2
      if (( byte == 224 )); then minimum=160
      elif (( byte == 237 )); then maximum=159; fi
    elif (( byte >= 240 && byte <= 244 )); then
      remaining=3
      if (( byte == 240 )); then minimum=144
      elif (( byte == 244 )); then maximum=143; fi
    else
      return 1
    fi
  done
  (( remaining == 0 ))
}

# Prints the Argon2id hash for the Web administrator password. The password only ever travels on
# the hasher's stdin (never an argument or environment variable) and is never written to a file.
obtain_web_password_hash() {
  local choice hash attempt acknowledge
  local +x password confirmation
  tty_write $'Web administrator password:\n  [1] Generate a random password (default)\n  [2] Enter my own (at least 12 characters)\nChoice [1]: '
  tty_read choice
  choice="${choice:-1}"
  case "${choice}" in
    1)
      password="$(generate_token)"
      [[ "${#password}" -eq 43 ]] || die "could not generate the Web administrator password"
      hash="$(printf '%s' "${password}" | run_web_password_hasher)" || die "Web password setup failed"
      tty_write $'\nYour administrator password (shown only once, save it now; it cannot be shown again):\n\n  '"${password}"$'\n\nPress Enter after you have saved it. '
      tty_read acknowledge
      tty_write $'\n'
      ;;
    2)
      hash=""
      for attempt in 1 2 3; do
        tty_write 'Password: '
        tty_read_secret password
        tty_write $'\n'
        if ! utf8_valid "${password}"; then
          tty_write $'The password must be valid UTF-8. Please enter it again. (密码必须是有效的 UTF-8，请重新输入。)\n'
          continue
        fi
        if (( $(utf8_length "${password}") < 12 )); then
          tty_write $'The password must be at least 12 characters.\n'
          continue
        fi
        tty_write 'Confirm password: '
        tty_read_secret confirmation
        tty_write $'\n'
        if ! utf8_valid "${confirmation}"; then
          tty_write $'The password must be valid UTF-8. Please enter it again. (密码必须是有效的 UTF-8，请重新输入。)\n'
          continue
        fi
        if [[ "${password}" != "${confirmation}" ]]; then
          tty_write $'The passwords do not match.\n'
          continue
        fi
        if ! hash="$(printf '%s' "${password}" | run_web_password_hasher)"; then
          tty_write $'The password must be at most 1024 bytes and contain no control characters.\n'
          continue
        fi
        break
      done
      [[ -n "${hash}" ]] || die "Web password setup failed: no valid password was entered"
      ;;
    *) die "Choose 1 or 2 for the Web administrator password" ;;
  esac
  unset password confirmation
  [[ -n "${hash}" ]] || die "Web password setup returned an empty hash"
  printf '%s\n' "${hash}"
}

prompt_web_origin() {
  local value
  printf 'Web public origin [http://127.0.0.1:8080]: ' >/dev/tty
  IFS= read -r value </dev/tty
  value="${value:-http://127.0.0.1:8080}"
  if [[ "${value}" == "http://127.0.0.1:8080" ]]; then
    printf '%s\n' "${value}"
    return
  fi
  [[ "${value}" =~ ^https://(\[[0-9A-Fa-f:]+\]|[A-Za-z0-9._-]+)(:[0-9]{1,5})?$ ]] \
    || die "Web origin must be an HTTPS origin without credentials, path, query, or fragment (or the loopback default)"
  printf '%s\n' "${value}"
}

prompt_web_domain_suffixes() {
  local value
  printf 'Allowed root domain suffixes, comma-separated [exact origin only]: ' >/dev/tty
  IFS= read -r value </dev/tty
  [[ -z "${value}" || "${value}" =~ ^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+(,[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+)*$ ]] \
    || die "Domain suffixes must be comma-separated ASCII root domains without spaces, scheme, port, or path"
  printf '%s\n' "${value}"
}

show_service_diagnostics() {
  local unit="$1"
  systemctl --no-pager --full status "${unit}" || true
  if command -v journalctl >/dev/null 2>&1; then
    journalctl --no-pager -u "${unit}" -n 50 || true
  fi
}

wait_for_service() {
  local unit="$1"
  if [[ "${INSTALL_INIT:-systemd}" == openrc ]]; then openrc_wait "${unit#404-probe-}"; return; fi
  local attempts=20
  local service_state
  while (( attempts > 0 )); do
    service_state="$(systemctl is-active "${unit}" 2>/dev/null || true)"
    if [[ "${service_state}" == "active" ]]; then
      return
    fi
    case "${service_state}" in
      activating|reloading) ;;
      *)
        show_service_diagnostics "${unit}"
        die "${unit} entered terminal state ${service_state:-unknown}"
        ;;
    esac
    attempts=$((attempts - 1))
    if (( attempts > 0 )); then
      sleep 1
    fi
  done
  show_service_diagnostics "${unit}"
  die "${unit} did not become active"
}

wait_for_server_readiness() {
  local unit="$1"
  local origin="${2:-http://127.0.0.1:8080}"
  local attempts=20
  local service_state status_code
  if [[ "${INSTALL_INIT:-systemd}" == openrc ]]; then
    openrc_wait server
    while (( attempts > 0 )); do
      [[ -n "$(openrc_business_pids server)" ]] || die "Server exited before HTTP readiness"
      status_code="$(curl --silent --output /dev/null --write-out '%{http_code}' --connect-timeout 1 --max-time 1 --request POST "${origin}/api/v1/agent/jobs/claim" || true)"
      case "${status_code}" in 401) return ;; ""|000) ;; *) die "Server HTTP verification failed (expected HTTP 401, received ${status_code})" ;; esac
      attempts=$((attempts-1)); (( attempts == 0 )) || sleep 0.5
    done
    die "Server application readiness timed out"
  fi
  while (( attempts > 0 )); do
    service_state="$(systemctl is-active "${unit}" 2>/dev/null || true)"
    case "${service_state}" in
      active|activating|reloading) ;;
      *)
        show_service_diagnostics "${unit}"
        die "${unit} entered terminal state ${service_state:-unknown} before application readiness"
        ;;
    esac

    status_code="$(curl --silent --output /dev/null --write-out '%{http_code}' --connect-timeout 1 --max-time 1 --request POST \
      "${origin}/api/v1/agent/jobs/claim" || true)"
    case "${status_code}" in
      401) return ;;
      ""|000) ;;
      *)
        show_service_diagnostics "${unit}"
        die "Server HTTP verification failed (expected HTTP 401, received ${status_code})"
        ;;
    esac

    attempts=$((attempts - 1))
    if (( attempts > 0 )); then
      sleep 0.5
    fi
  done
  show_service_diagnostics "${unit}"
  die "Server application readiness timed out (expected HTTP 401)"
}

server_residue_exists() {
  # An update-check cache left by an older uninstall does not indicate an installation.
  openrc_role_residue server && return 0
  local path
  for path in "${SERVER_UNIT}" "${SERVER_BINARY}" "${SERVER_DATABASE}" "${SERVER_DATABASE}-wal" "${SERVER_DATABASE}-shm" \
    "${CONFIG_DIRECTORY}/server.env" "${CONFIG_DIRECTORY}/control.token" "${CONFIG_DIRECTORY}/web-password.hash" \
    "${SERVER_UPGRADE_DIRECTORY}" "${SERVER_UPGRADE_CANDIDATE}" "/usr/local/bin/.404-probe-server.previous" \
    "${SERVER_UPGRADE_HELPER_CANDIDATE}" "${SERVER_UPGRADE_LOCK_DIRECTORY}" "${SERVER_UPGRADE_LOCK}"; do
    [[ ! -e "${path}" && ! -L "${path}" ]] || return 0
  done
  return 1
}

agent_residue_exists() {
  openrc_role_residue agent && return 0
  local path
  for path in "${AGENT_UNIT}" "${AGENT_BINARY}" "${CONFIG_DIRECTORY}/agent.env" "${STATE_DIRECTORY}/agent.epoch" \
    "${STATE_DIRECTORY}/agent.epoch.lock" "${STATE_DIRECTORY}/agent.security-acks.json" "${SELECTOR_ORDER_FILE}" \
    "${AGENT_UPDATER_UNIT}" "${AGENT_UPDATER_STATE}" "${AGENT_UPDATER_SOCKET}" "${AGENT_REMOVAL_WORKER_UNIT}" \
    "${AGENT_REMOVAL_FINALIZER_UNIT}" \
    "${AGENT_REMOVAL_WORKER_BINARY}" "${SECURITY_SERVICE_UNIT}" \
    "${SECURITY_TIMER_UNIT}" "${SECURITY_STATE_DIRECTORY}" /usr/local/bin/.404-probe-agent.bootstrap \
    /usr/local/bin/.404-probe-agent.candidate /usr/local/bin/.404-probe-agent.previous; do
    [[ ! -e "${path}" && ! -L "${path}" ]] || return 0
  done
  return 1
}

install_server_restore_units() (
  local unit_dir="${SERVER_UNIT%/*}" temporary
  temporary="$(mktemp -d "${unit_dir}/.404-probe-restore.XXXXXXXX")" || return 1
  trap 'rm -rf -- "${temporary}"' EXIT
  cat >"${temporary}/404-probe-server-restore.path" <<EOF || return 1
[Unit]
Description=Watch for a verified 404-probe Server restore

[Path]
PathExists=${STATE_DIRECTORY}/restore-staging/request.json

[Install]
WantedBy=multi-user.target
EOF
  cat >"${temporary}/404-probe-server-restore.service" <<EOF || return 1
[Unit]
Description=Apply a verified 404-probe Server restore

[Service]
Type=oneshot
User=root
UMask=0077
ExecStartPre=/bin/sleep 3
ExecStart=${SERVER_BINARY} database restore-staged
TimeoutStartSec=2h
TimeoutStopSec=35min
EOF
  chmod 0644 "${temporary}/404-probe-server-restore.path" "${temporary}/404-probe-server-restore.service" || return 1
  mv -fT -- "${temporary}/404-probe-server-restore.service" "${unit_dir}/404-probe-server-restore.service" || return 1
  mv -fT -- "${temporary}/404-probe-server-restore.path" "${unit_dir}/404-probe-server-restore.path" || return 1
  systemctl daemon-reload || return 1
  [[ "${1:-}" == --disabled ]] || systemctl enable --now 404-probe-server-restore.path
)

render_server_unit() {
  local listen="$1" insecure_option="$2"
  cat <<EOF
[Unit]
Description=404-probe Server
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=${SERVICE_USER}
Group=${SERVICE_USER}
EnvironmentFile=${CONFIG_DIRECTORY}/server.env
UMask=0077
ExecStart=${SERVER_BINARY} serve --listen ${listen} --db ${SERVER_DATABASE} --offline-timeout 30s --control-token-file ${CONFIG_DIRECTORY}/control.token --web-password-hash-file ${CONFIG_DIRECTORY}/web-password.hash --web-public-origin \${PROBE_404_WEB_PUBLIC_ORIGIN}${insecure_option}
Restart=on-failure
RestartSec=5s
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictSUIDSGID=true
LockPersonality=true
MemoryDenyWriteExecute=true
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6
ReadWritePaths=${STATE_DIRECTORY}

[Install]
WantedBy=multi-user.target
EOF
}

# The standby's Server is installed but stays stopped; only the HA daemon starts it.
internal_standby_server() {
  [[ $# -eq 3 && "$1" =~ ^127\.0\.0\.1:[0-9]+$ && "$2" =~ ^https://[A-Za-z0-9._:-]+$ && -f "$3" ]] \
    || die "usage: 404-probe-install internal-standby-server LISTEN ORIGIN BINARY"
  [[ ! -e "${SERVER_UNIT}" && ! -e "${SERVER_DATABASE}" && ! -e "${CONFIG_DIRECTORY}/server.env" ]] \
    || die "a Server installation or its data already exists"
  create_service_user
  prepare_directories
  [[ "$3" -ef "${SERVER_BINARY}" ]] || install -m 0755 -- "$3" "${SERVER_BINARY}"
  [[ "$0" -ef "${INSTALL_HELPER}" ]] || install -m 0755 -- "$0" "${INSTALL_HELPER}"
  write_private_file "${CONFIG_DIRECTORY}/server.env" "PROBE_404_WEB_PUBLIC_ORIGIN=$2"
  render_server_unit "$1" "" >"${SERVER_UNIT}"
  chmod 0644 "${SERVER_UNIT}"
  install_server_restore_units --disabled || die "could not install the Server restore helper"
}

# Removes the standby's program and shared secrets. Data directories stay.
internal_remove_standby_server() {
  [[ $# -eq 0 ]] || die "usage: 404-probe-install internal-remove-standby-server"
  [[ ! -e "${SERVER_DATABASE}" ]] || die "a Server database exists; the Server was not removed"
  local unit_dir="${SERVER_UNIT%/*}"
  if [[ -e "${unit_dir}/404-probe-server-restore.path" ]]; then
    systemctl disable --now 404-probe-server-restore.path || die "could not disable the Server restore watcher"
  fi
  rm -f -- "${unit_dir}/404-probe-server-restore.path" "${unit_dir}/404-probe-server-restore.service" "${SERVER_UNIT}" \
    "${CONFIG_DIRECTORY}/server.env" "${CONFIG_DIRECTORY}/control.token" "${CONFIG_DIRECTORY}/web-password.hash" "${SERVER_BINARY}"
  # Left behind, these would make the next install look like an upgrade. Database
  # backups from upgrades made while this machine was primary are kept.
  rm -rf -- "${SERVER_UPGRADE_DIRECTORY}/ha-previous" "${SERVER_UPGRADE_LOCK_DIRECTORY}"
  if [[ -d "${SERVER_UPGRADE_DIRECTORY}" ]] && ! rmdir -- "${SERVER_UPGRADE_DIRECTORY}" 2>/dev/null; then
    local kept
    kept="/var/lib/404-probe-ha/upgrade-backup.$(date +%s)"
    install -d -m 0700 -o root -g root /var/lib/404-probe-ha
    mv -- "${SERVER_UPGRADE_DIRECTORY}" "${kept}" || die "could not move the old upgrade backups aside"
    printf '以前升级时留下的数据库备份挪到了 %s\n' "${kept}"
  fi
  systemctl daemon-reload
}

# Runs a HA command with a freshly downloaded program that is removed afterwards,
# for a machine that has no Server, or only part of one after an interruption.
# The installed helper replaces this with a copy of itself.
ha_write_helper() { render_local_helper >"$1" && chmod 0755 -- "$1"; }

ha_with_download() (
  temporary="$(mktemp -d "${SERVER_BINARY%/*}/.404-probe-ha.XXXXXXXX")" || die "could not create a temporary directory"
  trap 'rm -rf -- "${temporary}"' EXIT
  download_binary server "${temporary}/404-probe-server"
  ha_write_helper "${temporary}/helper"
  PROBE_404_HA_HELPER="${temporary}/helper" "${temporary}/404-probe-server" ha "$@"
)
ha_join() {
  [[ "${INSTALL_INIT:-systemd}" == systemd ]] || die "主备模式只支持使用 systemd 的 Debian"
  ha_with_download join "$@"
}
ha_command() {
  case "${1:-}" in
    join) shift; ha_join "$@" ;;
    init|join-code|status|takeover|auto|leave|r2-key|forget-standby|nearby)
      # A standby that was leaving may already have lost its program.
      if [[ "$1" == leave && ! -x "${SERVER_BINARY}" ]] && { [[ -e "${HA_CONFIG_FILE}" || -e /var/lib/404-probe-ha/leave.json ]]; }; then
        ha_with_download "$@"
        return
      fi
      [[ -x "${SERVER_BINARY}" ]] || die "这台机器没有安装 Server；加入主备请用 404-probe-install ha join"
      exec "${SERVER_BINARY}" ha "$@"
      ;;
    *) die "usage: 404-probe-install ha init|join|join-code|status|takeover [--force]|auto on|off|leave [--r2-lost]|r2-key|forget-standby|nearby on|status|off" ;;
  esac
}

install_server() {
  ! agent_residue_exists \
    || die "an Agent installation or stale Agent residue exists; run the current official uninstall agent command before switching roles"
  [[ ! -e "${SERVER_UNIT}" ]] || die "Server installation already exists; no files were changed"
  ! openrc_role_residue server || die "OpenRC Server residue exists; refusing to overwrite it"
  [[ ! -e "${CONFIG_DIRECTORY}/server.env" && ! -e "${CONFIG_DIRECTORY}/control.token" && ! -e "${CONFIG_DIRECTORY}/web-password.hash" ]] \
    || die "existing Server configuration was found; refusing to overwrite it"
  [[ ! -e "${SERVER_DATABASE}" ]] || die "existing Server database was found; refusing to alter it"
  [[ ! -e "${SERVER_BINARY}" ]] || die "${SERVER_BINARY} already exists; refusing to overwrite it"

  local web_origin web_suffixes web_origin_host web_password_hash control_token insecure_option suffix suffix_matches_origin=0
  local -a requested_suffixes=()
  web_origin="$(prompt_web_origin)"
  web_suffixes="$(prompt_web_domain_suffixes)"
  if [[ -n "${web_suffixes}" ]]; then
    web_origin_host="${web_origin#*://}"
    web_origin_host="${web_origin_host%%:*}"
    web_origin_host="${web_origin_host,,}"
    IFS=, read -r -a requested_suffixes <<<"${web_suffixes}"
    for suffix in "${requested_suffixes[@]}"; do
      suffix="${suffix,,}"
      [[ "${web_origin_host}" == "${suffix}" || "${web_origin_host}" == *."${suffix}" ]] && suffix_matches_origin=1
    done
    (( suffix_matches_origin != 0 )) || die "At least one domain suffix must contain the configured Web public origin host"
  fi
  note "Next you will set the Web administrator password."

  begin_install_transaction server
  create_service_user
  prepare_directories
  if [[ ! -e "${INSTALL_HELPER}" ]]; then
    track_install_path "${INSTALL_HELPER}"
  fi
  install_local_helper
  track_install_path "${SERVER_BINARY}"
  download_binary server "${SERVER_BINARY}"
  if [[ -n "${web_suffixes}" ]]; then
    track_install_path "${SERVER_DATABASE}"
    track_install_path "${SERVER_DATABASE}-wal"
    track_install_path "${SERVER_DATABASE}-shm"
    IFS=, read -r -a requested_suffixes <<<"${web_suffixes}"
    for suffix in "${requested_suffixes[@]}"; do
      runuser -u "${SERVICE_USER}" -- "${SERVER_BINARY}" web-domain add --db "${SERVER_DATABASE}" "${suffix}" >/dev/null \
        || die "could not register Web domain suffix ${suffix}"
    done
  fi
  web_password_hash="$(obtain_web_password_hash)" || die "Web password setup failed"
  [[ -n "${web_password_hash}" ]] || die "Web password setup returned an empty hash"
  control_token="$(generate_token)"
  [[ "${#control_token}" -eq 43 ]] || die "could not generate the Control token"

  track_install_path "${CONFIG_DIRECTORY}/control.token"
  write_private_file "${CONFIG_DIRECTORY}/control.token" "${control_token}"
  track_install_path "${CONFIG_DIRECTORY}/web-password.hash"
  write_private_file "${CONFIG_DIRECTORY}/web-password.hash" "${web_password_hash}"
  track_install_path "${CONFIG_DIRECTORY}/server.env"
  write_private_file "${CONFIG_DIRECTORY}/server.env" "PROBE_404_WEB_PUBLIC_ORIGIN=${web_origin}"
  unset control_token web_password_hash

  insecure_option=""
  if [[ "${web_origin}" == "http://127.0.0.1:8080" ]]; then
    insecure_option=" --web-allow-insecure-http"
  fi
  if [[ "${INSTALL_INIT:-systemd}" == openrc ]]; then
    local openrc_insecure=0
    [[ -z "${insecure_option}" ]] || openrc_insecure=1
    install_openrc_business server "${openrc_insecure}"
    wait_for_server_readiness 404-probe-server
  else
  track_install_path "${SERVER_UNIT}"
  INSTALL_TRANSACTION_UNIT="404-probe-server.service"
  render_server_unit 127.0.0.1:8080 "${insecure_option}" >"${SERVER_UNIT}"
  chmod 0644 "${SERVER_UNIT}"
  systemctl daemon-reload
  systemctl enable --now 404-probe-server.service
  wait_for_server_readiness 404-probe-server.service
  track_install_path "${SERVER_UNIT%/*}/404-probe-server-restore.path"
  track_install_path "${SERVER_UNIT%/*}/404-probe-server-restore.service"
  install_server_restore_units || die "could not install the Server restore helper"
  fi
  commit_install_transaction

  if [[ "${INSTALL_INIT:-systemd}" == systemd ]]; then
    local choice="${PROBE_404_INSTALL_LOCAL_AGENT:-}"
    if [[ -z "${choice}" ]]; then
      printf 'Install a local Agent to monitor this Server? [Y/n]: ' >/dev/tty
      IFS= read -r choice </dev/tty || true
    fi
    case "${choice}" in
      n|N|no|No|0) ;;
      *)
        if ! "${INSTALL_HELPER}" setup-local-agent; then
          printf '404-probe installer: Server is installed and running. Local Agent setup failed. Retry with sudo 404-probe-install setup-local-agent.\n' >&2
        fi
        ;;
    esac
  fi

  note "404-probe Server is installed and running."
  if [[ "${INSTALL_INIT:-systemd}" == openrc ]]; then rc-service 404-probe-server status || true
  else systemctl --no-pager --full status 404-probe-server.service || true; fi
  printf '\nLocal listen URL:  http://127.0.0.1:8080\n'
  printf 'Web login URL:    %s\n' "${web_origin}"
  printf 'Tunnel origin:    http://127.0.0.1:8080\n'
  printf '\nCreate an Agent enrollment token when needed:\n  sudo 404-probe-install enroll <agent-name>\n'
  printf '\nThe enrollment token is displayed only by that command; it is not placed in an example command.\n'
}

valid_agent_server_url() {
  local value="$1"
  if [[ "${value}" =~ ^https://(\[[0-9A-Fa-f:]+\]|[A-Za-z0-9._-]+)(:[0-9]{1,5})?/?$ ]]; then
    return 0
  fi
  [[ "${value}" =~ ^http://(127\.0\.0\.1|localhost)(:[0-9]{1,5})?/?$ \
    || "${value}" =~ ^http://\[::1\](:[0-9]{1,5})?/?$ ]]
}

decode_enrollment_token() {
  local enrollment="$1"
  local encoded padding decoded agent_id agent_token
  [[ "${enrollment}" == "${ENROLLMENT_PREFIX}"* ]] || die "invalid enrollment token prefix"
  encoded="${enrollment#"${ENROLLMENT_PREFIX}"}"
  [[ "${encoded}" =~ ^[A-Za-z0-9_-]+$ ]] || die "invalid enrollment token encoding"
  case $((${#encoded} % 4)) in
    0) padding="" ;;
    2) padding="==" ;;
    3) padding="=" ;;
    *) die "invalid enrollment token length" ;;
  esac
  decoded="$(printf '%s' "${encoded}${padding}" | tr '_-' '/+' | base64 --decode 2>/dev/null)" \
    || die "could not decode enrollment token"
  [[ "${decoded}" == *:* && "${decoded}" != *:*:* ]] || die "invalid enrollment token payload"
  agent_id="${decoded%%:*}"
  agent_token="${decoded#*:}"
  [[ "${agent_id}" =~ ^[0-9a-f]{32}$ ]] || die "invalid Agent ID in enrollment token"
  [[ "${agent_token}" =~ ^[A-Za-z0-9_-]{43}$ ]] || die "invalid Agent credential in enrollment token"
  printf '%s\n%s\n' "${agent_id}" "${agent_token}"
}

verify_agent_authentication() {
  local server_url="$1"
  local agent_token="$2"
  local status_code
  status_code="$(printf 'Authorization: Bearer %s\n' "${agent_token}" | \
    curl --silent --show-error --output /dev/null --write-out '%{http_code}' \
      --connect-timeout 5 --max-time 15 --request POST --header @- \
      "${server_url}/api/v1/agent/jobs/claim")" || true
  [[ "${status_code}" == "415" ]] \
    || die "Agent authentication verification failed (expected HTTP 415 after authentication, received ${status_code:-no response})"
}

SANDBOX_CONFIG="${CONFIG_DIRECTORY}/sandbox.conf"
# Sandbox adaptation for the Agent's systemd units (systemd only; OpenRC has no such options).
#
# Containers (for example Podman) and some hardened hosts cannot start units that use certain
# sandbox directives. Rather than guess, the installer measures it before anything is registered or
# installed: it starts throw-away transient units with the full hardening set and, if that fails,
# with each directive on its own. Directives that do not work are left out of every unit the
# installer generates (SANDBOX_REMOVED); everything else stays exactly as before. The result is
# recorded in ${CONFIG_DIRECTORY}/sandbox.conf for reference; every path that rewrites units measures the machine again.
SANDBOX_REMOVED=""
SANDBOX_PROBE_UNIT="404-probe-sandbox-probe.service"
SECURITY_COLLECTOR_STATE="ok"

# Starts one transient unit per entry of SANDBOX_BATCH (each entry is a newline-separated list of unit
# directives) and records in SANDBOX_BATCH_RESULT[i] whether it ran /bin/true to completion (0) or not (1).
# All units are loaded with a single daemon-reload: in containers a reload takes seconds, so one reload
# per trial would make the probe take minutes. (A unit file in /run/systemd/system is used because
# systemd-run needs a D-Bus system bus, which containers often lack.) Tests replace this function.
SANDBOX_BATCH=()
SANDBOX_BATCH_RESULT=()
sandbox_trial_batch() {
  local index name directory="/run/systemd/system"
  SANDBOX_BATCH_RESULT=()
  for index in "${!SANDBOX_BATCH[@]}"; do
    name="404-probe-sandbox-probe-${index}.service"
    printf '[Unit]\nDescription=404-probe sandbox probe (removed automatically)\n\n[Service]\nType=oneshot\nExecStart=/bin/true\nTimeoutStartSec=20\n%s\n' \
      "${SANDBOX_BATCH[index]}" >"${directory}/${name}" || return 1
    SANDBOX_BATCH_RESULT[index]=1
  done
  if systemctl daemon-reload >/dev/null 2>&1; then
    for index in "${!SANDBOX_BATCH[@]}"; do
      name="404-probe-sandbox-probe-${index}.service"
      if timeout 40 systemctl start "${name}" >/dev/null 2>&1 \
        && [[ "$(systemctl show -p Result --value "${name}" 2>/dev/null)" == success ]]; then
        SANDBOX_BATCH_RESULT[index]=0
      fi
      systemctl stop "${name}" >/dev/null 2>&1 || true
      systemctl reset-failed "${name}" >/dev/null 2>&1 || true
    done
  fi
  for index in "${!SANDBOX_BATCH[@]}"; do rm -f -- "${directory}/404-probe-sandbox-probe-${index}.service"; done
  systemctl daemon-reload >/dev/null 2>&1 || true
}

# One trial: success means a unit with exactly these directives ran to completion.
sandbox_trial() {
  local list
  list="$(IFS=$'\n'; printf '%s' "$*")"
  SANDBOX_BATCH=("${list}")
  sandbox_trial_batch
  [[ "${SANDBOX_BATCH_RESULT[0]:-1}" == 0 ]]
}

# CAP_NET_RAW can only be granted to a service if it is still in this environment's bounding set
# (Podman, for example, drops it by default; systemd accepts the directive but the Agent then cannot ping).
sandbox_net_raw_in_bounding_set() {
  local bounding
  bounding="$(awk '/^CapBnd:/ {print $2}' /proc/self/status 2>/dev/null)"
  [[ "${bounding}" =~ ^[0-9a-fA-F]+$ ]] && (( (0x${bounding} >> 13) & 1 ))
}

# An existing non-root account to try the CAP_NET_RAW grant as: nobody, the service account, daemon, or the
# first ordinary account. Prints nothing when there is none.
sandbox_unprivileged_user() {
  local candidate
  for candidate in nobody "${SERVICE_USER}" daemon; do
    if getent passwd "${candidate}" >/dev/null 2>&1; then printf '%s' "${candidate}"; return 0; fi
  done
  getent passwd 2>/dev/null | awk -F: '$3 > 0 && $3 < 65534 { print $1; exit }'
}

# Fills SANDBOX_REMOVED. Exits before any registration if even the minimal hardening cannot run.
sandbox_probe() {
  local option key index ambient_user="" index_net_raw=-1 list net_raw_ok=1
  local -a base=(User=root UMask=0077 NoNewPrivileges=true) kept=() first_batch=() namespace_keys=(PrivateTmp PrivateNetwork ProtectSystem ProtectHome ProtectControlGroups)
  local -a all=(PrivateTmp=true PrivateNetwork=true ProtectSystem=strict ProtectHome=true ProtectKernelTunables=true ProtectKernelModules=true
    ProtectKernelLogs=true ProtectControlGroups=true RestrictSUIDSGID=true LockPersonality=true MemoryDenyWriteExecute=true
    "RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK")
  local -a rest=(ReadWritePaths=/var/lib ReadOnlyPaths=-/var/log/journal)
  SANDBOX_REMOVED=""
  # Phase 1, one reload: the minimal set, the full set, every directive on its own, and CAP_NET_RAW.
  SANDBOX_BATCH=()
  list="$(printf '%s\n' "${base[@]}")"; SANDBOX_BATCH+=("${list}")                                    # 0: minimal
  list="$(printf '%s\n' "${base[@]}" "${all[@]}" "${rest[@]}")"; SANDBOX_BATCH+=("${list}")           # 1: full
  for option in "${all[@]}"; do list="$(printf '%s\n' "${base[@]}" "${option}")"; SANDBOX_BATCH+=("${list}"); done  # 2..: each alone
  # The grant is tried as an unprivileged user if there is one; without any, as root (the bounding set check below
  # is what matters). A host without a "nobody" account must not lose ICMP because of that.
  ambient_user="$(sandbox_unprivileged_user)"
  ambient_user="${ambient_user:-root}"
  if sandbox_net_raw_in_bounding_set; then
    index_net_raw=${#SANDBOX_BATCH[@]}
    list="$(printf '%s\n' "User=${ambient_user}" UMask=0077 NoNewPrivileges=true CapabilityBoundingSet=CAP_NET_RAW AmbientCapabilities=CAP_NET_RAW)"
    SANDBOX_BATCH+=("${list}")
  fi
  sandbox_trial_batch
  # Keep this batch's answers: the follow-up trials below reuse SANDBOX_BATCH_RESULT.
  first_batch=("${SANDBOX_BATCH_RESULT[@]}")
  if (( index_net_raw >= 0 )) && [[ "${first_batch[index_net_raw]:-1}" == 0 ]]; then net_raw_ok=0; fi
  [[ "${first_batch[0]:-1}" == 0 ]] \
    || oneclick_die "systemd cannot start even a minimally hardened service on this machine; nothing was installed and no registration token was used" "systemd 无法启动 Agent 服务。重新接入命令尚未使用。"
  if [[ "${first_batch[1]:-1}" != 0 ]]; then
    index=2
    for option in "${all[@]}"; do
      key="${option%%=*}"
      if [[ "${first_batch[index]:-1}" == 0 ]]; then kept+=("${option}"); else SANDBOX_REMOVED+="${SANDBOX_REMOVED:+ }${key}"; fi
      index=$((index + 1))
    done
    if ! sandbox_trial "${base[@]}" "${kept[@]}" "${rest[@]}"; then
      # Each directive works alone but not together: drop everything that needs a mount or network namespace.
      for key in "${namespace_keys[@]}"; do
        [[ " ${SANDBOX_REMOVED} " == *" ${key} "* ]] || SANDBOX_REMOVED+="${SANDBOX_REMOVED:+ }${key}"
      done
      kept=()
      for option in "${all[@]}"; do
        key="${option%%=*}"
        [[ " ${SANDBOX_REMOVED} " == *" ${key} "* ]] || kept+=("${option}")
      done
      sandbox_trial "${base[@]}" "${kept[@]}" "${rest[@]}" \
        || oneclick_die "no usable systemd hardening set was found on this machine; nothing was installed and no registration token was used" "找不到可用的 systemd 加固方案。重新接入命令尚未使用。"
    fi
  fi
  # ICMP: the Agent service is granted CAP_NET_RAW as a non-root user.
  if (( net_raw_ok != 0 )); then SANDBOX_REMOVED+="${SANDBOX_REMOVED:+ }NET_RAW"; fi
}

# Keeps a unit text as is, minus the directives that this machine cannot run. With nothing removed the
# text passes through byte for byte.
sandbox_filter() {
  awk -v removed="${SANDBOX_REMOVED}" '
    BEGIN { n = split(removed, a, " "); for (i = 1; i <= n; i++) r[a[i]] = 1 }
    {
      key = $0; sub(/=.*/, "", key)
      if (("NET_RAW" in r) && ($0 == "CapabilityBoundingSet=CAP_NET_RAW" || $0 == "AmbientCapabilities=CAP_NET_RAW")) next
      if (key != "NET_RAW" && (key in r)) next
      print $0
    }'
}

sandbox_virtualization() { systemd-detect-virt 2>/dev/null || true; }

sandbox_describe() {
  local removed="${SANDBOX_REMOVED// NET_RAW/}"
  removed="${removed#NET_RAW}"; removed="${removed# }"
  if [[ -n "${removed}" ]]; then
    printf '检测到容器环境或沙箱受限，已使用精简加固。(Container or restricted sandbox detected: reduced hardening in use.)\n  Virtualization: %s\n  Omitted systemd directives: %s\n' "$(sandbox_virtualization)" "${removed}"
  fi
  if [[ " ${SANDBOX_REMOVED} " == *" NET_RAW "* ]]; then
    printf '  CAP_NET_RAW cannot be granted here; ICMP checks will be reported as unavailable (TCP is unaffected).\n'
  fi
}

sandbox_write_config() {
  local content mode=full
  [[ -z "${SANDBOX_REMOVED}" ]] || mode=reduced
  content="# Written by the 404-probe installer. For reference only: every install and upgrade measures this machine again
# (仅供参考，安装和升级时都会重新探测).
PROBE_404_SANDBOX_MODE=${mode}
PROBE_404_SANDBOX_REMOVED=\"${SANDBOX_REMOVED}\"
PROBE_404_SANDBOX_VIRT=\"$(sandbox_virtualization)\"
PROBE_404_SECURITY_COLLECTOR=\"${SECURITY_COLLECTOR_STATE}\""
  install -d -m 0750 -o root -g "${SERVICE_USER}" "${CONFIG_DIRECTORY}" 2>/dev/null || true
  printf '%s\n' "${content}" >"${SANDBOX_CONFIG}.tmp" && chmod 0644 "${SANDBOX_CONFIG}.tmp" && mv -f -- "${SANDBOX_CONFIG}.tmp" "${SANDBOX_CONFIG}"
}

# Measures the machine, reports the outcome and (when the config directory already exists) records it.
# Runs before anything is registered or installed. No-op for OpenRC.
sandbox_prepare() {
  [[ "${INSTALL_INIT:-systemd}" != openrc ]] || return 0
  note "正在检测运行环境… (Checking the runtime environment…)"
  sandbox_probe
  local description
  description="$(sandbox_describe)"
  [[ -z "${description}" ]] || note "${description}"
}

# Starts the security collector once; if that is impossible here, the Agent is still installed: the
# timer stays off and the reason is left for the Agent to report as "unavailable".
security_collector_activate() {
  local status result reason
  if systemctl start 404-probe-security-collect.service >/dev/null 2>&1; then
    systemctl enable --now 404-probe-security-collect.timer
    rm -f -- "${SECURITY_EXPORT_DIRECTORY}/collector-unavailable"
    SECURITY_COLLECTOR_STATE="ok"
    return 0
  fi
  status="$(systemctl show -p ExecMainStatus --value 404-probe-security-collect.service 2>/dev/null || true)"
  result="$(systemctl show -p Result --value 404-probe-security-collect.service 2>/dev/null || true)"
  if [[ "${status}" =~ ^[0-9]+$ ]] && (( status >= 200 && status <= 243 )); then reason="sandbox_unavailable"
  else reason="collector_start_failed"; fi
  systemctl disable --now 404-probe-security-collect.timer >/dev/null 2>&1 || true
  systemctl reset-failed 404-probe-security-collect.service >/dev/null 2>&1 || true
  printf '%s\n' "${reason}" >"${SECURITY_EXPORT_DIRECTORY}/collector-unavailable"
  chown root:"${SERVICE_USER}" "${SECURITY_EXPORT_DIRECTORY}/collector-unavailable"
  chmod 0640 "${SECURITY_EXPORT_DIRECTORY}/collector-unavailable"
  SECURITY_COLLECTOR_STATE="unavailable:${reason}"
  note "The local security audit could not be started here (${reason}, exit status ${status:-unknown}, ${result:-unknown}); its timer is off and the Agent will report it as unavailable. The Agent itself is installed and unaffected."
}

install_agent_updater_unit() {
  install -d -m 0700 -o root -g root "${AGENT_UPDATER_STATE}"
  sandbox_filter >"${AGENT_UPDATER_UNIT}" <<EOF
[Unit]
Description=404-probe restricted Agent updater
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=root
Group=root
UMask=0077
ExecStart=${AGENT_BINARY} updater
Restart=always
RestartSec=5s
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectKernelLogs=true
ProtectControlGroups=true
RestrictSUIDSGID=true
LockPersonality=true
MemoryDenyWriteExecute=true
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6
RuntimeDirectory=404-probe
RuntimeDirectoryMode=0755
ReadWritePaths=${AGENT_UPDATER_STATE} /usr/local/bin /run/404-probe

[Install]
WantedBy=multi-user.target
EOF
  chmod 0644 "${AGENT_UPDATER_UNIT}"
}

install_agent_removal_worker_unit() {
  local expected
  expected="$(sandbox_filter <<'UNIT'
[Unit]
Description=404-probe Agent removal receipt worker
After=network-online.target
Wants=network-online.target
StartLimitIntervalSec=30min
StartLimitBurst=10

[Service]
Type=oneshot
User=root
Group=root
UMask=0077
ExecStart=/usr/local/bin/.404-probe-agent-removal-worker updater removal-worker
Restart=on-failure
RestartSec=30s
TimeoutStartSec=5min
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectKernelLogs=true
ProtectControlGroups=true
RestrictSUIDSGID=true
LockPersonality=true
MemoryDenyWriteExecute=true
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6
ReadWritePaths=/var/lib/404-probe-updater /etc/systemd/system

[Install]
WantedBy=multi-user.target
UNIT
)"
  if [[ -e "${AGENT_REMOVAL_WORKER_UNIT}" || -L "${AGENT_REMOVAL_WORKER_UNIT}" ]]; then
    [[ -f "${AGENT_REMOVAL_WORKER_UNIT}" && ! -L "${AGENT_REMOVAL_WORKER_UNIT}" \
      && "$(stat -c '%U:%G:%a' "${AGENT_REMOVAL_WORKER_UNIT}")" == "root:root:644" \
      && "$(<"${AGENT_REMOVAL_WORKER_UNIT}")" == "${expected}" ]] \
      || die "existing Agent removal worker unit is not the fixed managed unit"
    return
  fi
  printf '%s\n' "${expected}" >"${AGENT_REMOVAL_WORKER_UNIT}"
  chmod 0644 "${AGENT_REMOVAL_WORKER_UNIT}"
}

install_agent_removal_finalizer_unit() {
  local expected
  expected="$(sandbox_filter <<'UNIT'
[Unit]
Description=404-probe fixed local Agent removal finalizer
After=local-fs.target
StartLimitIntervalSec=10min
StartLimitBurst=5

[Service]
Type=oneshot
User=root
Group=root
UMask=0077
ExecStart=/usr/local/bin/.404-probe-agent-removal-worker updater removal-finalize
Restart=on-failure
RestartSec=30s
TimeoutStartSec=10min
NoNewPrivileges=true
PrivateTmp=true
PrivateNetwork=true
ProtectSystem=strict
ProtectHome=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectKernelLogs=true
ProtectControlGroups=true
RestrictSUIDSGID=true
LockPersonality=true
MemoryDenyWriteExecute=true
RestrictAddressFamilies=AF_UNIX
ReadWritePaths=/etc /var/lib /run /usr/local/bin /usr/local/sbin

[Install]
WantedBy=multi-user.target
UNIT
)"
  if [[ -e "${AGENT_REMOVAL_FINALIZER_UNIT}" || -L "${AGENT_REMOVAL_FINALIZER_UNIT}" ]]; then
    [[ -f "${AGENT_REMOVAL_FINALIZER_UNIT}" && ! -L "${AGENT_REMOVAL_FINALIZER_UNIT}" \
      && "$(stat -c '%U:%G:%a' "${AGENT_REMOVAL_FINALIZER_UNIT}")" == "root:root:644" \
      && "$(<"${AGENT_REMOVAL_FINALIZER_UNIT}")" == "${expected}" ]] \
      || die "existing Agent removal finalizer unit is not the fixed managed unit"
    return
  fi
  printf '%s\n' "${expected}" >"${AGENT_REMOVAL_FINALIZER_UNIT}"
  chmod 0644 "${AGENT_REMOVAL_FINALIZER_UNIT}"
}

render_agent_unit() {
  local insecure_option="$1"
  sandbox_filter <<EOF
[Unit]
Description=404-probe Agent
After=network-online.target 404-probe-agent-updater.service
Wants=network-online.target 404-probe-agent-updater.service

[Service]
Type=simple
User=${SERVICE_USER}
Group=${SERVICE_USER}
EnvironmentFile=${CONFIG_DIRECTORY}/agent.env
UMask=0077
ExecStart=${AGENT_BINARY} --interval 10s --job-interval 10s --timeout 8s${insecure_option}
Restart=on-failure
RestartSec=5s
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictSUIDSGID=true
LockPersonality=true
MemoryDenyWriteExecute=true
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK
CapabilityBoundingSet=CAP_NET_RAW
AmbientCapabilities=CAP_NET_RAW
ReadWritePaths=${STATE_DIRECTORY} /run/404-probe
ReadOnlyPaths=-${SECURITY_EXPORT_DIRECTORY}

[Install]
WantedBy=multi-user.target
EOF
}

install_security_collector() {
  install -d -m 0750 -o root -g "${SERVICE_USER}" "${SECURITY_STATE_DIRECTORY}"
  install -d -m 0700 -o root -g root "${SECURITY_STATE_DIRECTORY}/private" "${SECURITY_STATE_DIRECTORY}/private/outbox"
  install -d -m 0750 -o root -g "${SERVICE_USER}" "${SECURITY_EXPORT_DIRECTORY}"
  sandbox_filter >"${SECURITY_SERVICE_UNIT}" <<EOF
[Unit]
Description=404-probe local sing-box security audit
After=systemd-journald.service

[Service]
Type=oneshot
User=root
Group=${SERVICE_USER}
UMask=0077
ExecStart=${AGENT_BINARY} security-collect
PrivateNetwork=true
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectKernelLogs=true
ProtectControlGroups=true
RestrictSUIDSGID=true
LockPersonality=true
MemoryDenyWriteExecute=true
RestrictAddressFamilies=AF_UNIX
CapabilityBoundingSet=
AmbientCapabilities=
ReadWritePaths=${SECURITY_STATE_DIRECTORY}
ReadOnlyPaths=-/var/log/journal -/run/log/journal
EOF
  cat >"${SECURITY_TIMER_UNIT}" <<EOF
[Unit]
Description=Daily 404-probe local security audit

[Timer]
OnCalendar=daily
Persistent=true
RandomizedDelaySec=15m
AccuracySec=1m
Unit=404-probe-security-collect.service

[Install]
WantedBy=timers.target
EOF
  chmod 0644 "${SECURITY_SERVICE_UNIT}" "${SECURITY_TIMER_UNIT}"
}

setup_security_existing() (
  detect_install_platform
  reject_openrc_deferred setup-security
  require_root_linux_systemd
  [[ $# -eq 0 ]] || die "usage: 404-probe-install setup-security"
  local backup_directory="" environment_candidate="" unit_candidate="" helper_candidate="" version_json expected_version item key count path expected
  local service_existed=0 timer_existed=0 security_state_existed=0 helper_existed=0 committed=0
  local agent_was_active=0 timer_was_active=0 timer_was_enabled=0 collector_was_active=0
  [[ -f "${AGENT_BINARY}" && ! -L "${AGENT_BINARY}" && "$(stat -c '%U:%G:%a' "${AGENT_BINARY}")" == "root:root:755" ]] \
    || die "a safe existing Agent binary was not found"
  [[ -f "${AGENT_UNIT}" && ! -L "${AGENT_UNIT}" && "$(stat -c '%U:%G:%a' "${AGENT_UNIT}")" == "root:root:644" ]] \
    || die "a safe existing Agent unit was not found"
  [[ -f "${CONFIG_DIRECTORY}/agent.env" && ! -L "${CONFIG_DIRECTORY}/agent.env" && "$(stat -c '%U:%G:%a' "${CONFIG_DIRECTORY}/agent.env")" == "${SERVICE_USER}:${SERVICE_USER}:400" ]] \
    || die "a safe existing Agent environment was not found"
  validate_service_user
  grep -Fxq "User=${SERVICE_USER}" "${AGENT_UNIT}" \
    && grep -Fxq "Group=${SERVICE_USER}" "${AGENT_UNIT}" \
    && grep -Fq "ExecStart=${AGENT_BINARY} " "${AGENT_UNIT}" \
    && grep -Fxq "EnvironmentFile=${CONFIG_DIRECTORY}/agent.env" "${AGENT_UNIT}" \
    || die "existing Agent unit is not a supported 404-probe installation"
  for item in \
    "${SECURITY_STATE_DIRECTORY}|root:${SERVICE_USER}:750" \
    "${SECURITY_STATE_DIRECTORY}/private|root:root:700" \
    "${SECURITY_STATE_DIRECTORY}/private/outbox|root:root:700" \
    "${SECURITY_EXPORT_DIRECTORY}|root:${SERVICE_USER}:750"; do
    path="${item%%|*}"
    expected="${item#*|}"
    if [[ -e "${path}" || -L "${path}" ]]; then
      [[ -d "${path}" && ! -L "${path}" && "$(stat -c '%U:%G:%a' "${path}")" == "${expected}" ]] \
        || die "existing Security path is unsafe: ${path}"
    fi
  done
  expected_version="$(target_version)"
  version_json="$("${AGENT_BINARY}" version --json)" || die "could not verify the installed Agent build"
  grep -Fq "\"version\":\"${expected_version}\"" <<<"${version_json}" \
    && grep -Eq '"commit":"[^"]+"' <<<"${version_json}" \
    && grep -Fq '"dirty":false' <<<"${version_json}" \
    || die "installed Agent is not the verified ${expected_version} build; upgrade it before setup-security"

  for item in \
    "PROBE_404_SECURITY_EXPORT=${SECURITY_EXPORT_DIRECTORY}" \
    "PROBE_404_SECURITY_ACKS=${STATE_DIRECTORY}/agent.security-acks.json"; do
    key="${item%%=*}"
    count="$(grep -c "^${key}=" "${CONFIG_DIRECTORY}/agent.env" || true)"
    (( count <= 1 )) || die "existing Agent environment has duplicate ${key} entries"
    (( count == 0 )) || grep -Fxq "${item}" "${CONFIG_DIRECTORY}/agent.env" \
      || die "existing Agent environment has a conflicting ${key} value"
  done
  grep -Fq "ReadWritePaths=${SECURITY_EXPORT_DIRECTORY}" "${AGENT_UNIT}" \
    && die "existing Agent unit grants write access to the security export"

  sandbox_prepare
  systemctl is-active --quiet 404-probe-agent.service && agent_was_active=1
  systemctl is-active --quiet 404-probe-security-collect.timer && timer_was_active=1
  systemctl is-enabled --quiet 404-probe-security-collect.timer && timer_was_enabled=1
  systemctl is-active --quiet 404-probe-security-collect.service && collector_was_active=1

  backup_directory="$(mktemp -d)"
  cp --preserve=mode,ownership,timestamps -- "${CONFIG_DIRECTORY}/agent.env" "${backup_directory}/agent.env"
  cp --preserve=mode,ownership,timestamps -- "${AGENT_UNIT}" "${backup_directory}/agent.service"
  if [[ -e "${INSTALL_HELPER}" ]]; then
    [[ -f "${INSTALL_HELPER}" && ! -L "${INSTALL_HELPER}" && "$(stat -c '%U:%G:%a' "${INSTALL_HELPER}")" == "root:root:755" ]] || die "unsafe installer helper path"
    cp --preserve=mode,ownership,timestamps -- "${INSTALL_HELPER}" "${backup_directory}/install-helper"
    helper_existed=1
  fi
  if [[ -e "${SECURITY_SERVICE_UNIT}" ]]; then
    [[ -f "${SECURITY_SERVICE_UNIT}" && ! -L "${SECURITY_SERVICE_UNIT}" && "$(stat -c '%U:%G:%a' "${SECURITY_SERVICE_UNIT}")" == "root:root:644" ]] || die "unsafe security service unit path"
    cp --preserve=mode,ownership,timestamps -- "${SECURITY_SERVICE_UNIT}" "${backup_directory}/security.service"
    service_existed=1
  fi
  if [[ -e "${SECURITY_TIMER_UNIT}" ]]; then
    [[ -f "${SECURITY_TIMER_UNIT}" && ! -L "${SECURITY_TIMER_UNIT}" && "$(stat -c '%U:%G:%a' "${SECURITY_TIMER_UNIT}")" == "root:root:644" ]] || die "unsafe security timer unit path"
    cp --preserve=mode,ownership,timestamps -- "${SECURITY_TIMER_UNIT}" "${backup_directory}/security.timer"
    timer_existed=1
  fi
  [[ -d "${SECURITY_STATE_DIRECTORY}" ]] && security_state_existed=1
  trap 'status=$?; if (( committed == 0 )); then [[ -z "${environment_candidate}" ]] || rm -f -- "${environment_candidate}"; [[ -z "${unit_candidate}" ]] || rm -f -- "${unit_candidate}"; [[ -z "${helper_candidate}" ]] || rm -f -- "${helper_candidate}"; systemctl stop 404-probe-security-collect.timer 404-probe-security-collect.service >/dev/null 2>&1 || true; systemctl disable 404-probe-security-collect.timer >/dev/null 2>&1 || true; cp --preserve=mode,ownership,timestamps -- "${backup_directory}/agent.env" "${CONFIG_DIRECTORY}/agent.env"; cp --preserve=mode,ownership,timestamps -- "${backup_directory}/agent.service" "${AGENT_UNIT}"; if (( helper_existed != 0 )); then cp --preserve=mode,ownership,timestamps -- "${backup_directory}/install-helper" "${INSTALL_HELPER}"; else rm -f -- "${INSTALL_HELPER}"; fi; if (( service_existed != 0 )); then cp --preserve=mode,ownership,timestamps -- "${backup_directory}/security.service" "${SECURITY_SERVICE_UNIT}"; else rm -f -- "${SECURITY_SERVICE_UNIT}"; fi; if (( timer_existed != 0 )); then cp --preserve=mode,ownership,timestamps -- "${backup_directory}/security.timer" "${SECURITY_TIMER_UNIT}"; else rm -f -- "${SECURITY_TIMER_UNIT}"; fi; (( security_state_existed != 0 )) || rm -rf -- "${SECURITY_STATE_DIRECTORY}"; systemctl daemon-reload >/dev/null 2>&1 || true; if (( timer_was_enabled != 0 )); then systemctl enable 404-probe-security-collect.timer >/dev/null 2>&1 || true; else systemctl disable 404-probe-security-collect.timer >/dev/null 2>&1 || true; fi; if (( timer_was_active != 0 )); then systemctl start 404-probe-security-collect.timer >/dev/null 2>&1 || true; else systemctl stop 404-probe-security-collect.timer >/dev/null 2>&1 || true; fi; (( collector_was_active == 0 )) || systemctl start 404-probe-security-collect.service >/dev/null 2>&1 || true; if (( agent_was_active != 0 )); then systemctl restart 404-probe-agent.service >/dev/null 2>&1 || true; else systemctl stop 404-probe-agent.service >/dev/null 2>&1 || true; fi; fi; rm -rf -- "${backup_directory}"; exit "${status}"' EXIT HUP INT TERM

  environment_candidate="$(mktemp "${CONFIG_DIRECTORY}/.agent-security-env.XXXXXX")"
  cp -- "${CONFIG_DIRECTORY}/agent.env" "${environment_candidate}"
  grep -q '^PROBE_404_SECURITY_EXPORT=' "${environment_candidate}" || printf '%s\n' "PROBE_404_SECURITY_EXPORT=${SECURITY_EXPORT_DIRECTORY}" >>"${environment_candidate}"
  grep -q '^PROBE_404_SECURITY_ACKS=' "${environment_candidate}" || printf '%s\n' "PROBE_404_SECURITY_ACKS=${STATE_DIRECTORY}/agent.security-acks.json" >>"${environment_candidate}"
  chown "${SERVICE_USER}:${SERVICE_USER}" "${environment_candidate}"
  chmod 0400 "${environment_candidate}"

  unit_candidate="$(mktemp "$(dirname "${AGENT_UNIT}")/.agent-security-unit.XXXXXX")"
  if grep -Fxq "ReadOnlyPaths=-${SECURITY_EXPORT_DIRECTORY}" "${AGENT_UNIT}"; then
    cp -- "${AGENT_UNIT}" "${unit_candidate}"
  else
    awk -v line="ReadOnlyPaths=-${SECURITY_EXPORT_DIRECTORY}" '/^\[Install\]$/ && !done { print line; done=1 } { print } END { if (!done) exit 1 }' "${AGENT_UNIT}" >"${unit_candidate}" \
      || die "could not add read-only security export to Agent unit"
  fi
  chown root:root "${unit_candidate}"
  chmod 0644 "${unit_candidate}"

  helper_candidate="$(mktemp)"
  render_local_helper >"${helper_candidate}"
  chmod 0600 "${helper_candidate}"
  bash -n "${helper_candidate}" || die "generated installer helper failed its shell syntax check"
  chown root:root "${helper_candidate}"
  chmod 0755 "${helper_candidate}"

  mv -f -- "${environment_candidate}" "${CONFIG_DIRECTORY}/agent.env"
  mv -f -- "${unit_candidate}" "${AGENT_UNIT}"
  mv -f -- "${helper_candidate}" "${INSTALL_HELPER}"
  sandbox_write_config
  install_security_collector
  systemctl daemon-reload
  systemctl start 404-probe-security-collect.service
  [[ -f "${SECURITY_EXPORT_DIRECTORY}/current.json" && ! -L "${SECURITY_EXPORT_DIRECTORY}/current.json" ]] \
    || die "security collector did not create its aggregate export"
  runuser -u "${SERVICE_USER}" -- test -r "${SECURITY_EXPORT_DIRECTORY}/current.json" \
    || die "Agent service account cannot read the security aggregate export"
  if runuser -u "${SERVICE_USER}" -- test -w "${SECURITY_EXPORT_DIRECTORY}/current.json"; then
    die "Agent service account can write the security aggregate export"
  fi
  systemctl enable --now 404-probe-security-collect.timer
  # The collector works now: an earlier "unavailable" marker must not keep the Agent reporting it.
  rm -f -- "${SECURITY_EXPORT_DIRECTORY}/collector-unavailable"
  SECURITY_COLLECTOR_STATE="ok"
  if (( agent_was_active != 0 )); then
    systemctl restart 404-probe-agent.service
    wait_for_service 404-probe-agent.service
  else
    systemctl stop 404-probe-agent.service
  fi
  committed=1
  trap - EXIT HUP INT TERM
  rm -rf -- "${backup_directory}"
  note "404-probe ${expected_version} local security audit is enabled; Agent identity, credential, and epoch state were preserved."
)

setup_selector_order_existing() (
  require_root_linux_systemd
  [[ $# -eq 1 ]] || die "usage: 404-probe-install selector-order <sing-box-config.json>"
  local config="$1" size owner permissions version_json expected_version backup_directory helper_candidate="" metadata_existed=0 helper_existed=0 committed=0
  [[ -f "${AGENT_BINARY}" && ! -L "${AGENT_BINARY}" && "$(stat -c '%U:%G:%a' "${AGENT_BINARY}")" == "root:root:755" ]] \
    || die "a safe existing Agent binary was not found"
  if [[ "${INSTALL_INIT:-systemd}" == openrc ]]; then openrc_validate_agent_install
  else
    [[ -f "${AGENT_UNIT}" && ! -L "${AGENT_UNIT}" && "$(stat -c '%U:%G:%a' "${AGENT_UNIT}")" == "root:root:644" ]] \
      || die "a safe existing Agent unit was not found"
  fi
  [[ -f "${CONFIG_DIRECTORY}/agent.env" && ! -L "${CONFIG_DIRECTORY}/agent.env" ]] \
    || die "a safe existing Agent environment was not found"
  validate_service_user
  [[ -d "${CONFIG_DIRECTORY}" && ! -L "${CONFIG_DIRECTORY}" \
    && "$(stat -c '%U:%G:%a' "${CONFIG_DIRECTORY}")" == "root:${SERVICE_USER}:750" ]] \
    || die "selector metadata directory must be root:${SERVICE_USER} mode 0750"
  if [[ "${INSTALL_INIT:-systemd}" != openrc ]]; then
  grep -Fxq "User=${SERVICE_USER}" "${AGENT_UNIT}" \
    && grep -Fxq "Group=${SERVICE_USER}" "${AGENT_UNIT}" \
    && grep -Fq "ExecStart=${AGENT_BINARY} " "${AGENT_UNIT}" \
    && grep -Fxq "EnvironmentFile=${CONFIG_DIRECTORY}/agent.env" "${AGENT_UNIT}" \
    || die "existing Agent unit is not a supported 404-probe installation"
  fi
  expected_version="$(target_version)"
  version_json="$("${AGENT_BINARY}" version --json)" || die "could not verify the installed Agent build"
  grep -Fq "\"version\":\"${expected_version}\"" <<<"${version_json}" \
    && grep -Eq '"commit":"[^"]+"' <<<"${version_json}" \
    && grep -Fq '"dirty":false' <<<"${version_json}" \
    || die "installed Agent is not the verified ${expected_version} build; upgrade it before selector-order setup"
  [[ "${config}" == /* && -f "${config}" && ! -L "${config}" ]] \
    || die "sing-box config must be an absolute regular non-symlink file"
  size="$(stat -c '%s' "${config}")"
  owner="$(stat -c '%U' "${config}")"
  permissions="$(stat -c '%a' "${config}")"
  [[ "${size}" =~ ^[0-9]+$ && "${size}" -gt 0 && "${size}" -le 8388608 ]] \
    || die "sing-box config must be non-empty and no larger than 8 MiB"
  [[ "${owner}" == root && "${permissions}" =~ ^[0-7]{3,4}$ ]] \
    || die "sing-box config must be root-owned with ordinary file permissions"
  (( (8#${permissions} & 022) == 0 )) || die "sing-box config must not be group- or world-writable"
  if [[ -e "${SELECTOR_ORDER_FILE}" || -L "${SELECTOR_ORDER_FILE}" ]]; then
    [[ -f "${SELECTOR_ORDER_FILE}" && ! -L "${SELECTOR_ORDER_FILE}" \
      && "$(stat -c '%U:%G:%a' "${SELECTOR_ORDER_FILE}")" == "root:${SERVICE_USER}:640" ]] \
      || die "existing selector order metadata is unsafe"
    metadata_existed=1
  fi
  if [[ -e "${INSTALL_HELPER}" || -L "${INSTALL_HELPER}" ]]; then
    [[ -f "${INSTALL_HELPER}" && ! -L "${INSTALL_HELPER}" \
      && "$(stat -c '%U:%G:%a' "${INSTALL_HELPER}")" == "root:root:755" ]] \
      || die "existing installer helper is unsafe"
    helper_existed=1
  fi

  backup_directory="$(mktemp -d)"
  (( metadata_existed == 0 )) || cp --preserve=mode,ownership,timestamps -- "${SELECTOR_ORDER_FILE}" "${backup_directory}/selector-order.json"
  (( helper_existed == 0 )) || cp --preserve=mode,ownership,timestamps -- "${INSTALL_HELPER}" "${backup_directory}/install-helper"
  trap 'status=$?; if (( committed == 0 )); then if (( metadata_existed != 0 )); then cp --preserve=mode,ownership,timestamps -- "${backup_directory}/selector-order.json" "${SELECTOR_ORDER_FILE}"; else rm -f -- "${SELECTOR_ORDER_FILE}"; fi; if (( helper_existed != 0 )); then cp --preserve=mode,ownership,timestamps -- "${backup_directory}/install-helper" "${INSTALL_HELPER}"; else rm -f -- "${INSTALL_HELPER}"; fi; fi; [[ -z "${helper_candidate}" ]] || rm -f -- "${helper_candidate}"; rm -rf -- "${backup_directory}"; exit "${status}"' EXIT HUP INT TERM

  "${AGENT_BINARY}" selector-order extract --config "${config}" --output "${SELECTOR_ORDER_FILE}" \
    || die "could not extract selector order; only standard JSON with a top-level outbounds array is supported"
  [[ -f "${SELECTOR_ORDER_FILE}" && ! -L "${SELECTOR_ORDER_FILE}" ]] \
    || die "selector order extractor did not create a regular file"
  chown -h root:"${SERVICE_USER}" "${SELECTOR_ORDER_FILE}"
  chmod 0640 "${SELECTOR_ORDER_FILE}"
  [[ "$(stat -c '%U:%G:%a' "${SELECTOR_ORDER_FILE}")" == "root:${SERVICE_USER}:640" ]] \
    || die "selector order metadata ownership or mode is unsafe"
  runuser -u "${SERVICE_USER}" -- test -r "${SELECTOR_ORDER_FILE}" \
    || die "Agent service account cannot read selector order metadata"
  if runuser -u "${SERVICE_USER}" -- test -w "${CONFIG_DIRECTORY}" \
    || runuser -u "${SERVICE_USER}" -- test -w "${SELECTOR_ORDER_FILE}"; then
    die "Agent service account can modify selector order metadata"
  fi

  helper_candidate="$(mktemp "$(dirname "${INSTALL_HELPER}")/.404-probe-install.selector.XXXXXX")"
  render_local_helper >"${helper_candidate}"
  bash -n "${helper_candidate}" || die "generated installer helper failed its shell syntax check"
  chown root:root "${helper_candidate}"
  chmod 0755 "${helper_candidate}"
  mv -f -- "${helper_candidate}" "${INSTALL_HELPER}"
  helper_candidate=""
  committed=1
  trap - EXIT HUP INT TERM
  rm -rf -- "${backup_directory}"
  note "Selector order metadata is enabled for ${expected_version}; Agent identity and service state were preserved."
)

bootstrap_existing_agent() (
  reject_openrc_deferred bootstrap-agent-updater
  local candidate="/usr/local/bin/.404-probe-agent.bootstrap"
  local previous="/usr/local/bin/.404-probe-agent.previous"
  local backup_directory server_url agent_token insecure_option rollback_active=0 helper_existed=0
  [[ -f "${AGENT_UNIT}" && ! -L "${AGENT_UNIT}" && -f "${AGENT_BINARY}" && ! -L "${AGENT_BINARY}" && -f "${CONFIG_DIRECTORY}/agent.env" && ! -L "${CONFIG_DIRECTORY}/agent.env" ]] \
    || die "existing Agent installation is incomplete or unsafe; no files were changed"
  [[ "$(stat -c '%U:%G:%a' "${AGENT_UNIT}")" == "root:root:644" ]] \
    || die "existing Agent unit must be root:root mode 0644"
  [[ "$(stat -c '%U:%G:%a' "${AGENT_BINARY}")" == "root:root:755" ]] \
    || die "existing Agent binary must be root:root mode 0755"
  if [[ -e "${INSTALL_HELPER}" ]]; then
    [[ -f "${INSTALL_HELPER}" && ! -L "${INSTALL_HELPER}" && "$(stat -c '%U:%G:%a' "${INSTALL_HELPER}")" == "root:root:755" ]] \
      || die "existing installer helper is unsafe; no files were changed"
    helper_existed=1
  fi
  if "${AGENT_BINARY}" version --json >/dev/null 2>&1; then
    die "existing Agent already supports versioned upgrades; use the Web upgrade action"
  fi
  [[ ! -e "${AGENT_UPDATER_UNIT}" && ! -e "${AGENT_UPDATER_SOCKET}" && ! -e "${AGENT_UPDATER_STATE}" ]] \
    || die "existing updater installation is partial or unmanaged; no files were changed"
  [[ ! -e "${AGENT_REMOVAL_WORKER_UNIT}" && ! -e "${AGENT_REMOVAL_FINALIZER_UNIT}" \
    && ! -e "${AGENT_REMOVAL_WORKER_BINARY}" ]] \
    || die "existing Agent removal worker residue is partial or unmanaged; no files were changed"
  sandbox_prepare
  grep -Fxq "User=${SERVICE_USER}" "${AGENT_UNIT}" \
    && grep -Fq "ExecStart=${AGENT_BINARY} " "${AGENT_UNIT}" \
    && grep -Fxq "EnvironmentFile=${CONFIG_DIRECTORY}/agent.env" "${AGENT_UNIT}" \
    || die "existing Agent unit is not a supported 404-probe v0.7 installation"
  server_url="$(sed -n 's/^PROBE_404_SERVER=//p' "${CONFIG_DIRECTORY}/agent.env")"
  agent_token="$(sed -n 's/^PROBE_404_TOKEN=//p' "${CONFIG_DIRECTORY}/agent.env")"
  [[ "$(grep -c '^PROBE_404_SERVER=' "${CONFIG_DIRECTORY}/agent.env")" -eq 1 && "$(grep -c '^PROBE_404_TOKEN=' "${CONFIG_DIRECTORY}/agent.env")" -eq 1 ]] \
    || die "existing Agent environment is ambiguous"
  valid_agent_server_url "${server_url}" || die "existing Agent Server URL is invalid"
  [[ "${agent_token}" =~ ^[A-Za-z0-9_-]{43}$ ]] || die "existing Agent credential is invalid"
  [[ ! -e "${candidate}" ]] || { [[ -f "${candidate}" && ! -L "${candidate}" ]] || die "unsafe bootstrap candidate path"; rm -f -- "${candidate}"; }
  [[ ! -e "${previous}" ]] || { [[ -f "${previous}" && ! -L "${previous}" ]] || die "unsafe previous binary path"; rm -f -- "${previous}"; }
  download_binary agent "${candidate}"
  backup_directory="$(mktemp -d)"
  cp --preserve=mode,ownership,timestamps -- "${AGENT_UNIT}" "${backup_directory}/agent.service"
  if (( helper_existed != 0 )); then
    cp --preserve=mode,ownership,timestamps -- "${INSTALL_HELPER}" "${backup_directory}/install-helper"
  fi
  trap 'status=$?; if (( rollback_active != 0 )); then systemctl stop 404-probe-agent.service >/dev/null 2>&1 || true; systemctl stop 404-probe-agent-updater.service >/dev/null 2>&1 || true; systemctl disable 404-probe-agent-updater.service >/dev/null 2>&1 || true; rm -f -- "${AGENT_UPDATER_UNIT}" "${AGENT_UPDATER_SOCKET}" "${AGENT_REMOVAL_WORKER_UNIT}" "${AGENT_REMOVAL_FINALIZER_UNIT}" "${AGENT_REMOVAL_WORKER_BINARY}"; rm -rf -- "${AGENT_UPDATER_STATE}"; if [[ -f "${previous}" && ! -L "${previous}" ]]; then mv -f -- "${previous}" "${AGENT_BINARY}"; fi; cp --preserve=mode,ownership,timestamps -- "${backup_directory}/agent.service" "${AGENT_UNIT}"; if (( helper_existed != 0 )); then cp --preserve=mode,ownership,timestamps -- "${backup_directory}/install-helper" "${INSTALL_HELPER}"; else rm -f -- "${INSTALL_HELPER}"; fi; systemctl daemon-reload >/dev/null 2>&1 || true; systemctl restart 404-probe-agent.service >/dev/null 2>&1 || true; fi; rm -f -- "${candidate}"; rm -rf -- "${backup_directory}"; exit "${status}"' EXIT HUP INT TERM
  systemctl stop 404-probe-agent.service || die "could not stop existing Agent"
  rollback_active=1
  ln -- "${AGENT_BINARY}" "${previous}"
  mv -f -- "${candidate}" "${AGENT_BINARY}"
  insecure_option=""
  [[ "${server_url}" != http://* ]] || insecure_option=" --allow-insecure-http"
  [[ "${INSTALL_INIT:-systemd}" == openrc ]] || sandbox_write_config
  render_agent_unit "${insecure_option}" >"${AGENT_UNIT}"
  chmod 0644 "${AGENT_UNIT}"
  install_agent_updater_unit
  install_agent_removal_worker_unit
  install_agent_removal_finalizer_unit
  systemctl daemon-reload
  systemctl enable --now 404-probe-agent-updater.service
  wait_for_service 404-probe-agent-updater.service
  systemctl enable --now 404-probe-agent.service
  wait_for_service 404-probe-agent.service
  verify_agent_authentication "${server_url}" "${agent_token}"
  rm -f -- "${INSTALL_HELPER}"
  install_local_helper
  rm -f -- "${previous}"
  rollback_active=0
  trap - EXIT HUP INT TERM
  rm -rf -- "${backup_directory}"
  unset agent_token
  note "404-probe Agent v0.8 bootstrap completed; identity, credential, configuration, and epoch state were preserved."
)

# One-click (non-interactive) Agent installation. The panel's command sets PROBE_404_ROLE=agent,
# PROBE_404_SERVER, PROBE_404_ENROLL_TOKEN (or PROBE_404_ENROLL_TOKEN_FILE) and PROBE_404_AGENT_NAME.
# The values live in plain shell variables (never exported) and the token is dropped from the
# environment as soon as it is read; it is only ever sent to the Server on curl's stdin.
ONECLICK_SERVER=""
ONECLICK_TOKEN=""
ONECLICK_NAME=""
ONECLICK_REDEEMED=0
ONECLICK_REATTACH=""

oneclick_variables_present() {
  [[ -z "${ONECLICK_REATTACH}" ]] || return 0
  local name
  for name in PROBE_404_ROLE PROBE_404_SERVER PROBE_404_ENROLL_TOKEN PROBE_404_ENROLL_TOKEN_FILE PROBE_404_AGENT_NAME; do
    [[ -z "${!name+x}" ]] || return 0
  done
  return 1
}

current_euid() { printf '%s' "${EUID}"; }

# The one-click path needs root and says so before anything else, so the token is never spent on a refused run.
oneclick_require_root() {
  [[ "$(current_euid)" == 0 ]] \
    || oneclick_die "请以 root 执行（非 root 先 sudo -i）。Run this as root (non-root users: sudo -i first). The registration token was not used." "请以 root 执行（非 root 先 sudo -i）。重新接入命令尚未使用。"
}

# Returns 1 when no one-click variable is set (interactive install); exits on partial or unsupported input.
oneclick_agent_requested() {
  oneclick_variables_present || return 1
  if [[ "${PROBE_404_ROLE:-}" == server ]]; then
    die "the Server role cannot be installed non-interactively; run the installer interactively for a Server"
  fi
  local -a missing=()
  [[ "${PROBE_404_ROLE:-}" == agent ]] || missing+=("PROBE_404_ROLE=agent")
  [[ -n "${PROBE_404_SERVER:-}" ]] || missing+=(PROBE_404_SERVER)
  [[ -n "${PROBE_404_ENROLL_TOKEN:-}" || -n "${PROBE_404_ENROLL_TOKEN_FILE:-}" ]] || missing+=("PROBE_404_ENROLL_TOKEN (or PROBE_404_ENROLL_TOKEN_FILE)")
  if [[ -z "${ONECLICK_REATTACH}" ]]; then
    [[ -n "${PROBE_404_AGENT_NAME:-}" ]] || missing+=(PROBE_404_AGENT_NAME)
  fi
  if (( ${#missing[@]} != 0 )); then
    local joined
    joined="$(printf '%s, ' "${missing[@]}")"
    oneclick_die "incomplete non-interactive Agent install; missing or invalid: ${joined%, }" "重新接入命令不完整，缺少或无效：${joined%, }"
  fi
  [[ -z "${PROBE_404_ENROLL_TOKEN:-}" || -z "${PROBE_404_ENROLL_TOKEN_FILE:-}" ]] \
    || die "provide only one of PROBE_404_ENROLL_TOKEN and PROBE_404_ENROLL_TOKEN_FILE"
  return 0
}

valid_oneclick_agent_name() {
  local name="$1"
  [[ -n "${name}" && "${#name}" -le 128 && "${name}" != *[[:cntrl:]]* && "${name}" != [[:space:]]* && "${name}" != *[[:space:]] ]]
}

# Reads and validates the one-click inputs into the ONECLICK_* variables and clears them from the environment.
oneclick_load_inputs() {
  local token="${PROBE_404_ENROLL_TOKEN:-}" token_file="${PROBE_404_ENROLL_TOKEN_FILE:-}"
  ONECLICK_SERVER="${PROBE_404_SERVER}"
  ONECLICK_NAME="${PROBE_404_AGENT_NAME:-}"
  unset PROBE_404_ENROLL_TOKEN PROBE_404_ENROLL_TOKEN_FILE
  if [[ -n "${token_file}" ]]; then
    [[ -f "${token_file}" && ! -L "${token_file}" && -r "${token_file}" ]] || die "PROBE_404_ENROLL_TOKEN_FILE must be a readable regular file"
    (( $(stat -c '%s' "${token_file}") <= 256 )) || oneclick_die "the enrollment token file is too large" "重新接入命令的凭证文件过大"
    IFS= read -r token <"${token_file}" || [[ -n "${token}" ]] || oneclick_die "the enrollment token file is empty" "重新接入命令的凭证文件为空"
  fi
  [[ "${token}" =~ ^[A-Za-z0-9_-]{43}$ ]] || oneclick_die "the enrollment token is not in the expected format" "重新接入命令已失效，请在面板重新生成"
  ONECLICK_TOKEN="${token}"
  token=""
  valid_agent_server_url "${ONECLICK_SERVER}" \
    || die "PROBE_404_SERVER must be an HTTPS origin, or loopback HTTP, without credentials, path, query, or fragment"
  ONECLICK_SERVER="${ONECLICK_SERVER%/}"
  [[ -n "${ONECLICK_REATTACH}" ]] || valid_oneclick_agent_name "${ONECLICK_NAME}" || die "PROBE_404_AGENT_NAME must be 1-128 characters without control characters or surrounding spaces"
}

oneclick_token_body() {
  if [[ -n "${ONECLICK_REATTACH}" ]]; then
    printf '{"token":"%s"}' "${ONECLICK_TOKEN}"
  else
    local name_json="${ONECLICK_NAME//\\/\\\\}"
    name_json="${name_json//\"/\\\"}"
    printf '{"token":"%s","name":"%s"}' "${ONECLICK_TOKEN}" "${name_json}"
  fi
}

# Exchanges the registration token for the new Agent's identity and credential. The token travels
# only on curl's stdin. Prints "<agent_id>\n<agent_token>"; the token is consumed even if later steps fail.
oneclick_redeem_token() {
  local response status body code message endpoint=enroll
  [[ -z "${ONECLICK_REATTACH}" ]] || endpoint=reattach
  response="$(oneclick_token_body | \
    curl --silent --show-error --connect-timeout 10 --max-time 30 --request POST \
      --header 'Content-Type: application/json' --data-binary @- --write-out $'\n%{http_code}' \
      "${ONECLICK_SERVER}/api/v1/agent/${endpoint}")" || oneclick_die "could not reach the Server to register this Agent (if the Server did answer, the registration token may already have been used; generate a new command in the panel if the next attempt says so)" "连接 Server 失败。若重新接入命令已使用，请在面板重新生成。"
  unset ONECLICK_TOKEN
  ONECLICK_TOKEN=""
  status="${response##*$'\n'}"
  body="${response%$'\n'*}"
  if [[ "${status}" == 200 ]]; then
    local agent_id agent_token
    [[ "${body}" =~ \"agent_id\":\"([0-9a-f]{32})\" ]] || oneclick_die "the Server returned an unexpected registration response; the registration token may already have been used; generate a new command in the panel (注册 token 可能已被使用，请在面板重新生成命令)" "Server 返回了无法识别的响应。若重新接入命令已使用，请在面板重新生成。"
    agent_id="${BASH_REMATCH[1]}"
    [[ "${body}" =~ \"agent_token\":\"([A-Za-z0-9_-]{43})\" ]] || oneclick_die "the Server returned an unexpected registration response; the registration token may already have been used; generate a new command in the panel (注册 token 可能已被使用，请在面板重新生成命令)" "Server 返回了无法识别的响应。若重新接入命令已使用，请在面板重新生成。"
    agent_token="${BASH_REMATCH[1]}"
    printf '%s\n%s\n' "${agent_id}" "${agent_token}"
    return 0
  fi
  code=""
  [[ "${body}" =~ \"code\":\"([a-z_]+)\" ]] && code="${BASH_REMATCH[1]}"
  if [[ -n "${ONECLICK_REATTACH}" ]]; then
    case "${code}" in
      reattach_used|reattach_expired|reattach_revoked|reattach_invalid) die "重新接入命令已失效，请在面板重新生成" ;;
      *) die "Server 拒绝重新接入（HTTP ${status:-unknown}）。若重新接入命令已使用，请在面板重新生成。" ;;
    esac
  fi
  case "${code}" in
    enrollment_used) message="this registration token was already used; generate a new command in the panel" ;;
    enrollment_expired) message="this registration token has expired (tokens last 30 minutes); generate a new command in the panel" ;;
    enrollment_revoked) message="this registration token was revoked; generate a new command in the panel" ;;
    enrollment_invalid) message="the Server does not recognise this registration token" ;;
    enrollment_name_mismatch) message="PROBE_404_AGENT_NAME does not match the name the token was generated for" ;;
    *) message="the Server refused the registration (HTTP ${status:-unknown}); the registration token may already have been used; generate a new command in the panel (注册 token 可能已被使用，请在面板重新生成命令)" ;;
  esac
  die "Agent registration failed: ${message}"
}

install_agent() {
  ! openrc_role_residue agent || die "OpenRC Agent already exists; Alpine automatic upgrade is not supported yet (暂不支持)"
  ! server_residue_exists \
    || die "a Server installation or stale Server residue exists; run the current official uninstall server command before switching roles"
  if [[ -e "${AGENT_UNIT}" || -e "${CONFIG_DIRECTORY}/agent.env" || -e "${AGENT_BINARY}" \
    || -e "${AGENT_REMOVAL_WORKER_UNIT}" || -e "${AGENT_REMOVAL_FINALIZER_UNIT}" || -e "${AGENT_REMOVAL_WORKER_BINARY}" ]]; then
    [[ -z "${ONECLICK_SERVER}" ]] \
      || oneclick_die "a 404-probe Agent is already installed on this machine; refusing the one-click install (upgrade it from the panel or with the existing upgrade flow). The registration token was not used" "本机已有 404-probe Agent，请先卸载。重新接入命令尚未使用。"
    [[ -e "${AGENT_UNIT}" && -e "${CONFIG_DIRECTORY}/agent.env" && -e "${AGENT_BINARY}" ]] \
      || die "conflicting partial Agent installation found; no files were changed"
    bootstrap_existing_agent
    return
  fi
  [[ ! -e "${CONFIG_DIRECTORY}/agent.env" ]] || die "existing Agent configuration was found; refusing to overwrite it"
  [[ ! -e "${STATE_DIRECTORY}/agent.epoch" && ! -e "${STATE_DIRECTORY}/agent.epoch.lock" ]] \
    || die "existing Agent state was found; refusing to alter it"
  [[ ! -e "${AGENT_BINARY}" ]] || die "${AGENT_BINARY} already exists; refusing to overwrite it"
  # Environment checks come first: nothing is registered (no token spent) unless this machine can run the units.
  sandbox_prepare

  local server_url="${1:-}" enrollment credentials agent_id agent_token insecure_option permissions country_code
  if [[ -n "${ONECLICK_SERVER}" ]]; then
    server_url="${ONECLICK_SERVER}"
    credentials="$(oneclick_redeem_token)" || exit 1
    ONECLICK_TOKEN=""
    ONECLICK_REDEEMED=1
    agent_id="${credentials%%$'\n'*}"
    agent_token="${credentials#*$'\n'}"
    unset credentials
    if [[ -n "${ONECLICK_REATTACH}" ]]; then
      note "已使用重新接入命令绑定原设备。"
    else
      note "This Agent was registered with the Server as \"${ONECLICK_NAME}\"."
    fi
  else
    if [[ -z "${server_url}" ]]; then
      printf 'Server URL: ' >/dev/tty
      IFS= read -r server_url </dev/tty
    fi
    valid_agent_server_url "${server_url}" \
      || die "Server URL must be an HTTPS origin, or loopback HTTP, without credentials, path, query, or fragment"
    server_url="${server_url%/}"
    printf 'Enrollment value: ' >/dev/tty
    IFS= read -r -s enrollment </dev/tty
    printf '\n' >/dev/tty
    credentials="$(decode_enrollment_token "${enrollment}")"
    agent_id="${credentials%%$'\n'*}"
    agent_token="${credentials#*$'\n'}"
    unset enrollment credentials
  fi
  verify_agent_authentication "${server_url}" "${agent_token}"

  begin_install_transaction agent
  prepare_openrc_agent_sbin
  create_service_user
  prepare_directories
  if [[ ! -e "${INSTALL_HELPER}" ]]; then
    track_install_path "${INSTALL_HELPER}"
  fi
  install_local_helper
  if [[ "${INSTALL_INIT:-systemd}" != openrc ]]; then
    track_install_path "${SANDBOX_CONFIG}"
    sandbox_write_config
  fi
  track_install_path "${AGENT_BINARY}"
  download_binary agent "${AGENT_BINARY}"
	country_code=""
	if country_code="$("${AGENT_BINARY}" country-code lookup 2>/dev/null)"; then
		note "Agent egress country/region was identified once during installation as ${country_code}."
	else
		country_code=""
		note "Agent egress country/region could not be identified; installation will continue with an unknown location."
	fi
	if [[ -f /etc/sing-box/config.json && ! -L /etc/sing-box/config.json && "$(stat -c '%U' /etc/sing-box/config.json)" == root ]]; then
	  permissions="$(stat -c '%a' /etc/sing-box/config.json)"
	  if [[ "${permissions}" =~ ^[0-7]{3,4}$ ]] && (( (8#${permissions} & 022) == 0 )); then
	    track_install_path "${SELECTOR_ORDER_FILE}"
	    if "${AGENT_BINARY}" selector-order extract --config /etc/sing-box/config.json --output "${SELECTOR_ORDER_FILE}"; then
	      [[ -f "${SELECTOR_ORDER_FILE}" && ! -L "${SELECTOR_ORDER_FILE}" ]] \
	        || die "selector order extractor did not create a regular file"
	      chown -h root:"${SERVICE_USER}" "${SELECTOR_ORDER_FILE}"
	      chmod 0640 "${SELECTOR_ORDER_FILE}"
	      [[ "$(stat -c '%U:%G:%a' "${SELECTOR_ORDER_FILE}")" == "root:${SERVICE_USER}:640" ]] \
	        || die "selector order metadata ownership or mode is unsafe"
	      runuser -u "${SERVICE_USER}" -- test -r "${SELECTOR_ORDER_FILE}" \
	        || die "Agent service account cannot read selector order metadata"
	      if runuser -u "${SERVICE_USER}" -- test -w "${CONFIG_DIRECTORY}" \
	        || runuser -u "${SERVICE_USER}" -- test -w "${SELECTOR_ORDER_FILE}"; then
	        die "Agent service account can modify selector order metadata"
	      fi
	    else
	      rm -f -- "${SELECTOR_ORDER_FILE}"
	      note "sing-box selector order could not be extracted; Agent will use deterministic name order until configured locally."
	    fi
	  fi
	fi
  track_install_path "${CONFIG_DIRECTORY}/agent.env"
  write_private_file "${CONFIG_DIRECTORY}/agent.env" "PROBE_404_SERVER=${server_url}
PROBE_404_AGENT_ID=${agent_id}
PROBE_404_TOKEN=${agent_token}
PROBE_404_STATE=${STATE_DIRECTORY}/agent.epoch
PROBE_404_COUNTRY_CODE=${country_code}
PROBE_404_SELECTOR_ORDER=${SELECTOR_ORDER_FILE}
PROBE_404_SECURITY_EXPORT=${SECURITY_EXPORT_DIRECTORY}
PROBE_404_SECURITY_ACKS=${STATE_DIRECTORY}/agent.security-acks.json"

  insecure_option=""
  if [[ "${server_url}" == http://* ]]; then
    insecure_option=" --allow-insecure-http"
  fi
  if [[ "${INSTALL_INIT:-systemd}" == openrc ]]; then
    local openrc_insecure=0
    [[ -z "${insecure_option}" ]] || openrc_insecure=1
    install_openrc_business agent "${openrc_insecure}"
  else
  track_install_path "${AGENT_UNIT}"
  track_install_path "${AGENT_UPDATER_UNIT}"
	track_install_path "${AGENT_REMOVAL_WORKER_UNIT}"
	track_install_path "${AGENT_REMOVAL_FINALIZER_UNIT}"
	track_install_path "${SECURITY_SERVICE_UNIT}"
	track_install_path "${SECURITY_TIMER_UNIT}"
  [[ -d "${AGENT_UPDATER_STATE}" ]] || INSTALL_TRANSACTION_UPDATER_STATE_CREATED=1
  [[ -d "${SECURITY_STATE_DIRECTORY}" ]] || INSTALL_TRANSACTION_SECURITY_STATE_CREATED=1
  INSTALL_TRANSACTION_UNIT="404-probe-agent.service"
  render_agent_unit "${insecure_option}" >"${AGENT_UNIT}"
  chmod 0644 "${AGENT_UNIT}"
  install_agent_updater_unit
	install_agent_removal_worker_unit
	install_agent_removal_finalizer_unit
	install_security_collector
  systemctl daemon-reload
	# A collector that cannot start here (for example in a container) must not stop the Agent from installing.
	security_collector_activate
	sandbox_write_config
  systemctl enable --now 404-probe-agent-updater.service
  wait_for_service 404-probe-agent-updater.service
  systemctl enable --now 404-probe-agent.service
  wait_for_service 404-probe-agent.service
  fi

  verify_agent_authentication "${server_url}" "${agent_token}"
  unset agent_token
  commit_install_transaction
  if [[ "${PROBE_404_SETUP_ROOT_COLLECTOR:-}" != 1 ]]; then remove_disk_media_leftovers "${AGENT_BINARY}"; fi

  note "404-probe Agent is installed, running, and authenticated to the Server."
  if [[ "${INSTALL_INIT:-systemd}" == openrc ]]; then rc-service 404-probe-agent status || true
  else systemctl --no-pager --full status 404-probe-agent.service || true; fi
}

# Non-interactive Agent install: never reads /dev/tty. The token is only redeemed once every local
# precondition that can be checked up front has passed.
install_agent_oneclick() {
  require_root_linux_systemd
  oneclick_load_inputs
  ! server_residue_exists || die "a Server installation or stale Server residue exists; this machine cannot also become an Agent"
  ! agent_residue_exists \
    || oneclick_die "a 404-probe Agent (or its leftovers) is already installed on this machine; refusing the one-click install. Upgrade it from the panel, or run the uninstall command first. The registration token was not used" "本机已有 404-probe Agent 或残留，请先卸载。重新接入命令尚未使用。"
  install_agent ""
  if [[ "${PROBE_404_SETUP_ROOT_COLLECTOR:-}" == 1 ]]; then
    if [[ "${INSTALL_INIT}" == systemd ]]; then
      # A tested conditional would suppress errexit inside setup_root_collector.
      (
        trap - ERR
        set +e
        local collector_output collector_status
        collector_output="$( (set -e; setup_root_collector) 2>&1 )"
        collector_status=$?
        if (( collector_status != 0 )); then
          note "root 采集启用失败（${collector_output:-退出码 ${collector_status}}），Agent 已安装。以后可运行 404-probe-install setup-root-collector 重试。" >&2
          remove_disk_media_leftovers "${AGENT_BINARY}"
        elif [[ -n "${collector_output}" ]]; then
          printf '%s\n' "${collector_output}"
        fi
      )
    else
      note "已跳过 root 采集：仅 Debian 支持。"
    fi
  fi
}

install_agent_command() {
  require_root_linux_systemd
  [[ $# -eq 2 && "$1" == "--server" ]] \
    || die "usage: 404-probe-install agent --server <origin>"
  install_agent "$2"
}

run_server_enroll_token() { runuser -u "${SERVICE_USER}" -- "${SERVER_BINARY}" agent enroll-token "$1" --db "${SERVER_DATABASE}"; }

# Test machines only: creates a one-click registration token (the kind the panel's install command carries:
# single use, 30 minutes, bound to the name, counted in the pending limit) and writes it to a root-only
# file. The token is never printed; only the file path, the name and the expiry are.
oneclick_token() {
  local name="" output_path="" result token expires sanitized
  ha_use_panel "用「添加 Agent」添加设备"
  while (( $# > 0 )); do
    case "$1" in
      --output)
        [[ $# -ge 2 ]] || die "--output needs an absolute file path"
        output_path="$2"
        shift 2
        ;;
      -*) die "usage: 404-probe-install oneclick-token <agent-name> [--output /absolute/path]" ;;
      *)
        [[ -z "${name}" ]] || die "usage: 404-probe-install oneclick-token <agent-name> [--output /absolute/path]"
        name="$1"
        shift
        ;;
    esac
  done
  [[ -n "${name}" ]] || die "usage: 404-probe-install oneclick-token <agent-name> [--output /absolute/path]"
  [[ "${#name}" -le 128 && "${name}" != *[[:cntrl:]]* && "${name}" != [[:space:]]* && "${name}" != *[[:space:]] ]] \
    || die "Agent name must be 1-128 characters without control characters or surrounding spaces"
  [[ -x "${SERVER_BINARY}" && -f "${SERVER_DATABASE}" && -f "$(business_unit server)" ]] \
    || die "a local 404-probe Server installation was not found"
  if [[ -z "${output_path}" ]]; then
    sanitized="$(printf '%s' "${name}" | tr -c 'A-Za-z0-9._-' '_')"
    output_path="/root/oneclick-token-${sanitized}.token"
  fi
  [[ "${output_path}" == /* ]] || die "--output must be an absolute path"
  [[ -d "$(dirname "${output_path}")" ]] || die "the directory for the token file does not exist"
  [[ ! -e "${output_path}" && ! -L "${output_path}" ]] || die "${output_path} already exists; refusing to overwrite it"
  result="$(run_server_enroll_token "${name}")" || die "could not create the registration token"
  token="$(printf '%s\n' "${result}" | sed -n 's/^Token: //p')"
  expires="$(printf '%s\n' "${result}" | sed -n 's/^Expires: //p')"
  unset result
  [[ "${token}" =~ ^[A-Za-z0-9_-]{43}$ && -n "${expires}" ]] || die "the Server returned an unexpected registration token"
  ( umask 077; set -o noclobber; printf '%s\n' "${token}" >"${output_path}" ) || die "could not write the token file"
  unset token
  chown root:root "${output_path}" && chmod 600 "${output_path}" || die "could not secure the token file"
  printf 'Token file: %s\nName: %s\nExpires: %s\n' "${output_path}" "${name}" "${expires}"
}

enroll_agent() {
  require_root_linux_systemd
  [[ $# -eq 1 ]] || die "usage: 404-probe-install enroll <agent-name>"
  local agent_name="$1"
  ha_use_panel "用「添加 Agent」添加设备"
  [[ -n "${agent_name//[[:space:]]/}" && "${agent_name}" != *$'\n'* && "${agent_name}" != *$'\r'* ]] \
    || die "Agent name must not be empty or contain a newline"
  [[ "${agent_name}" != -* ]] || die "Agent name must not begin with a hyphen"
  [[ -x "${SERVER_BINARY}" && -f "${SERVER_DATABASE}" && -f "$(business_unit server)" ]] \
    || die "a local 404-probe Server installation was not found"

  local output agent_id agent_token payload enrollment
  output="$(runuser -u "${SERVICE_USER}" -- "${SERVER_BINARY}" agent add "${agent_name}" --db "${SERVER_DATABASE}")" \
    || die "could not create Agent"
  agent_id="$(printf '%s\n' "${output}" | sed -n 's/^Agent ID: //p')"
  agent_token="$(printf '%s\n' "${output}" | sed -n 's/^Token: //p')"
  [[ "${agent_id}" =~ ^[0-9a-f]{32}$ && "${agent_token}" =~ ^[A-Za-z0-9_-]{43}$ ]] \
    || die "Server returned unexpected Agent credentials"
  payload="$(printf '%s:%s' "${agent_id}" "${agent_token}" | base64 | tr '+/' '-_' | tr -d '=\n')"
  enrollment="${ENROLLMENT_PREFIX}${payload}"
  unset output agent_id agent_token payload

  printf '\nAgent %s was created.\n' "${agent_name}"
  printf 'Enrollment token (shown once; store it securely):\n%s\n' "${enrollment}"
  printf '\nPaste this value only at the hidden Agent installer prompt.\n'
  unset enrollment
}

confirm_uninstall() {
  local role="$1" confirmation="${2:-}" typed
  [[ -z "${confirmation}" || "${confirmation}" == "--confirm-delete-data" ]] \
    || die "unknown uninstall confirmation option: ${confirmation}"
  if [[ "${confirmation}" == "--confirm-delete-data" ]]; then return; fi
  [[ -r /dev/tty && -w /dev/tty ]] \
    || die "uninstall deletes all ${role} data; rerun with --confirm-delete-data for non-interactive use"
  printf 'This permanently deletes all 404-probe %s data. Type DELETE 404-probe %s: ' "${role}" "${role}" >/dev/tty
  IFS= read -r typed </dev/tty
  [[ "${typed}" == "DELETE 404-probe ${role}" ]] || die "uninstall confirmation did not match; nothing was removed"
}

remove_owned_tree() {
  local path="$1"
  validate_owned_tree "${path}"
  [[ ! -d "${path}" ]] || rm -rf -- "${path}"
}
validate_owned_tree() {
  local path="$1" component="" part owner
  local -a parts=()
  [[ "${path}" == /* && "${path}" != "/" ]] || die "managed directory path is unsafe: ${path}"
  IFS=/ read -r -a parts <<<"${path#/}"
  for part in "${parts[@]}"; do
    [[ -n "${part}" && "${part}" != "." && "${part}" != ".." ]] || die "managed directory path is unsafe: ${path}"
    component="${component}/${part}"
    [[ ! -L "${component}" ]] || die "refusing to traverse symlinked managed path: ${component}"
  done
  [[ ! -e "${path}" || -d "${path}" ]] || die "managed directory path is not a directory: ${path}"
  if [[ -d "${path}" ]]; then
    mountpoint -q -- "${path}" && die "refusing to remove mounted managed directory: ${path}"
    owner="$(stat -c '%U' -- "${path}")"
    [[ "${owner}" == root || "${owner}" == "${SERVICE_USER}" ]] || die "managed directory has unexpected owner: ${path}"
  fi
}
preflight_uninstall_trees() {
  local role="$1" path
	for path in "${CONFIG_DIRECTORY}" "${STATE_DIRECTORY}"; do validate_owned_tree "${path}"; done
  if [[ "${role}" == agent ]]; then
    for path in "${AGENT_UPDATER_STATE}" "${AGENT_REMOVAL_STATE_DIRECTORY}" "${SECURITY_STATE_DIRECTORY}" /run/404-probe; do validate_owned_tree "${path}"; done
  else
    for path in "${SERVER_UPGRADE_DIRECTORY}" "${SERVER_UPGRADE_LOCK_DIRECTORY}" "${STATE_DIRECTORY}/restore-staging"; do validate_owned_tree "${path}"; done
    if [[ "${2:-}" == "--confirm-delete-data" ]]; then validate_owned_tree "${SERVER_BACKUP_RECOVERY_DIRECTORY}"; fi
  fi
}

uninstall_role() {
  require_root_linux_systemd
  if [[ "${1:-}" == local-agent || ( "${1:-}" == agent && ! -e "${AGENT_UNIT}" && -e "${LOCAL_AGENT_UNIT}" ) ]]; then shift; uninstall_local_agent "$@"; return; fi
  [[ $# -ge 1 && $# -le 2 && ( "$1" == "server" || "$1" == "agent" ) ]] \
    || die "usage: 404-probe-install uninstall <server|agent> [--confirm-delete-data]"
  [[ ! -e "${HA_CONFIG_FILE:-}" ]] || die "这台机器开着主备，没有卸载。先运行 404-probe-install ha leave，再卸载"
  if [[ "${INSTALL_INIT:-systemd}" == openrc ]]; then openrc_uninstall "$@"; return; fi
  local role="$1"
  local unit="404-probe-${role}.service"
  local unit_path binary_path removal_pending=0
  confirm_uninstall "${role}" "${2:-}"
  id "${SERVICE_USER}" >/dev/null 2>&1 && validate_service_user
  preflight_uninstall_trees "${role}" "${2:-}"
  if [[ "${role}" == agent && ( -e "${AGENT_REMOVAL_REQUEST_FILE}" || -L "${AGENT_REMOVAL_REQUEST_FILE}" ) ]]; then
    [[ -d "${AGENT_REMOVAL_STATE_DIRECTORY}" && ! -L "${AGENT_REMOVAL_STATE_DIRECTORY}" \
      && "$(stat -c '%U:%G:%a' "${AGENT_REMOVAL_STATE_DIRECTORY}")" == "root:root:700" \
      && -f "${AGENT_REMOVAL_REQUEST_FILE}" && ! -L "${AGENT_REMOVAL_REQUEST_FILE}" \
      && "$(stat -c '%U:%G:%a' "${AGENT_REMOVAL_REQUEST_FILE}")" == "root:root:600" ]] \
      || die "Agent removal receipt state is unsafe; nothing was removed"
    removal_pending=1
  fi
  if [[ "${role}" == "server" ]]; then
    unit_path="${SERVER_UNIT}"
    binary_path="${SERVER_BINARY}"
    local restore_path="${SERVER_UNIT%/*}/404-probe-server-restore.path"
    local restore_service="${SERVER_UNIT%/*}/404-probe-server-restore.service"
    if [[ -e "${restore_path}" || -L "${restore_path}" || -e "${restore_service}" || -L "${restore_service}" ]]; then
      systemctl stop 404-probe-server-restore.path || die "could not stop the Server restore watcher"
      case "$(systemctl show -p ActiveState --value 404-probe-server-restore.service)" in
        inactive|failed) ;;
        *)
          systemctl start 404-probe-server-restore.path || true
          die "Server restore helper is busy; retry uninstall after it finishes"
          ;;
      esac
      systemctl disable 404-probe-server-restore.path || die "could not disable the Server restore watcher"
      rm -f -- "${restore_path}" "${restore_service}"
    fi
  else
    unit_path="${AGENT_UNIT}"
    binary_path="${AGENT_BINARY}"
  fi
  if [[ "${role}" == "agent" ]]; then
	if (( removal_pending == 0 )); then
	  if systemctl is-active --quiet "${AGENT_REMOVAL_WORKER_UNIT##*/}" \
	    || systemctl is-active --quiet "${AGENT_REMOVAL_FINALIZER_UNIT##*/}"; then
	    die "Agent removal executor is active without a receipt request; run recover-agent-removal first"
	  fi
	  systemctl disable "${AGENT_REMOVAL_WORKER_UNIT##*/}" "${AGENT_REMOVAL_FINALIZER_UNIT##*/}" >/dev/null 2>&1 || true
	fi
	if systemctl is-active --quiet 404-probe-security-collect.timer || systemctl is-active --quiet 404-probe-security-collect.service; then
	  systemctl stop 404-probe-security-collect.timer 404-probe-security-collect.service || die "could not stop security collector; nothing was removed"
	fi
	systemctl disable 404-probe-security-collect.timer >/dev/null 2>&1 || true
    if systemctl is-active --quiet 404-probe-agent-updater.service; then
      systemctl stop 404-probe-agent-updater.service || die "could not stop Agent updater; nothing was removed"
    fi
    systemctl disable 404-probe-agent-updater.service >/dev/null 2>&1 || true
  fi
  if systemctl is-active --quiet "${unit}"; then
    systemctl stop "${unit}" || die "could not stop ${unit}; nothing was removed"
  fi
  systemctl disable "${unit}" >/dev/null 2>&1 || true
  if systemctl is-active --quiet "${unit}"; then
    die "${unit} is still active; nothing was removed"
  fi
  if [[ "${role}" == agent ]]; then uninstall_root_collector "${ROOT_COLLECTOR_STATE}" "${SERVICE_USER}"; fi
  rm -f -- "${unit_path}"
  rm -f -- "${binary_path}"
  if [[ "${role}" == "agent" ]]; then
    rm -f -- "${STATE_DIRECTORY}/root-collector-request.json" "${STATE_DIRECTORY}/benchmark.json"
    remove_benchmark_temporary_files "${STATE_DIRECTORY}"
    rm -f -- "${CONFIG_DIRECTORY}/agent.env" "${CONFIG_DIRECTORY}/sandbox.conf" \
      "${STATE_DIRECTORY}/agent.epoch" "${STATE_DIRECTORY}/agent.epoch.lock" "${STATE_DIRECTORY}/agent.security-acks.json" \
      "${AGENT_UPDATER_UNIT}" "${AGENT_UPDATER_SOCKET}" \
	  "${SECURITY_SERVICE_UNIT}" "${SECURITY_TIMER_UNIT}" \
      "/usr/local/bin/.404-probe-agent.bootstrap" "/usr/local/bin/.404-probe-agent.candidate" "/usr/local/bin/.404-probe-agent.previous"
	if (( removal_pending == 0 )); then
	  systemctl disable "${AGENT_REMOVAL_WORKER_UNIT##*/}" "${AGENT_REMOVAL_FINALIZER_UNIT##*/}" >/dev/null 2>&1 || true
	  rm -f -- "${AGENT_REMOVAL_WORKER_UNIT}" "${AGENT_REMOVAL_FINALIZER_UNIT}" "${AGENT_REMOVAL_WORKER_BINARY}"
	  remove_owned_tree "${AGENT_UPDATER_STATE}"
	fi
    remove_owned_tree "${SECURITY_STATE_DIRECTORY}"
    remove_owned_tree /run/404-probe
    rm -f -- "${SELECTOR_ORDER_FILE}"
    remove_disk_probe_file
  else
    rm -f -- "${CONFIG_DIRECTORY}/server.env" "${CONFIG_DIRECTORY}/control.token" "${CONFIG_DIRECTORY}/web-password.hash" \
      "${SERVER_DATABASE}" "${SERVER_DATABASE}-wal" "${SERVER_DATABASE}-shm" \
      "${SERVER_UPGRADE_CANDIDATE}" /usr/local/bin/.404-probe-server.previous \
      "${SERVER_UPGRADE_HELPER_CANDIDATE}"
    rm -f -- "${STATE_DIRECTORY}/restore-result.json" "${STATE_DIRECTORY}/restore-outcome.json"
    remove_owned_tree "${STATE_DIRECTORY}/restore-staging"
    remove_update_check_cache
    remove_owned_tree "${SERVER_UPGRADE_DIRECTORY}"
    remove_owned_tree "${SERVER_UPGRADE_LOCK_DIRECTORY}"
    if [[ "${2:-}" == "--confirm-delete-data" ]]; then remove_owned_tree "${SERVER_BACKUP_RECOVERY_DIRECTORY}"; fi
    remove_nearby_leftovers
  fi
  rmdir --ignore-fail-on-non-empty "${CONFIG_DIRECTORY}" "${STATE_DIRECTORY}" 2>/dev/null || true
  systemctl daemon-reload
  if ! server_residue_exists && [[ ! -e "${AGENT_UNIT}" && ! -d "${CONFIG_DIRECTORY}" && ! -d "${STATE_DIRECTORY}" \
    && ! -d "${AGENT_UPDATER_STATE}" && ! -d "${SECURITY_STATE_DIRECTORY}" ]]; then
    remove_service_account_for_uninstall
  fi
	if ! server_residue_exists && [[ ! -e "${SERVER_UNIT}" && ! -e "${AGENT_UNIT}" ]] && [[ ! -e "${LOCAL_AGENT_UNIT}" ]] && (( removal_pending == 0 )); then
	  rm -f -- "${INSTALL_HELPER}"
	fi
  note "Uninstalled ${role} and removed its managed data. Re-running the official version-pinned uninstall is safe."
  printf 'Preserved systemd journal history and any unrecognized files.\n'
}

json_string_field() {
  local json="$1" field="$2"
  printf '%s\n' "${json}" | sed -n "s/.*\"${field}\":\"\([^\"]*\)\".*/\1/p"
}

compare_versions() {
  local left="$1" right="$2" lmajor lminor lpatch rmajor rminor rpatch lbase rbase lkind=2 rkind=2 ln=0 rn=0 comparison pair
  release_version "${left}" && release_version "${right}" || return 2
  lbase="${left%%-*}"; rbase="${right%%-*}"
  IFS=. read -r lmajor lminor lpatch <<<"${lbase#v}"
  IFS=. read -r rmajor rminor rpatch <<<"${rbase#v}"
  for pair in "${lmajor}:${rmajor}" "${lminor}:${rminor}" "${lpatch}:${rpatch}"; do
    comparison="$(compare_release_numbers "${pair%%:*}" "${pair#*:}")"
    [[ "${comparison}" == 0 ]] || { printf '%s\n' "${comparison}"; return; }
  done
  if [[ "${left}" == *-beta.* ]]; then lkind=0; ln="${left##*-beta.}"; elif [[ "${left}" == *-rc.* ]]; then lkind=1; ln="${left##*-rc.}"; fi
  if [[ "${right}" == *-beta.* ]]; then rkind=0; rn="${right##*-beta.}"; elif [[ "${right}" == *-rc.* ]]; then rkind=1; rn="${right##*-rc.}"; fi
  comparison="$(compare_release_numbers "${lkind}" "${rkind}")"
  [[ "${comparison}" == 0 ]] || { printf '%s\n' "${comparison}"; return; }
  compare_release_numbers "${ln}" "${rn}"
}

compare_release_numbers() {
  if [[ ${#1} -lt ${#2} ]]; then printf '%s\n' -1
  elif [[ ${#1} -gt ${#2} ]]; then printf '%s\n' 1
  elif [[ "$1" == "$2" ]]; then printf '%s\n' 0
  elif LC_ALL=C test "$1" \< "$2"; then printf '%s\n' -1
  else printf '%s\n' 1; fi
}

download_server_upgrade_candidate() (
  local target="$1" architecture asset temporary_directory checksum_line version_json candidate_version candidate_commit release_json release_commit
  architecture="$(detect_architecture)"
  asset="404-probe-server-linux-${architecture}"
  temporary_directory="$(mktemp -d)"
  trap 'rm -rf -- "${temporary_directory}"' EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
  if [[ -n "${PROBE_404_LOCAL_ASSET_DIRECTORY:-}" ]]; then
    for name in "${asset}" SHA256SUMS RELEASE-METADATA.json; do
      [[ -f "${PROBE_404_LOCAL_ASSET_DIRECTORY}/${name}" && ! -L "${PROBE_404_LOCAL_ASSET_DIRECTORY}/${name}" ]] \
        || die "local release asset not found or unsafe: ${name}"
      cp -- "${PROBE_404_LOCAL_ASSET_DIRECTORY}/${name}" "${temporary_directory}/${name}"
    done
  else
    for name in "${asset}" SHA256SUMS RELEASE-METADATA.json; do
      download_release_asset "${target}" "${name}" "${temporary_directory}/${name}" \
        || die "could not download ${name} (${target}) from official entries"
    done
  fi
  checksum_line="$(grep -E "^[[:xdigit:]]{64}  ${asset}$" "${temporary_directory}/SHA256SUMS" || true)"
  [[ "$(printf '%s\n' "${checksum_line}" | grep -c .)" -eq 1 ]] || die "SHA256SUMS does not authenticate ${asset} exactly once"
  (cd "${temporary_directory}" && printf '%s\n' "${checksum_line}" | sha256sum --check --strict -) \
    || die "SHA256 verification failed for ${asset}"
  install -m 0755 -o root -g root "${temporary_directory}/${asset}" "${SERVER_UPGRADE_CANDIDATE}"
  release_json="$("${SERVER_UPGRADE_CANDIDATE}" release verify --version "${target}" \
    --metadata "${temporary_directory}/RELEASE-METADATA.json" --checksums "${temporary_directory}/SHA256SUMS" \
    --asset "${temporary_directory}/${asset}")" || die "strict release metadata verification failed"
  release_commit="$(json_string_field "${release_json}" commit)"
  version_json="$("${SERVER_UPGRADE_CANDIDATE}" version --json)" || die "candidate does not provide Server version JSON"
  candidate_version="$(json_string_field "${version_json}" version)"
  candidate_commit="$(json_string_field "${version_json}" commit)"
  [[ "${candidate_version}" == "${target}" && "${candidate_commit}" =~ ^[0-9a-f]{40}$ && "${version_json}" == *'"dirty":false'* ]] \
    || die "candidate build identity is invalid"
  [[ "${release_commit}" == "${candidate_commit}" ]] \
    || die "candidate commit does not match release metadata"
)

identify_installed_server_version() {
  local version_json version
  if version_json="$("${SERVER_BINARY}" version --json 2>/dev/null)"; then
    version="$(json_string_field "${version_json}" version)"
    release_version "${version}" && [[ "${version_json}" == *'"dirty":false'* ]] \
      || die "server_version_unrecognized: installed Server returned an untrusted build identity; this release cannot be installed directly; first upgrade with install.sh from release v1.8.5 (PROBE_404_VERSION=v1.8.5); if that installer also reports that your version is too old, follow its instructions to upgrade step by step; no files were changed"
    printf '%s\n' "${version}"
    return
  fi
  die "server_version_unrecognized: installed Server build cannot be identified safely; this release cannot be installed directly; first upgrade with install.sh from release v1.8.5 (PROBE_404_VERSION=v1.8.5); if that installer also reports that your version is too old, follow its instructions to upgrade step by step; no files were changed"
}

# Update before each release according to the supported upgrade window.
require_supported_server_version() {
  local comparison
  comparison="$(compare_versions "$1" v1.8.5)" \
    || die "server_version_unrecognized: installed Server version is invalid; this release cannot be installed directly; first upgrade with install.sh from release v1.8.5 (PROBE_404_VERSION=v1.8.5); if that installer also reports that your version is too old, follow its instructions to upgrade step by step; no files were changed"
  [[ "${comparison}" != -1 ]] \
    || die "server_version_too_old: installed Server $1 is older than the supported window; this release cannot be installed directly; first upgrade with install.sh from release v1.8.5 (PROBE_404_VERSION=v1.8.5); if that installer also reports that your version is too old, follow its instructions to upgrade step by step; no files were changed"
}

write_server_upgrade_state() {
  local phase="$1" active="$2" enabled="$3" target="$4" temporary
  temporary="${SERVER_UPGRADE_STATE}.new"
  printf 'phase=%s\noriginal_active=%s\noriginal_enabled=%s\ntarget=%s\n' \
    "${phase}" "${active}" "${enabled}" "${target}" >"${temporary}" || return 1
  chmod 0600 "${temporary}" || return 1
  sync -f "${temporary}" || return 1
  mv -f -- "${temporary}" "${SERVER_UPGRADE_STATE}" || return 1
  sync -f "${SERVER_UPGRADE_STATE}" || return 1
  sync -f "${SERVER_UPGRADE_DIRECTORY}" || return 1
}

clear_server_upgrade_state() {
  local content
  content="$(<"${SERVER_UPGRADE_STATE}")" || return 1
  rm -f -- "${SERVER_UPGRADE_STATE}" || return 1
  if ! sync -f "${SERVER_UPGRADE_DIRECTORY}"; then
    printf '%s\n' "${content}" >"${SERVER_UPGRADE_STATE}" || true
    chmod 0600 "${SERVER_UPGRADE_STATE}" || true
    sync -f "${SERVER_UPGRADE_STATE}" >/dev/null 2>&1 || true
    return 1
  fi
}

server_upgrade_state_value() {
  local key="$1"
  sed -n "s/^${key}=//p" "${SERVER_UPGRADE_STATE}"
}

database_has_open_handles() {
  local fd resolved target
  for fd in /proc/[0-9]*/fd/*; do
    [[ -e "${fd}" ]] || continue
    resolved="$(readlink -f "${fd}" 2>/dev/null || true)"
    for target in "${SERVER_DATABASE}" "${SERVER_DATABASE}-wal" "${SERVER_DATABASE}-shm"; do
      [[ "${resolved}" != "${target}" ]] || return 0
    done
  done
  return 1
}

existing_regular_files_kb() {
  local path bytes=0 size
  for path in "$@"; do
    [[ -e "${path}" ]] || continue
    [[ -f "${path}" && ! -L "${path}" ]] || return 1
    size="$(stat -c '%s' "${path}")" || return 1
    [[ "${size}" =~ ^[0-9]+$ ]] || return 1
    bytes=$((bytes + size))
  done
  printf '%s\n' "$(((bytes + 1023) / 1024))"
}

create_server_upgrade_backup_manifest() {
  local backup="$1" file
  tar -cpf "${backup}/config.tar" -C "${backup}" config || return 1
  : >"${backup}/database-files" || return 1
  for file in 404-probe.db 404-probe.db-wal 404-probe.db-shm; do
    [[ ! -e "${backup}/database/${file}" ]] || printf '%s\n' "${file}" >>"${backup}/database-files" || return 1
  done
  (
    cd "${backup}" || exit 1
    sha256sum server-binary server.service config.tar database-files helper-state || exit 1
    [[ "$(<helper-state)" != 1 ]] || sha256sum install-helper || exit 1
    if [[ -e local-agent-binary ]]; then sha256sum local-agent-binary local-agent-active || exit 1; fi
    while IFS= read -r file; do sha256sum "database/${file}" || exit 1; done <database-files
  ) >"${backup}/SHA256SUMS" || return 1
  chmod 0600 "${backup}/config.tar" "${backup}/database-files" "${backup}/helper-state" "${backup}/SHA256SUMS" || return 1
  sync -f "${backup}/server-binary" "${backup}/server.service" "${backup}/config.tar" \
    "${backup}/database-files" "${backup}/helper-state" "${backup}/SHA256SUMS" "${backup}/database/404-probe.db" || return 1
  [[ "$(<"${backup}/helper-state")" != 1 ]] || sync -f "${backup}/install-helper" || return 1
  if [[ -e "${backup}/local-agent-binary" ]]; then sync -f "${backup}/local-agent-binary" "${backup}/local-agent-active" || return 1; fi
  sync -f "${backup}" "${backup}/database" || return 1
}

verify_server_upgrade_backup() {
  local backup="$1" file expected_lines=5 actual_lines expected_names actual_names helper_state
  [[ -d "${backup}" && ! -L "${backup}" && "$(stat -c '%U:%G:%a' "${backup}")" == root:root:700 ]] || return 1
  [[ -d "${backup}/database" && ! -L "${backup}/database" ]] || return 1
  for file in complete server-binary server.service config.tar database-files helper-state SHA256SUMS database/404-probe.db; do
    [[ -f "${backup}/${file}" && ! -L "${backup}/${file}" ]] || return 1
  done
  helper_state="$(<"${backup}/helper-state")" || return 1
  [[ "${helper_state}" =~ ^[01]$ ]] || return 1
  if [[ "${helper_state}" == 1 ]]; then
    [[ -f "${backup}/install-helper" && ! -L "${backup}/install-helper" ]] || return 1
    expected_lines=$((expected_lines + 1))
  else
    [[ ! -e "${backup}/install-helper" ]] || return 1
  fi
  if [[ -e "${backup}/local-agent-binary" || -e "${backup}/local-agent-active" ]]; then
    validate_installed_binary "${backup}/local-agent-binary" || return 1
    [[ -f "${backup}/local-agent-active" && ! -L "${backup}/local-agent-active" ]] || return 1
    [[ "$(<"${backup}/local-agent-active")" =~ ^[01]$ ]] || return 1
    expected_lines=$((expected_lines + 2))
  fi
  [[ "$(sed -n '1p' "${backup}/database-files")" == 404-probe.db ]] || return 1
  [[ "$(grep -Ec '^404-probe\.db(-wal|-shm)?$' "${backup}/database-files")" -eq "$(grep -c . "${backup}/database-files")" ]] || return 1
  [[ "$(sort -u "${backup}/database-files" | grep -c .)" -eq "$(grep -c . "${backup}/database-files")" ]] || return 1
  for file in 404-probe.db 404-probe.db-wal 404-probe.db-shm; do
    if [[ -e "${backup}/database/${file}" ]]; then
      grep -Fxq "${file}" "${backup}/database-files" || return 1
    elif grep -Fxq "${file}" "${backup}/database-files"; then
      return 1
    fi
  done
  while IFS= read -r file; do
    [[ -f "${backup}/database/${file}" && ! -L "${backup}/database/${file}" ]] || return 1
    expected_lines=$((expected_lines + 1))
  done <"${backup}/database-files"
  for file in "${backup}/database"/*; do
    [[ -e "${file}" ]] || continue
    [[ -f "${file}" && ! -L "${file}" ]] || return 1
    grep -Fxq "$(basename "${file}")" "${backup}/database-files" || return 1
  done
  actual_lines="$(grep -Ec '^[[:xdigit:]]{64} [ *](server-binary|server\.service|config\.tar|database-files|helper-state|install-helper|local-agent-binary|local-agent-active|database/404-probe\.db(-wal|-shm)?)$' "${backup}/SHA256SUMS")"
  [[ "${actual_lines}" -eq "${expected_lines}" && "${actual_lines}" -eq "$(grep -c . "${backup}/SHA256SUMS")" ]] || return 1
  expected_names="$({ printf '%s\n' server-binary server.service config.tar database-files helper-state; [[ "${helper_state}" != 1 ]] || printf '%s\n' install-helper; if [[ -e "${backup}/local-agent-binary" ]]; then printf '%s\n' local-agent-binary local-agent-active; fi; while IFS= read -r file; do printf 'database/%s\n' "${file}"; done <"${backup}/database-files"; } | sort)" || return 1
  actual_names="$(awk '{name=$2; sub(/^\*/, "", name); print name}' "${backup}/SHA256SUMS" | sort)" || return 1
  [[ "${actual_names}" == "${expected_names}" ]] || return 1
  (cd "${backup}" && sha256sum --check --strict SHA256SUMS >/dev/null) || return 1
}

# Compare the complete restored file set before SQLite can rebuild sidecars.
verify_restored_server_files() {
  local backup="$1" file expected actual
  for file in 404-probe.db 404-probe.db-wal 404-probe.db-shm; do
    if grep -Fxq "${file}" "${backup}/database-files"; then
      [[ -f "${STATE_DIRECTORY}/${file}" && ! -L "${STATE_DIRECTORY}/${file}" ]] || return 1
      expected="$(sha256sum "${backup}/database/${file}" | awk '{print $1}')" || return 1
      actual="$(sha256sum "${STATE_DIRECTORY}/${file}" | awk '{print $1}')" || return 1
      [[ "${actual}" == "${expected}" ]] || return 1
      sync -f "${STATE_DIRECTORY}/${file}" || return 1
    else
      [[ ! -e "${STATE_DIRECTORY}/${file}" && ! -L "${STATE_DIRECTORY}/${file}" ]] || return 1
    fi
  done
  [[ -f "${SERVER_BINARY}" && ! -L "${SERVER_BINARY}" ]] || return 1
  expected="$(sha256sum "${backup}/server-binary" | awk '{print $1}')" || return 1
  actual="$(sha256sum "${SERVER_BINARY}" | awk '{print $1}')" || return 1
  [[ "${actual}" == "${expected}" ]]
}

# Shared by recovery and by the normal upgrade: after a start, the Server must stay up for at least five
# seconds on the same PID and the same installed executable while HTTP keeps answering 401.
verify_server_stable_readiness() {
  local listen origin expected pid current_pid executable status_code observation
  listen="$(sed -n "s#^ExecStart=${SERVER_BINARY} serve --listen \([^ ]*\) .*#\1#p" "${SERVER_UNIT}")" || return 1
  [[ "$(printf '%s\n' "${listen}" | grep -c .)" -eq 1 ]] || return 1
  if [[ "${listen}" =~ ^(127\.0\.0\.1|localhost):([0-9]{1,5})$ || "${listen}" =~ ^\[::1\]:([0-9]{1,5})$ ]]; then
    origin="http://${listen}"
  else
    return 1
  fi
  expected="$(sha256sum "${SERVER_BINARY}" | awk '{print $1}')" || return 1
  # Keep the existing readiness helper's exit inside a subshell so recovery
  # can stop a failed service and retain its pending transaction.
  (wait_for_server_readiness 404-probe-server.service "${origin}") || return 1
  pid="$(systemctl show -p MainPID --value 404-probe-server.service)" || return 1
  [[ "${pid}" =~ ^[1-9][0-9]*$ ]] || return 1
  # Type=simple accepting start is not health. Require the same original
  # executable and HTTP readiness throughout at least five seconds.
  for observation in {0..10}; do
    systemctl is-active --quiet 404-probe-server.service || return 1
    current_pid="$(systemctl show -p MainPID --value 404-probe-server.service)" || return 1
    [[ "${current_pid}" == "${pid}" ]] || return 1
    executable="$(readlink -f "/proc/${pid}/exe" 2>/dev/null || true)"
    [[ "${executable}" == "${SERVER_BINARY}" && "/proc/${pid}/exe" -ef "${SERVER_BINARY}" ]] || return 1
    [[ "$(sha256sum "/proc/${pid}/exe" | awk '{print $1}')" == "${expected}" ]] || return 1
    status_code="$(curl --silent --output /dev/null --write-out '%{http_code}' --connect-timeout 1 --max-time 1 --request POST \
      "${origin}/api/v1/agent/jobs/claim" || true)"
    [[ "${status_code}" == 401 ]] || return 1
    (( observation == 10 )) || sleep 0.5
  done
}

# Copy the Server database files and binary back from the verified backup. Safe to repeat after any
# interruption: everything is staged as .restore files first, leftovers of an earlier attempt are discarded,
# and the live names only change through rm of stale sidecars and atomic mv.
restore_server_files_from_backup() {
  local backup="$1" file restore_temporary
  rm -f -- "${STATE_DIRECTORY}/404-probe.db.restore" "${STATE_DIRECTORY}/404-probe.db-wal.restore" \
    "${STATE_DIRECTORY}/404-probe.db-shm.restore" "${SERVER_BINARY}.restore" || return 1
  while IFS= read -r file; do
    cp -a -- "${backup}/database/${file}" "${STATE_DIRECTORY}/${file}.restore" || return 1
  done <"${backup}/database-files"
  sync -f "${STATE_DIRECTORY}" || return 1
  # Remove every live database file first so that no WAL/SHM written by a newer or restarted Server can pair
  # with the restored database, then move the staged files into place.
  rm -f -- "${SERVER_DATABASE}" "${SERVER_DATABASE}-wal" "${SERVER_DATABASE}-shm" || return 1
  while IFS= read -r file; do
    mv -f -- "${STATE_DIRECTORY}/${file}.restore" "${STATE_DIRECTORY}/${file}" || return 1
  done <"${backup}/database-files"
  restore_temporary="${SERVER_BINARY}.restore"
  cp -a -- "${backup}/server-binary" "${restore_temporary}" || return 1
  mv -f -- "${restore_temporary}" "${SERVER_BINARY}" || return 1
  sync -f "${SERVER_BINARY}" "${SERVER_DATABASE}" || return 1
  sync -f "${STATE_DIRECTORY}" "$(dirname "${SERVER_BINARY}")" || return 1
}

restore_server_upgrade() {
  reject_openrc_deferred Server-upgrade-recovery
  local phase active enabled target helper_restore_temporary helper_state
  [[ -f "${SERVER_UPGRADE_STATE}" && ! -L "${SERVER_UPGRADE_STATE}" ]] || return 1
  phase="$(server_upgrade_state_value phase)" || return 1
  active="$(server_upgrade_state_value original_active)" || return 1
  enabled="$(server_upgrade_state_value original_enabled)" || return 1
  target="$(server_upgrade_state_value target)" || return 1
  [[ "${active}" =~ ^[01]$ && "${enabled}" =~ ^[01]$ ]] || return 1
  release_version "${target}" || return 1
  systemctl stop 404-probe-server.service >/dev/null 2>&1 || true
  if systemctl is-active --quiet 404-probe-server.service; then
    printf '404-probe installer: recovery stopped because the Server could not be stopped\n' >&2
    return 1
  fi
  case "${phase}" in
    prepared|stopped-unbacked) ;;
    backup-complete|migration-started|binary-replaced|candidate-started|helper-replaced)
      verify_server_upgrade_backup "${SERVER_UPGRADE_BACKUP}" || {
        printf '404-probe installer: backup is incomplete; leaving the Server stopped and preserving recovery files\n' >&2
        return 1
      }
      # Every phase restores from the verified backup. backup-complete used to skip this and only compared the
      # live files, but a recovery that already started the old Server (which writes WAL/SHM) and then failed or
      # was interrupted leaves files that no longer match, and the retry could never succeed.
      restore_server_files_from_backup "${SERVER_UPGRADE_BACKUP}" || return 1
      verify_restored_server_files "${SERVER_UPGRADE_BACKUP}" || {
        printf '404-probe installer: restored Server/database files do not match the protected backup; recovery remains pending\n' >&2
        return 1
      }
      helper_state="$(<"${SERVER_UPGRADE_BACKUP}/helper-state")" || return 1
      rm -f -- "${INSTALL_HELPER}.restore" || return 1
      if [[ "${helper_state}" == 1 ]]; then
        helper_restore_temporary="${INSTALL_HELPER}.restore"
        cp -a -- "${SERVER_UPGRADE_BACKUP}/install-helper" "${helper_restore_temporary}" || return 1
        mv -f -- "${helper_restore_temporary}" "${INSTALL_HELPER}" || return 1
        sync -f "${INSTALL_HELPER}" || return 1
      else
        rm -f -- "${INSTALL_HELPER}" || return 1
      fi
      sync -f "$(dirname "${INSTALL_HELPER}")" || return 1
      if [[ -e "${SERVER_UPGRADE_BACKUP}/local-agent-binary" ]]; then
        install_local_agent_upgrade "${SERVER_UPGRADE_BACKUP}/local-agent-binary" "$(<"${SERVER_UPGRADE_BACKUP}/local-agent-active")" || return 1
      fi
      ;;
    *) return 1 ;;
  esac
  # The restored files are the verified backup, byte for byte: restore_server_files_from_backup copied them and
  # verify_restored_server_files has just compared the SHA-256 of the database, its WAL, its SHM and the Server
  # binary with the backup, which itself passed verify_server_upgrade_backup (also SHA-256). A restored database
  # that is identical to the backup is as readable as it was before the upgrade, so that is the success criterion.
  # The restored (older) Server binary is no longer asked to read the database: its `database verify` has a fixed
  # 30 second limit that a larger database exceeds, and failing there would leave a correct restore pending.
  # The phases that restore nothing (prepared, stopped-unbacked) never touched the database: the migration starts
  # only after backup-complete.
  if (( enabled != 0 )); then systemctl enable 404-probe-server.service >/dev/null || return 1
  else systemctl disable 404-probe-server.service >/dev/null || return 1; fi
  if (( active != 0 )); then
    if ! systemctl start 404-probe-server.service || ! verify_server_stable_readiness; then
      systemctl stop 404-probe-server.service >/dev/null 2>&1 || true
      if systemctl is-active --quiet 404-probe-server.service; then
        printf '404-probe installer: recovered Server failed health verification and could not be stopped; recovery remains pending\n' >&2
      else
        printf '404-probe installer: recovered Server failed health verification; left stopped with recovery pending\n' >&2
      fi
      return 1
    fi
  else
    systemctl is-active --quiet 404-probe-server.service && return 1
  fi
  clear_server_upgrade_state || return 1
  rm -f -- "${SERVER_UPGRADE_CANDIDATE}" "${SERVER_UPGRADE_DIRECTORY}/local-agent.candidate" || return 1
  rm -f -- "${SERVER_UPGRADE_HELPER_CANDIDATE}" || return 1
  rm -rf -- "${STATE_DIRECTORY}/.404-probe-upgrade-staging" || return 1
  return 0
}

server_upgrade_trap() {
  local status="$1"
  trap - EXIT HUP INT TERM
  if (( status != 0 )) && [[ -f "${SERVER_UPGRADE_STATE}" ]]; then
    if (( ${restore_units_added:-0} )); then
      systemctl disable --now 404-probe-server-restore.path >/dev/null 2>&1 || true
      rm -f -- "${SERVER_UNIT%/*}/404-probe-server-restore.path" "${SERVER_UNIT%/*}/404-probe-server-restore.service"
      systemctl daemon-reload >/dev/null 2>&1 || true
    fi
    printf '\n404-probe installer: upgrade failed; restoring the pre-upgrade Server state...\n' >&2
    if ! restore_server_upgrade; then
      printf '404-probe installer: automatic recovery is incomplete. Leave the Server stopped and preserve %s.\n' "${SERVER_UPGRADE_DIRECTORY}" >&2
    fi
  fi
  exit "${status}"
}

acquire_server_operation_lock() {
  if [[ -e "${SERVER_UPGRADE_LOCK_DIRECTORY}" ]]; then
    [[ -d "${SERVER_UPGRADE_LOCK_DIRECTORY}" && ! -L "${SERVER_UPGRADE_LOCK_DIRECTORY}" \
      && "$(stat -c '%U:%G:%a' "${SERVER_UPGRADE_LOCK_DIRECTORY}")" == "root:root:700" ]] \
      || die "Server upgrade lock directory is unsafe"
  else
    install -d -m 0700 -o root -g root "${SERVER_UPGRADE_LOCK_DIRECTORY}"
  fi
  if [[ ! -e "${SERVER_UPGRADE_LOCK}" && ! -L "${SERVER_UPGRADE_LOCK}" ]]; then
    (umask 077; set -C; : >"${SERVER_UPGRADE_LOCK}") 2>/dev/null || [[ -f "${SERVER_UPGRADE_LOCK}" ]] \
      || die "could not create the Server upgrade lock"
  fi
  [[ -f "${SERVER_UPGRADE_LOCK}" && ! -L "${SERVER_UPGRADE_LOCK}" \
    && "$(stat -c '%U:%G:%a' "${SERVER_UPGRADE_LOCK}")" == "root:root:600" ]] \
    || die "Server upgrade lock file is unsafe"
  exec 9<>"${SERVER_UPGRADE_LOCK}"
  flock -n 9 || die "another Server upgrade or Web password reset is already running"
}

install_local_agent_upgrade() (
  local binary="$1" active="$2" stage
  stage="$(mktemp "${LOCAL_AGENT_BINARY}.XXXXXXXX")" || return 1
  trap 'rm -f -- "${stage}"' EXIT
  install -m 0755 -- "${binary}" "${stage}" || return 1
  sync -f "${stage}" || return 1
  mv -fT -- "${stage}" "${LOCAL_AGENT_BINARY}" || return 1
  sync -f "$(dirname "${LOCAL_AGENT_BINARY}")" || return 1
  if [[ "${active}" == 1 ]]; then
    systemctl restart "${LOCAL_AGENT_UNIT##*/}" || return 1
    sleep 1
    systemctl is-active --quiet "${LOCAL_AGENT_UNIT##*/}" || return 1
  fi
)

# Only the standby of a HA pair is upgraded in place: it has no database, so its
# programs are swapped while the HA daemon is stopped. The daemon is started
# again however this ends; old programs come back unless this node took over.
upgrade_ha_server() (
  local current target comparison role answer local_stage="" finished=0 previous="${SERVER_UPGRADE_DIRECTORY}/ha-previous"
  [[ -x "${SERVER_BINARY}" && -f "${SERVER_UNIT}" ]] || die "本机的主备安装不完整，运行 404-probe-install ha leave 后重新加入"
  acquire_server_operation_lock
  current="$(identify_installed_server_version)" || exit 1
  role="$("${SERVER_BINARY}" ha role)" || die "无法确认本机是当班机还是备机，没有升级。检查网络后重试"
  if [[ "${role}" == primary ]]; then
    printf '%s\n' "本机是当班机，主备模式下只能升级备机。按顺序做：" \
      "1. 在备机上升级" \
      "2. 在备机上运行 404-probe-install ha takeover" \
      "3. 回到这台机器（这时已是备机）升级" \
      "4. 想切回来，在这台运行 404-probe-install ha takeover" >&2
    exit 1
  fi
  [[ "${role}" == standby ]] || die "无法识别本机的主备角色，没有升级"
  target="$(target_version)"
  comparison="$(compare_versions "${current}" "${target}")"
  [[ "${comparison}" != 1 ]] || die "refusing to downgrade Server ${current} to ${target}"
  if [[ "${comparison}" == 0 ]] && systemctl is-active --quiet 404-probe-ha.service \
    && { [[ ! -e "${LOCAL_AGENT_UNIT}" ]] || [[ "$("${LOCAL_AGENT_BINARY}" version)" == "${target}" ]]; }; then
    note "404-probe 备机已经是 ${target}，没有改动。"
    exit 0
  fi
  [[ -d "${SERVER_UPGRADE_DIRECTORY}" ]] || install -d -m 0711 -o root -g root "${SERVER_UPGRADE_DIRECTORY}"
  trap 'rm -f -- "${SERVER_UPGRADE_CANDIDATE}" "${SERVER_UPGRADE_HELPER_CANDIDATE}" ${local_stage:+"${local_stage}"}' EXIT
  download_server_upgrade_candidate "${target}"
  render_local_helper >"${SERVER_UPGRADE_HELPER_CANDIDATE}" || die "could not render upgraded local helper"
  chmod 0755 "${SERVER_UPGRADE_HELPER_CANDIDATE}"
  bash -n "${SERVER_UPGRADE_HELPER_CANDIDATE}" || die "upgraded local helper failed syntax validation"
  if [[ -e "${LOCAL_AGENT_UNIT}" ]]; then
    local_stage="${SERVER_UPGRADE_DIRECTORY}/local-agent.candidate"
    rm -f -- "${local_stage}"
    prepare_local_agent_binary "${target}" "${local_stage}" || die "could not prepare the matching local Agent release"
  fi
  printf '备机从 %s 升级到 %s，升级时同步会暂停一小会儿。继续吗？[y/N]: ' "${current}" "${target}" >/dev/tty
  IFS= read -r answer </dev/tty
  [[ "${answer}" == y || "${answer}" == Y ]] || die "已取消，没有改动"
  rm -rf -- "${previous}"
  install -d -m 0700 -o root -g root "${previous}"
  cp -a -- "${SERVER_BINARY}" "${previous}/server"
  [[ ! -e "${INSTALL_HELPER}" ]] || cp -a -- "${INSTALL_HELPER}" "${previous}/helper"
  [[ -z "${local_stage}" ]] || cp -a -- "${LOCAL_AGENT_BINARY}" "${previous}/local-agent"

  finish_ha_upgrade() {
    local status=$?
    set +e
    trap - EXIT HUP INT TERM
    if (( finished == 0 )); then
      systemctl stop 404-probe-ha.service || true
      # A node that took over has a database the old program may not read.
      if [[ ! -e "${SERVER_DATABASE}" ]]; then
        { cp -a -- "${previous}/server" "${SERVER_BINARY}.restore" && mv -fT -- "${SERVER_BINARY}.restore" "${SERVER_BINARY}"; } || rm -f -- "${SERVER_BINARY}.restore"
        [[ ! -e "${previous}/helper" ]] || { cp -a -- "${previous}/helper" "${INSTALL_HELPER}.restore" && mv -fT -- "${INSTALL_HELPER}.restore" "${INSTALL_HELPER}"; } || rm -f -- "${INSTALL_HELPER}.restore"
        if [[ -e "${previous}/local-agent" ]]; then
          { cp -a -- "${previous}/local-agent" "${LOCAL_AGENT_BINARY}.restore" && mv -fT -- "${LOCAL_AGENT_BINARY}.restore" "${LOCAL_AGENT_BINARY}"; } || rm -f -- "${LOCAL_AGENT_BINARY}.restore"
          systemctl restart "${LOCAL_AGENT_UNIT##*/}" || true
        fi
        printf '升级没有完成，已换回旧程序。\n' >&2
        systemctl try-restart 404-probe-panel.service >/dev/null 2>&1 || true
      fi
    fi
    systemctl start 404-probe-ha.service || printf '主备守护进程没有启动，请检查 journalctl -u 404-probe-ha\n' >&2
    rm -f -- "${SERVER_UPGRADE_CANDIDATE}" "${SERVER_UPGRADE_HELPER_CANDIDATE}" ${local_stage:+"${local_stage}"}
    exit "${status}"
  }
  trap finish_ha_upgrade EXIT
  trap 'exit 130' HUP INT TERM
  systemctl stop 404-probe-ha.service || die "无法停止主备守护进程，没有升级"
  mv -fT -- "${SERVER_UPGRADE_HELPER_CANDIDATE}" "${INSTALL_HELPER}"
  if [[ -n "${local_stage}" ]]; then
    mv -fT -- "${local_stage}" "${LOCAL_AGENT_BINARY}"
    systemctl restart "${LOCAL_AGENT_UNIT##*/}" || die "本机 Agent 新版本没有启动"
  fi
  mv -fT -- "${SERVER_UPGRADE_CANDIDATE}" "${SERVER_BINARY}"
  sync -f "${SERVER_BINARY}"
  systemctl start 404-probe-ha.service || die "新版本的主备守护进程没有启动"
  "${SERVER_BINARY}" ha confirm-standby || die "备机没有继续同步"
  finished=1
  # Only the timer: nothing is turned on by an upgrade.
  "${SERVER_BINARY}" ha nearby install || printf '就近访问的定时任务没有装好，不影响主备。\n' >&2
  # try-restart fails on a unit that does not exist, which is every pair without nearby access.
  [[ ! -e "${SERVER_UNIT%/*}/404-probe-panel.service" ]] \
    || systemctl try-restart 404-probe-panel.service || printf '面板程序没有重启，一分钟内会自动处理。\n' >&2
  note "备机已升级到 ${target}。用 404-probe-install ha status 查看。"
)

upgrade_existing_server() (
  reject_openrc_deferred Server-upgrade
  local local_candidate="" local_active=0 restore_units_added=0
  local target current comparison active=0 enabled=0 helper_existed=0 active_state enabled_state answer required_kb available_kb database_kb pid executable version_json listen origin
  # A pending transaction must recover before inspecting the interrupted binary.
  if [[ ! -e "${SERVER_UPGRADE_STATE}" ]]; then
    # Read-only support check precedes locks, candidates, backup rotation and service changes.
    [[ -f "${SERVER_BINARY}" && ! -L "${SERVER_BINARY}" \
      && "$(stat -c '%U:%G:%a' "${SERVER_BINARY}")" == "root:root:755" ]] \
      || die "installed Server binary ownership or mode is unsafe; no files were changed"
    current="$(identify_installed_server_version)" || exit 1
    require_supported_server_version "${current}"
  fi
  acquire_server_operation_lock
  trap 'rm -f -- "${SERVER_UPGRADE_CANDIDATE}" "${SERVER_UPGRADE_HELPER_CANDIDATE}"; [[ -z "${local_candidate}" ]] || rm -f -- "${local_candidate}"' EXIT
  if [[ -e "${SERVER_UPGRADE_DIRECTORY}" ]]; then
    [[ -d "${SERVER_UPGRADE_DIRECTORY}" && ! -L "${SERVER_UPGRADE_DIRECTORY}" \
      && "$(stat -c '%U:%G:%a' "${SERVER_UPGRADE_DIRECTORY}")" =~ ^root:root:(700|711)$ ]] \
      || die "Server upgrade directory is unsafe; no files were changed"
  else
    install -d -m 0711 -o root -g root "${SERVER_UPGRADE_DIRECTORY}"
  fi
  if [[ -e "${SERVER_UPGRADE_STATE}" ]]; then
    note "An interrupted Server upgrade was found; restoring its recorded pre-upgrade state first."
    restore_server_upgrade || die "interrupted upgrade recovery requires manual attention; if this state was left by a v1.0.8 or earlier installer, first complete recovery with the original installer (请先用当初的安装器完成恢复); recovery files were preserved"
    die "interrupted upgrade was recovered; run the installer again to start a fresh upgrade"
  fi
  # The unlocked check only rejects unsupported starts without changing files.
  # Re-read under the lock: another installer may have changed the binary.
  [[ -f "${SERVER_BINARY}" && ! -L "${SERVER_BINARY}" \
    && "$(stat -c '%U:%G:%a' "${SERVER_BINARY}")" == "root:root:755" ]] \
    || die "installed Server binary ownership or mode is unsafe; no files were changed"
  current="$(identify_installed_server_version)" || exit 1
  require_supported_server_version "${current}"
  [[ -f "${SERVER_BINARY}" && ! -L "${SERVER_BINARY}" && -f "${SERVER_UNIT}" && ! -L "${SERVER_UNIT}" \
    && -d "${CONFIG_DIRECTORY}" && ! -L "${CONFIG_DIRECTORY}" && -f "${SERVER_DATABASE}" && ! -L "${SERVER_DATABASE}" ]] \
    || die "existing Server installation is incomplete or unsupported; no files were changed"
  [[ ! -e "${AGENT_UNIT}" && ! -e "${AGENT_BINARY}" ]] || die "mixed Server/Agent installation is unsupported"
  [[ "$(stat -c '%U:%G:%a' "${SERVER_BINARY}")" == "root:root:755" ]] || die "installed Server binary ownership or mode is unsafe"
  [[ "$(stat -c '%U:%G:%a' "${SERVER_UNIT}")" == "root:root:644" ]] || die "installed Server unit ownership or mode is unsafe"
  if [[ -e "${INSTALL_HELPER}" ]]; then
    [[ -f "${INSTALL_HELPER}" && ! -L "${INSTALL_HELPER}" && "$(stat -c '%U:%G:%a' "${INSTALL_HELPER}")" == "root:root:755" ]] \
      || die "installed helper ownership or mode is unsafe"
    helper_existed=1
  fi
  grep -Fxq "User=${SERVICE_USER}" "${SERVER_UNIT}" \
    && grep -Fq "ExecStart=${SERVER_BINARY} serve " "${SERVER_UNIT}" \
    && grep -Fq -- "--db ${SERVER_DATABASE}" "${SERVER_UNIT}" \
    || die "installed Server unit is not a supported 404-probe layout"
  listen="$(sed -n "s#^ExecStart=${SERVER_BINARY} serve --listen \([^ ]*\) .*#\1#p" "${SERVER_UNIT}")"
  [[ "$(printf '%s\n' "${listen}" | grep -c .)" -eq 1 ]] || die "installed Server listen address is ambiguous"
  if [[ "${listen}" =~ ^(127\.0\.0\.1|localhost):([0-9]{1,5})$ || "${listen}" =~ ^\[::1\]:([0-9]{1,5})$ ]]; then
    origin="http://${listen}"
  else
    die "installed Server listen address is not a supported loopback endpoint"
  fi
  target="$(target_version)"
  rm -f -- "${SERVER_UPGRADE_CANDIDATE}"
  rm -f -- "${SERVER_UPGRADE_HELPER_CANDIDATE}"
  download_server_upgrade_candidate "${target}"
  render_local_helper >"${SERVER_UPGRADE_HELPER_CANDIDATE}" || die "could not render upgraded local helper"
  chmod 0755 "${SERVER_UPGRADE_HELPER_CANDIDATE}" || die "could not protect upgraded local helper"
  bash -n "${SERVER_UPGRADE_HELPER_CANDIDATE}" || die "upgraded local helper failed syntax validation"
  comparison="$(compare_versions "${current}" "${target}")"
  if [[ "${comparison}" == 0 ]]; then
    rm -f -- "${SERVER_UPGRADE_CANDIDATE}" "${SERVER_UPGRADE_HELPER_CANDIDATE}"
    note "404-probe Server is already ${target}; no files were changed."
    exit 0
  fi
  [[ "${comparison}" == -1 ]] || die "refusing to downgrade Server ${current} to ${target}"
  runuser -u "${SERVICE_USER}" -- "${SERVER_UPGRADE_CANDIDATE}" database verify --db "${SERVER_DATABASE}" >/dev/null \
    || die "candidate cannot read and verify the existing database without migration"
  active_state="$(systemctl is-active 404-probe-server.service 2>/dev/null || true)"
  enabled_state="$(systemctl is-enabled 404-probe-server.service 2>/dev/null || true)"
  [[ "${active_state}" == active || "${active_state}" == inactive ]] \
    || die "Server service state ${active_state:-unknown} is not safe for an automated upgrade"
  [[ "${enabled_state}" == enabled || "${enabled_state}" == disabled ]] \
    || die "Server enablement state ${enabled_state:-unknown} is not safe for an automated upgrade"
  [[ "${active_state}" == active ]] && active=1
  [[ "${enabled_state}" == enabled ]] && enabled=1
  database_kb="$(existing_regular_files_kb "${SERVER_DATABASE}" "${SERVER_DATABASE}-wal" "${SERVER_DATABASE}-shm")" \
    || die "database, WAL, or SHM path is unsafe"
  required_kb=$(( database_kb * 3 + 131072 ))
  available_kb="$(df -Pk "${SERVER_UPGRADE_DIRECTORY}" | awk 'NR==2 {print $4}')"
  [[ "${available_kb}" =~ ^[0-9]+$ && "${available_kb}" -ge "${required_kb}" ]] \
    || die "insufficient free space for protected upgrade (need ${required_kb} KiB, have ${available_kb:-unknown} KiB)"
  cat >/dev/tty <<EOF
404-probe Server upgrade

  Role:             Server
  Current build:    ${current} ($(sha256sum "${SERVER_BINARY}" | awk '{print $1}'))
  Target release:   ${target}
  Database impact:  protected backup, migration, integrity verification, automatic rollback on failure
  Preserved:        configuration, credentials, domain/listen settings, systemd enabled/active state

EOF
  printf 'Proceed with this Server upgrade? [y/N]: ' >/dev/tty
  IFS= read -r answer </dev/tty
  [[ "${answer}" == y || "${answer}" == Y ]] || { rm -f -- "${SERVER_UPGRADE_CANDIDATE}"; die "upgrade cancelled; no files were changed"; }

  if [[ -e "${LOCAL_AGENT_UNIT}" || -L "${LOCAL_AGENT_UNIT}" ]]; then
    [[ -f "${LOCAL_AGENT_UNIT}" && ! -L "${LOCAL_AGENT_UNIT}" ]] && validate_installed_binary "${LOCAL_AGENT_BINARY}" || die "local Agent installation is incomplete"
    local_candidate="${SERVER_UPGRADE_DIRECTORY}/local-agent.candidate"
    rm -f -- "${local_candidate}"
    prepare_local_agent_binary "${target}" "${local_candidate}" || die "could not prepare the matching local Agent release"
    if systemctl is-active --quiet "${LOCAL_AGENT_UNIT##*/}"; then local_active=1; fi
  fi
  rm -rf -- "${SERVER_UPGRADE_DIRECTORY}/backup.previous" || die "could not rotate previous Server backup"
  if [[ -e "${SERVER_UPGRADE_BACKUP}" ]]; then
    [[ -d "${SERVER_UPGRADE_BACKUP}" && ! -L "${SERVER_UPGRADE_BACKUP}" ]] || die "existing Server backup path is unsafe"
    mv -- "${SERVER_UPGRADE_BACKUP}" "${SERVER_UPGRADE_DIRECTORY}/backup.previous" || die "could not rotate previous Server backup"
  fi
  install -d -m 0700 -o root -g root "${SERVER_UPGRADE_BACKUP}" "${SERVER_UPGRADE_BACKUP}/database"
  write_server_upgrade_state prepared "${active}" "${enabled}" "${target}" || die "could not persist prepared upgrade state"
  trap 'server_upgrade_trap $?' EXIT
  trap 'exit 130' HUP INT TERM
  systemctl stop 404-probe-server.service || die "could not stop Server; upgrade did not begin"
  systemctl is-active --quiet 404-probe-server.service && die "Server is still active; upgrade did not begin"
  write_server_upgrade_state stopped-unbacked "${active}" "${enabled}" "${target}" || die "could not persist stopped upgrade state"
  database_has_open_handles && die "a process still has the Server database open; refusing to take an inconsistent backup"
  if [[ -n "${local_candidate}" ]]; then
    cp -a -- "${LOCAL_AGENT_BINARY}" "${SERVER_UPGRADE_BACKUP}/local-agent-binary" || die "could not back up local Agent binary"
    printf '%s\n' "${local_active}" >"${SERVER_UPGRADE_BACKUP}/local-agent-active" || die "could not back up local Agent activity"
  fi
  cp -a -- "${SERVER_BINARY}" "${SERVER_UPGRADE_BACKUP}/server-binary" || die "could not back up Server binary"
  cp -a -- "${SERVER_UNIT}" "${SERVER_UPGRADE_BACKUP}/server.service" || die "could not back up Server unit"
  cp -a -- "${CONFIG_DIRECTORY}" "${SERVER_UPGRADE_BACKUP}/config" || die "could not back up Server configuration"
  printf '%s\n' "${helper_existed}" >"${SERVER_UPGRADE_BACKUP}/helper-state" || die "could not record local helper state"
  if (( helper_existed != 0 )); then
    cp -a -- "${INSTALL_HELPER}" "${SERVER_UPGRADE_BACKUP}/install-helper" || die "could not back up local helper"
  fi
  for path in "${SERVER_DATABASE}" "${SERVER_DATABASE}-wal" "${SERVER_DATABASE}-shm"; do
    [[ ! -e "${path}" ]] || cp -a -- "${path}" "${SERVER_UPGRADE_BACKUP}/database/" || die "could not back up $(basename "${path}")"
  done
  create_server_upgrade_backup_manifest "${SERVER_UPGRADE_BACKUP}" || die "could not create a durable Server backup manifest"
  touch "${SERVER_UPGRADE_BACKUP}/complete" || die "could not mark Server backup complete"
  chmod 0600 "${SERVER_UPGRADE_BACKUP}/complete" || die "could not protect Server backup marker"
  sync -f "${SERVER_UPGRADE_BACKUP}/complete" || die "could not persist Server backup marker"
  sync -f "${SERVER_UPGRADE_BACKUP}" || die "could not persist Server backup directory"
  verify_server_upgrade_backup "${SERVER_UPGRADE_BACKUP}" || die "new Server backup failed complete integrity verification"
  write_server_upgrade_state backup-complete "${active}" "${enabled}" "${target}" || die "could not persist completed backup state"
  rm -rf -- "${STATE_DIRECTORY}/.404-probe-upgrade-staging" || die "could not clear old migration staging"
  install -d -m 0700 -o "${SERVICE_USER}" -g "${SERVICE_USER}" "${STATE_DIRECTORY}/.404-probe-upgrade-staging" || die "could not create migration staging"
  cp -a -- "${SERVER_UPGRADE_BACKUP}/database/." "${STATE_DIRECTORY}/.404-probe-upgrade-staging/" || die "could not stage database backup"
  chown -R "${SERVICE_USER}:${SERVICE_USER}" "${STATE_DIRECTORY}/.404-probe-upgrade-staging" || die "could not protect migration staging"
  runuser -u "${SERVICE_USER}" -- "${SERVER_UPGRADE_CANDIDATE}" database migrate-copy --db "${STATE_DIRECTORY}/.404-probe-upgrade-staging/404-probe.db" >/dev/null \
    || die "candidate migration rehearsal failed on the protected database copy"
  write_server_upgrade_state migration-started "${active}" "${enabled}" "${target}" || die "could not persist production migration state"
  runuser -u "${SERVICE_USER}" -- "${SERVER_UPGRADE_CANDIDATE}" database migrate-protected --db "${SERVER_DATABASE}" >/dev/null \
    || die "production database migration failed"
  mv -f -- "${SERVER_UPGRADE_CANDIDATE}" "${SERVER_BINARY}" || die "could not atomically replace Server binary"
  write_server_upgrade_state binary-replaced "${active}" "${enabled}" "${target}" || die "could not persist binary replacement state"
  version_json="$("${SERVER_BINARY}" version --json)"
  [[ "$(json_string_field "${version_json}" version)" == "${target}" && "${version_json}" == *'"dirty":false'* ]] \
    || die "installed candidate identity check failed"
  runuser -u "${SERVICE_USER}" -- "${SERVER_BINARY}" database verify --db "${SERVER_DATABASE}" >/dev/null \
    || die "post-upgrade database query and integrity verification failed"
  mv -f -- "${SERVER_UPGRADE_HELPER_CANDIDATE}" "${INSTALL_HELPER}" || die "could not atomically replace local helper"
  write_server_upgrade_state helper-replaced "${active}" "${enabled}" "${target}" || die "could not persist local helper replacement state"
  "${INSTALL_HELPER}" --help >/dev/null || die "upgraded local helper failed its help check"
  "${INSTALL_HELPER}" domains list >/dev/null || die "upgraded local helper failed its offline domain-management check"
  if (( active != 0 )); then
    systemctl start 404-probe-server.service || die "candidate Server failed to start"
    write_server_upgrade_state candidate-started "${active}" "${enabled}" "${target}" || die "could not persist candidate startup state"
    # A started candidate is not a healthy candidate: require the same five-second stability check as
    # recovery. A failure dies here, so server_upgrade_trap restores the pre-upgrade Server.
    verify_server_stable_readiness || die "candidate Server did not stay healthy for five seconds"
    note "Candidate Server passed the five-second stability check (active, same process and binary, HTTP 401)."
  fi
  if (( enabled != 0 )); then systemctl enable 404-probe-server.service >/dev/null || die "could not restore enabled state"
  else systemctl disable 404-probe-server.service >/dev/null || die "could not restore disabled state"; fi
  (( active != 0 )) || systemctl stop 404-probe-server.service >/dev/null 2>&1 || true
  rm -rf -- "${STATE_DIRECTORY}/.404-probe-upgrade-staging" || die "could not clear migration staging"
  sync -f "${SERVER_BINARY}" "${SERVER_DATABASE}" "${INSTALL_HELPER}" || die "could not persist upgraded Server files"
  sync -f "${STATE_DIRECTORY}" "$(dirname "${SERVER_BINARY}")" "$(dirname "${INSTALL_HELPER}")" || die "could not persist upgraded Server directories"
  if [[ -n "${local_candidate}" ]]; then
    install_local_agent_upgrade "${local_candidate}" "${local_active}" || die "local Agent upgrade failed"
  fi
  chmod 0711 "${SERVER_UPGRADE_DIRECTORY}" || die "could not expose the Server upgrade pending marker"
  if [[ ! -e "${SERVER_UNIT%/*}/404-probe-server-restore.path" && ! -e "${SERVER_UNIT%/*}/404-probe-server-restore.service" ]]; then
    restore_units_added=1
  fi
  install_server_restore_units || die "could not install the Server restore helper"
  clear_server_upgrade_state || die "could not durably commit Server upgrade state"
  if [[ -n "${local_candidate}" && -f "/etc/systemd/system/404-probe-local-root-collector.timer" ]]; then
    "${LOCAL_AGENT_BINARY}" start-local-system-update-setup || note "Local Agent system update unit setup failed. Run setup-root-collector --local-agent to retry."
  fi
  if [[ -n "${local_candidate}" ]]; then rm -f -- "${local_candidate}"; fi
  rm -f -- "${SERVER_UPGRADE_CANDIDATE}" "${SERVER_UPGRADE_HELPER_CANDIDATE}" || die "could not clear Server candidate staging"
  trap - EXIT HUP INT TERM
  note "404-probe Server upgraded from ${current} to ${target}. The protected backup remains at ${SERVER_UPGRADE_BACKUP}."
)

print_install_banner() {
  local version label=""
  version="$(target_version)" || return
  canonical_version "${version}" || label=" (Pre-release)"
  printf 'Install 404-probe %s%s\n\n  1) Server\n  2) Agent\n\n' "${version}" "${label}"
}

interactive_install() {
  require_root_linux_systemd
  local choice
  print_install_banner >/dev/tty
  printf 'Select a role [1-2]: ' >/dev/tty
  IFS= read -r choice </dev/tty
  case "${choice}" in
    1|server|Server) install_server ;;
    2|agent|Agent) install_agent ;;
    *) die "invalid role selection" ;;
  esac
}

install_or_upgrade() {
  require_root_linux_systemd
  if [[ -e "${HA_CONFIG_FILE}" ]]; then
    upgrade_ha_server
    return
  fi
  if server_residue_exists; then
    reject_openrc_deferred Server-upgrade
    upgrade_existing_server
    return
  fi
  if agent_residue_exists; then
    reject_openrc_deferred Agent-upgrade
    [[ -f "${AGENT_UNIT}" && ! -L "${AGENT_UNIT}" && -f "${AGENT_BINARY}" && ! -L "${AGENT_BINARY}" \
      && -f "${CONFIG_DIRECTORY}/agent.env" && ! -L "${CONFIG_DIRECTORY}/agent.env" ]] \
      || die "existing Agent installation is incomplete or unsupported; no files were changed"
    note "Existing 404-probe Agent detected. Agent upgrades remain controlled by the Server Web interface."
    printf 'No Agent identity, credential, epoch, service, or security state was changed.\n'
    printf 'If this Agent predates the local security collector, run: sudo 404-probe-install setup-security\n'
    printf 'To enable config-order selectors, run the current version-pinned install.sh with: selector-order /absolute/path/to/config.json\n'
    return
  fi
  interactive_install
}

main() {
  case "${1:-}" in
    -h|--help|help) usage; return ;;
    render-local-helper)
      [[ $# -eq 1 ]] || die "usage: install.sh render-local-helper"
      render_local_helper
      return
      ;;
  esac
  if [[ "${1:-}" == --reattach ]]; then
    ONECLICK_REATTACH=1
    oneclick_require_root
    [[ $# -eq 1 ]] || die "用法：通过 PROBE_404_ENROLL_TOKEN 或 PROBE_404_ENROLL_TOKEN_FILE 提供重新接入命令的凭证，--reattach 无参数。"
  elif [[ -z "${1:-}" ]] && oneclick_variables_present; then
    oneclick_require_root
  fi
  reject_deferred_command_on_host "${1:-}"
  require_root_linux_systemd
  case "${1:-}" in setup-security) reject_openrc_deferred setup-security ;; esac
  # A one-click request is validated before anything is downloaded; a partial one fails here.
  local oneclick=0
  if [[ -z "${1:-}" || "${1:-}" == --reattach ]] && oneclick_agent_requested; then oneclick=1; fi
  if [[ -z "${PROBE_404_LOCAL_ASSET_DIRECTORY:-}" && -z "${PROBE_404_INSTALLER_BOOTSTRAPPED:-}" ]]; then
    bootstrap_latest_installer "$@"
    exit $?
  fi
  case "${1:-}" in
    agent)
      shift
      install_agent_command "$@"
      ;;
    enroll)
      shift
      enroll_agent "$@"
      ;;
    oneclick-token)
      shift
      oneclick_token "$@"
      ;;
    setup-local-agent)
      shift
      setup_local_agent "$@"
      ;;
    ha)
      shift
      ha_command "$@"
      ;;
    setup-root-collector)
      shift
      setup_root_collector "$@"
      ;;
    setup-security)
      shift
      setup_security_existing "$@"
      ;;
    selector-order)
      shift
      setup_selector_order_existing "$@"
      ;;
    uninstall)
      shift
      uninstall_role "$@"
      ;;
    -h|--help|help)
      usage
      ;;
    ""|--reattach)
      if (( oneclick != 0 )); then
        install_agent_oneclick
      else
        install_or_upgrade
      fi
      ;;
    *)
      usage >&2
      exit 2
      ;;
  esac
}

main "$@"

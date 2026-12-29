#!/usr/bin/env bash
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/installer-fixture-entry.sh"
# Tests the installer's primary-standby paths with stub commands: every mutating
# step is cut off in turn, and running the same step again must finish the work.
set -Eeuo pipefail

temporary="$(mktemp -d)"
trap 'rm -rf -- "${temporary}"' EXIT
# The installer has its own variable called temporary; the stubs keep this one.
scratch="${temporary}"
: >"${temporary}/prompt"
source <(sed -e '$d' -e "s#</dev/tty#<${temporary}/answer#g" -e "s#/dev/tty#${temporary}/prompt#g" "${INSTALLER_FIXTURE_INSTALLER}")
system="${INSTALLER_FIXTURE_ROOT}/system"
units="${temporary}/units"

fail() { printf 'FAIL %s\n' "$*" >&2; exit 1; }
pass() { printf 'PASS %s\n' "$*"; }

# Fault injection. KILL_AT stops the whole run at that step, as a power cut
# would; FAIL_AT makes that one command fail.
step() {
  [[ -n "${VICTIM:-}" && -n "${KILL_AT:-}${FAIL_AT:-}" ]] || return 0
  local n
  n="$(($(cat "${temporary}/step") + 1))"
  printf '%s' "$n" >"${temporary}/step"
  if [[ "$n" == "${KILL_AT:-}" ]]; then
    : >"${temporary}/hit"
    # The whole process group goes at once, so no cleanup trap gets to run.
    kill -9 -- "-${VICTIM}"
  fi
  if [[ "$n" == "${FAIL_AT:-}" ]]; then
    : >"${temporary}/hit"
    return 1
  fi
}
# Runs a command in its own process, so that it can be cut off, and leaves its
# exit status in status. It is never called in a condition: that would turn
# errexit off inside the installer's functions, unlike a real run.
attempt() {
  command rm -f -- "${temporary}/hit"
  printf 0 >"${temporary}/step"
  set +e
  # Job control gives the run its own process group. The braces swallow the
  # shell's notice about a killed run.
  {
    set -m
    (
      set +m
      set -e
      VICTIM="${BASHPID}"
      "$@"
    ) >"${temporary}/attempt.log" 2>&1 &
    wait $!
    status=$?
    set +m
  } 2>/dev/null
  set -e
}
expect_done() { ((status == 0)) || fail "$1: $(cat "${temporary}/attempt.log")"; }

mv() { step || return 1; command mv "$@"; }
rm() { step || return 1; command rm "$@"; }
cp() { step || return 1; command cp "$@"; }
chmod() { step || return 1; command chmod "$@"; }
chown() { step; }
install() {
  local args=()
  while (($#)); do
    case "$1" in -o|-g) shift 2 ;; *) args+=("$1"); shift ;; esac
  done
  step || return 1
  command install "${args[@]}"
}
stat() {
  if [[ "$1" == -c && "$2" == '%U:%G:%a' ]]; then
    local path="${*: -1}" observed
    observed="$(command stat -c '%u:%g:%a' "${path}")" || return
    # The fixture runs as the caller, whose files stand for root's here.
    if [[ "${observed}" == 0:0:* || "${observed}" == "$(command id -u):$(command id -g):"* ]]; then printf 'root:root:%s\n' "${observed##*:}"; else printf '%s\n' "${observed}"; fi
  else
    command stat "$@"
  fi
}
systemctl() {
  local verb="$1" now=0 quiet=0 name names=()
  shift
  while (($#)); do
    case "$1" in --now) now=1 ;; --quiet) quiet=1 ;; -p) shift ;; -*) ;; *) names+=("$1") ;; esac
    shift
  done
  case "${verb}" in
    is-active) [[ -e "${units}/${names[0]}.active" ]] || return 3; return 0 ;;
    is-enabled) [[ -e "${units}/${names[0]}.enabled" ]] || return 1; return 0 ;;
    show) return 0 ;;
  esac
  step || return 1
  for name in "${names[@]}"; do
    case "${verb}" in
      start|restart)
        [[ "${name}" != "${BROKEN_UNIT:-}" ]] || return 1
        [[ ! -e "${system}/etc/systemd/system/${name}" && "${name}" == 404-probe-local-agent.service ]] && return 1
        : >"${units}/${name}.active" ;;
      stop) command rm -f -- "${units}/${name}.active" ;;
      enable) : >"${units}/${name}.enabled"; ((now == 0)) || : >"${units}/${name}.active" ;;
      disable) command rm -f -- "${units}/${name}.enabled"; ((now == 0)) || command rm -f -- "${units}/${name}.active" ;;
      try-restart) printf '%s\n' "${name}" >>"${temporary}/try-restarted" ;;
    esac
  done
}
active() { [[ -e "${units}/$1.active" ]]; }

# Accounts are not part of the fixture.
id() { [[ "$1" == -u && $# -eq 1 ]] && command id -u || return 0; }
getent() { return 1; }
useradd() { step; }
validate_local_agent_account() { return 0; }
validate_service_user() { return 0; }
create_service_user() { step; }
prepare_directories() { step || return 1; mkdir -p "${CONFIG_DIRECTORY}" "${STATE_DIRECTORY}"; }
validate_owned_tree() { return 0; }
write_version_program() {
  printf '#!/bin/bash\ncase "$1 ${2:-}" in\n"version --json") printf %s ;;\n"version ") echo %s ;;\n"ha role") cat %q ;;\n"ha confirm-standby") exit $(cat %q) ;;\n"ha leave") : >%q ;;\n"ha join") : >%q ;;\n"ha nearby") echo "${3:-}" >>%q ;;\nesac\n' \
    "'{\"version\":\"$2\",\"dirty\":false}\\n'" "$2" "${scratch}/role" "${scratch}/confirm" "${scratch}/left" "${scratch}/joined" "${scratch}/nearby" >"$1"
  command chmod 0755 "$1"
}

reset_tree() {
  command rm -rf -- "${system}/etc" "${system}/var" "${system}/usr" "${system}/run" "${units}"
  mkdir -p "${units}" "${system}/etc/systemd/system" "${system}/usr/local/bin" "${system}/usr/local/sbin" \
    "${system}/var/lib" "${system}/run"
}

# --- An ordinary Agent on the standby becomes the local Agent ----------------
url="https://panel.example.test"
agent_id=0123456789abcdef0123456789abcdef
agent_token=ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopq
verify_agent_authentication() { return 0; }
prepare_local_agent_binary() { step || return 1; write_version_program "$2" "$1"; }
setup_root_collector() { step || return 1; : >"${temporary}/local-root"; }
uninstall_root_collector() { step || return 1; command rm -f -- "${units}/404-probe-root-collector.timer.enabled"; }

legacy_agent() {
  reset_tree
  command rm -f -- "${temporary}/local-root"
  mkdir -p "${CONFIG_DIRECTORY}" "${STATE_DIRECTORY}" "${AGENT_UPDATER_STATE}" "${SECURITY_STATE_DIRECTORY}"
  write_version_program "${SERVER_BINARY}" v1.9.0
  write_version_program "${AGENT_BINARY}" v1.9.0
  printf 'PROBE_404_WEB_PUBLIC_ORIGIN=%s\n' "${url}" >"${CONFIG_DIRECTORY}/server.env"
  printf 'PROBE_404_AGENT_ID=%s\nPROBE_404_TOKEN=%s\nPROBE_404_SERVER=%s\nPROBE_404_COUNTRY_CODE=JP\n' \
    "${agent_id}" "${agent_token}" "${url}" >"${CONFIG_DIRECTORY}/agent.env"
  command chmod 0600 "${CONFIG_DIRECTORY}/agent.env"
  printf 'epoch-17' >"${STATE_DIRECTORY}/agent.epoch"
  printf 'acks' >"${STATE_DIRECTORY}/agent.security-acks.json"
  printf 'order' >"${SELECTOR_ORDER_FILE}"
  : >"${AGENT_UNIT}"; : >"${AGENT_UPDATER_UNIT}"
  local unit
  for unit in 404-probe-agent.service 404-probe-agent-updater.service; do
    : >"${units}/${unit}.active"; : >"${units}/${unit}.enabled"
  done
  : >"${units}/404-probe-root-collector.timer.enabled"
}
converted() {
  local envfile="${LOCAL_AGENT_CONFIG}/agent.env"
  grep -Fxq "PROBE_404_AGENT_ID=${agent_id}" "${envfile}" && grep -Fxq "PROBE_404_TOKEN=${agent_token}" "${envfile}" \
    || fail "$1: identity changed"
  grep -Fxq "PROBE_404_SERVER=${url}" "${envfile}" && grep -Fxq 'PROBE_404_COUNTRY_CODE=JP' "${envfile}" || fail "$1: address or country"
  [[ "$(cat "${LOCAL_AGENT_STATE}/agent.epoch")" == epoch-17 ]] || fail "$1: epoch lost"
  [[ "$(cat "${LOCAL_AGENT_STATE}/security-acks.json")" == acks ]] || fail "$1: acknowledgements lost"
  [[ ! -e "${CONFIG_DIRECTORY}/agent.env" && ! -e "${AGENT_UNIT}" && ! -e "${AGENT_BINARY}" ]] || fail "$1: old Agent left"
  active 404-probe-local-agent.service && ! active 404-probe-agent.service || fail "$1: wrong Agent running"
  [[ -e "${temporary}/local-root" && ! -e "${units}/404-probe-root-collector.timer.enabled" ]] || fail "$1: root collection"
}

steps=0
for ((n = 1; ; n++)); do
  legacy_agent
  KILL_AT=$n attempt ha_local_agent
  [[ -e "${temporary}/hit" ]] || { expect_done "conversion"; converted "uninterrupted"; steps=$n; break; }
  ! { active 404-probe-agent.service && active 404-probe-local-agent.service; } || fail "cut at $n: both Agents running"
  attempt ha_local_agent
  expect_done "rerun after cut at $n"
  converted "cut at $n"
done
((steps > 15)) || fail "conversion has too few steps: ${steps}"
pass "conversion keeps the identity and finishes after a cut at any of $((steps - 1)) steps"

legacy_agent
BROKEN_UNIT=404-probe-local-agent.service attempt ha_local_agent
((status != 0)) || fail "a broken local Agent was accepted"
grep -Fq "PROBE_404_AGENT_ID=${agent_id}" "${CONFIG_DIRECTORY}/agent.env" || fail "old configuration lost"
[[ -e "${AGENT_BINARY}" && ! -e "${LOCAL_AGENT_CONFIG}/agent.env" && "$(cat "${STATE_DIRECTORY}/agent.epoch")" == epoch-17 ]] || fail "old Agent not restored"
active 404-probe-agent.service && ! active 404-probe-local-agent.service || fail "old Agent not running again"
pass "a local Agent that does not start puts the old Agent back"

legacy_agent
verify_agent_authentication() { die "refused"; }
attempt ha_local_agent
((status != 0)) || fail "an identity the panel rejects was converted"
[[ -e "${CONFIG_DIRECTORY}/agent.env" ]] && active 404-probe-agent.service || fail "rejected identity changed the Agent"
verify_agent_authentication() { return 0; }
pass "an identity the panel rejects is left alone"

# --- The standby's copy of the Server program ---------------------------------
install_server_restore_units() { step || return 1; : >"${SERVER_UNIT%/*}/404-probe-server-restore.path"; }
printf program >"${temporary}/downloaded"
standby_present() { [[ -x "${SERVER_BINARY}" && -f "${SERVER_UNIT}" && -f "${CONFIG_DIRECTORY}/server.env" ]]; }
for ((n = 1; ; n++)); do
  reset_tree
  KILL_AT=$n attempt internal_standby_server 127.0.0.1:8080 "${url}" "${temporary}/downloaded"
  [[ -e "${temporary}/hit" ]] || { expect_done "standby install"; standby_present || fail "standby install incomplete"; steps=$n; break; }
  # ha join undoes what an interrupted run left and starts over.
  attempt internal_remove_standby_server
  expect_done "undo after cut at $n"
  ! server_residue_exists || fail "undo after cut at $n left residue"
  attempt internal_standby_server 127.0.0.1:8080 "${url}" "${temporary}/downloaded"
  expect_done "install after cut at $n"
  standby_present || fail "standby incomplete after cut at $n"
done
pass "standby install can be undone and repeated after a cut at any of $((steps - 1)) steps"

standby_with_history() {
  reset_tree
  attempt internal_standby_server 127.0.0.1:8080 "${url}" "${temporary}/downloaded"
  expect_done "standby fixture"
  mkdir -p "${SERVER_UPGRADE_DIRECTORY}/ha-previous" "${SERVER_UPGRADE_DIRECTORY}/backup" "${SERVER_UPGRADE_LOCK_DIRECTORY}"
  printf kept >"${SERVER_UPGRADE_DIRECTORY}/backup/database"
}
backup_kept() {
  local ha="${SERVER_UPGRADE_DIRECTORY%/*}/404-probe-ha"
  [[ "$(cat "${ha}"/upgrade-backup.*/backup/database 2>/dev/null || cat "${SERVER_UPGRADE_DIRECTORY}/backup/database")" == kept ]]
}
for ((n = 1; ; n++)); do
  standby_with_history
  KILL_AT=$n attempt internal_remove_standby_server
  [[ -e "${temporary}/hit" ]] || { expect_done "standby removal"; steps=$n; break; }
  attempt internal_remove_standby_server
  expect_done "removal after cut at $n"
  ! server_residue_exists || fail "removal after cut at $n left residue"
  backup_kept || fail "removal after cut at $n lost an upgrade backup"
done
! server_residue_exists && backup_kept || fail "standby removal left residue or lost a backup"
pass "standby removal finishes after a cut at any step and keeps earlier database backups"

reset_tree
mkdir -p "${STATE_DIRECTORY}" "$(dirname "${SERVER_BINARY}")"
printf data >"${SERVER_DATABASE}"
write_version_program "${SERVER_BINARY}" v1.9.0
attempt internal_remove_standby_server
((status != 0)) || fail "the Server was removed next to a database"
[[ -x "${SERVER_BINARY}" && "$(cat "${SERVER_DATABASE}")" == data ]] || fail "database or program touched"
pass "the Server is not removed where a database exists"

# --- Standby upgrade ----------------------------------------------------------
target_version() { printf v1.9.1; }
download_server_upgrade_candidate() { step || return 1; write_version_program "${SERVER_UPGRADE_CANDIDATE}" "$1"; }
installer_helper_renderer="$(declare -f render_local_helper)"
render_local_helper() { printf '#!/bin/bash\n# helper v1.9.1\n'; }
acquire_server_operation_lock() { return 0; }
upgrade_standby() {
  reset_tree
  mkdir -p "${LOCAL_AGENT_CONFIG}" "${CONFIG_DIRECTORY}/ha" "${STATE_DIRECTORY}"
  : >"${HA_CONFIG_FILE}"
  : >"${SERVER_UNIT}"; : >"${LOCAL_AGENT_UNIT}"
  write_version_program "${SERVER_BINARY}" v1.9.0
  write_version_program "${LOCAL_AGENT_BINARY}" v1.9.0
  printf '#!/bin/bash\n# helper v1.9.0\n' >"${INSTALL_HELPER}"
  command chmod 0755 "${INSTALL_HELPER}"
  local unit
  for unit in 404-probe-ha.service 404-probe-local-agent.service; do : >"${units}/${unit}.active"; : >"${units}/${unit}.enabled"; done
  printf standby >"${temporary}/role"
  printf 0 >"${temporary}/confirm"
  printf 'y\n' >"${temporary}/answer"
}
whole() { # version
  [[ "$("${SERVER_BINARY}" version)" == "$1" && "$("${LOCAL_AGENT_BINARY}" version)" == "$1" ]] && grep -Fq "helper $1" "${INSTALL_HELPER}"
}
upgrade_standby
command rm -f -- "${temporary}/nearby" "${temporary}/try-restarted"
attempt upgrade_ha_server
expect_done "upgrade"
whole v1.9.1 && active 404-probe-ha.service || fail "upgrade incomplete"
pass "standby upgrade replaces the programs and restarts the daemon"
[[ "$(cat "${temporary}/nearby")" == install ]] || fail "the upgrade did not add the nearby timer (or did more)"
! grep -Fxq 404-probe-panel.service "${temporary}/try-restarted" 2>/dev/null || fail "a panel program that is not there was restarted"
upgrade_standby
command rm -f -- "${temporary}/try-restarted"
: >"${SERVER_UNIT%/*}/404-probe-panel.service"
attempt upgrade_ha_server
expect_done "upgrade with nearby access on"
grep -Fxq 404-probe-panel.service "${temporary}/try-restarted" || fail "the panel program was not restarted"
pass "standby upgrade adds the nearby timer and restarts a panel program only where there is one"

for ((n = 1; ; n++)); do
  upgrade_standby
  KILL_AT=$n attempt upgrade_ha_server
  [[ -e "${temporary}/hit" ]] || { steps=$n; break; }
  # A power cut leaves the daemon enabled, so it returns at boot with whichever program is there.
  [[ -e "${units}/404-probe-ha.service.enabled" && -x "${SERVER_BINARY}" ]] || fail "cut at $n: daemon would not return"
  printf 'y\n' >"${temporary}/answer"
  attempt upgrade_ha_server
  expect_done "rerun after cut at $n"
  whole v1.9.1 && active 404-probe-ha.service || fail "rerun after cut at $n did not finish"
done
pass "standby upgrade finishes after a cut at any of $((steps - 1)) steps"

for ((n = 1; ; n++)); do
  upgrade_standby
  FAIL_AT=$n attempt upgrade_ha_server
  [[ -e "${temporary}/hit" ]] || { steps=$n; break; }
  # A failure after the upgrade was confirmed keeps the new programs.
  whole v1.9.0 || whole v1.9.1 || fail "failure at $n: programs are mixed: $(cat "${temporary}/attempt.log")"
  ((status != 0)) || whole v1.9.1 || fail "failure at $n was reported as success"
  # Only the failed command being the restart itself may leave the daemon stopped.
  active 404-probe-ha.service || grep -Fq '主备守护进程没有启动' "${temporary}/attempt.log" || fail "failure at $n left the daemon stopped"
done
pass "a failed step puts the old programs back and restarts the daemon"

upgrade_standby
printf 1 >"${temporary}/confirm"
attempt upgrade_ha_server
((status != 0)) || fail "a standby that does not resume was accepted"
whole v1.9.0 && active 404-probe-ha.service || fail "old programs were not restored"
pass "a standby that does not resume gets the old programs back"

upgrade_standby
printf primary >"${temporary}/role"
attempt upgrade_ha_server
((status != 0)) || fail "the primary was upgraded"
grep -Fq 'ha takeover' "${temporary}/attempt.log" || fail "no steps shown on the primary"
whole v1.9.0 && active 404-probe-ha.service || fail "the primary was changed"
pass "the primary is not upgraded and is told what to do"

# --- Other commands on a machine of a pair ------------------------------------
reset_tree
mkdir -p "${CONFIG_DIRECTORY}/ha" "${STATE_DIRECTORY}"
: >"${HA_CONFIG_FILE}"
printf data >"${SERVER_DATABASE}"
write_version_program "${SERVER_BINARY}" v1.9.0
runuser() { fail "a refused command reached the Server: $*"; }
for command_line in "enroll_agent box" "oneclick_token box" "uninstall_role server --confirm-delete-data" "uninstall_role agent"; do
  if (require_root_linux_systemd() { return 0; }; ${command_line}) >"${temporary}/attempt.log" 2>&1; then fail "${command_line} ran in HA mode"; fi
  grep -Eq '主备' "${temporary}/attempt.log" || fail "${command_line}: no explanation"
done
[[ -e "${HA_CONFIG_FILE}" && "$(cat "${SERVER_DATABASE}")" == data ]] || fail "a refused command changed data"
pass "installer commands refuse to change a machine of a pair"

helper="${temporary}/helper.sh"
command bash "${INSTALLER_FIXTURE_INSTALLER}" render-local-helper >"${helper}"
for command_line in "reset_web_password reset" "enroll box" "oneclick_token box" "domains list" "uninstall server"; do
  if command bash -c 'source <(sed "/^reject_deferred_command_on_host \"\${1:-}\"\$/,\$d" "$1"); runuser() { exit 77; }; systemctl() { return 3; }; $2' \
    _ "${helper}" "${command_line}" >"${temporary}/attempt.log" 2>&1; then
    fail "helper ${command_line} ran in HA mode"
  fi
  grep -Eq '主备|当班机' "${temporary}/attempt.log" || fail "helper ${command_line}: $(cat "${temporary}/attempt.log")"
done
pass "installed helper commands say what to do in HA mode"

# On the machine on duty the running Server owns the database, so a new
# password takes effect by restarting it.
hash_file="${CONFIG_DIRECTORY}/web-password.hash"
for outcome in serving down; do
  mkdir -p "${CONFIG_DIRECTORY}" "$(dirname "${SERVER_BINARY}")"
  printf old-hash >"${hash_file}"
  : >"${temporary}/calls"
  command rm -f -- "${temporary}/restarted"
  status=0
  CALLS="${temporary}/calls" OUTCOME="${outcome}" RESTARTED="${temporary}/restarted" HA_RESTART_WAIT_SECONDS=2 \
    command bash -c 'source <(sed "/^reject_deferred_command_on_host \"\${1:-}\"\$/,\$d" "$1")
      stat() { case "${*: -1}" in "${SERVER_BINARY}") echo root:root:755 ;; "${CONFIG_DIRECTORY}") echo "root:${SERVICE_USER}:750" ;; *) echo root:root:700 ;; esac; }
      runuser() { [[ "$4" == test ]] || { printf "runuser %s\n" "$*" >>"${CALLS}"; return 1; }; }
      acquire_server_operation_lock() { :; }
      obtain_web_password_hash() { printf new-hash; }
      write_private_file() { printf "%s" "$2" >"$1"; }
      systemctl() {
        if [[ "$1" == restart ]]; then printf "restart %s\n" "$2" >>"${CALLS}"; : >"${RESTARTED}"; return 0; fi
        [[ "${OUTCOME}" == serving || ! -e "${RESTARTED}" ]] || return 3
      }
      reset_web_password reset' _ "${helper}" >"${temporary}/attempt.log" 2>&1 || status=$?
  [[ "$(cat "${temporary}/calls")" == 'restart 404-probe-server.service' && "$(cat "${hash_file}")" == new-hash ]] \
    || fail "password reset (${outcome}): $(cat "${temporary}/calls" "${temporary}/attempt.log")"
  if [[ "${outcome}" == serving ]]; then
    ((status == 0)) && grep -q '新密码已经生效' "${temporary}/attempt.log" || fail "password reset: $(cat "${temporary}/attempt.log")"
  else
    ((status != 0)) && grep -q '面板还没有恢复' "${temporary}/attempt.log" || fail "password reset with the panel down: $(cat "${temporary}/attempt.log")"
  fi
done
pass "a password reset on the machine on duty restarts the Server and waits for it"

reset_tree
mkdir -p "${CONFIG_DIRECTORY}/ha" "$(dirname "${SERVER_BINARY}")"
: >"${HA_CONFIG_FILE}"
command rm -f -- "${temporary}/left"
download_binary() {
  write_version_program "$2" v1.9.0
  # The setup program refuses to run without a complete helper next to it.
  sed -i '2i [[ -x "${PROBE_404_HA_HELPER}" ]] && grep -q "^internal_standby_server" "${PROBE_404_HA_HELPER}" && bash -n "${PROBE_404_HA_HELPER}" || exit 9' "$2"
}
eval "${installer_helper_renderer}"
ha_command leave >"${temporary}/attempt.log" 2>&1 || fail "leave without a program: $(cat "${temporary}/attempt.log")"
[[ -e "${temporary}/left" ]] || fail "leave did not run"
[[ -z "$(command find "$(dirname "${SERVER_BINARY}")" -name '.404-probe-ha.*')" ]] || fail "temporary program left"
pass "leave can finish after the Server program is already gone"

reset_tree
mkdir -p "$(dirname "${SERVER_BINARY}")"
command rm -f -- "${temporary}/joined"
ha_command join >"${temporary}/attempt.log" 2>&1 || fail "join on an empty machine: $(cat "${temporary}/attempt.log")"
[[ -e "${temporary}/joined" && ! -e "${SERVER_BINARY}" ]] || fail "join did not run from a temporary program"
[[ -z "$(command find "$(dirname "${SERVER_BINARY}")" -name '.404-probe-ha.*')" ]] || fail "temporary program left"
pass "join runs on a machine that has no Server program"

# --- Nearby access of a pair --------------------------------------------------
reset_tree
mkdir -p "$(dirname "${SERVER_BINARY}")"
command rm -f -- "${temporary}/nearby"
write_version_program "${SERVER_BINARY}" v2.0.0
attempt ha_command nearby status
expect_done "ha nearby"
[[ "$(cat "${temporary}/nearby")" == status ]] || fail "ha nearby did not reach the Server program"
pass "ha nearby is handed to the Server program"

# The account is made and removed once, and a stranger's account is left alone.
(
  accounts="${temporary}/accounts"
  command rm -f -- "${accounts}"
  getent() { [[ "$2" == "${PANEL_USER}" && -e "${accounts}" ]] || return 2; [[ "$1" == passwd ]] && cat "${accounts}" || echo "${PANEL_USER}:x:990:"; }
  useradd() { printf '%s:x:990:990::%s:/usr/sbin/nologin\n' "${PANEL_USER}" "${PANEL_STATE_DIRECTORY}" >"${accounts}"; }
  userdel() { command rm -f -- "${accounts}"; }
  groupdel() { :; }
  nearby_account add && nearby_account add && [[ -e "${accounts}" ]] || exit 1
  nearby_account remove && nearby_account remove && [[ ! -e "${accounts}" ]] || exit 1
  printf '%s:x:1000:1000::/home/someone:/bin/bash\n' "${PANEL_USER}" >"${accounts}"
  ! (nearby_account remove) >/dev/null 2>&1 && [[ -e "${accounts}" ]] || exit 1
) || fail "the panel account"
pass "the panel account is added and removed once, and another account of that name is left alone"

reset_tree
unit_dir="${SERVER_UNIT%/*}"
mkdir -p "${unit_dir}/404-probe-server.service.d" "${PANEL_CONFIG_DIRECTORY}" "${PANEL_STATE_DIRECTORY}" "${CONFIG_DIRECTORY}"
for name in 404-probe-nearby.timer 404-probe-nearby.service 404-probe-panel.service 404-probe-panel-tunnel.service; do
  : >"${unit_dir}/${name}"; : >"${units}/${name}.active"; : >"${units}/${name}.enabled"
done
: >"${unit_dir}/404-probe-server.service.d/20-panel.conf"
: >"${unit_dir}/404-probe-server.service.d/10-ha.conf"
: >"${CONFIG_DIRECTORY}/panel-server.json"
printf secret >"${PANEL_CONFIG_DIRECTORY}/tunnel.token"
attempt remove_nearby_leftovers
expect_done "leftover removal"
[[ ! -e "${PANEL_CONFIG_DIRECTORY}" && ! -e "${PANEL_STATE_DIRECTORY}" && ! -e "${CONFIG_DIRECTORY}/panel-server.json" ]] || fail "nearby files left"
[[ -z "$(command find "${unit_dir}" -name '404-probe-panel*' -o -name '404-probe-nearby*' -o -name 20-panel.conf)" ]] || fail "nearby units left"
[[ -e "${unit_dir}/404-probe-server.service.d/10-ha.conf" ]] || fail "another drop-in was removed"
! active 404-probe-panel.service && ! active 404-probe-panel-tunnel.service && ! active 404-probe-nearby.timer || fail "nearby units still running"
pass "uninstall removes what an unfinished ha leave left of nearby access"


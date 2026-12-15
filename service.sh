#!/usr/bin/env bash
#
# macOS Sensor Exporter LaunchAgent Service Management Script
#

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SERVICE_NAME="com.xykong.macos-sensor-exporter"
PLIST_FILE="${SERVICE_NAME}.plist"
LOCAL_PLIST="${SCRIPT_DIR}/${PLIST_FILE}"
LAUNCH_AGENTS_DIR="${HOME}/Library/LaunchAgents"
PLIST_PATH="${LAUNCH_AGENTS_DIR}/${PLIST_FILE}"
LOG_DIR="${LOG_DIR:-/usr/local/var/log}"
LOG_FILE="${LOG_DIR}/macos-sensor-exporter.log"
BINARY_PATH="${BINARY_PATH:-$(command -v macos-sensor-exporter 2>/dev/null || echo /usr/local/bin/macos-sensor-exporter)}"
GUI_DOMAIN="gui/$(id -u)"

RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m'

# Global state for phase-aware atomic install, rollback, and signal/exit safety (Bash 3.2 compatible).
_INSTALL_PHASE="idle"
_INSTALL_TMP_PLIST=""
_INSTALL_BAK_PLIST=""
_INSTALL_ORIG_EXISTED=0
_INSTALL_ORIG_LOADED=0
_INSTALL_ORIG_RUNNING=0
_INSTALL_ORIG_PID=""
_INSTALL_ORIG_LSTART=""
_INSTALL_ROLLED_BACK=0

print_usage() {
    cat <<EOF
Usage: $0 <command>

Commands:
  install     Install and start the user LaunchAgent
  uninstall   Stop and uninstall the user LaunchAgent
  start       Start the service
  stop        Stop the service
  restart     Restart the service
  status      Show service status
  logs        Tail service logs
  help        Show this help message
EOF
}

ensure_log_dir() {
    if [ ! -d "$LOG_DIR" ]; then
        echo "Creating log directory: $LOG_DIR"
        if [ -w "$(dirname "$LOG_DIR")" ]; then
            mkdir -p "$LOG_DIR"
        else
            sudo mkdir -p "$LOG_DIR"
            sudo chown "$(id -u):$(id -g)" "$LOG_DIR"
        fi
    fi
}

is_installed() {
    [ -f "$PLIST_PATH" ]
}

# Parses `launchctl list` to EOF in a single awk invocation (zero SIGPIPE 141), requiring the
# canonical first non-empty header `PID Status Label` and valid 3+ column rows (R24b).
# Prints "<load_code>\t0\t<pid>": 0=loaded, 1=confirmed unloaded, 2=query/parse error.
parse_launchctl_list() {
    local list_out="" list_parsed="" status_code=""
    if ! list_out="$(launchctl list 2>/dev/null)"; then
        printf '2\t0\t\n'
        return 0
    fi
    if ! list_parsed="$(printf '%s\n' "$list_out" | awk -v s="$SERVICE_NAME" '
        BEGIN { saw_header = 0; first_seen = 0; hit = 0; bad = 0; pid = "" }
        /^[[:space:]]*$/ { next }
        {
            if (first_seen == 0) {
                first_seen = 1
                if ($0 ~ /^[[:space:]]*PID[[:space:]]+Status[[:space:]]+Label[[:space:]]*$/) {
                    saw_header = 1
                } else {
                    bad = 1
                }
                next
            }
            if ($0 ~ /^[[:space:]]*PID[[:space:]]+Status[[:space:]]+Label[[:space:]]*$/) {
                bad = 1
                next
            }
            if (NF >= 3 && $1 ~ /^(-|[0-9]+)$/ && $2 ~ /^-?[0-9]+$/) {
                if ($3 == s) {
                    hit = 1
                    if ($1 ~ /^[1-9][0-9]*$/) {
                        pid = $1
                    }
                }
            } else {
                bad = 1
            }
        }
        END {
            if (bad != 0 || saw_header == 0) {
                printf "2\t0\t\n"
            } else if (hit == 1) {
                printf "0\t0\t%s\n", pid
            } else {
                printf "1\t0\t\n"
            }
        }
    ')"; then
        printf '2\t0\t\n'
        return 0
    fi
    status_code="${list_parsed%%$'\t'*}"
    if [ "$status_code" != "0" ] && [ "$status_code" != "1" ] && [ "$status_code" != "2" ]; then
        printf '2\t0\t\n'
        return 0
    fi
    printf '%s\n' "$list_parsed"
    return 0
}

# Single-query service inspection returning "<load_code>\t<running_flag>\t<pid>":
#   load_code:    0 = confirmed loaded, 1 = confirmed unloaded, 2 = query/parse/inconsistency error
#   running_flag: 1 ONLY when launchctl print succeeds with top-level `state = running` AND live PID
#   pid:          numeric PID from the same query (or validated list lookup if print claimed running without PID)
query_service_state() {
    local print_out="" parsed="" state="" pid=""
    if print_out="$(launchctl print "${GUI_DOMAIN}/${SERVICE_NAME}" 2>/dev/null)"; then
        parsed="$(printf '%s\n' "$print_out" | awk '
            BEGIN { depth = 0; state = ""; pid = "" }
            {
                if (depth <= 1) {
                    if (state == "" && match($0, /^[[:space:]]*state[[:space:]]*=[[:space:]]*([^[:space:]]+)/)) {
                        line = $0
                        sub(/^[[:space:]]*state[[:space:]]*=[[:space:]]*/, "", line)
                        sub(/[[:space:]].*$/, "", line)
                        state = line
                    }
                    if (pid == "" && match($0, /^[[:space:]]*pid[[:space:]]*=[[:space:]]*[1-9][0-9]*[[:space:]]*$/)) {
                        line = $0
                        sub(/^[[:space:]]*pid[[:space:]]*=[[:space:]]*/, "", line)
                        sub(/[[:space:]].*$/, "", line)
                        pid = line
                    }
                }
                depth += gsub(/\{/, "{", $0) - gsub(/\}/, "}", $0)
            }
            END { printf "%s\t%s\n", state, pid }
        ')"
        state="${parsed%%$'\t'*}"
        pid="${parsed#*$'\t'}"
        if [ "$state" = "running" ]; then
            if [[ "$pid" =~ ^[1-9][0-9]*$ ]] && kill -0 "$pid" 2>/dev/null; then
                printf '0\t1\t%s\n' "$pid"
                return 0
            fi
            # print reported state=running without a live PID: query validated launchctl list once
            # to recover PID identity for stop/uninstall; if still unknown, fail as query error 2
            # (R24d) while NEVER setting running_flag=1 for start/install (R24a).
            local lq="" lcode="" lrun="" lpid=""
            lq="$(parse_launchctl_list)"
            IFS=$'\t' read -r lcode lrun lpid <<< "$lq"
            if [ "$lcode" = "0" ] && [[ "$lpid" =~ ^[1-9][0-9]*$ ]] && kill -0 "$lpid" 2>/dev/null; then
                printf '0\t0\t%s\n' "$lpid"
                return 0
            fi
            printf '2\t0\t\n'
            return 0
        fi
        printf '0\t0\t%s\n' "$pid"
        return 0
    fi

    parse_launchctl_list
    return 0
}

get_running_pid() {
    local q="" code="" running="" pid=""
    q="$(query_service_state)"
    IFS=$'\t' read -r code running pid <<< "$q"
    if [ "$code" = "0" ] && [ "$running" = "1" ] && [[ "$pid" =~ ^[1-9][0-9]*$ ]]; then
        printf '%s\n' "$pid"
        return 0
    fi
    return 1
}

# Returns process start timestamp from ps; returns non-zero if ps fails or outputs empty text.
capture_pid_lstart() {
    local pid="$1"
    local raw="" trimmed=""
    if ! raw="$(ps -p "$pid" -o lstart= 2>/dev/null)"; then
        return 1
    fi
    trimmed="$(printf '%s' "$raw" | sed 's/^[[:space:]]*//;s/[[:space:]]*$//')"
    if [ -z "$trimmed" ]; then
        return 1
    fi
    printf '%s\n' "$trimmed"
    return 0
}

# Returns 0 if the original PID is still alive OR cannot be proven exited while kill -0 succeeds;
# returns 1 ONLY when kill -0 fails or ps confirms a different start time (PID reuse).
is_original_pid_alive() {
    local pid="$1"
    local orig_lstart="$2"
    if [ -z "$pid" ]; then
        return 1
    fi
    if ! kill -0 "$pid" 2>/dev/null; then
        return 1
    fi
    local cur_lstart=""
    if ! cur_lstart="$(capture_pid_lstart "$pid")"; then
        if kill -0 "$pid" 2>/dev/null; then
            return 0
        fi
        return 1
    fi
    if [ -n "$orig_lstart" ] && [ "$cur_lstart" != "$orig_lstart" ]; then
        return 1
    fi
    return 0
}

wait_until_running() {
    local attempts="${1:-10}"
    local pid=""
    for _ in $(seq 1 "$attempts"); do
        pid="$(get_running_pid || true)"
        if [ -n "$pid" ]; then
            printf '%s\n' "$pid"
            return 0
        fi
        sleep 0.5
    done
    return 1
}

wait_until_unloaded() {
    local attempts="${1:-10}"
    local prev_pid="${2:-}"
    local prev_lstart="${3:-}"
    local q="" code="" running="" cur_pid=""
    for _ in $(seq 1 "$attempts"); do
        q="$(query_service_state)"
        IFS=$'\t' read -r code running cur_pid <<< "$q"
        if [ "$code" = "2" ]; then
            return 2
        fi
        if [ "$code" = "1" ] && [ "$running" = "0" ] && ! is_original_pid_alive "$prev_pid" "$prev_lstart"; then
            return 0
        fi
        sleep 0.5
    done
    return 1
}

unload_existing_service() {
    if ! launchctl bootout "${GUI_DOMAIN}/${SERVICE_NAME}" 2>/dev/null; then
        if ! launchctl unload "$PLIST_PATH" 2>/dev/null; then
            return 1
        fi
    fi
    return 0
}

_restore_original_registration() {
    if [ ! -f "$PLIST_PATH" ]; then
        echo -e "${RED}Rollback error:${NC} cannot restore registration because $PLIST_PATH is missing" >&2
        return 1
    fi
    if ! launchctl bootstrap "$GUI_DOMAIN" "$PLIST_PATH" 2>/dev/null; then
        if ! launchctl load -w "$PLIST_PATH" 2>/dev/null; then
            echo -e "${RED}Rollback error:${NC} original plist is on disk at $PLIST_PATH, but re-registering original ${SERVICE_NAME} in launchd failed" >&2
            return 1
        fi
    fi
    if [ "$_INSTALL_ORIG_RUNNING" -eq 1 ]; then
        launchctl kickstart -k "${GUI_DOMAIN}/${SERVICE_NAME}" 2>/dev/null || \
            launchctl start "$SERVICE_NAME" 2>/dev/null || true
        local rpid=""
        rpid="$(wait_until_running 10 || true)"
        if [ -z "$rpid" ]; then
            echo -e "${RED}Rollback error:${NC} original plist is on disk, but original ${SERVICE_NAME} did not return to state=running with a live PID" >&2
            return 1
        fi
        echo -e "${YELLOW}Rollback:${NC} restored original launchd registration and confirmed running (PID $rpid)" >&2
    else
        local rq="" rcode="" rrun="" rpid=""
        rq="$(query_service_state)"
        IFS=$'\t' read -r rcode rrun rpid <<< "$rq"
        if [ "$rcode" != "0" ]; then
            echo -e "${RED}Rollback error:${NC} original plist is on disk, but launchd did not confirm original ${SERVICE_NAME} loaded" >&2
            return 1
        fi
        echo -e "${YELLOW}Rollback:${NC} restored original launchd registration (loaded)" >&2
    fi
    return 0
}

_install_rollback() {
    if [ "$_INSTALL_ROLLED_BACK" -eq 1 ]; then
        return 0
    fi
    _INSTALL_ROLLED_BACK=1

    # Phase "unloading": original plist on disk was never modified, but original service unload
    # was initiated. Re-query before deciding; only re-register if confirmed unloaded and exited (R24e).
    if [ "$_INSTALL_PHASE" = "unloading" ]; then
        local uq="" ucode="" urun="" upid=""
        uq="$(query_service_state)"
        IFS=$'\t' read -r ucode urun upid <<< "$uq"
        if [ "$ucode" = "2" ]; then
            echo -e "${RED}Rollback error:${NC} launchd state unknown after interrupting unload; original plist untouched at $PLIST_PATH and backup preserved at ${_INSTALL_BAK_PLIST:-none}" >&2
            return 1
        elif [ "$ucode" = "0" ]; then
            echo -e "${YELLOW}Rollback:${NC} original ${SERVICE_NAME} is still loaded and original plist is untouched at $PLIST_PATH" >&2
            return 0
        fi
        # ucode == 1 (unloaded): verify original PID exited before re-registering.
        if is_original_pid_alive "$_INSTALL_ORIG_PID" "$_INSTALL_ORIG_LSTART"; then
            echo -e "${RED}Rollback error:${NC} original PID $_INSTALL_ORIG_PID is still alive after unload; refusing to blind-start (backup preserved at ${_INSTALL_BAK_PLIST:-none})" >&2
            return 1
        fi
        if [ "$_INSTALL_ORIG_LOADED" -eq 1 ] && [ "$_INSTALL_ORIG_EXISTED" -eq 1 ]; then
            if _restore_original_registration; then
                if [ -n "${_INSTALL_BAK_PLIST:-}" ] && [ -f "$_INSTALL_BAK_PLIST" ]; then
                    rm -f "$_INSTALL_BAK_PLIST"
                    _INSTALL_BAK_PLIST=""
                fi
                return 0
            fi
            return 1
        fi
        return 0
    fi

    # Phases "swapping" / "activating":
    # 1. Verify any newly loaded/running job is cleanly unloaded BEFORE restoring disk state.
    local q="" cur_code="" cur_run="" cur_pid="" cur_lstart=""
    q="$(query_service_state)"
    IFS=$'\t' read -r cur_code cur_run cur_pid <<< "$q"
    if [ "$cur_code" = "2" ]; then
        echo -e "${RED}Rollback error:${NC} unable to query launchd state for failed new service; backup preserved at ${_INSTALL_BAK_PLIST:-none}" >&2
        return 1
    elif [ "$cur_code" = "0" ]; then
        if [ -n "$cur_pid" ] && kill -0 "$cur_pid" 2>/dev/null; then
            cur_lstart="$(capture_pid_lstart "$cur_pid" || true)"
        fi
        if ! unload_existing_service; then
            echo -e "${RED}Rollback error:${NC} failed to unload unverified new ${SERVICE_NAME}; backup preserved at ${_INSTALL_BAK_PLIST:-none}" >&2
            return 1
        fi
        local wrc=0
        wait_until_unloaded 10 "$cur_pid" "$cur_lstart" || wrc=$?
        if [ "$wrc" -ne 0 ]; then
            echo -e "${RED}Rollback error:${NC} unverified new ${SERVICE_NAME} remained loaded or running after rollback unload; backup preserved at ${_INSTALL_BAK_PLIST:-none}" >&2
            return 1
        fi
    fi

    # 2. Restore original plist file on disk ONLY after failed new job is confirmed unloaded (R24c, R24f).
    local orig_file_restored=0
    if [ "$_INSTALL_ORIG_EXISTED" -eq 1 ]; then
        if [ -z "$_INSTALL_BAK_PLIST" ] || [ ! -f "$_INSTALL_BAK_PLIST" ]; then
            echo -e "${RED}Rollback error:${NC} backup plist is missing; cannot restore $PLIST_PATH" >&2
            return 1
        fi
        if ! mv -f "$_INSTALL_BAK_PLIST" "$PLIST_PATH"; then
            echo -e "${RED}Rollback error:${NC} failed to restore $PLIST_PATH; backup preserved at $_INSTALL_BAK_PLIST" >&2
            return 1
        fi
        _INSTALL_BAK_PLIST=""
        orig_file_restored=1
        echo -e "${YELLOW}Rollback:${NC} restored original plist file to $PLIST_PATH" >&2
    else
        if [ -e "$PLIST_PATH" ]; then
            if ! rm -f "$PLIST_PATH" || [ -e "$PLIST_PATH" ]; then
                echo -e "${RED}Rollback error:${NC} failed to remove unverified new plist $PLIST_PATH" >&2
                return 1
            fi
            echo -e "${YELLOW}Rollback:${NC} removed newly created plist $PLIST_PATH" >&2
        fi
    fi

    # 3. Restore original launchd registration ONLY when an original plist was actually restored (R24e, R24f).
    if [ "$_INSTALL_ORIG_LOADED" -eq 1 ] && [ "$orig_file_restored" -eq 1 ]; then
        _restore_original_registration || return 1
    fi

    return 0
}

_install_cleanup_on_exit() {
    [ -n "${_INSTALL_TMP_PLIST:-}" ] && [ -f "$_INSTALL_TMP_PLIST" ] && rm -f "$_INSTALL_TMP_PLIST"
    _INSTALL_TMP_PLIST=""

    if [ "$_INSTALL_PHASE" = "done" ]; then
        [ -n "${_INSTALL_BAK_PLIST:-}" ] && [ -f "$_INSTALL_BAK_PLIST" ] && rm -f "$_INSTALL_BAK_PLIST"
        _INSTALL_BAK_PLIST=""
        return 0
    fi

    if [ "$_INSTALL_PHASE" = "unloading" ] || [ "$_INSTALL_PHASE" = "swapping" ] || [ "$_INSTALL_PHASE" = "activating" ]; then
        if [ "$_INSTALL_ROLLED_BACK" -eq 0 ]; then
            _install_rollback || true
        fi
        if [ -n "${_INSTALL_BAK_PLIST:-}" ] && [ -f "$_INSTALL_BAK_PLIST" ]; then
            echo -e "${YELLOW}Note:${NC} backup of original plist preserved at $_INSTALL_BAK_PLIST" >&2
        fi
        return 0
    fi

    # Prepare phase (neither original plist nor existing launchd registration was touched).
    [ -n "${_INSTALL_BAK_PLIST:-}" ] && [ -f "$_INSTALL_BAK_PLIST" ] && rm -f "$_INSTALL_BAK_PLIST"
    _INSTALL_BAK_PLIST=""
}

_install_on_signal() {
    local sig="$1"
    trap - INT TERM HUP EXIT
    _install_cleanup_on_exit || true
    kill -"$sig" $$
}

install_service() {
    echo "Installing ${SERVICE_NAME} service..."

    if [ ! -x "$BINARY_PATH" ]; then
        echo -e "${RED}Error:${NC} binary not found or not executable at ${BINARY_PATH}" >&2
        echo "Install the binary first or set BINARY_PATH=/path/to/macos-sensor-exporter" >&2
        exit 1
    fi
    if [ ! -f "$LOCAL_PLIST" ]; then
        echo -e "${RED}Error:${NC} local plist template not found at ${LOCAL_PLIST}" >&2
        exit 1
    fi

    mkdir -p "$LAUNCH_AGENTS_DIR"
    ensure_log_dir

    _INSTALL_PHASE="prepare"
    _INSTALL_ORIG_EXISTED=0
    _INSTALL_ORIG_LOADED=0
    _INSTALL_ORIG_RUNNING=0
    _INSTALL_ORIG_PID=""
    _INSTALL_ORIG_LSTART=""
    _INSTALL_ROLLED_BACK=0
    _INSTALL_BAK_PLIST=""
    _INSTALL_TMP_PLIST="$(mktemp "${LAUNCH_AGENTS_DIR}/.${PLIST_FILE}.tmp.XXXXXX")"

    trap '_install_cleanup_on_exit' EXIT
    trap '_install_on_signal INT' INT
    trap '_install_on_signal TERM' TERM
    trap '_install_on_signal HUP' HUP

    # Render and validate new plist into a temp file FIRST (existing plist untouched).
    cp "$LOCAL_PLIST" "$_INSTALL_TMP_PLIST"
    plutil -replace ProgramArguments.0 -string "$BINARY_PATH" "$_INSTALL_TMP_PLIST"
    plutil -replace StandardOutPath -string "$LOG_FILE" "$_INSTALL_TMP_PLIST"
    plutil -replace StandardErrorPath -string "$LOG_FILE" "$_INSTALL_TMP_PLIST"
    plutil -lint "$_INSTALL_TMP_PLIST" >/dev/null

    if [ -f "$PLIST_PATH" ]; then
        _INSTALL_ORIG_EXISTED=1
    fi

    local q="" load_rc="" orig_run="" prev_pid="" prev_lstart=""
    q="$(query_service_state)"
    IFS=$'\t' read -r load_rc orig_run prev_pid <<< "$q"
    if [ "$load_rc" = "2" ]; then
        echo -e "${RED}Error:${NC} failed to query launchd state for ${SERVICE_NAME}; existing plist untouched" >&2
        exit 1
    fi

    # R24f: If an existing job is loaded in launchd with NO recoverable plist on disk, abort BEFORE
    # bootout so we neither strand the existing service nor risk re-registering an unverified plist.
    if [ "$load_rc" = "0" ] && [ "$_INSTALL_ORIG_EXISTED" -eq 0 ]; then
        echo -e "${RED}Error:${NC} ${SERVICE_NAME} is currently loaded in launchd, but no recoverable plist exists at $PLIST_PATH; aborting before unload" >&2
        exit 1
    fi

    # R24e: Create and verify the backup copy BEFORE issuing bootout/unload.
    if [ "$_INSTALL_ORIG_EXISTED" -eq 1 ]; then
        _INSTALL_BAK_PLIST="$(mktemp "${LAUNCH_AGENTS_DIR}/.${PLIST_FILE}.bak.XXXXXX")"
        if ! cp -p "$PLIST_PATH" "$_INSTALL_BAK_PLIST" || ! cmp -s "$PLIST_PATH" "$_INSTALL_BAK_PLIST"; then
            echo -e "${RED}Error:${NC} failed to create verified backup of $PLIST_PATH before unload; existing service untouched" >&2
            exit 1
        fi
    fi

    if [ "$load_rc" = "0" ]; then
        _INSTALL_ORIG_LOADED=1
        if [ "$orig_run" = "1" ]; then
            _INSTALL_ORIG_RUNNING=1
        fi
        if [ -n "$prev_pid" ] && kill -0 "$prev_pid" 2>/dev/null; then
            prev_lstart="$(capture_pid_lstart "$prev_pid" || true)"
        fi
        _INSTALL_ORIG_PID="$prev_pid"
        _INSTALL_ORIG_LSTART="$prev_lstart"

        # Mark unloading phase BEFORE bootout so any failure or signal between unload and swap
        # restores original registration safely (R24e).
        _INSTALL_PHASE="unloading"
        if ! unload_existing_service; then
            echo -e "${RED}Error:${NC} failed to unload existing ${SERVICE_NAME} before reinstall" >&2
            _install_rollback || true
            exit 1
        fi
        local wait_rc=0
        wait_until_unloaded 10 "$prev_pid" "$prev_lstart" || wait_rc=$?
        if [ "$wait_rc" -ne 0 ]; then
            echo -e "${RED}Error:${NC} existing ${SERVICE_NAME} did not unload/exit cleanly before reinstall" >&2
            _install_rollback || true
            exit 1
        fi
    fi

    _INSTALL_PHASE="swapping"
    mv -f "$_INSTALL_TMP_PLIST" "$PLIST_PATH"
    _INSTALL_TMP_PLIST=""
    _INSTALL_PHASE="activating"
    echo -e "${GREEN}✓${NC} Installed plist to $PLIST_PATH (binary=$BINARY_PATH)"

    if ! launchctl bootstrap "$GUI_DOMAIN" "$PLIST_PATH" 2>/dev/null; then
        if ! launchctl load -w "$PLIST_PATH"; then
            echo -e "${RED}Error:${NC} failed to load ${SERVICE_NAME}; rolling back" >&2
            _install_rollback || true
            exit 1
        fi
    fi
    if ! launchctl kickstart -k "${GUI_DOMAIN}/${SERVICE_NAME}" 2>/dev/null; then
        if ! launchctl start "$SERVICE_NAME"; then
            echo -e "${RED}Error:${NC} failed to start ${SERVICE_NAME}; rolling back" >&2
            _install_rollback || true
            exit 1
        fi
    fi

    local PID=""
    PID="$(wait_until_running 10 || true)"
    if [ -z "$PID" ]; then
        echo -e "${RED}Error:${NC} launchd did not report state=running with a live PID for ${SERVICE_NAME} after install; rolling back" >&2
        _install_rollback || true
        exit 1
    fi

    _INSTALL_PHASE="done"
    trap - INT TERM HUP EXIT
    _install_cleanup_on_exit
    echo -e "${GREEN}✓${NC} Service installed and running (PID $PID)"
}

uninstall_service() {
    echo "Uninstalling ${SERVICE_NAME} service..."
    local q="" load_rc="" cur_run="" prev_pid="" prev_lstart=""
    q="$(query_service_state)"
    IFS=$'\t' read -r load_rc cur_run prev_pid <<< "$q"
    if [ "$load_rc" = "2" ]; then
        echo -e "${RED}Error:${NC} failed to query launchd state; keeping $PLIST_PATH intact" >&2
        exit 1
    elif [ "$load_rc" = "0" ]; then
        if [ -n "$prev_pid" ] && kill -0 "$prev_pid" 2>/dev/null; then
            prev_lstart="$(capture_pid_lstart "$prev_pid" || true)"
        fi
        if ! unload_existing_service; then
            echo -e "${RED}Error:${NC} failed to unload ${SERVICE_NAME}; keeping $PLIST_PATH intact" >&2
            exit 1
        fi
        local wait_rc=0
        wait_until_unloaded 10 "$prev_pid" "$prev_lstart" || wait_rc=$?
        if [ "$wait_rc" -ne 0 ]; then
            echo -e "${RED}Error:${NC} ${SERVICE_NAME} is still loaded or original process still running after unload; keeping $PLIST_PATH intact" >&2
            exit 1
        fi
    fi

    if [ -f "$PLIST_PATH" ]; then
        if ! rm -f "$PLIST_PATH" || [ -e "$PLIST_PATH" ]; then
            echo -e "${RED}Error:${NC} failed to remove plist file $PLIST_PATH" >&2
            exit 1
        fi
        echo -e "${GREEN}✓${NC} Removed plist file"
    fi
    echo -e "${GREEN}✓${NC} Service uninstalled"
}

start_service() {
    if ! is_installed; then
        echo -e "${RED}Error:${NC} Service not installed. Run: $0 install" >&2
        exit 1
    fi
    echo "Starting ${SERVICE_NAME}..."
    local q="" load_rc="" cur_run="" cur_pid=""
    q="$(query_service_state)"
    IFS=$'\t' read -r load_rc cur_run cur_pid <<< "$q"
    if [ "$load_rc" = "2" ]; then
        echo -e "${RED}Error:${NC} failed to query launchd state for ${SERVICE_NAME}" >&2
        exit 1
    elif [ "$load_rc" = "1" ]; then
        if ! launchctl bootstrap "$GUI_DOMAIN" "$PLIST_PATH" 2>/dev/null; then
            launchctl load -w "$PLIST_PATH"
        fi
    fi
    launchctl kickstart -k "${GUI_DOMAIN}/${SERVICE_NAME}" 2>/dev/null || \
        launchctl start "$SERVICE_NAME"

    local PID=""
    PID="$(wait_until_running 10 || true)"
    if [ -z "$PID" ]; then
        echo -e "${RED}Error:${NC} Failed to start ${SERVICE_NAME} (launchd did not report state=running with a live PID)" >&2
        exit 1
    fi
    echo -e "${GREEN}✓${NC} Service started (PID $PID)"
}

stop_service() {
    if ! is_installed; then
        echo -e "${RED}Error:${NC} Service not installed" >&2
        exit 1
    fi
    echo "Stopping ${SERVICE_NAME}..."
    local q="" load_rc="" cur_run="" prev_pid="" prev_lstart=""
    q="$(query_service_state)"
    IFS=$'\t' read -r load_rc cur_run prev_pid <<< "$q"
    if [ "$load_rc" = "2" ]; then
        echo -e "${RED}Error:${NC} failed to query launchd state for ${SERVICE_NAME}" >&2
        exit 1
    elif [ "$load_rc" = "0" ]; then
        if [ -n "$prev_pid" ] && kill -0 "$prev_pid" 2>/dev/null; then
            prev_lstart="$(capture_pid_lstart "$prev_pid" || true)"
        fi
        if ! unload_existing_service; then
            echo -e "${RED}Error:${NC} failed to unload ${SERVICE_NAME}" >&2
            exit 1
        fi
        local wait_rc=0
        wait_until_unloaded 10 "$prev_pid" "$prev_lstart" || wait_rc=$?
        if [ "$wait_rc" -ne 0 ]; then
            echo -e "${RED}Error:${NC} ${SERVICE_NAME} is still loaded or original process still running after stop" >&2
            exit 1
        fi
    fi
    echo -e "${GREEN}✓${NC} Service stopped"
}

restart_service() {
    echo "Restarting ${SERVICE_NAME}..."
    stop_service
    sleep 1
    start_service
}

show_status() {
    echo "Service: ${SERVICE_NAME}"
    if is_installed; then
        echo -e "Installed: ${GREEN}✓${NC} Yes ($PLIST_PATH)"
    else
        echo -e "Installed: ${RED}✗${NC} No"
        return
    fi

    local q="" load_rc="" cur_run="" cur_pid=""
    q="$(query_service_state)"
    IFS=$'\t' read -r load_rc cur_run cur_pid <<< "$q"
    if [ "$load_rc" = "0" ] && [ "$cur_run" = "1" ] && [ -n "$cur_pid" ]; then
        echo -e "Status: ${GREEN}✓${NC} Running (PID $cur_pid)"
    elif [ "$load_rc" = "0" ]; then
        echo -e "Status: ${YELLOW}⚠${NC} Loaded in launchd but not confirmed running"
    elif [ "$load_rc" = "2" ]; then
        echo -e "Status: ${RED}✗${NC} Failed to query launchd state"
    else
        echo -e "Status: ${RED}✗${NC} Not running"
    fi

    echo "Log file: $LOG_FILE"
    if [ -f "$LOG_FILE" ]; then
        tail -n 5 "$LOG_FILE" 2>/dev/null || true
    fi
}

show_logs() {
    if [ ! -f "$LOG_FILE" ]; then
        echo -e "${YELLOW}⚠${NC} Log file not found: $LOG_FILE" >&2
        exit 1
    fi
    tail -f "$LOG_FILE"
}

case "${1:-}" in
    install)   install_service ;;
    uninstall) uninstall_service ;;
    start)     start_service ;;
    stop)      stop_service ;;
    restart)   restart_service ;;
    status)    show_status ;;
    logs)      show_logs ;;
    help|--help|-h|"") print_usage ;;
    *)
        echo -e "${RED}Error:${NC} Unknown command: $1" >&2
        print_usage
        exit 1
        ;;
esac

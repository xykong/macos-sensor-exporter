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

# Strictly requires launchctl print to report BOTH top-level `state = running` AND a live
# numeric `pid` in the same response (rejecting missing state, exiting, waiting, or list-only fallback).
get_running_pid() {
    local print_out="" parsed="" state="" pid=""
    if ! print_out="$(launchctl print "${GUI_DOMAIN}/${SERVICE_NAME}" 2>/dev/null)"; then
        return 1
    fi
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
            opens = gsub(/\{/, "{", $0)
            closes = gsub(/\}/, "}", $0)
            depth += opens - closes
        }
        END { printf "%s\t%s\n", state, pid }
    ')"
    state="${parsed%%$'\t'*}"
    pid="${parsed#*$'\t'}"
    if [ "$state" != "running" ]; then
        return 1
    fi
    if [[ "$pid" =~ ^[1-9][0-9]*$ ]] && kill -0 "$pid" 2>/dev/null; then
        printf '%s\n' "$pid"
        return 0
    fi
    return 1
}

# Captures any currently live PID associated with the service before unload so stop/uninstall
# can confirm the original process actually exits even after launchd drops its registration.
get_any_known_pid() {
    local print_out="" list_out="" pid=""
    if print_out="$(launchctl print "${GUI_DOMAIN}/${SERVICE_NAME}" 2>/dev/null)"; then
        pid="$(printf '%s\n' "$print_out" | awk '
            BEGIN { depth = 0; pid = "" }
            {
                if (depth <= 1 && pid == "" && match($0, /^[[:space:]]*pid[[:space:]]*=[[:space:]]*[1-9][0-9]*[[:space:]]*$/)) {
                    line = $0
                    sub(/^[[:space:]]*pid[[:space:]]*=[[:space:]]*/, "", line)
                    sub(/[[:space:]].*$/, "", line)
                    pid = line
                }
                depth += gsub(/\{/, "{", $0) - gsub(/\}/, "}", $0)
            }
            END { print pid }
        ')"
    fi
    if [ -z "$pid" ]; then
        if list_out="$(launchctl list 2>/dev/null)"; then
            pid="$(printf '%s\n' "$list_out" | awk -v s="$SERVICE_NAME" '
                BEGIN { pid = "" }
                $3 == s && $1 ~ /^[1-9][0-9]*$/ { pid = $1 }
                END { print pid }
            ')"
        fi
    fi
    if [[ "$pid" =~ ^[1-9][0-9]*$ ]] && kill -0 "$pid" 2>/dev/null; then
        printf '%s\n' "$pid"
        return 0
    fi
    return 1
}

get_pid_lstart() {
    local pid="$1"
    ps -p "$pid" -o lstart= 2>/dev/null | sed 's/^[[:space:]]*//;s/[[:space:]]*$//' || true
}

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
    cur_lstart="$(get_pid_lstart "$pid")"
    if [ -z "$cur_lstart" ]; then
        return 1
    fi
    if [ -n "$orig_lstart" ] && [ "$cur_lstart" != "$orig_lstart" ]; then
        # PID was reused by an unrelated process after the original exited.
        return 1
    fi
    return 0
}

# Distinguishes: 0 = confirmed loaded, 1 = confirmed unloaded, 2 = launchctl query failed.
# Reads the entire launchctl list stream to EOF in a single awk invocation (zero SIGPIPE 141
# truncation on long service lists under set -o pipefail).
service_loaded_state() {
    if launchctl print "${GUI_DOMAIN}/${SERVICE_NAME}" >/dev/null 2>&1; then
        return 0
    fi
    local list_out="" found=""
    if ! list_out="$(launchctl list 2>/dev/null)"; then
        return 2
    fi
    if ! found="$(printf '%s\n' "$list_out" | awk -v s="$SERVICE_NAME" '
        BEGIN { hit = 0 }
        $3 == s { hit = 1 }
        END { print hit }
    ')"; then
        return 2
    fi
    if [ "$found" = "1" ]; then
        return 0
    fi
    return 1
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
    local rc=0
    for _ in $(seq 1 "$attempts"); do
        rc=0
        service_loaded_state || rc=$?
        if [ "$rc" -eq 2 ]; then
            return 2
        fi
        if [ "$rc" -eq 1 ] && ! get_running_pid >/dev/null && ! is_original_pid_alive "$prev_pid" "$prev_lstart"; then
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

    # Render and validate into a temporary file FIRST so an existing plist is never clobbered
    # if launchctl query, unload, or startup fails.
    _INSTALL_TMP_PLIST="$(mktemp "${LAUNCH_AGENTS_DIR}/.${PLIST_FILE}.tmp.XXXXXX")"
    _INSTALL_BAK_PLIST=""
    cleanup_install_tmps() {
        [ -n "${_INSTALL_TMP_PLIST:-}" ] && [ -f "$_INSTALL_TMP_PLIST" ] && rm -f "$_INSTALL_TMP_PLIST"
        [ -n "${_INSTALL_BAK_PLIST:-}" ] && [ -f "$_INSTALL_BAK_PLIST" ] && rm -f "$_INSTALL_BAK_PLIST"
    }
    trap cleanup_install_tmps EXIT

    cp "$LOCAL_PLIST" "$_INSTALL_TMP_PLIST"
    plutil -replace ProgramArguments.0 -string "$BINARY_PATH" "$_INSTALL_TMP_PLIST"
    plutil -replace StandardOutPath -string "$LOG_FILE" "$_INSTALL_TMP_PLIST"
    plutil -replace StandardErrorPath -string "$LOG_FILE" "$_INSTALL_TMP_PLIST"
    plutil -lint "$_INSTALL_TMP_PLIST" >/dev/null

    local load_rc=0 prev_pid="" prev_lstart=""
    service_loaded_state || load_rc=$?
    if [ "$load_rc" -eq 2 ]; then
        echo -e "${RED}Error:${NC} failed to query launchd state for ${SERVICE_NAME}; existing plist untouched" >&2
        exit 1
    elif [ "$load_rc" -eq 0 ]; then
        prev_pid="$(get_any_known_pid || true)"
        if [ -n "$prev_pid" ]; then
            prev_lstart="$(get_pid_lstart "$prev_pid")"
        fi
        if ! unload_existing_service; then
            echo -e "${RED}Error:${NC} failed to unload existing ${SERVICE_NAME} before reinstall; existing plist untouched" >&2
            exit 1
        fi
        local wait_rc=0
        wait_until_unloaded 10 "$prev_pid" "$prev_lstart" || wait_rc=$?
        if [ "$wait_rc" -ne 0 ]; then
            echo -e "${RED}Error:${NC} existing ${SERVICE_NAME} did not unload/exit cleanly before reinstall; existing plist untouched" >&2
            exit 1
        fi
    fi

    if [ -f "$PLIST_PATH" ]; then
        _INSTALL_BAK_PLIST="$(mktemp "${LAUNCH_AGENTS_DIR}/.${PLIST_FILE}.bak.XXXXXX")"
        cp -p "$PLIST_PATH" "$_INSTALL_BAK_PLIST"
    fi

    mv -f "$_INSTALL_TMP_PLIST" "$PLIST_PATH"
    _INSTALL_TMP_PLIST=""
    echo -e "${GREEN}✓${NC} Installed plist to $PLIST_PATH (binary=$BINARY_PATH)"

    rollback_install() {
        unload_existing_service >/dev/null 2>&1 || true
        if [ -n "${_INSTALL_BAK_PLIST:-}" ] && [ -f "$_INSTALL_BAK_PLIST" ]; then
            mv -f "$_INSTALL_BAK_PLIST" "$PLIST_PATH"
            _INSTALL_BAK_PLIST=""
        else
            rm -f "$PLIST_PATH"
        fi
    }

    if ! launchctl bootstrap "$GUI_DOMAIN" "$PLIST_PATH" 2>/dev/null; then
        if ! launchctl load -w "$PLIST_PATH"; then
            rollback_install
            echo -e "${RED}Error:${NC} failed to load ${SERVICE_NAME}; restored previous plist state" >&2
            exit 1
        fi
    fi
    if ! launchctl kickstart -k "${GUI_DOMAIN}/${SERVICE_NAME}" 2>/dev/null; then
        if ! launchctl start "$SERVICE_NAME"; then
            rollback_install
            echo -e "${RED}Error:${NC} failed to start ${SERVICE_NAME}; restored previous plist state" >&2
            exit 1
        fi
    fi

    local PID=""
    PID="$(wait_until_running 10 || true)"
    if [ -z "$PID" ]; then
        rollback_install
        echo -e "${RED}Error:${NC} launchd did not report state=running with a live PID for ${SERVICE_NAME} after install; restored previous plist state" >&2
        exit 1
    fi

    if [ -n "${_INSTALL_BAK_PLIST:-}" ] && [ -f "$_INSTALL_BAK_PLIST" ]; then
        rm -f "$_INSTALL_BAK_PLIST"
        _INSTALL_BAK_PLIST=""
    fi
    trap - EXIT
    echo -e "${GREEN}✓${NC} Service installed and running (PID $PID)"
}

uninstall_service() {
    echo "Uninstalling ${SERVICE_NAME} service..."
    local load_rc=0 prev_pid="" prev_lstart=""
    service_loaded_state || load_rc=$?
    if [ "$load_rc" -eq 2 ]; then
        echo -e "${RED}Error:${NC} failed to query launchd state; keeping $PLIST_PATH intact" >&2
        exit 1
    elif [ "$load_rc" -eq 0 ]; then
        prev_pid="$(get_any_known_pid || true)"
        if [ -n "$prev_pid" ]; then
            prev_lstart="$(get_pid_lstart "$prev_pid")"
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
        rm -f "$PLIST_PATH"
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
    local load_rc=0
    service_loaded_state || load_rc=$?
    if [ "$load_rc" -eq 2 ]; then
        echo -e "${RED}Error:${NC} failed to query launchd state for ${SERVICE_NAME}" >&2
        exit 1
    elif [ "$load_rc" -eq 1 ]; then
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
    local load_rc=0 prev_pid="" prev_lstart=""
    service_loaded_state || load_rc=$?
    if [ "$load_rc" -eq 2 ]; then
        echo -e "${RED}Error:${NC} failed to query launchd state for ${SERVICE_NAME}" >&2
        exit 1
    elif [ "$load_rc" -eq 0 ]; then
        prev_pid="$(get_any_known_pid || true)"
        if [ -n "$prev_pid" ]; then
            prev_lstart="$(get_pid_lstart "$prev_pid")"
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

    local PID="" load_rc=0
    PID="$(get_running_pid || true)"
    service_loaded_state || load_rc=$?
    if [ -n "$PID" ]; then
        echo -e "Status: ${GREEN}✓${NC} Running (PID $PID)"
    elif [ "$load_rc" -eq 0 ]; then
        echo -e "Status: ${YELLOW}⚠${NC} Loaded in launchd but not confirmed running"
    elif [ "$load_rc" -eq 2 ]; then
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

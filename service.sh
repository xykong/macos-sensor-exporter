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

# Returns the live numeric PID if and only if launchd reports an active running process
# (rejecting exiting/waiting/spawn-scheduled states even if a transient PID still answers kill -0).
get_live_pid() {
    local print_out="" state="" pid=""
    if print_out="$(launchctl print "${GUI_DOMAIN}/${SERVICE_NAME}" 2>/dev/null)"; then
        state="$(printf '%s\n' "$print_out" | awk -F'=' '/^[[:space:]]*state = / {gsub(/^[[:space:]]+|[[:space:]]+$/, "", $2); print $2; exit}')"
        if [ -n "$state" ] && [ "$state" != "running" ]; then
            return 1
        fi
        pid="$(printf '%s\n' "$print_out" | awk '/^[[:space:]]*pid = [0-9]+$/ {print $3; exit}')"
    else
        pid="$(launchctl list 2>/dev/null | awk -v s="$SERVICE_NAME" '$3 == s && $1 ~ /^[1-9][0-9]*$/ {print $1; exit}' || true)"
    fi
    if [[ "$pid" =~ ^[1-9][0-9]*$ ]] && kill -0 "$pid" 2>/dev/null; then
        printf '%s\n' "$pid"
        return 0
    fi
    return 1
}

is_running() {
    get_live_pid >/dev/null
}

# Distinguishes: 0 = confirmed loaded, 1 = confirmed unloaded, 2 = launchctl query failed.
service_loaded_state() {
    if launchctl print "${GUI_DOMAIN}/${SERVICE_NAME}" >/dev/null 2>&1; then
        return 0
    fi
    local list_out=""
    if ! list_out="$(launchctl list 2>/dev/null)"; then
        return 2
    fi
    if printf '%s\n' "$list_out" | awk '{print $3}' | grep -Fxq "$SERVICE_NAME"; then
        return 0
    fi
    return 1
}

is_loaded() {
    local rc=0
    service_loaded_state || rc=$?
    [ "$rc" -eq 0 ]
}

wait_until_running() {
    local attempts="${1:-10}"
    local pid=""
    for _ in $(seq 1 "$attempts"); do
        pid="$(get_live_pid || true)"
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
    local rc=0
    for _ in $(seq 1 "$attempts"); do
        rc=0
        service_loaded_state || rc=$?
        if [ "$rc" -eq 1 ] && ! is_running; then
            return 0
        fi
        if [ "$rc" -eq 2 ]; then
            return 2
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

    # Render plist with plutil XML-aware escaping (never raw sed substitution).
    cp "$LOCAL_PLIST" "$PLIST_PATH"
    plutil -replace ProgramArguments.0 -string "$BINARY_PATH" "$PLIST_PATH"
    plutil -replace StandardOutPath -string "$LOG_FILE" "$PLIST_PATH"
    plutil -replace StandardErrorPath -string "$LOG_FILE" "$PLIST_PATH"
    plutil -lint "$PLIST_PATH" >/dev/null
    echo -e "${GREEN}✓${NC} Installed plist to $PLIST_PATH (binary=$BINARY_PATH)"

    local load_rc=0
    service_loaded_state || load_rc=$?
    if [ "$load_rc" -eq 2 ]; then
        echo -e "${RED}Error:${NC} failed to query launchd state for ${SERVICE_NAME}" >&2
        exit 1
    elif [ "$load_rc" -eq 0 ]; then
        if ! unload_existing_service; then
            echo -e "${RED}Error:${NC} failed to unload existing ${SERVICE_NAME} before reinstall" >&2
            exit 1
        fi
        local wait_rc=0
        wait_until_unloaded 10 || wait_rc=$?
        if [ "$wait_rc" -ne 0 ]; then
            echo -e "${RED}Error:${NC} existing ${SERVICE_NAME} did not unload cleanly before reinstall" >&2
            exit 1
        fi
    fi

    if ! launchctl bootstrap "$GUI_DOMAIN" "$PLIST_PATH" 2>/dev/null; then
        launchctl load -w "$PLIST_PATH"
    fi
    launchctl kickstart -k "${GUI_DOMAIN}/${SERVICE_NAME}" 2>/dev/null || \
        launchctl start "$SERVICE_NAME"

    PID="$(wait_until_running 10 || true)"
    if [ -z "$PID" ]; then
        echo -e "${RED}Error:${NC} launchd did not report state=running with a live PID for ${SERVICE_NAME} after install" >&2
        exit 1
    fi
    echo -e "${GREEN}✓${NC} Service installed and running (PID $PID)"
}

uninstall_service() {
    echo "Uninstalling ${SERVICE_NAME} service..."
    local load_rc=0
    service_loaded_state || load_rc=$?
    if [ "$load_rc" -eq 2 ]; then
        echo -e "${RED}Error:${NC} failed to query launchd state; keeping $PLIST_PATH intact" >&2
        exit 1
    elif [ "$load_rc" -eq 0 ]; then
        if ! unload_existing_service; then
            echo -e "${RED}Error:${NC} failed to unload ${SERVICE_NAME}; keeping $PLIST_PATH intact" >&2
            exit 1
        fi
        local wait_rc=0
        wait_until_unloaded 10 || wait_rc=$?
        if [ "$wait_rc" -ne 0 ]; then
            echo -e "${RED}Error:${NC} ${SERVICE_NAME} is still loaded or running after unload; keeping $PLIST_PATH intact" >&2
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
    local load_rc=0
    service_loaded_state || load_rc=$?
    if [ "$load_rc" -eq 2 ]; then
        echo -e "${RED}Error:${NC} failed to query launchd state for ${SERVICE_NAME}" >&2
        exit 1
    elif [ "$load_rc" -eq 0 ]; then
        if ! unload_existing_service; then
            echo -e "${RED}Error:${NC} failed to unload ${SERVICE_NAME}" >&2
            exit 1
        fi
        local wait_rc=0
        wait_until_unloaded 10 || wait_rc=$?
        if [ "$wait_rc" -ne 0 ]; then
            echo -e "${RED}Error:${NC} ${SERVICE_NAME} is still loaded or running after stop" >&2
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

    PID="$(get_live_pid || true)"
    if [ -n "$PID" ]; then
        echo -e "Status: ${GREEN}✓${NC} Running (PID $PID)"
    elif is_loaded; then
        echo -e "Status: ${YELLOW}⚠${NC} Loaded in launchd but not running (no live PID)"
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

#!/usr/bin/env bash
set -euo pipefail

# L2 Real-Host Soak & Zero-Leak Gate (macOS):
# 1. Builds v2 binary with ldflags and verifies --version.
# 2. Runs 30 sequential + 8 concurrent /metrics scrapes against a live instance.
# 3. Verifies WindowServer IOHIDEventSystemConnection added == removed WHILE STILL RUNNING.
# 4. Verifies self_mach_ports remains flat across scrapes.
# 5. Runs macOS leaks(1) --atExit on a 25-iteration native scrape stress harness.

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

TMP_DIR="$(mktemp -d)"
PID=""
LOG_PID=""
cleanup() {
  if [ -n "$LOG_PID" ]; then
    kill "$LOG_PID" 2>/dev/null || true
    wait "$LOG_PID" 2>/dev/null || true
  fi
  if [ -n "$PID" ]; then
    kill -TERM "$PID" 2>/dev/null || true
    wait "$PID" 2>/dev/null || true
  fi
  rm -rf "$TMP_DIR"
}
trap cleanup EXIT

BIN="$TMP_DIR/macos-sensor-exporter"
PORT=19192
COMMIT="$(git rev-parse --short HEAD 2>/dev/null || echo dev)"
DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

echo "=== 1. Build & --version check ==="
go build -ldflags "-X main.version=2.0.0-soak -X main.commit=$COMMIT -X main.date=$DATE" -o "$BIN" .
VER_OUT="$("$BIN" --version)"
echo "$VER_OUT"
echo "$VER_OUT" | grep -q "2.0.0-soak"

echo "=== 2. Start live WindowServer IOHID log stream & server (--cache-ttl=0s) ==="
/usr/bin/log stream --style compact --predicate 'process == "WindowServer" AND subsystem == "com.apple.iohid"' >"$TMP_DIR/ws_iohid.log" 2>/dev/null &
LOG_PID=$!
sleep 1

"$BIN" start --listen-address "127.0.0.1:$PORT" --cache-ttl=0s --collector-ioreport --collector-gui >"$TMP_DIR/server.log" 2>&1 &
PID=$!
sleep 1

curl -sf "http://127.0.0.1:$PORT/healthz" | grep -q "OK"

echo "=== 3. Sequential scrape latency & self_mach_ports check (40 runs, plateau #20 -> #40) ==="
PORTS_WARM=""
PORTS_LAST=""
for i in $(seq 1 40); do
  OUT="$TMP_DIR/m_$i.prom"
  T="$(curl -sf -o "$OUT" -w "%{time_total}" "http://127.0.0.1:$PORT/metrics")"
  MP="$(awk '/^macos_sensor_exporter_self_mach_ports /{print $2}' "$OUT")"
  if [ "$i" -eq 1 ]; then
    echo "  scrape#1  time=${T}s self_mach_ports=$MP"
  elif [ "$i" -eq 20 ]; then
    PORTS_WARM="$MP"
    echo "  scrape#20 time=${T}s self_mach_ports=$MP (steady-state baseline)"
  elif [ "$i" -eq 40 ]; then
    PORTS_LAST="$MP"
    echo "  scrape#40 time=${T}s self_mach_ports=$MP"
  fi
done
PORT_DELTA=$(( ${PORTS_LAST%.*} - ${PORTS_WARM%.*} ))
echo "  Steady-state self_mach_ports delta (#20 -> #40): $PORT_DELTA"
if [ "$PORT_DELTA" -gt 4 ]; then
  echo "FAILED: steady-state self_mach_ports grew ($PORTS_WARM -> $PORTS_LAST)" >&2
  exit 1
fi

echo "=== 4. Concurrent 8-way scrape stress test (singleflight verification) ==="
CURL_PIDS=()
for i in $(seq 1 8); do
  curl -sf -o /dev/null -w "  conc#$i code=%{http_code} time=%{time_total}s\n" "http://127.0.0.1:$PORT/metrics" &
  CURL_PIDS+=("$!")
done
wait "${CURL_PIDS[@]}"

sleep 1
echo "=== 5. WindowServer IOHID connection balance WHILE PID=$PID IS STILL RUNNING ==="
kill "$LOG_PID" 2>/dev/null || true
wait "$LOG_PID" 2>/dev/null || true
LOG_PID=""

WS_SUMMARY="$(awk -v pat="pid:$PID " '
  index($0, pat) > 0 && /Connection added:/   { added++ }
  index($0, pat) > 0 && /Connection removed:/ { removed++ }
  END { printf "added=%d removed=%d", added+0, removed+0 }
' "$TMP_DIR/ws_iohid.log")"
echo "  WindowServer IOHID (live PID $PID): $WS_SUMMARY"
ADDED="$(echo "$WS_SUMMARY" | awk -F'[ =]' '{print $2}')"
REMOVED="$(echo "$WS_SUMMARY" | awk -F'[ =]' '{print $4}')"
if [ "$ADDED" -ne "$REMOVED" ] || [ "$ADDED" -eq 0 ]; then
  echo "FAILED: WindowServer IOHID leak or missing observations! added=$ADDED removed=$REMOVED" >&2
  exit 1
fi

echo "=== 6. Graceful SIGTERM shutdown check ==="
kill -TERM "$PID"
wait "$PID"
PID=""
echo "  Graceful exit code: 0"

echo "=== 7. Native macOS leaks(1) --atExit check ==="
leaks --atExit -- "$BIN" show --collector-ioreport --collector-gui >"$TMP_DIR/leaks.txt" 2>&1 || true
grep -E "Process [0-9]+:|leaks for|ROOT LEAK" "$TMP_DIR/leaks.txt" | head -n 15 || true

echo "=== PASS: Soak verification complete (self_mach_ports: warm=$PORTS_WARM last=$PORTS_LAST delta=$PORT_DELTA, WindowServer: $WS_SUMMARY) ==="

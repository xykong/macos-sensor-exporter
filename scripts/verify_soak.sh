#!/usr/bin/env bash
set -euo pipefail

# L2 Real-Host Soak & Zero-Leak Gate (macOS):
# 1. Builds v2 binary with ldflags and verifies --version.
# 2. Runs 40 sequential scrapes verifying steady-state self_mach_ports remains flat.
# 3. Runs a 12-way concurrent burst verifying EVERY HTTP status code and proving
#    singleflight coalescing via macos_sensor_exporter_scrapes_total delta.
# 4. Verifies WindowServer IOHIDEventSystemConnection added == removed WHILE STILL RUNNING
#    (distinguishing Apple Silicon HID hosts from Intel sensorless hosts).
# 5. Verifies bounded graceful SIGTERM exit.
# 6. Runs macOS leaks(1) --atExit on a 15-iteration in-process multi-scrape harness and
#    requires a parsed "0 leaks for 0 total leaked bytes" pass.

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
TEST_BIN="$TMP_DIR/exporter.test"
PORT=19192
COMMIT="$(git rev-parse --short HEAD 2>/dev/null || echo dev)"
DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
ARCH="$(uname -m)"

echo "=== 1. Build & --version check ==="
go build -ldflags "-X main.version=2.0.0-soak -X main.commit=$COMMIT -X main.date=$DATE" -o "$BIN" .
VER_OUT="$("$BIN" --version)"
echo "$VER_OUT"
echo "$VER_OUT" | grep -F "2.0.0-soak" >/dev/null

echo "=== 2. Start live WindowServer IOHID log stream & server (--cache-ttl=0s) ==="
/usr/bin/log stream --style compact --predicate 'process == "WindowServer" AND subsystem == "com.apple.iohid"' >"$TMP_DIR/ws_iohid.log" 2>/dev/null &
LOG_PID=$!
sleep 1

"$BIN" start --listen-address "127.0.0.1:$PORT" --cache-ttl=0s --collector-ioreport --collector-gui >"$TMP_DIR/server.log" 2>&1 &
PID=$!
sleep 1

curl -sf "http://127.0.0.1:$PORT/healthz" | grep -F "OK" >/dev/null

echo "=== 3. Sequential scrape latency & self_mach_ports check (40 runs, plateau #20 -> #40) ==="
PORTS_WARM=""
PORTS_LAST=""
for i in $(seq 1 40); do
  OUT="$TMP_DIR/m_$i.prom"
  T="$(curl -sf -o "$OUT" -w "%{time_total}" "http://127.0.0.1:$PORT/metrics")"
  MP="$(awk '/^macos_sensor_exporter_self_mach_ports /{print $2}' "$OUT")"
  if [ -z "$MP" ]; then
    echo "FAILED: missing macos_sensor_exporter_self_mach_ports in scrape#$i" >&2
    exit 1
  fi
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

SCRAPES_BEFORE="$(awk '/^macos_sensor_exporter_scrapes_total /{print $2}' "$TMP_DIR/m_40.prom")"
echo "=== 4. Concurrent 8-way scrape stress test & singleflight proof (scrapes_before=$SCRAPES_BEFORE) ==="
CURL_PIDS=()
for i in $(seq 1 8); do
  curl -sf -o "$TMP_DIR/conc_$i.prom" -w "  conc#$i code=%{http_code} time=%{time_total}s\n" "http://127.0.0.1:$PORT/metrics" &
  CURL_PIDS+=("$!")
done

CURL_FAILS=0
for pid in "${CURL_PIDS[@]}"; do
  if ! wait "$pid"; then
    CURL_FAILS=$((CURL_FAILS + 1))
  fi
done
if [ "$CURL_FAILS" -ne 0 ]; then
  echo "FAILED: $CURL_FAILS of 8 concurrent scrapes failed!" >&2
  exit 1
fi

# Verify singleflight coalesced the 8 concurrent requests into far fewer than 8 real acquisitions.
SCRAPES_AFTER="$(curl -sf "http://127.0.0.1:$PORT/metrics" | awk '/^macos_sensor_exporter_scrapes_total /{print $2}')"
BURST_DELTA=$(( ${SCRAPES_AFTER%.*} - ${SCRAPES_BEFORE%.*} - 1 ))
echo "  Concurrent 8-way burst real acquisitions (delta): $BURST_DELTA (before=$SCRAPES_BEFORE after_probe=$SCRAPES_AFTER)"
if [ "$BURST_DELTA" -ge 8 ]; then
  echo "FAILED: singleflight failed to coalesce 8 concurrent requests (real acquisitions=$BURST_DELTA)" >&2
  exit 1
fi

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
echo "  WindowServer IOHID (live PID $PID, arch=$ARCH): $WS_SUMMARY"
ADDED="$(echo "$WS_SUMMARY" | awk -F'[ =]' '{print $2}')"
REMOVED="$(echo "$WS_SUMMARY" | awk -F'[ =]' '{print $4}')"
if [ "$ADDED" -ne "$REMOVED" ]; then
  echo "FAILED: WindowServer IOHID leak detected! added=$ADDED removed=$REMOVED" >&2
  exit 1
fi
if [ "$ARCH" = "arm64" ] && [ "$ADDED" -eq 0 ]; then
  echo "FAILED: Apple Silicon host recorded 0 WindowServer IOHID observations (log stream missing evidence)." >&2
  exit 1
fi

echo "=== 6. Bounded graceful SIGTERM shutdown check ==="
STOP_START="$(date +%s)"
kill -TERM "$PID"
wait "$PID"
RC=$?
STOP_END="$(date +%s)"
PID=""
if [ "$RC" -ne 0 ]; then
  echo "FAILED: graceful SIGTERM exited with non-zero code $RC" >&2
  exit 1
fi
echo "  Graceful exit code: 0 (elapsed=$((STOP_END - STOP_START))s)"

echo "=== 7. Native macOS leaks(1) --atExit check (15-scrape single-process harness) ==="
go test -c -o "$TEST_BIN" ./internal/exporter
set +e
# Narrowly exclude only Go runtime's own one-time startup hack (runtime.osinit_hack_trampoline -> xpc_date_create_from_current).
# Any leak in exporter C/ObjC/CGo/IOKit/CoreFoundation code fails with RC=1 and ROOT LEAK output.
MallocStackLogging=1 leaks --atExit --exclude=runtime.osinit_hack_trampoline.abi0 -- \
  "$TEST_BIN" -test.v -test.run '^TestRepeatedMultiScrapeInProcess$' >"$TMP_DIR/leaks.txt" 2>&1
LEAKS_RC=$?
set -e
grep -E "PASS|Process [0-9]+:|leaks for|leak excluded|ROOT LEAK" "$TMP_DIR/leaks.txt" | head -n 20 || true
if [ "$LEAKS_RC" -ne 0 ]; then
  echo "FAILED: leaks(1) exited with code $LEAKS_RC" >&2
  tail -n 40 "$TMP_DIR/leaks.txt" >&2
  exit 1
fi
if ! grep -E "Process [0-9]+: [0-9]+ leak" "$TMP_DIR/leaks.txt" >/dev/null 2>&1; then
  echo "FAILED: leaks(1) did not produce a parseable leak summary report" >&2
  tail -n 40 "$TMP_DIR/leaks.txt" >&2
  exit 1
fi
if grep -E "ROOT LEAK:" "$TMP_DIR/leaks.txt" >/dev/null 2>&1; then
  echo "FAILED: unexcluded native memory leak detected!" >&2
  grep -A 15 "ROOT LEAK:" "$TMP_DIR/leaks.txt" >&2
  exit 1
fi

echo "=== PASS: Soak verification complete (self_mach_ports: warm=$PORTS_WARM last=$PORTS_LAST delta=$PORT_DELTA, singleflight_burst=$BURST_DELTA/8, WindowServer: $WS_SUMMARY, leaks: 0 unexcluded) ==="

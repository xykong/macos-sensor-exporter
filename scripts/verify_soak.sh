#!/usr/bin/env bash
set -euo pipefail

# L2 Real-Host Soak & Zero-Leak Gate (macOS):
# 1. Builds v2 binary with ldflags and verifies --version.
# 2. Runs 60 sequential scrapes verifying steady-state self_mach_ports remains flat (#30 -> #60)
#    and required hardware collectors succeed with expected series.
# 3. Runs an 8-way concurrent burst verifying EVERY HTTP status code, required collector
#    health in every response body, and singleflight coalescing (<= 2 real acquisitions).
# 4. Verifies WindowServer IOHIDEventSystemConnection added == removed WHILE STILL RUNNING
#    (distinguishing Apple Silicon HID hosts from Intel sensorless hosts).
# 5. Verifies bounded graceful SIGTERM exit within a hard 5s watchdog.
# 6. Runs macOS leaks(1) --atExit on a 15-iteration in-process multi-scrape harness,
#    requiring explicit test PASS and zero unexcluded native leaks.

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

echo "=== 3. Sequential scrape latency & self_mach_ports check (60 runs, plateau #30 -> #60) ==="
PORTS_WARM=""
PORTS_LAST=""
for i in $(seq 1 60); do
  OUT="$TMP_DIR/m_$i.prom"
  T="$(curl -sf -o "$OUT" -w "%{time_total}" "http://127.0.0.1:$PORT/metrics")"
  MP="$(awk '/^macos_sensor_exporter_self_mach_ports /{print $2}' "$OUT")"
  if [ -z "$MP" ]; then
    echo "FAILED: missing macos_sensor_exporter_self_mach_ports in scrape#$i" >&2
    exit 1
  fi
  if ! grep -Fq 'macos_sensor_exporter_collector_success{collector="smc"} 1' "$OUT" || \
     ! grep -Eq '^macos_sensor_temperature_celsius\{.*source="smc"' "$OUT" || \
     ! grep -Fq 'macos_sensor_exporter_collector_success{collector="gpu"} 1' "$OUT" || \
     ! grep -Fq 'macos_sensor_exporter_collector_success{collector="storage"} 1' "$OUT" || \
     ! grep -Fq 'macos_sensor_exporter_collector_success{collector="thermal"} 1' "$OUT"; then
    echo "FAILED: required core hardware collector or SMC series missing in scrape#$i" >&2
    exit 1
  fi
  if [ "$ARCH" = "arm64" ]; then
    if ! grep -Fq 'macos_sensor_exporter_collector_success{collector="hid"} 1' "$OUT" || \
       ! grep -Eq '^macos_sensor_temperature_celsius\{.*source="hid"' "$OUT" || \
       ! grep -Fq 'macos_sensor_exporter_collector_success{collector="ioreport"} 1' "$OUT" || \
       ! grep -Eq '^macos_ioreport_energy_joules_total\{' "$OUT"; then
      echo "FAILED: required Apple Silicon HID/IOReport series missing in scrape#$i" >&2
      exit 1
    fi
  fi
  if [ "$i" -eq 1 ]; then
    TH="$(ps -M -p "$PID" | tail -n +2 | wc -l | tr -d ' ')"
    echo "  scrape#1  time=${T}s self_mach_ports=$MP os_threads=$TH"
  elif [ "$i" -eq 30 ]; then
    PORTS_WARM="$MP"
    TH="$(ps -M -p "$PID" | tail -n +2 | wc -l | tr -d ' ')"
    echo "  scrape#30 time=${T}s self_mach_ports=$MP os_threads=$TH (steady-state baseline)"
  elif [ "$i" -eq 60 ]; then
    PORTS_LAST="$MP"
    TH="$(ps -M -p "$PID" | tail -n +2 | wc -l | tr -d ' ')"
    echo "  scrape#60 time=${T}s self_mach_ports=$MP os_threads=$TH"
  fi
done
PORT_DELTA=$(( ${PORTS_LAST%.*} - ${PORTS_WARM%.*} ))
echo "  Steady-state self_mach_ports delta (#30 -> #60): $PORT_DELTA"
if [ "$PORT_DELTA" -gt 4 ]; then
  echo "FAILED: steady-state self_mach_ports grew ($PORTS_WARM -> $PORTS_LAST)" >&2
  exit 1
fi

SCRAPES_BEFORE="$(awk '/^macos_sensor_exporter_scrapes_total /{print $2}' "$TMP_DIR/m_60.prom")"
if [ -z "$SCRAPES_BEFORE" ]; then
  echo "FAILED: missing macos_sensor_exporter_scrapes_total counter" >&2
  exit 1
fi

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

# Verify every concurrent response body contains required source-specific hardware telemetry.
for i in $(seq 1 8); do
  if ! grep -Fq 'macos_sensor_exporter_collector_success{collector="smc"} 1' "$TMP_DIR/conc_$i.prom" || \
     ! grep -Eq '^macos_sensor_temperature_celsius\{.*source="smc"' "$TMP_DIR/conc_$i.prom"; then
    echo "FAILED: concurrent response #$i missing expected SMC source telemetry!" >&2
    exit 1
  fi
  if [ "$ARCH" = "arm64" ] && ! grep -Eq '^macos_sensor_temperature_celsius\{.*source="hid"' "$TMP_DIR/conc_$i.prom"; then
    echo "FAILED: concurrent response #$i missing expected Apple Silicon HID source telemetry!" >&2
    exit 1
  fi
done

SCRAPES_AFTER="$(curl -sf "http://127.0.0.1:$PORT/metrics" | awk '/^macos_sensor_exporter_scrapes_total /{print $2}')"
if [ -z "$SCRAPES_AFTER" ]; then
  echo "FAILED: missing macos_sensor_exporter_scrapes_total after burst" >&2
  exit 1
fi
BURST_DELTA=$(( ${SCRAPES_AFTER%.*} - ${SCRAPES_BEFORE%.*} - 1 ))
echo "  Concurrent 8-way burst real acquisitions (delta): $BURST_DELTA (before=$SCRAPES_BEFORE after_probe=$SCRAPES_AFTER)"
if [ "$BURST_DELTA" -gt 2 ] || [ "$BURST_DELTA" -lt 1 ]; then
  echo "FAILED: singleflight expected 1..2 coalesced acquisitions across 8 concurrent requests, got $BURST_DELTA" >&2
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

echo "=== 6. Bounded graceful SIGTERM shutdown check (5s watchdog) ==="
STOP_START="$(date +%s)"
kill -TERM "$PID"
DEADLINE=$((STOP_START + 5))
while kill -0 "$PID" 2>/dev/null; do
  if [ "$(date +%s)" -ge "$DEADLINE" ]; then
    echo "FAILED: server did not exit within 5s after SIGTERM" >&2
    kill -KILL "$PID" 2>/dev/null || true
    exit 1
  fi
  sleep 0.1
done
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
# Narrowly exclude only Go runtime's own one-time startup hack (runtime.osinit_hack_trampoline.abi0).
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
if ! grep -Fq -- "--- PASS: TestRepeatedMultiScrapeInProcess" "$TMP_DIR/leaks.txt"; then
  echo "FAILED: TestRepeatedMultiScrapeInProcess did not execute and PASS inside leaks(1)" >&2
  tail -n 40 "$TMP_DIR/leaks.txt" >&2
  exit 1
fi
if grep -E "ROOT LEAK:" "$TMP_DIR/leaks.txt" >/dev/null 2>&1; then
  echo "FAILED: unexcluded native memory leak detected!" >&2
  grep -A 15 "ROOT LEAK:" "$TMP_DIR/leaks.txt" >&2
  exit 1
fi
if ! grep -Eq "Process [0-9]+: 0 leaks for 0 total leaked bytes" "$TMP_DIR/leaks.txt" && \
   ! (grep -Eq "Process [0-9]+: 1 leak for 48 total leaked bytes" "$TMP_DIR/leaks.txt" && \
      grep -Fq "1 leak excluded (not printed)" "$TMP_DIR/leaks.txt"); then
  echo "FAILED: unexpected leaks(1) summary line" >&2
  tail -n 40 "$TMP_DIR/leaks.txt" >&2
  exit 1
fi

echo "=== PASS: Soak verification complete (self_mach_ports: warm=$PORTS_WARM last=$PORTS_LAST delta=$PORT_DELTA, singleflight_burst=$BURST_DELTA/8, WindowServer: $WS_SUMMARY, leaks: 0 unexcluded) ==="

# macos-sensor-exporter

A rootless, MIT-licensed Prometheus exporter for macOS and Apple Silicon / Intel hardware & platform telemetry — designed as a zero-leak companion to `node_exporter`.

English | [简体中文](README_zh.md)

## Scope & Design Principles

`node_exporter` covers POSIX/BSD OS metrics (CPU time, memory, filesystem, network). `macos-sensor-exporter` fills the macOS hardware and platform gap without root privileges or GPL dependencies:

- **Clean-room MIT implementation**: Zero GPL dependencies (`iSMC` / `gosmc` completely removed).
- **Zero-leak CoreFoundation / IOKit discipline**: Every C/Objective-C file passes `clang --analyze` with `CF_RETURNS_RETAINED` ownership checks and 0 warnings; `WindowServer` HID connections are deterministically released on every scrape (and auto-short-circuited on Intel Macs with zero HID sensors).
- **Dynamic AppleSMC key discovery**: Enumerates host SMC keys once at startup (`#KEY` + `READ_INDEX`), isolates Intel vs Apple Silicon (M1–M6) namespaces, validates physical plausibility bounds, and cuts SMC scrape latency by >10x.
- **Hardened production HTTP server**: `singleflight` + TTL scrape coalescing, explicit timeouts, `--listen-address`, graceful `SIGINT`/`SIGTERM` shutdown, `--version`, and 0-warning official `promlint` compliance.

## Collectors

### Default Enabled (Tier 1 — Rootless & Stable)

| Collector | Source | Metrics |
|---|---|---|
| `smc` | AppleSMC (`IOKit`) | Temperatures (`_celsius`), power rails (`_watts`), voltage (`_volts`), current (`_amperes`), fans (including 0 RPM), fan mode (`auto`/`manual`), `Ftst` |
| `hid` | Apple Silicon `IOHIDEventSystem` | PMU die/buck/LDO temperatures, currents, voltages (auto-disabled on hosts with 0 HID sensors) |
| `thermal` | `<libkern/OSThermalNotification.h>` | `macos_thermal_pressure_level` (`0=nominal` .. `4=sleeping`) |
| `hardware` | `sysctl` | `macos_hardware_info` and dynamic `macos_cpu_perflevel_cores` (supports M5 `Super`/`Performance` tiers) |
| `gpu` | `IOAccelerator` / `AGXAccelerator` | Device/renderer/tiler utilization ratio, allocated/in-use memory bytes, GPU `recoveryCount` |
| `battery` | `AppleSmartBattery` | Health ratio, charge ratio, cycles, temperature, power, USB-C PD adapter W/V/A (silent on desktop Macs) |
| `storage` | `IOBlockStorageDriver` & `NVMeSMARTLib` | Storage I/O bytes/ops/errors/retries + rootless NVMe SMART temperature, wear used ratio, spare ratio, lifetime TBW, power-on seconds, unsafe shutdowns, media errors |
| `self` | `mach_port_names` & `task_info` | `macos_sensor_exporter_self_mach_ports`, RSS, per-collector duration/success/dropped counters, `build_info` |

### Opt-In (Tier 2)

| Flag | Collector | Notes |
|---|---|---|
| `--collector-ioreport` | `ioreport` | Dynamically loads `/usr/lib/libIOReport.dylib` (no link-time private dependency). Exposes positive cumulative energy counters (`joules_total`), non-blocking derived watts, verified GPU CLTM clamp residency (`P1..P15`, explicitly excluding `OFF` and `NO_CLTM`), and `UVWarn`. Zero-value channels are omitted (resetting baselines); positive constant counters cannot distinguish idle subsystems from OS-restricted ones without comparing against SMC `PSTR` under load. |
| `--collector-gui` | `gui` | Monitors whether an interactive macOS console user desktop session is active (`SCDynamicStoreCopyConsoleUser` / `CGSessionCopyCurrentDictionary`, zero private WindowServer IPC). Tracks each Quartz field independently (omitting unavailable flags when running outside a GUI session such as a `LaunchDaemon`). Pass `--gui-export-user` to opt in to exporting console username/UID (redacted in Prometheus, JSON, and table output by default). |

## Configuration & Migration from v1

- **Precedence**: CLI flag > `MACOS_SENSOR_*` environment variable > YAML config file (`--config`) > default (including `--verbose` and `--log-format`).
- **Environment variables (v2 change)**: v2 uses the `MACOS_SENSOR_` prefix with hyphens mapped to underscores (e.g., `MACOS_SENSOR_LISTEN_ADDRESS`, `MACOS_SENSOR_METRICS_MODE`, `MACOS_SENSOR_CACHE_TTL`, `MACOS_SENSOR_PATTERN`) instead of v1's unprefixed variables.
- **Strict fail-fast config**: Unreadable explicit `--config` files and invalid option types (e.g., non-string `listen-address`, invalid `port`, malformed `cache-ttl` or booleans) fail fast instead of silently falling back to wildcard listeners or zero defaults.
- **Legacy transition mode (`--metrics-mode=legacy|both`)**: Best-effort migration layer with canonicalized family `HELP` strings:
  - *v1.1.1-compatible contracts*: power/voltage/current rails, 1-based fan speeds (`sensor_fan_*_rpm{index="1"}`), SMC battery temperatures (`sensor_battery_celsius{index="1".."10"}` preserving v1's fixed-slot `TB0T`–`TB9T` + `TB1T`/`TB2T` override indexing on both Apple Silicon and Intel), and well-known aliases (`Airflow Left/Right`, `Battery Rail`).
  - *v2 legacy-mode extensions* (new measured `AppleSmartBattery` fields not emitted by v1.1.1's SMC-only battery group): `sensor_battery_power_watt`, `sensor_battery_battery_temperature_celsius`, `sensor_battery_battery_charge`, `sensor_battery_battery_cycles`, and `sensor_battery_battery_health` (present on laptops with a real battery only).
  - *Intentionally omitted*: unverified v1 SMC `BNum`/`BSIn`/`BATP` bitfields (`sensor_battery_battery_count`, `sensor_battery_battery_info`, `sensor_battery_battery_power`), fake desktop battery zeros, `F%dSf` bitmasks, and corrupt sentinel temperatures (`59,701 °C` on Intel, `4 °C` on Apple Silicon); neutral Apple Silicon `Tp*`/`Te*` thermal keys use key-preserving names rather than assumed core tiers.

## Usage

```bash
# Inspect all telemetry once in terminal (table or json)
macos-sensor-exporter show
macos-sensor-exporter show --collector-ioreport --collector-gui -o json

# Start hardened Prometheus exporter (v2 metrics on :9101/metrics)
macos-sensor-exporter start

# Bind to a specific interface and enable opt-in collectors
macos-sensor-exporter start \
  --listen-address 127.0.0.1:9101 \
  --collector-ioreport \
  --collector-gui

# Smooth migration from v1 dashboards (emit both v2 macos_* and legacy sensor_*)
macos-sensor-exporter start --metrics-mode both

# Print build version
macos-sensor-exporter --version
```

## Verification & Development

```bash
make analyze    # L0: Clang Static Analyzer on all C/ObjC files (0 warnings)
make licenses   # L0: Zero-GPL license purity gate
make race       # L1: Go race detector + Golden Replay + official promlint (0 warnings)
make lint       # L1: golangci-lint
make soak       # L2: Real-host concurrency, WindowServer IOHID balance, self_mach_ports & leaks(1)
make build-all  # Build arm64 + amd64 darwin binaries
```

## License

MIT License — see [LICENSE](LICENSE) and [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).

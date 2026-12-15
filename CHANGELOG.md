# Changelog

## [2.0.0] - 2026-12-15

### Breaking Changes

- **Clean-Room MIT Architecture (Zero GPL Dependencies)**: Completely decoupled from `iSMC` (GPL-3.0) and `gosmc` (GPL-2.0+). Rebuilt all hardware and platform telemetry collectors from first principles under clean MIT licensing.
- **Standardized Prometheus v2 Metric Schema**: Replaced dynamic string-parsed `sensor_*` metric names with strongly-typed, low-cardinality `macos_*` metrics that pass official Prometheus `promlint` with 0 warnings (e.g. `macos_sensor_temperature_celsius{source,group,sensor,key}`, `macos_sensor_power_watts`, `macos_sensor_fan_rpm`).
  - Pass `--metrics-mode=legacy` or `--metrics-mode=both` during migration to preserve backward-compatible `sensor_*` metrics.

### Added

- **Dynamic AppleSMC Key Discovery**: Discovers actual host SMC keys once at startup via `#KEY` + `READ_INDEX`, eliminating hundreds of wasted probe syscalls per scrape (~14x faster SMC reads) and auto-adapting to M4/M5/M6 chips while strictly isolating Intel vs Apple Silicon namespaces.
- **Rootless macOS Platform Collectors (Default Enabled)**:
  - `thermal`: macOS Thermal Pressure level (`0=nominal` .. `4=sleeping`) via `<libkern/OSThermalNotification.h>`.
  - `hardware`: Dynamic `sysctl` host/chip metadata and `hw.perflevel{N}.*` core topology (supports Apple M5 `Super` + `Performance` tiers).
  - `gpu`: `IOAccelerator` / `AGXAccelerator` device/renderer/tiler utilization, allocated/in-use unified memory, and GPU hang/reset `recoveryCount`.
  - `battery`: `AppleSmartBattery` health ratio, cycle count, charge ratio, temperature, power, and USB-C PD adapter watts/volts/amperes (automatically silent on desktop Macs).
  - `storage`: `IOBlockStorageDriver` I/O bytes/ops/errors/retries and rootless NVMe SMART health (temperature, wear percentage used, available spare, lifetime TBW, power-on seconds, unsafe shutdowns, media errors).
  - `self`: Self-observability metrics including `macos_sensor_exporter_self_mach_ports`, RSS, per-collector duration/success/dropped counters, and `macos_sensor_exporter_build_info`.
- **Opt-In Collectors**:
  - `--collector-ioreport`: Dynamically loaded `libIOReport.dylib` monotonic energy counters, non-blocking derived average power, GPU CLTM thermal clamping, and UVWarn counters (automatically excludes channels frozen on rootless macOS 26/27).
  - `--collector-gui`: Active macOS console GUI user session monitoring via public `SystemConfiguration` / `CoreGraphics` frameworks (zero private WindowServer IPC).
- **Verification & Safety Gates**:
  - `scripts/analyze_cgo.sh` (L0 Clang Static Analyzer with `CF_RETURNS_RETAINED` ownership checks, 0 warnings).
  - `scripts/check_licenses.sh` (L0 zero-GPL dependency purity check).
  - `scripts/verify_soak.sh` (L2 real-host concurrency, `WindowServer` `added==removed`, `self_mach_ports`, and `leaks --atExit` soak check).
  - Offline Golden Replay tests covering Intel Xeon corrupt-temp guards, M4/M5 silicon mapping, and malformed payload safety.

### Fixed

- Fixed `--version` and GoReleaser ldflags injection (`main.version`, `main.commit`, `main.date`).
- Fixed corrupt cross-architecture SMC temperature readings (e.g. `59,701 °C` on Intel Xeon, `4 °C` / gated `40 °C` on Apple M4 Max) via chip-family isolation, signed fixed-point/ioft decoding, and physical plausibility guards.
- Fixed Intel Mac unnecessary `WindowServer` HID IPC by auto-short-circuiting when initial HID probe reports zero services.
- Hardened HTTP server with timeouts (`ReadHeaderTimeout`, `ReadTimeout`, `WriteTimeout`, `IdleTimeout`), `--listen-address`, `singleflight` + TTL scrape coalescing, and graceful `SIGINT`/`SIGTERM` shutdown.

## [1.1.1] - 2026-12-14

### Fixed

- **Critical Leak Fix (#2)**: Upgraded `github.com/xykong/iSMC` from `v0.10.2-xykong` to `v0.10.3-xykong` to fix `IOHIDEventSystemConnection` / WindowServer mach-port leaks on every Prometheus scrape:
  - Release `IOHIDEventSystemClientRef`, copied `CFArrayRef` service lists, `IOHIDEventRef`, and copied `Product` strings in the proper order inside an `@autoreleasepool`.
  - Reuse a single `IOHIDEventSystemClientRef` per `GetAll()` scrape instead of opening 6 leaked connections per scrape.

## [1.1.0] - 2025-12-16

### Major Improvements - Code Modernization

This update brings the 3-year-old codebase up to modern Go standards and best practices.

### Fixed

- **Critical Bug**: Fixed `show.go` viper flag binding that was incorrectly binding to `startCmd` instead of `showCmd`
- **Prometheus Compliance**: Implemented proper `Describe()` method using `prometheus.DescribeByCollect()` for dynamic metrics

### Changed

- **Go Version**: Upgraded from Go 1.18 to Go 1.22 (with toolchain 1.24)
- **Dependencies**: Updated all major dependencies to latest compatible versions:
  - `dkorunic/iSMC`: v0.6.2 → v0.7.0
  - `prometheus/client_golang`: v1.12.2 → v1.23.2
  - `spf13/viper`: v1.12.0 → v1.21.0
  - `spf13/cobra`: v1.4.0 → v1.10.2
  - `sirupsen/logrus`: v1.8.1 → v1.9.3
  - Many indirect dependencies also updated for security and compatibility
  
  Note: iSMC v0.10.1 requires Go 1.25+, so we use v0.7.0 which is the latest version compatible with Go 1.22

### Improved

#### Error Handling & Logging
- Replaced `fmt.Print*` with structured logging using `logrus`
- Added proper error context with `WithError()` and `WithField()`
- Improved error messages for better debugging

#### HTTP Server Structure
- Migrated from global `http.Handle()` to explicit `http.NewServeMux()`
- Added `/healthz` health check endpoint
- Proper error handling with `http.ErrServerClosed` check
- Server now exits with `Fatal` on errors instead of just logging

#### Configuration Management
- Enhanced config loading with multiple search paths (home directory + current directory)
- Proper error classification (file not found vs. parse errors)
- Better debug logging for configuration resolution

### Added

- **Comprehensive README**: Added full documentation with:
  - Installation instructions
  - Usage examples
  - Configuration guide
  - Prometheus setup examples
  - Metric format documentation
  - Troubleshooting section
  - Chinese translation (README_zh.md) for better accessibility
  
- **Unit Tests**: Added test coverage for core functionality:
  - `TestGetUnit`: Unit parsing logic
  - `TestGetGaugeValue`: Value conversion logic
  - `TestCreateNewDesc`: Metric descriptor creation
  - `TestSensorsCollectorDescribe`: Prometheus Describe implementation
  - `TestSensorsCollectorCollect`: Full collection workflow
  - All tests passing ✅

### Technical Debt Addressed

1. Removed commented-out code and updated placeholder comments
2. Improved code structure and organization
3. Better separation of concerns in HTTP server setup
4. More idiomatic Go patterns throughout

### Validation

- ✅ All tests passing
- ✅ Build successful
- ✅ No compiler warnings
- ✅ Dependencies up-to-date and compatible

### Future Considerations (Not Implemented)

The following improvements were identified but not implemented in this round:

1. **Metric Naming**: Consider restructuring metric names to follow stricter Prometheus conventions (`namespace_subsystem_name`)
2. **Logging Framework**: Consider migrating from `logrus` to standard library `log/slog` (Go 1.21+)
3. **Testing**: Add integration tests and benchmarks
4. **CI/CD**: Add GitHub Actions for automated testing and releases
5. **Interface Abstraction**: Extract SMC access behind an interface for better testability

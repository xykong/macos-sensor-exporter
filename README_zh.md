# macos-sensor-exporter

面向 macOS 与 Apple Silicon / Intel 物理机的**无 root、MIT 许可、生产级**硬件与平台健康 Prometheus 采集器，作为 `node_exporter` 的零泄漏伴生组件。

[English](README.md) | 简体中文

## 定位与设计原则

`node_exporter` 负责 POSIX/BSD 操作系统指标（CPU 时间、内存、文件系统、网络）；`macos-sensor-exporter` 专注补齐 macOS 硬件层与平台健康盲区：

- **100% 洁净 MIT 实现**：彻底移除 `iSMC`（GPL-3.0）与 `gosmc`（GPL-2.0+），零 GPL 依赖。
- **零泄漏 CGo / CoreFoundation 纪律**：全部 C/Objective-C 代码标注 `CF_RETURNS_RETAINED` 并通过 `clang --analyze` 0 告警门禁；每次抓取确定性释放 `WindowServer` HID 连接（Intel 等无 HID 传感器机型自动短路，零无效 IPC）。
- **AppleSMC 动态键发现**：启动时通过 `#KEY` + `READ_INDEX` 一次性发现本机真实传感器键，严格隔离 Intel 与 Apple Silicon（M1–M6）命名空间，配备物理量程守卫与门控保护，SMC 热读取提速 10 倍以上。
- **生产级 HTTP 服务与规范指标**：内置 `singleflight` + TTL 并发合并、显式 HTTP 超时、`--listen-address`、`SIGINT`/`SIGTERM` 优雅关闭、`--version` 版本注入，v2 指标全量通过 Prometheus 官方 `promlint`（0 告警）。

## 采集器清单

### 默认启用（Tier 1 — 无 root、稳定）

| 采集器 | 数据源 | 核心指标 |
|---|---|---|
| `smc` | AppleSMC (`IOKit`) | 温度（`_celsius`）、功率（`_watts`）、电压（`_volts`）、电流（`_amperes`）、风扇（保留 0 RPM 停转读数）、风扇模式（`auto`/`manual`）、`Ftst` |
| `hid` | Apple Silicon `IOHIDEventSystem` | PMU 芯片温度、电流、电压（零传感器主机自动短路跳过） |
| `thermal` | `<libkern/OSThermalNotification.h>` | 系统热压力等级 `macos_thermal_pressure_level`（`0=nominal` .. `4=sleeping`） |
| `hardware` | `sysctl` | 机型/芯片/系统版本与动态 `hw.perflevel` 核心层级（原生支持 Apple M5 `Super`/`Performance`） |
| `gpu` | `IOAccelerator` / `AGXAccelerator` | GPU Device/Renderer/Tiler 利用率、统一内存分配/使用量、GPU 异常恢复计数 `recoveryCount` |
| `battery` | `AppleSmartBattery` | 电池健康度、电量、循环次数、温度、功率及 USB-C PD 适配器 W/V/A（台式机无电池自动静默） |
| `storage` | `IOBlockStorageDriver` & `NVMeSMARTLib` | 磁盘累计读写/错误/重试 + 无 root NVMe SMART 温度、寿命消耗比例、剩余备块、累计 TBW、通电时长、异常断电、媒体错误 |
| `self` | `mach_port_names` & `task_info` | 进程自身 Mach port 水位、RSS、各采集器耗时/成功率/丢弃计数与 `build_info` |

### 按需开启（Tier 2 — Opt-In）

| 参数 | 采集器 | 说明与边界 |
|---|---|---|
| `--collector-ioreport` | `ioreport` | 运行时 `dlopen` 加载 `/usr/lib/libIOReport.dylib`（无私有库链接硬依赖），输出正值累计能量、非阻塞平均功耗、经状态名验证的 GPU CLTM 热限频（仅计入 `P1..P15` 等限频态，显式排除 `OFF` 与 `NO_CLTM`）及 `UVWarn` 欠压告警。零值通道会被省略并重置基线；正值恒定通道本身无法仅凭单次采样区分空闲与系统冻结，建议在负载下对照 SMC `PSTR` 观察。 |
| `--collector-gui` | `gui` | 通过公开 `SystemConfiguration` / `CoreGraphics` 框架检测交互式桌面 console 会话是否在线（零接触 WindowServer 私有连接）；逐字段判断 Quartz 标志有效性（在 `LaunchDaemon` 等非 GUI 会话下自动省略不可用字段）。默认在 Prometheus、JSON 与表格输出中全部脱敏用户名/UID，需导出请显式启用 `--gui-export-user`。 |

## 配置优先级与 v1 迁移说明

- **优先级**：命令行参数 > `MACOS_SENSOR_*` 环境变量 > YAML 配置文件（`--config`） > 默认值（含 `--verbose` 与 `--log-format`）。
- **环境变量变更**：v2 统一使用 `MACOS_SENSOR_` 前缀并将连字符映射为下划线（例如 `MACOS_SENSOR_LISTEN_ADDRESS`、`MACOS_SENSOR_METRICS_MODE`、`MACOS_SENSOR_CACHE_TTL`、`MACOS_SENSOR_PATTERN`），替代 v1 的无前缀变量。
- **配置严格校验与快速失败**：不可读的显式 `--config` 文件以及错误类型字段（如非字符串 `listen-address`、非法端口、非法 `cache-ttl` 或布尔值）直接报错退出，绝不静默回退到通配监听地址或零值。
- **Legacy 过渡模式（`--metrics-mode=legacy|both`）**：尽力平滑过渡并统一每族 `HELP`：
  - *兼容 v1.1.1 既有契约*：供电轨、1-based 风扇转速（`sensor_fan_*_rpm{index="1"}`）、SMC 电池温度（`sensor_battery_celsius{index="1".."10"}`，在 Apple Silicon 与 Intel 机型上均保持 v1 对 `TB0T`–`TB9T` 的固定槽位与 `TB1T`/`TB2T` 覆盖索引规则）及常用别名（`Airflow Left/Right`、`Battery Rail`）。
  - *v2 legacy 扩展项*（基于 `AppleSmartBattery` 实测数据新增，v1.1.1 仅靠 SMC 电池组并未提供这些实测指标）：`sensor_battery_power_watt`、`sensor_battery_battery_temperature_celsius`、`sensor_battery_battery_charge`、`sensor_battery_battery_cycles`、`sensor_battery_battery_health`（仅在存在真实电池的笔记本输出）。
  - *有意省略项*：未验证的 SMC `BNum`/`BSIn`/`BATP` 标志位（`sensor_battery_battery_count`、`sensor_battery_battery_info`、`sensor_battery_battery_power`）、台式机虚假电池 0 值、`F%dSf` 标志位与跨架构异常传感器（Intel `59,701 °C`、Apple Silicon `4 °C`）；Apple Silicon `Tp*`/`Te*` 温度采用保留键名的中性命名。

## 使用方式

```bash
# 终端实时查看全部硬件与平台遥测（支持 table / json）
macos-sensor-exporter show
macos-sensor-exporter show --collector-ioreport --collector-gui -o json

# 启动生产级 Prometheus 采集器（默认 :9101/metrics，v2 规范指标）
macos-sensor-exporter start

# 指定监听地址并启用可选采集器
macos-sensor-exporter start \
  --listen-address 127.0.0.1:9101 \
  --collector-ioreport \
  --collector-gui

# 从 v1 看板平滑迁移（同时暴露 v2 macos_* 与兼容 legacy sensor_*）
macos-sensor-exporter start --metrics-mode both

# 查看版本与构建信息
macos-sensor-exporter --version
```

## 验证与开发门禁

```bash
make analyze    # L0: Clang Static Analyzer 扫描全部 C/ObjC 文件（0 告警）
make licenses   # L0: MIT 许可证纯净度门禁（0 GPL 依赖）
make race       # L1: Go 竞态检测 + 多机型 Golden Replay + 官方 promlint（0 告警）
make lint       # L1: golangci-lint
make soak       # L2: 真机高频并发 + WindowServer IOHID 配平 + self_mach_ports + leaks(1)
make build-all  # 交叉编译 arm64 + amd64 Darwin 二进制
```

## 许可证

MIT License — 详见 [LICENSE](LICENSE) 与 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。

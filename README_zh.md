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
| `--collector-ioreport` | `ioreport` | 运行时 `dlopen` 加载 `/usr/lib/libIOReport.dylib`（无私有库链接硬依赖），输出单调累计能量、非阻塞平均功耗、GPU CLTM 热节流及 `UVWarn` 欠压告警。注：macOS 26/27 非 root 下部分 CPU/ANE 通道会被系统冻结为 0，采集器会自动排除冻结通道；重载 AI/矩阵计算下建议与 SMC `PSTR` 整机总功耗对照观察。 |
| `--collector-gui` | `gui` | 通过公开 `SystemConfiguration` / `CoreGraphics` 框架检测交互式桌面 console 会话是否在线（零接触 WindowServer 私有连接）；在 `LaunchDaemon` 等非 GUI 会话下自动省略不可用的 Quartz 标志位。默认不暴露用户名，需导出用户名/UID 请显式启用 `--gui-export-user`。 |

## 配置优先级与 v1 迁移说明

- **优先级**：命令行参数 > `MACOS_SENSOR_*` 环境变量 > YAML 配置文件（`--config`） > 默认值。
- **环境变量变更**：v2 统一使用 `MACOS_SENSOR_` 前缀并将连字符映射为下划线（例如 `MACOS_SENSOR_LISTEN_ADDRESS`、`MACOS_SENSOR_METRICS_MODE`、`MACOS_SENSOR_CACHE_TTL`、`MACOS_SENSOR_PATTERN`），替代 v1 的无前缀变量。
- **配置快速失败**：显式指定不可读或语法错误的 `--config` 文件将直接报错退出，避免静默回退到默认监听地址。
- **Legacy 兼容契约（`--metrics-mode=legacy|both`）**：保留 v1.1.1 实际导出的温度/供电轨指标、1-based 风扇转速（`sensor_fan_*_rpm{index="1"}`）与真实笔记本电池指标，并统一规范每族 `HELP`；台式机虚假电池 0 值与跨架构异常传感器（如 Intel `59,701 °C` 或 Apple Silicon `4 °C`）已被有意剔除。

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

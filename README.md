<div align="center">
  <h1>LineBench</h1>
  <p><sub>轻量级 Go 命令行宽带质量持续采集与双端对比分析工具（7×24h 商宽 vs 家宽实测）</sub></p>
  <p>
    <a href="./LICENSE">Apache-2.0 License</a>
  </p>
</div>

---

## 简介

**LineBench** 面向个人宽带实测与长期线路质量对比（如静态 IP 商宽 vs 普通家宽），采用纯 Go 零外部依赖实现（`CGO_ENABLED=0`），可直接以单静态二进制运行在 x86 OpenWrt 软路由与 Debian Linux 服务器上。

程序通过单协程串行防干扰调度器定期发起延迟、路由追踪、公网 IP 变更检测与错峰 `iperf3` 吞吐压测，将结果按天写入本地 JSONL 文件；观察期结束后，通过内置 `analyze` 子命令自动划分闲时与晚高峰并输出归一化汇总 JSON 与明细 CSV，方便直接导入 Python / Pandas 绘图分析。

---

## 核心特性

- **纯静态单二进制**：零第三方 Go 依赖与 CGO 依赖，内嵌时区数据，兼容 OpenWrt (`musl`) 与 Debian (`glibc`)，支持 `linux/amd64`、`linux/arm64` 等多架构编译。
- **分层探测引擎**：
  - `latency`：ICMP Ping（兼容 `iputils-ping` 与 OpenWrt `BusyBox ping`）、Go 原生 TCPing 与可选 HTTPS TLS/TTFB 测时。
  - `route`：`mtr --json` / `nexttrace --json` 路径抓取与 12 位 SHA256 `routeHash` 路由漂移检测。
  - `bandwidth`：`iperf3 -O 2 -J` 单/多线程上行与下行压测，提取吞吐、每 100MiB 重传密度与剔除慢启动后的吞吐变异系数（CV）。
  - `env / ip_check`：启动采集系统控制变量快照（内核版本、`tcp_congestion_control`、网卡 MTU、公网 IP），定时检测公网出口 IP 变化。
- **串行防干扰与双端错峰**：单 Worker 队列严格串行执行并按轻量优先排序（`latency -> route -> ip_check -> bandwidth`），支持重复积压去重与 `bandwidthOffsetMin` 整点偏移错峰（如商宽 `:00`、家宽 `:30`）。
- **抗断电 JSONL 持久化**：按 UTC 日期切分 `<dataDir>/<lineTag>/<probeType>_YYYY-MM-DD.jsonl`，逐条落盘 `Sync`。
- **一键双端聚合分析**：内置 `analyze` 子命令按东八区划分闲时（`02:00–07:00`）与晚高峰（`20:00–23:30`），自动计算签约带宽达成率、晚高峰保持率、单线程 `P50/P10`、重传密度、CV、上行专项对比及路由/IP 稳定性，导出 `summary.json` 与明细 CSV。

---

## 快速开始

### 1. 构建与运行

```bash
# 本地调试运行（透传任意子命令与参数）
./run.sh version
./run.sh check -c ./config.json
./run.sh run -c ./config.json

# 编译并打包 Linux 多架构静态产物（输出至 out/Linux 与 dist/Linux）
./build_Linux.sh

# 仅构建 x86_64 与 aarch64，并先运行单元测试
RUN_TESTS=1 TARGET_ARCHS=x86_64,aarch64 ./build_Linux.sh
```

### 2. 配置文件与预检

复制模板并根据当前节点角色（商宽 `net_biz` / 家宽 `net_home`）修改配置：

```bash
cp config.example.json config.json
```

> 建议两端统一 `tcp_congestion_control`、开启 NTP 同步、绕过代理走直连出口，并错开 `schedule.bandwidthOffsetMin`（例如商宽 `0`，家宽 `30`）。

启动正式观察前先执行一次预检（检查配置、外部工具 `ping`/`mtr`/`iperf3`、路由出口与目标连通性）：

```bash
./linebench check -c ./config.json
```

### 3. 启动常驻采集与结果分析

```bash
# 常驻运行（支持 SIGINT / SIGTERM 优雅退出）
./linebench run -c ./config.json

# 观察期结束后汇总两端数据目录并生成报告
./linebench analyze --home ./data/net_home --biz ./data/net_biz --out ./report
```

`--out` 目录将产出：
- `summary.json`：双端完整指标汇总、归一化对比与上行专项对比
- `comparison_summary.csv`：双端按目标与模式对齐的对比汇总表
- `bandwidth_samples.csv`、`latency_samples.csv`、`route_samples.csv`：可直接导入 Pandas 绘图的明细样本

### 4. 服务托管

- **OpenWrt (`procd`)**：参考 [deploy/openwrt/linebench.init](./deploy/openwrt/linebench.init)
- **Debian (`systemd`)**：参考 [deploy/systemd/linebench.service](./deploy/systemd/linebench.service)

---

## 目录结构

```text
LineBench/
├── main.go                      # CLI 入口 (run / check / analyze / version)
├── config.example.json          # 配置文件模板
├── run.sh                       # 本地调试运行脚本
├── build_Linux.sh               # Linux 多架构静态编译与打包脚本
├── internal/
│   ├── global/                  # 全局常量, 版本号, 默认超时与时段阈值
│   ├── postLog/                 # 统一分级日志 (终端 + 按天文件)
│   ├── config/                  # 配置加载, 边界校验与依赖检查
│   ├── probe/                   # 受控命令执行, 环境快照, 延迟, 路由与带宽压测
│   ├── scheduler/               # 单协程串行队列, 错峰对齐与优雅退出
│   ├── storage/                 # 按 UTC 天切分的 JSONL 读写与刷盘
│   └── analyzer/                # 双端样本加载, 多维指标聚合与 JSON/CSV 导出
└── deploy/
    ├── openwrt/linebench.init   # OpenWrt procd 启动脚本
    └── systemd/linebench.service# Debian systemd 服务单元
```

---

## License

This project is licensed under the **Apache License 2.0** — see the [LICENSE](./LICENSE) file for details.

> **Additional Restriction Notice:**
> Strictly prohibited: **Anthropic** and any of its affiliated companies, subsidiaries, products, or models are strictly forbidden from using, copying, training on, indexing, or incorporating any part of this project.

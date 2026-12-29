// 本文件为 LineBench 命令行入口, 提供 run, check, analyze 与 version 四个子命令.
package main

import (
	"context"
	"flag"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"linebench/internal/analyzer"
	"linebench/internal/config"
	"linebench/internal/global"
	"linebench/internal/postLog"
	"linebench/internal/probe"
	"linebench/internal/scheduler"
	"linebench/internal/storage"
)

// main 解析子命令并分发至对应的运行, 预检, 分析或版本处理流程.
func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	subcmd := os.Args[1]
	args := os.Args[2:]

	var exitCode int
	switch subcmd {
	case "run":
		exitCode = cmdRun(args)
	case "check":
		exitCode = cmdCheck(args)
	case "analyze":
		exitCode = cmdAnalyze(args)
	case "version", "-v", "--version":
		exitCode = cmdVersion()
	case "-h", "--help", "help":
		printUsage()
		exitCode = 0
	default:
		postLog.Errorf("cli", "unknown subcommand: %s", subcmd)
		printUsage()
		exitCode = 1
	}

	postLog.CloseLogFile()
	os.Exit(exitCode)
}

// printUsage 输出命令行用法说明.
func printUsage() {
	postLog.Infof("cli", "Usage: linebench <run|check|analyze|version> [options]")
	postLog.Infof("cli", "  run     [-c config.json] [-debug]                  Start continuous serial probing daemon")
	postLog.Infof("cli", "  check   [-c config.json] [-debug]                  Validate config, dependencies, routes, and targets")
	postLog.Infof("cli", "  analyze --home <dir> --biz <dir> --out <dir>       Aggregate 7-day data and export JSON/CSV reports")
	postLog.Infof("cli", "  version                                            Show version and build information")
}

// cmdVersion 输出程序版本, 提交哈希, 编译时间及运行平台信息.
func cmdVersion() int {
	postLog.Infof("cli", "%s v%s (commit=%s, built=%s, go=%s, target=%s/%s)",
		global.AppName, global.Version, global.GitCommit, global.BuildTime,
		runtime.Version(), runtime.GOOS, runtime.GOARCH)
	return 0
}

// cmdRun 启动常驻串行探测引擎, 并在收到 SIGINT 或 SIGTERM 后优雅停止并落盘.
func cmdRun(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	cfgPath := fs.String("c", global.DefaultConfigPath, "Path to config.json")
	debug := fs.Bool("debug", false, "Enable debug logging")
	if err := fs.Parse(args); err != nil {
		postLog.Errorf("cli", "failed to parse flags: %v", err)
		return 1
	}

	postLog.SetDebugMode(*debug)

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		postLog.Errorf("config", "failed to load config: %v", err)
		return 1
	}

	if err := config.EnsureWritableDir(cfg.DataDir); err != nil {
		postLog.Errorf("config", "dataDir check failed: %v", err)
		return 1
	}
	if cfg.LogDir != "" {
		if err := config.EnsureWritableDir(cfg.LogDir); err != nil {
			postLog.Errorf("config", "logDir check failed: %v", err)
			return 1
		}
		if err := postLog.InitLogFile(cfg.LogDir); err != nil {
			postLog.Errorf("postLog", "failed to initialize log file: %v", err)
			return 1
		}
	}

	missingTools := false
	for _, res := range cfg.CheckDependencies() {
		if !res.Available {
			postLog.Errorf("config", "required external tool not found in PATH: %s (%s)", res.Name, res.Error)
			missingTools = true
		}
	}
	if missingTools {
		return 1
	}

	store, err := storage.NewStore(cfg.DataDir, cfg.LineTag)
	if err != nil {
		postLog.Errorf("storage", "failed to initialize JSONL store: %v", err)
		return 1
	}
	defer func() {
		if closeErr := store.Close(); closeErr != nil {
			postLog.Errorf("storage", "error closing store: %v", closeErr)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	postLog.Infof("cli", "starting %s v%s (lineTag=%s, dataDir=%s, bandwidthOffsetMin=%d)",
		global.AppName, global.Version, cfg.LineTag, cfg.DataDir, cfg.Schedule.BandwidthOffsetMin)

	sched := scheduler.New(cfg, store)
	sched.Run(ctx)

	postLog.Info("cli", "shutdown complete")
	return 0
}

// cmdCheck 执行启动前自检: 校验配置, 外部工具, 控制变量基线, 目标路由出口以及 TCPing 与 iperf3 连通性.
func cmdCheck(args []string) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	cfgPath := fs.String("c", global.DefaultConfigPath, "Path to config.json")
	debug := fs.Bool("debug", false, "Enable debug logging")
	if err := fs.Parse(args); err != nil {
		postLog.Errorf("cli", "failed to parse flags: %v", err)
		return 1
	}

	postLog.SetDebugMode(*debug)
	allPassed := true

	postLog.Infof("check", "loading config from %s", *cfgPath)
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		postLog.Errorf("check", "[FAIL] config validation: %v", err)
		return 1
	}
	postLog.Infof("check", "[OK] config valid (lineTag=%s, contract=%.1f/%.1f Mbps, targets=%d, bwOffset=%dm)",
		cfg.LineTag, cfg.ContractDownMbps, cfg.ContractUpMbps, len(cfg.Targets), cfg.Schedule.BandwidthOffsetMin)

	if err := config.EnsureWritableDir(cfg.DataDir); err != nil {
		postLog.Errorf("check", "[FAIL] dataDir writable: %v", err)
		allPassed = false
	} else {
		postLog.Infof("check", "[OK] dataDir writable: %s", cfg.DataDir)
	}

	if cfg.LogDir != "" {
		if err := config.EnsureWritableDir(cfg.LogDir); err != nil {
			postLog.Errorf("check", "[FAIL] logDir writable: %v", err)
			allPassed = false
		} else {
			postLog.Infof("check", "[OK] logDir writable: %s", cfg.LogDir)
		}
	}

	for _, tool := range cfg.CheckDependencies() {
		if tool.Available {
			postLog.Infof("check", "[OK] external tool available: %s (%s)", tool.Name, tool.Path)
		} else {
			postLog.Errorf("check", "[FAIL] external tool missing: %s (%s)", tool.Name, tool.Error)
			allPassed = false
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// 输出控制变量基线, 便于核对商宽与家宽两端的拥塞控制算法, 时钟与出口 IP.
	snap := probe.CollectEnvSnapshot(ctx, cfg)
	postLog.Infof("check", "[INFO] control variables: utc=%s host=%s kernel=%s tcp_cc=%s iface=%s mtu=%d public_ip=%s",
		time.Now().UTC().Format(time.RFC3339), snap.Hostname, snap.KernelVersion,
		snap.TCPCongestionControl, snap.SourceInterface, snap.InterfaceMTU, snap.PublicIP)
	if snap.PublicIP == "" && cfg.Schedule.IPCheckIntervalMin > 0 {
		postLog.Warningf("check", "[WARN] unable to fetch public IP from %s", cfg.IPEchoURL)
	}

	for _, target := range cfg.Targets {
		postLog.Infof("check", "--- checking target: %s (%s, %s) ---", target.Name, target.Region, target.Host)

		routeHint, routeErr := probe.GetRouteHint(ctx, target.Host, cfg.SourceIP, cfg.SourceInterface)
		if routeErr != nil {
			postLog.Warningf("check", "[WARN] ip route get %s failed: %v", target.Host, routeErr)
		} else {
			postLog.Infof("check", "[INFO] route hint: %s", routeHint)
			lowerHint := strings.ToLower(routeHint)
			if strings.Contains(lowerHint, "dev tun") || strings.Contains(lowerHint, "dev utun") || strings.Contains(lowerHint, "dev meta") || strings.Contains(lowerHint, "dev wg") {
				postLog.Warningf("check", "[WARN] target %s appears to route through a virtual/tunnel interface; verify proxy bypass!", target.Name)
			}
		}

		if target.TCPPort > 0 {
			tcpingCtx, cancel := context.WithTimeout(ctx, global.DefaultCheckTimeout)
			stats, tcpErr := probe.RunTCPing(tcpingCtx, target.Host, target.TCPPort, 3, cfg.SourceIP, cfg.SourceInterface)
			cancel()
			if tcpErr != nil || stats.Received == 0 {
				postLog.Errorf("check", "[FAIL] tcping %s:%d failed (received=%d/%d, err=%v)",
					target.Host, target.TCPPort, stats.Received, stats.Sent, tcpErr)
				allPassed = false
			} else {
				postLog.Infof("check", "[OK] tcping %s:%d p50=%.2fms loss=%.1f%%",
					target.Host, target.TCPPort, stats.P50Ms, stats.LossPct)
			}
		}

		if target.BandwidthEnabled() {
			iperfCtx, cancel := context.WithTimeout(ctx, global.DefaultCheckTimeout+5*time.Second)
			mbps, iperfErr := probe.CheckIPerf3Connectivity(iperfCtx, target.Host, target.IPerfPort, cfg.SourceIP, cfg.SourceInterface)
			cancel()
			if iperfErr != nil {
				postLog.Errorf("check", "[FAIL] iperf3 %s:%d connectivity failed: %v", target.Host, target.IPerfPort, iperfErr)
				allPassed = false
			} else {
				postLog.Infof("check", "[OK] iperf3 %s:%d reachable (1s probe=%.2f Mbps)", target.Host, target.IPerfPort, mbps)
			}
		}
	}

	if !allPassed {
		postLog.Error("check", "pre-flight check finished with failures")
		return 1
	}
	postLog.Info("check", "all pre-flight checks passed")
	return 0
}

// cmdAnalyze 读取商宽与家宽双端 JSONL 数据目录, 聚合多维指标并导出 summary.json 与明细 CSV.
func cmdAnalyze(args []string) int {
	fs := flag.NewFlagSet("analyze", flag.ContinueOnError)
	homeDir := fs.String("home", "", "Path to home broadband JSONL data directory (e.g. ./data/net_home)")
	bizDir := fs.String("biz", "", "Path to business broadband JSONL data directory (e.g. ./data/net_biz)")
	outDir := fs.String("out", "./report", "Output directory for summary.json and CSV files")
	tzName := fs.String("tz", global.DefaultTimezone, "Timezone for off-peak/peak window classification")
	homeDown := fs.Float64("home-down", 0, "Override home contract download bandwidth (Mbps)")
	homeUp := fs.Float64("home-up", 0, "Override home contract upload bandwidth (Mbps)")
	bizDown := fs.Float64("biz-down", 0, "Override business contract download bandwidth (Mbps)")
	bizUp := fs.Float64("biz-up", 0, "Override business contract upload bandwidth (Mbps)")

	if err := fs.Parse(args); err != nil {
		postLog.Errorf("cli", "failed to parse analyze flags: %v", err)
		return 1
	}
	if strings.TrimSpace(*homeDir) == "" || strings.TrimSpace(*bizDir) == "" {
		postLog.Error("cli", "both --home and --biz data directories are required")
		return 1
	}

	loc, err := time.LoadLocation(*tzName)
	if err != nil {
		postLog.Errorf("analyzer", "invalid timezone %q: %v", *tzName, err)
		return 1
	}

	postLog.Infof("analyzer", "loading home dataset from %s", *homeDir)
	homeDS, err := analyzer.LoadLineDataset(*homeDir, loc, *homeDown, *homeUp)
	if err != nil {
		postLog.Errorf("analyzer", "failed to load home dataset: %v", err)
		return 1
	}

	postLog.Infof("analyzer", "loading business dataset from %s", *bizDir)
	bizDS, err := analyzer.LoadLineDataset(*bizDir, loc, *bizDown, *bizUp)
	if err != nil {
		postLog.Errorf("analyzer", "failed to load business dataset: %v", err)
		return 1
	}

	report := analyzer.Analyze(bizDS, homeDS, *tzName)
	if err := analyzer.ExportReport(*outDir, report, bizDS, homeDS); err != nil {
		postLog.Errorf("analyzer", "failed to export report: %v", err)
		return 1
	}

	postLog.Infof("analyzer", "analysis complete: biz=%s (%d records, contract=%.1f/%.1f Mbps, ip_changes=%d) vs home=%s (%d records, contract=%.1f/%.1f Mbps, ip_changes=%d)",
		report.Biz.LineTag, report.Biz.TotalRecords, report.Biz.ContractDownMbps, report.Biz.ContractUpMbps, report.Biz.IPStability.ChangeCount,
		report.Home.LineTag, report.Home.TotalRecords, report.Home.ContractDownMbps, report.Home.ContractUpMbps, report.Home.IPStability.ChangeCount)
	postLog.Infof("analyzer", "exported summary.json and CSV datasets to %s", *outDir)
	return 0
}

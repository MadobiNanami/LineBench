// 本文件集中定义 LineBench 的全局常量, 版本信息, 默认超时及高峰时段阈值.
package global

import "time"

// 程序名称与版本信息, 可在编译阶段通过 -ldflags 覆盖.
var (
	AppName   = "LineBench"
	Version   = "0.1.0"
	BuildTime = "unknown"
	GitCommit = "unknown"
)

// 默认配置与路径常量.
const (
	DefaultConfigPath = "./config.json"
	DefaultDataDir    = "./data"
	DefaultLogDir     = "./logs"
	DefaultTimezone   = "Asia/Shanghai"
	DefaultIPEchoURL  = "https://api.ipify.org"
)

// 探测类型常量, 同时用于 JSONL 文件名与信封 probeType 字段.
const (
	ProbeTypeEnvSnapshot = "env_snapshot"
	ProbeTypeIPChange    = "ip_change"
	ProbeTypeLatency     = "latency"
	ProbeTypeRoute       = "route"
	ProbeTypeBandwidth   = "bandwidth"
)

// 路由追踪工具类型常量.
const (
	RouteToolMTR       = "mtr"
	RouteToolNextTrace = "nexttrace"
)

// 探测默认参数与超时设置.
const (
	DefaultPingCount            = 20
	DefaultPingIntervalMs       = 200
	DefaultPingTimeout          = 15 * time.Second
	DefaultPingPerPacketTimeout = 2 * time.Second

	DefaultTCPingCount    = 20
	DefaultTCPingInterval = 200 * time.Millisecond
	DefaultTCPingTimeout  = 3 * time.Second

	DefaultHTTPSTimeout   = 10 * time.Second
	DefaultIPEchoTimeout  = 10 * time.Second
	DefaultRouteTimeout   = 60 * time.Second
	DefaultMTRCount       = 10
	DefaultIPerfDuration  = 10
	DefaultIPerfOmit      = 2
	DefaultIPerfParallel  = 4
	DefaultIPerfTimeout   = 45 * time.Second
	DefaultIPRouteTimeout = 5 * time.Second
	DefaultCheckTimeout   = 10 * time.Second

	// 外部子进程取消后的宽限等待时间.
	ProcessKillGracePeriod = 2 * time.Second
)

// 调度周期默认值与边界限制 (分钟).
const (
	DefaultLatencyIntervalMin   = 5
	DefaultRouteIntervalMin     = 30
	DefaultIPCheckIntervalMin   = 30
	DefaultBandwidthIntervalMin = 60
	DefaultBandwidthOffsetMin   = 0

	MaxIntervalMin        = 1440
	MaxPingCount          = 100
	MaxTCPingCount        = 100
	MaxMTRCount           = 50
	MaxIPerfDurationSec   = 120
	MaxIPerfParallelCount = 32
)

// 路由哈希截断长度 (SHA256 十六进制前 12 位).
const RouteHashLength = 12

// 分析阶段时段划分阈值 (按东八区 Asia/Shanghai 小时与分钟判定).
// 闲时: 02:00 - 07:00 (左闭右开), 晚高峰: 20:00 - 23:30 (左闭右开).
const (
	OffPeakStartMinute = 2 * 60
	OffPeakEndMinute   = 7 * 60
	PeakStartMinute    = 20 * 60
	PeakEndMinute      = 23*60 + 30

	PeriodOffPeak = "off_peak"
	PeriodPeak    = "peak"
	PeriodOther   = "other"
	PeriodAll     = "all"
)

// 带宽测试方向与模式标签.
const (
	BandwidthModeSingleUp   = "single_up"
	BandwidthModeSingleDown = "single_down"
	BandwidthModeMultiUp    = "multi_up"
	BandwidthModeMultiDown  = "multi_down"
)

// 调度任务优先级顺序 (数值越小越优先执行).
const (
	TaskPriorityLatency = iota
	TaskPriorityRoute
	TaskPriorityIPCheck
	TaskPriorityBandwidth
)

// 本文件实现 config.json 的加载, 默认值填充, 参数合法性校验及运行环境依赖检查.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	_ "time/tzdata"

	"linebench/internal/global"
)

// lineTagPattern 约束线路标识仅包含字母, 数字, 下划线和连字符, 避免路径穿越.
var lineTagPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Config 定义 LineBench 完整运行配置.
type Config struct {
	LineTag          string       `json:"lineTag"`
	ContractDownMbps float64      `json:"contractDownMbps"`
	ContractUpMbps   float64      `json:"contractUpMbps"`
	SourceInterface  string       `json:"sourceInterface"`
	SourceIP         string       `json:"sourceIp"`
	DataDir          string       `json:"dataDir"`
	LogDir           string       `json:"logDir"`
	Timezone         string       `json:"timezone"`
	IPEchoURL        string       `json:"ipEchoUrl"`
	Schedule         Schedule     `json:"schedule"`
	ProbeOptions     ProbeOptions `json:"probeOptions"`
	Targets          []Target     `json:"targets"`
}

// Schedule 定义各类探测任务的调度周期与错峰偏移 (单位: 分钟).
type Schedule struct {
	LatencyIntervalMin   int `json:"latencyIntervalMin"`
	RouteIntervalMin     int `json:"routeIntervalMin"`
	IPCheckIntervalMin   int `json:"ipCheckIntervalMin"`
	BandwidthIntervalMin int `json:"bandwidthIntervalMin"`
	BandwidthOffsetMin   int `json:"bandwidthOffsetMin"`
}

// ProbeOptions 定义探测工具参数与压测模式裁剪选项.
type ProbeOptions struct {
	PingCount            int      `json:"pingCount"`
	TCPingCount          int      `json:"tcpingCount"`
	RouteTool            string   `json:"routeTool"`
	MTRCount             int      `json:"mtrCount"`
	IPerfDurationSec     int      `json:"iperfDurationSec"`
	IPerfOmitSec         int      `json:"iperfOmitSec"`
	IPerfParallelStreams int      `json:"iperfParallelStreams"`
	BandwidthModes       []string `json:"bandwidthModes,omitempty"`
}

// Target 定义单个探测目标节点配置.
type Target struct {
	Name            string `json:"name"`
	Region          string `json:"region"`
	Host            string `json:"host"`
	TCPPort         int    `json:"tcpPort"`
	IPerfPort       int    `json:"iperfPort"`
	HTTPSURL        string `json:"httpsUrl"`
	EnableBandwidth bool   `json:"enableBandwidth"`
}

// ToolCheckResult 表示单个外部命令在 PATH 中的可用性检查结果.
type ToolCheckResult struct {
	Name      string
	Path      string
	Available bool
	Error     string
}

// BandwidthEnabled 判断该目标是否实际启用了 iperf3 带宽压测.
func (t Target) BandwidthEnabled() bool {
	return t.EnableBandwidth && t.IPerfPort > 0
}

// DefaultConfig 返回带有默认值的空配置结构体, 用于反序列化前预填充缺省项.
func DefaultConfig() *Config {
	return &Config{
		DataDir:   global.DefaultDataDir,
		LogDir:    global.DefaultLogDir,
		Timezone:  global.DefaultTimezone,
		IPEchoURL: global.DefaultIPEchoURL,
		Schedule: Schedule{
			LatencyIntervalMin:   global.DefaultLatencyIntervalMin,
			RouteIntervalMin:     global.DefaultRouteIntervalMin,
			IPCheckIntervalMin:   global.DefaultIPCheckIntervalMin,
			BandwidthIntervalMin: global.DefaultBandwidthIntervalMin,
			BandwidthOffsetMin:   global.DefaultBandwidthOffsetMin,
		},
		ProbeOptions: ProbeOptions{
			PingCount:            global.DefaultPingCount,
			TCPingCount:          global.DefaultTCPingCount,
			RouteTool:            global.RouteToolMTR,
			MTRCount:             global.DefaultMTRCount,
			IPerfDurationSec:     global.DefaultIPerfDuration,
			IPerfOmitSec:         global.DefaultIPerfOmit,
			IPerfParallelStreams: global.DefaultIPerfParallel,
		},
	}
}

// Load 从指定 JSON 文件加载配置并执行严格边界校验.
// path 为配置文件路径.
func Load(path string) (*Config, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("config file path is empty")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file %s: %w", path, err)
	}

	cfg := DefaultConfig()
	if err := json.Unmarshal(raw, cfg); err != nil {
		return nil, fmt.Errorf("failed to parse config JSON %s: %w", path, err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	return cfg, nil
}

// Validate 校验配置必填字段, 数值边界与目标列表合法性.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.LineTag) == "" {
		return errors.New("lineTag is required")
	}
	if !lineTagPattern.MatchString(c.LineTag) {
		return fmt.Errorf("lineTag %q must match ^[A-Za-z0-9_-]+$", c.LineTag)
	}
	if c.ContractDownMbps <= 0 {
		return fmt.Errorf("contractDownMbps must be > 0, got %v", c.ContractDownMbps)
	}
	if c.ContractUpMbps <= 0 {
		return fmt.Errorf("contractUpMbps must be > 0, got %v", c.ContractUpMbps)
	}
	if strings.TrimSpace(c.DataDir) == "" {
		return errors.New("dataDir is required")
	}
	if c.SourceIP != "" && net.ParseIP(c.SourceIP) == nil {
		return fmt.Errorf("invalid sourceIp %q", c.SourceIP)
	}
	if strings.TrimSpace(c.Timezone) == "" {
		c.Timezone = global.DefaultTimezone
	}
	if _, err := time.LoadLocation(c.Timezone); err != nil {
		return fmt.Errorf("invalid timezone %q: %w", c.Timezone, err)
	}

	if err := c.validateSchedule(); err != nil {
		return err
	}
	if err := c.validateProbeOptions(); err != nil {
		return err
	}
	if err := c.validateTargets(); err != nil {
		return err
	}

	if c.Schedule.IPCheckIntervalMin > 0 {
		c.IPEchoURL = strings.TrimSpace(c.IPEchoURL)
		if c.IPEchoURL != "" && !strings.Contains(c.IPEchoURL, "://") {
			c.IPEchoURL = "https://" + c.IPEchoURL
		}
		if err := validateHTTPURL(c.IPEchoURL); err != nil {
			return fmt.Errorf("invalid ipEchoUrl %q: %w", c.IPEchoURL, err)
		}
	}
	return nil
}

// validateSchedule 校验调度周期及带宽压测错峰偏移参数.
func (c *Config) validateSchedule() error {
	s := c.Schedule
	intervals := map[string]int{
		"latencyIntervalMin":   s.LatencyIntervalMin,
		"routeIntervalMin":     s.RouteIntervalMin,
		"ipCheckIntervalMin":   s.IPCheckIntervalMin,
		"bandwidthIntervalMin": s.BandwidthIntervalMin,
	}
	activeCount := 0
	for name, val := range intervals {
		if val < 0 || val > global.MaxIntervalMin {
			return fmt.Errorf("schedule.%s must be in [0, %d], got %d", name, global.MaxIntervalMin, val)
		}
		if val > 0 {
			activeCount++
		}
	}
	if activeCount == 0 {
		return errors.New("at least one schedule interval must be > 0")
	}
	if s.BandwidthOffsetMin < 0 || s.BandwidthOffsetMin >= 60 {
		return fmt.Errorf("schedule.bandwidthOffsetMin must be in [0, 59], got %d", s.BandwidthOffsetMin)
	}
	return nil
}

// validateProbeOptions 校验探测次数, 路由工具类型及 iperf3 参数边界.
func (c *Config) validateProbeOptions() error {
	p := &c.ProbeOptions
	if p.PingCount < 0 || p.PingCount > global.MaxPingCount {
		return fmt.Errorf("probeOptions.pingCount must be in [0, %d], got %d", global.MaxPingCount, p.PingCount)
	}
	if p.TCPingCount < 0 || p.TCPingCount > global.MaxTCPingCount {
		return fmt.Errorf("probeOptions.tcpingCount must be in [0, %d], got %d", global.MaxTCPingCount, p.TCPingCount)
	}
	if c.Schedule.LatencyIntervalMin > 0 && p.PingCount == 0 && p.TCPingCount == 0 {
		return errors.New("either pingCount or tcpingCount must be > 0 when latency probe is enabled")
	}

	p.RouteTool = strings.ToLower(strings.TrimSpace(p.RouteTool))
	if p.RouteTool == "" {
		p.RouteTool = global.RouteToolMTR
	}
	if p.RouteTool != global.RouteToolMTR && p.RouteTool != global.RouteToolNextTrace {
		return fmt.Errorf("probeOptions.routeTool must be %q or %q, got %q", global.RouteToolMTR, global.RouteToolNextTrace, p.RouteTool)
	}
	if p.MTRCount < 1 || p.MTRCount > global.MaxMTRCount {
		return fmt.Errorf("probeOptions.mtrCount must be in [1, %d], got %d", global.MaxMTRCount, p.MTRCount)
	}
	if p.IPerfDurationSec < 1 || p.IPerfDurationSec > global.MaxIPerfDurationSec {
		return fmt.Errorf("probeOptions.iperfDurationSec must be in [1, %d], got %d", global.MaxIPerfDurationSec, p.IPerfDurationSec)
	}
	if p.IPerfOmitSec < 0 || p.IPerfOmitSec >= p.IPerfDurationSec {
		return fmt.Errorf("probeOptions.iperfOmitSec must be in [0, %d), got %d", p.IPerfDurationSec, p.IPerfOmitSec)
	}
	if p.IPerfParallelStreams < 1 || p.IPerfParallelStreams > global.MaxIPerfParallelCount {
		return fmt.Errorf("probeOptions.iperfParallelStreams must be in [1, %d], got %d", global.MaxIPerfParallelCount, p.IPerfParallelStreams)
	}

	if len(p.BandwidthModes) == 0 {
		p.BandwidthModes = []string{
			global.BandwidthModeSingleUp,
			global.BandwidthModeSingleDown,
			global.BandwidthModeMultiUp,
			global.BandwidthModeMultiDown,
		}
	} else {
		validModes := map[string]bool{
			global.BandwidthModeSingleUp:   true,
			global.BandwidthModeSingleDown: true,
			global.BandwidthModeMultiUp:    true,
			global.BandwidthModeMultiDown:  true,
		}
		for _, mode := range p.BandwidthModes {
			if !validModes[mode] {
				return fmt.Errorf("invalid probeOptions.bandwidthModes entry %q", mode)
			}
		}
	}
	return nil
}

// validateTargets 校验目标列表非空, 名称唯一及端口与 URL 合法性.
func (c *Config) validateTargets() error {
	if len(c.Targets) == 0 {
		return errors.New("targets must contain at least one target")
	}
	seen := make(map[string]bool, len(c.Targets))
	for i, t := range c.Targets {
		if strings.TrimSpace(t.Name) == "" {
			return fmt.Errorf("targets[%d].name is required", i)
		}
		if seen[t.Name] {
			return fmt.Errorf("duplicate target name %q", t.Name)
		}
		seen[t.Name] = true

		if strings.TrimSpace(t.Region) == "" {
			return fmt.Errorf("targets[%d].region is required", i)
		}
		if strings.TrimSpace(t.Host) == "" || strings.ContainsAny(t.Host, " \t\r\n<>") {
			return fmt.Errorf("targets[%d].host %q is invalid", i, t.Host)
		}
		if t.TCPPort < 0 || t.TCPPort > 65535 {
			return fmt.Errorf("targets[%d].tcpPort must be in [0, 65535], got %d", i, t.TCPPort)
		}
		if t.IPerfPort < 0 || t.IPerfPort > 65535 {
			return fmt.Errorf("targets[%d].iperfPort must be in [0, 65535], got %d", i, t.IPerfPort)
		}
		if t.HTTPSURL != "" {
			if err := validateHTTPURL(t.HTTPSURL); err != nil {
				return fmt.Errorf("targets[%d].httpsUrl %q is invalid: %w", i, t.HTTPSURL, err)
			}
		}
	}
	return nil
}

// validateHTTPURL 校验给定的 URL 是否为合法的 http 或 https 地址.
func validateHTTPURL(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("must be a valid http or https URL")
	}
	return nil
}

// HasBandwidthTarget 返回配置中是否存在实际启用带宽压测的目标节点.
func (c *Config) HasBandwidthTarget() bool {
	for _, t := range c.Targets {
		if t.BandwidthEnabled() {
			return true
		}
	}
	return false
}

// RequiredTools 根据已启用的探测项返回宿主机必须具备的外部命令行工具列表.
func (c *Config) RequiredTools() []string {
	var tools []string
	if c.Schedule.LatencyIntervalMin > 0 && c.ProbeOptions.PingCount > 0 {
		tools = append(tools, "ping")
	}
	if c.Schedule.RouteIntervalMin > 0 {
		tools = append(tools, c.ProbeOptions.RouteTool)
	}
	if c.Schedule.IPCheckIntervalMin > 0 {
		tools = append(tools, "curl")
	}
	if c.Schedule.BandwidthIntervalMin > 0 && c.HasBandwidthTarget() {
		tools = append(tools, "iperf3")
	}
	return tools
}

// CheckDependencies 逐项检查所需外部工具是否在 PATH 中可用.
func (c *Config) CheckDependencies() []ToolCheckResult {
	tools := c.RequiredTools()
	results := make([]ToolCheckResult, 0, len(tools))
	for _, name := range tools {
		path, err := exec.LookPath(name)
		if err != nil {
			results = append(results, ToolCheckResult{
				Name:      name,
				Available: false,
				Error:     err.Error(),
			})
			continue
		}
		results = append(results, ToolCheckResult{
			Name:      name,
			Path:      path,
			Available: true,
		})
	}
	return results
}

// EnsureWritableDir 确保指定目录存在且具备写权限, 不存在时自动创建.
// dir 为待检测目录路径.
func EnsureWritableDir(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("directory path is empty")
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("failed to create directory %s: %w", dir, err)
	}
	testFile := filepath.Join(dir, fmt.Sprintf(".linebench_write_test_%d", time.Now().UnixNano()))
	f, err := os.OpenFile(testFile, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return fmt.Errorf("directory %s is not writable: %w", dir, err)
	}
	_ = f.Close()
	_ = os.Remove(testFile)
	return nil
}

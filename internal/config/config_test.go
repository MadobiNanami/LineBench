// 本文件包含配置加载, 边界校验与目录依赖检查的单元测试.
package config

import (
	"os"
	"path/filepath"
	"testing"

	"linebench/internal/global"
)

// TestLoadValidConfig 验证完整合法配置能够正确加载并填充默认压测模式.
func TestLoadValidConfig(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	content := `{
		"lineTag": "net_biz",
		"contractDownMbps": 100,
		"contractUpMbps": 100,
		"dataDir": "./data",
		"targets": [
			{"name": "jp-01", "region": "JP", "host": "1.1.1.1", "tcpPort": 443, "iperfPort": 5201, "enableBandwidth": true}
		]
	}`
	if err := os.WriteFile(cfgPath, []byte(content), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.LineTag != "net_biz" {
		t.Fatalf("unexpected lineTag: %s", cfg.LineTag)
	}
	if cfg.ProbeOptions.RouteTool != global.RouteToolMTR {
		t.Fatalf("expected default routeTool %s, got %s", global.RouteToolMTR, cfg.ProbeOptions.RouteTool)
	}
	if len(cfg.ProbeOptions.BandwidthModes) != 4 {
		t.Fatalf("expected 4 default bandwidth modes, got %d", len(cfg.ProbeOptions.BandwidthModes))
	}
	if !cfg.HasBandwidthTarget() {
		t.Fatal("expected HasBandwidthTarget to be true")
	}
}

// TestValidateErrors 验证各类非法配置字段均能触发校验失败.
func TestValidateErrors(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(c *Config)
	}{
		{
			name:   "empty lineTag",
			mutate: func(c *Config) { c.LineTag = "" },
		},
		{
			name:   "invalid lineTag path traversal",
			mutate: func(c *Config) { c.LineTag = "../evil" },
		},
		{
			name:   "zero contract bandwidth",
			mutate: func(c *Config) { c.ContractDownMbps = 0 },
		},
		{
			name:   "invalid sourceIp",
			mutate: func(c *Config) { c.SourceIP = "not-an-ip" },
		},
		{
			name:   "offset out of range",
			mutate: func(c *Config) { c.Schedule.BandwidthOffsetMin = 60 },
		},
		{
			name: "all intervals zero",
			mutate: func(c *Config) {
				c.Schedule = Schedule{}
			},
		},
		{
			name:   "invalid routeTool",
			mutate: func(c *Config) { c.ProbeOptions.RouteTool = "traceroute" },
		},
		{
			name:   "omit >= duration",
			mutate: func(c *Config) { c.ProbeOptions.IPerfOmitSec = 10 },
		},
		{
			name:   "placeholder host",
			mutate: func(c *Config) { c.Targets[0].Host = "<jp_node_ip>" },
		},
		{
			name: "duplicate target name",
			mutate: func(c *Config) {
				c.Targets = append(c.Targets, c.Targets[0])
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.LineTag = "net_home"
			cfg.ContractDownMbps = 1000
			cfg.ContractUpMbps = 50
			cfg.Targets = []Target{
				{Name: "cn-base", Region: "CN", Host: "223.5.5.5", TCPPort: 443},
			}
			tc.mutate(cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatalf("expected validation error for case %q, got nil", tc.name)
			}
		})
	}
}

// TestEnsureWritableDir 验证目录自动创建与可写性检查.
func TestEnsureWritableDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "data")
	if err := EnsureWritableDir(dir); err != nil {
		t.Fatalf("EnsureWritableDir failed: %v", err)
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		t.Fatalf("expected directory to exist, err=%v", err)
	}
}

// 本文件包含分析模块的时段划分, 双端归一化指标计算, 晚高峰保持率与 JSON/CSV 导出的端到端单元测试.
package analyzer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"linebench/internal/global"
	"linebench/internal/probe"
	"linebench/internal/storage"
)

// TestClassifyPeriod 验证东八区闲时, 晚高峰与其他时段的边界划分.
func TestClassifyPeriod(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)

	cases := []struct {
		hour, min int
		want      string
	}{
		{2, 0, global.PeriodOffPeak},
		{6, 59, global.PeriodOffPeak},
		{7, 0, global.PeriodOther},
		{19, 59, global.PeriodOther},
		{20, 0, global.PeriodPeak},
		{23, 29, global.PeriodPeak},
		{23, 30, global.PeriodOther},
	}

	for _, tc := range cases {
		ts := time.Date(2026, 12, 29, tc.hour, tc.min, 0, 0, loc)
		if got := ClassifyPeriod(ts); got != tc.want {
			t.Fatalf("%02d:%02d: got %s, want %s", tc.hour, tc.min, got, tc.want)
		}
	}
}

// TestAnalyzeAndExportEndToEnd 构造模拟商宽与家宽一周样本, 校验聚合指标计算与全部导出文件.
func TestAnalyzeAndExportEndToEnd(t *testing.T) {
	dataRoot := t.TempDir()
	outDir := filepath.Join(t.TempDir(), "report")
	loc := time.FixedZone("CST", 8*3600)

	offPeakTS := time.Date(2026, 12, 29, 3, 0, 0, 0, loc).UTC().Unix()
	peakTS := time.Date(2026, 12, 29, 21, 0, 0, 0, loc).UTC().Unix()

	// 写入模拟商宽数据 (100M 对等, 晚高峰稳健).
	bizStore, err := storage.NewStore(dataRoot, "net_biz")
	if err != nil {
		t.Fatalf("NewStore biz: %v", err)
	}
	mustWriteRecord(t, bizStore, offPeakTS, "local", "LOCAL", global.ProbeTypeEnvSnapshot, probe.EnvSnapshot{
		LineTag: "net_biz", ContractDownMbps: 100, ContractUpMbps: 100, PublicIP: "1.2.3.4",
	})
	mustWriteRecord(t, bizStore, offPeakTS, "local", "LOCAL", global.ProbeTypeIPChange, probe.IPChangePayload{
		CurrentIP: "1.2.3.4", IsInitial: true,
	})
	mustWriteRecord(t, bizStore, offPeakTS, "jp-01", "JP", global.ProbeTypeBandwidth, probe.BandwidthPayload{
		Results: []probe.BandwidthTestResult{
			{Mode: global.BandwidthModeSingleDown, Direction: "download", Streams: 1, ThroughputMbps: 90, RetransmitsPer100MB: 2, CV: 0.05, Success: true},
			{Mode: global.BandwidthModeSingleUp, Direction: "upload", Streams: 1, ThroughputMbps: 95, RetransmitsPer100MB: 1, CV: 0.04, Success: true},
		},
	})
	mustWriteRecord(t, bizStore, peakTS, "jp-01", "JP", global.ProbeTypeBandwidth, probe.BandwidthPayload{
		Results: []probe.BandwidthTestResult{
			{Mode: global.BandwidthModeSingleDown, Direction: "download", Streams: 1, ThroughputMbps: 81, RetransmitsPer100MB: 4, CV: 0.08, Success: true},
			{Mode: global.BandwidthModeSingleUp, Direction: "upload", Streams: 1, ThroughputMbps: 90, RetransmitsPer100MB: 2, CV: 0.05, Success: true},
		},
	})
	mustWriteRecord(t, bizStore, peakTS, "jp-01", "JP", global.ProbeTypeLatency, probe.LatencyPayload{
		ICMP:   &probe.RTTStats{Sent: 20, Received: 20, LossPct: 0, P50Ms: 42, P95Ms: 45, JitterMs: 1.2},
		TCPing: &probe.RTTStats{Sent: 20, Received: 20, LossPct: 0, P50Ms: 43, P95Ms: 46, JitterMs: 1.4},
	})
	mustWriteRecord(t, bizStore, peakTS, "jp-01", "JP", global.ProbeTypeRoute, probe.RoutePayload{
		Tool: "mtr", RouteHash: "aaaa1111bbbb", RouteChanged: false,
	})
	_ = bizStore.Close()

	// 写入模拟家宽数据 (1000M 下 / 50M 上, 晚高峰波动较大且换 IP 一次).
	homeStore, err := storage.NewStore(dataRoot, "net_home")
	if err != nil {
		t.Fatalf("NewStore home: %v", err)
	}
	mustWriteRecord(t, homeStore, offPeakTS, "local", "LOCAL", global.ProbeTypeEnvSnapshot, probe.EnvSnapshot{
		LineTag: "net_home", ContractDownMbps: 1000, ContractUpMbps: 50, PublicIP: "5.6.7.8",
	})
	mustWriteRecord(t, homeStore, offPeakTS, "local", "LOCAL", global.ProbeTypeIPChange, probe.IPChangePayload{
		CurrentIP: "5.6.7.8", IsInitial: true,
	})
	mustWriteRecord(t, homeStore, peakTS, "local", "LOCAL", global.ProbeTypeIPChange, probe.IPChangePayload{
		PreviousIP: "5.6.7.8", CurrentIP: "5.6.7.9", IsInitial: false,
	})
	mustWriteRecord(t, homeStore, offPeakTS, "jp-01", "JP", global.ProbeTypeBandwidth, probe.BandwidthPayload{
		Results: []probe.BandwidthTestResult{
			{Mode: global.BandwidthModeSingleDown, Direction: "download", Streams: 1, ThroughputMbps: 200, RetransmitsPer100MB: 8, CV: 0.12, Success: true},
			{Mode: global.BandwidthModeSingleUp, Direction: "upload", Streams: 1, ThroughputMbps: 45, RetransmitsPer100MB: 5, CV: 0.10, Success: true},
		},
	})
	mustWriteRecord(t, homeStore, peakTS, "jp-01", "JP", global.ProbeTypeBandwidth, probe.BandwidthPayload{
		Results: []probe.BandwidthTestResult{
			{Mode: global.BandwidthModeSingleDown, Direction: "download", Streams: 1, ThroughputMbps: 50, RetransmitsPer100MB: 45, CV: 0.35, Success: true},
			{Mode: global.BandwidthModeSingleUp, Direction: "upload", Streams: 1, ThroughputMbps: 25, RetransmitsPer100MB: 20, CV: 0.25, Success: true},
		},
	})
	mustWriteRecord(t, homeStore, peakTS, "jp-01", "JP", global.ProbeTypeRoute, probe.RoutePayload{
		Tool: "mtr", RouteHash: "cccc2222dddd", RouteChanged: true,
	})
	_ = homeStore.Close()

	bizDS, err := LoadLineDataset(filepath.Join(dataRoot, "net_biz"), loc, 0, 0)
	if err != nil {
		t.Fatalf("LoadLineDataset biz: %v", err)
	}
	homeDS, err := LoadLineDataset(filepath.Join(dataRoot, "net_home"), loc, 0, 0)
	if err != nil {
		t.Fatalf("LoadLineDataset home: %v", err)
	}

	report := Analyze(bizDS, homeDS, global.DefaultTimezone)

	bizJP := report.Biz.Targets["jp-01"]
	homeJP := report.Home.Targets["jp-01"]

	// 商宽 single_down 晚高峰保持率 = 81 / 90 * 100 = 90%, 家宽 = 50 / 200 * 100 = 25%.
	if bizJP.Bandwidth[global.BandwidthModeSingleDown].PeakRetentionPct != 90 {
		t.Fatalf("expected biz retention 90%%, got %v", bizJP.Bandwidth[global.BandwidthModeSingleDown].PeakRetentionPct)
	}
	if homeJP.Bandwidth[global.BandwidthModeSingleDown].PeakRetentionPct != 25 {
		t.Fatalf("expected home retention 25%%, got %v", homeJP.Bandwidth[global.BandwidthModeSingleDown].PeakRetentionPct)
	}
	// 商宽 single_up 晚高峰达成率 = 90 / 100 = 90%, 家宽 = 25 / 50 = 50%.
	if bizJP.Bandwidth[global.BandwidthModeSingleUp].Peak.P50AchievementPct != 90 {
		t.Fatalf("expected biz upload achievement 90%%, got %v", bizJP.Bandwidth[global.BandwidthModeSingleUp].Peak.P50AchievementPct)
	}
	if homeJP.Bandwidth[global.BandwidthModeSingleUp].Peak.P50AchievementPct != 50 {
		t.Fatalf("expected home upload achievement 50%%, got %v", homeJP.Bandwidth[global.BandwidthModeSingleUp].Peak.P50AchievementPct)
	}
	if report.Biz.IPStability.ChangeCount != 0 || report.Home.IPStability.ChangeCount != 1 {
		t.Fatalf("unexpected IP change counts: biz=%d home=%d", report.Biz.IPStability.ChangeCount, report.Home.IPStability.ChangeCount)
	}
	if homeJP.Route.RouteChangeCount != 1 || homeJP.Route.PeakChangeCount != 1 {
		t.Fatalf("unexpected home route changes: %+v", homeJP.Route)
	}
	if len(report.UploadComparison) != 1 {
		t.Fatalf("expected 1 upload comparison row, got %d", len(report.UploadComparison))
	}

	if err := ExportReport(outDir, report, bizDS, homeDS); err != nil {
		t.Fatalf("ExportReport failed: %v", err)
	}

	expectedFiles := []string{
		"summary.json",
		"comparison_summary.csv",
		"bandwidth_samples.csv",
		"latency_samples.csv",
		"route_samples.csv",
	}
	for _, name := range expectedFiles {
		info, err := os.Stat(filepath.Join(outDir, name))
		if err != nil || info.Size() == 0 {
			t.Fatalf("expected non-empty output file %s, err=%v", name, err)
		}
	}
}

// mustWriteRecord 构造指定时间戳的测试记录并写入 storage.Store.
func mustWriteRecord(t *testing.T, store *storage.Store, ts int64, targetName, region, probeType string, payload any) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	if err := store.WriteRecord(storage.Record{
		Timestamp:    ts,
		TargetName:   targetName,
		TargetRegion: region,
		ProbeType:    probeType,
		Success:      true,
		Payload:      raw,
	}); err != nil {
		t.Fatalf("WriteRecord: %v", err)
	}
}

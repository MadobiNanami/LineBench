// 本文件将双端聚合分析报告与明细样本导出为 summary.json 及供 Python/Pandas 绘图的 CSV 文件.
package analyzer

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// ExportReport 将汇总报告与明细数据导出至指定输出目录.
// outDir 为报告输出目录, 不存在时自动创建.
func ExportReport(outDir string, report *AnalysisReport, bizDS, homeDS *LineDataset) error {
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return fmt.Errorf("failed to create report directory %s: %w", outDir, err)
	}

	if err := writeSummaryJSON(filepath.Join(outDir, "summary.json"), report); err != nil {
		return err
	}
	if err := writeComparisonCSV(filepath.Join(outDir, "comparison_summary.csv"), report.BandwidthComparison); err != nil {
		return err
	}
	if err := writeBandwidthSamplesCSV(filepath.Join(outDir, "bandwidth_samples.csv"), bizDS, homeDS); err != nil {
		return err
	}
	if err := writeLatencySamplesCSV(filepath.Join(outDir, "latency_samples.csv"), bizDS, homeDS); err != nil {
		return err
	}
	if err := writeRouteSamplesCSV(filepath.Join(outDir, "route_samples.csv"), bizDS, homeDS); err != nil {
		return err
	}
	return nil
}

// writeSummaryJSON 将 AnalysisReport 格式化写入 summary.json.
func writeSummaryJSON(path string, report *AnalysisReport) error {
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal summary JSON: %w", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0644); err != nil {
		return fmt.Errorf("failed to write %s: %w", path, err)
	}
	return nil
}

// writeComparisonCSV 导出商宽与家宽按目标和模式对齐的对比汇总表.
func writeComparisonCSV(path string, rows []ModeComparison) error {
	header := []string{
		"target_name", "target_region", "mode", "direction",
		"biz_peak_p50_mbps", "home_peak_p50_mbps",
		"biz_peak_p10_mbps", "home_peak_p10_mbps",
		"biz_peak_achievement_pct", "home_peak_achievement_pct",
		"biz_peak_retention_pct", "home_peak_retention_pct",
		"biz_peak_retrans_per_100mb", "home_peak_retrans_per_100mb",
		"biz_peak_cv", "home_peak_cv",
	}
	records := make([][]string, 0, len(rows))
	for _, r := range rows {
		records = append(records, []string{
			r.TargetName, r.TargetRegion, r.Mode, r.Direction,
			fmtFloat(r.BizPeakP50Mbps, 2), fmtFloat(r.HomePeakP50Mbps, 2),
			fmtFloat(r.BizPeakP10Mbps, 2), fmtFloat(r.HomePeakP10Mbps, 2),
			fmtFloat(r.BizPeakAchievementPct, 2), fmtFloat(r.HomePeakAchievementPct, 2),
			fmtFloat(r.BizPeakRetentionPct, 2), fmtFloat(r.HomePeakRetentionPct, 2),
			fmtFloat(r.BizPeakRetransPer100MB, 2), fmtFloat(r.HomePeakRetransPer100MB, 2),
			fmtFloat(r.BizPeakCV, 4), fmtFloat(r.HomePeakCV, 4),
		})
	}
	return writeCSVFile(path, header, records)
}

// writeBandwidthSamplesCSV 导出双端全部带宽压测明细行, 附带归一化签约达成率.
func writeBandwidthSamplesCSV(path string, datasets ...*LineDataset) error {
	header := []string{
		"timestamp_utc", "local_time", "period", "line_tag",
		"target_name", "target_region", "mode", "direction", "streams",
		"throughput_mbps", "contract_mbps", "achievement_pct",
		"bytes", "retransmits", "retransmits_per_100mb", "cv",
	}
	var records [][]string
	for _, ds := range datasets {
		for _, s := range ds.BandwidthSamples {
			contract := ds.ContractDownMbps
			if s.Direction == "upload" {
				contract = ds.ContractUpMbps
			}
			var ach float64
			if contract > 0 {
				ach = round2(s.ThroughputMbps / contract * 100.0)
			}
			records = append(records, []string{
				strconv.FormatInt(s.Timestamp, 10),
				s.LocalTime.Format(time.RFC3339),
				s.Period,
				s.LineTag,
				s.TargetName,
				s.TargetRegion,
				s.Mode,
				s.Direction,
				strconv.Itoa(s.Streams),
				fmtFloat(s.ThroughputMbps, 2),
				fmtFloat(contract, 2),
				fmtFloat(ach, 2),
				strconv.FormatInt(s.Bytes, 10),
				strconv.FormatInt(s.Retransmits, 10),
				fmtFloat(s.RetransmitsPer100MB, 2),
				fmtFloat(s.CV, 4),
			})
		}
	}
	return writeCSVFile(path, header, records)
}

// writeLatencySamplesCSV 导出双端全部延迟与丢包明细行 (含 ICMP, TCPing 与可选 HTTPS TTFB).
func writeLatencySamplesCSV(path string, datasets ...*LineDataset) error {
	header := []string{
		"timestamp_utc", "local_time", "period", "line_tag",
		"target_name", "target_region",
		"icmp_p50_ms", "icmp_p95_ms", "icmp_jitter_ms", "icmp_loss_pct",
		"tcping_p50_ms", "tcping_p95_ms", "tcping_jitter_ms", "tcping_loss_pct",
		"https_tls_ms", "https_ttfb_ms",
	}
	var records [][]string
	for _, ds := range datasets {
		for _, s := range ds.LatencySamples {
			var icmpP50, icmpP95, icmpJitter, icmpLoss string
			if s.Payload.ICMP != nil {
				icmpP50 = fmtFloat(s.Payload.ICMP.P50Ms, 2)
				icmpP95 = fmtFloat(s.Payload.ICMP.P95Ms, 2)
				icmpJitter = fmtFloat(s.Payload.ICMP.JitterMs, 2)
				icmpLoss = fmtFloat(s.Payload.ICMP.LossPct, 2)
			}
			var tcpP50, tcpP95, tcpJitter, tcpLoss string
			if s.Payload.TCPing != nil {
				tcpP50 = fmtFloat(s.Payload.TCPing.P50Ms, 2)
				tcpP95 = fmtFloat(s.Payload.TCPing.P95Ms, 2)
				tcpJitter = fmtFloat(s.Payload.TCPing.JitterMs, 2)
				tcpLoss = fmtFloat(s.Payload.TCPing.LossPct, 2)
			}
			var httpsTLS, httpsTTFB string
			if s.Payload.HTTPS != nil {
				httpsTLS = fmtFloat(s.Payload.HTTPS.TLSHandshakeMs, 2)
				httpsTTFB = fmtFloat(s.Payload.HTTPS.TTFBMs, 2)
			}
			records = append(records, []string{
				strconv.FormatInt(s.Timestamp, 10),
				s.LocalTime.Format(time.RFC3339),
				s.Period,
				s.LineTag,
				s.TargetName,
				s.TargetRegion,
				icmpP50, icmpP95, icmpJitter, icmpLoss,
				tcpP50, tcpP95, tcpJitter, tcpLoss,
				httpsTLS, httpsTTFB,
			})
		}
	}
	return writeCSVFile(path, header, records)
}

// writeRouteSamplesCSV 导出双端路由追踪及路径漂移明细行.
func writeRouteSamplesCSV(path string, datasets ...*LineDataset) error {
	header := []string{
		"timestamp_utc", "local_time", "period", "line_tag",
		"target_name", "target_region", "tool", "hop_count", "route_hash", "route_changed",
	}
	var records [][]string
	for _, ds := range datasets {
		for _, s := range ds.RouteSamples {
			records = append(records, []string{
				strconv.FormatInt(s.Timestamp, 10),
				s.LocalTime.Format(time.RFC3339),
				s.Period,
				s.LineTag,
				s.TargetName,
				s.TargetRegion,
				s.Payload.Tool,
				strconv.Itoa(len(s.Payload.Hops)),
				s.Payload.RouteHash,
				strconv.FormatBool(s.Payload.RouteChanged),
			})
		}
	}
	return writeCSVFile(path, header, records)
}

// writeCSVFile 创建并写入标准 CSV 文件.
func writeCSVFile(path string, header []string, rows [][]string) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("failed to create CSV %s: %w", path, err)
	}
	defer f.Close()

	w := csv.NewWriter(f)
	if err := w.Write(header); err != nil {
		return fmt.Errorf("failed to write CSV header %s: %w", path, err)
	}
	if err := w.WriteAll(rows); err != nil {
		return fmt.Errorf("failed to write CSV rows %s: %w", path, err)
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return fmt.Errorf("failed to flush CSV %s: %w", path, err)
	}
	return nil
}

// fmtFloat 将浮点数按指定小数位数格式化为字符串.
func fmtFloat(v float64, prec int) string {
	return strconv.FormatFloat(v, 'f', prec, 64)
}

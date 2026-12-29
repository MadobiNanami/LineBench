// 本文件实现双端观测数据的多维度聚合计算, 包含分位数, 签约带宽达成率, 晚高峰保持率, 重传密度, CV 及双端对比指标.
package analyzer

import (
	"math"
	"sort"
	"time"

	"linebench/internal/global"
)

// BandwidthPeriodMetrics 表示单个目标在指定测试模式与时段下的带宽统计指标.
type BandwidthPeriodMetrics struct {
	SampleCount            int     `json:"sampleCount"`
	P10Mbps                float64 `json:"p10Mbps"`
	P50Mbps                float64 `json:"p50Mbps"`
	P90Mbps                float64 `json:"p90Mbps"`
	MeanMbps               float64 `json:"meanMbps"`
	P50AchievementPct      float64 `json:"p50AchievementPct"`
	MeanAchievementPct     float64 `json:"meanAchievementPct"`
	AvgRetransmitsPer100MB float64 `json:"avgRetransmitsPer100MB"`
	AvgCV                  float64 `json:"avgCv"`
}

// BandwidthModeSummary 汇总单个目标某种带宽模式 (如 single_down) 的全天/闲时/晚高峰表现及晚高峰保持率.
type BandwidthModeSummary struct {
	Mode             string                 `json:"mode"`
	Direction        string                 `json:"direction"`
	ContractMbps     float64                `json:"contractMbps"`
	All              BandwidthPeriodMetrics `json:"all"`
	OffPeak          BandwidthPeriodMetrics `json:"offPeak"`
	Peak             BandwidthPeriodMetrics `json:"peak"`
	PeakRetentionPct float64                `json:"peakRetentionPct"`
}

// LatencyPeriodMetrics 表示单个目标在指定时段下的 ICMP 与 TCPing 延迟及丢包对比指标.
type LatencyPeriodMetrics struct {
	SampleCount            int     `json:"sampleCount"`
	ICMPP50Ms              float64 `json:"icmpP50Ms"`
	ICMPP95Ms              float64 `json:"icmpP95Ms"`
	ICMPP99Ms              float64 `json:"icmpP99Ms"`
	ICMPJitterMs           float64 `json:"icmpJitterMs"`
	ICMPLossPct            float64 `json:"icmpLossPct"`
	TCPingP50Ms            float64 `json:"tcpingP50Ms"`
	TCPingP95Ms            float64 `json:"tcpingP95Ms"`
	TCPingP99Ms            float64 `json:"tcpingP99Ms"`
	TCPingJitterMs         float64 `json:"tcpingJitterMs"`
	TCPingLossPct          float64 `json:"tcpingLossPct"`
	ICMPMinusTCPingP50Ms   float64 `json:"icmpMinusTcpingP50Ms"`
	ICMPMinusTCPingLossPct float64 `json:"icmpMinusTcpingLossPct"`
	HTTPSTTFBP50Ms         float64 `json:"httpsTtfbP50Ms,omitempty"`
}

// RouteStabilitySummary 统计单个目标的路由追踪总数, 路由跳变次数与唯一路径数.
type RouteStabilitySummary struct {
	TotalProbes      int      `json:"totalProbes"`
	RouteChangeCount int      `json:"routeChangeCount"`
	PeakChangeCount  int      `json:"peakChangeCount"`
	UniqueRouteCount int      `json:"uniqueRouteCount"`
	ObservedHashes   []string `json:"observedHashes"`
}

// TargetLineSummary 汇总单条线路针对单个目标节点的全维度统计结果.
type TargetLineSummary struct {
	TargetName   string                          `json:"targetName"`
	TargetRegion string                          `json:"targetRegion"`
	LatencyAll   LatencyPeriodMetrics            `json:"latencyAll"`
	LatencyOff   LatencyPeriodMetrics            `json:"latencyOffPeak"`
	LatencyPeak  LatencyPeriodMetrics            `json:"latencyPeak"`
	Bandwidth    map[string]BandwidthModeSummary `json:"bandwidth,omitempty"`
	Route        RouteStabilitySummary           `json:"route"`
}

// IPStabilitySummary 统计单条线路在观察期内的公网出口 IP 变更频次与观测 IP 列表.
type IPStabilitySummary struct {
	ChangeCount int      `json:"changeCount"`
	ObservedIPs []string `json:"observedIps"`
}

// LineSummary 汇总单条线路的整体评估报告.
type LineSummary struct {
	LineTag          string                       `json:"lineTag"`
	ContractDownMbps float64                      `json:"contractDownMbps"`
	ContractUpMbps   float64                      `json:"contractUpMbps"`
	TotalRecords     int                          `json:"totalRecords"`
	IPStability      IPStabilitySummary           `json:"ipStability"`
	Targets          map[string]TargetLineSummary `json:"targets"`
}

// ModeComparison 对齐同一目标与带宽模式下商宽与家宽的核心指标差值.
type ModeComparison struct {
	TargetName              string  `json:"targetName"`
	TargetRegion            string  `json:"targetRegion"`
	Mode                    string  `json:"mode"`
	Direction               string  `json:"direction"`
	BizPeakP50Mbps          float64 `json:"bizPeakP50Mbps"`
	HomePeakP50Mbps         float64 `json:"homePeakP50Mbps"`
	BizPeakP10Mbps          float64 `json:"bizPeakP10Mbps"`
	HomePeakP10Mbps         float64 `json:"homePeakP10Mbps"`
	BizPeakAchievementPct   float64 `json:"bizPeakAchievementPct"`
	HomePeakAchievementPct  float64 `json:"homePeakAchievementPct"`
	BizPeakRetentionPct     float64 `json:"bizPeakRetentionPct"`
	HomePeakRetentionPct    float64 `json:"homePeakRetentionPct"`
	BizPeakRetransPer100MB  float64 `json:"bizPeakRetransPer100MB"`
	HomePeakRetransPer100MB float64 `json:"homePeakRetransPer100MB"`
	BizPeakCV               float64 `json:"bizPeakCv"`
	HomePeakCV              float64 `json:"homePeakCv"`
}

// AnalysisReport 为双端对比分析最终输出的完整报告结构.
type AnalysisReport struct {
	GeneratedAtUTC      string           `json:"generatedAtUtc"`
	Timezone            string           `json:"timezone"`
	OffPeakWindow       string           `json:"offPeakWindow"`
	PeakWindow          string           `json:"peakWindow"`
	Biz                 LineSummary      `json:"biz"`
	Home                LineSummary      `json:"home"`
	BandwidthComparison []ModeComparison `json:"bandwidthComparison"`
	UploadComparison    []ModeComparison `json:"uploadComparison"`
}

// Analyze 计算商宽与家宽各自的多维度汇总指标, 并生成归一化双端对比与上行专项对比报告.
func Analyze(bizDS, homeDS *LineDataset, tzName string) *AnalysisReport {
	if tzName == "" {
		tzName = global.DefaultTimezone
	}

	bizSummary := summarizeLine(bizDS)
	homeSummary := summarizeLine(homeDS)

	allComp, uploadComp := buildComparisons(bizSummary, homeSummary)

	return &AnalysisReport{
		GeneratedAtUTC:      time.Now().UTC().Format(time.RFC3339),
		Timezone:            tzName,
		OffPeakWindow:       "02:00-07:00",
		PeakWindow:          "20:00-23:30",
		Biz:                 bizSummary,
		Home:                homeSummary,
		BandwidthComparison: allComp,
		UploadComparison:    uploadComp,
	}
}

// summarizeLine 聚合单条线路全部目标的延迟, 带宽, 路由及公网 IP 稳定性指标.
func summarizeLine(ds *LineDataset) LineSummary {
	summary := LineSummary{
		LineTag:          ds.LineTag,
		ContractDownMbps: ds.ContractDownMbps,
		ContractUpMbps:   ds.ContractUpMbps,
		TotalRecords:     ds.TotalRecords,
		IPStability:      summarizeIPStability(ds.IPChangeSamples),
		Targets:          make(map[string]TargetLineSummary),
	}

	targetRegions := make(map[string]string)
	latByTarget := make(map[string][]LatencySample)
	routeByTarget := make(map[string][]RouteSample)
	bwByTarget := make(map[string][]BandwidthSample)

	for _, s := range ds.LatencySamples {
		targetRegions[s.TargetName] = s.TargetRegion
		latByTarget[s.TargetName] = append(latByTarget[s.TargetName], s)
	}
	for _, s := range ds.RouteSamples {
		targetRegions[s.TargetName] = s.TargetRegion
		routeByTarget[s.TargetName] = append(routeByTarget[s.TargetName], s)
	}
	for _, s := range ds.BandwidthSamples {
		targetRegions[s.TargetName] = s.TargetRegion
		bwByTarget[s.TargetName] = append(bwByTarget[s.TargetName], s)
	}

	for name, region := range targetRegions {
		latSamples := latByTarget[name]
		routeSamples := routeByTarget[name]
		bwSamples := bwByTarget[name]

		targetSummary := TargetLineSummary{
			TargetName:   name,
			TargetRegion: region,
			LatencyAll:   summarizeLatency(latSamples, global.PeriodAll),
			LatencyOff:   summarizeLatency(latSamples, global.PeriodOffPeak),
			LatencyPeak:  summarizeLatency(latSamples, global.PeriodPeak),
			Bandwidth:    summarizeBandwidthByMode(bwSamples, ds.ContractDownMbps, ds.ContractUpMbps),
			Route:        summarizeRoute(routeSamples),
		}
		summary.Targets[name] = targetSummary
	}

	return summary
}

// summarizeIPStability 统计公网出口 IP 实际变更次数 (排除首次初始化记录) 与唯一 IP 列表.
func summarizeIPStability(samples []IPChangeSample) IPStabilitySummary {
	seen := make(map[string]bool)
	var ips []string
	changes := 0
	for _, s := range samples {
		if !s.Payload.IsInitial {
			changes++
		}
		if s.Payload.CurrentIP != "" && !seen[s.Payload.CurrentIP] {
			seen[s.Payload.CurrentIP] = true
			ips = append(ips, s.Payload.CurrentIP)
		}
	}
	return IPStabilitySummary{
		ChangeCount: changes,
		ObservedIPs: ips,
	}
}

// summarizeLatency 按目标时段聚合 ICMP 与 TCPing 的 P50/P95/P99 延迟, 抖动, 丢包率及两者差值.
func summarizeLatency(samples []LatencySample, period string) LatencyPeriodMetrics {
	var icmpRtts, icmpJitters, icmpLosses []float64
	var tcpRtts, tcpJitters, tcpLosses []float64
	var httpsTTFBs []float64
	count := 0

	for _, s := range samples {
		if period != global.PeriodAll && s.Period != period {
			continue
		}
		count++
		if s.Payload.ICMP != nil {
			icmpLosses = append(icmpLosses, s.Payload.ICMP.LossPct)
			if s.Payload.ICMP.Received > 0 {
				icmpRtts = append(icmpRtts, s.Payload.ICMP.P50Ms)
				icmpJitters = append(icmpJitters, s.Payload.ICMP.JitterMs)
			}
		}
		if s.Payload.TCPing != nil {
			tcpLosses = append(tcpLosses, s.Payload.TCPing.LossPct)
			if s.Payload.TCPing.Received > 0 {
				tcpRtts = append(tcpRtts, s.Payload.TCPing.P50Ms)
				tcpJitters = append(tcpJitters, s.Payload.TCPing.JitterMs)
			}
		}
		if s.Payload.HTTPS != nil && s.Payload.HTTPS.TTFBMs > 0 {
			httpsTTFBs = append(httpsTTFBs, s.Payload.HTTPS.TTFBMs)
		}
	}

	m := LatencyPeriodMetrics{
		SampleCount:    count,
		ICMPP50Ms:      round2(percentile(icmpRtts, 50)),
		ICMPP95Ms:      round2(percentile(icmpRtts, 95)),
		ICMPP99Ms:      round2(percentile(icmpRtts, 99)),
		ICMPJitterMs:   round2(mean(icmpJitters)),
		ICMPLossPct:    round2(mean(icmpLosses)),
		TCPingP50Ms:    round2(percentile(tcpRtts, 50)),
		TCPingP95Ms:    round2(percentile(tcpRtts, 95)),
		TCPingP99Ms:    round2(percentile(tcpRtts, 99)),
		TCPingJitterMs: round2(mean(tcpJitters)),
		TCPingLossPct:  round2(mean(tcpLosses)),
		HTTPSTTFBP50Ms: round2(percentile(httpsTTFBs, 50)),
	}
	if len(icmpRtts) > 0 && len(tcpRtts) > 0 {
		m.ICMPMinusTCPingP50Ms = round2(m.ICMPP50Ms - m.TCPingP50Ms)
	}
	if len(icmpLosses) > 0 && len(tcpLosses) > 0 {
		m.ICMPMinusTCPingLossPct = round2(m.ICMPLossPct - m.TCPingLossPct)
	}
	return m
}

// summarizeBandwidthByMode 按带宽模式 (single_up/single_down/multi_up/multi_down) 汇总各时段吞吐与保持率.
func summarizeBandwidthByMode(samples []BandwidthSample, contractDown, contractUp float64) map[string]BandwidthModeSummary {
	if len(samples) == 0 {
		return nil
	}
	byMode := make(map[string][]BandwidthSample)
	for _, s := range samples {
		byMode[s.Mode] = append(byMode[s.Mode], s)
	}

	result := make(map[string]BandwidthModeSummary, len(byMode))
	for mode, modeSamples := range byMode {
		direction := modeSamples[0].Direction
		contract := contractDown
		if direction == "upload" {
			contract = contractUp
		}

		allM := calcBandwidthPeriod(modeSamples, global.PeriodAll, contract)
		offM := calcBandwidthPeriod(modeSamples, global.PeriodOffPeak, contract)
		peakM := calcBandwidthPeriod(modeSamples, global.PeriodPeak, contract)

		var retention float64
		if offM.P50Mbps > 0 && peakM.SampleCount > 0 {
			retention = round2(peakM.P50Mbps / offM.P50Mbps * 100.0)
		}

		result[mode] = BandwidthModeSummary{
			Mode:             mode,
			Direction:        direction,
			ContractMbps:     contract,
			All:              allM,
			OffPeak:          offM,
			Peak:             peakM,
			PeakRetentionPct: retention,
		}
	}
	return result
}

// calcBandwidthPeriod 计算单个模式在指定时段下的分位数吞吐, 签约达成率, 重传密度及变异系数均值.
func calcBandwidthPeriod(samples []BandwidthSample, period string, contractMbps float64) BandwidthPeriodMetrics {
	var throughputs, retrans, cvs []float64
	for _, s := range samples {
		if period != global.PeriodAll && s.Period != period {
			continue
		}
		throughputs = append(throughputs, s.ThroughputMbps)
		retrans = append(retrans, s.RetransmitsPer100MB)
		cvs = append(cvs, s.CV)
	}
	if len(throughputs) == 0 {
		return BandwidthPeriodMetrics{}
	}

	p10 := percentile(throughputs, 10)
	p50 := percentile(throughputs, 50)
	p90 := percentile(throughputs, 90)
	avg := mean(throughputs)

	var p50Ach, meanAch float64
	if contractMbps > 0 {
		p50Ach = p50 / contractMbps * 100.0
		meanAch = avg / contractMbps * 100.0
	}

	return BandwidthPeriodMetrics{
		SampleCount:            len(throughputs),
		P10Mbps:                round2(p10),
		P50Mbps:                round2(p50),
		P90Mbps:                round2(p90),
		MeanMbps:               round2(avg),
		P50AchievementPct:      round2(p50Ach),
		MeanAchievementPct:     round2(meanAch),
		AvgRetransmitsPer100MB: round2(mean(retrans)),
		AvgCV:                  round4(mean(cvs)),
	}
}

// summarizeRoute 统计单个目标的路由漂移次数与唯一路径哈希集合.
func summarizeRoute(samples []RouteSample) RouteStabilitySummary {
	seen := make(map[string]bool)
	var hashes []string
	changes := 0
	peakChanges := 0
	for _, s := range samples {
		if s.Payload.RouteChanged {
			changes++
			if s.Period == global.PeriodPeak {
				peakChanges++
			}
		}
		h := s.Payload.RouteHash
		if h != "" && !seen[h] {
			seen[h] = true
			hashes = append(hashes, h)
		}
	}
	sort.Strings(hashes)
	return RouteStabilitySummary{
		TotalProbes:      len(samples),
		RouteChangeCount: changes,
		PeakChangeCount:  peakChanges,
		UniqueRouteCount: len(hashes),
		ObservedHashes:   hashes,
	}
}

// buildComparisons 生成按目标与模式对齐的双端带宽对比列表及上行专项对比列表.
func buildComparisons(biz, home LineSummary) ([]ModeComparison, []ModeComparison) {
	targetSet := make(map[string]string)
	for name, t := range biz.Targets {
		targetSet[name] = t.TargetRegion
	}
	for name, t := range home.Targets {
		if _, ok := targetSet[name]; !ok {
			targetSet[name] = t.TargetRegion
		}
	}

	var targetNames []string
	for name := range targetSet {
		targetNames = append(targetNames, name)
	}
	sort.Strings(targetNames)

	modes := []string{
		global.BandwidthModeSingleDown,
		global.BandwidthModeSingleUp,
		global.BandwidthModeMultiDown,
		global.BandwidthModeMultiUp,
	}

	var allComp []ModeComparison
	var uploadComp []ModeComparison

	for _, name := range targetNames {
		bizT := biz.Targets[name]
		homeT := home.Targets[name]
		for _, mode := range modes {
			bm, hasBiz := bizT.Bandwidth[mode]
			hm, hasHome := homeT.Bandwidth[mode]
			if !hasBiz && !hasHome {
				continue
			}

			direction := bm.Direction
			if direction == "" {
				direction = hm.Direction
			}
			// 若晚高峰样本为空, 则回退使用全天数据以便在短期试跑时也能产出有意义的对比.
			bizMetrics := bm.Peak
			if bizMetrics.SampleCount == 0 {
				bizMetrics = bm.All
			}
			homeMetrics := hm.Peak
			if homeMetrics.SampleCount == 0 {
				homeMetrics = hm.All
			}

			row := ModeComparison{
				TargetName:              name,
				TargetRegion:            targetSet[name],
				Mode:                    mode,
				Direction:               direction,
				BizPeakP50Mbps:          bizMetrics.P50Mbps,
				HomePeakP50Mbps:         homeMetrics.P50Mbps,
				BizPeakP10Mbps:          bizMetrics.P10Mbps,
				HomePeakP10Mbps:         homeMetrics.P10Mbps,
				BizPeakAchievementPct:   bizMetrics.P50AchievementPct,
				HomePeakAchievementPct:  homeMetrics.P50AchievementPct,
				BizPeakRetentionPct:     bm.PeakRetentionPct,
				HomePeakRetentionPct:    hm.PeakRetentionPct,
				BizPeakRetransPer100MB:  bizMetrics.AvgRetransmitsPer100MB,
				HomePeakRetransPer100MB: homeMetrics.AvgRetransmitsPer100MB,
				BizPeakCV:               bizMetrics.AvgCV,
				HomePeakCV:              homeMetrics.AvgCV,
			}
			allComp = append(allComp, row)
			if direction == "upload" {
				uploadComp = append(uploadComp, row)
			}
		}
	}
	return allComp, uploadComp
}

// percentile 计算切片的指定分位数 (p 取值 0~100), 不修改输入切片.
func percentile(values []float64, p float64) float64 {
	n := len(values)
	if n == 0 {
		return 0
	}
	sorted := make([]float64, n)
	copy(sorted, values)
	sort.Float64s(sorted)

	if n == 1 || p <= 0 {
		return sorted[0]
	}
	if p >= 100 {
		return sorted[n-1]
	}
	rank := (p / 100.0) * float64(n-1)
	lo := int(math.Floor(rank))
	hi := int(math.Ceil(rank))
	if lo == hi {
		return sorted[lo]
	}
	weight := rank - float64(lo)
	return sorted[lo]*(1-weight) + sorted[hi]*weight
}

// mean 计算浮点切片算术平均值.
func mean(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	var sum float64
	for _, v := range values {
		sum += v
	}
	return sum / float64(len(values))
}

// round2 四舍五入保留两位小数.
func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

// round4 四舍五入保留四位小数.
func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

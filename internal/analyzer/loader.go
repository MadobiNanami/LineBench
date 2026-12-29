// 本文件通过 storage 包批量读取双端 JSONL 探测样本, 按东八区划分闲时与晚高峰并解码为强类型分析数据集.
package analyzer

import (
	"encoding/json"
	"fmt"
	"time"
	_ "time/tzdata"

	"linebench/internal/global"
	"linebench/internal/postLog"
	"linebench/internal/probe"
	"linebench/internal/storage"
)

// LatencySample 表示单条已解析且附带时段标签的延迟探测样本.
type LatencySample struct {
	Timestamp    int64
	LocalTime    time.Time
	Period       string
	LineTag      string
	TargetName   string
	TargetRegion string
	Payload      probe.LatencyPayload
}

// RouteSample 表示单条已解析的路由追踪样本.
type RouteSample struct {
	Timestamp    int64
	LocalTime    time.Time
	Period       string
	LineTag      string
	TargetName   string
	TargetRegion string
	Payload      probe.RoutePayload
}

// BandwidthSample 表示单条已展开的 iperf3 子测试样本 (单/多线程, 上/下行).
type BandwidthSample struct {
	Timestamp           int64
	LocalTime           time.Time
	Period              string
	LineTag             string
	TargetName          string
	TargetRegion        string
	Mode                string
	Direction           string
	Streams             int
	ThroughputMbps      float64
	Bytes               int64
	Retransmits         int64
	RetransmitsPer100MB float64
	CV                  float64
}

// IPChangeSample 表示单条已解析的公网 IP 记录.
type IPChangeSample struct {
	Timestamp int64
	LocalTime time.Time
	Period    string
	LineTag   string
	Payload   probe.IPChangePayload
}

// LineDataset 汇总单条宽带线路 (如 net_home 或 net_biz) 的全部解析样本与签约带宽基线.
type LineDataset struct {
	LineTag          string
	ContractDownMbps float64
	ContractUpMbps   float64
	EnvSnapshots     []probe.EnvSnapshot
	LatencySamples   []LatencySample
	RouteSamples     []RouteSample
	BandwidthSamples []BandwidthSample
	IPChangeSamples  []IPChangeSample
	TotalRecords     int
}

// LoadLineDataset 通过 storage.ReadRecordsFromDir 读取指定线路目录的全部 JSONL 记录并归类解码.
// dir 为单条线路数据目录, loc 为时段划分使用的时区 (默认 Asia/Shanghai), overrideDown/overrideUp 大于 0 时覆盖签约带宽.
func LoadLineDataset(dir string, loc *time.Location, overrideDown, overrideUp float64) (*LineDataset, error) {
	if loc == nil {
		var err error
		loc, err = time.LoadLocation(global.DefaultTimezone)
		if err != nil {
			loc = time.FixedZone("CST", 8*3600)
		}
	}

	records, err := storage.ReadRecordsFromDir(dir)
	if err != nil {
		return nil, err
	}

	ds := &LineDataset{
		TotalRecords: len(records),
	}

	for _, rec := range records {
		if ds.LineTag == "" && rec.LineTag != "" {
			ds.LineTag = rec.LineTag
		}
		localTime := time.Unix(rec.Timestamp, 0).In(loc)
		period := ClassifyPeriod(localTime)

		switch rec.ProbeType {
		case global.ProbeTypeEnvSnapshot:
			var snap probe.EnvSnapshot
			if err := json.Unmarshal(rec.Payload, &snap); err != nil {
				postLog.Warningf("analyzer", "failed to decode env_snapshot payload: %v", err)
				continue
			}
			ds.EnvSnapshots = append(ds.EnvSnapshots, snap)
			if snap.ContractDownMbps > 0 {
				ds.ContractDownMbps = snap.ContractDownMbps
			}
			if snap.ContractUpMbps > 0 {
				ds.ContractUpMbps = snap.ContractUpMbps
			}

		case global.ProbeTypeIPChange:
			var payload probe.IPChangePayload
			if err := json.Unmarshal(rec.Payload, &payload); err != nil {
				postLog.Warningf("analyzer", "failed to decode ip_change payload: %v", err)
				continue
			}
			ds.IPChangeSamples = append(ds.IPChangeSamples, IPChangeSample{
				Timestamp: rec.Timestamp,
				LocalTime: localTime,
				Period:    period,
				LineTag:   rec.LineTag,
				Payload:   payload,
			})

		case global.ProbeTypeLatency:
			if !rec.Success {
				continue
			}
			var payload probe.LatencyPayload
			if err := json.Unmarshal(rec.Payload, &payload); err != nil {
				postLog.Warningf("analyzer", "failed to decode latency payload: %v", err)
				continue
			}
			ds.LatencySamples = append(ds.LatencySamples, LatencySample{
				Timestamp:    rec.Timestamp,
				LocalTime:    localTime,
				Period:       period,
				LineTag:      rec.LineTag,
				TargetName:   rec.TargetName,
				TargetRegion: rec.TargetRegion,
				Payload:      payload,
			})

		case global.ProbeTypeRoute:
			if !rec.Success {
				continue
			}
			var payload probe.RoutePayload
			if err := json.Unmarshal(rec.Payload, &payload); err != nil {
				postLog.Warningf("analyzer", "failed to decode route payload: %v", err)
				continue
			}
			ds.RouteSamples = append(ds.RouteSamples, RouteSample{
				Timestamp:    rec.Timestamp,
				LocalTime:    localTime,
				Period:       period,
				LineTag:      rec.LineTag,
				TargetName:   rec.TargetName,
				TargetRegion: rec.TargetRegion,
				Payload:      payload,
			})

		case global.ProbeTypeBandwidth:
			if !rec.Success {
				continue
			}
			var payload probe.BandwidthPayload
			if err := json.Unmarshal(rec.Payload, &payload); err != nil {
				postLog.Warningf("analyzer", "failed to decode bandwidth payload: %v", err)
				continue
			}
			for _, res := range payload.Results {
				if !res.Success {
					continue
				}
				ds.BandwidthSamples = append(ds.BandwidthSamples, BandwidthSample{
					Timestamp:           rec.Timestamp,
					LocalTime:           localTime,
					Period:              period,
					LineTag:             rec.LineTag,
					TargetName:          rec.TargetName,
					TargetRegion:        rec.TargetRegion,
					Mode:                res.Mode,
					Direction:           res.Direction,
					Streams:             res.Streams,
					ThroughputMbps:      res.ThroughputMbps,
					Bytes:               res.Bytes,
					Retransmits:         res.Retransmits,
					RetransmitsPer100MB: res.RetransmitsPer100MB,
					CV:                  res.CV,
				})
			}
		}
	}

	if overrideDown > 0 {
		ds.ContractDownMbps = overrideDown
	}
	if overrideUp > 0 {
		ds.ContractUpMbps = overrideUp
	}
	if ds.LineTag == "" {
		return nil, fmt.Errorf("no valid records found in %s", dir)
	}
	return ds, nil
}

// ClassifyPeriod 依据本地时区时间将样本划分为闲时 (02:00-07:00), 晚高峰 (20:00-23:30) 或其他时段.
func ClassifyPeriod(t time.Time) string {
	minutes := t.Hour()*60 + t.Minute()
	if minutes >= global.OffPeakStartMinute && minutes < global.OffPeakEndMinute {
		return global.PeriodOffPeak
	}
	if minutes >= global.PeakStartMinute && minutes < global.PeakEndMinute {
		return global.PeriodPeak
	}
	return global.PeriodOther
}

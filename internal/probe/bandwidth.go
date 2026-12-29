// 本文件实现基于 iperf3 -J -O 2 的带宽与稳定性压测, 提取吞吐, 重传密度及每秒吞吐变异系数 (CV).
package probe

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"linebench/internal/config"
	"linebench/internal/global"
)

// BandwidthTestResult 记录单组 iperf3 子测试 (单/多线程, 上/下行) 的核心指标.
type BandwidthTestResult struct {
	Mode                string    `json:"mode"`
	Direction           string    `json:"direction"`
	Streams             int       `json:"streams"`
	ThroughputMbps      float64   `json:"throughputMbps"`
	Bytes               int64     `json:"bytes"`
	Retransmits         int64     `json:"retransmits"`
	RetransmitsPer100MB float64   `json:"retransmitsPer100MB"`
	CV                  float64   `json:"cv"`
	IntervalMbps        []float64 `json:"intervalMbps,omitempty"`
	Success             bool      `json:"success"`
	Error               string    `json:"error,omitempty"`
}

// BandwidthPayload 为单次 bandwidth 探测写入 JSONL 的载荷结构.
type BandwidthPayload struct {
	Results []BandwidthTestResult `json:"results"`
}

// RunBandwidthSuite 对单个目标依次执行配置允许的 iperf3 压测子项 (单/多线程上行与下行).
func RunBandwidthSuite(ctx context.Context, target config.Target, opts config.ProbeOptions, sourceIP, sourceInterface string) (BandwidthPayload, bool, string) {
	payload := BandwidthPayload{
		Results: make([]BandwidthTestResult, 0, len(opts.BandwidthModes)),
	}
	var errs []string
	anySuccess := false

	for _, mode := range opts.BandwidthModes {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err().Error())
			break
		}

		streams := 1
		reverse := false
		switch mode {
		case global.BandwidthModeSingleUp:
			streams = 1
			reverse = false
		case global.BandwidthModeSingleDown:
			streams = 1
			reverse = true
		case global.BandwidthModeMultiUp:
			streams = opts.IPerfParallelStreams
			reverse = false
		case global.BandwidthModeMultiDown:
			streams = opts.IPerfParallelStreams
			reverse = true
		default:
			continue
		}

		res, err := RunIPerf3Single(ctx, target.Host, target.IPerfPort, opts.IPerfDurationSec, opts.IPerfOmitSec, streams, reverse, mode, sourceIP, sourceInterface)
		if err != nil {
			res.Mode = mode
			res.Direction = directionLabel(reverse)
			res.Streams = streams
			res.Success = false
			res.Error = err.Error()
			errs = append(errs, fmt.Sprintf("%s: %v", mode, err))
		} else {
			anySuccess = true
		}
		payload.Results = append(payload.Results, res)
	}

	return payload, anySuccess, strings.Join(errs, "; ")
}

// RunIPerf3Single 执行单组 iperf3 压测并解析 JSON 报告.
// durationSec 为测试时长, omitSec 为剔除前若干秒慢启动爬坡, streams 为并发流数, reverse 为 true 表示下行 (-R).
func RunIPerf3Single(ctx context.Context, host string, port, durationSec, omitSec, streams int, reverse bool, mode, sourceIP, sourceInterface string) (BandwidthTestResult, error) {
	args := []string{
		"-c", host,
		"-p", strconv.Itoa(port),
		"-t", strconv.Itoa(durationSec),
		"-O", strconv.Itoa(omitSec),
		"-P", strconv.Itoa(streams),
		"-J",
	}
	if reverse {
		args = append(args, "-R")
	}
	if sourceIP != "" {
		args = append(args, "-B", sourceIP)
	}
	if sourceInterface != "" {
		args = append(args, "--bind-dev", sourceInterface)
	}

	timeout := time.Duration(durationSec+omitSec)*time.Second + 25*time.Second
	if timeout < global.DefaultIPerfTimeout {
		timeout = global.DefaultIPerfTimeout
	}

	execRes, runErr := RunCommand(ctx, timeout, "iperf3", args...)
	// iperf3 失败时往往仍会在 stdout 输出包含 "error" 字段的 JSON, 优先解析以获取清晰报错原因.
	if len(execRes.Stdout) > 0 {
		parsed, parseErr := ParseIPerf3JSON(execRes.Stdout, mode, streams, reverse)
		if parseErr == nil {
			return parsed, nil
		}
		if runErr != nil {
			return BandwidthTestResult{}, fmt.Errorf("%w: %v", runErr, parseErr)
		}
		return BandwidthTestResult{}, parseErr
	}
	if runErr != nil {
		return BandwidthTestResult{}, fmt.Errorf("%w (stderr: %s)", runErr, strings.TrimSpace(string(execRes.Stderr)))
	}
	return BandwidthTestResult{}, fmt.Errorf("iperf3 produced empty output")
}

// CheckIPerf3Connectivity 执行 1 秒快速 iperf3 连通性握手, 用于 linebench check 预检.
func CheckIPerf3Connectivity(ctx context.Context, host string, port int, sourceIP, sourceInterface string) (float64, error) {
	res, err := RunIPerf3Single(ctx, host, port, 1, 0, 1, false, global.BandwidthModeSingleUp, sourceIP, sourceInterface)
	if err != nil {
		return 0, err
	}
	return res.ThroughputMbps, nil
}

// iperf3Output 对应 iperf3 -J 的关键 JSON 字段结构.
type iperf3Output struct {
	Error     string `json:"error"`
	Intervals []struct {
		Sum struct {
			BitsPerSecond float64 `json:"bits_per_second"`
			Omitted       bool    `json:"omitted"`
		} `json:"sum"`
	} `json:"intervals"`
	End struct {
		SumSent struct {
			Bytes         int64   `json:"bytes"`
			BitsPerSecond float64 `json:"bits_per_second"`
			Retransmits   int64   `json:"retransmits"`
		} `json:"sum_sent"`
		SumReceived struct {
			Bytes         int64   `json:"bytes"`
			BitsPerSecond float64 `json:"bits_per_second"`
		} `json:"sum_received"`
	} `json:"end"`
}

// ParseIPerf3JSON 解析 iperf3 JSON 输出, 计算平均吞吐, 每 100MiB 重传次数及剔除慢启动后的吞吐变异系数 (CV).
func ParseIPerf3JSON(data []byte, mode string, streams int, reverse bool) (BandwidthTestResult, error) {
	jsonBytes, err := extractJSONObject(data)
	if err != nil {
		return BandwidthTestResult{}, fmt.Errorf("failed to locate iperf3 JSON: %w", err)
	}

	var parsed iperf3Output
	if err := json.Unmarshal(jsonBytes, &parsed); err != nil {
		return BandwidthTestResult{}, fmt.Errorf("failed to parse iperf3 JSON: %w", err)
	}
	if parsed.Error != "" {
		return BandwidthTestResult{}, fmt.Errorf("iperf3 error: %s", strings.TrimSpace(parsed.Error))
	}

	intervals := make([]float64, 0, len(parsed.Intervals))
	for _, iv := range parsed.Intervals {
		if iv.Sum.Omitted {
			continue
		}
		mbps := iv.Sum.BitsPerSecond / 1e6
		intervals = append(intervals, round2(mbps))
	}

	var bps float64
	var totalBytes int64
	if reverse && (parsed.End.SumReceived.BitsPerSecond > 0 || parsed.End.SumReceived.Bytes > 0) {
		bps = parsed.End.SumReceived.BitsPerSecond
		totalBytes = parsed.End.SumReceived.Bytes
	} else {
		bps = parsed.End.SumSent.BitsPerSecond
		totalBytes = parsed.End.SumSent.Bytes
	}
	retransmits := parsed.End.SumSent.Retransmits

	throughputMbps := bps / 1e6
	var retransPer100MB float64
	if totalBytes > 0 {
		// 按 100 MiB (100 * 1024 * 1024 字节) 换算重传密度.
		retransPer100MB = float64(retransmits) / (float64(totalBytes) / (100.0 * 1024.0 * 1024.0))
	}

	cv := computeCV(intervals)

	return BandwidthTestResult{
		Mode:                mode,
		Direction:           directionLabel(reverse),
		Streams:             streams,
		ThroughputMbps:      round2(throughputMbps),
		Bytes:               totalBytes,
		Retransmits:         retransmits,
		RetransmitsPer100MB: round2(retransPer100MB),
		CV:                  round4(cv),
		IntervalMbps:        intervals,
		Success:             true,
	}, nil
}

// computeCV 计算样本序列的变异系数 (stddev / mean), 样本不足或均值为 0 时返回 0.
func computeCV(values []float64) float64 {
	n := len(values)
	if n < 2 {
		return 0
	}
	var sum float64
	for _, v := range values {
		sum += v
	}
	mean := sum / float64(n)
	if mean <= 0 {
		return 0
	}
	var sqDiff float64
	for _, v := range values {
		d := v - mean
		sqDiff += d * d
	}
	stddev := math.Sqrt(sqDiff / float64(n))
	return stddev / mean
}

// directionLabel 根据是否启用反向测试 (-R) 返回方向字符串.
func directionLabel(reverse bool) string {
	if reverse {
		return "download"
	}
	return "upload"
}

// round4 将浮点数四舍五入保留四位小数.
func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

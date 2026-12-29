// 本文件实现高频延迟与丢包探测, 包含 ICMP Ping 解析, Go 原生 TCPing 与可选 HTTPS TTFB 测时.
package probe

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"linebench/internal/config"
	"linebench/internal/global"
)

var (
	pingTimePattern    = regexp.MustCompile(`time[=<]\s*([0-9]+(?:\.[0-9]+)?)\s*ms`)
	pingSummaryPattern = regexp.MustCompile(`(\d+)\s+packets transmitted,\s+(\d+)\s+(?:packets\s+)?received`)
)

// RTTStats 表示一组延迟样本的统计结果.
type RTTStats struct {
	Sent     int     `json:"sent"`
	Received int     `json:"received"`
	LossPct  float64 `json:"lossPct"`
	MinMs    float64 `json:"minMs"`
	AvgMs    float64 `json:"avgMs"`
	P50Ms    float64 `json:"p50Ms"`
	P95Ms    float64 `json:"p95Ms"`
	MaxMs    float64 `json:"maxMs"`
	JitterMs float64 `json:"jitterMs"`
}

// HTTPSResult 表示单次全新 HTTPS 请求的 TLS 握手耗时与首字节耗时.
type HTTPSResult struct {
	URL            string  `json:"url"`
	StatusCode     int     `json:"statusCode"`
	TLSHandshakeMs float64 `json:"tlsHandshakeMs"`
	TTFBMs         float64 `json:"ttfbMs"`
}

// LatencyPayload 为单次 latency 探测写入 JSONL 的完整载荷.
type LatencyPayload struct {
	ICMP       *RTTStats    `json:"icmp,omitempty"`
	ICMPError  string       `json:"icmpError,omitempty"`
	TCPing     *RTTStats    `json:"tcping,omitempty"`
	TCPingErr  string       `json:"tcpingError,omitempty"`
	HTTPS      *HTTPSResult `json:"https,omitempty"`
	HTTPSError string       `json:"httpsError,omitempty"`
}

// RunLatency 对单个目标依次执行 ICMP Ping, Go 原生 TCPing 与可选 HTTPS TTFB 探测.
func RunLatency(ctx context.Context, target config.Target, opts config.ProbeOptions, sourceIP, sourceInterface string) (LatencyPayload, bool, string) {
	var payload LatencyPayload
	var errs []string
	anySuccess := false

	if opts.PingCount > 0 {
		stats, err := RunICMPPing(ctx, target.Host, opts.PingCount, sourceIP, sourceInterface)
		if err != nil {
			payload.ICMPError = err.Error()
			errs = append(errs, "icmp: "+err.Error())
		} else {
			payload.ICMP = &stats
			anySuccess = true
		}
	}

	if opts.TCPingCount > 0 && target.TCPPort > 0 {
		stats, err := RunTCPing(ctx, target.Host, target.TCPPort, opts.TCPingCount, sourceIP, sourceInterface)
		if err != nil {
			payload.TCPingErr = err.Error()
			errs = append(errs, "tcping: "+err.Error())
		} else {
			payload.TCPing = &stats
			anySuccess = true
		}
	}

	if target.HTTPSURL != "" {
		res, err := RunHTTPSTTFB(ctx, target.HTTPSURL, sourceIP, sourceInterface)
		if err != nil {
			payload.HTTPSError = err.Error()
			errs = append(errs, "https: "+err.Error())
		} else {
			payload.HTTPS = &res
			anySuccess = true
		}
	}

	return payload, anySuccess, strings.Join(errs, "; ")
}

// RunICMPPing 调用宿主机 ping 工具执行连续 ICMP 探测, 自动兼容 iputils-ping 与 OpenWrt BusyBox ping.
// host 为目标主机, count 为发包数.
func RunICMPPing(ctx context.Context, host string, count int, sourceIP, sourceInterface string) (RTTStats, error) {
	intervalSec := float64(global.DefaultPingIntervalMs) / 1000.0
	perPacketSec := int(global.DefaultPingPerPacketTimeout.Seconds())
	if perPacketSec < 1 {
		perPacketSec = 1
	}

	args := []string{
		"-c", strconv.Itoa(count),
		"-i", fmt.Sprintf("%.2f", intervalSec),
		"-W", strconv.Itoa(perPacketSec),
		"-n",
	}
	if sourceInterface != "" {
		args = append(args, "-I", sourceInterface)
	} else if sourceIP != "" {
		args = append(args, "-I", sourceIP)
	}
	args = append(args, host)

	timeout := global.DefaultPingTimeout
	if est := time.Duration(float64(count)*intervalSec*float64(time.Second)) + 10*time.Second; est > timeout {
		timeout = est
	}

	res, err := RunCommand(ctx, timeout, "ping", args...)
	// BusyBox ping 可能不支持小数间隔 -i 0.2, 识别参数错误后回退到兼容参数.
	if err != nil && isPingFlagUnsupported(string(res.Stderr)) {
		fallbackArgs := []string{"-c", strconv.Itoa(count), "-W", strconv.Itoa(perPacketSec)}
		if sourceInterface != "" {
			fallbackArgs = append(fallbackArgs, "-I", sourceInterface)
		} else if sourceIP != "" {
			fallbackArgs = append(fallbackArgs, "-I", sourceIP)
		}
		fallbackArgs = append(fallbackArgs, host)
		fallbackTimeout := time.Duration(count)*time.Second + 15*time.Second
		res, err = RunCommand(ctx, fallbackTimeout, "ping", fallbackArgs...)
	}

	// ping 在 100% 丢包时退出码为 1, 若 stdout 已有完整统计输出仍按正常样本解析.
	if len(res.Stdout) > 0 {
		if stats, parseErr := ParsePingOutput(string(res.Stdout), count); parseErr == nil {
			return stats, nil
		}
	}
	if err != nil {
		return RTTStats{}, fmt.Errorf("%w (stderr: %s)", err, strings.TrimSpace(string(res.Stderr)))
	}
	return ParsePingOutput(string(res.Stdout), count)
}

// isPingFlagUnsupported 判断 stderr 是否因 BusyBox 等精简版 ping 不支持小数间隔或参数导致失败.
func isPingFlagUnsupported(stderr string) bool {
	lower := strings.ToLower(stderr)
	patterns := []string{
		"unrecognized option",
		"invalid option",
		"illegal option",
		"invalid number",
		"bad number",
		"bad interval",
		"bad timing interval",
		"minimal interval",
		"cannot flood",
		"usage:",
	}
	for _, p := range patterns {
		if strings.Contains(lower, p) {
			return true
		}
	}
	return false
}

// ParsePingOutput 解析 ping 标准输出中的逐包 RTT 与丢包统计并计算分位数和抖动.
// expectedSent 为期望发送的包数量, 当输出缺少汇总行时作为兜底.
func ParsePingOutput(stdout string, expectedSent int) (RTTStats, error) {
	sent := expectedSent
	received := -1
	if m := pingSummaryPattern.FindStringSubmatch(stdout); len(m) == 3 {
		if s, err := strconv.Atoi(m[1]); err == nil && s > 0 {
			sent = s
		}
		if r, err := strconv.Atoi(m[2]); err == nil && r >= 0 {
			received = r
		}
	}

	matches := pingTimePattern.FindAllStringSubmatch(stdout, -1)
	rtts := make([]float64, 0, len(matches))
	for _, m := range matches {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			rtts = append(rtts, v)
		}
	}

	if received < 0 {
		if len(rtts) == 0 {
			return RTTStats{}, fmt.Errorf("no ping RTT samples or summary found in output")
		}
		received = len(rtts)
	}
	if sent <= 0 {
		sent = max(received, 1)
	}

	stats := ComputeRTTStats(sent, rtts)
	// 若汇总行报告的接收数与逐行解析数略有差异, 以汇总行为准校正丢包率.
	if received >= 0 && received <= sent {
		stats.Received = received
		stats.LossPct = round2(float64(sent-received) / float64(sent) * 100.0)
	}
	return stats, nil
}

// RunTCPing 使用 Go 原生 net.Dialer 对目标 TCP 端口发起连续握手测时.
// host 为目标主机, port 为业务端口, count 为探测次数.
func RunTCPing(ctx context.Context, host string, port, count int, sourceIP, sourceInterface string) (RTTStats, error) {
	if count <= 0 {
		return RTTStats{}, fmt.Errorf("tcping count must be > 0")
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	dialer := NewDialer(sourceIP, sourceInterface, global.DefaultTCPingTimeout)

	rtts := make([]float64, 0, count)
	sent := 0
	for i := 0; i < count; i++ {
		if ctx.Err() != nil {
			return RTTStats{}, ctx.Err()
		}
		sent++
		dialCtx, cancel := context.WithTimeout(ctx, global.DefaultTCPingTimeout)
		start := time.Now()
		conn, err := dialer.DialContext(dialCtx, "tcp", addr)
		elapsedMs := float64(time.Since(start).Microseconds()) / 1000.0
		cancel()

		if err == nil {
			_ = conn.Close()
			rtts = append(rtts, elapsedMs)
		}

		if i < count-1 {
			timer := time.NewTimer(global.DefaultTCPingInterval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return RTTStats{}, ctx.Err()
			case <-timer.C:
			}
		}
	}

	return ComputeRTTStats(sent, rtts), nil
}

// RunHTTPSTTFB 发起单次禁用连接复用的 HTTPS 请求, 测量 TLS 握手耗时与首字节响应耗时 (TTFB).
func RunHTTPSTTFB(ctx context.Context, rawURL, sourceIP, sourceInterface string) (HTTPSResult, error) {
	reqCtx, cancel := context.WithTimeout(ctx, global.DefaultHTTPSTimeout)
	defer cancel()

	dialer := NewDialer(sourceIP, sourceInterface, global.DefaultHTTPSTimeout)
	transport := &http.Transport{
		Proxy:               nil,
		DialContext:         dialer.DialContext,
		DisableKeepAlives:   true,
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: global.DefaultHTTPSTimeout,
	}
	defer transport.CloseIdleConnections()

	var tlsStart, tlsDone, firstByte time.Time
	trace := &httptrace.ClientTrace{
		TLSHandshakeStart: func() { tlsStart = time.Now() },
		TLSHandshakeDone:  func(_ tls.ConnectionState, _ error) { tlsDone = time.Now() },
		GotFirstResponseByte: func() {
			if firstByte.IsZero() {
				firstByte = time.Now()
			}
		},
	}

	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(reqCtx, trace), http.MethodGet, rawURL, nil)
	if err != nil {
		return HTTPSResult{}, fmt.Errorf("failed to create HTTPS request: %w", err)
	}
	req.Header.Set("User-Agent", global.AppName+"/"+global.Version)

	client := &http.Client{
		Transport: transport,
		Timeout:   global.DefaultHTTPSTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	reqStart := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return HTTPSResult{}, fmt.Errorf("HTTPS request failed: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	if firstByte.IsZero() {
		firstByte = time.Now()
	}

	var tlsMs float64
	if !tlsStart.IsZero() && !tlsDone.IsZero() {
		tlsMs = float64(tlsDone.Sub(tlsStart).Microseconds()) / 1000.0
	}
	ttfbMs := float64(firstByte.Sub(reqStart).Microseconds()) / 1000.0

	return HTTPSResult{
		URL:            rawURL,
		StatusCode:     resp.StatusCode,
		TLSHandshakeMs: round2(tlsMs),
		TTFBMs:         round2(ttfbMs),
	}, nil
}

// ComputeRTTStats 根据发送总数与成功 RTT 序列计算 min, avg, p50, p95, max, jitter 及丢包率.
// rtts 需按发包先后顺序传入以便准确计算相邻样本抖动.
func ComputeRTTStats(sent int, rtts []float64) RTTStats {
	received := len(rtts)
	stats := RTTStats{
		Sent:     sent,
		Received: received,
	}
	if sent > 0 {
		stats.LossPct = round2(float64(sent-received) / float64(sent) * 100.0)
	}
	if received == 0 {
		return stats
	}

	var sum float64
	var diffSum float64
	for i, v := range rtts {
		sum += v
		if i > 0 {
			diffSum += math.Abs(v - rtts[i-1])
		}
	}

	sorted := make([]float64, received)
	copy(sorted, rtts)
	sort.Float64s(sorted)

	stats.MinMs = round2(sorted[0])
	stats.MaxMs = round2(sorted[received-1])
	stats.AvgMs = round2(sum / float64(received))
	stats.P50Ms = round2(percentileSorted(sorted, 50))
	stats.P95Ms = round2(percentileSorted(sorted, 95))
	if received > 1 {
		stats.JitterMs = round2(diffSum / float64(received-1))
	}
	return stats
}

// percentileSorted 使用线性插值法计算已升序排列切片的指定分位数 (p 取值 0~100).
func percentileSorted(sorted []float64, p float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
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

// round2 将浮点数四舍五入保留两位小数.
func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

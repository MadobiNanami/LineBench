// 本文件包含 probe 模块各解析器, 统计计算, TCPing, 公网 IP 回显及命令超时的单元测试.
package probe

import (
	"context"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"linebench/internal/global"
)

// TestParsePingOutput 验证 iputils 与 100% 丢包场景下的 ping 输出解析与统计准确性.
func TestParsePingOutput(t *testing.T) {
	sample := `PING 1.1.1.1 (1.1.1.1) 56(84) bytes of data.
64 bytes from 1.1.1.1: icmp_seq=1 ttl=55 time=10.0 ms
64 bytes from 1.1.1.1: icmp_seq=2 ttl=55 time=20.0 ms
64 bytes from 1.1.1.1: icmp_seq=3 ttl=55 time=30.0 ms
64 bytes from 1.1.1.1: icmp_seq=4 ttl=55 time=40.0 ms

--- 1.1.1.1 ping statistics ---
5 packets transmitted, 4 received, 20% packet loss, time 805ms
rtt min/avg/max/mdev = 10.000/25.000/40.000/11.180 ms
`
	stats, err := ParsePingOutput(sample, 5)
	if err != nil {
		t.Fatalf("ParsePingOutput failed: %v", err)
	}
	if stats.Sent != 5 || stats.Received != 4 || stats.LossPct != 20 {
		t.Fatalf("unexpected counts: %+v", stats)
	}
	if stats.MinMs != 10 || stats.MaxMs != 40 || stats.AvgMs != 25 || stats.P50Ms != 25 || stats.JitterMs != 10 {
		t.Fatalf("unexpected RTT stats: %+v", stats)
	}

	fullLoss := `PING 192.0.2.1 (192.0.2.1) 56(84) bytes of data.

--- 192.0.2.1 ping statistics ---
4 packets transmitted, 0 received, 100% packet loss, time 3060ms
`
	lossStats, err := ParsePingOutput(fullLoss, 4)
	if err != nil {
		t.Fatalf("ParsePingOutput 100%% loss failed: %v", err)
	}
	if lossStats.Sent != 4 || lossStats.Received != 0 || lossStats.LossPct != 100 {
		t.Fatalf("unexpected 100%% loss stats: %+v", lossStats)
	}

	// 验证 BusyBox ping 小数间隔报错能够触发兼容回退, 域名解析失败则不误触发.
	if !isPingFlagUnsupported("ping: invalid number '0.20'") {
		t.Fatal("expected BusyBox invalid number stderr to trigger fallback")
	}
	if !isPingFlagUnsupported("ping: cannot flood; minimal interval allowed for user is 200ms") {
		t.Fatal("expected non-root interval stderr to trigger fallback")
	}
	if isPingFlagUnsupported("ping: bad address 'invalid.example'") {
		t.Fatal("did not expect DNS failure to trigger flag fallback")
	}
}

// TestRunTCPingLocalhost 验证 Go 原生 TCPing 能够正常完成本地 TCP 握手并统计延迟.
func TestRunTCPingLocalhost(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen failed: %v", err)
	}
	defer ln.Close()

	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			_ = conn.Close()
		}
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)

	stats, err := RunTCPing(context.Background(), host, port, 3, "", "")
	if err != nil {
		t.Fatalf("RunTCPing failed: %v", err)
	}
	if stats.Sent != 3 || stats.Received != 3 || stats.LossPct != 0 {
		t.Fatalf("unexpected TCPing stats: %+v", stats)
	}
}

// TestFetchPublicIP 验证通过 curl 请求 ipinfo.io 格式 JSON 接口并提取 "ip" 字段.
func TestFetchPublicIP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ip": "203.0.113.42", "city": "Hefei", "org": "AS4134"}`))
	}))
	defer srv.Close()

	ip, err := FetchPublicIP(context.Background(), srv.URL, "", "")
	if err != nil {
		t.Fatalf("FetchPublicIP failed: %v", err)
	}
	if ip != "203.0.113.42" {
		t.Fatalf("expected 203.0.113.42, got %s", ip)
	}

	if _, err := ParseIPInfoJSON([]byte(`{"city":"Hefei"}`)); err == nil {
		t.Fatal("expected error when ip field is missing")
	}
	if _, err := ParseIPInfoJSON([]byte(`{"ip":"not-an-ip"}`)); err == nil {
		t.Fatal("expected error when ip field is invalid")
	}
}

// TestParseMTRAndRouteHash 验证 mtr JSON 解析与忽略未知跳的路径哈希一致性.
func TestParseMTRAndRouteHash(t *testing.T) {
	raw := []byte(`{
		"report": {
			"hubs": [
				{"count": 1, "host": "192.168.1.1", "ASN": "AS???", "Loss%": 0.0, "Avg": 0.5},
				{"count": 2, "host": "???", "ASN": "AS???", "Loss%": 100.0, "Avg": 0.0},
				{"count": 3, "host": "202.97.33.1", "ASN": "AS4134", "Loss%": 0.0, "Avg": 12.34}
			]
		}
	}`)
	hops, err := ParseMTRJSON(raw)
	if err != nil {
		t.Fatalf("ParseMTRJSON failed: %v", err)
	}
	if len(hops) != 3 {
		t.Fatalf("expected 3 hops, got %d", len(hops))
	}
	if hops[0].ASN != "" || hops[2].ASN != "AS4134" || hops[2].AvgMs != 12.34 {
		t.Fatalf("unexpected parsed hops: %+v", hops)
	}

	h1 := ComputeRouteHash(hops)
	if len(h1) != global.RouteHashLength {
		t.Fatalf("expected hash length %d, got %d (%s)", global.RouteHashLength, len(h1), h1)
	}

	// 增删 ??? 跳不应改变路径哈希; 替换有效 IP 后应改变哈希.
	hopsWithoutUnknown := []RouteHop{hops[0], hops[2]}
	if ComputeRouteHash(hopsWithoutUnknown) != h1 {
		t.Fatal("expected identical routeHash when unknown hops differ")
	}
	hopsChanged := []RouteHop{hops[0], {Hop: 3, IP: "202.97.99.9"}}
	if ComputeRouteHash(hopsChanged) == h1 {
		t.Fatal("expected different routeHash when valid hop IP changes")
	}
}

// TestParseMTRCSV 验证 OpenWrt mtr -C 回退模式下 CSV 输出解析 (含 Asn 列与无 Asn 列场景).
func TestParseMTRCSV(t *testing.T) {
	csvWithASN := []byte(`Mtr_Version,Start_Time,Status,Host,Hop,Ip,Asn,Loss%,Snt,Drop,Rcv,Best,Avg,Wrst,Jttr,Javg,Jmax,Jint,
MTR.0.95,1798539070,OK,1.1.1.1,1,192.168.1.1,AS???,0.00,10,0,10,0.40,0.52,0.80,0.10,0.10,0.20,0.05,
MTR.0.95,1798539070,OK,1.1.1.1,2,???,AS???,100.00,10,10,0,0.00,0.00,0.00,0.00,0.00,0.00,0.00,
MTR.0.95,1798539070,OK,1.1.1.1,3,202.97.33.1,AS4134,10.00,10,1,9,11.20,12.34,15.60,0.80,0.90,1.20,0.40,
`)
	hops, err := ParseMTRCSV(csvWithASN)
	if err != nil {
		t.Fatalf("ParseMTRCSV failed: %v", err)
	}
	if len(hops) != 3 {
		t.Fatalf("expected 3 hops, got %d", len(hops))
	}
	if hops[0].Hop != 1 || hops[0].IP != "192.168.1.1" || hops[0].ASN != "" || hops[0].AvgMs != 0.52 {
		t.Fatalf("unexpected hop 1: %+v", hops[0])
	}
	if hops[1].IP != "???" || hops[1].LossPct != 100 {
		t.Fatalf("unexpected hop 2: %+v", hops[1])
	}
	if hops[2].Hop != 3 || hops[2].IP != "202.97.33.1" || hops[2].ASN != "AS4134" || hops[2].LossPct != 10 || hops[2].AvgMs != 12.34 {
		t.Fatalf("unexpected hop 3: %+v", hops[2])
	}
	if !isMTRJSONUnsupported("mtr: unrecognized option: json") {
		t.Fatal("expected isMTRJSONUnsupported to match OpenWrt stderr")
	}
}

// TestParseNextTraceJSON 验证带前缀日志的 nexttrace JSON 解析与纳秒 RTT 换算.
func TestParseNextTraceJSON(t *testing.T) {
	raw := []byte(`NextTrace banner line
{
	"Hops": [
		[
			{"Success": true, "TTL": 1, "Address": {"IP": "10.0.0.1"}, "RTT": 1500000, "Geo": {"asnumber": ""}},
			{"Success": true, "TTL": 1, "Address": {"IP": "10.0.0.1"}, "RTT": 2500000, "Geo": {"asnumber": ""}}
		],
		[
			{"Success": true, "TTL": 2, "Address": {"IP": "59.43.1.1"}, "RTT": 25000000, "Geo": {"asnumber": "4809"}},
			{"Success": false, "TTL": 2, "Address": {"IP": ""}, "RTT": 0, "Geo": {"asnumber": ""}}
		]
	]
}`)
	hops, err := ParseNextTraceJSON(raw)
	if err != nil {
		t.Fatalf("ParseNextTraceJSON failed: %v", err)
	}
	if len(hops) != 2 {
		t.Fatalf("expected 2 hops, got %d", len(hops))
	}
	if hops[0].AvgMs != 2.0 || hops[0].LossPct != 0 {
		t.Fatalf("unexpected hop 1: %+v", hops[0])
	}
	if hops[1].IP != "59.43.1.1" || hops[1].ASN != "AS4809" || hops[1].LossPct != 50 || hops[1].AvgMs != 25 {
		t.Fatalf("unexpected hop 2: %+v", hops[1])
	}
}

// TestParseIPerf3JSON 验证 iperf3 JSON 解析中慢启动剔除, 反向吞吐提取, 重传密度及 CV 计算.
func TestParseIPerf3JSON(t *testing.T) {
	raw := []byte(`{
		"intervals": [
			{"sum": {"bits_per_second": 20000000, "omitted": true}},
			{"sum": {"bits_per_second": 50000000, "omitted": true}},
			{"sum": {"bits_per_second": 90000000, "omitted": false}},
			{"sum": {"bits_per_second": 100000000, "omitted": false}},
			{"sum": {"bits_per_second": 110000000, "omitted": false}}
		],
		"end": {
			"sum_sent": {"bytes": 104857600, "bits_per_second": 102000000, "retransmits": 15},
			"sum_received": {"bytes": 104857600, "bits_per_second": 100000000}
		}
	}`)

	resDown, err := ParseIPerf3JSON(raw, global.BandwidthModeSingleDown, 1, true)
	if err != nil {
		t.Fatalf("ParseIPerf3JSON download failed: %v", err)
	}
	if resDown.Direction != "download" || resDown.ThroughputMbps != 100 {
		t.Fatalf("unexpected download result: %+v", resDown)
	}
	if len(resDown.IntervalMbps) != 3 {
		t.Fatalf("expected 3 non-omitted intervals, got %d", len(resDown.IntervalMbps))
	}
	if resDown.Retransmits != 15 || resDown.RetransmitsPer100MB != 15 {
		t.Fatalf("unexpected retransmits: %+v", resDown)
	}
	// [90, 100, 110]: mean=100, stddev=sqrt(200/3)=8.1649658 -> cv=0.0816
	if math.Abs(resDown.CV-0.0816) > 0.001 {
		t.Fatalf("unexpected CV: got %v, want ~0.0816", resDown.CV)
	}

	errRaw := []byte(`{"error": "the server is busy running a test. try again later"}`)
	if _, err := ParseIPerf3JSON(errRaw, global.BandwidthModeSingleUp, 1, false); err == nil {
		t.Fatal("expected error for iperf3 error JSON, got nil")
	}
}

// TestRunCommandTimeout 验证外部命令超时后能够及时终止并返回超时错误.
func TestRunCommandTimeout(t *testing.T) {
	start := time.Now()
	_, err := RunCommand(context.Background(), 200*time.Millisecond, "sleep", "5")
	if err == nil {
		t.Fatal("expected timeout error from sleep command")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("command did not cancel promptly: elapsed=%v", time.Since(start))
	}
}

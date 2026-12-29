// 本文件实现基于 mtr 与 nexttrace JSON 输出的路由路径追踪解析及路径哈希漂移判定.
package probe

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"linebench/internal/global"
)

// RouteHop 描述路由追踪结果中的单跳节点信息.
type RouteHop struct {
	Hop     int     `json:"hop"`
	IP      string  `json:"ip"`
	ASN     string  `json:"asn,omitempty"`
	LossPct float64 `json:"lossPct"`
	AvgMs   float64 `json:"avgMs"`
}

// RoutePayload 为单次 route 探测写入 JSONL 的载荷结构.
type RoutePayload struct {
	Tool         string     `json:"tool"`
	Hops         []RouteHop `json:"hops"`
	RouteHash    string     `json:"routeHash"`
	RouteChanged bool       `json:"routeChanged"`
}

// RunRoute 执行 mtr 或 nexttrace 路由追踪, 计算路径哈希并与上一次哈希对比判定是否发生漂移.
// prevHash 为该目标上一次记录的 routeHash, 首次探测传空字符串.
func RunRoute(ctx context.Context, tool, host string, count int, sourceIP, sourceInterface, prevHash string) (RoutePayload, error) {
	var hops []RouteHop
	var err error

	switch tool {
	case global.RouteToolMTR:
		args := []string{"--json", "-r", "-n", "-z", "-c", strconv.Itoa(count)}
		if sourceInterface != "" {
			args = append(args, "-I", sourceInterface)
		}
		if sourceIP != "" {
			args = append(args, "-a", sourceIP)
		}
		args = append(args, host)

		res, runErr := RunCommand(ctx, global.DefaultRouteTimeout, "mtr", args...)
		if runErr != nil {
			return RoutePayload{}, fmt.Errorf("mtr execution failed: %w (stderr: %s)", runErr, strings.TrimSpace(string(res.Stderr)))
		}
		hops, err = ParseMTRJSON(res.Stdout)
	case global.RouteToolNextTrace:
		args := []string{"--json", "-n", "-q", strconv.Itoa(count)}
		if sourceInterface != "" {
			args = append(args, "-D", sourceInterface)
		}
		if sourceIP != "" {
			args = append(args, "-s", sourceIP)
		}
		args = append(args, host)

		res, runErr := RunCommand(ctx, global.DefaultRouteTimeout, "nexttrace", args...)
		if runErr != nil {
			return RoutePayload{}, fmt.Errorf("nexttrace execution failed: %w (stderr: %s)", runErr, strings.TrimSpace(string(res.Stderr)))
		}
		hops, err = ParseNextTraceJSON(res.Stdout)
	default:
		return RoutePayload{}, fmt.Errorf("unsupported route tool %q", tool)
	}

	if err != nil {
		return RoutePayload{}, err
	}

	routeHash := ComputeRouteHash(hops)
	changed := prevHash != "" && routeHash != "" && routeHash != prevHash

	return RoutePayload{
		Tool:         tool,
		Hops:         hops,
		RouteHash:    routeHash,
		RouteChanged: changed,
	}, nil
}

// ComputeRouteHash 基于有效跳的 IP 序列计算 SHA256 哈希并截取前 12 位十六进制字符.
func ComputeRouteHash(hops []RouteHop) string {
	var validIPs []string
	for _, h := range hops {
		ip := strings.TrimSpace(h.IP)
		if ip == "" || ip == "???" || ip == "*" {
			continue
		}
		validIPs = append(validIPs, ip)
	}
	if len(validIPs) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join(validIPs, "->")))
	hexStr := hex.EncodeToString(sum[:])
	if len(hexStr) > global.RouteHashLength {
		return hexStr[:global.RouteHashLength]
	}
	return hexStr
}

// mtrReportOutput 对应 mtr --json -r 的输出结构.
type mtrReportOutput struct {
	Report struct {
		Hubs []struct {
			Count int     `json:"count"`
			Host  string  `json:"host"`
			ASN   string  `json:"ASN"`
			Loss  float64 `json:"Loss%"`
			Avg   float64 `json:"Avg"`
		} `json:"hubs"`
	} `json:"report"`
}

// ParseMTRJSON 解析 mtr --json 的输出为标准化的路由跳切片.
func ParseMTRJSON(data []byte) ([]RouteHop, error) {
	jsonBytes, err := extractJSONObject(data)
	if err != nil {
		return nil, fmt.Errorf("failed to locate mtr JSON: %w", err)
	}

	var parsed mtrReportOutput
	if err := json.Unmarshal(jsonBytes, &parsed); err != nil {
		return nil, fmt.Errorf("failed to parse mtr JSON: %w", err)
	}
	if len(parsed.Report.Hubs) == 0 {
		return nil, fmt.Errorf("mtr JSON contains no hubs")
	}

	hops := make([]RouteHop, 0, len(parsed.Report.Hubs))
	for i, hub := range parsed.Report.Hubs {
		hopNum := hub.Count
		if hopNum <= 0 {
			hopNum = i + 1
		}
		asn := strings.TrimSpace(hub.ASN)
		if asn == "AS???" || asn == "???" {
			asn = ""
		}
		hops = append(hops, RouteHop{
			Hop:     hopNum,
			IP:      strings.TrimSpace(hub.Host),
			ASN:     asn,
			LossPct: round2(hub.Loss),
			AvgMs:   round2(hub.Avg),
		})
	}
	return hops, nil
}

// nextTraceOutput 对应 nexttrace --json 的标准输出结构.
type nextTraceOutput struct {
	Hops [][]struct {
		Success bool `json:"Success"`
		TTL     int  `json:"TTL"`
		Address struct {
			IP string `json:"IP"`
		} `json:"Address"`
		RTT float64 `json:"RTT"`
		Geo struct {
			AsNumber string `json:"asnumber"`
		} `json:"Geo"`
	} `json:"Hops"`
}

// ParseNextTraceJSON 解析 nexttrace --json 的输出并按跳聚合丢包率与平均延迟.
func ParseNextTraceJSON(data []byte) ([]RouteHop, error) {
	jsonBytes, err := extractJSONObject(data)
	if err != nil {
		return nil, fmt.Errorf("failed to locate nexttrace JSON: %w", err)
	}

	var parsed nextTraceOutput
	if err := json.Unmarshal(jsonBytes, &parsed); err != nil {
		return nil, fmt.Errorf("failed to parse nexttrace JSON: %w", err)
	}
	if len(parsed.Hops) == 0 {
		return nil, fmt.Errorf("nexttrace JSON contains no hops")
	}

	hops := make([]RouteHop, 0, len(parsed.Hops))
	for i, probes := range parsed.Hops {
		if len(probes) == 0 {
			continue
		}
		hopNum := i + 1
		var ip, asn string
		var rttSum float64
		successCount := 0

		for _, p := range probes {
			if p.TTL > 0 {
				hopNum = p.TTL
			}
			if !p.Success {
				continue
			}
			successCount++
			if ip == "" && p.Address.IP != "" {
				ip = strings.TrimSpace(p.Address.IP)
			}
			if asn == "" && p.Geo.AsNumber != "" {
				rawASN := strings.TrimSpace(p.Geo.AsNumber)
				if !strings.HasPrefix(strings.ToUpper(rawASN), "AS") {
					asn = "AS" + rawASN
				} else {
					asn = strings.ToUpper(rawASN)
				}
			}
			// nexttrace 默认以纳秒 (time.Duration) 输出 RTT, 若值较大则换算为毫秒.
			rttMs := p.RTT
			if rttMs > 10000 {
				rttMs = rttMs / 1e6
			}
			rttSum += rttMs
		}

		if ip == "" {
			ip = "???"
		}
		lossPct := float64(len(probes)-successCount) / float64(len(probes)) * 100.0
		var avgMs float64
		if successCount > 0 {
			avgMs = rttSum / float64(successCount)
		}

		hops = append(hops, RouteHop{
			Hop:     hopNum,
			IP:      ip,
			ASN:     asn,
			LossPct: round2(lossPct),
			AvgMs:   round2(avgMs),
		})
	}
	return hops, nil
}

// extractJSONObject 从可能混杂提示头信息的命令行输出中提取最外层 JSON 对象切片.
func extractJSONObject(data []byte) ([]byte, error) {
	start := bytes.IndexByte(data, '{')
	end := bytes.LastIndexByte(data, '}')
	if start < 0 || end <= start {
		return nil, fmt.Errorf("no valid JSON object boundaries found")
	}
	return data[start : end+1], nil
}

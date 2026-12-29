// 本文件实现基于 mtr (JSON/CSV 自动兼容) 与 nexttrace JSON 输出的路由路径追踪解析及路径哈希漂移判定.
package probe

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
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
		commonArgs := []string{"-n", "-z", "-c", strconv.Itoa(count)}
		if sourceInterface != "" {
			commonArgs = append(commonArgs, "-I", sourceInterface)
		}
		if sourceIP != "" {
			commonArgs = append(commonArgs, "-a", sourceIP)
		}
		commonArgs = append(commonArgs, host)

		jsonArgs := append([]string{"--json", "-r"}, commonArgs...)
		res, runErr := RunCommand(ctx, global.DefaultRouteTimeout, "mtr", jsonArgs...)
		if runErr != nil && isMTRJSONUnsupported(string(res.Stderr)) {
			// OpenWrt 默认 mtr-nojson 未编译 --json 支持, 自动回退至 -C (CSV) 模式.
			csvArgs := append([]string{"-C"}, commonArgs...)
			res, runErr = RunCommand(ctx, global.DefaultRouteTimeout, "mtr", csvArgs...)
			if runErr != nil {
				return RoutePayload{}, fmt.Errorf("mtr csv fallback failed: %w (stderr: %s)", runErr, strings.TrimSpace(string(res.Stderr)))
			}
			hops, err = ParseMTRCSV(res.Stdout)
		} else if runErr != nil {
			return RoutePayload{}, fmt.Errorf("mtr execution failed: %w (stderr: %s)", runErr, strings.TrimSpace(string(res.Stderr)))
		} else {
			hops, err = ParseMTRJSON(res.Stdout)
		}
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

// isMTRJSONUnsupported 判断 mtr 是否因编译未启用 JSON 支持 (如 OpenWrt mtr-nojson) 而拒绝 --json 参数.
func isMTRJSONUnsupported(stderr string) bool {
	lower := strings.ToLower(stderr)
	return strings.Contains(lower, "unrecognized option") ||
		strings.Contains(lower, "invalid option") ||
		strings.Contains(lower, "unknown option")
}

// ParseMTRCSV 解析 mtr -C 输出的 CSV 报告为标准化的路由跳切片, 兼容含/不含 Asn 列及末尾逗号格式.
func ParseMTRCSV(data []byte) ([]RouteHop, error) {
	reader := csv.NewReader(bytes.NewReader(data))
	reader.FieldsPerRecord = -1
	reader.TrimLeadingSpace = true

	rows, err := reader.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("failed to parse mtr CSV: %w", err)
	}
	if len(rows) < 2 {
		return nil, fmt.Errorf("mtr CSV contains no hop rows")
	}

	colIdx := make(map[string]int, len(rows[0]))
	for i, name := range rows[0] {
		key := strings.ToLower(strings.TrimSpace(name))
		if key != "" {
			colIdx[key] = i
		}
	}

	ipIdx, hasIP := colIdx["ip"]
	if !hasIP {
		return nil, fmt.Errorf("mtr CSV header missing Ip column")
	}
	hopIdx, hasHop := colIdx["hop"]
	asnIdx, hasASN := colIdx["asn"]
	lossIdx, hasLoss := colIdx["loss%"]
	avgIdx, hasAvg := colIdx["avg"]

	hops := make([]RouteHop, 0, len(rows)-1)
	for i, row := range rows[1:] {
		if len(row) <= ipIdx {
			continue
		}
		hopNum := i + 1
		if hasHop && hopIdx < len(row) {
			if n, err := strconv.Atoi(strings.TrimSpace(row[hopIdx])); err == nil && n > 0 {
				hopNum = n
			}
		}

		ip := strings.TrimSpace(row[ipIdx])
		if ip == "" {
			ip = "???"
		}

		var asn string
		if hasASN && asnIdx < len(row) {
			asn = strings.TrimSpace(row[asnIdx])
			if asn == "AS???" || asn == "???" {
				asn = ""
			}
		}

		var lossPct, avgMs float64
		if hasLoss && lossIdx < len(row) {
			rawLoss := strings.TrimSuffix(strings.TrimSpace(row[lossIdx]), "%")
			if v, err := strconv.ParseFloat(rawLoss, 64); err == nil {
				lossPct = round2(v)
			}
		}
		if hasAvg && avgIdx < len(row) {
			if v, err := strconv.ParseFloat(strings.TrimSpace(row[avgIdx]), 64); err == nil {
				avgMs = round2(v)
			}
		}

		hops = append(hops, RouteHop{
			Hop:     hopNum,
			IP:      ip,
			ASN:     asn,
			LossPct: lossPct,
			AvgMs:   avgMs,
		})
	}
	if len(hops) == 0 {
		return nil, fmt.Errorf("mtr CSV parsed zero valid hops")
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

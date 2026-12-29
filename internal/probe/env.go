// 本文件实现启动环境基线快照采集, 公网出口 IP 检测与路由出口提示查询.
package probe

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"linebench/internal/config"
	"linebench/internal/global"
)

// EnvSnapshot 记录探针启动时的宿主机网络与系统环境基线.
type EnvSnapshot struct {
	Hostname             string  `json:"hostname"`
	KernelVersion        string  `json:"kernelVersion"`
	TCPCongestionControl string  `json:"tcpCongestionControl"`
	SourceInterface      string  `json:"sourceInterface"`
	InterfaceMTU         int     `json:"interfaceMtu"`
	PublicIP             string  `json:"publicIp"`
	ContractDownMbps     float64 `json:"contractDownMbps"`
	ContractUpMbps       float64 `json:"contractUpMbps"`
	LineTag              string  `json:"lineTag"`
}

// IPChangePayload 记录公网出口 IP 首次检测或发生变更时的状态信息.
type IPChangePayload struct {
	PreviousIP string `json:"previousIp"`
	CurrentIP  string `json:"currentIp"`
	IsInitial  bool   `json:"isInitial"`
}

// CollectEnvSnapshot 采集本机 hostname, 内核版本, TCP 拥塞控制算法, 出口网卡 MTU 与当前公网 IP.
func CollectEnvSnapshot(ctx context.Context, cfg *config.Config) EnvSnapshot {
	hostname, _ := os.Hostname()
	kernelVer := readProcLine("/proc/sys/kernel/osrelease")
	tcpCC := readProcLine("/proc/sys/net/ipv4/tcp_congestion_control")

	ifaceName, mtu := detectInterfaceMTU(cfg.SourceInterface)
	var publicIP string
	if cfg.IPEchoURL != "" {
		if ip, err := FetchPublicIP(ctx, cfg.IPEchoURL, cfg.SourceIP, cfg.SourceInterface); err == nil {
			publicIP = ip
		}
	}

	return EnvSnapshot{
		Hostname:             hostname,
		KernelVersion:        kernelVer,
		TCPCongestionControl: tcpCC,
		SourceInterface:      ifaceName,
		InterfaceMTU:         mtu,
		PublicIP:             publicIP,
		ContractDownMbps:     cfg.ContractDownMbps,
		ContractUpMbps:       cfg.ContractUpMbps,
		LineTag:              cfg.LineTag,
	}
}

// ipInfoResponse 对应 ipinfo.io 返回 JSON 中的公网 IP 字段.
type ipInfoResponse struct {
	IP string `json:"ip"`
}

// FetchPublicIP 调用 curl 请求 ipinfo.io (或配置的 JSON 接口) 并解析返回 JSON 中的 "ip" 字段, 强制绕过环境变量代理.
// echoURL 为接口地址 (默认 https://ipinfo.io), sourceIP 与 sourceInterface 为可选绑定出口参数.
func FetchPublicIP(ctx context.Context, echoURL, sourceIP, sourceInterface string) (string, error) {
	if strings.TrimSpace(echoURL) == "" {
		echoURL = global.DefaultIPEchoURL
	}
	maxTimeSec := int(global.DefaultIPEchoTimeout.Seconds())
	if maxTimeSec < 1 {
		maxTimeSec = 10
	}

	args := []string{
		"-sS",
		"-L",
		"--noproxy", "*",
		"--max-time", strconv.Itoa(maxTimeSec),
		"-H", "Accept: application/json",
	}
	if sourceInterface != "" {
		args = append(args, "--interface", sourceInterface)
	} else if sourceIP != "" {
		args = append(args, "--interface", sourceIP)
	}
	args = append(args, echoURL)

	res, err := RunCommand(ctx, global.DefaultIPEchoTimeout+2*time.Second, "curl", args...)
	if err != nil {
		return "", fmt.Errorf("curl IP lookup failed: %w (stderr: %s)", err, strings.TrimSpace(string(res.Stderr)))
	}
	return ParseIPInfoJSON(res.Stdout)
}

// ParseIPInfoJSON 解析 ipinfo.io 返回的 JSON 数据并提取校验 "ip" 字段.
func ParseIPInfoJSON(data []byte) (string, error) {
	jsonBytes, err := extractJSONObject(data)
	if err != nil {
		return "", fmt.Errorf("failed to locate IP info JSON: %w", err)
	}

	var parsed ipInfoResponse
	if err := json.Unmarshal(jsonBytes, &parsed); err != nil {
		return "", fmt.Errorf("failed to parse IP info JSON: %w", err)
	}
	ipStr := strings.TrimSpace(parsed.IP)
	if net.ParseIP(ipStr) == nil {
		return "", fmt.Errorf("IP info JSON returned invalid ip %q", ipStr)
	}
	return ipStr, nil
}

// GetRouteHint 调用 ip route get 查询目标主机的系统路由出口信息, 用于预检确认是否绕过代理.
// host 为目标 IP 或域名, sourceIP 与 sourceInterface 为可选源绑定参数.
func GetRouteHint(ctx context.Context, host, sourceIP, sourceInterface string) (string, error) {
	targetIP := host
	if net.ParseIP(host) == nil {
		ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", host)
		if err != nil || len(ips) == 0 {
			return "", fmt.Errorf("failed to resolve host %s: %w", host, err)
		}
		targetIP = ips[0].String()
	}

	args := []string{"route", "get", targetIP}
	if sourceIP != "" {
		args = append(args, "from", sourceIP)
	}
	if sourceInterface != "" {
		args = append(args, "oif", sourceInterface)
	}

	res, err := RunCommand(ctx, global.DefaultIPRouteTimeout, "ip", args...)
	if err != nil {
		return "", fmt.Errorf("ip route get failed: %w (stderr: %s)", err, strings.TrimSpace(string(res.Stderr)))
	}
	lines := strings.Split(strings.TrimSpace(string(res.Stdout)), "\n")
	if len(lines) == 0 {
		return "", nil
	}
	return strings.TrimSpace(lines[0]), nil
}

// readProcLine 读取 /proc 虚拟文件单行内容并去除首尾空白.
func readProcLine(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(b))
}

// detectInterfaceMTU 获取指定出口网卡或首个活动非回环网卡的名称及 MTU.
func detectInterfaceMTU(sourceInterface string) (string, int) {
	if sourceInterface != "" {
		if iface, err := net.InterfaceByName(sourceInterface); err == nil {
			return iface.Name, iface.MTU
		}
		return sourceInterface, 0
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return "", 0
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		return iface.Name, iface.MTU
	}
	return "", 0
}

// 本文件实现启动环境基线快照采集, 公网出口 IP 检测与路由出口提示查询.
package probe

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"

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

// FetchPublicIP 通过配置的轻量回显接口获取当前公网出口 IP, 强制绕过环境变量代理.
// echoURL 为回显服务地址, sourceIP 与 sourceInterface 为可选绑定出口参数.
func FetchPublicIP(ctx context.Context, echoURL, sourceIP, sourceInterface string) (string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, global.DefaultIPEchoTimeout)
	defer cancel()

	dialer := NewDialer(sourceIP, sourceInterface, global.DefaultIPEchoTimeout)
	transport := &http.Transport{
		Proxy:               nil,
		DialContext:         dialer.DialContext,
		DisableKeepAlives:   true,
		TLSHandshakeTimeout: global.DefaultIPEchoTimeout,
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport: transport,
		Timeout:   global.DefaultIPEchoTimeout,
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, echoURL, nil)
	if err != nil {
		return "", fmt.Errorf("failed to build IP echo request: %w", err)
	}
	req.Header.Set("User-Agent", global.AppName+"/"+global.Version)

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("IP echo request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("IP echo returned HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 256))
	if err != nil {
		return "", fmt.Errorf("failed to read IP echo body: %w", err)
	}
	ipStr := strings.TrimSpace(string(body))
	if net.ParseIP(ipStr) == nil {
		return "", fmt.Errorf("IP echo returned invalid IP %q", ipStr)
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

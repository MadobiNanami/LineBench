// 本文件封装受控外部命令执行 (绑定超时与进程组清理) 以及支持源 IP/出口网卡绑定的网络 Dialer.
package probe

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"syscall"
	"time"

	"linebench/internal/global"
)

// ExecResult 保存单次外部命令执行的标准输出, 标准错误, 退出码及耗时.
type ExecResult struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
	Duration time.Duration
}

// RunCommand 使用参数切片和严格超时执行外部系统命令, 超时或取消时清理整个子进程组以防僵尸进程残留.
// name 为可执行程序名, args 为参数切片, timeout 为最大执行时长.
func RunCommand(ctx context.Context, timeout time.Duration, name string, args ...string) (ExecResult, error) {
	runCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	cmd := exec.CommandContext(runCtx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = global.ProcessKillGracePeriod

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	start := time.Now()
	err := cmd.Run()
	duration := time.Since(start)

	res := ExecResult{
		Stdout:   stdout.Bytes(),
		Stderr:   stderr.Bytes(),
		Duration: duration,
	}

	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else {
			res.ExitCode = -1
		}
		if runCtx.Err() != nil {
			return res, fmt.Errorf("command %s canceled/timed out: %w", name, runCtx.Err())
		}
		return res, fmt.Errorf("command %s failed (exit=%d): %w", name, res.ExitCode, err)
	}
	return res, nil
}

// NewDialer 构造支持绑定源 IP 与出口网卡 (SO_BINDTODEVICE) 的 net.Dialer.
// sourceIP 和 sourceInterface 均为空时不进行绑定.
func NewDialer(sourceIP, sourceInterface string, timeout time.Duration) *net.Dialer {
	dialer := &net.Dialer{
		Timeout: timeout,
	}
	if sourceIP != "" {
		if ip := net.ParseIP(sourceIP); ip != nil {
			dialer.LocalAddr = &net.TCPAddr{IP: ip}
		}
	}
	if sourceInterface != "" {
		dialer.Control = func(network, address string, c syscall.RawConn) error {
			var sockErr error
			err := c.Control(func(fd uintptr) {
				sockErr = syscall.SetsockoptString(int(fd), syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, sourceInterface)
			})
			if err != nil {
				return err
			}
			return sockErr
		}
	}
	return dialer
}

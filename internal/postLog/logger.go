// 本文件实现统一日志封装, 支持分级输出, 模块标签, 彩色控制台与按天文件写入.
package postLog

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// 日志等级常量.
const (
	DEBUG = iota
	INFO
	WARNING
	ERROR
	FATAL
)

var (
	loggerMutex sync.Mutex
	isDebug     bool
	logDirPath  string
	logFile     *os.File
	logFileDate string

	levelNames  = []string{"DEBUG", "INFO", "WARNING", "ERROR", "FATAL"}
	levelColors = []int{34, 27, 220, 196, 124}
)

// colorOut256 为控制台输出文本添加 ANSI 256 色前景色.
func colorOut256(s string, foreColor int) string {
	return fmt.Sprintf("\033[38;5;%dm%s\033[m", foreColor, s)
}

// SetDebugMode 设置是否输出 DEBUG 级别日志.
func SetDebugMode(debug bool) {
	loggerMutex.Lock()
	defer loggerMutex.Unlock()
	isDebug = debug
}

// InitLogFile 初始化日志文件输出目录, dir 为空时仅输出至终端.
func InitLogFile(dir string) error {
	loggerMutex.Lock()
	defer loggerMutex.Unlock()

	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("failed to create log directory %s: %w", dir, err)
	}
	logDirPath = dir
	return rotateLogFileLocked(time.Now().UTC().Format("2006-01-02"))
}

// CloseLogFile 关闭当前打开的日志文件.
func CloseLogFile() {
	loggerMutex.Lock()
	defer loggerMutex.Unlock()

	if logFile != nil {
		_ = logFile.Sync()
		_ = logFile.Close()
		logFile = nil
		logFileDate = ""
	}
}

// rotateLogFileLocked 按 UTC 日期切换日志文件, 调用前必须持有 loggerMutex.
func rotateLogFileLocked(dateStr string) error {
	if logDirPath == "" {
		return nil
	}
	if logFile != nil && logFileDate == dateStr {
		return nil
	}
	if logFile != nil {
		_ = logFile.Sync()
		_ = logFile.Close()
		logFile = nil
	}

	filePath := filepath.Join(logDirPath, fmt.Sprintf("linebench_%s.log", dateStr))
	f, err := os.OpenFile(filePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return fmt.Errorf("failed to open log file %s: %w", filePath, err)
	}
	logFile = f
	logFileDate = dateStr
	return nil
}

// PostLog 按指定等级与可选模块名输出日志到终端和日志文件.
// module 为空时不显示模块标签.
func PostLog(message string, level int, module ...string) {
	now := time.Now()
	timeStr := now.Format("2006-01-02 15:04:05.000")
	dateStr := now.UTC().Format("2006-01-02")

	idx := level
	if idx < 0 || idx >= len(levelNames) {
		idx = INFO
	}

	modTag := ""
	if len(module) > 0 && module[0] != "" {
		modTag = fmt.Sprintf("[%s] ", module[0])
	}

	loggerMutex.Lock()
	if idx == DEBUG && !isDebug {
		loggerMutex.Unlock()
		return
	}

	levelDisplay := colorOut256(levelNames[idx], levelColors[idx])
	fmt.Printf("[%s - %s] %s%s\n", timeStr, levelDisplay, modTag, message)

	if logDirPath != "" {
		if err := rotateLogFileLocked(dateStr); err == nil && logFile != nil {
			_, _ = fmt.Fprintf(logFile, "[%s - %s] %s%s\n", timeStr, levelNames[idx], modTag, message)
		}
	}
	loggerMutex.Unlock()
}

// Debug 输出调试日志.
func Debug(module, message string) {
	PostLog(message, DEBUG, module)
}

// Info 输出普通信息日志.
func Info(module, message string) {
	PostLog(message, INFO, module)
}

// Warning 输出警告日志.
func Warning(module, message string) {
	PostLog(message, WARNING, module)
}

// Error 输出错误日志.
func Error(module, message string) {
	PostLog(message, ERROR, module)
}

// Fatal 输出致命错误日志.
func Fatal(module, message string) {
	PostLog(message, FATAL, module)
}

// Debugf 格式化输出调试日志.
func Debugf(module, format string, args ...any) {
	PostLog(fmt.Sprintf(format, args...), DEBUG, module)
}

// Infof 格式化输出普通信息日志.
func Infof(module, format string, args ...any) {
	PostLog(fmt.Sprintf(format, args...), INFO, module)
}

// Warningf 格式化输出警告日志.
func Warningf(module, format string, args ...any) {
	PostLog(fmt.Sprintf(format, args...), WARNING, module)
}

// Errorf 格式化输出错误日志.
func Errorf(module, format string, args ...any) {
	PostLog(fmt.Sprintf(format, args...), ERROR, module)
}

// Fatalf 格式化输出致命错误日志.
func Fatalf(module, format string, args ...any) {
	PostLog(fmt.Sprintf(format, args...), FATAL, module)
}

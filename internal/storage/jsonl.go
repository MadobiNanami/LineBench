// 本文件实现按天切分 (UTC) 的 JSONL 探测结果存储管理, 统一封装所有结果文件的写入, 轮转与读取操作.
package storage

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"linebench/internal/postLog"
)

// Record 为所有探测记录共用的统一外层信封结构.
type Record struct {
	Timestamp    int64           `json:"timestamp"`
	LineTag      string          `json:"lineTag"`
	TargetName   string          `json:"targetName"`
	TargetRegion string          `json:"targetRegion"`
	ProbeType    string          `json:"probeType"`
	Success      bool            `json:"success"`
	Error        string          `json:"error"`
	Payload      json.RawMessage `json:"payload"`
}

// openFileEntry 保存单个探测类型当前已打开的按天文件句柄及其对应的 UTC 日期.
type openFileEntry struct {
	date string
	file *os.File
}

// Store 负责管理某条线路探测数据的按天 JSONL 追加写入, 自动轮转与刷盘落盘.
type Store struct {
	mu      sync.Mutex
	dataDir string
	lineTag string
	files   map[string]*openFileEntry
}

// NewStore 初始化 JSONL 存储实例并确保线路输出目录存在.
// dataDir 为数据根目录, lineTag 为线路标识 (如 net_biz / net_home).
func NewStore(dataDir, lineTag string) (*Store, error) {
	lineDir := filepath.Join(dataDir, lineTag)
	if err := os.MkdirAll(lineDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create storage directory %s: %w", lineDir, err)
	}
	return &Store{
		dataDir: dataDir,
		lineTag: lineTag,
		files:   make(map[string]*openFileEntry),
	}, nil
}

// WriteRecord 将单条信封记录以单行 JSON 追加写入对应 UTC 日期文件, 并立即 Sync 刷盘.
func (s *Store) WriteRecord(rec Record) error {
	if rec.Timestamp == 0 {
		rec.Timestamp = time.Now().UTC().Unix()
	}
	if rec.LineTag == "" {
		rec.LineTag = s.lineTag
	}
	if len(rec.Payload) == 0 {
		rec.Payload = json.RawMessage("{}")
	}

	raw, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("failed to marshal record: %w", err)
	}
	raw = append(raw, '\n')

	dateStr := time.Unix(rec.Timestamp, 0).UTC().Format("2006-01-02")

	s.mu.Lock()
	defer s.mu.Unlock()

	f, err := s.getOrRotateFileLocked(rec.ProbeType, dateStr)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		return fmt.Errorf("failed to write JSONL record: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("failed to sync JSONL file: %w", err)
	}
	return nil
}

// WritePayload 构造标准信封并将结构化 payload 序列化后落盘.
// probeType 为探测类型, success 表示探测是否成功, errMsg 为失败原因.
func (s *Store) WritePayload(targetName, targetRegion, probeType string, success bool, errMsg string, payload any) error {
	var rawPayload json.RawMessage
	if payload == nil {
		rawPayload = json.RawMessage("{}")
	} else {
		b, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("failed to marshal payload for %s: %w", probeType, err)
		}
		rawPayload = b
	}

	return s.WriteRecord(Record{
		Timestamp:    time.Now().UTC().Unix(),
		LineTag:      s.lineTag,
		TargetName:   targetName,
		TargetRegion: targetRegion,
		ProbeType:    probeType,
		Success:      success,
		Error:        errMsg,
		Payload:      rawPayload,
	})
}

// getOrRotateFileLocked 按探测类型和 UTC 日期获取或轮转打开 JSONL 文件句柄, 调用前需持有 s.mu.
func (s *Store) getOrRotateFileLocked(probeType, dateStr string) (*os.File, error) {
	if probeType == "" {
		probeType = "unknown"
	}
	if entry, ok := s.files[probeType]; ok {
		if entry.date == dateStr && entry.file != nil {
			return entry.file, nil
		}
		if entry.file != nil {
			_ = entry.file.Sync()
			_ = entry.file.Close()
		}
	}

	filePath := filepath.Join(s.dataDir, s.lineTag, fmt.Sprintf("%s_%s.jsonl", probeType, dateStr))
	f, err := os.OpenFile(filePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return nil, fmt.Errorf("failed to open JSONL file %s: %w", filePath, err)
	}
	s.files[probeType] = &openFileEntry{
		date: dateStr,
		file: f,
	}
	return f, nil
}

// Close 刷盘并关闭所有已打开的 JSONL 文件句柄.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	var firstErr error
	for key, entry := range s.files {
		if entry.file != nil {
			if err := entry.file.Sync(); err != nil && firstErr == nil {
				firstErr = err
			}
			if err := entry.file.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		delete(s.files, key)
	}
	return firstErr
}

// ReadRecordsFromDir 扫描指定目录下所有 .jsonl 探测数据文件并解析为按时间戳升序排列的记录切片.
// dir 为单条线路的数据目录 (例如 ./data/net_biz).
func ReadRecordsFromDir(dir string) ([]Record, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("failed to access data directory %s: %w", dir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("path %s is not a directory", dir)
	}

	var files []string
	err = filepath.WalkDir(dir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() && strings.HasSuffix(strings.ToLower(d.Name()), ".jsonl") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to scan JSONL files in %s: %w", dir, err)
	}
	sort.Strings(files)

	var records []Record
	for _, filePath := range files {
		fileRecords, readErr := readRecordsFromFile(filePath)
		if readErr != nil {
			return nil, readErr
		}
		records = append(records, fileRecords...)
	}

	sort.SliceStable(records, func(i, j int) bool {
		return records[i].Timestamp < records[j].Timestamp
	})
	return records, nil
}

// readRecordsFromFile 逐行解析单个 JSONL 文件, 遇到损坏行时跳过并记录告警日志.
func readRecordsFromFile(filePath string) ([]Record, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to open JSONL file %s: %w", filePath, err)
	}
	defer f.Close()

	var records []Record
	scanner := bufio.NewScanner(f)
	// 允许单行最大 4MB, 兼容包含较多路由跳数或明细数据的记录.
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var rec Record
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			postLog.Warningf("storage", "skipping malformed JSONL line %s:%d: %v", filePath, lineNum, err)
			continue
		}
		records = append(records, rec)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("failed to read JSONL file %s: %w", filePath, err)
	}
	return records, nil
}

// 本文件包含 JSONL 按天轮转写入, 刷盘与目录批量读取的单元测试.
package storage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"linebench/internal/global"
)

// TestStoreWriteRotateAndRead 验证按 UTC 日期切分文件写入以及目录批量读取排序.
func TestStoreWriteRotateAndRead(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir, "net_biz")
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer store.Close()

	day1 := time.Date(2026, 12, 29, 23, 59, 0, 0, time.UTC).Unix()
	day2 := time.Date(2026, 12, 30, 0, 1, 0, 0, time.UTC).Unix()

	if err := store.WriteRecord(Record{
		Timestamp:    day2,
		TargetName:   "jp-01",
		TargetRegion: "JP",
		ProbeType:    global.ProbeTypeLatency,
		Success:      true,
		Payload:      json.RawMessage(`{"avgMs":42.5}`),
	}); err != nil {
		t.Fatalf("WriteRecord day2 failed: %v", err)
	}
	if err := store.WriteRecord(Record{
		Timestamp:    day1,
		TargetName:   "jp-01",
		TargetRegion: "JP",
		ProbeType:    global.ProbeTypeLatency,
		Success:      true,
		Payload:      json.RawMessage(`{"avgMs":40.1}`),
	}); err != nil {
		t.Fatalf("WriteRecord day1 failed: %v", err)
	}

	if err := store.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	file1 := filepath.Join(dataDir, "net_biz", "latency_2026-12-29.jsonl")
	file2 := filepath.Join(dataDir, "net_biz", "latency_2026-12-30.jsonl")
	for _, f := range []string{file1, file2} {
		if _, err := os.Stat(f); err != nil {
			t.Fatalf("expected file %s to exist: %v", f, err)
		}
	}

	records, err := ReadRecordsFromDir(filepath.Join(dataDir, "net_biz"))
	if err != nil {
		t.Fatalf("ReadRecordsFromDir failed: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 records, got %d", len(records))
	}
	if records[0].Timestamp != day1 || records[1].Timestamp != day2 {
		t.Fatalf("expected records sorted ascending by timestamp, got %d then %d", records[0].Timestamp, records[1].Timestamp)
	}
}

// TestReadSkipsMalformedLine 验证读取 JSONL 时能够跳过损坏行并保留有效数据.
func TestReadSkipsMalformedLine(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "latency_2026-12-29.jsonl")
	content := "{\"timestamp\":100,\"lineTag\":\"net_home\",\"probeType\":\"latency\",\"success\":true,\"payload\":{}}\n" +
		"{broken json line\n" +
		"{\"timestamp\":200,\"lineTag\":\"net_home\",\"probeType\":\"latency\",\"success\":false,\"error\":\"timeout\",\"payload\":{}}\n"
	if err := os.WriteFile(filePath, []byte(content), 0644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	records, err := ReadRecordsFromDir(dir)
	if err != nil {
		t.Fatalf("ReadRecordsFromDir failed: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 valid records, got %d", len(records))
	}
}

// 本文件包含调度器优先级队列, 去重防雪崩与错峰时间对齐的单元测试.
package scheduler

import (
	"context"
	"sync"
	"testing"
	"time"

	"linebench/internal/config"
)

// TestPriorityQueueOrderAndDedup 验证任务按轻量优先出队且重复任务会被去重.
func TestPriorityQueueOrderAndDedup(t *testing.T) {
	q := newPriorityQueue()

	if !q.Enqueue(TaskBandwidth) {
		t.Fatal("expected first bandwidth enqueue to succeed")
	}
	if q.Enqueue(TaskBandwidth) {
		t.Fatal("expected duplicate bandwidth enqueue to be skipped")
	}
	if !q.Enqueue(TaskIPCheck) || !q.Enqueue(TaskRoute) || !q.Enqueue(TaskLatency) {
		t.Fatal("expected distinct task enqueues to succeed")
	}

	wantOrder := []TaskType{TaskLatency, TaskRoute, TaskIPCheck, TaskBandwidth}
	for _, want := range wantOrder {
		got, ok := q.PopNext()
		if !ok || got != want {
			t.Fatalf("expected task %v, got %v (ok=%v)", want, got, ok)
		}
	}
	if _, ok := q.PopNext(); ok {
		t.Fatal("expected queue to be empty")
	}
}

// TestNextAlignedTime 验证整点加偏移的错峰对齐计算 (60 分钟与 120 分钟周期).
func TestNextAlignedTime(t *testing.T) {
	base := time.Date(2026, 12, 29, 10, 15, 0, 0, time.UTC)

	gotBiz60 := NextAlignedTime(base, 60, 0)
	wantBiz60 := time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC)
	if !gotBiz60.Equal(wantBiz60) {
		t.Fatalf("60m offset 0: got %v, want %v", gotBiz60, wantBiz60)
	}

	gotHome60 := NextAlignedTime(base, 60, 30)
	wantHome60 := time.Date(2026, 12, 29, 10, 30, 0, 0, time.UTC)
	if !gotHome60.Equal(wantHome60) {
		t.Fatalf("60m offset 30: got %v, want %v", gotHome60, wantHome60)
	}

	afterHalf := time.Date(2026, 12, 29, 10, 35, 0, 0, time.UTC)
	gotHomeNext := NextAlignedTime(afterHalf, 60, 30)
	wantHomeNext := time.Date(2026, 12, 29, 11, 30, 0, 0, time.UTC)
	if !gotHomeNext.Equal(wantHomeNext) {
		t.Fatalf("60m offset 30 after :35: got %v, want %v", gotHomeNext, wantHomeNext)
	}

	gotBiz120 := NextAlignedTime(base, 120, 0)
	wantBiz120 := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	if !gotBiz120.Equal(wantBiz120) {
		t.Fatalf("120m offset 0: got %v, want %v", gotBiz120, wantBiz120)
	}

	gotHome120 := NextAlignedTime(base, 120, 30)
	wantHome120 := time.Date(2026, 12, 29, 10, 30, 0, 0, time.UTC)
	if !gotHome120.Equal(wantHome120) {
		t.Fatalf("120m offset 30: got %v, want %v", gotHome120, wantHome120)
	}
}

// TestSchedulerSerialExecution 验证单 Worker 协程严格串行执行所有初始任务并在退出信号下正常结束.
func TestSchedulerSerialExecution(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.LineTag = "net_test"
	cfg.ContractDownMbps = 100
	cfg.ContractUpMbps = 100
	cfg.Schedule = config.Schedule{
		LatencyIntervalMin: 60,
		RouteIntervalMin:   60,
		IPCheckIntervalMin: 60,
	}
	cfg.Targets = []config.Target{{Name: "t1", Region: "JP", Host: "1.1.1.1", TCPPort: 443}}

	sched := New(cfg, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	var executed []TaskType
	running := 0
	maxConcurrent := 0

	sched.execTaskCustom = func(_ context.Context, task TaskType) {
		mu.Lock()
		running++
		if running > maxConcurrent {
			maxConcurrent = running
		}
		executed = append(executed, task)
		doneAll := len(executed) == 3
		mu.Unlock()

		time.Sleep(15 * time.Millisecond)

		mu.Lock()
		running--
		mu.Unlock()

		if doneAll {
			cancel()
		}
	}

	sched.Run(ctx)

	if maxConcurrent != 1 {
		t.Fatalf("expected strictly serial execution (maxConcurrent=1), got %d", maxConcurrent)
	}
	if len(executed) != 3 {
		t.Fatalf("expected 3 initial tasks executed, got %d", len(executed))
	}
	if executed[0] != TaskLatency || executed[1] != TaskRoute || executed[2] != TaskIPCheck {
		t.Fatalf("unexpected execution order: %v", executed)
	}
}

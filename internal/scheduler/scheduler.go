// 本文件实现单协程串行防干扰调度器, 负责任务优先级排序, 重复积压去重, 带宽错峰对齐与优雅退出.
package scheduler

import (
	"context"
	"sync"
	"time"

	"linebench/internal/config"
	"linebench/internal/global"
	"linebench/internal/postLog"
	"linebench/internal/probe"
	"linebench/internal/storage"
)

// TaskType 表示调度器管理的四类探测任务.
type TaskType int

const (
	TaskLatency   TaskType = global.TaskPriorityLatency
	TaskRoute     TaskType = global.TaskPriorityRoute
	TaskIPCheck   TaskType = global.TaskPriorityIPCheck
	TaskBandwidth TaskType = global.TaskPriorityBandwidth
	taskTypeCount = 4
)

// String 返回任务类型对应的英文名称.
func (t TaskType) String() string {
	switch t {
	case TaskLatency:
		return global.ProbeTypeLatency
	case TaskRoute:
		return global.ProbeTypeRoute
	case TaskIPCheck:
		return "ip_check"
	case TaskBandwidth:
		return global.ProbeTypeBandwidth
	default:
		return "unknown"
	}
}

// priorityQueue 实现带按类型去重的轻量优先单执行队列.
type priorityQueue struct {
	mu      sync.Mutex
	pending [taskTypeCount]bool
	notify  chan struct{}
}

// newPriorityQueue 创建带通知通道的优先级去重队列.
func newPriorityQueue() *priorityQueue {
	return &priorityQueue{
		notify: make(chan struct{}, 1),
	}
}

// Enqueue 将任务加入待执行队列, 若同类型任务已在等待则跳过并返回 false 防止积压雪崩.
func (q *priorityQueue) Enqueue(t TaskType) bool {
	if t < 0 || t >= taskTypeCount {
		return false
	}
	q.mu.Lock()
	if q.pending[t] {
		q.mu.Unlock()
		return false
	}
	q.pending[t] = true
	q.mu.Unlock()

	select {
	case q.notify <- struct{}{}:
	default:
	}
	return true
}

// PopNext 按轻量优先顺序 (latency -> route -> ip_check -> bandwidth) 取出下一个待执行任务.
func (q *priorityQueue) PopNext() (TaskType, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()

	for i := TaskType(0); i < taskTypeCount; i++ {
		if q.pending[i] {
			q.pending[i] = false
			return i, true
		}
	}
	return 0, false
}

// Scheduler 串联配置, 探测引擎与存储模块, 以单 Worker 协程驱动全生命周期采集.
type Scheduler struct {
	cfg            *config.Config
	store          *storage.Store
	queue          *priorityQueue
	lastRouteHash  map[string]string
	lastPublicIP   string
	execTaskCustom func(ctx context.Context, t TaskType) // 供单元测试注入自定义任务执行函数
}

// New 创建调度器实例.
func New(cfg *config.Config, store *storage.Store) *Scheduler {
	return &Scheduler{
		cfg:           cfg,
		store:         store,
		queue:         newPriorityQueue(),
		lastRouteHash: make(map[string]string),
	}
}

// Run 启动调度器并阻塞运行直至 ctx 被取消, 退出前等待当前任务终止并确保数据落盘.
func (s *Scheduler) Run(ctx context.Context) {
	postLog.Infof("scheduler", "starting scheduler for lineTag=%s with %d targets", s.cfg.LineTag, len(s.cfg.Targets))

	// 启动时采集一次系统环境基线快照.
	if s.execTaskCustom == nil {
		s.collectAndSaveEnvSnapshot(ctx)
	}

	// 启动定时器协程, 仅负责向单执行队列投递任务请求.
	var timerWG sync.WaitGroup
	if s.cfg.Schedule.LatencyIntervalMin > 0 {
		s.enqueueTask(TaskLatency)
		timerWG.Add(1)
		go s.runIntervalTimer(ctx, &timerWG, TaskLatency, time.Duration(s.cfg.Schedule.LatencyIntervalMin)*time.Minute)
	}
	if s.cfg.Schedule.RouteIntervalMin > 0 {
		s.enqueueTask(TaskRoute)
		timerWG.Add(1)
		go s.runIntervalTimer(ctx, &timerWG, TaskRoute, time.Duration(s.cfg.Schedule.RouteIntervalMin)*time.Minute)
	}
	if s.cfg.Schedule.IPCheckIntervalMin > 0 {
		if s.lastPublicIP == "" {
			s.enqueueTask(TaskIPCheck)
		}
		timerWG.Add(1)
		go s.runIntervalTimer(ctx, &timerWG, TaskIPCheck, time.Duration(s.cfg.Schedule.IPCheckIntervalMin)*time.Minute)
	}
	if s.cfg.Schedule.BandwidthIntervalMin > 0 && s.cfg.HasBandwidthTarget() {
		timerWG.Add(1)
		go s.runAlignedBandwidthTimer(ctx, &timerWG, s.cfg.Schedule.BandwidthIntervalMin, s.cfg.Schedule.BandwidthOffsetMin)
	}

	// 单 Worker 主循环: 严格串行执行队列中的任务.
	s.workerLoop(ctx)

	timerWG.Wait()
	postLog.Info("scheduler", "scheduler stopped cleanly")
}

// enqueueTask 投递任务并在发生重复积压时输出告警日志.
func (s *Scheduler) enqueueTask(t TaskType) {
	if !s.queue.Enqueue(t) {
		postLog.Warningf("scheduler", "skipping duplicate pending task: %s", t.String())
	}
}

// runIntervalTimer 按固定周期向队列投递探测任务.
func (s *Scheduler) runIntervalTimer(ctx context.Context, wg *sync.WaitGroup, t TaskType, interval time.Duration) {
	defer wg.Done()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.enqueueTask(t)
		}
	}
}

// runAlignedBandwidthTimer 按整点 + offsetMinutes 对齐触发带宽压测, 实现双端错峰调度.
func (s *Scheduler) runAlignedBandwidthTimer(ctx context.Context, wg *sync.WaitGroup, intervalMin, offsetMin int) {
	defer wg.Done()

	for {
		now := time.Now().UTC()
		nextRun := NextAlignedTime(now, intervalMin, offsetMin)
		waitDur := nextRun.Sub(now)
		postLog.Infof("scheduler", "next staggered bandwidth probe scheduled at %s UTC (in %s)",
			nextRun.Format(time.RFC3339), waitDur.Round(time.Second))

		timer := time.NewTimer(waitDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			s.enqueueTask(TaskBandwidth)
		}
	}
}

// NextAlignedTime 计算以 UTC 零点 + offsetMin 为锚点, 步长为 intervalMin 分钟的下一个严格晚于 now 的触发时刻.
func NextAlignedTime(now time.Time, intervalMin, offsetMin int) time.Time {
	nowUTC := now.UTC()
	step := time.Duration(intervalMin) * time.Minute
	offset := time.Duration(offsetMin) * time.Minute

	dayStart := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day(), 0, 0, 0, 0, time.UTC)
	anchor := dayStart.Add(offset)
	if !anchor.After(nowUTC) {
		elapsed := nowUTC.Sub(anchor)
		steps := elapsed/step + 1
		anchor = anchor.Add(steps * step)
	}
	return anchor
}

// workerLoop 单协程串行消费优先级队列中的探测任务.
func (s *Scheduler) workerLoop(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		task, ok := s.queue.PopNext()
		if ok {
			s.executeTask(ctx, task)
			continue
		}

		select {
		case <-ctx.Done():
			return
		case <-s.queue.notify:
		}
	}
}

// executeTask 分发并执行单个探测任务.
func (s *Scheduler) executeTask(ctx context.Context, t TaskType) {
	if s.execTaskCustom != nil {
		s.execTaskCustom(ctx, t)
		return
	}

	start := time.Now()
	postLog.Infof("scheduler", "starting task: %s", t.String())

	switch t {
	case TaskLatency:
		s.runLatencyTask(ctx)
	case TaskRoute:
		s.runRouteTask(ctx)
	case TaskIPCheck:
		s.runIPCheckTask(ctx)
	case TaskBandwidth:
		s.runBandwidthTask(ctx)
	}

	postLog.Infof("scheduler", "finished task: %s (elapsed=%s)", t.String(), time.Since(start).Round(time.Millisecond))
}

// collectAndSaveEnvSnapshot 采集启动环境基线并写入存储, 同时初始化公网 IP 记录.
func (s *Scheduler) collectAndSaveEnvSnapshot(ctx context.Context) {
	snap := probe.CollectEnvSnapshot(ctx, s.cfg)
	postLog.Infof("scheduler", "env snapshot: host=%s kernel=%s tcp_cc=%s iface=%s mtu=%d public_ip=%s",
		snap.Hostname, snap.KernelVersion, snap.TCPCongestionControl, snap.SourceInterface, snap.InterfaceMTU, snap.PublicIP)

	if err := s.store.WritePayload("local", "LOCAL", global.ProbeTypeEnvSnapshot, true, "", snap); err != nil {
		postLog.Errorf("scheduler", "failed to write env_snapshot: %v", err)
	}

	if snap.PublicIP != "" && s.cfg.Schedule.IPCheckIntervalMin > 0 {
		s.lastPublicIP = snap.PublicIP
		payload := probe.IPChangePayload{
			PreviousIP: "",
			CurrentIP:  snap.PublicIP,
			IsInitial:  true,
		}
		if err := s.store.WritePayload("local", "LOCAL", global.ProbeTypeIPChange, true, "", payload); err != nil {
			postLog.Errorf("scheduler", "failed to write initial ip_change: %v", err)
		}
	}
}

// runLatencyTask 依次对全部目标执行延迟与丢包探测并落盘.
func (s *Scheduler) runLatencyTask(ctx context.Context) {
	for _, target := range s.cfg.Targets {
		if ctx.Err() != nil {
			return
		}
		payload, ok, errMsg := probe.RunLatency(ctx, target, s.cfg.ProbeOptions, s.cfg.SourceIP, s.cfg.SourceInterface)
		if !ok {
			postLog.Warningf("probe", "latency probe failed for %s: %s", target.Name, errMsg)
		} else if errMsg != "" {
			postLog.Warningf("probe", "latency probe partial error for %s: %s", target.Name, errMsg)
		}
		if err := s.store.WritePayload(target.Name, target.Region, global.ProbeTypeLatency, ok, errMsg, payload); err != nil {
			postLog.Errorf("storage", "failed to write latency record for %s: %v", target.Name, err)
		}
	}
}

// runRouteTask 依次对全部目标执行路由追踪, 维护上次路径哈希并落盘.
func (s *Scheduler) runRouteTask(ctx context.Context) {
	for _, target := range s.cfg.Targets {
		if ctx.Err() != nil {
			return
		}
		prevHash := s.lastRouteHash[target.Name]
		payload, err := probe.RunRoute(ctx, s.cfg.ProbeOptions.RouteTool, target.Host, s.cfg.ProbeOptions.MTRCount, s.cfg.SourceIP, s.cfg.SourceInterface, prevHash)
		if err != nil {
			postLog.Warningf("probe", "route probe failed for %s: %v", target.Name, err)
			if writeErr := s.store.WritePayload(target.Name, target.Region, global.ProbeTypeRoute, false, err.Error(), nil); writeErr != nil {
				postLog.Errorf("storage", "failed to write failed route record for %s: %v", target.Name, writeErr)
			}
			continue
		}
		if payload.RouteHash != "" {
			s.lastRouteHash[target.Name] = payload.RouteHash
		}
		if payload.RouteChanged {
			postLog.Infof("probe", "route changed for %s: %s -> %s", target.Name, prevHash, payload.RouteHash)
		}
		if writeErr := s.store.WritePayload(target.Name, target.Region, global.ProbeTypeRoute, true, "", payload); writeErr != nil {
			postLog.Errorf("storage", "failed to write route record for %s: %v", target.Name, writeErr)
		}
	}
}

// runIPCheckTask 检查当前公网出口 IP, 仅在首次获取或发生变更时落盘记录.
func (s *Scheduler) runIPCheckTask(ctx context.Context) {
	ip, err := probe.FetchPublicIP(ctx, s.cfg.IPEchoURL, s.cfg.SourceIP, s.cfg.SourceInterface)
	if err != nil {
		postLog.Warningf("probe", "public IP check failed: %v", err)
		return
	}
	if s.lastPublicIP == "" {
		s.lastPublicIP = ip
		payload := probe.IPChangePayload{PreviousIP: "", CurrentIP: ip, IsInitial: true}
		postLog.Infof("probe", "initial public IP detected: %s", ip)
		if writeErr := s.store.WritePayload("local", "LOCAL", global.ProbeTypeIPChange, true, "", payload); writeErr != nil {
			postLog.Errorf("storage", "failed to write initial ip_change record: %v", writeErr)
		}
		return
	}
	if ip != s.lastPublicIP {
		prev := s.lastPublicIP
		s.lastPublicIP = ip
		payload := probe.IPChangePayload{PreviousIP: prev, CurrentIP: ip, IsInitial: false}
		postLog.Warningf("probe", "public IP changed: %s -> %s", prev, ip)
		if writeErr := s.store.WritePayload("local", "LOCAL", global.ProbeTypeIPChange, true, "", payload); writeErr != nil {
			postLog.Errorf("storage", "failed to write ip_change record: %v", writeErr)
		}
	}
}

// runBandwidthTask 依次对启用带宽压测的目标执行 iperf3 压测套件并落盘.
func (s *Scheduler) runBandwidthTask(ctx context.Context) {
	for _, target := range s.cfg.Targets {
		if ctx.Err() != nil {
			return
		}
		if !target.BandwidthEnabled() {
			continue
		}
		payload, ok, errMsg := probe.RunBandwidthSuite(ctx, target, s.cfg.ProbeOptions, s.cfg.SourceIP, s.cfg.SourceInterface)
		if !ok {
			postLog.Warningf("probe", "bandwidth probe failed for %s: %s", target.Name, errMsg)
		} else if errMsg != "" {
			postLog.Warningf("probe", "bandwidth probe partial error for %s: %s", target.Name, errMsg)
		}
		if err := s.store.WritePayload(target.Name, target.Region, global.ProbeTypeBandwidth, ok, errMsg, payload); err != nil {
			postLog.Errorf("storage", "failed to write bandwidth record for %s: %v", target.Name, err)
		}
	}
}

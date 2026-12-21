package workqueue

import (
	"sync/atomic"
	"time"
)

// MetricsRecorder 内置指标记录器，实现队列族全部回调接口，可直接传给 WithCallback。
// 热路径仅原子累加，单个实例可服务多个队列做聚合统计。
type MetricsRecorder struct {
	adds            atomic.Int64
	gets            atomic.Int64
	dones           atomic.Int64
	retries         atomic.Int64
	retryExhausteds atomic.Int64
	pullErrors      atomic.Int64
	scheduleErrors  atomic.Int64
	coalesces       atomic.Int64
	parks           atomic.Int64
	unparks         atomic.Int64
	batches         atomic.Int64
	discards        atomic.Int64
}

// NewMetricsRecorder 创建指标记录器。
func NewMetricsRecorder() *MetricsRecorder {
	return &MetricsRecorder{}
}

// 编译期断言：MetricsRecorder 满足队列族全部回调接口。
var (
	_ QueueCallback             = (*MetricsRecorder)(nil)
	_ DelayingQueueCallback     = (*MetricsRecorder)(nil)
	_ TimerQueueCallback        = (*MetricsRecorder)(nil)
	_ PriorityQueueCallback     = (*MetricsRecorder)(nil)
	_ RateLimitingQueueCallback = (*MetricsRecorder)(nil)
	_ RetryQueueCallback        = (*MetricsRecorder)(nil)
	_ DeadLetterQueueCallback   = (*MetricsRecorder)(nil)
	_ LeasedQueueCallback       = (*MetricsRecorder)(nil)
	_ CoalescingQueueCallback   = (*MetricsRecorder)(nil)
	_ ParkingLotQueueCallback   = (*MetricsRecorder)(nil)
	_ BatchingQueueCallback     = (*MetricsRecorder)(nil)
)

// MetricsSnapshot 累计计数的只读快照。
type MetricsSnapshot struct {
	// Adds 累计 OnPut 事件数。
	Adds int64

	// Gets 累计 OnGet 事件数。
	Gets int64

	// Dones 累计 OnDone 事件数。幂等模式经簿记校验，非幂等模式为 best-effort。
	Dones int64

	// Retries 累计 OnRetry 事件数。
	Retries int64

	// RetryExhausteds 累计 OnRetryExhausted 事件数。
	RetryExhausteds int64

	// PullErrors 累计 OnPullError 事件数。
	PullErrors int64

	// ScheduleErrors 累计 OnScheduleError 事件数。
	ScheduleErrors int64

	// Coalesces 累计 OnCoalesce 事件数。
	Coalesces int64

	// Parks 累计 OnPark 事件数。
	Parks int64

	// Unparks 累计 OnUnpark 事件数，UnparkAll 逐元素计数。
	Unparks int64

	// Batches 累计 OnBatch 事件数，含 size/timeout/flush/drain 全部触发源。
	Batches int64

	// Discards 累计 OnDiscard 事件数。
	Discards int64

	// Unfinished 已 Get 未 Done 的在途数量（Gets - Dones）。
	// 幂等模式为真实在途；非幂等模式为 best-effort。Park 不触发 OnDone，停放元素仍计入。
	// BatchingQueue 场景 Adds 按元素计、Gets/Dones 按批计，不可跨粒度混算。
	Unfinished int64
}

// Snapshot 返回累计计数只读快照，仅原子读。
func (r *MetricsRecorder) Snapshot() MetricsSnapshot {
	gets := r.gets.Load()
	dones := r.dones.Load()

	return MetricsSnapshot{
		Adds:            r.adds.Load(),
		Gets:            gets,
		Dones:           dones,
		Retries:         r.retries.Load(),
		RetryExhausteds: r.retryExhausteds.Load(),
		PullErrors:      r.pullErrors.Load(),
		ScheduleErrors:  r.scheduleErrors.Load(),
		Coalesces:       r.coalesces.Load(),
		Parks:           r.parks.Load(),
		Unparks:         r.unparks.Load(),
		Batches:         r.batches.Load(),
		Discards:        r.discards.Load(),
		Unfinished:      gets - dones,
	}
}

// OnPut 累计一次入队事件。
func (r *MetricsRecorder) OnPut(any) { r.adds.Add(1) }

// OnGet 累计一次消费事件。
func (r *MetricsRecorder) OnGet(any) { r.gets.Add(1) }

// OnDone 累计完成事件。幂等模式经簿记校验，非幂等模式调用即计数。
func (r *MetricsRecorder) OnDone(any) { r.dones.Add(1) }

// OnDelay 延迟入队回调，入队计数由 OnPut 负责。
func (r *MetricsRecorder) OnDelay(any, int64) {}

// OnPullError 累计一次延迟搬运失败事件。
func (r *MetricsRecorder) OnPullError(any, error) { r.pullErrors.Add(1) }

// OnSchedule 定时调度回调，入队计数由 OnPut 负责。
func (r *MetricsRecorder) OnSchedule(any, int64) {}

// OnScheduleError 累计一次定时调度失败事件。
func (r *MetricsRecorder) OnScheduleError(any, error) { r.scheduleErrors.Add(1) }

// OnPriority 优先级入队事件，空实现。
func (r *MetricsRecorder) OnPriority(any, int64) {}

// OnLimited 限流入队事件，空实现。
func (r *MetricsRecorder) OnLimited(any) {}

// OnRetry 累计一次重试事件。
func (r *MetricsRecorder) OnRetry(any, int, time.Duration, error) { r.retries.Add(1) }

// OnRetryExhausted 累计一次重试耗尽事件。
func (r *MetricsRecorder) OnRetryExhausted(any, int, error) { r.retryExhausteds.Add(1) }

// OnForget forget 事件，不计入指标。
func (r *MetricsRecorder) OnForget(any) {}

// OnDead 死信入队事件，空实现。
func (r *MetricsRecorder) OnDead(*DeadLetter) {}

// OnAckDead 死信确认事件，空实现。
func (r *MetricsRecorder) OnAckDead(*DeadLetter) {}

// OnRequeueDead 死信重入队事件，空实现。
func (r *MetricsRecorder) OnRequeueDead(*DeadLetter, Queue) {}

// OnNack 租约 nack 事件，空实现。
func (r *MetricsRecorder) OnNack(any, error) {}

// OnCoalesce 累计同 key Put 折叠事件。
func (r *MetricsRecorder) OnCoalesce(any, any) { r.coalesces.Add(1) }

// OnPark 累计元素停放事件。
func (r *MetricsRecorder) OnPark(any) { r.parks.Add(1) }

// OnUnpark 累计停放元素搬回事件，UnparkAll 逐元素计数。
func (r *MetricsRecorder) OnUnpark(any) { r.unparks.Add(1) }

// OnBatch 累计批投递事件，合并 size/timeout/flush/drain 触发源。
func (r *MetricsRecorder) OnBatch([]any, string) { r.batches.Add(1) }

// OnDiscard 累计立即关停丢弃 pending 缓冲事件。
func (r *MetricsRecorder) OnDiscard([]any) { r.discards.Add(1) }

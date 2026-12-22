package workqueue

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TestMetricsRecorder_Counting 验证各回调方法计数映射正确。
func TestMetricsRecorder_Counting(t *testing.T) {
	rec := NewMetricsRecorder()

	rec.OnPut("v1")
	rec.OnPut("v2")
	rec.OnGet("v1")
	rec.OnDone("v1")
	rec.OnRetry("v1", 1, time.Second, errors.New("transient"))
	rec.OnRetryExhausted("v1", 2, errors.New("fatal"))
	rec.OnPullError("v1", errors.New("pull failed"))
	rec.OnScheduleError("v1", errors.New("schedule failed"))
	// 空实现方法不影响计数。
	rec.OnDelay("v1", 100)
	rec.OnPriority("v1", 7)
	rec.OnLimited("v1")
	rec.OnForget("v1")
	rec.OnDead(&DeadLetter{})
	rec.OnAckDead(&DeadLetter{})
	rec.OnRequeueDead(&DeadLetter{}, nil)
	rec.OnNack("v1", errors.New("nack"))
	rec.OnSchedule("v1", time.Now().UnixMilli())
	rec.OnCoalesce("old", "new")
	rec.OnPark("v1")
	rec.OnUnpark("v1")
	rec.OnBatch([]any{"v1", "v2"}, "size")
	rec.OnDiscard([]any{"v3"})

	s := rec.Snapshot()
	assert.EqualValues(t, 2, s.Adds)
	assert.EqualValues(t, 1, s.Gets)
	assert.EqualValues(t, 1, s.Dones)
	assert.EqualValues(t, 1, s.Retries)
	assert.EqualValues(t, 1, s.RetryExhausteds)
	assert.EqualValues(t, 1, s.PullErrors)
	assert.EqualValues(t, 1, s.ScheduleErrors)
	assert.EqualValues(t, 1, s.Coalesces)
	assert.EqualValues(t, 1, s.Parks)
	assert.EqualValues(t, 1, s.Unparks)
	assert.EqualValues(t, 1, s.Batches)
	assert.EqualValues(t, 1, s.Discards)
	assert.EqualValues(t, 0, s.Unfinished, "Unfinished must equal Gets-Dones")

	// Get 不再 Done，Unfinished 增长。
	rec.OnGet("v2")
	s = rec.Snapshot()
	assert.EqualValues(t, 2, s.Gets)
	assert.EqualValues(t, 1, s.Unfinished)
}

// TestMetricsRecorder_HotPath_ZeroAlloc 热路径零分配验证。
func TestMetricsRecorder_HotPath_ZeroAlloc(t *testing.T) {
	rec := NewMetricsRecorder()

	var value any = "value"
	reason := errors.New("boom")

	assert.Zero(t, testing.AllocsPerRun(1000, func() { rec.OnPut(value) }), "OnPut must be zero-alloc")
	assert.Zero(t, testing.AllocsPerRun(1000, func() { rec.OnGet(value) }), "OnGet must be zero-alloc")
	assert.Zero(t, testing.AllocsPerRun(1000, func() { rec.OnDone(value) }), "OnDone must be zero-alloc")
	assert.Zero(t, testing.AllocsPerRun(1000, func() { rec.OnRetry(value, 3, time.Millisecond, reason) }), "OnRetry must be zero-alloc")
	assert.Zero(t, testing.AllocsPerRun(1000, func() { rec.OnRetryExhausted(value, 3, reason) }), "OnRetryExhausted must be zero-alloc")
	assert.Zero(t, testing.AllocsPerRun(1000, func() { rec.OnPullError(value, reason) }), "OnPullError must be zero-alloc")
	assert.Zero(t, testing.AllocsPerRun(1000, func() { rec.OnScheduleError(value, reason) }), "OnScheduleError must be zero-alloc")
	assert.Zero(t, testing.AllocsPerRun(1000, func() { rec.OnCoalesce(value, value) }), "OnCoalesce must be zero-alloc")
	assert.Zero(t, testing.AllocsPerRun(1000, func() { rec.OnPark(value) }), "OnPark must be zero-alloc")
	assert.Zero(t, testing.AllocsPerRun(1000, func() { rec.OnUnpark(value) }), "OnUnpark must be zero-alloc")
	batch := []any{value}
	assert.Zero(t, testing.AllocsPerRun(1000, func() { rec.OnBatch(batch, "size") }), "OnBatch must be zero-alloc")
	assert.Zero(t, testing.AllocsPerRun(1000, func() { rec.OnDiscard(batch) }), "OnDiscard must be zero-alloc")
	assert.Zero(t, testing.AllocsPerRun(1000, func() { rec.Snapshot() }), "Snapshot must be zero-alloc")
}

// TestMetricsRecorder_QueueIntegration 挂到幂等基础队列，计数正确。
func TestMetricsRecorder_QueueIntegration(t *testing.T) {
	rec := NewMetricsRecorder()
	q := NewQueue(NewQueueConfig().WithCallback(rec).WithValueIdempotent())
	defer q.Shutdown()

	assert.NoError(t, q.Put("task-a"))
	assert.ErrorIs(t, q.Put("task-a"), ErrElementAlreadyExist, "duplicate Put must be rejected")
	assert.NoError(t, q.Put("task-b"))

	value, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "task-a", value)
	q.Done(value)

	s := rec.Snapshot()
	assert.EqualValues(t, 2, s.Adds, "rejected duplicate Put must not be counted")
	assert.EqualValues(t, 1, s.Gets)
	assert.EqualValues(t, 1, s.Dones)
	assert.EqualValues(t, 0, s.Unfinished)
	assert.EqualValues(t, 0, s.Retries)
	assert.EqualValues(t, 0, s.RetryExhausteds)
	assert.EqualValues(t, 0, s.PullErrors)
	assert.EqualValues(t, 0, s.ScheduleErrors)
}

// TestMetricsRecorder_RetryQueueIntegration 挂到重试队列，
// 入队→消费→重试→再消费→耗尽全流程计数正确。
func TestMetricsRecorder_RetryQueueIntegration(t *testing.T) {
	rec := NewMetricsRecorder()
	config := NewRetryQueueConfig().
		WithCallback(rec).
		WithPolicy(NewExponentialRetryPolicy(0, 0, 1))
	q := NewRetryQueue(config)
	defer q.Shutdown()

	assert.NoError(t, q.Put("task"))

	value, err := q.Get()
	assert.NoError(t, err)

	assert.NoError(t, q.Retry(value, errors.New("transient")))

	var got bool
	assert.Eventually(t, func() bool {
		value, err = q.Get()
		got = err == nil
		return got
	}, 2*time.Second, 5*time.Millisecond)
	assert.True(t, got)

	err = q.Retry(value, errors.New("fatal"))
	assert.ErrorIs(t, err, ErrRetryExhausted)

	s := rec.Snapshot()
	assert.EqualValues(t, 2, s.Adds, "initial Put + delayed transport Put")
	assert.EqualValues(t, 2, s.Gets)
	assert.EqualValues(t, 1, s.Dones, "first Get is Done'd inside Retry (non-idempotent Done triggers OnDone)")
	assert.EqualValues(t, 1, s.Retries)
	assert.EqualValues(t, 1, s.RetryExhausteds)
	assert.EqualValues(t, 0, s.PullErrors)
	assert.EqualValues(t, 0, s.ScheduleErrors)
	assert.EqualValues(t, 1, s.Unfinished, "second Get never Done")
}

// TestMetricsRecorder_NonIdempotentQueueIntegration 非幂等队列 Dones 正确计数。
func TestMetricsRecorder_NonIdempotentQueueIntegration(t *testing.T) {
	rec := NewMetricsRecorder()
	q := NewQueue(NewQueueConfig().WithCallback(rec))
	defer q.Shutdown()

	assert.NoError(t, q.Put("task-a"))
	assert.NoError(t, q.Put("task-b"))

	v1, err := q.Get()
	assert.NoError(t, err)
	v2, err := q.Get()
	assert.NoError(t, err)

	q.Done(v1)

	s := rec.Snapshot()
	assert.EqualValues(t, 2, s.Adds)
	assert.EqualValues(t, 2, s.Gets)
	assert.EqualValues(t, 1, s.Dones, "non-idempotent Done must be counted")
	assert.EqualValues(t, 1, s.Unfinished, "one Get still in flight")

	q.Done(v2)

	s = rec.Snapshot()
	assert.EqualValues(t, 2, s.Dones)
	assert.EqualValues(t, 0, s.Unfinished, "all Gets Done'd")
}

// TestMetricsRecorder_CoalescingQueueIntegration 挂到合并队列，
// 折叠 Put 不计入 Adds，只计入 Coalesces。
func TestMetricsRecorder_CoalescingQueueIntegration(t *testing.T) {
	rec := NewMetricsRecorder()
	q := NewCoalescingQueue(
		NewCoalescingQueueConfig().WithKeyFunc(coalescingTestKeyFunc).WithCallback(rec))
	defer q.Shutdown()

	assert.NoError(t, q.Put("a:1"))
	assert.NoError(t, q.Put("a:2"))

	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "a:2", v)
	q.Done(v)

	s := rec.Snapshot()
	assert.EqualValues(t, 1, s.Adds, "coalesced Put must not be counted as Adds")
	assert.EqualValues(t, 1, s.Gets)
	assert.EqualValues(t, 1, s.Dones)
	assert.EqualValues(t, 1, s.Coalesces)
	assert.EqualValues(t, 0, s.Parks)
	assert.EqualValues(t, 0, s.Unparks)
	assert.EqualValues(t, 0, s.Unfinished)
}

// TestMetricsRecorder_ParkingLotQueueIntegration 挂到停车场队列，
// Park 触发 OnPark 而非 OnDone。
func TestMetricsRecorder_ParkingLotQueueIntegration(t *testing.T) {
	rec := NewMetricsRecorder()
	config := NewParkingLotQueueConfig().WithCallback(rec)
	config.WithValueIdempotent()
	q := NewParkingLotQueue(config)
	defer q.Shutdown()

	assert.NoError(t, q.Put("a"))

	v, err := q.Get()
	assert.NoError(t, err)

	assert.NoError(t, q.Park(v))
	assert.True(t, q.Unpark("a"))

	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "a", v)
	q.Done(v)

	s := rec.Snapshot()
	assert.EqualValues(t, 1, s.Adds)
	assert.EqualValues(t, 2, s.Gets)
	assert.EqualValues(t, 1, s.Dones, "Park fires OnPark, not OnDone")
	assert.EqualValues(t, 1, s.Parks)
	assert.EqualValues(t, 1, s.Unparks)
	assert.EqualValues(t, 1, s.Unfinished, "first Get's Done-equivalent is Park (no OnDone event)")
}

// TestMetricsRecorder_BatchingQueueIntegration 挂到批处理队列，
// Adds 按元素计，Batches 计成批次数，pending 丢弃计入 Discards。
func TestMetricsRecorder_BatchingQueueIntegration(t *testing.T) {
	rec := NewMetricsRecorder()
	q := NewBatchingQueue(NewBatchingQueueConfig().
		WithBatchSize(2).
		WithBatchTimeout(time.Hour).
		WithCallback(rec))

	assert.NoError(t, q.Put("a"))
	assert.NoError(t, q.Put("b"))

	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, []any{"a", "b"}, v)
	q.Done(v)

	assert.NoError(t, q.Put("c"))
	q.Shutdown()

	s := rec.Snapshot()
	assert.EqualValues(t, 3, s.Adds, "OnPut fires per element; batch delivery must not double-count")
	assert.EqualValues(t, 1, s.Gets)
	assert.EqualValues(t, 1, s.Dones)
	assert.EqualValues(t, 1, s.Batches)
	assert.EqualValues(t, 1, s.Discards)
	assert.EqualValues(t, 0, s.Unfinished)
	assert.EqualValues(t, 1, q.(interface{ DiscardedPending() int64 }).DiscardedPending())
}

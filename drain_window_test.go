package workqueue

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 钉住 P1-1：全部 Put 族路径的 drain 窗口复查覆盖。入队操作通过 fast-path 后在 drain 置位后取得锁时，必须被锁内复查拒绝或由 inTransit 协议保障投递，不得静默丢弃。

// 锁复查族通用冻结窗口流程：blocker 保持 drain 张开，持锁冻结 victim 在锁外检查与锁内复查之间，置位 draining 后放行验证拒绝。
func runDrainWindowRejectedUnderLock(t *testing.T, impl *queueImpl, isDraining func() bool, putBlocker, putVictim, drain func() error) {
	t.Helper()

	// blocker：在途项保持 drain 张开。
	require.NoError(t, putBlocker())
	blocker, err := impl.Get()
	require.NoError(t, err)

	// 持锁冻结生产者在锁外检查与锁内复查之间。
	impl.lock.Lock()

	putErr := make(chan error, 1)
	go func() { putErr <- putVictim() }()
	// 等待生产者通过锁外检查并阻塞在锁上。
	time.Sleep(100 * time.Millisecond)

	drainDone := make(chan error, 1)
	go func() { drainDone <- drain() }()
	// 等待 draining 置位，drain 窗口冻结张开。
	time.Sleep(100 * time.Millisecond)
	require.True(t, isDraining(), "drain must be in progress (blocked on the test-held lock)")

	impl.lock.Unlock()

	assert.ErrorIs(t, <-putErr, ErrQueueIsClosed,
		"put acquiring the lock inside the drain window must be rejected by the under-lock draining recheck, not silently accepted")

	impl.Done(blocker)
	assert.NoError(t, <-drainDone)

	assert.Zero(t, impl.Len())
	assert.Empty(t, impl.Values())
	assert.True(t, impl.IsClosed())
}

// 钉住 queue.go Put 两分支（幂等/非幂等）的锁内复查段。
func TestQueueImpl_Put_DrainWindow_RejectedUnderLock(t *testing.T) {
	t.Run("Idempotent", func(t *testing.T) {
		config := NewQueueConfig()
		config.WithValueIdempotent()
		q := NewQueue(config).(*queueImpl)

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		runDrainWindowRejectedUnderLock(t, q, q.IsDraining,
			func() error { return q.Put("blocker") },
			func() error { return q.Put("victim") },
			func() error { return q.ShutdownWithDrain(ctx) })
	})

	t.Run("DrainTracking", func(t *testing.T) {
		config := NewQueueConfig()
		config.WithDrainTracking()
		q := NewQueue(config).(*queueImpl)

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		runDrainWindowRejectedUnderLock(t, q, q.IsDraining,
			func() error { return q.Put("blocker") },
			func() error { return q.Put("victim") },
			func() error { return q.ShutdownWithDrain(ctx) })
	})
}

// 钉住 Done 重入队段：drain 期间 Done 必须照常重入队已接受的挂起标记并投递，不加 draining 门控。
func TestQueueImpl_Done_DrainWindow_ReenqueueStillDelivered(t *testing.T) {
	config := NewQueueConfig()
	config.WithValueIdempotent()
	q := NewQueue(config).(*queueImpl)

	require.NoError(t, q.Put("v"))
	v, err := q.Get()
	require.NoError(t, err)

	// 处理中重复 Put 同值：命中挂起标记路径。
	require.NoError(t, q.Put("v"))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	drainDone := make(chan error, 1)
	go func() { drainDone <- q.ShutdownWithDrain(ctx) }()
	time.Sleep(100 * time.Millisecond)
	require.True(t, q.IsDraining(), "drain must be blocked by the in-flight v")

	// drain 期间 Done：挂起标记必须重入队，drain 继续等待其被消费。
	q.Done(v)
	require.Equal(t, 1, q.Len(), "pending mark must be re-enqueued by Done during drain")

	got, err := q.Get()
	require.NoError(t, err)
	assert.Equal(t, "v", got)
	q.Done(got)

	assert.NoError(t, <-drainDone)
	assert.True(t, q.IsClosed())
	assert.Zero(t, q.Len())
}

// 钉住 double_ended_queue.go PutFront 两分支的锁内复查段。
func TestDoubleEndedQueueImpl_PutFront_DrainWindow_RejectedUnderLock(t *testing.T) {
	t.Run("Idempotent", func(t *testing.T) {
		config := NewQueueConfig()
		config.WithValueIdempotent()
		q := NewDoubleEndedQueue(config).(*doubleEndedQueueImpl)

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		runDrainWindowRejectedUnderLock(t, q.queueImpl, q.IsDraining,
			func() error { return q.Put("blocker") },
			func() error { return q.PutFront("victim") },
			func() error { return q.ShutdownWithDrain(ctx) })
	})

	t.Run("DrainTracking", func(t *testing.T) {
		config := NewQueueConfig()
		config.WithDrainTracking()
		q := NewDoubleEndedQueue(config).(*doubleEndedQueueImpl)

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		runDrainWindowRejectedUnderLock(t, q.queueImpl, q.IsDraining,
			func() error { return q.Put("blocker") },
			func() error { return q.PutFront("victim") },
			func() error { return q.ShutdownWithDrain(ctx) })
	})
}

// 钉住 coalescing_queue.go Put 的锁内复查段。
func TestCoalescingQueueImpl_Put_DrainWindow_RejectedUnderLock(t *testing.T) {
	config := NewCoalescingQueueConfig()
	config.WithDrainTracking()
	q := NewCoalescingQueue(config).(*coalescingQueueImpl)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	runDrainWindowRejectedUnderLock(t, q.queueImpl, q.IsDraining,
		func() error { return q.Put("blocker") },
		func() error { return q.Put("victim") },
		func() error { return q.ShutdownWithDrain(ctx) })
}

// 钉住 parking_lot_queue.go Put 幂等分支的锁内复查段；非幂等分支由 TestQueueImpl_Put_DrainWindow_RejectedUnderLock 覆盖。
func TestParkingLotQueueImpl_Put_DrainWindow_RejectedUnderLock(t *testing.T) {
	config := NewParkingLotQueueConfig()
	config.WithValueIdempotent()
	q := NewParkingLotQueue(config).(*parkingLotQueueImpl)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	runDrainWindowRejectedUnderLock(t, q.queueImpl, q.IsDraining,
		func() error { return q.Put("blocker") },
		func() error { return q.Put("victim") },
		func() error { return q.ShutdownWithDrain(ctx) })
}

// 钉住 priority_queue.go PutWithPriority 的锁内复查段：外层 draining 标记关闭窗口。
func TestPriorityQueueImpl_PutWithPriority_DrainWindow_RejectedUnderLock(t *testing.T) {
	config := NewPriorityQueueConfig()
	config.WithDrainTracking()
	q := NewPriorityQueue(config).(*priorityQueueImpl)
	inner := q.Queue.(*queueImpl)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	runDrainWindowRejectedUnderLock(t, inner, q.IsDraining,
		func() error { return q.Put("blocker") },
		func() error { return q.PutWithPriority("victim", PRIORITY_HIGH) },
		func() error { return q.ShutdownWithDrain(ctx) })
}

// 钉住 DLQ 修复：ShutdownWithDrain 必须置位内层 draining，使 PutDead 委托的 inner.Put 被锁内复查拒绝。
func TestDeadLetterQueueImpl_PutDead_DrainWindow_RejectedUnderLock(t *testing.T) {
	config := NewDeadLetterQueueConfig()
	q := NewDeadLetterQueue(config).(*deadLetterQueueImpl)
	inner := q.Queue.(*queueImpl)

	// 持内层锁冻结 PutDead 委托的 inner.Put 于锁内复查前。
	inner.lock.Lock()

	putErr := make(chan error, 1)
	go func() { putErr <- q.PutDead(&DeadLetter{Payload: "victim"}) }()
	time.Sleep(100 * time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	drainDone := make(chan error, 1)
	go func() { drainDone <- q.ShutdownWithDrain(ctx) }()
	time.Sleep(100 * time.Millisecond)
	require.True(t, q.IsDraining())
	assert.True(t, inner.draining.Load(),
		"ShutdownWithDrain must set the inner draining flag so the delegated inner.Put is rejected by its under-lock recheck")

	inner.lock.Unlock()

	assert.ErrorIs(t, <-putErr, ErrQueueIsClosed,
		"PutDead entering the inner lock inside the drain window must be rejected, not silently accepted then discarded")

	assert.NoError(t, <-drainDone)
	assert.True(t, q.IsClosed())
	assert.Zero(t, q.Len())
}

// 钉住 bounded 修复：内层 Put 的锁内 draining 复查关闭槽位获取与 inner.Put 之间的间隙。
func TestBoundedBlockingQueueImpl_Put_DrainWindow_RejectedUnderLock(t *testing.T) {
	t.Run("Put", func(t *testing.T) {
		config := NewBoundedBlockingQueueConfig()
		q := NewBoundedBlockingQueue(config).(*boundedBlockingQueueImpl)
		runBoundedDrainWindowCase(t, q, func() error { return q.Put("victim") })
	})

	t.Run("PutWithContext", func(t *testing.T) {
		config := NewBoundedBlockingQueueConfig()
		q := NewBoundedBlockingQueue(config).(*boundedBlockingQueueImpl)
		runBoundedDrainWindowCase(t, q, func() error {
			return q.PutWithContext(context.Background(), "victim")
		})
	})
}

func runBoundedDrainWindowCase(t *testing.T, q *boundedBlockingQueueImpl, put func() error) {
	t.Helper()

	inner := q.Queue.(*queueImpl)

	// 持内层锁冻结 Put 委托的 inner.Put 于锁内复查前（槽位充足）。
	inner.lock.Lock()

	putErr := make(chan error, 1)
	go func() { putErr <- put() }()
	time.Sleep(100 * time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	drainDone := make(chan error, 1)
	go func() { drainDone <- q.ShutdownWithDrain(ctx) }()
	time.Sleep(100 * time.Millisecond)
	require.True(t, q.IsDraining())
	assert.True(t, inner.draining.Load(),
		"ShutdownWithDrain must set the inner draining flag so the delegated inner.Put is rejected by its under-lock recheck")

	inner.lock.Unlock()

	assert.ErrorIs(t, <-putErr, ErrQueueIsClosed,
		"put entering the inner lock inside the drain window must be rejected, not silently accepted then discarded")

	assert.NoError(t, <-drainDone)
	assert.True(t, q.IsClosed())
	assert.Zero(t, q.Len())
}

// 直通委托族通用冻结窗口流程：直通 Put 采用 inTransit 计数协议保障投递（不能用锁内复查关闭窗口）。冻结在"复查已通过、内层入队未落地"时点，验证 drain 等待其落地后才完成。
func runDrainWindowDirectAcceptedCase(t *testing.T, inner *queueImpl, inTransit func() int64, isDraining func() bool, put, drain func() error) chan error {
	t.Helper()

	// 持内层锁冻结直通 Put 的内层入队段。
	inner.lock.Lock()

	putErr := make(chan error, 1)
	go func() { putErr <- put() }()
	time.Sleep(100 * time.Millisecond)

	// 直通 Put 停摆在内层入队前，inTransit 占位必须对 drain 判定可见。
	assert.Equal(t, int64(1), inTransit(),
		"direct put stalled before the inner lock must hold inTransit so the drain decision cannot pass through the gap")

	drainDone := make(chan error, 1)
	go func() { drainDone <- drain() }()
	time.Sleep(100 * time.Millisecond)
	require.True(t, isDraining())
	select {
	case err := <-drainDone:
		t.Fatalf("drain must NOT complete while a direct put is in transit (returned %v)", err)
	default:
	}

	inner.lock.Unlock()

	assert.NoError(t, <-putErr,
		"direct put whose inTransit recheck preceded the drain flag store must be accepted and later delivered, never silently discarded")

	return drainDone
}

// 钉住 timer 直通路径修复：Put 覆写与 putAtInternal 到期直通。
func TestTimerQueueImpl_PutDirect_DrainWindow_AcceptedAndDelivered(t *testing.T) {
	t.Run("Put", func(t *testing.T) {
		config := NewTimerQueueConfig()
		q := NewTimerQueue(config).(*timerQueueImpl)
		runTimerDirectCase(t, q, func() error { return q.Put("victim") })
	})

	t.Run("PutAtDue", func(t *testing.T) {
		config := NewTimerQueueConfig()
		q := NewTimerQueue(config).(*timerQueueImpl)
		runTimerDirectCase(t, q, func() error { return q.PutAt("victim", time.Now().Add(-time.Hour)) })
	})
}

func runTimerDirectCase(t *testing.T, q *timerQueueImpl, put func() error) {
	t.Helper()

	inner := q.Queue.(*queueImpl)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	drainDone := runDrainWindowDirectAcceptedCase(t, inner, q.inTransit.Load, q.IsDraining, put,
		func() error { return q.ShutdownWithDrain(ctx) })

	// drain 等待元素投递：消费后放行。
	v, err := q.Get()
	require.NoError(t, err)
	assert.Equal(t, "victim", v)
	q.Done(v)

	assert.NoError(t, <-drainDone)

	leaked := 0
	q.HeapRange(func(any, int64) bool { leaked++; return true })
	assert.Zero(t, leaked)
	assert.Zero(t, q.inTransit.Load())
	assert.True(t, q.IsClosed())
}

// 钉住 delaying 直通路径修复：Put 覆写与 PutWithDelay(delay≤0) 直通。
func TestDelayingQueueImpl_PutDirect_DrainWindow_AcceptedAndDelivered(t *testing.T) {
	t.Run("Put", func(t *testing.T) {
		config := NewDelayingQueueConfig()
		q := NewDelayingQueue(config).(*delayingQueueImpl)
		runDelayingDirectCase(t, q, func() error { return q.Put("victim") })
	})

	t.Run("PutWithDelayZero", func(t *testing.T) {
		config := NewDelayingQueueConfig()
		q := NewDelayingQueue(config).(*delayingQueueImpl)
		runDelayingDirectCase(t, q, func() error { return q.PutWithDelay("victim", 0) })
	})
}

func runDelayingDirectCase(t *testing.T, q *delayingQueueImpl, put func() error) {
	t.Helper()

	inner := q.Queue.(*queueImpl)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	drainDone := runDrainWindowDirectAcceptedCase(t, inner, q.inTransit.Load, q.IsDraining, put,
		func() error { return q.ShutdownWithDrain(ctx) })

	v, err := q.Get()
	require.NoError(t, err)
	assert.Equal(t, "victim", v)
	q.Done(v)

	assert.NoError(t, <-drainDone)

	assert.Zero(t, q.DiscardedDelayed(),
		"window-accepted direct item must be delivered, never counted as discarded")
	assert.Zero(t, q.inTransit.Load())
	assert.True(t, q.IsClosed())
}

// 钉住 leased Put 直通路径修复：采用 inTransit 计数协议（不能置位内层 draining，否则 Nack/reaper 归还路径被阻断）。
func TestLeasedQueueImpl_Put_DrainWindow_AcceptedAndDelivered(t *testing.T) {
	config := NewLeasedQueueConfig() // 默认非幂等、无 drainTracking：窗口最裸露模式
	q := NewLeasedQueue(config).(*leasedQueueImpl)
	inner := q.Queue.(*queueImpl)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	drainDone := runDrainWindowDirectAcceptedCase(t, inner, q.inTransit.Load, q.IsDraining,
		func() error { return q.Put("victim") },
		func() error { return q.ShutdownWithDrain(ctx) })

	v, err := q.Get()
	require.NoError(t, err)
	assert.Equal(t, "victim", v)
	q.Done(v)

	assert.NoError(t, <-drainDone)
	assert.Zero(t, q.inTransit.Load())
	assert.Empty(t, q.LeaseInfos())
	assert.True(t, q.IsClosed())
}

// 钉住 Nack 归还路径的 inTransit 计数：removeLease 认领后、入队前的间隙必须对 drain 可见，防止静默丢弃。
func TestLeasedQueueImpl_Nack_DrainWindow_NoSilentLoss(t *testing.T) {
	config := NewLeasedQueueConfig() // 默认非幂等、无 drainTracking：窗口最裸露模式
	q := NewLeasedQueue(config).(*leasedQueueImpl)
	inner := q.Queue.(*queueImpl)

	require.NoError(t, q.Put("v"))
	value, leaseID, err := q.GetWithLease(time.Hour)
	require.NoError(t, err)
	require.Equal(t, "v", value)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	drainDone := runDrainWindowDirectAcceptedCase(t, inner, q.inTransit.Load, q.IsDraining,
		func() error { return q.Nack(leaseID, errors.New("transient failure")) },
		func() error { return q.ShutdownWithDrain(ctx) })

	// 归还元素回主队列：消费后放行 drain。
	got, err := q.Get()
	require.NoError(t, err)
	assert.Equal(t, "v", got)
	q.Done(got)

	assert.NoError(t, <-drainDone)
	assert.Zero(t, q.inTransit.Load())
	assert.Empty(t, q.LeaseInfos())
	assert.True(t, q.IsClosed())
}

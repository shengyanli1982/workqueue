package workqueue

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 本文件钉住 P1-1（全部 Put 族路径的 drain 窗口复查覆盖不全）的修复：
// 通过锁外 fast-path 检查后停摆的入队操作，在 drain 置位后取得锁/落地时，
// 必须被锁内 draining 复查拒绝（锁复查族），或被 inTransit 计数协议纳入
// drain 判定、接受后必被投递（直通委托族），绝不"静默成功随后被 closeNow 丢弃"。
// 冻结模式镜像 drain_race_test.go（持锁冻结 + 置位 draining + 放行验证）。

// runDrainWindowRejectedUnderLock 锁复查族的通用冻结窗口流程：
// blocker 在途项保持 drain 张开，测试持有 impl.lock 将 putVictim 冻结在
// 锁外 fast-path 之后、锁内复查之前；ShutdownWithDrain 置位 draining 且
// waitForDrain 同锁阻塞；放行后锁内复查必须拒绝 victim。
// isDraining 取 wrapper 层判定（priority 等自有 draining 的实现其内层标记不置位）。
func runDrainWindowRejectedUnderLock(t *testing.T, impl *queueImpl, isDraining func() bool, putBlocker, putVictim, drain func() error) {
	t.Helper()

	// blocker：已 Get 未 Done 的在途项，drain 判定持续阻塞
	// （幂等：processing 非空；drainTracking：inFlight 非零）。
	require.NoError(t, putBlocker())
	blocker, err := impl.Get()
	require.NoError(t, err)

	// 持有队列锁，冻结生产者在锁外检查之后、锁内复查之前。
	impl.lock.Lock()

	putErr := make(chan error, 1)
	go func() { putErr <- putVictim() }()
	// 等待生产者通过锁外检查并阻塞在 impl.lock 上。
	time.Sleep(100 * time.Millisecond)

	drainDone := make(chan error, 1)
	go func() { drainDone <- drain() }()
	// 等待 draining 置位：isDrained 阻塞在测试持有的锁上，drain 窗口被冻结张开。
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

// TestQueueImpl_Put_DrainWindow_RejectedUnderLock 钉住 queue.go Put 幂等/非幂等
// 两分支的锁内复查段：修复前仅复查 closed，末次 isDrained 放行后、closeNow 前
// 取得锁的 Put 静默成功，元素随后被 closeNow 收集丢弃。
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

// TestQueueImpl_Done_DrainWindow_ReenqueueStillDelivered 钉住 Done 重入队段
// （queue.go:389）的处置结论——不加 draining 门控：该段的挂起标记来自 drain
// 之前已接受（返回 nil）的 Put，drain 期间 Done 必须照常重入队并投递。
// 若加门控：早退使 processing 永不清空（drain 悬挂至超时），跳过重入队则
// 静默丢弃已接受元素（违反 drain 契约）。该路径本身无丢失窗口：重入队以
// processing.TryRemove 成功为前提，与末次 isDrained 经同一把锁串行化，
// 放行后的 TryRemove 必失败；窗口内可补足 processing/list 的 Put 族路径
// 已全部被锁内 draining 复查拒绝。
func TestQueueImpl_Done_DrainWindow_ReenqueueStillDelivered(t *testing.T) {
	config := NewQueueConfig()
	config.WithValueIdempotent()
	q := NewQueue(config).(*queueImpl)

	require.NoError(t, q.Put("v"))
	v, err := q.Get()
	require.NoError(t, err)

	// v 处理中重复 Put 同值：命中挂起标记路径（返回 nil，已接受）。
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

// TestDoubleEndedQueueImpl_PutFront_DrainWindow_RejectedUnderLock 钉住
// double_ended_queue.go PutFront 幂等/非幂等两分支的锁内复查段（:57/:81）。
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

// TestCoalescingQueueImpl_Put_DrainWindow_RejectedUnderLock 钉住
// coalescing_queue.go Put 的锁内复查段（:89）。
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

// TestParkingLotQueueImpl_Put_DrainWindow_RejectedUnderLock 钉住
// parking_lot_queue.go Put 幂等分支的锁内复查段（:90）；非幂等分支委托
// queueImpl.Put，由 TestQueueImpl_Put_DrainWindow_RejectedUnderLock 覆盖。
// Park 的锁内复查保持仅查 closed（drain 期间 Park 放行为规格决策），不在本钉住范围。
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

// TestPriorityQueueImpl_PutWithPriority_DrainWindow_RejectedUnderLock 钉住
// priority_queue.go:110 的锁内复查段：堆即内层容器，PutWithPriority 与末次
// isDrained 经同一把 qi.lock 串行化，锁内复查 draining（外层自有标记）彻底关闭窗口。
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

// TestDeadLetterQueueImpl_PutDead_DrainWindow_RejectedUnderLock 钉住 DLQ 修复：
// ShutdownWithDrain 委托内层优雅关停并置位内层 draining，PutDead 的直通委托
// 由内层 Put 的锁内 draining 复查拒绝。修复前内层 draining 从不置位，
// 窗口内的 inner.Put 静默成功后被 closeNow 丢弃。
func TestDeadLetterQueueImpl_PutDead_DrainWindow_RejectedUnderLock(t *testing.T) {
	config := NewDeadLetterQueueConfig()
	q := NewDeadLetterQueue(config).(*deadLetterQueueImpl)
	inner := q.Queue.(*queueImpl)

	// 持有内层锁，冻结 PutDead 委托的 inner.Put 于锁内复查段之前。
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

// TestBoundedBlockingQueueImpl_Put_DrainWindow_RejectedUnderLock 钉住 bounded 修复：
// ShutdownWithDrain 置位内层 draining 后，Put/PutWithContext 获取槽位复查（:86/:145）
// 与 inner.Put 之间的非原子间隙由内层 Put 的锁内 draining 复查关闭。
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

	// 持有内层锁，冻结 Put 委托的 inner.Put 于锁内复查段之前
	// （槽位充足，获取槽位与 :86/:145 复查均已通过）。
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

// runDrainWindowDirectAcceptedCase 直通委托族（timer/delaying/leased）的通用
// 冻结窗口流程：直通 Put 无法以"锁内复查"关闭窗口（其入队委托内层 Put，
// 持 wrapper 锁跨越 inner.Put 会使 OnPut 用户回调持锁触发，违反回调锁纪律），
// 修复采用 inTransit 计数协议——增计数保证 drainedForShutdown 感知在途入队
// （末次判定不会从间隙放行），增计数后的 draining 复查拒绝排序在置位之后的入队。
// 本流程冻结在"复查已通过（线性化序先于 drain 置位）、内层入队未落地"的时点：
// 该入队属合法接受（返回 nil），drain 必须等待其落地并被投递后才完成——
// 接受必投递，绝无静默丢弃。返回 drainDone 供调用方投递元素后收取 drain 结果。
func runDrainWindowDirectAcceptedCase(t *testing.T, inner *queueImpl, inTransit func() int64, isDraining func() bool, put, drain func() error) chan error {
	t.Helper()

	// 持有内层锁，冻结直通 Put 的内层入队段（fast-path 与复查已通过）。
	inner.lock.Lock()

	putErr := make(chan error, 1)
	go func() { putErr <- put() }()
	time.Sleep(100 * time.Millisecond)

	// 窗口复现核心：直通 Put 停摆在内层入队之前，其 inTransit 占位必须
	// 对 drain 判定可见（修复前为 0，末次 drainedForShutdown 会从间隙放行）。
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

// TestTimerQueueImpl_PutDirect_DrainWindow_AcceptedAndDelivered 钉住 timer
// 直通路径修复（Put 覆写 + putAtInternal 到期直通 :79-92）。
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

// TestDelayingQueueImpl_PutDirect_DrainWindow_AcceptedAndDelivered 钉住
// delaying 直通路径修复（Put 覆写 :134-141 + PutWithDelay delay≤0 直通 :157-159）。
// 堆路径（delay>0）的锁内复查已由 drain_race_test.go 钉住，不重复。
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

// TestLeasedQueueImpl_Put_DrainWindow_AcceptedAndDelivered 钉住 leased Put
// 直通路径修复（:259-266）：修复前仅锁外检查 draining，委托的 inner.Put
// 可在 drain 放行至内层 Shutdown 的窗口内偷渡入队，静默成功后被丢弃。
// 不能以内层置位 draining 方式修复——Nack/reaper 归还路径依赖 drain 期间
// inner.Put 成功（被拒会使租约永不清空、drain 悬挂）。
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

// TestLeasedQueueImpl_Nack_DrainWindow_NoSilentLoss 钉住 Nack 归还路径的
// inTransit 计数（额外窗口）：removeLease 认领租约后、元素入队前的间隙
// 既不在租约表也不在队列，untracked 模式无内层簿记兜底，修复前末次
// drainedForShutdown 可从间隙放行，Nack 静默成功后元素被 closeNow 丢弃。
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

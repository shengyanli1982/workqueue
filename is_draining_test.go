package workqueue

import (
	"context"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// drainingOf 断言队列实现了可选接口 DrainingQueue（io.Closer 风格契约）。
func drainingOf(t *testing.T, q Queue) DrainingQueue {
	t.Helper()

	dq, ok := q.(DrainingQueue)
	require.True(t, ok, "queue must implement DrainingQueue")

	return dq
}

// isDrainingCase 描述一种队列类型的排空状态可见性场景：
// newQ 构造队列；seed 制造使 drain 判定悬挂的阻塞窗口；
// release 消费被阻塞项使 drain 判定可完成。
type isDrainingCase struct {
	name    string
	newQ    func() Queue
	seed    func(t *testing.T, q Queue)
	release func(t *testing.T, q Queue)
}

// isDrainingCases 枚举十六种队列类型的构造与阻塞窗口方案：
// 多数队列为“在队项未消费”窗口；LeasedQueue 额外经“在租未 Ack”窗口
// 覆盖其 leases 表判定；DeadLetterQueue 以 *DeadLetter 值入队；
// BatchingQueue 的 seed 进入待批缓冲，由 ShutdownWithDrain 强制成批
// （trigger="drain"）投递内层后悬挂，release 按批粒度消费整批。
func isDrainingCases() []isDrainingCase {
	putOne := func(t *testing.T, q Queue) {
		require.NoError(t, q.Put("item"))
	}
	getOne := func(t *testing.T, q Queue) {
		_, err := q.Get()
		require.NoError(t, err)
	}

	return []isDrainingCase{
		{name: "Queue", newQ: func() Queue { return NewQueue(nil) }, seed: putOne, release: getOne},
		{name: "DelayingQueue", newQ: func() Queue { return NewDelayingQueue(nil) }, seed: putOne, release: getOne},
		{name: "PriorityQueue", newQ: func() Queue { return NewPriorityQueue(nil) }, seed: putOne, release: getOne},
		{name: "RateLimitingQueue", newQ: func() Queue { return NewRateLimitingQueue(nil) }, seed: putOne, release: getOne},
		{name: "RetryQueue", newQ: func() Queue { return NewRetryQueue(nil) }, seed: putOne, release: getOne},
		{
			name: "DeadLetterQueue",
			newQ: func() Queue { return NewDeadLetterQueue(nil) },
			seed: func(t *testing.T, q Queue) {
				require.NoError(t, q.Put(&DeadLetter{Payload: "item"}))
			},
			release: getOne,
		},
		{
			name: "LeasedQueue",
			newQ: func() Queue { return NewLeasedQueue(nil) },
			seed: putOne,
			release: func(t *testing.T, q Queue) {
				lq := q.(LeasedQueue)
				_, leaseID, err := lq.GetWithLease(time.Second)
				require.NoError(t, err)
				require.NoError(t, lq.Ack(leaseID))
			},
		},
		{name: "BoundedBlockingQueue", newQ: func() Queue { return NewBoundedBlockingQueue(nil) }, seed: putOne, release: getOne},
		{name: "TimerQueue", newQ: func() Queue { return NewTimerQueue(nil) }, seed: putOne, release: getOne},
		{name: "LIFOQueue", newQ: func() Queue { return NewLIFOQueue(nil) }, seed: putOne, release: getOne},
		{name: "CircularQueue", newQ: func() Queue { return NewCircularQueue(nil) }, seed: putOne, release: getOne},
		{name: "DoubleEndedQueue", newQ: func() Queue { return NewDoubleEndedQueue(nil) }, seed: putOne, release: getOne},
		{name: "FairQueue", newQ: func() Queue { return NewFairQueue(nil) }, seed: putOne, release: getOne},
		{name: "CoalescingQueue", newQ: func() Queue { return NewCoalescingQueue(nil) }, seed: putOne, release: getOne},
		{name: "ParkingLotQueue", newQ: func() Queue { return NewParkingLotQueue(nil) }, seed: putOne, release: getOne},
		{
			name: "BatchingQueue",
			newQ: func() Queue { return NewBatchingQueue(nil) },
			seed: putOne, // 元素进入待批缓冲：drain 的强制成批投递内层后判定悬挂
			release: func(t *testing.T, q Queue) {
				// 批粒度消费：drain-flush 与 release 存在并发时序，
				// 经 Eventually 等待批可见后整批 Get+Done。
				var v any
				require.Eventually(t, func() bool {
					got, err := q.Get()
					if err != nil {
						return false
					}
					v = got
					return true
				}, 2*time.Second, time.Millisecond, "drain-flush must deliver the batch")

				batch, ok := v.([]any)
				require.True(t, ok, "batching Get must return a []any batch")
				require.Equal(t, []any{"item"}, batch)
				q.Done(v)
			},
		},
	}
}

// TestIsDraining_DuringDrain 覆盖十六种队列类型的排空状态可见性：
// a) 初始 IsDraining=false；b) ShutdownWithDrain 悬挂期间 IsDraining=true
// 且 IsClosed 保持 false（生产者据此区分“排空中”与“已关闭”）；
// c) drain 完成后两者皆 true（排空完成已关闭）；d) 经 DrainingQueue
// 类型断言可用（io.Closer 惯例）。
func TestIsDraining_DuringDrain(t *testing.T) {
	for _, c := range isDrainingCases() {
		t.Run(c.name, func(t *testing.T) {
			q := c.newQ()

			// d) 可选接口类型断言。
			dq := drainingOf(t, q)

			// a) 初始未在排空。
			assert.False(t, dq.IsDraining(), "fresh queue must not be draining")
			assert.False(t, q.IsClosed())

			// 制造 drain 判定悬挂的阻塞窗口。
			c.seed(t, q)

			errCh := make(chan error, 1)
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				errCh <- drainableOf(t, q).ShutdownWithDrain(ctx)
			}()

			// b) drain 进行中：IsDraining=true ∧ IsClosed=false。
			require.Eventually(t, dq.IsDraining, 2*time.Second, time.Millisecond,
				"IsDraining must become true once ShutdownWithDrain starts")
			assert.False(t, q.IsClosed(), "IsClosed must stay false while draining")

			// 解除阻塞，drain 判定应可完成。
			c.release(t, q)

			select {
			case err := <-errCh:
				require.NoError(t, err, "drain must complete after release")
			case <-time.After(3 * time.Second):
				t.Fatal("drain did not complete after release")
			}

			// 排空完成：两者皆 true。
			assert.True(t, dq.IsDraining(), "IsDraining stays true after drain completes")
			assert.True(t, q.IsClosed(), "queue must be closed after drain")
		})
	}
}

// TestIsDraining_FalseAfterImmediateShutdown 覆盖经 Shutdown() 立即关闭的路径：
// draining 从未置位，IsDraining 恒为 false 且 IsClosed 为 true。
func TestIsDraining_FalseAfterImmediateShutdown(t *testing.T) {
	for _, c := range isDrainingCases() {
		t.Run(c.name, func(t *testing.T) {
			q := c.newQ()
			dq := drainingOf(t, q)

			q.Shutdown()

			assert.False(t, dq.IsDraining(), "immediate Shutdown must not set draining")
			assert.True(t, q.IsClosed())
		})
	}
}

// TestParkingLotQueueImpl_UnparkRejectedDuringDrain drain 期间（draining 已置位、
// closed 未置位）Unpark/UnparkAll 必须拒绝搬回：返回 false/0，元素滞留停放区，
// 最终随关停经 clearParked 丢弃并计入 DiscardedParked（簿记闭环，绝不静默丢失）。
// 白盒置位 draining 钉住 fast-path 的 drain 拒绝（与 Put 的 drain 拒绝对齐）。
func TestParkingLotQueueImpl_UnparkRejectedDuringDrain(t *testing.T) {
	config := NewParkingLotQueueConfig()
	config.WithValueIdempotent()
	q := NewParkingLotQueue(config)

	for _, s := range []string{"a", "b"} {
		require.NoError(t, q.Put(s))
		v, err := q.Get()
		require.NoError(t, err)
		require.NoError(t, q.Park(v))
	}
	require.Equal(t, 2, q.LenParked())

	// 白盒模拟 drain 窗口：draining 已置位、closed 尚未置位。
	impl := q.(*parkingLotQueueImpl)
	impl.draining.Store(true)

	assert.False(t, q.Unpark("a"), "Unpark must be rejected during drain")
	assert.Zero(t, q.UnparkAll(), "UnparkAll must be rejected during drain")
	assert.Equal(t, 2, q.LenParked(), "rejected elements must stay parked")
	assert.Equal(t, []any{"a", "b"}, q.Parked())

	// 收尾：滞留停放区的元素随关停丢弃并计数。
	q.Shutdown()
	dq := q.(interface{ DiscardedParked() int64 })
	assert.Equal(t, int64(2), dq.DiscardedParked(),
		"parked elements rejected during drain must be discarded and counted at close")
}

// TestParkingLotQueueImpl_UnparkDrainWindow_RejectedUnderLock 钉住 P1 TOCTOU 修复
// 的锁内复查半边：Unpark 通过 fast-path 后阻塞在锁上，窗口内 ShutdownWithDrain
// 置位 draining 且 waitForDrain 同锁阻塞；解锁后 Unpark 的锁内复查必须拒绝
// （镜像 TestDelayingQueueImpl_PutWithDelay_DrainWindow_RejectedUnderLock 的
// 持锁冻结钉住模式）。修复前该窗口的 Unpark 返回 true 并把元素搬回主队列，
// 随后被 closeNow 静默清空（既未消费也不计入 DiscardedParked）。
func TestParkingLotQueueImpl_UnparkDrainWindow_RejectedUnderLock(t *testing.T) {
	config := NewParkingLotQueueConfig()
	config.WithValueIdempotent()
	q := NewParkingLotQueue(config).(*parkingLotQueueImpl)

	require.NoError(t, q.Put("victim"))
	v, err := q.Get()
	require.NoError(t, err)
	require.NoError(t, q.Park(v))

	// 持有内层锁，冻结 Unpark 在锁外 fast-path 之后、锁内复查之前。
	q.lock.Lock()

	unparked := make(chan bool, 1)
	go func() { unparked <- q.Unpark("victim") }()
	// 等待 Unpark 通过 fast-path 并阻塞在 q.lock 上。
	time.Sleep(100 * time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	drainDone := make(chan error, 1)
	go func() { drainDone <- q.ShutdownWithDrain(ctx) }()
	// 等待 draining 置位：isDrained 阻塞在测试持有的锁上，drain 窗口被冻结张开。
	time.Sleep(100 * time.Millisecond)
	require.True(t, q.IsDraining(), "drain must be in progress (blocked on the test-held lock)")

	q.lock.Unlock()

	assert.False(t, <-unparked,
		"Unpark acquiring the lock inside the drain window must be rejected by the under-lock draining recheck, not silently re-queue")

	// 停放项不参与 drain 判定：解锁后 drain 应随即完成。
	select {
	case err := <-drainDone:
		assert.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("drain did not complete after the lock was released")
	}

	assert.Equal(t, int64(1), q.DiscardedParked(),
		"window-rejected element must stay parked and be counted at close")
	assert.Zero(t, q.LenParked())
}

// TestParkingLotQueueImpl_UnparkDrainRace_NoSilentLoss 并发压力回归（P1 drain
// TOCTOU）：填充停放区后持续 Park↔Unpark churn，并发触发 ShutdownWithDrain 与
// Unpark/UnparkAll。断言遵循并发聚合不变量教训（不断言全局序，只断言簿记守恒）：
// 每个值终态要么被消费（Get 交付），要么滞留停放区随关停计入 DiscardedParked，
// 即 |consumed| + DiscardedParked == 值总数。修复前 Unpark 可能在 drain 的
// 末次 isDrained 轮询放行后、closeNow 前把元素偷渡回主队列，被静默清空
// （既未消费也不计数），守恒式被打破。
func TestParkingLotQueueImpl_UnparkDrainRace_NoSilentLoss(t *testing.T) {
	const (
		iterations = 50
		valueCount = 4
		maxParks   = 2 // 每值至多 Park 回循环的次数：保证 churn 有界收敛
	)

	// 跨迭代累计成功搬回次数：证明竞态路径被真实行使（测试非空转）。
	var unparkOKTotal atomic.Int64

	for iter := 0; iter < iterations; iter++ {
		config := NewParkingLotQueueConfig()
		config.WithValueIdempotent()
		q := NewParkingLotQueue(config)
		bq := q.(BlockingGetQueue)
		dq := q.(interface{ DiscardedParked() int64 })

		// 填充：循环 {Put→Get→Park}，全部值进入停放区。
		keys := make([]string, valueCount)
		for i := range keys {
			keys[i] = "v" + strconv.Itoa(i)
			require.NoError(t, q.Put(keys[i]))
			got, err := q.Get()
			require.NoError(t, err)
			require.NoError(t, q.Park(got))
		}

		// 消费者：阻塞消费；Park 额度内的值循环回停放区（供 unparker 搬回），
		// 额度耗尽或 Park 被拒（关停窗口）后 Done 并计入 consumed。
		// consumed/parkLeft 仅本 goroutine 访问，免锁；主协程经 consumerDone
		// 建立 happens-before 后聚合读取。
		consumed := make(map[string]bool, valueCount)
		parkLeft := make(map[string]int, valueCount)
		for _, k := range keys {
			parkLeft[k] = maxParks
		}
		consumerDone := make(chan struct{})
		go func() {
			defer close(consumerDone)
			for {
				v, err := bq.GetWithContext(context.Background())
				if err != nil {
					return // 队列已关闭：消费终止
				}
				s := v.(string)
				if parkLeft[s] > 0 {
					parkLeft[s]--
					if q.Park(v) == nil {
						continue // Park 成功：值循环回停放区，尚未计消费
					}
				}
				q.Done(v)
				consumed[s] = true
			}
		}()

		// Unpark churn：持续把停放值搬回主队列（Unpark 点名 + UnparkAll 混合），
		// 使 drain 判定窗口全程被搬回/停放交错覆盖；队列关闭后退出。
		liveChurn := make(chan struct{})
		var liveOnce sync.Once
		stopUnpark := make(chan struct{})
		var unparkWG sync.WaitGroup
		unparkWG.Add(1)
		go func() {
			defer unparkWG.Done()
			for {
				for _, k := range keys {
					if q.Unpark(k) {
						unparkOKTotal.Add(1)
						liveOnce.Do(func() { close(liveChurn) })
					}
				}
				if n := q.UnparkAll(); n > 0 {
					unparkOKTotal.Add(int64(n))
					liveOnce.Do(func() { close(liveChurn) })
				}
				select {
				case <-stopUnpark:
					return
				default:
				}
				if q.IsClosed() {
					return
				}
				runtime.Gosched()
			}
		}()

		// 等 churn 活跃（至少一次成功搬回）后再触发 drain，确保窗口重叠。
		select {
		case <-liveChurn:
		case <-time.After(5 * time.Second):
			t.Fatalf("iter %d: churn never went live", iter)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		drainErr := q.(DrainableQueue).ShutdownWithDrain(ctx)
		cancel()
		require.NoError(t, drainErr, "iter %d: drain must succeed", iter)

		close(stopUnpark)
		unparkWG.Wait()
		select {
		case <-consumerDone:
		case <-time.After(5 * time.Second):
			t.Fatalf("iter %d: consumer did not exit after close", iter)
		}

		// 聚合守恒：consumed 与丢弃计数互斥且完备——已消费（Done）的值关停时
		// 不可能仍在停放区；停放区被计数的值不可能同时被消费。
		assert.Equalf(t, valueCount, len(consumed)+int(dq.DiscardedParked()),
			"iter %d: silent loss detected: consumed=%v discarded=%d",
			iter, consumed, dq.DiscardedParked())
	}

	assert.Greater(t, unparkOKTotal.Load(), int64(0),
		"stress must exercise the successful-Unpark path (otherwise the race window was never probed)")
}

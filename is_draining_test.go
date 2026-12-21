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

// 断言队列实现 DrainingQueue 接口。
func drainingOf(t *testing.T, q Queue) DrainingQueue {
	t.Helper()

	dq, ok := q.(DrainingQueue)
	require.True(t, ok, "queue must implement DrainingQueue")

	return dq
}

// 描述一种队列的 drain 状态可见性场景：newQ 构造队列，seed 制造阻塞窗口，release 解除阻塞。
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
			seed: putOne, // 元素进入待批缓冲，drain 强制成批投递后判定悬挂
			release: func(t *testing.T, q Queue) {
				// 批粒度消费：等待批可见后整批 Get+Done。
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

			// 接口类型断言。
			dq := drainingOf(t, q)

			// a) 初始未在排空。
			assert.False(t, dq.IsDraining(), "fresh queue must not be draining")
			assert.False(t, q.IsClosed())

			// 制造 drain 阻塞窗口。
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

// Shutdown() 立即关闭：IsDraining 恒为 false，IsClosed 为 true。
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

// drain 期间 Unpark/UnparkAll 必须拒绝搬回，元素滞留停放区，随关停丢弃并计数。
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

// 钉住 P1 TOCTOU 修复：Unpark 通过 fast-path 后在 drain 窗口内取得锁时，锁内复查必须拒绝。
func TestParkingLotQueueImpl_UnparkDrainWindow_RejectedUnderLock(t *testing.T) {
	config := NewParkingLotQueueConfig()
	config.WithValueIdempotent()
	q := NewParkingLotQueue(config).(*parkingLotQueueImpl)

	require.NoError(t, q.Put("victim"))
	v, err := q.Get()
	require.NoError(t, err)
	require.NoError(t, q.Park(v))

	// 持内层锁冻结 Unpark 在 fast-path 与锁内复查之间。
	q.lock.Lock()

	unparked := make(chan bool, 1)
	go func() { unparked <- q.Unpark("victim") }()
	// 等待 Unpark 通过 fast-path 并阻塞在锁上。
	time.Sleep(100 * time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	drainDone := make(chan error, 1)
	go func() { drainDone <- q.ShutdownWithDrain(ctx) }()
	// 等待 draining 置位，drain 窗口冻结张开。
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

// 并发压力回归（P1 drain TOCTOU）：Park↔Unpark churn 与 ShutdownWithDrain 并发，断言守恒式 consumed + DiscardedParked == 值总数。
func TestParkingLotQueueImpl_UnparkDrainRace_NoSilentLoss(t *testing.T) {
	const (
		iterations = 50
		valueCount = 4
		maxParks   = 2 // 每值至多 Park 回循环的次数：保证 churn 有界收敛
	)

	// 累计成功搬回次数，证明竞态路径被真实行使。
	var unparkOKTotal atomic.Int64

	for iter := 0; iter < iterations; iter++ {
		config := NewParkingLotQueueConfig()
		config.WithValueIdempotent()
		q := NewParkingLotQueue(config)
		bq := q.(BlockingGetQueue)
		dq := q.(interface{ DiscardedParked() int64 })

		// 填充：全部值进入停放区。
		keys := make([]string, valueCount)
		for i := range keys {
			keys[i] = "v" + strconv.Itoa(i)
			require.NoError(t, q.Put(keys[i]))
			got, err := q.Get()
			require.NoError(t, err)
			require.NoError(t, q.Park(got))
		}

		// 消费者：阻塞消费，Park 额度内循环回停放区，额度耗尽后 Done 计入 consumed。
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

		// Unpark churn：持续搬回停放值，覆盖 drain 窗口；队列关闭后退出。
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

		// 等 churn 活跃后再触发 drain，确保窗口重叠。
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

		// 聚合守恒：consumed 与 DiscardedParked 互斥且完备。
		assert.Equalf(t, valueCount, len(consumed)+int(dq.DiscardedParked()),
			"iter %d: silent loss detected: consumed=%v discarded=%d",
			iter, consumed, dq.DiscardedParked())
	}

	assert.Greater(t, unparkOKTotal.Load(), int64(0),
		"stress must exercise the successful-Unpark path (otherwise the race window was never probed)")
}

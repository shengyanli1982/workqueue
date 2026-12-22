package workqueue

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shengyanli1982/workqueue/v2/internal/container/set"
	"github.com/stretchr/testify/assert"
)

// testParkingLotQueueCallback 记录回调事件序列。
type testParkingLotQueueCallback struct {
	puts    []any
	gets    []any
	dones   []any
	parks   []any
	unparks []any
}

var _ ParkingLotQueueCallback = (*testParkingLotQueueCallback)(nil)

func (c *testParkingLotQueueCallback) OnPut(value any)    { c.puts = append(c.puts, value) }
func (c *testParkingLotQueueCallback) OnGet(value any)    { c.gets = append(c.gets, value) }
func (c *testParkingLotQueueCallback) OnDone(value any)   { c.dones = append(c.dones, value) }
func (c *testParkingLotQueueCallback) OnPark(value any)   { c.parks = append(c.parks, value) }
func (c *testParkingLotQueueCallback) OnUnpark(value any) { c.unparks = append(c.unparks, value) }

// reentrantParkingLotCallback 在回调内调用队列读取方法验证锁外触发。
type reentrantParkingLotCallback struct {
	queueCallbackImpl
	q              ParkingLotQueue
	parkObserved   []int // OnPark 时观察 LenParked
	unparkObserved []int // OnUnpark 时观察 Len
}

var _ ParkingLotQueueCallback = (*reentrantParkingLotCallback)(nil)

func (c *reentrantParkingLotCallback) OnPark(any) {
	c.parkObserved = append(c.parkObserved, c.q.LenParked())
}

func (c *reentrantParkingLotCallback) OnUnpark(any) {
	c.unparkObserved = append(c.unparkObserved, c.q.Len())
}

// TestParkingLotQueueImpl_IdempotentFullCycle 幂等全流程：
// Put→Get→Park→Unpark→Get→Done，簿记闭环。
func TestParkingLotQueueImpl_IdempotentFullCycle(t *testing.T) {
	config := NewParkingLotQueueConfig()
	config.WithValueIdempotent()
	q := NewParkingLotQueue(config)
	defer q.Shutdown()

	assert.NoError(t, q.Put("a"))
	assert.NoError(t, q.Put("b"))
	assert.Equal(t, 2, q.Len())

	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "a", v)
	assert.Equal(t, []any{"a"}, q.(InFlightQueue).InFlight())

	// Park：处理中元素搬入停车场。
	assert.NoError(t, q.Park(v))
	assert.Equal(t, 1, q.Len(), "main queue Len excludes parked items")
	assert.Equal(t, 1, q.LenParked())
	assert.Equal(t, []any{"a"}, q.Parked())
	assert.Empty(t, q.(InFlightQueue).InFlight(), "Park must clear the processing entry")

	// Parked 快照为防御性副本。
	snapshot := q.Parked()
	snapshot[0] = "tampered"
	assert.Equal(t, []any{"a"}, q.Parked(), "Parked must return a defensive copy")

	// Unpark：搬回主队列队尾。
	assert.True(t, q.Unpark("a"))
	assert.Equal(t, 2, q.Len())
	assert.Zero(t, q.LenParked())
	assert.Empty(t, q.Parked())
	assert.Equal(t, []any{"b", "a"}, q.Values(), "Unpark appends to the queue tail")

	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "b", v)
	q.Done(v)

	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "a", v, "unparked value must be consumable again")
	q.Done(v)

	assert.Zero(t, q.Len())

	// Done 后同值 Put 恢复。
	assert.NoError(t, q.Put("a"))
	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "a", v)
	q.Done(v)
}

// TestParkingLotQueueImpl_ParkErrors Park 拒绝路径：
// 未入队/在队未消费/已停放均返回错误；nil 值拒绝。
func TestParkingLotQueueImpl_ParkErrors(t *testing.T) {
	config := NewParkingLotQueueConfig()
	config.WithValueIdempotent()
	q := NewParkingLotQueue(config)
	defer q.Shutdown()

	// 从未入队的值。
	assert.ErrorIs(t, q.Park("never-put"), ErrElementNotProcessing)

	// 在队但未消费。
	assert.NoError(t, q.Put("a"))
	assert.ErrorIs(t, q.Park("a"), ErrElementNotProcessing, "queued (not Get-ed) value is not processing")

	v, err := q.Get()
	assert.NoError(t, err)
	assert.NoError(t, q.Park(v))

	// 已停放，二次 Park 拒绝。
	assert.ErrorIs(t, q.Park(v), ErrElementNotProcessing, "already parked value is not processing")

	// nil 值拒绝。
	assert.ErrorIs(t, q.Park(nil), ErrElementIsNil)
}

// TestParkingLotQueueImpl_DoneContractAfterPark Park 后 Done 契约：
// 幂等模式为 no-op；非幂等模式计数钳制为 0。
func TestParkingLotQueueImpl_DoneContractAfterPark(t *testing.T) {
	t.Run("IdempotentDoneIsNoop", func(t *testing.T) {
		config := NewParkingLotQueueConfig()
		config.WithValueIdempotent()
		q := NewParkingLotQueue(config)
		defer q.Shutdown()

		assert.NoError(t, q.Put("a"))
		v, err := q.Get()
		assert.NoError(t, err)
		assert.NoError(t, q.Park(v))

		// Park 已完成等价簿记，再次 Done 为 no-op。
		q.Done(v)
		assert.Zero(t, q.Len(), "Done after Park must not re-enqueue")
		assert.Equal(t, 1, q.LenParked())
		assert.Empty(t, q.(InFlightQueue).InFlight())
	})

	t.Run("NonIdempotentInFlightNeverNegative", func(t *testing.T) {
		config := NewParkingLotQueueConfig()
		config.WithDrainTracking()
		q := NewParkingLotQueue(config)
		defer q.Shutdown()
		impl := q.(*parkingLotQueueImpl)

		assert.NoError(t, q.Put("a"))
		v, err := q.Get()
		assert.NoError(t, err)
		assert.Equal(t, int64(1), impl.inFlight.Load())

		assert.NoError(t, q.Park(v))
		assert.Equal(t, int64(0), impl.inFlight.Load(), "Park must move the element out of in-flight")

		// Park 后再 Done，计数钳制为 0。
		q.Done(v)
		assert.Equal(t, int64(0), impl.inFlight.Load(),
			"double Done after Park must not drive in-flight negative")
	})
}

// TestParkingLotQueueImpl_PendingMarkerInteraction 幂等挂起标记交互：
// 处理中 Put 打挂起标记 → Park 清标记 → parked 期间 Put 拒绝 → Unpark 回队。
func TestParkingLotQueueImpl_PendingMarkerInteraction(t *testing.T) {
	config := NewParkingLotQueueConfig()
	config.WithValueIdempotent()
	q := NewParkingLotQueue(config)
	defer q.Shutdown()
	impl := q.(*parkingLotQueueImpl)

	assert.NoError(t, q.Put("a"))
	v, err := q.Get()
	assert.NoError(t, err)

	// 处理中 Put 同值：打挂起标记。
	assert.NoError(t, q.Put("a"))

	// Park 清除挂起标记。
	assert.NoError(t, q.Park(v))
	impl.lock.Lock()
	inState := impl.state.Contains("a")
	inParkedSet := impl.parkedSet.Contains("a")
	impl.lock.Unlock()
	assert.False(t, inState, "Park must clear the pending marker from state")
	assert.True(t, inParkedSet, "parked value must live in parkedSet")

	// Park 后 Done 为 no-op。
	q.Done(v)
	assert.Zero(t, q.Len(), "Done after Park must not re-enqueue")

	// parked 期间 Put 同值被拒绝。
	assert.ErrorIs(t, q.Put("a"), ErrElementAlreadyExist,
		"parked value counts as existing: Put must be rejected to keep the single-region invariant")

	// Unpark：重建 state，值回队尾。
	assert.True(t, q.Unpark("a"))
	impl.lock.Lock()
	inState = impl.state.Contains("a")
	inParkedSet = impl.parkedSet.Contains("a")
	impl.lock.Unlock()
	assert.True(t, inState, "Unpark must rebuild the state entry")
	assert.False(t, inParkedSet, "Unpark must clear the parkedSet entry")
	assert.Equal(t, []any{"a"}, q.Values())

	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "a", v)
	q.Done(v)

	// Done 后同值 Put 恢复。
	assert.NoError(t, q.Put("a"))
	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "a", v)
	q.Done(v)
}

// TestParkingLotQueueImpl_Idempotent_PutDuplicateInState Put 幂等判重：
// fast 与 compat 两种簿记后端行为一致。
func TestParkingLotQueueImpl_Idempotent_PutDuplicateInState(t *testing.T) {
	newQueue := func(t *testing.T, configure func(*ParkingLotQueueConfig)) *parkingLotQueueImpl {
		t.Helper()
		config := NewParkingLotQueueConfig()
		config.WithValueIdempotent()
		configure(config)
		q := NewParkingLotQueue(config)
		t.Cleanup(q.Shutdown)
		return q.(*parkingLotQueueImpl)
	}

	assertDuplicateSemantics := func(t *testing.T, q *parkingLotQueueImpl) {
		t.Helper()

		assert.NoError(t, q.Put("dup"))
		assert.ErrorIs(t, q.Put("dup"), ErrElementAlreadyExist,
			"second Put of an in-state value must be rejected as duplicate")
		assert.Equal(t, 1, q.Len(), "rejected duplicate must not enqueue a second copy")
		assert.Equal(t, []any{"dup"}, q.Values())

		// 处理中同值 Put 打挂起标记。
		v, err := q.Get()
		assert.NoError(t, err)
		assert.Equal(t, "dup", v)
		assert.NoError(t, q.Put("dup"), "Put while processing must be accepted as a pending mark")
		assert.Equal(t, 0, q.Len(), "pending mark must not enter the list before Done")

		// Done 重入队后恢复可消费。
		q.Done(v)
		assert.Equal(t, 1, q.Len(), "Done must requeue the pending element")
		v, err = q.Get()
		assert.NoError(t, err)
		assert.Equal(t, "dup", v)
		q.Done(v)
		assert.NoError(t, q.Put("dup"), "Put after full cleanup must succeed again")
		assert.Equal(t, 1, q.Len())
	}

	t.Run("FastBookkeeping", func(t *testing.T) {
		q := newQueue(t, func(*ParkingLotQueueConfig) {})
		assertDuplicateSemantics(t, q)
	})

	t.Run("CompatBookkeeping", func(t *testing.T) {
		q := newQueue(t, func(c *ParkingLotQueueConfig) {
			c.QueueConfig.WithSetCreator(func() Set { return set.New() })
		})
		assertDuplicateSemantics(t, q)
	})
}

// TestParkingLotQueueImpl_NonIdempotentBestEffort 非幂等 best-effort 语义
// + drainTracking 计数：Park 减 inFlight，全程钳制不为负。
func TestParkingLotQueueImpl_NonIdempotentBestEffort(t *testing.T) {
	config := NewParkingLotQueueConfig()
	config.WithDrainTracking()
	q := NewParkingLotQueue(config)
	defer q.Shutdown()
	impl := q.(*parkingLotQueueImpl)

	assert.NoError(t, q.Put("a"))
	assert.NoError(t, q.Put("b"))

	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "a", v)
	assert.Equal(t, int64(1), impl.inFlight.Load())

	// Park 搬出，在途计数递减。
	assert.NoError(t, q.Park(v))
	assert.Equal(t, int64(0), impl.inFlight.Load())

	// best-effort：非处理中值也可停放，计数钳制为 0。
	assert.NoError(t, q.Park("never-got"))
	assert.Equal(t, int64(0), impl.inFlight.Load(), "in-flight counter must clamp at zero")
	assert.Equal(t, 2, q.LenParked())

	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "b", v)
	assert.Equal(t, int64(1), impl.inFlight.Load())

	// UnparkAll 搬回全部，不触碰在途计数。
	assert.Equal(t, 2, q.UnparkAll())
	assert.Equal(t, []any{"a", "never-got"}, q.Values())
	assert.Equal(t, int64(1), impl.inFlight.Load(), "UnparkAll must not touch in-flight")

	got, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "a", got)
	assert.Equal(t, int64(2), impl.inFlight.Load())
	q.Done(got)
	q.Done(v)

	got, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "never-got", got)
	q.Done(got)
	assert.Equal(t, int64(0), impl.inFlight.Load())

	// Unpark 未命中。
	assert.False(t, q.Unpark("nope"))
}

// TestParkingLotQueueImpl_UnparkAllFIFOOrder UnparkAll 按停放 FIFO 序批量搬回；
// Unpark 点名搬回；未命中返回 false。
func TestParkingLotQueueImpl_UnparkAllFIFOOrder(t *testing.T) {
	config := NewParkingLotQueueConfig()
	config.WithValueIdempotent()
	q := NewParkingLotQueue(config)
	defer q.Shutdown()

	for _, v := range []string{"a", "b", "c"} {
		assert.NoError(t, q.Put(v))
		got, err := q.Get()
		assert.NoError(t, err)
		assert.Equal(t, v, got)
		assert.NoError(t, q.Park(v))
	}
	assert.Equal(t, []any{"a", "b", "c"}, q.Parked(), "Parked snapshot must be in park FIFO order")
	assert.Equal(t, 3, q.LenParked())

	// 主队列已有元素 x，验证搬回追加至队尾。
	assert.NoError(t, q.Put("x"))

	assert.True(t, q.Unpark("a"))
	assert.Equal(t, []any{"x", "a"}, q.Values(), "Unpark appends to the queue tail")

	assert.Equal(t, 2, q.UnparkAll(), "UnparkAll must report the moved count")
	assert.Equal(t, []any{"x", "a", "b", "c"}, q.Values(), "UnparkAll keeps park FIFO order at the tail")
	assert.Zero(t, q.LenParked())

	// 依序消费验证 FIFO。
	for _, want := range []string{"x", "a", "b", "c"} {
		v, err := q.Get()
		assert.NoError(t, err)
		assert.Equal(t, want, v)
		q.Done(v)
	}

	// 未命中验证。
	assert.False(t, q.Unpark("nope"))
	assert.Zero(t, q.UnparkAll())
}

// TestParkingLotQueueImpl_UnparkWakesBlockingConsumer Unpark 唤醒阻塞消费者。
func TestParkingLotQueueImpl_UnparkWakesBlockingConsumer(t *testing.T) {
	config := NewParkingLotQueueConfig()
	config.WithValueIdempotent()
	q := NewParkingLotQueue(config)
	defer q.Shutdown()

	bq, ok := q.(BlockingGetQueue)
	assert.True(t, ok, "ParkingLotQueue must support blocking consumption")

	assert.NoError(t, q.Put("a"))
	v, err := q.Get()
	assert.NoError(t, err)
	assert.NoError(t, q.Park(v))

	started := make(chan struct{})
	ch := make(chan any, 1)
	go func() {
		close(started)
		got, err := bq.GetWithContext(context.Background())
		if err == nil {
			ch <- got
		}
	}()

	<-started
	time.Sleep(20 * time.Millisecond) // 确保等待者已注册

	assert.True(t, q.Unpark("a"))

	select {
	case got := <-ch:
		assert.Equal(t, "a", got)
		q.Done(got)
	case <-time.After(2 * time.Second):
		t.Fatal("GetWithContext did not wake after Unpark: lost wakeup")
	}
}

// TestParkingLotQueueImpl_DrainNotBlockedByParked 停放项不参与 drain 判定，
// 关停时停放项被丢弃。
func TestParkingLotQueueImpl_DrainNotBlockedByParked(t *testing.T) {
	config := NewParkingLotQueueConfig()
	config.WithValueIdempotent()
	q := NewParkingLotQueue(config)

	assert.NoError(t, q.Put("a"))
	assert.NoError(t, q.Put("b"))

	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "a", v)
	assert.NoError(t, q.Park(v))

	drained := make(chan error, 1)
	go func() {
		drained <- q.(DrainableQueue).ShutdownWithDrain(context.Background())
	}()

	// b 仍在主队列，drain 必须等待。
	select {
	case err := <-drained:
		t.Fatalf("drain must wait for queued item b, got %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "b", v)
	q.Done(v)

	select {
	case err := <-drained:
		assert.NoError(t, err, "drain must complete once queued and processing are empty")
	case <-time.After(2 * time.Second):
		t.Fatal("ShutdownWithDrain did not complete: parked item blocked drain")
	}

	dq := q.(interface{ DiscardedParked() int64 })
	assert.Equal(t, int64(1), dq.DiscardedParked(), "parked item must be discarded and counted at close")
	assert.Zero(t, q.LenParked())
}

// TestParkingLotQueueImpl_ParkDuringDrainAllowed drain 期间 Park 放行。
func TestParkingLotQueueImpl_ParkDuringDrainAllowed(t *testing.T) {
	config := NewParkingLotQueueConfig()
	config.WithValueIdempotent()
	q := NewParkingLotQueue(config)

	assert.NoError(t, q.Put("a"))
	v, err := q.Get()
	assert.NoError(t, err)

	drained := make(chan error, 1)
	go func() {
		drained <- q.(DrainableQueue).ShutdownWithDrain(context.Background())
	}()

	// 等待进入 drain 阶段。
	dq := q.(DrainingQueue)
	assert.Eventually(t, dq.IsDraining, 2*time.Second, time.Millisecond)

	// drain 期间 Park 放行。
	assert.NoError(t, q.Park(v), "Park must be allowed during drain")

	select {
	case err := <-drained:
		assert.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("drain did not complete after the in-flight element was parked")
	}

	assert.Equal(t, int64(1), q.(interface{ DiscardedParked() int64 }).DiscardedParked())
}

// TestParkingLotQueueImpl_ShutdownDiscardsParked Shutdown 丢弃停放项，
// 关停后 Park/Unpark/UnparkAll 拒绝或 no-op。
func TestParkingLotQueueImpl_ShutdownDiscardsParked(t *testing.T) {
	config := NewParkingLotQueueConfig()
	config.WithValueIdempotent()
	q := NewParkingLotQueue(config)

	for _, s := range []string{"a", "b", "c"} {
		assert.NoError(t, q.Put(s))
		v, err := q.Get()
		assert.NoError(t, err)
		assert.NoError(t, q.Park(v))
	}
	assert.Equal(t, 3, q.LenParked())

	q.Shutdown()
	assert.True(t, q.IsClosed())

	dq := q.(interface{ DiscardedParked() int64 })
	assert.Equal(t, int64(3), dq.DiscardedParked())
	assert.Zero(t, q.LenParked())
	assert.Empty(t, q.Parked())

	// 关停后操作安全验证。
	assert.ErrorIs(t, q.Park("d"), ErrQueueIsClosed)
	assert.False(t, q.Unpark("a"), "Unpark after close must be a safe no-op")
	assert.Zero(t, q.UnparkAll())
	assert.ErrorIs(t, q.Put("d"), ErrQueueIsClosed)
	_, err := q.Get()
	assert.ErrorIs(t, err, ErrQueueIsClosed)
}

// TestParkingLotQueueImpl_DiscardedParked DiscardedParked() 经可选接口暴露。
func TestParkingLotQueueImpl_DiscardedParked(t *testing.T) {
	q := NewParkingLotQueue(NewParkingLotQueueConfig())

	dq, ok := q.(interface{ DiscardedParked() int64 })
	assert.True(t, ok, "parking lot queue must expose DiscardedParked via optional interface")
	assert.Zero(t, dq.DiscardedParked(), "fresh queue must report zero discarded")

	assert.NoError(t, q.Put("a"))
	v, err := q.Get()
	assert.NoError(t, err)
	assert.NoError(t, q.Park(v))

	q.Shutdown()
	assert.GreaterOrEqual(t, dq.DiscardedParked(), int64(1),
		"DiscardedParked must count the parked item dropped at Shutdown")
}

// TestParkingLotQueueImpl_Callbacks OnPark/OnUnpark 触发契约：
// 成功才触发，失败不触发；UnparkAll 逐元素按 FIFO 序触发。
func TestParkingLotQueueImpl_Callbacks(t *testing.T) {
	cb := &testParkingLotQueueCallback{}
	config := NewParkingLotQueueConfig().WithCallback(cb)
	config.WithValueIdempotent()
	q := NewParkingLotQueue(config)
	defer q.Shutdown()

	assert.NoError(t, q.Put("a"))
	v, err := q.Get()
	assert.NoError(t, err)
	assert.NoError(t, q.Park(v))
	assert.Equal(t, []any{"a"}, cb.parks)

	// 失败 Park 不触发回调。
	assert.ErrorIs(t, q.Park("nope"), ErrElementNotProcessing)
	assert.Equal(t, []any{"a"}, cb.parks, "failed Park must not fire OnPark")

	assert.True(t, q.Unpark("a"))
	assert.Equal(t, []any{"a"}, cb.unparks)

	// 未命中不触发回调。
	assert.False(t, q.Unpark("nope"))
	assert.Equal(t, []any{"a"}, cb.unparks, "missed Unpark must not fire OnUnpark")

	v, err = q.Get()
	assert.NoError(t, err)
	q.Done(v)

	// UnparkAll 逐元素触发 OnUnpark。
	assert.NoError(t, q.Put("b"))
	assert.NoError(t, q.Put("c"))
	for _, want := range []string{"b", "c"} {
		v, err = q.Get()
		assert.NoError(t, err)
		assert.Equal(t, want, v)
		assert.NoError(t, q.Park(v))
	}
	assert.Equal(t, 2, q.UnparkAll())
	assert.Equal(t, []any{"a", "b", "c"}, cb.unparks,
		"UnparkAll must fire OnUnpark per element in park FIFO order")

	assert.Equal(t, []any{"a", "b", "c"}, cb.puts)
	assert.Equal(t, []any{"a", "a", "b", "c"}, cb.gets)
	assert.Equal(t, []any{"a"}, cb.dones)
}

// TestParkingLotQueueImpl_CallbackFiredOutsideLock 回调锁外触发验证：
// 回调内调用 LenParked/Len 不死锁。
func TestParkingLotQueueImpl_CallbackFiredOutsideLock(t *testing.T) {
	cb := &reentrantParkingLotCallback{}
	config := NewParkingLotQueueConfig().WithCallback(cb)
	config.WithValueIdempotent()
	q := NewParkingLotQueue(config)
	defer q.Shutdown()
	cb.q = q

	assert.NoError(t, q.Put("a"))
	v, err := q.Get()
	assert.NoError(t, err)
	assert.NoError(t, q.Park(v))  // OnPark 内调用 LenParked
	assert.True(t, q.Unpark("a")) // OnUnpark 内调用 Len

	assert.Equal(t, []int{1}, cb.parkObserved, "OnPark must fire after park bookkeeping, outside the lock")
	assert.Equal(t, []int{1}, cb.unparkObserved, "OnUnpark must fire after re-queue, outside the lock")
}

// TestParkingLotQueueImpl_ConfigDefaults nil 配置/回调回退默认；
// WithCallback 同步顶层与嵌套层回调为同一实例。
func TestParkingLotQueueImpl_ConfigDefaults(t *testing.T) {
	c := isParkingLotQueueConfigEffective(nil)
	assert.NotNil(t, c.callback, "nil config falls back to Nop callback")
	nested, ok := c.QueueConfig.callback.(ParkingLotQueueCallback)
	assert.True(t, ok, "nested callback must be the ParkingLotQueueCallback instance")
	assert.Same(t, c.callback, nested, "effective config must sync nested callback")

	c = isParkingLotQueueConfigEffective(NewParkingLotQueueConfig().WithCallback(nil))
	assert.NotNil(t, c.callback, "nil callback falls back to Nop")
	nested, ok = c.QueueConfig.callback.(ParkingLotQueueCallback)
	assert.True(t, ok)
	assert.Same(t, c.callback, nested, "top-level and nested callback must be the same instance")

	cb := &testParkingLotQueueCallback{}
	c = NewParkingLotQueueConfig().WithCallback(cb)
	assert.Same(t, cb, c.callback)
	assert.True(t, c.QueueConfig.callback == QueueCallback(cb),
		"WithCallback must sync the nested QueueConfig callback to the same instance")
}

// TestParkingLotQueueImpl_BasicErrors 基础错误契约：
// 空队列 Get、nil Put、非幂等 parkedSet 为 nil、关停后拒绝。
func TestParkingLotQueueImpl_BasicErrors(t *testing.T) {
	q := NewParkingLotQueue(nil)

	_, err := q.Get()
	assert.ErrorIs(t, err, ErrQueueIsEmpty)

	assert.ErrorIs(t, q.Put(nil), ErrElementIsNil)

	// 非幂等模式 parkedSet 为 nil，Unpark/UnparkAll 安全未命中。
	impl := q.(*parkingLotQueueImpl)
	assert.Nil(t, impl.parkedSet, "parkedSet must stay nil in non-idempotent mode")
	assert.False(t, q.Unpark("nothing"))
	assert.Zero(t, q.UnparkAll())

	assert.NoError(t, q.Put("plain-value"))
	q.Shutdown()

	assert.True(t, q.IsClosed())
	assert.ErrorIs(t, q.Put("after-close"), ErrQueueIsClosed)
	_, err = q.Get()
	assert.ErrorIs(t, err, ErrQueueIsClosed)
	assert.Equal(t, 0, q.Len())
}

// TestParkingLotQueueImpl_ConcurrentParkUnpark 并发混合压力：
// 多生产者 Put、双消费者 Get→(Park|Done)、独立协程周期 UnparkAll。
// 终态全部区域为空。
func TestParkingLotQueueImpl_ConcurrentParkUnpark(t *testing.T) {
	config := NewParkingLotQueueConfig()
	config.WithValueIdempotent()
	q := NewParkingLotQueue(config)
	bq := q.(BlockingGetQueue)

	const producers = 4
	const perProducer = 50
	const total = producers * perProducer
	const consumers = 2

	var doneCount atomic.Int64
	var parkEvents atomic.Int64

	stopUnparker := make(chan struct{})
	var unparkerWg sync.WaitGroup
	unparkerWg.Add(1)
	go func() {
		defer unparkerWg.Done()
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopUnparker:
				return
			case <-ticker.C:
				q.UnparkAll()
			}
		}
	}()

	// consumerLog 为单消费者本地日志。
	type consumerLog struct {
		parkedOnce map[string]bool
		done       int
	}
	logs := make([]*consumerLog, consumers)

	var wgConsumer sync.WaitGroup
	for i := 0; i < consumers; i++ {
		logs[i] = &consumerLog{parkedOnce: make(map[string]bool)}
		wgConsumer.Add(1)
		go func(log *consumerLog) {
			defer wgConsumer.Done()
			for {
				v, err := bq.GetWithContext(context.Background())
				if err != nil {
					return
				}
				s := v.(string)
				seq, convErr := strconv.Atoi(s[strings.IndexByte(s, ':')+1:])
				if convErr != nil {
					t.Errorf("bad value format: %v", v)
					return
				}
				// seq%5==0 时模拟依赖未就绪停放。
				if seq%5 == 0 && !log.parkedOnce[s] {
					log.parkedOnce[s] = true
					if parkErr := q.Park(v); parkErr != nil {
						t.Errorf("Park(%v) failed: %v", v, parkErr)
						return
					}
					parkEvents.Add(1)
					continue
				}
				q.Done(v)
				log.done++
				doneCount.Add(1)
			}
		}(logs[i])
	}

	var wgProducer sync.WaitGroup
	for p := 0; p < producers; p++ {
		wgProducer.Add(1)
		go func(p int) {
			defer wgProducer.Done()
			for seq := 1; seq <= perProducer; seq++ {
				if err := q.Put("p" + strconv.Itoa(p) + ":" + strconv.Itoa(seq)); err != nil {
					t.Errorf("Put failed: %v", err)
					return
				}
			}
		}(p)
	}

	wgProducer.Wait()

	// 所有值最终被 Done。
	assert.Eventually(t, func() bool { return doneCount.Load() == total },
		10*time.Second, 5*time.Millisecond, "all values must be eventually Done")

	close(stopUnparker)
	unparkerWg.Wait()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	assert.NoError(t, q.(DrainableQueue).ShutdownWithDrain(ctx),
		"drain must complete immediately: nothing queued, processing or parked left")

	consumerDone := make(chan struct{})
	go func() {
		wgConsumer.Wait()
		close(consumerDone)
	}()
	select {
	case <-consumerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("consumers did not exit after shutdown")
	}

	assert.Greater(t, parkEvents.Load(), int64(0), "park path must be exercised")

	// 聚合本地日志。
	localDone := 0
	localParks := 0
	for _, log := range logs {
		localDone += log.done
		localParks += len(log.parkedOnce)
	}
	assert.Equal(t, total, localDone, "aggregated local done logs must match total values")
	assert.Equal(t, parkEvents.Load(), int64(localParks), "park events must match local logs")

	// 关停后全部区域为空。
	impl := q.(*parkingLotQueueImpl)
	impl.lock.Lock()
	parkedLen := impl.parked.Len()
	parkedSetLen := impl.parkedSet.Len()
	stateLen := impl.state.Len()
	processingLen := impl.processing.Len()
	listLen := impl.list.Len()
	impl.lock.Unlock()
	assert.Zero(t, parkedLen, "parked chain must be cleared at close")
	assert.Zero(t, parkedSetLen, "parkedSet must be cleared at close")
	assert.Zero(t, stateLen, "state must be cleared at close")
	assert.Zero(t, processingLen, "processing must be cleared at close")
	assert.Zero(t, listLen, "main list must be cleared at close")
	assert.Zero(t, q.LenParked())
}

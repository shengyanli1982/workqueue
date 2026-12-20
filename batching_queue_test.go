package workqueue

import (
	"context"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// batchingIdempotentPanicMsg 是 BatchingQueue 拒绝幂等配置的 panic 文案，
// 复制实现侧文案，经 PanicsWithValue 钉住逐字节一致。
const batchingIdempotentPanicMsg = "workqueue: BatchingQueue does not support WithValueIdempotent: " +
	"the value delivered into the inner queue is a []any batch which is not comparable, " +
	"the idempotent state set's TryAdd on it triggers a runtime panic (hash of unhashable type); " +
	"use Queue, LIFOQueue, DoubleEndedQueue, FairQueue, ParkingLotQueue, " +
	"RetryQueue, LeasedQueue, DeadLetterQueue or TimerQueue for idempotent semantics"

// batchEvent 记录一次 OnBatch 事件（批内容 + 触发来源）。
type batchEvent struct {
	batch   []any
	trigger string
}

// testBatchingQueueCallback 线程安全回调记录器（风格对齐 testCoalescingQueueCallback，
// 但全部事件互斥保护）：OnBatch 可能由 timer goroutine（timeout 触发）或关停方
// goroutine（drain 触发）发出，OnPut 可能来自多个并发生产者——遵守并发断言教训，
// 断言经快照访问器读取，跨 goroutine 场景先建立同步点再聚合断言。
type testBatchingQueueCallback struct {
	mu       sync.Mutex
	puts     []any
	gets     []any
	dones    []any
	batches  []batchEvent
	discards [][]any
}

var _ BatchingQueueCallback = (*testBatchingQueueCallback)(nil)

func (c *testBatchingQueueCallback) OnPut(value any) {
	c.mu.Lock()
	c.puts = append(c.puts, value)
	c.mu.Unlock()
}

func (c *testBatchingQueueCallback) OnGet(value any) {
	c.mu.Lock()
	c.gets = append(c.gets, value)
	c.mu.Unlock()
}

func (c *testBatchingQueueCallback) OnDone(value any) {
	c.mu.Lock()
	c.dones = append(c.dones, value)
	c.mu.Unlock()
}

func (c *testBatchingQueueCallback) OnBatch(batch []any, trigger string) {
	c.mu.Lock()
	c.batches = append(c.batches, batchEvent{batch: batch, trigger: trigger})
	c.mu.Unlock()
}

func (c *testBatchingQueueCallback) OnDiscard(values []any) {
	c.mu.Lock()
	c.discards = append(c.discards, values)
	c.mu.Unlock()
}

// putEvents 返回 OnPut 事件快照。
func (c *testBatchingQueueCallback) putEvents() []any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]any(nil), c.puts...)
}

// getEvents 返回 OnGet 事件快照。
func (c *testBatchingQueueCallback) getEvents() []any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]any(nil), c.gets...)
}

// doneEvents 返回 OnDone 事件快照。
func (c *testBatchingQueueCallback) doneEvents() []any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]any(nil), c.dones...)
}

// batchEvents 返回 OnBatch 事件快照。
func (c *testBatchingQueueCallback) batchEvents() []batchEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]batchEvent(nil), c.batches...)
}

// discardEvents 返回 OnDiscard 事件快照。
func (c *testBatchingQueueCallback) discardEvents() [][]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([][]any(nil), c.discards...)
}

// TestBatchingQueueImpl_SizeTrigger size 触发：Put 锁内同步成批。
// 未攒满 batchSize 时元素停留在 pending（Get 拿不到）；攒满即整批投递，
// 批内保序（=Put 序），OnBatch trigger="size"，OnPut 逐元素触发。
func TestBatchingQueueImpl_SizeTrigger(t *testing.T) {
	cb := &testBatchingQueueCallback{}
	q := NewBatchingQueue(NewBatchingQueueConfig().
		WithBatchSize(3).
		WithBatchTimeout(time.Hour). // 排除 time 触发干扰
		WithCallback(cb))
	defer q.Shutdown()

	assert.NoError(t, q.Put("a"))
	assert.NoError(t, q.Put("b"))
	assert.Equal(t, 2, q.PendingLen(), "elements buffer in pending before batchSize reached")

	_, err := q.Get()
	assert.ErrorIs(t, err, ErrQueueIsEmpty, "no batch is delivered before the size trigger")

	assert.NoError(t, q.Put("c")) // 第 3 个元素锁内同步成批
	assert.Equal(t, 0, q.PendingLen(), "pending must be cleared after batching")

	v, err := q.Get()
	assert.NoError(t, err)
	batch, ok := v.([]any)
	assert.True(t, ok, "Get must return a []any batch")
	assert.Equal(t, []any{"a", "b", "c"}, batch, "intra-batch order must equal Put order")
	q.Done(v)

	_, err = q.Get()
	assert.ErrorIs(t, err, ErrQueueIsEmpty)

	assert.Equal(t, []any{"a", "b", "c"}, cb.putEvents(), "OnPut fires per element")
	events := cb.batchEvents()
	require.Len(t, events, 1, "size trigger forms exactly one batch")
	assert.Equal(t, "size", events[0].trigger)
	assert.Equal(t, []any{"a", "b", "c"}, events[0].batch)
}

// TestBatchingQueueImpl_TimeoutTrigger time 触发：首元素进空 pending 开窗计时，
// 窗口到期整批投递（trigger="timeout"），阻塞消费者被自动唤醒。
func TestBatchingQueueImpl_TimeoutTrigger(t *testing.T) {
	cb := &testBatchingQueueCallback{}
	q := NewBatchingQueue(NewBatchingQueueConfig().
		WithBatchSize(100). // 排除 size 触发干扰
		WithBatchTimeout(50 * time.Millisecond).
		WithCallback(cb))
	defer q.Shutdown()

	bq := q.(BlockingGetQueue)
	assert.NoError(t, q.Put("solo"))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	v, err := bq.GetWithContext(ctx)
	assert.NoError(t, err, "blocking Get must wake when the timeout batch is ready")
	assert.Equal(t, []any{"solo"}, v)
	q.Done(v)

	// OnBatch 由 timer goroutine 锁外触发，可能晚于消费者返回——Eventually 建立同步点。
	assert.Eventually(t, func() bool { return len(cb.batchEvents()) == 1 },
		time.Second, 5*time.Millisecond)
	require.Len(t, cb.batchEvents(), 1)
	assert.Equal(t, "timeout", cb.batchEvents()[0].trigger)
}

// TestBatchingQueueImpl_TimeoutWindowOpensAtFirstElement 首元素开窗语义
// （对齐 kafka-go linger.ms）：t0 Put 第一个元素，t0+100ms Put 第二个；
// 窗口从首元素起算应在 ~t0+300ms 到期成批。若（错误地）从第二个元素
// 起算或被其延长，到期时刻 >= t0+400ms——以 380ms 上界区分两种语义。
func TestBatchingQueueImpl_TimeoutWindowOpensAtFirstElement(t *testing.T) {
	cb := &testBatchingQueueCallback{}
	q := NewBatchingQueue(NewBatchingQueueConfig().
		WithBatchSize(100).
		WithBatchTimeout(300 * time.Millisecond).
		WithCallback(cb))
	defer q.Shutdown()

	bq := q.(BlockingGetQueue)

	start := time.Now()
	assert.NoError(t, q.Put("first"))
	time.Sleep(100 * time.Millisecond)
	assert.NoError(t, q.Put("second"))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	v, err := bq.GetWithContext(ctx)
	elapsed := time.Since(start)

	assert.NoError(t, err)
	assert.Equal(t, []any{"first", "second"}, v, "both elements must land in the same window batch")
	assert.Less(t, elapsed, 380*time.Millisecond,
		"window must open at the FIRST element (~300ms), not extend from the second (~400ms+)")

	assert.Eventually(t, func() bool { return len(cb.batchEvents()) == 1 },
		time.Second, 5*time.Millisecond)
	require.Len(t, cb.batchEvents(), 1)
	assert.Equal(t, "timeout", cb.batchEvents()[0].trigger)
}

// TestBatchingQueueImpl_ManualFlush manual 触发：pending 非空时 Flush 返回 true
// 并整批投递（trigger="flush"）；pending 为空返回 false，重复调用幂等安全。
func TestBatchingQueueImpl_ManualFlush(t *testing.T) {
	cb := &testBatchingQueueCallback{}
	q := NewBatchingQueue(NewBatchingQueueConfig().
		WithBatchSize(10).
		WithBatchTimeout(time.Hour).
		WithCallback(cb))
	defer q.Shutdown()

	assert.False(t, q.Flush(), "Flush on empty pending must return false")

	assert.NoError(t, q.Put("a"))
	assert.NoError(t, q.Put("b"))
	assert.Equal(t, 2, q.PendingLen())

	assert.True(t, q.Flush(), "Flush with pending elements must form a batch")
	assert.False(t, q.Flush(), "Flush is idempotent: pending is empty again")
	assert.Equal(t, 0, q.PendingLen())

	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, []any{"a", "b"}, v)
	q.Done(v)

	events := cb.batchEvents()
	require.Len(t, events, 1)
	assert.Equal(t, "flush", events[0].trigger)
}

// TestBatchingQueueImpl_MultiBatchFIFO 多批 FIFO 保序：批间序=成批序、
// 批内序=Put 序；size 批与 manual 批混合场景下消费顺序稳定。
func TestBatchingQueueImpl_MultiBatchFIFO(t *testing.T) {
	cb := &testBatchingQueueCallback{}
	q := NewBatchingQueue(NewBatchingQueueConfig().
		WithBatchSize(2).
		WithBatchTimeout(time.Hour).
		WithCallback(cb))
	defer q.Shutdown()

	// 批1 [a,b]、批2 [c,d] 由 size 触发；批3 [e] 由 manual Flush 触发。
	for _, v := range []string{"a", "b", "c", "d"} {
		assert.NoError(t, q.Put(v))
	}
	assert.NoError(t, q.Put("e"))
	assert.True(t, q.Flush())

	v1, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, []any{"a", "b"}, v1)
	q.Done(v1)

	v2, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, []any{"c", "d"}, v2)
	q.Done(v2)

	v3, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, []any{"e"}, v3)
	q.Done(v3)

	_, err = q.Get()
	assert.ErrorIs(t, err, ErrQueueIsEmpty)

	triggers := make([]string, 0, 3)
	for _, e := range cb.batchEvents() {
		triggers = append(triggers, e.trigger)
	}
	assert.Equal(t, []string{"size", "size", "flush"}, triggers,
		"batch delivery order must equal batch formation order")
}

// TestBatchingQueueImpl_DoneWholeBatch Done=整批确认（直接委托内层）：
// drainTracking 下内层以批为粒度追踪在途——Get +1、Done(batch) -1；
// 外层 OnGet/OnDone 收到的是整批值（值域为批）。
func TestBatchingQueueImpl_DoneWholeBatch(t *testing.T) {
	cb := &testBatchingQueueCallback{}
	config := NewBatchingQueueConfig().
		WithBatchSize(2).
		WithBatchTimeout(time.Hour).
		WithCallback(cb)
	config.WithDrainTracking() // 内层按批粒度追踪在途计数
	q := NewBatchingQueue(config)
	defer q.Shutdown()

	assert.NoError(t, q.Put("a"))
	assert.NoError(t, q.Put("b"))

	v, err := q.Get()
	require.NoError(t, err)
	batch, ok := v.([]any)
	require.True(t, ok, "Get must return a []any batch")

	inner := q.(*batchingQueueImpl).Queue.(*queueImpl)
	assert.Equal(t, int64(1), inner.inFlight.Load(),
		"Get treats the whole batch as ONE in-flight inner element")

	q.Done(batch) // 整批确认
	assert.Equal(t, int64(0), inner.inFlight.Load(), "Done confirms the whole batch at once")

	assert.Equal(t, []any{batch}, cb.getEvents(), "outer OnGet receives the batch value")
	assert.Equal(t, []any{batch}, cb.doneEvents(), "outer OnDone receives the batch value")
}

// TestBatchingQueueImpl_LenAndPendingLen Len=pending 元素数+内层批数；
// PendingLen 单独反映待批缓冲。
func TestBatchingQueueImpl_LenAndPendingLen(t *testing.T) {
	q := NewBatchingQueue(NewBatchingQueueConfig().
		WithBatchSize(3).
		WithBatchTimeout(time.Hour))
	defer q.Shutdown()

	assert.Equal(t, 0, q.Len())
	assert.Equal(t, 0, q.PendingLen())

	assert.NoError(t, q.Put("a"))
	assert.NoError(t, q.Put("b"))
	assert.Equal(t, 2, q.PendingLen())
	assert.Equal(t, 2, q.Len(), "Len = pending elements + inner batches (0 batches)")

	assert.NoError(t, q.Put("c")) // size 触发：内层 1 批、pending 清空
	assert.Equal(t, 0, q.PendingLen())
	assert.Equal(t, 1, q.Len(), "a formed batch counts as ONE inner element")

	assert.NoError(t, q.Put("d"))
	assert.Equal(t, 1, q.PendingLen())
	assert.Equal(t, 2, q.Len(), "1 pending element + 1 inner batch")

	v, err := q.Get()
	assert.NoError(t, err)
	q.Done(v)
	assert.Equal(t, 1, q.Len(), "only the pending element remains after consuming the batch")
}

// TestBatchingQueueImpl_GetWithContextBlocksUntilBatchReady 钉住"缓冲期阻塞、
// 批就绪自动唤醒"零额外代码天然支持：消费者阻塞在内层 GetWithContext
// （内层无元素），成批投递内层时由内层 broadcast 机制自然唤醒。
func TestBatchingQueueImpl_GetWithContextBlocksUntilBatchReady(t *testing.T) {
	t.Run("WakesUpOnSizeFlush", func(t *testing.T) {
		q := NewBatchingQueue(NewBatchingQueueConfig().
			WithBatchSize(2).
			WithBatchTimeout(time.Hour))
		defer q.Shutdown()

		bq := q.(BlockingGetQueue)
		started := make(chan struct{})
		ch := make(chan any, 1)
		go func() {
			close(started)
			v, err := bq.GetWithContext(context.Background())
			if err == nil {
				ch <- v
			}
		}()

		<-started
		// 确保等待者完成注册后再 Put，构造"先等待后入队"的唤醒路径。
		time.Sleep(20 * time.Millisecond)

		assert.NoError(t, q.Put("a")) // 缓冲期：不得唤醒
		select {
		case v := <-ch:
			t.Fatalf("GetWithContext must stay blocked while buffering, got %v", v)
		case <-time.After(50 * time.Millisecond):
		}

		assert.NoError(t, q.Put("b")) // size 成批 → 内层 broadcast 唤醒
		select {
		case v := <-ch:
			assert.Equal(t, []any{"a", "b"}, v)
			q.Done(v)
		case <-time.After(2 * time.Second):
			t.Fatal("GetWithContext did not wake after batch ready: lost wakeup")
		}
	})

	t.Run("WakesUpOnTimeoutFlush", func(t *testing.T) {
		q := NewBatchingQueue(NewBatchingQueueConfig().
			WithBatchSize(100).
			WithBatchTimeout(50 * time.Millisecond))
		defer q.Shutdown()

		bq := q.(BlockingGetQueue)

		started := make(chan struct{})
		ch := make(chan any, 1)
		go func() {
			close(started)
			v, err := bq.GetWithContext(context.Background())
			if err == nil {
				ch <- v
			}
		}()

		<-started
		time.Sleep(10 * time.Millisecond)
		assert.NoError(t, q.Put("solo")) // 开窗计时

		select {
		case v := <-ch:
			assert.Equal(t, []any{"solo"}, v, "timeout batch must wake the blocking consumer")
			q.Done(v)
		case <-time.After(2 * time.Second):
			t.Fatal("GetWithContext did not wake after timeout batch: lost wakeup")
		}
	})
}

// TestBatchingQueueImpl_ShutdownDiscardsPending 立即关停：丢弃 pending 缓冲、
// discardedPending 计数、OnDiscard 携带被丢元素（Put 序）；关停后 Put 拒绝、
// Flush 安全 no-op；Shutdown 幂等（重复调用不重复计数、不重复回调）。
func TestBatchingQueueImpl_ShutdownDiscardsPending(t *testing.T) {
	cb := &testBatchingQueueCallback{}
	q := NewBatchingQueue(NewBatchingQueueConfig().
		WithBatchSize(10).
		WithBatchTimeout(time.Hour).
		WithCallback(cb))

	for _, v := range []string{"a", "b", "c"} {
		assert.NoError(t, q.Put(v))
	}
	assert.Equal(t, 3, q.PendingLen())

	q.Shutdown()

	assert.True(t, q.IsClosed())
	dq := q.(interface{ DiscardedPending() int64 })
	assert.Equal(t, int64(3), dq.DiscardedPending(),
		"pending elements must be discarded and counted at close")

	discards := cb.discardEvents()
	require.Len(t, discards, 1, "OnDiscard fires once with the dropped pending")
	assert.Equal(t, []any{"a", "b", "c"}, discards[0])

	assert.ErrorIs(t, q.Put("d"), ErrQueueIsClosed, "Put after Shutdown must be rejected")
	assert.Equal(t, 0, q.PendingLen())
	assert.False(t, q.Flush(), "Flush after Shutdown is a safe no-op")

	// Shutdown 幂等：timer goroutine 已经 wg.Wait 等待退出，重复调用安全。
	q.Shutdown()
	q.Shutdown()
	assert.Equal(t, int64(3), dq.DiscardedPending(), "repeated Shutdown must not double-count")
	assert.Len(t, cb.discardEvents(), 1, "repeated Shutdown must not refire OnDiscard")
}

// TestBatchingQueueImpl_ShutdownWithDrainForcesBatch 优雅关停：先置 draining
// 拒新 Put，再强制成批（trigger="drain"）投递内层，批可被消费者取到
// （不丢数据）；drain 判定零改动（批已是内层普通元素）。
func TestBatchingQueueImpl_ShutdownWithDrainForcesBatch(t *testing.T) {
	cb := &testBatchingQueueCallback{}
	q := NewBatchingQueue(NewBatchingQueueConfig().
		WithBatchSize(10).
		WithBatchTimeout(time.Hour).
		WithCallback(cb))

	for _, v := range []string{"a", "b", "c"} {
		assert.NoError(t, q.Put(v))
	}

	drained := make(chan error, 1)
	go func() {
		drained <- q.(DrainableQueue).ShutdownWithDrain(context.Background())
	}()

	// drain 已强制成批入内层：消费者阻塞路径必须能取到全部数据。
	bq := q.(BlockingGetQueue)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	v, err := bq.GetWithContext(ctx)
	assert.NoError(t, err)
	assert.Equal(t, []any{"a", "b", "c"}, v,
		"drain must force-form the pending batch: no data loss")
	q.Done(v)

	select {
	case err := <-drained:
		assert.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("ShutdownWithDrain did not complete after the forced batch was consumed")
	}

	assert.True(t, q.IsClosed())
	assert.True(t, q.(DrainingQueue).IsDraining(), "drain completed: both flags true")
	assert.ErrorIs(t, q.Put("d"), ErrQueueIsClosed)
	assert.Zero(t, q.Len())
	assert.Equal(t, int64(0), q.(interface{ DiscardedPending() int64 }).DiscardedPending(),
		"drain path must not discard anything")

	// OnBatch(drain) 由关停方 goroutine 触发——Eventually 建立同步点后断言。
	assert.Eventually(t, func() bool {
		events := cb.batchEvents()
		return len(events) == 1 && events[0].trigger == "drain"
	}, time.Second, 5*time.Millisecond, "forced batch must fire OnBatch with trigger=drain")
}

// TestBatchingQueueImpl_RejectsIdempotentConfig 钉住构造期 fail-fast：
// 批值 []any 不可比较，幂等集合 state.TryAdd(batch) 将触发 runtime panic。
func TestBatchingQueueImpl_RejectsIdempotentConfig(t *testing.T) {
	config := NewBatchingQueueConfig()
	config.WithValueIdempotent()

	assert.PanicsWithValue(t, batchingIdempotentPanicMsg,
		func() { NewBatchingQueue(config) },
	)
}

// TestBatchingQueueImpl_ConfigDefaults nil 配置/nil 回调/非法阈值回退默认；
// 钉住回调接线的文档化偏差：WithCallback 只设外层，内层保持基础 Nop
// （内层值域是批、外层值域是元素，同步会导致 OnPut 双重语义混乱）。
func TestBatchingQueueImpl_ConfigDefaults(t *testing.T) {
	c := isBatchingQueueConfigEffective(nil)
	assert.NotNil(t, c.callback, "nil config falls back to Nop callback")
	assert.Equal(t, 100, c.batchSize, "nil config falls back to default batchSize")
	assert.Equal(t, time.Second, c.batchTimeout, "nil config falls back to default batchTimeout")

	c = isBatchingQueueConfigEffective(NewBatchingQueueConfig().WithBatchSize(0).WithBatchTimeout(-1))
	assert.Equal(t, 100, c.batchSize, "batchSize<=0 falls back to default")
	assert.Equal(t, time.Second, c.batchTimeout, "batchTimeout<=0 falls back to default")

	c = isBatchingQueueConfigEffective(NewBatchingQueueConfig().WithCallback(nil))
	assert.NotNil(t, c.callback, "nil callback falls back to Nop")

	cb := &testBatchingQueueCallback{}
	c = NewBatchingQueueConfig().WithCallback(cb)
	assert.Same(t, cb, c.callback, "WithCallback sets the outer callback")
	assert.NotSame(t, cb, c.QueueConfig.callback,
		"WithCallback must NOT sync the nested QueueConfig callback (documented deviation)")
	_, isBaseNop := c.QueueConfig.callback.(*queueCallbackImpl)
	assert.True(t, isBaseNop, "nested callback stays the base Nop instance")
}

// TestBatchingQueueImpl_BasicErrors nil Put、空队列 Get、关停后 Put/Get/Flush
// 的错误契约（对齐 queueImpl.Put 现状：fast-path closed/draining 先于 nil 检查）。
func TestBatchingQueueImpl_BasicErrors(t *testing.T) {
	q := NewBatchingQueue(nil)
	defer q.Shutdown()

	assert.ErrorIs(t, q.Put(nil), ErrElementIsNil)

	_, err := q.Get()
	assert.ErrorIs(t, err, ErrQueueIsEmpty, "fresh queue: no pending, no inner batch")

	assert.NoError(t, q.Put("plain"))
	q.Shutdown()

	assert.True(t, q.IsClosed())
	assert.ErrorIs(t, q.Put("after-close"), ErrQueueIsClosed)
	assert.ErrorIs(t, q.Put(nil), ErrQueueIsClosed, "closed check precedes nil check")
	_, err = q.Get()
	assert.ErrorIs(t, err, ErrQueueIsClosed)
}

// TestBatchingQueueImpl_NoGoroutineLeak timer goroutine 无泄漏：Shutdown 内部
// 经 once/close(closed)/wg.Wait 三件套等待 goroutine 恰好一次退出，返回后
// goroutine 数回落（含开窗状态下被关停的队列）。
func TestBatchingQueueImpl_NoGoroutineLeak(t *testing.T) {
	before := runtime.NumGoroutine()

	const rounds = 20
	queues := make([]BatchingQueue, 0, rounds)
	for i := 0; i < rounds; i++ {
		queues = append(queues, NewBatchingQueue(NewBatchingQueueConfig().
			WithBatchTimeout(10*time.Millisecond)))
	}
	// 部分队列带 pending（开窗状态）、部分已 Flush，覆盖多种 goroutine 退出路径。
	for i, q := range queues {
		assert.NoError(t, q.Put(i))
		if i%2 == 0 {
			assert.True(t, q.Flush())
		}
	}
	for _, q := range queues {
		q.Shutdown()
	}

	assert.Eventually(t, func() bool {
		return runtime.NumGoroutine() <= before+1
	}, 2*time.Second, 10*time.Millisecond,
		"all timer goroutines must exit after Shutdown returns (wg.Wait inside)")
}

// TestBatchingQueueImpl_ConcurrentStorm 并发 Put+Flush+Get+Shutdown（-race 靶场）：
// 4 生产者 × 250 元素高频 Put，batchSize=7 频繁 size 成批、batchTimeout=5ms 覆盖
// timeout 路径、独立 goroutine 周期 Flush 覆盖 manual 路径与锁竞争；单消费者阻塞
// 收集——单消费者本地日志即全局批投递序（遵守并发断言教训：多消费者时跨日志
// 无全局序保证，此处以单消费者换取批间序可断言）。
// 不变量：
//  1. 不丢不重：消费总量 == 生产总量，且每生产者 seq 严格递增终于 250
//     （递增子序列 + 总量守恒 => 每 key 恰消费 1..250 各一次）；
//  2. 保序：pendingLock 串行 append + 锁序单向成批 => 每生产者的 seq
//     沿消费流构成严格递增子序列；
//  3. 关停前全部消费完毕：DiscardedPending==0、PendingLen==0。
func TestBatchingQueueImpl_ConcurrentStorm(t *testing.T) {
	q := NewBatchingQueue(NewBatchingQueueConfig().
		WithBatchSize(7).
		WithBatchTimeout(5 * time.Millisecond))
	bq := q.(BlockingGetQueue)

	const producers = 4
	const perProducer = 250
	const total = producers * perProducer

	// consumedCount 供测试主 goroutine 轮询（原子读，免锁跨 goroutine 安全）。
	var consumedCount atomic.Int64

	// stormLog 为单消费者本地日志：仅消费者 goroutine 写入，
	// 经 consumerDone 关闭建立 happens-before 后聚合断言（免锁）。
	type stormLog struct {
		consumed   int
		violations int
		lastSeq    map[string]int
	}
	log := &stormLog{lastSeq: make(map[string]int)}

	consumerDone := make(chan struct{})
	go func() {
		defer close(consumerDone)
		for {
			v, err := bq.GetWithContext(context.Background())
			if err != nil {
				return // 关停后退出
			}
			batch := v.([]any)
			for _, item := range batch {
				s := item.(string) // 形如 "kP:SEQ"
				sep := strings.IndexByte(s, ':')
				key, seqStr := s[:sep], s[sep+1:]
				seq, convErr := strconv.Atoi(seqStr)
				if convErr != nil {
					continue
				}
				if last, ok := log.lastSeq[key]; ok && seq <= last {
					log.violations++
				}
				log.lastSeq[key] = seq
				log.consumed++
			}
			consumedCount.Add(int64(len(batch)))
			q.Done(v)
		}
	}()

	// 周期手动 Flush：与 Put/timeout 成批并发竞争 pendingLock（-race 靶场）。
	stopFlusher := make(chan struct{})
	flusherDone := make(chan struct{})
	go func() {
		defer close(flusherDone)
		for {
			select {
			case <-stopFlusher:
				return
			default:
			}
			q.Flush()
			time.Sleep(time.Millisecond)
		}
	}()

	var wgProducer sync.WaitGroup
	for p := 0; p < producers; p++ {
		wgProducer.Add(1)
		// goroutine 以参数传入循环变量，与既有测试风格一致。
		go func(p int) {
			defer wgProducer.Done()
			key := "k" + strconv.Itoa(p)
			for seq := 1; seq <= perProducer; seq++ {
				if err := q.Put(key + ":" + strconv.Itoa(seq)); err != nil {
					return
				}
			}
		}(p)
	}
	wgProducer.Wait()

	// 等待消费追平生产（全部元素已成批并被消费），再收敛关停。
	deadline := time.Now().Add(10 * time.Second)
	for consumedCount.Load() < total && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	assert.EqualValues(t, total, consumedCount.Load(),
		"every produced element must be batched and consumed before shutdown")

	close(stopFlusher)
	<-flusherDone

	q.Shutdown()

	select {
	case <-consumerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("consumer did not exit after Shutdown")
	}

	// consumerDone 关闭建立 happens-before，聚合读取本地日志免锁安全。
	assert.Zero(t, log.violations,
		"per-producer seqs must be strictly increasing along the batch stream")
	assert.Equal(t, total, log.consumed)
	for p := 0; p < producers; p++ {
		key := "k" + strconv.Itoa(p)
		assert.Equal(t, perProducer, log.lastSeq[key],
			"producer %s must have all %d elements consumed in order", key, perProducer)
	}
	assert.Equal(t, int64(0), q.(interface{ DiscardedPending() int64 }).DiscardedPending())
	assert.Zero(t, q.PendingLen())
}

// batchingInnerCallbackPanicMsg 是 BatchingQueue 拒绝内层回调配置的 panic 文案，
// 复制实现侧文案，经 PanicsWithValue 钉住逐字节一致。
const batchingInnerCallbackPanicMsg = "workqueue: BatchingQueue does not allow configuring the embedded QueueConfig callback: " +
	"the inner queue callback must stay the base Nop implementation; " +
	"a non-Nop inner callback fires during batch delivery while the outer pendingLock is still held " +
	"(lock order pendingLock -> inner lock is one-way), so any call back into Put/Flush/Len/PendingLen " +
	"deadlocks on the non-reentrant mutex; " +
	"use BatchingQueueConfig.WithCallback to receive batching events"

// TestBatchingQueueImpl_RejectsInnerCallbackConfig 钉住构造期 fail-fast（P2-CORR-1）：
// 经内嵌 QueueConfig.WithCallback（公开 API）设置的非基础 Nop 内层回调被 panic 拒绝，
// 关闭"持 pendingLock 成批路径触发用户回调 → 回调重入取 pendingLock → sync.Mutex
// 不可重入死锁"的绕过窗口。显式设置基础 Nop 实例为内层回调合法（行为等价默认接线）。
func TestBatchingQueueImpl_RejectsInnerCallbackConfig(t *testing.T) {
	t.Run("NonNopInnerCallbackPanics", func(t *testing.T) {
		config := NewBatchingQueueConfig()
		config.QueueConfig.WithCallback(&testBatchingQueueCallback{})

		assert.PanicsWithValue(t, batchingInnerCallbackPanicMsg,
			func() { NewBatchingQueue(config) },
			"constructor must fail fast on a non-Nop inner queue callback")
	})

	t.Run("ExplicitBaseNopIsAllowed", func(t *testing.T) {
		config := NewBatchingQueueConfig()
		config.QueueConfig.WithCallback(NewNopQueueCallbackImpl())

		q := NewBatchingQueue(config)
		defer q.Shutdown()
		assert.NoError(t, q.Put("x"))
	})
}

// reentrantInnerCallback 内层队列回调：OnPut 触发即回调外层 Flush（pendingLock
// 重入），先经 entered 通道向测试方报告回调已被触发（一次性 close 语义）。
// 仅用于死锁窗口复现测试。
type reentrantInnerCallback struct {
	entered chan struct{}
	flush   func() bool
}

var _ QueueCallback = (*reentrantInnerCallback)(nil)

func (c *reentrantInnerCallback) OnPut(any) {
	close(c.entered)
	c.flush()
}

func (c *reentrantInnerCallback) OnGet(any)  {}
func (c *reentrantInnerCallback) OnDone(any) {}

// TestBatchingQueueImpl_InnerCallbackReentryDeadlockWindow 复现并钉住 P2-CORR-1
// 的底层接线风险（超时保护，禁止裸死锁挂死测试进程）：内层回调非 Nop 时，
// size 触发路径 Put -> flushPendingLocked（持 pendingLock）-> 内层 Put -> 内层
// OnPut（此刻 pendingLock 仍持有）-> 回调内调用 Flush -> pendingLock.Lock 重入
// -> sync.Mutex 不可重入 -> 确定性死锁。
// 本测试经直接构造 impl 绕过 NewBatchingQueue 的构造期 panic 门（该门正是
// 针对本风险的防御），复现死锁证据以证明门的必要性；若未来接线重构（内层
// 回调移出 pendingLock 临界区）使 Put 正常返回，本测试将失败——提示构造期
// 门可随之放宽。死锁 goroutine 永久滞留（持锁阻塞），进程退出不受影响。
func TestBatchingQueueImpl_InnerCallbackReentryDeadlockWindow(t *testing.T) {
	var q *batchingQueueImpl
	inner := &reentrantInnerCallback{
		entered: make(chan struct{}, 1),
		flush:   func() bool { return q.Flush() },
	}

	// 直接构造（镜像 NewBatchingQueue 主体，跳过 panic 门与 timer goroutine——
	// size 触发路径不依赖 timer）。
	config := isBatchingQueueConfigEffective(
		NewBatchingQueueConfig().WithBatchSize(1).WithBatchTimeout(time.Hour))
	config.QueueConfig.WithCallback(inner)
	q = &batchingQueueImpl{
		Queue:   NewQueue(&config.QueueConfig),
		config:  config,
		pending: make([]any, 0, 1),
		wake:    make(chan struct{}, 1),
		closed:  make(chan struct{}),
	}

	putDone := make(chan error, 1)
	go func() { putDone <- q.Put("x") }()

	// 死锁复现必须带超时保护：回调已触发 + Put 在超时窗口内未返回 = 重入死锁。
	select {
	case <-inner.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("inner OnPut was never fired: size trigger did not deliver the batch")
	}

	select {
	case err := <-putDone:
		t.Fatalf("expected the reentrant inner callback to deadlock, Put returned: %v", err)
	case <-time.After(500 * time.Millisecond):
		// 死锁复现成功：Put goroutine 持 pendingLock 阻塞在重入 Lock()。
	}
}

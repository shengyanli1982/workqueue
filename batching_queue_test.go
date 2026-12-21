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

// batchingIdempotentPanicMsg BatchingQueue 拒绝幂等配置的 panic 文案。
const batchingIdempotentPanicMsg = "workqueue: BatchingQueue does not support WithValueIdempotent: " +
	"the value delivered into the inner queue is a []any batch which is not comparable, " +
	"the idempotent state set's TryAdd on it triggers a runtime panic (hash of unhashable type); " +
	"use Queue, LIFOQueue, DoubleEndedQueue, FairQueue, ParkingLotQueue, " +
	"RetryQueue, LeasedQueue, DeadLetterQueue or TimerQueue for idempotent semantics"

// batchEvent 记录一次 OnBatch 事件。
type batchEvent struct {
	batch   []any
	trigger string
}

// testBatchingQueueCallback 线程安全回调记录器，全部事件互斥保护。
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

// putEvents 返回 OnPut 快照。
func (c *testBatchingQueueCallback) putEvents() []any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]any(nil), c.puts...)
}

// getEvents 返回 OnGet 快照。
func (c *testBatchingQueueCallback) getEvents() []any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]any(nil), c.gets...)
}

// doneEvents 返回 OnDone 快照。
func (c *testBatchingQueueCallback) doneEvents() []any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]any(nil), c.dones...)
}

// batchEvents 返回 OnBatch 快照。
func (c *testBatchingQueueCallback) batchEvents() []batchEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]batchEvent(nil), c.batches...)
}

// discardEvents 返回 OnDiscard 快照。
func (c *testBatchingQueueCallback) discardEvents() [][]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([][]any(nil), c.discards...)
}

// TestBatchingQueueImpl_SizeTrigger size 触发成批：攒满 batchSize 即投递，
// 批内保序，trigger="size"。
func TestBatchingQueueImpl_SizeTrigger(t *testing.T) {
	cb := &testBatchingQueueCallback{}
	q := NewBatchingQueue(NewBatchingQueueConfig().
		WithBatchSize(3).
		WithBatchTimeout(time.Hour).
		WithCallback(cb))
	defer q.Shutdown()

	assert.NoError(t, q.Put("a"))
	assert.NoError(t, q.Put("b"))
	assert.Equal(t, 2, q.PendingLen(), "elements buffer in pending before batchSize reached")

	_, err := q.Get()
	assert.ErrorIs(t, err, ErrQueueIsEmpty, "no batch is delivered before the size trigger")

	assert.NoError(t, q.Put("c")) // 攒满成批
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

// TestBatchingQueueImpl_TimeoutTrigger timeout 触发：首元素开窗计时，
// 窗口到期整批投递，阻塞消费者被唤醒。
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

	// OnBatch 由 timer goroutine 触发。
	assert.Eventually(t, func() bool { return len(cb.batchEvents()) == 1 },
		time.Second, 5*time.Millisecond)
	require.Len(t, cb.batchEvents(), 1)
	assert.Equal(t, "timeout", cb.batchEvents()[0].trigger)
}

// TestBatchingQueueImpl_TimeoutWindowOpensAtFirstElement 窗口从首元素起算，
// 不被后续元素延长。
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

// TestBatchingQueueImpl_ManualFlush Flush 触发成批：pending 非空时投递，
// trigger="flush"；为空返回 false。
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

// TestBatchingQueueImpl_MultiBatchFIFO 多批 FIFO 保序：批间序=成批序，
// 批内序=Put 序。
func TestBatchingQueueImpl_MultiBatchFIFO(t *testing.T) {
	cb := &testBatchingQueueCallback{}
	q := NewBatchingQueue(NewBatchingQueueConfig().
		WithBatchSize(2).
		WithBatchTimeout(time.Hour).
		WithCallback(cb))
	defer q.Shutdown()

	// 批1 [a,b]、批2 [c,d] 由 size 触发；批3 [e] 由 Flush 触发。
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

// TestBatchingQueueImpl_DoneWholeBatch Done 整批确认：
// 内层以批为粒度追踪在途，Get +1，Done -1。
func TestBatchingQueueImpl_DoneWholeBatch(t *testing.T) {
	cb := &testBatchingQueueCallback{}
	config := NewBatchingQueueConfig().
		WithBatchSize(2).
		WithBatchTimeout(time.Hour).
		WithCallback(cb)
	config.WithDrainTracking()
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

	q.Done(batch)
	assert.Equal(t, int64(0), inner.inFlight.Load(), "Done confirms the whole batch at once")

	assert.Equal(t, []any{batch}, cb.getEvents(), "outer OnGet receives the batch value")
	assert.Equal(t, []any{batch}, cb.doneEvents(), "outer OnDone receives the batch value")
}

// TestBatchingQueueImpl_LenAndPendingLen Len=pending 元素数+内层批数。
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

	assert.NoError(t, q.Put("c")) // size 触发成批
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

// TestBatchingQueueImpl_GetWithContextBlocksUntilBatchReady 缓冲期阻塞，
// 批就绪自动唤醒。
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
		time.Sleep(20 * time.Millisecond) // 确保等待者已注册

		assert.NoError(t, q.Put("a")) // 缓冲期不得唤醒
		select {
		case v := <-ch:
			t.Fatalf("GetWithContext must stay blocked while buffering, got %v", v)
		case <-time.After(50 * time.Millisecond):
		}

		assert.NoError(t, q.Put("b")) // size 成批唤醒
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
		assert.NoError(t, q.Put("solo"))

		select {
		case v := <-ch:
			assert.Equal(t, []any{"solo"}, v, "timeout batch must wake the blocking consumer")
			q.Done(v)
		case <-time.After(2 * time.Second):
			t.Fatal("GetWithContext did not wake after timeout batch: lost wakeup")
		}
	})
}

// TestBatchingQueueImpl_ShutdownDiscardsPending 立即关停丢弃 pending，
// OnDiscard 触发；关停后 Put 拒绝，Flush no-op；Shutdown 幂等。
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

	// Shutdown 幂等验证。
	q.Shutdown()
	q.Shutdown()
	assert.Equal(t, int64(3), dq.DiscardedPending(), "repeated Shutdown must not double-count")
	assert.Len(t, cb.discardEvents(), 1, "repeated Shutdown must not refire OnDiscard")
}

// TestBatchingQueueImpl_ShutdownWithDrainForcesBatch 优雅关停：
// 强制成批（trigger="drain"）投递，不丢数据。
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

	// drain 已强制成批。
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

	// OnBatch(drain) 验证。
	assert.Eventually(t, func() bool {
		events := cb.batchEvents()
		return len(events) == 1 && events[0].trigger == "drain"
	}, time.Second, 5*time.Millisecond, "forced batch must fire OnBatch with trigger=drain")
}

// TestBatchingQueueImpl_RejectsIdempotentConfig 构造期 fail-fast：
// 批值 []any 不可比较，与幂等不兼容。
func TestBatchingQueueImpl_RejectsIdempotentConfig(t *testing.T) {
	config := NewBatchingQueueConfig()
	config.WithValueIdempotent()

	assert.PanicsWithValue(t, batchingIdempotentPanicMsg,
		func() { NewBatchingQueue(config) },
	)
}

// TestBatchingQueueImpl_ConfigDefaults nil 配置/回调/非法阈值回退默认；
// WithCallback 只设外层，内层保持 Nop。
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

// TestBatchingQueueImpl_BasicErrors nil Put、空队列 Get、关停后拒绝。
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

// TestBatchingQueueImpl_NoGoroutineLeak Shutdown 后 timer goroutine 无泄漏。
func TestBatchingQueueImpl_NoGoroutineLeak(t *testing.T) {
	before := runtime.NumGoroutine()

	const rounds = 20
	queues := make([]BatchingQueue, 0, rounds)
	for i := 0; i < rounds; i++ {
		queues = append(queues, NewBatchingQueue(NewBatchingQueueConfig().
			WithBatchTimeout(10*time.Millisecond)))
	}
	// 覆盖多种 goroutine 退出路径。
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

// TestBatchingQueueImpl_ConcurrentStorm 并发压力：多生产者高频 Put，
// 单消费者收集，周期 Flush 竞争。不丢不重、保序、关停前全部消费。
func TestBatchingQueueImpl_ConcurrentStorm(t *testing.T) {
	q := NewBatchingQueue(NewBatchingQueueConfig().
		WithBatchSize(7).
		WithBatchTimeout(5 * time.Millisecond))
	bq := q.(BlockingGetQueue)

	const producers = 4
	const perProducer = 250
	const total = producers * perProducer

	// consumedCount 供主 goroutine 轮询。
	var consumedCount atomic.Int64

	// stormLog 为单消费者本地日志。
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

	// 周期 Flush 竞争。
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

	// 等待消费追平生产。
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

	// 聚合本地日志。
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

// batchingInnerCallbackPanicMsg BatchingQueue 拒绝内层回调配置的 panic 文案。
const batchingInnerCallbackPanicMsg = "workqueue: BatchingQueue does not allow configuring the embedded QueueConfig callback: " +
	"the inner queue callback must stay the base Nop implementation; " +
	"a non-Nop inner callback fires during batch delivery while the outer pendingLock is still held " +
	"(lock order pendingLock -> inner lock is one-way), so any call back into Put/Flush/Len/PendingLen " +
	"deadlocks on the non-reentrant mutex; " +
	"use BatchingQueueConfig.WithCallback to receive batching events"

// TestBatchingQueueImpl_RejectsInnerCallbackConfig 构造期 fail-fast：
// 非 Nop 内层回调被拒绝，防止重入死锁。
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

// reentrantInnerCallback 内层回调：OnPut 触发 Flush 重入，用于死锁复现。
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

// TestBatchingQueueImpl_InnerCallbackReentryDeadlockWindow 复现内层回调
// 重入死锁：非 Nop 内层回调 + size 触发 = pendingLock 重入死锁。
// 证明构造期 panic 门的必要性。
func TestBatchingQueueImpl_InnerCallbackReentryDeadlockWindow(t *testing.T) {
	var q *batchingQueueImpl
	inner := &reentrantInnerCallback{
		entered: make(chan struct{}, 1),
		flush:   func() bool { return q.Flush() },
	}

	// 直接构造，绕过 panic 门。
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

	// 超时保护：回调已触发 + Put 未返回 = 重入死锁。
	select {
	case <-inner.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("inner OnPut was never fired: size trigger did not deliver the batch")
	}

	select {
	case err := <-putDone:
		t.Fatalf("expected the reentrant inner callback to deadlock, Put returned: %v", err)
	case <-time.After(500 * time.Millisecond):
		// 死锁复现成功。
	}
}

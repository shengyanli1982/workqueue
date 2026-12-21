package workqueue

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// coalescingIdempotentPanicMsg CoalescingQueue 拒绝幂等配置的 panic 文案。
const coalescingIdempotentPanicMsg = "workqueue: CoalescingQueue does not support WithValueIdempotent: " +
	"coalescing replaces the queued value in place while the idempotent state set dedups by full value, " +
	"the two fall out of sync and the replaced old value stays stranded in the state set, " +
	"wrongly rejecting later Puts of that value with ErrElementAlreadyExist; " +
	"use Queue, LIFOQueue, DoubleEndedQueue, FairQueue, ParkingLotQueue, " +
	"RetryQueue, LeasedQueue, DeadLetterQueue or TimerQueue for idempotent semantics"

// coalescingTestKeyFunc 测试用 keyFunc：取 ':' 前缀作为折叠 key。
func coalescingTestKeyFunc(value any) string {
	s := value.(string)
	if i := strings.IndexByte(s, ':'); i >= 0 {
		return s[:i]
	}
	return s
}

// testCoalescingQueueCallback 记录回调事件序列。
type testCoalescingQueueCallback struct {
	puts      []any
	gets      []any
	dones     []any
	coalesces [][2]any
}

var _ CoalescingQueueCallback = (*testCoalescingQueueCallback)(nil)

func (c *testCoalescingQueueCallback) OnPut(value any)  { c.puts = append(c.puts, value) }
func (c *testCoalescingQueueCallback) OnGet(value any)  { c.gets = append(c.gets, value) }
func (c *testCoalescingQueueCallback) OnDone(value any) { c.dones = append(c.dones, value) }
func (c *testCoalescingQueueCallback) OnCoalesce(oldValue any, newValue any) {
	c.coalesces = append(c.coalesces, [2]any{oldValue, newValue})
}

// TestCoalescingQueueImpl_CoalesceLatestWins 同 key 重复 Put 折叠：
// latest-wins 且保持首次入队位置。
func TestCoalescingQueueImpl_CoalesceLatestWins(t *testing.T) {
	q := NewCoalescingQueue(NewCoalescingQueueConfig().WithKeyFunc(coalescingTestKeyFunc))
	defer q.Shutdown()

	assert.NoError(t, q.Put("a:1"))
	assert.Equal(t, 1, q.Len())
	assert.NoError(t, q.Put("b:1"))
	assert.Equal(t, 2, q.Len())
	assert.NoError(t, q.Put("a:2"), "coalesced Put must be accepted")
	assert.Equal(t, 2, q.Len(), "coalesced Put must not add a new element")

	// a 保持首次入队位置，值为折叠后最新值。
	assert.Equal(t, []any{"a:2", "b:1"}, q.Values(),
		"coalescing keeps the original position and the latest value")

	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "a:2", v, "Get must return the latest coalesced value")
	q.Done(v)

	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "b:1", v)
	q.Done(v)

	assert.Equal(t, 0, q.Len())
	_, err = q.Get()
	assert.ErrorIs(t, err, ErrQueueIsEmpty)
}

// TestCoalescingQueueImpl_PutAfterGetCreatesNewElement Get 后同 key 新 Put
// 必须产生独立新元素，不得残留幽灵索引。
func TestCoalescingQueueImpl_PutAfterGetCreatesNewElement(t *testing.T) {
	q := NewCoalescingQueue(NewCoalescingQueueConfig().WithKeyFunc(coalescingTestKeyFunc))
	defer q.Shutdown()

	assert.NoError(t, q.Put("a:1"))
	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "a:1", v)
	q.Done(v)
	assert.Equal(t, 0, q.Len())

	assert.NoError(t, q.Put("a:2"))
	assert.Equal(t, 1, q.Len(), "Put after Get must enqueue a fresh element (no ghost index)")

	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "a:2", v)
	q.Done(v)

	// 多轮 Get→Put 循环验证索引闭环。
	for i := 0; i < 5; i++ {
		want := "a:" + strconv.Itoa(i)
		assert.NoError(t, q.Put(want))
		assert.Equal(t, 1, q.Len())
		v, err := q.Get()
		assert.NoError(t, err)
		assert.Equal(t, want, v)
		q.Done(v)
	}

	// 消费完毕后 key 索引为空。
	impl := q.(*coalescingQueueImpl)
	assert.Empty(t, impl.index, "key index must be empty after full consumption")
}

// TestCoalescingQueueImpl_Callbacks OnCoalesce 携带旧值与新值；
// OnPut 仅在未折叠时触发。
func TestCoalescingQueueImpl_Callbacks(t *testing.T) {
	cb := &testCoalescingQueueCallback{}
	q := NewCoalescingQueue(
		NewCoalescingQueueConfig().WithKeyFunc(coalescingTestKeyFunc).WithCallback(cb))
	defer q.Shutdown()

	assert.NoError(t, q.Put("a:1")) // OnPut
	assert.NoError(t, q.Put("a:2")) // OnCoalesce
	assert.NoError(t, q.Put("a:3")) // OnCoalesce

	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "a:3", v)
	q.Done(v)

	assert.Equal(t, []any{"a:1"}, cb.puts, "OnPut fires only for non-coalesced Puts")
	assert.Equal(t, [][2]any{{"a:1", "a:2"}, {"a:2", "a:3"}}, cb.coalesces,
		"OnCoalesce must report (oldValue, newValue) pairs in order")
	assert.Equal(t, []any{"a:3"}, cb.gets)
	assert.Equal(t, []any{"a:3"}, cb.dones)
}

// TestCoalescingQueueImpl_RejectsIdempotentConfig 构造期 fail-fast：
// 幂等与折叠语义不兼容。
func TestCoalescingQueueImpl_RejectsIdempotentConfig(t *testing.T) {
	config := NewCoalescingQueueConfig()
	config.WithValueIdempotent()

	assert.PanicsWithValue(t, coalescingIdempotentPanicMsg,
		func() { NewCoalescingQueue(config) },
	)
}

// TestCoalescingQueueImpl_CustomKeyFunc 自定义 keyFunc 按业务维度折叠。
func TestCoalescingQueueImpl_CustomKeyFunc(t *testing.T) {
	keyFunc := func(value any) string {
		m := value.(map[string]any)
		return "user:" + m["id"].(string)
	}
	q := NewCoalescingQueue(NewCoalescingQueueConfig().WithKeyFunc(keyFunc))
	defer q.Shutdown()

	assert.NoError(t, q.Put(map[string]any{"id": "u1", "state": "typing"}))
	assert.NoError(t, q.Put(map[string]any{"id": "u2", "state": "online"}))
	assert.NoError(t, q.Put(map[string]any{"id": "u1", "state": "idle"}))
	assert.Equal(t, 2, q.Len(), "u1 states coalesce into one element")

	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "idle", v.(map[string]any)["state"], "latest u1 state wins in place")
	q.Done(v)

	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "online", v.(map[string]any)["state"])
	q.Done(v)
}

// TestCoalescingQueueImpl_GetWithContext 阻塞消费：空队列被 Put 唤醒，
// 折叠结果经阻塞路径正常消费。
func TestCoalescingQueueImpl_GetWithContext(t *testing.T) {
	t.Run("WakesUpOnPut", func(t *testing.T) {
		q := NewCoalescingQueue(NewCoalescingQueueConfig().WithKeyFunc(coalescingTestKeyFunc))
		defer q.Shutdown()

		bq, ok := q.(BlockingGetQueue)
		assert.True(t, ok, "CoalescingQueue must support blocking consumption")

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

		assert.NoError(t, q.Put("a:1"))

		select {
		case v := <-ch:
			assert.Equal(t, "a:1", v)
			q.Done(v)
		case <-time.After(2 * time.Second):
			t.Fatal("GetWithContext did not wake after Put: lost wakeup")
		}
	})

	t.Run("CoalescedValueViaBlockingPop", func(t *testing.T) {
		q := NewCoalescingQueue(NewCoalescingQueueConfig().WithKeyFunc(coalescingTestKeyFunc))
		defer q.Shutdown()

		bq := q.(BlockingGetQueue)

		assert.NoError(t, q.Put("a:1"))
		assert.NoError(t, q.Put("a:2")) // 折叠
		assert.Equal(t, 1, q.Len())

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		v, err := bq.GetWithContext(ctx)
		assert.NoError(t, err)
		assert.Equal(t, "a:2", v, "blocking pop must observe the coalesced latest value")
		q.Done(v)
		assert.Equal(t, 0, q.Len())

		// 阻塞弹出后索引清理验证。
		assert.NoError(t, q.Put("a:3"))
		assert.Equal(t, 1, q.Len(), "no ghost index after blocking pop")
		v2, err := q.Get()
		assert.NoError(t, err)
		assert.Equal(t, "a:3", v2)
		q.Done(v2)
	})
}

// TestCoalescingQueueImpl_ShutdownClearsIndex Shutdown 后 key 索引清空，
// 再 Put 返回 ErrQueueIsClosed。
func TestCoalescingQueueImpl_ShutdownClearsIndex(t *testing.T) {
	q := NewCoalescingQueue(NewCoalescingQueueConfig().WithKeyFunc(coalescingTestKeyFunc))

	assert.NoError(t, q.Put("a:1"))
	assert.NoError(t, q.Put("b:1"))
	assert.Equal(t, 2, q.Len())

	q.Shutdown()

	impl := q.(*coalescingQueueImpl)
	impl.lock.Lock()
	indexLen := len(impl.index)
	impl.lock.Unlock()
	assert.Zero(t, indexLen, "Shutdown must clear the key index (no ghost references)")

	assert.True(t, q.IsClosed())
	assert.ErrorIs(t, q.Put("a:2"), ErrQueueIsClosed)
	_, err := q.Get()
	assert.ErrorIs(t, err, ErrQueueIsClosed)
	assert.Equal(t, 0, q.Len())
}

// TestCoalescingQueueImpl_ShutdownWithDrainClearsIndex 优雅关停：drain 完毕后
// 关闭并清空索引。
func TestCoalescingQueueImpl_ShutdownWithDrainClearsIndex(t *testing.T) {
	q := NewCoalescingQueue(NewCoalescingQueueConfig().WithKeyFunc(coalescingTestKeyFunc))

	assert.NoError(t, q.Put("a:1"))

	drained := make(chan error, 1)
	go func() {
		drained <- q.(DrainableQueue).ShutdownWithDrain(context.Background())
	}()

	// drain 期间消费驱动完成。
	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "a:1", v)
	q.Done(v)

	select {
	case err := <-drained:
		assert.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("ShutdownWithDrain did not complete after queue drained")
	}

	impl := q.(*coalescingQueueImpl)
	impl.lock.Lock()
	indexLen := len(impl.index)
	impl.lock.Unlock()
	assert.Zero(t, indexLen)

	assert.ErrorIs(t, q.Put("a:2"), ErrQueueIsClosed)
}

// TestCoalescingQueueImpl_DrainTracking DrainTracking 模式：
// Get +1，Done -1；Put/折叠不影响计数。
func TestCoalescingQueueImpl_DrainTracking(t *testing.T) {
	config := NewCoalescingQueueConfig().WithKeyFunc(coalescingTestKeyFunc)
	config.WithDrainTracking()
	q := NewCoalescingQueue(config)
	defer q.Shutdown()

	impl := q.(*coalescingQueueImpl)

	assert.NoError(t, q.Put("a:1"))
	assert.NoError(t, q.Put("a:2")) // 折叠，不触碰 inFlight
	assert.Equal(t, int64(0), impl.inFlight.Load(), "Put/coalesce must not touch the in-flight counter")

	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "a:2", v)
	assert.Equal(t, int64(1), impl.inFlight.Load(), "Get must increment in-flight like popLocked")
	q.Done(v)
	assert.Equal(t, int64(0), impl.inFlight.Load(), "Done must decrement in-flight")

	// GetWithContext 弹出路径同计数。
	assert.NoError(t, q.Put("b:1"))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	v, err = q.(BlockingGetQueue).GetWithContext(ctx)
	assert.NoError(t, err)
	assert.Equal(t, "b:1", v)
	assert.Equal(t, int64(1), impl.inFlight.Load())
	q.Done(v)
	assert.Equal(t, int64(0), impl.inFlight.Load())
}

// TestCoalescingQueueImpl_ConfigDefaults nil 配置/回调/keyFunc 回退默认；
// WithCallback 同步顶层与嵌套层回调为同一实例。
func TestCoalescingQueueImpl_ConfigDefaults(t *testing.T) {
	c := isCoalescingQueueConfigEffective(nil)
	assert.NotNil(t, c.callback, "nil config falls back to Nop callback")
	assert.NotNil(t, c.keyFunc, "nil config falls back to default keyFunc")
	assert.Equal(t, defaultRetryKeyFunc("probe"), c.keyFunc("probe"))

	c = isCoalescingQueueConfigEffective(NewCoalescingQueueConfig().WithKeyFunc(nil))
	assert.Equal(t, defaultRetryKeyFunc("probe"), c.keyFunc("probe"),
		"nil keyFunc falls back to defaultRetryKeyFunc")

	c = isCoalescingQueueConfigEffective(NewCoalescingQueueConfig().WithCallback(nil))
	assert.NotNil(t, c.callback, "nil callback falls back to Nop")
	nested, ok := c.QueueConfig.callback.(CoalescingQueueCallback)
	assert.True(t, ok, "nested callback must be forced to the CoalescingQueueCallback instance")
	assert.Same(t, c.callback, nested, "top-level and nested callback must be the same instance")

	cb := &testCoalescingQueueCallback{}
	c = NewCoalescingQueueConfig().WithCallback(cb)
	assert.Same(t, cb, c.callback)
	assert.True(t, c.QueueConfig.callback == QueueCallback(cb),
		"WithCallback must sync the nested QueueConfig callback to the same instance")
}

// TestCoalescingQueueImpl_BasicErrors 空队列 Get、nil Put、关停后 Put/Get 的错误契约。
func TestCoalescingQueueImpl_BasicErrors(t *testing.T) {
	q := NewCoalescingQueue(nil)

	_, err := q.Get()
	assert.ErrorIs(t, err, ErrQueueIsEmpty)

	assert.ErrorIs(t, q.Put(nil), ErrElementIsNil)

	assert.NoError(t, q.Put("plain-value"))
	q.Shutdown()

	assert.True(t, q.IsClosed())
	assert.ErrorIs(t, q.Put("after-close"), ErrQueueIsClosed)
	_, err = q.Get()
	assert.ErrorIs(t, err, ErrQueueIsClosed)
	assert.Equal(t, 0, q.Len())
}

// TestCoalescingQueueImpl_ConcurrentCoalescingStorm 并发折叠：
// 多生产者高频 Put，双消费者阻塞消费。每个消费者本地日志 per-key 严格递增，
// 每 key 最后一项必被消费。
func TestCoalescingQueueImpl_ConcurrentCoalescingStorm(t *testing.T) {
	q := NewCoalescingQueue(NewCoalescingQueueConfig().WithKeyFunc(coalescingTestKeyFunc))
	bq := q.(BlockingGetQueue)

	const producers = 4
	const perProducer = 300
	const total = producers * perProducer
	const consumers = 2

	// stormLog 为单消费者本地日志。
	type stormLog struct {
		lastSeq    map[string]int
		consumed   int
		violations int
	}
	logs := make([]*stormLog, consumers)

	var wgConsumer sync.WaitGroup
	for i := 0; i < consumers; i++ {
		logs[i] = &stormLog{lastSeq: make(map[string]int)}
		wgConsumer.Add(1)
		go func(log *stormLog) {
			defer wgConsumer.Done()
			for {
				v, err := bq.GetWithContext(context.Background())
				if err != nil {
					return
				}
				q.Done(v)

				s := v.(string)
				sep := strings.IndexByte(s, ':')
				key, seqStr := s[:sep], s[sep+1:]
				seq, convErr := strconv.Atoi(seqStr)
				if convErr != nil {
					t.Errorf("bad value format: %v", v)
					return
				}

				if last, ok := log.lastSeq[key]; ok && seq <= last {
					log.violations++
				}
				log.lastSeq[key] = seq
				log.consumed++
			}
		}(logs[i])
	}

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

	// 等待队列排空后关停。
	deadline := time.Now().Add(10 * time.Second)
	for q.Len() > 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	assert.Zero(t, q.Len(), "queue must drain before shutdown deadline")

	q.Shutdown()

	consumerDone := make(chan struct{})
	go func() {
		wgConsumer.Wait()
		close(consumerDone)
	}()
	select {
	case <-consumerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("consumers did not exit after Shutdown")
	}

	// 聚合本地日志。
	consumedCount := 0
	violations := 0
	maxSeq := make(map[string]int, producers)
	for _, log := range logs {
		consumedCount += log.consumed
		violations += log.violations
		for key, seq := range log.lastSeq {
			if seq > maxSeq[key] {
				maxSeq[key] = seq
			}
		}
	}
	assert.Zero(t, violations, "per-consumer pop-order subsequence must be strictly increasing per key")
	for p := 0; p < producers; p++ {
		key := "k" + strconv.Itoa(p)
		assert.Equal(t, perProducer, maxSeq[key],
			"the newest value of key %s can never be coalesced away and must be consumed", key)
	}
	assert.Less(t, consumedCount, total,
		"coalescing must actually fold intermediate values under the storm")
	assert.GreaterOrEqual(t, consumedCount, producers)

	impl := q.(*coalescingQueueImpl)
	impl.lock.Lock()
	indexLen := len(impl.index)
	impl.lock.Unlock()
	assert.Zero(t, indexLen)
}

// TestCoalescingQueueImpl_RangeSeesCoalescedValues Range 暴露用户原始值，
// 折叠后观察到 latest-wins；fn 返回 false 提前终止；nil fn 安全 no-op。
func TestCoalescingQueueImpl_RangeSeesCoalescedValues(t *testing.T) {
	q := NewCoalescingQueue(NewCoalescingQueueConfig().WithKeyFunc(coalescingTestKeyFunc))
	defer q.Shutdown()

	assert.NoError(t, q.Put("a:1"))
	assert.NoError(t, q.Put("b:1"))
	assert.NoError(t, q.Put("a:2")) // 折叠

	var seen []any
	q.Range(func(v any) bool {
		s, ok := v.(string)
		if !ok {
			t.Errorf("Range must yield the user's original value, got %T", v)
			return false
		}
		seen = append(seen, s)
		return true
	})
	assert.Equal(t, []any{"a:2", "b:1"}, seen, "Range must observe latest-wins values in queue order")

	count := 0
	q.Range(func(v any) bool {
		count++
		return false
	})
	assert.Equal(t, 1, count, "Range must stop when fn returns false")

	assert.NotPanics(t, func() { q.Range(nil) }, "nil fn must be a safe no-op")
}

// TestCoalescingQueueImpl_GetAndValuesExposeUserValueType Get 与 Values
// 必须暴露用户原始值类型。
func TestCoalescingQueueImpl_GetAndValuesExposeUserValueType(t *testing.T) {
	q := NewCoalescingQueue(NewCoalescingQueueConfig().WithKeyFunc(coalescingTestKeyFunc))
	defer q.Shutdown()

	assert.NoError(t, q.Put("a:1"))
	assert.NoError(t, q.Put("a:2"))
	assert.NoError(t, q.Put("b:1"))

	for _, item := range q.Values() {
		_, ok := item.(string)
		assert.True(t, ok, "Values must expose the user's original value type, got %T", item)
	}

	v, err := q.Get()
	assert.NoError(t, err)
	s, ok := v.(string)
	assert.True(t, ok, "Get must return the user's original value type, got %T", v)
	assert.Equal(t, "a:2", s)
}

// TestCoalescingQueueImpl_NilConfigCoalesceNoPanic nil 配置下折叠 Put 不得 panic。
func TestCoalescingQueueImpl_NilConfigCoalesceNoPanic(t *testing.T) {
	q := NewCoalescingQueue(nil)
	defer q.Shutdown()

	assert.NoError(t, q.Put("dup"))

	// 同值第二次 Put 触发折叠。
	assert.NotPanics(t, func() {
		assert.NoError(t, q.Put("dup"), "coalesced Put must be accepted under nil config")
	}, "folding Put must not panic: nested callback must satisfy CoalescingQueueCallback")

	assert.Equal(t, 1, q.Len(), "coalesced Put must fold into a single element")

	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "dup", v)
	q.Done(v)

	// nil 配置归一化后回调实例一致。
	impl := q.(*coalescingQueueImpl)
	nested, ok := impl.config.callback.(CoalescingQueueCallback)
	assert.True(t, ok, "nested callback must be normalized to a CoalescingQueueCallback")
	assert.NotNil(t, nested)
}

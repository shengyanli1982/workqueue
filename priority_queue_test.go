package workqueue

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestPriorityQueueImpl_PutWithPriority(t *testing.T) {
	q := NewPriorityQueue(nil)
	defer q.Shutdown()

	err := q.PutWithPriority("test1", 1)
	assert.NoError(t, err, "Put should not return an error")

	err = q.PutWithPriority("test2", 2)
	assert.NoError(t, err, "Put should not return an error")

	err = q.PutWithPriority("test3", 3)
	assert.NoError(t, err, "Put should not return an error")

	err = q.PutWithPriority("test4", 0)
	assert.NoError(t, err, "Put should not return an error")

	time.Sleep(time.Second)

	err = q.Put("test5")
	assert.NoError(t, err, "Put should not return an error")

	assert.Equal(t, 5, q.Len(), "Queue length should be 5")
	assert.Equal(t, []any{"test4", "test5", "test1", "test2", "test3"}, q.Values(), "Queue values should be [test4 test5 test1 test2 test3]")
}

func TestPriorityQueueImpl_PutWithPriority_Closed(t *testing.T) {
	q := NewPriorityQueue(nil)
	q.Shutdown()

	err := q.PutWithPriority("test1", 1)
	assert.ErrorIs(t, err, ErrQueueIsClosed, "Put should return ErrQueueIsClosed")

	time.Sleep(time.Second)
}

func TestPriorityQueueImpl_PutWithPriority_Nil(t *testing.T) {
	q := NewPriorityQueue(nil)
	defer q.Shutdown()

	err := q.PutWithPriority(nil, 0)
	assert.ErrorIs(t, err, ErrElementIsNil, "Put should return ErrElementIsNil")

	time.Sleep(time.Second)
}

func TestPriorityQueueImpl_PutWithPriority_Parallel(t *testing.T) {
	q := NewPriorityQueue(nil)
	defer q.Shutdown()

	count := 1000
	for i := 0; i < count; i++ {
		go func(i int) {
			err := q.PutWithPriority(i, int64(i))
			assert.NoError(t, err, "Put should not return an error")
		}(i)
	}

	time.Sleep(time.Second)

	assert.Equal(t, count, q.Len(), "Queue length should be 1000")
}

type testPriorityQueueCallback struct {
	puts, gets, dones, priorities []any
}

func (c *testPriorityQueueCallback) OnPut(value any) {
	c.puts = append(c.puts, value)
}

func (c *testPriorityQueueCallback) OnGet(value any) {
	c.gets = append(c.gets, value)
}

func (c *testPriorityQueueCallback) OnDone(value any) {
	c.dones = append(c.dones, value)
}

func (c *testPriorityQueueCallback) OnPriority(value any, priority int64) {
	c.priorities = append(c.priorities, value)
}

func TestPriorityQueueImpl_Callback(t *testing.T) {
	callback := &testPriorityQueueCallback{}
	config := NewPriorityQueueConfig().WithCallback(callback)
	q := NewPriorityQueue(config)
	defer q.Shutdown()

	err := q.PutWithPriority("test1", 1)
	assert.NoError(t, err, "Put should not return an error")

	err = q.PutWithPriority("test2", 2)
	assert.NoError(t, err, "Put should not return an error")

	err = q.PutWithPriority("test3", 0)
	assert.NoError(t, err, "Put should not return an error")

	time.Sleep(time.Second)

	err = q.Put("test4")
	assert.NoError(t, err, "Put should not return an error")

	v, err := q.Get()
	assert.NoError(t, err, "Get should not return an error")
	assert.Equal(t, "test3", v, "Get value should be test3")

	q.Done(v)

	assert.Nil(t, callback.puts, "Callback puts should be nil")
	assert.Equal(t, []any{"test3"}, callback.gets, "Callback gets should be [test3]")
	assert.Equal(t, []any{"test3"}, callback.dones, "Callback dones should be [test3]")
	assert.Equal(t, []any{"test1", "test2", "test3", "test4"}, callback.priorities, "Callback priorities should be [test1 test2 test3 test4]")
}

func TestPriorityQueueImpl_Shutdown(t *testing.T) {
	q := NewPriorityQueue(nil)
	q.Shutdown()

	assert.True(t, q.IsClosed(), "Queue should be closed")
	assert.Equal(t, 0, q.Len(), "Queue length should be 0")
}

func TestPriorityQueueImpl_HeapRange(t *testing.T) {
	q := NewPriorityQueue(nil)
	defer q.Shutdown()

	err := q.PutWithPriority("test1", 0)
	assert.NoError(t, err, "Put should not return an error")

	err = q.PutWithPriority("test2", 1)
	assert.NoError(t, err, "Put should not return an error")

	err = q.PutWithPriority("test3", 2)
	assert.NoError(t, err, "Put should not return an error")

	values := []any{}
	q.HeapRange(func(value any, _ int64) bool {
		values = append(values, value)
		return true
	})

	time.Sleep(time.Second)

	assert.Equal(t, []any{"test1", "test2", "test3"}, values, "Queue values should be [test1, test2, test3]")
}

func TestPriorityQueueImpl_HeapRange_Closed(t *testing.T) {
	q := NewPriorityQueue(nil)

	err := q.PutWithPriority("test1", 0)
	assert.NoError(t, err, "Put should not return an error")

	err = q.PutWithPriority("test2", 1)
	assert.NoError(t, err, "Put should not return an error")

	err = q.PutWithPriority("test3", 2)
	assert.NoError(t, err, "Put should not return an error")

	q.Shutdown()

	values := []any{}
	q.HeapRange(func(value any, _ int64) bool {
		values = append(values, value)
		return true
	})

	assert.Equal(t, []any{}, values, "Values should be []")
}

func TestPriorityQueueImpl_NegativePriority(t *testing.T) {
	q := NewPriorityQueue(nil)
	defer q.Shutdown()

	err := q.PutWithPriority("test1", -1)
	assert.NoError(t, err, "Put should not return an error")

	err = q.PutWithPriority("test2", -100)
	assert.NoError(t, err, "Put should not return an error")

	err = q.PutWithPriority("test3", 0)
	assert.NoError(t, err, "Put should not return an error")

	v1, _ := q.Get()
	v2, _ := q.Get()
	v3, _ := q.Get()

	assert.Equal(t, "test2", v1, "First item should be test2 (priority -100)")
	assert.Equal(t, "test1", v2, "Second item should be test1 (priority -1)")
	assert.Equal(t, "test3", v3, "Third item should be test3 (priority 0)")
}

func TestPriorityQueueImpl_SamePriority(t *testing.T) {
	q := NewPriorityQueue(nil)
	defer q.Shutdown()

	err := q.PutWithPriority("test1", 1)
	assert.NoError(t, err)
	err = q.PutWithPriority("test2", 1)
	assert.NoError(t, err)
	err = q.PutWithPriority("test3", 1)
	assert.NoError(t, err)

	v1, _ := q.Get()
	v2, _ := q.Get()
	v3, _ := q.Get()

	assert.Equal(t, "test1", v1, "First item should be test1")
	assert.Equal(t, "test2", v2, "Second item should be test2")
	assert.Equal(t, "test3", v3, "Third item should be test3")
}

func TestPriorityQueueImpl_PriorityBoundaries(t *testing.T) {
	q := NewPriorityQueue(nil)
	defer q.Shutdown()

	err := q.PutWithPriority("max", int64(^uint64(0)>>1))
	assert.NoError(t, err)
	err = q.PutWithPriority("min", -int64(^uint64(0)>>1)-1)
	assert.NoError(t, err)

	v1, _ := q.Get()
	v2, _ := q.Get()

	assert.Equal(t, "min", v1, "First item should be min (lowest priority)")
	assert.Equal(t, "max", v2, "Second item should be max (highest priority)")
}

func TestPriorityQueueImpl_EmptyQueueGet(t *testing.T) {
	q := NewPriorityQueue(nil)
	defer q.Shutdown()

	v, err := q.Get()
	assert.Nil(t, v, "Value should be nil for empty queue")
	assert.ErrorIs(t, err, ErrQueueIsEmpty, "Get should return ErrQueueIsEmpty")

	q.Done(nil)
}

func TestPriorityQueueImpl_LargeNumberOfItems(t *testing.T) {
	q := NewPriorityQueue(nil)
	defer q.Shutdown()

	itemCount := 10000
	for i := 0; i < itemCount; i++ {
		err := q.PutWithPriority(i, int64(i%100))
		assert.NoError(t, err)
	}

	assert.Equal(t, itemCount, q.Len(), "Queue length should match number of items added")

	previousPriority := int64(-1)
	for i := 0; i < itemCount; i++ {
		v, err := q.Get()
		assert.NoError(t, err)
		assert.NotNil(t, v)

		currentPriority := int64(v.(int) % 100)
		assert.True(t, currentPriority >= previousPriority, "Items should be in priority order")
		previousPriority = currentPriority
	}
}

// TestPriorityQueueImpl_RejectsIdempotentConfig 钉住构造期 fail-fast：
// 幂等配置与优先级队列结构不兼容——PutWithPriority 走 sorting.Push 而非
// 内层 queueImpl.Put，幂等簿记（state/processing）永不生效，且 Done 的
// 重入队路径把元素推回 FIFO list 而非红黑树，优先级信息丢失。
// 与其静默失效，不如构造时 panic。
func TestPriorityQueueImpl_RejectsIdempotentConfig(t *testing.T) {
	config := NewPriorityQueueConfig().WithCallback(&testPriorityQueueCallback{})
	config.WithValueIdempotent()

	assert.PanicsWithValue(t,
		"workqueue: PriorityQueue does not support WithValueIdempotent: "+
			"PutWithPriority bypasses the inner idempotent bookkeeping and "+
			"Done re-enqueues into the FIFO list instead of the heap, so "+
			"priority would be lost; use Queue, LIFOQueue, DoubleEndedQueue, "+
			"FairQueue, ParkingLotQueue, RetryQueue, LeasedQueue, "+
			"DeadLetterQueue or TimerQueue for idempotent semantics",
		func() { NewPriorityQueue(config) },
	)
}

// TestPriorityQueueImpl_IdempotentSilentDedupRemoved 记录修复前的静默失效行为已被消除：
// 修复前以幂等配置构造成功后，重复 Put 同值均返回 nil（去重完全无效），
// 且 Done 的挂起重入队空转。修复后该组合在构造期即 panic，静默失效路径不可达。
func TestPriorityQueueImpl_IdempotentSilentDedupRemoved(t *testing.T) {
	newConfig := func() *PriorityQueueConfig {
		config := NewPriorityQueueConfig()
		config.WithValueIdempotent()
		return config
	}

	// 修复前：构造成功，下列断言全部成立（去重静默失效）。
	// 修复后：构造即 panic，不再存在“重复 Put 均返回 nil”的可观察行为。
	assert.Panics(t, func() {
		q := NewPriorityQueue(newConfig())
		defer q.Shutdown()

		assert.NoError(t, q.PutWithPriority("dup", PRIORITY_HIGH))
		assert.NoError(t, q.PutWithPriority("dup", PRIORITY_LOW))
		assert.Equal(t, 2, q.Len())
	})

	// Put 与 PutWithPriority 共用同一构造出的实例，组合不可达即两者均不可静默失效。
	assert.Panics(t, func() {
		q := NewPriorityQueue(newConfig())
		defer q.Shutdown()

		assert.NoError(t, q.Put("dup"))
		assert.NoError(t, q.Put("dup"))
	})
}

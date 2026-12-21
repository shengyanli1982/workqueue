package workqueue

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// circularIdempotentPanicMsg CircularQueue 拒绝幂等配置的 panic 文案。
const circularIdempotentPanicMsg = "workqueue: CircularQueue does not support WithValueIdempotent: " +
	"ring overwrite evicts the oldest element outside the Get/Done path, " +
	"leaving its value stranded in the idempotent pending set and corrupting dedup; " +
	"use Queue, LIFOQueue, DoubleEndedQueue, FairQueue, ParkingLotQueue, " +
	"RetryQueue, LeasedQueue, DeadLetterQueue or TimerQueue for idempotent semantics"

// TestCircularQueueImpl_FIFOWithinCapacity 容量内 FIFO 顺序。
func TestCircularQueueImpl_FIFOWithinCapacity(t *testing.T) {
	q := NewCircularQueue(NewCircularQueueConfig().WithCapacity(5))
	defer q.Shutdown()

	assert.NoError(t, q.Put("a"))
	assert.NoError(t, q.Put("b"))
	assert.NoError(t, q.Put("c"))

	assert.Equal(t, 3, q.Len())

	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "a", v, "within capacity the ring behaves as FIFO")

	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "b", v)

	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "c", v)
}

// TestCircularQueueImpl_OverwriteOldest 满时覆盖最旧元素。
func TestCircularQueueImpl_OverwriteOldest(t *testing.T) {
	q := NewCircularQueue(NewCircularQueueConfig().WithCapacity(3))
	defer q.Shutdown()

	for _, v := range []int{1, 2, 3, 4, 5} {
		assert.NoError(t, q.Put(v))
	}

	assert.Equal(t, 3, q.Len(), "length is capped at capacity")
	assert.Equal(t, []any{3, 4, 5}, q.Values(), "oldest elements 1 and 2 are overwritten")

	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, 3, v)

	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, 4, v)

	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, 5, v)

	_, err = q.Get()
	assert.ErrorIs(t, err, ErrQueueIsEmpty, "ring is drained after consuming all survivors")
}

// TestCircularQueueImpl_Cap 验证 Cap 返回配置容量。
func TestCircularQueueImpl_Cap(t *testing.T) {
	q := NewCircularQueue(NewCircularQueueConfig().WithCapacity(7))
	defer q.Shutdown()

	assert.Equal(t, int64(7), q.Cap())
}

// TestCircularQueueImpl_DefaultCapacity nil 配置与非正值回退默认 1024。
func TestCircularQueueImpl_DefaultCapacity(t *testing.T) {
	nilCfg := NewCircularQueue(nil)
	defer nilCfg.Shutdown()
	assert.Equal(t, int64(1024), nilCfg.Cap(), "nil config falls back to default capacity")

	nonPositive := NewCircularQueue(NewCircularQueueConfig().WithCapacity(0))
	defer nonPositive.Shutdown()
	assert.Equal(t, int64(1024), nonPositive.Cap(), "capacity<=0 falls back to default capacity")

	negative := NewCircularQueue(NewCircularQueueConfig().WithCapacity(-5))
	defer negative.Shutdown()
	assert.Equal(t, int64(1024), negative.Cap(), "negative capacity falls back to default capacity")
}

// TestCircularQueueImpl_RejectsIdempotentConfig 幂等配置与环形覆盖不兼容，构造时 panic。
func TestCircularQueueImpl_RejectsIdempotentConfig(t *testing.T) {
	config := NewCircularQueueConfig().WithCapacity(8)
	config.WithValueIdempotent()

	assert.PanicsWithValue(t, circularIdempotentPanicMsg,
		func() { NewCircularQueue(config) },
	)
}

// TestCircularQueueImpl_Get_Empty 空队列 Get 返回 ErrQueueIsEmpty。
func TestCircularQueueImpl_Get_Empty(t *testing.T) {
	q := NewCircularQueue(NewCircularQueueConfig().WithCapacity(4))
	defer q.Shutdown()

	v, err := q.Get()
	assert.ErrorIs(t, err, ErrQueueIsEmpty)
	assert.Nil(t, v)
}

// TestCircularQueueImpl_Closed 关停后 Put/Get 返回 ErrQueueIsClosed。
func TestCircularQueueImpl_Closed(t *testing.T) {
	q := NewCircularQueue(NewCircularQueueConfig().WithCapacity(4))

	assert.NoError(t, q.Put("a"))
	assert.NoError(t, q.Put("b"))

	q.Shutdown()

	assert.ErrorIs(t, q.Put("c"), ErrQueueIsClosed)

	v, err := q.Get()
	assert.ErrorIs(t, err, ErrQueueIsClosed)
	assert.Nil(t, v)
	assert.True(t, q.IsClosed())
	assert.Equal(t, 0, q.Len())
}

// TestCircularQueueImpl_WrapAroundReuse 环形索引回绕后仍保持正确顺序。
func TestCircularQueueImpl_WrapAroundReuse(t *testing.T) {
	q := NewCircularQueue(NewCircularQueueConfig().WithCapacity(3))
	defer q.Shutdown()

	// 写入 10 个元素，保留最新 3 个。
	for i := 1; i <= 10; i++ {
		assert.NoError(t, q.Put(i))
	}

	assert.Equal(t, 3, q.Len())
	assert.Equal(t, []any{8, 9, 10}, q.Values())

	// 消费后再写入，验证回绕簿记。
	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, 8, v)

	assert.NoError(t, q.Put(11))
	assert.Equal(t, []any{9, 10, 11}, q.Values())
}

// TestCircularQueueImpl_CapacityOne 容量 1 退化环：每次 Put 覆盖最旧，Len 恒为 1。
func TestCircularQueueImpl_CapacityOne(t *testing.T) {
	q := NewCircularQueue(NewCircularQueueConfig().WithCapacity(1))
	defer q.Shutdown()

	assert.Equal(t, int64(1), q.Cap())

	// 首次 Put，不触发逐出。
	assert.NoError(t, q.Put("a"))
	assert.Equal(t, 1, q.Len())
	assert.Equal(t, []any{"a"}, q.Values())

	// 后续 Put 均覆盖逐出，仅保留最新值。
	for _, v := range []string{"b", "c", "d"} {
		assert.NoError(t, q.Put(v))
		assert.Equal(t, 1, q.Len(), "cap=1 ring evicts the oldest on every Put")
		assert.Equal(t, []any{v}, q.Values())
	}

	// 消费后重新填满，验证簿记正确。
	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "d", v)
	assert.Equal(t, 0, q.Len())

	_, err = q.Get()
	assert.ErrorIs(t, err, ErrQueueIsEmpty)

	assert.NoError(t, q.Put("e"))
	assert.Equal(t, 1, q.Len())
	assert.Equal(t, []any{"e"}, q.Values())
}

// TestRingBufferAlias 验证 RingBuffer 别名与 CircularQueue 等同。
func TestRingBufferAlias(t *testing.T) {
	rb := NewRingBuffer(NewCircularQueueConfig().WithCapacity(2))
	defer rb.Shutdown()

	assert.Equal(t, int64(2), rb.Cap())

	// 容量 2 写入 3 个，保留 2/3。
	assert.NoError(t, rb.Put(1))
	assert.NoError(t, rb.Put(2))
	assert.NoError(t, rb.Put(3))

	v, err := rb.Get()
	assert.NoError(t, err)
	assert.Equal(t, 2, v, "RingBuffer alias should behave as CircularQueue")

	// 类型别名等价。
	var _ CircularQueue = rb
	assert.Equal(t, 1, rb.Len())
}

func TestCircularQueueImpl_Concurrent(t *testing.T) {
	q := NewCircularQueue(NewCircularQueueConfig().WithCapacity(16))

	const producers = 8
	const perProducer = 200

	consumerWG := sync.WaitGroup{}
	consumerWG.Add(producers)
	for i := 0; i < producers; i++ {
		go func() {
			defer consumerWG.Done()
			for {
				if _, err := q.Get(); err != nil {
					if errors.Is(err, ErrQueueIsEmpty) {
						time.Sleep(5 * time.Millisecond)
						continue
					}
					if !errors.Is(err, ErrQueueIsClosed) {
						assert.NoError(t, err)
					}
					break
				}
			}
		}()
	}

	producerWG := sync.WaitGroup{}
	producerWG.Add(producers)
	for p := 0; p < producers; p++ {
		go func(id int) {
			defer producerWG.Done()
			for j := 0; j < perProducer; j++ {
				assert.NoError(t, q.Put(id*perProducer+j))
			}
		}(p)
	}

	producerWG.Wait()
	q.Shutdown()
	consumerWG.Wait()

	assert.Equal(t, 0, q.Len(), "queue is drained and cleaned up after shutdown")
}

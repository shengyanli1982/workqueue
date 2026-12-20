package workqueue

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// circularIdempotentPanicMsg 是 CircularQueue 拒绝幂等配置的 panic 文案，
// 复制实现侧文案，经 PanicsWithValue 钉住逐字节一致。
const circularIdempotentPanicMsg = "workqueue: CircularQueue does not support WithValueIdempotent: " +
	"ring overwrite evicts the oldest element outside the Get/Done path, " +
	"leaving its value stranded in the idempotent pending set and corrupting dedup; " +
	"use Queue, LIFOQueue, DoubleEndedQueue, FairQueue, ParkingLotQueue, " +
	"RetryQueue, LeasedQueue, DeadLetterQueue or TimerQueue for idempotent semantics"

// TestCircularQueueImpl_FIFOWithinCapacity 容量内保持 FIFO 顺序。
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

// TestCircularQueueImpl_OverwriteOldest 满时覆盖最旧元素：
// cap=3，Put 1..5 后仅保留最新的 3/4/5，Len=3，Get 顺序为 3/4/5。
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

// TestCircularQueueImpl_Cap 验证 Cap 返回配置容量（int64）。
func TestCircularQueueImpl_Cap(t *testing.T) {
	q := NewCircularQueue(NewCircularQueueConfig().WithCapacity(7))
	defer q.Shutdown()

	assert.Equal(t, int64(7), q.Cap())
}

// TestCircularQueueImpl_DefaultCapacity nil 配置与 capacity<=0 均回退默认 1024。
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

// TestCircularQueueImpl_RejectsIdempotentConfig 钉住构造期 fail-fast：
// 环形覆盖会绕过 Get/Done 路径逐出最旧元素，被逐出的值滞留在幂等 pending
// 集合中导致去重错乱，因此幂等配置在构造时 panic 拒绝。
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

// TestCircularQueueImpl_Closed 关停后 Put/Get 均返回 ErrQueueIsClosed，Len 归零。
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

// TestCircularQueueImpl_WrapAroundReuse 多轮覆盖后环形索引回绕仍保持正确顺序。
func TestCircularQueueImpl_WrapAroundReuse(t *testing.T) {
	q := NewCircularQueue(NewCircularQueueConfig().WithCapacity(3))
	defer q.Shutdown()

	// 连续写入 10 个元素，容量 3，最终应保留最新的 8/9/10。
	for i := 1; i <= 10; i++ {
		assert.NoError(t, q.Put(i))
	}

	assert.Equal(t, 3, q.Len())
	assert.Equal(t, []any{8, 9, 10}, q.Values())

	// 消费一个后再写入，验证 head/tail 回绕后的簿记正确。
	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, 8, v)

	assert.NoError(t, q.Put(11))
	assert.Equal(t, []any{9, 10, 11}, q.Values())
}

// TestCircularQueueImpl_Concurrent 并发 Put/Get 竞态安全（-race 下通过）。
// 环形覆盖使 Put 永不阻塞，生产者全部完成后关停，消费者循环至关闭退出。
// TestCircularQueueImpl_CapacityOne 容量 1 退化环边界：环内至多一个槽位，
// 首次 Put 后每次 Put 均触发覆盖逐出，Len 恒为 1，Get 始终返回最近写入值。
func TestCircularQueueImpl_CapacityOne(t *testing.T) {
	q := NewCircularQueue(NewCircularQueueConfig().WithCapacity(1))
	defer q.Shutdown()

	assert.Equal(t, int64(1), q.Cap())

	// 首次 Put：环由空变满，不触发逐出。
	assert.NoError(t, q.Put("a"))
	assert.Equal(t, 1, q.Len())
	assert.Equal(t, []any{"a"}, q.Values())

	// 后续每次 Put 均触发覆盖逐出：Len 恒 1，仅保留最新值。
	for _, v := range []string{"b", "c", "d"} {
		assert.NoError(t, q.Put(v))
		assert.Equal(t, 1, q.Len(), "cap=1 ring evicts the oldest on every Put")
		assert.Equal(t, []any{v}, q.Values())
	}

	// 消费后环变空，再次 Put 重新填满，验证 cap=1 下 head/count 取模簿记正确。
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

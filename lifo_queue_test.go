package workqueue

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TestLIFOQueueImpl_LIFOOrder 验证后进先出核心语义。
func TestLIFOQueueImpl_LIFOOrder(t *testing.T) {
	q := NewLIFOQueue(nil)
	defer q.Shutdown()

	assert.NoError(t, q.Put("a"), "Put should not return an error")
	assert.NoError(t, q.Put("b"), "Put should not return an error")
	assert.NoError(t, q.Put("c"), "Put should not return an error")

	assert.Equal(t, 3, q.Len(), "Queue length should be 3")

	v, err := q.Get()
	assert.NoError(t, err, "Get should not return an error")
	assert.Equal(t, "c", v, "LIFO should pop the most recently pushed value first")

	v, err = q.Get()
	assert.NoError(t, err, "Get should not return an error")
	assert.Equal(t, "b", v, "LIFO should pop values in reverse push order")

	v, err = q.Get()
	assert.NoError(t, err, "Get should not return an error")
	assert.Equal(t, "a", v, "LIFO should pop the oldest value last")
}

// TestLIFOQueueImpl_ContrastWithFIFO 对照 LIFO 与 FIFO 出队顺序互为逆序。
func TestLIFOQueueImpl_ContrastWithFIFO(t *testing.T) {
	lifo := NewLIFOQueue(nil)
	defer lifo.Shutdown()
	fifo := NewQueue(nil)
	defer fifo.Shutdown()

	for _, v := range []string{"a", "b", "c"} {
		assert.NoError(t, lifo.Put(v))
		assert.NoError(t, fifo.Put(v))
	}

	lifoOrder := []any{}
	fifoOrder := []any{}
	for i := 0; i < 3; i++ {
		lv, err := lifo.Get()
		assert.NoError(t, err)
		lifoOrder = append(lifoOrder, lv)

		fv, err := fifo.Get()
		assert.NoError(t, err)
		fifoOrder = append(fifoOrder, fv)
	}

	assert.Equal(t, []any{"c", "b", "a"}, lifoOrder, "LIFO order should be reverse of push")
	assert.Equal(t, []any{"a", "b", "c"}, fifoOrder, "FIFO order should match push")
}

// TestLIFOQueueImpl_Values 验证 Values 快照为插入序副本。
func TestLIFOQueueImpl_Values(t *testing.T) {
	q := NewLIFOQueue(nil)
	defer q.Shutdown()

	assert.NoError(t, q.Put("a"))
	assert.NoError(t, q.Put("b"))
	assert.NoError(t, q.Put("c"))

	values := q.Values()
	assert.Equal(t, []any{"a", "b", "c"}, values, "Values snapshot follows insertion order")

	values[0] = "mutated"
	assert.Equal(t, []any{"a", "b", "c"}, q.Values(), "Snapshot copy must be safe to mutate")
}

// TestLIFOQueueImpl_Get_Empty 空队列 Get 返回 ErrQueueIsEmpty。
func TestLIFOQueueImpl_Get_Empty(t *testing.T) {
	q := NewLIFOQueue(nil)
	defer q.Shutdown()

	v, err := q.Get()
	assert.ErrorIs(t, err, ErrQueueIsEmpty, "Get on empty queue should return ErrQueueIsEmpty")
	assert.Nil(t, v, "Get value should be nil")
}

// TestLIFOQueueImpl_Closed 关停后 Put/Get 返回 ErrQueueIsClosed。
func TestLIFOQueueImpl_Closed(t *testing.T) {
	q := NewLIFOQueue(nil)

	assert.NoError(t, q.Put("a"))

	q.Shutdown()

	assert.ErrorIs(t, q.Put("b"), ErrQueueIsClosed, "Put after shutdown should return ErrQueueIsClosed")

	v, err := q.Get()
	assert.ErrorIs(t, err, ErrQueueIsClosed, "Get after shutdown should return ErrQueueIsClosed")
	assert.Nil(t, v, "Get value should be nil after shutdown")
	assert.True(t, q.IsClosed(), "Queue should report closed")
}

// TestLIFOQueueImpl_Idempotent 幂等模式下重复 Put 去重，Get/Done 后可再次入队。
func TestLIFOQueueImpl_Idempotent(t *testing.T) {
	q := NewLIFOQueue(NewQueueConfig().WithValueIdempotent())
	defer q.Shutdown()

	assert.NoError(t, q.Put("dup"), "first Put should succeed")
	assert.ErrorIs(t, q.Put("dup"), ErrElementAlreadyExist, "duplicate Put should return ErrElementAlreadyExist")
	assert.Equal(t, 1, q.Len(), "duplicate should not increase length")

	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "dup", v)
	q.Done(v)

	assert.NoError(t, q.Put("dup"), "Put after Done should succeed again")
}

// TestLIFOQueueImpl_Done Done 不影响 LIFO 出队顺序。
func TestLIFOQueueImpl_Done(t *testing.T) {
	q := NewLIFOQueue(NewQueueConfig().WithValueIdempotent())
	defer q.Shutdown()

	assert.NoError(t, q.Put("a"))
	assert.NoError(t, q.Put("b"))

	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "b", v)
	q.Done(v)

	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "a", v)
	q.Done(v)

	assert.Equal(t, 0, q.Len())
}

// TestStackAlias 验证 Stack 别名与 LIFOQueue 等同。
func TestStackAlias(t *testing.T) {
	s := NewStack(nil)
	defer s.Shutdown()

	assert.NoError(t, s.Put(1))
	assert.NoError(t, s.Put(2))
	assert.NoError(t, s.Put(3))

	v, err := s.Get()
	assert.NoError(t, err)
	assert.Equal(t, 3, v, "Stack alias should behave as LIFO")

	// 类型别名等价。
	var _ LIFOQueue = s
	assert.Equal(t, 2, s.Len())
}

// TestLIFOQueueImpl_PutAndGet_Parallel 并发 Put/Get 竞态安全测试（-race）。
func TestLIFOQueueImpl_PutAndGet_Parallel(t *testing.T) {
	q := NewLIFOQueue(nil)

	const count = 300

	consumerWG := sync.WaitGroup{}
	consumerWG.Add(count)
	for i := 0; i < count; i++ {
		go func() {
			defer consumerWG.Done()
			for {
				if _, err := q.Get(); err != nil {
					if errors.Is(err, ErrQueueIsEmpty) {
						time.Sleep(10 * time.Millisecond)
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
	producerWG.Add(count)
	for i := 0; i < count; i++ {
		go func() {
			defer producerWG.Done()
			assert.NoError(t, q.Put("test"))
		}()
	}

	producerWG.Wait()
	q.Shutdown()
	consumerWG.Wait()

	assert.Equal(t, 0, q.Len(), "Queue length should be 0 after shutdown")
}

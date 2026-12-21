package workqueue

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TestDoubleEndedQueueImpl_PutGet_FIFO 验证 Put/Get 为 FIFO 方向。
func TestDoubleEndedQueueImpl_PutGet_FIFO(t *testing.T) {
	q := NewDoubleEndedQueue(nil)
	defer q.Shutdown()

	assert.NoError(t, q.Put("a"))
	assert.NoError(t, q.Put("b"))
	assert.NoError(t, q.Put("c"))

	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "a", v, "Get pops from the front (FIFO)")

	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "b", v)

	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "c", v)
}

// TestDoubleEndedQueueImpl_PutFrontGetBack 验证 PutFront/GetBack 双端操作。
func TestDoubleEndedQueueImpl_PutFrontGetBack(t *testing.T) {
	q := NewDoubleEndedQueue(nil)
	defer q.Shutdown()

	assert.NoError(t, q.PutFront("a"))
	assert.NoError(t, q.PutFront("b"))
	assert.NoError(t, q.PutFront("c"))

	// PutFront 依次插到队首，序列为 [c,b,a]。
	v, err := q.GetBack()
	assert.NoError(t, err)
	assert.Equal(t, "a", v, "GetBack pops the oldest from the back")

	v, err = q.GetBack()
	assert.NoError(t, err)
	assert.Equal(t, "b", v)

	v, err = q.GetBack()
	assert.NoError(t, err)
	assert.Equal(t, "c", v)
}

// TestDoubleEndedQueueImpl_Mixed 混合 PutFront/Put 后双端弹出顺序正确。
func TestDoubleEndedQueueImpl_Mixed(t *testing.T) {
	q := NewDoubleEndedQueue(nil)
	defer q.Shutdown()

	assert.NoError(t, q.PutFront("a"))
	assert.NoError(t, q.Put("b"))

	assert.Equal(t, 2, q.Len())

	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "a", v, "front is a (PutFront)")

	v, err = q.GetBack()
	assert.NoError(t, err)
	assert.Equal(t, "b", v, "back is b (Put)")
}

// TestDoubleEndedQueueImpl_MixedComplex 复杂双端混合序列，验证四方向协同。
func TestDoubleEndedQueueImpl_MixedComplex(t *testing.T) {
	q := NewDoubleEndedQueue(nil)
	defer q.Shutdown()

	// 构造序列：PutFront(1) Put(2) PutFront(0) Put(3)，期望顺序 [0,1,2,3]。
	assert.NoError(t, q.PutFront(1)) // [1]
	assert.NoError(t, q.Put(2))      // [1,2]
	assert.NoError(t, q.PutFront(0)) // [0,1,2]
	assert.NoError(t, q.Put(3))      // [0,1,2,3]

	assert.Equal(t, []any{0, 1, 2, 3}, q.Values(), "Values reflects front->back order")

	// 两端交替弹出验证。
	v, _ := q.Get()
	assert.Equal(t, 0, v)
	v, _ = q.GetBack()
	assert.Equal(t, 3, v)
	v, _ = q.Get()
	assert.Equal(t, 1, v)
	v, _ = q.GetBack()
	assert.Equal(t, 2, v)

	assert.Equal(t, 0, q.Len())
}

// TestDoubleEndedQueueImpl_GetBack_Empty 空队列 GetBack 返回 ErrQueueIsEmpty。
func TestDoubleEndedQueueImpl_GetBack_Empty(t *testing.T) {
	q := NewDoubleEndedQueue(nil)
	defer q.Shutdown()

	v, err := q.GetBack()
	assert.ErrorIs(t, err, ErrQueueIsEmpty)
	assert.Nil(t, v)
}

// TestDoubleEndedQueueImpl_PutFront_Nil PutFront(nil) 返回 ErrElementIsNil。
func TestDoubleEndedQueueImpl_PutFront_Nil(t *testing.T) {
	q := NewDoubleEndedQueue(nil)
	defer q.Shutdown()

	assert.ErrorIs(t, q.PutFront(nil), ErrElementIsNil)
}

// TestDoubleEndedQueueImpl_Closed 关停后 PutFront/GetBack 均返回 ErrQueueIsClosed。
func TestDoubleEndedQueueImpl_Closed(t *testing.T) {
	q := NewDoubleEndedQueue(nil)

	assert.NoError(t, q.Put("a"))

	q.Shutdown()

	assert.ErrorIs(t, q.PutFront("b"), ErrQueueIsClosed, "PutFront after shutdown is rejected")

	v, err := q.GetBack()
	assert.ErrorIs(t, err, ErrQueueIsClosed, "GetBack after shutdown is rejected")
	assert.Nil(t, v)
	assert.True(t, q.IsClosed())
}

// TestDoubleEndedQueueImpl_Idempotent_PutFrontDup 幂等模式下 PutFront 重复值被拒绝。
func TestDoubleEndedQueueImpl_Idempotent_PutFrontDup(t *testing.T) {
	q := NewDoubleEndedQueue(NewQueueConfig().WithValueIdempotent())
	defer q.Shutdown()

	assert.NoError(t, q.PutFront("dup"))
	assert.ErrorIs(t, q.PutFront("dup"), ErrElementAlreadyExist)
	assert.Equal(t, 1, q.Len())

	// Put 与 PutFront 共享幂等集合。
	assert.ErrorIs(t, q.Put("dup"), ErrElementAlreadyExist)
	assert.Equal(t, 1, q.Len())
}

// TestDoubleEndedQueueImpl_Idempotent_GetBackDone 幂等模式下 GetBack + Done 后值可再次 Put。
func TestDoubleEndedQueueImpl_Idempotent_GetBackDone(t *testing.T) {
	q := NewDoubleEndedQueue(NewQueueConfig().WithValueIdempotent())
	defer q.Shutdown()

	assert.NoError(t, q.Put("x"))      // [x]
	assert.NoError(t, q.PutFront("y")) // [y,x]

	// GetBack 从队尾取出 x。
	v, err := q.GetBack()
	assert.NoError(t, err)
	assert.Equal(t, "x", v)

	// Done 清理 processing。
	q.Done(v)

	// 取出的值可再次 Put。
	assert.NoError(t, q.Put("x")) // [y,x]
	assert.Equal(t, 2, q.Len())

	// 再次 GetBack 验证。
	v2, err := q.GetBack()
	assert.NoError(t, err)
	assert.Equal(t, "x", v2)
	q.Done(v2)
}

// TestDequeAlias 验证 Deque 别名与 DoubleEndedQueue 等价。
func TestDequeAlias(t *testing.T) {
	d := NewDeque(nil)
	defer d.Shutdown()

	assert.NoError(t, d.PutFront(1))
	assert.NoError(t, d.Put(2))

	v, err := d.Get()
	assert.NoError(t, err)
	assert.Equal(t, 1, v)

	v, err = d.GetBack()
	assert.NoError(t, err)
	assert.Equal(t, 2, v)

	// 类型别名等价性验证。
	var _ DoubleEndedQueue = d
	assert.Equal(t, 0, d.Len())
}

// TestDoubleEndedQueueImpl_DrainTracking_InFlightCounting 验证 DrainTracking 模式下
// inFlight 计数：Get/GetBack +1，Done -1，Put/PutFront 不影响计数。
func TestDoubleEndedQueueImpl_DrainTracking_InFlightCounting(t *testing.T) {
	q := NewDoubleEndedQueue(NewQueueConfig().WithDrainTracking()).(*doubleEndedQueueImpl)
	defer q.Shutdown()

	assert.NoError(t, q.Put("a"))
	assert.NoError(t, q.PutFront("b"))
	assert.Equal(t, int64(0), q.inFlight.Load(), "Put/PutFront must not touch the in-flight counter")

	// GetBack 弹出，inFlight +1。
	v, err := q.GetBack()
	assert.NoError(t, err)
	assert.Equal(t, "a", v)
	assert.Equal(t, int64(1), q.inFlight.Load(), "GetBack must increment in-flight like Get")

	// Get 弹出，inFlight 再 +1。
	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "b", v)
	assert.Equal(t, int64(2), q.inFlight.Load())

	// Done 配对递减至零。
	q.Done("a")
	assert.Equal(t, int64(1), q.inFlight.Load())
	q.Done("b")
	assert.Equal(t, int64(0), q.inFlight.Load())
}

// TestDoubleEndedQueueImpl_Idempotent_PutFrontWhileProcessing 验证幂等模式下
// 处理中 PutFront 仅打挂起标记，Done 后重入队至队尾（前插语义退化）。
func TestDoubleEndedQueueImpl_Idempotent_PutFrontWhileProcessing(t *testing.T) {
	q := NewDoubleEndedQueue(NewQueueConfig().WithValueIdempotent())
	defer q.Shutdown()

	assert.NoError(t, q.Put("job"))   // [job]
	assert.NoError(t, q.Put("other")) // [job,other]

	// job 被 Get 取出。
	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "job", v) // [other]

	// 处理中 PutFront 同值：接受挂起标记，不入队。
	assert.NoError(t, q.PutFront("job"), "PutFront while processing must be accepted as a pending mark")
	assert.Equal(t, 1, q.Len(), "pending mark must not enter the list before Done")
	assert.Equal(t, []any{"other"}, q.Values())

	// Done 触发重入队至队尾。
	q.Done("job")
	assert.Equal(t, 2, q.Len(), "Done must requeue the pending element")
	assert.Equal(t, []any{"other", "job"}, q.Values(), "requeue appends to the back, front semantics degrade")

	// 验证消费序：先 other 后 job。
	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "other", v)
	q.Done(v)

	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "job", v)
	q.Done(v)

	assert.Equal(t, 0, q.Len())
}

// TestDoubleEndedQueueImpl_GetWithContext_WokenByPutFront 验证 GetWithContext
// 阻塞后可被 PutFront 唤醒。
func TestDoubleEndedQueueImpl_GetWithContext_WokenByPutFront(t *testing.T) {
	q := NewDoubleEndedQueue(nil)
	defer q.Shutdown()

	bq := blockingGetOf(t, q)

	type result struct {
		value any
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		v, err := bq.GetWithContext(context.Background())
		ch <- result{v, err}
	}()

	// 确保等待者已注册再 PutFront。“先等待后入队”的唤醒路径。
	time.Sleep(20 * time.Millisecond)

	assert.NoError(t, q.PutFront("front-job"))

	select {
	case r := <-ch:
		assert.NoError(t, r.err)
		assert.Equal(t, "front-job", r.value, "PutFront must wake a blocked GetWithContext")
	case <-time.After(2 * time.Second):
		t.Fatal("GetWithContext did not wake after PutFront: lost wakeup")
	}
}

func TestDoubleEndedQueueImpl_Concurrent(t *testing.T) {
	q := NewDoubleEndedQueue(nil)

	const workers = 8
	const perWorker = 200

	consumerWG := sync.WaitGroup{}
	consumerWG.Add(workers)
	for c := 0; c < workers; c++ {
		go func(id int) {
			defer consumerWG.Done()
			for {
				var err error
				if id%2 == 0 {
					_, err = q.Get()
				} else {
					_, err = q.GetBack()
				}
				if err != nil {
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
		}(c)
	}

	producerWG := sync.WaitGroup{}
	producerWG.Add(workers)
	for p := 0; p < workers; p++ {
		go func(id int) {
			defer producerWG.Done()
			for j := 0; j < perWorker; j++ {
				if j%2 == 0 {
					assert.NoError(t, q.PutFront(id*perWorker+j))
				} else {
					assert.NoError(t, q.Put(id*perWorker+j))
				}
			}
		}(p)
	}

	producerWG.Wait()
	q.Shutdown()
	consumerWG.Wait()

	assert.Equal(t, 0, q.Len())
	assert.True(t, q.IsClosed())
}

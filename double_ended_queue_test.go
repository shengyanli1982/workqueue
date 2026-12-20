package workqueue

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TestDoubleEndedQueueImpl_PutGet_FIFO 验证 Put/Get 为 FIFO 方向：
// 队尾入、队首出。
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

// TestDoubleEndedQueueImpl_PutFrontGetBack 验证 PutFront/GetBack 双端操作：
// 队首入、队尾出。
func TestDoubleEndedQueueImpl_PutFrontGetBack(t *testing.T) {
	q := NewDoubleEndedQueue(nil)
	defer q.Shutdown()

	assert.NoError(t, q.PutFront("a"))
	assert.NoError(t, q.PutFront("b"))
	assert.NoError(t, q.PutFront("c"))

	// PutFront 依次插到队首，序列为 [c,b,a]，GetBack 从队尾弹出 a、b、c。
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

// TestDoubleEndedQueueImpl_Mixed 混合序列精确断言：
// PutFront(a)、Put(b) → Get=a（队首）、GetBack=b（队尾）。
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

// TestDoubleEndedQueueImpl_MixedComplex 更复杂的双端混合序列，验证四个方向协同。
func TestDoubleEndedQueueImpl_MixedComplex(t *testing.T) {
	q := NewDoubleEndedQueue(nil)
	defer q.Shutdown()

	// 构造序列：PutFront(1) PutBack(2) PutFront(0) PutBack(3)
	// 期望内部顺序 [0,1,2,3]（front->back）。
	assert.NoError(t, q.PutFront(1)) // [1]
	assert.NoError(t, q.Put(2))      // [1,2]
	assert.NoError(t, q.PutFront(0)) // [0,1,2]
	assert.NoError(t, q.Put(3))      // [0,1,2,3]

	assert.Equal(t, []any{0, 1, 2, 3}, q.Values(), "Values reflects front->back order")

	// 两端交替弹出：Get->0, GetBack->3, Get->1, GetBack->2。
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

// TestDoubleEndedQueueImpl_Idempotent_PutFrontDup 幂等模式下 PutFront 重复值
// 返回 ErrElementAlreadyExist，不增加长度。
func TestDoubleEndedQueueImpl_Idempotent_PutFrontDup(t *testing.T) {
	q := NewDoubleEndedQueue(NewQueueConfig().WithValueIdempotent())
	defer q.Shutdown()

	assert.NoError(t, q.PutFront("dup"))
	assert.ErrorIs(t, q.PutFront("dup"), ErrElementAlreadyExist)
	assert.Equal(t, 1, q.Len())

	// Put 与 PutFront 共享同一幂等集合：Put 同值也应被拒。
	assert.ErrorIs(t, q.Put("dup"), ErrElementAlreadyExist)
	assert.Equal(t, 1, q.Len())
}

// TestDoubleEndedQueueImpl_Idempotent_GetBackDone 幂等模式下 GetBack 取出后
// Done 正常清理，且取出的值可再次 Put（不再被视为重复或处理中）。
func TestDoubleEndedQueueImpl_Idempotent_GetBackDone(t *testing.T) {
	q := NewDoubleEndedQueue(NewQueueConfig().WithValueIdempotent())
	defer q.Shutdown()

	assert.NoError(t, q.Put("x"))      // [x]
	assert.NoError(t, q.PutFront("y")) // [y,x]

	// 序列 [y,x]，GetBack 从队尾取出 x，x 进入 processing。
	v, err := q.GetBack()
	assert.NoError(t, err)
	assert.Equal(t, "x", v)

	// Done 正常清理：x 从 processing 移除。
	q.Done(v)

	// GetBack 取出的值可再次 Put（共享同一幂等集合）。
	assert.NoError(t, q.Put("x")) // [y,x]
	assert.Equal(t, 2, q.Len())

	// 再次 GetBack 仍可取出 x。
	v2, err := q.GetBack()
	assert.NoError(t, err)
	assert.Equal(t, "x", v2)
	q.Done(v2)
}

// TestDequeAlias 验证 NewDeque/Deque 别名与 NewDoubleEndedQueue/DoubleEndedQueue 等同。
func TestDequeAlias(t *testing.T) {
	var d Deque = NewDeque(nil)
	defer d.Shutdown()

	assert.NoError(t, d.PutFront(1))
	assert.NoError(t, d.Put(2))

	v, err := d.Get()
	assert.NoError(t, err)
	assert.Equal(t, 1, v)

	v, err = d.GetBack()
	assert.NoError(t, err)
	assert.Equal(t, 2, v)

	// 类型别名等价：Deque 与 DoubleEndedQueue 是同一类型。
	var deq DoubleEndedQueue = d
	assert.Equal(t, 0, deq.Len())
}

// TestDoubleEndedQueueImpl_Concurrent 并发混合双端操作竞态安全（-race 下通过）。
// 生产者交替 PutFront/Put 全部完成后再关停，消费者交替 Get/GetBack 循环至关闭退出。
// goroutine 以参数传入循环变量，与既有测试风格一致（go.mod 已为 1.23，Go 1.22+ 循环变量为 per-iteration 语义，不再有捕获问题）。
// TestDoubleEndedQueueImpl_DrainTracking_InFlightCounting 验证非幂等 +
// WithDrainTracking 模式下的 inFlight 计数路径：GetBack 与 Get 同簿记（+1），
// Done 配对递减（-1），Put/PutFront 不触碰计数。
func TestDoubleEndedQueueImpl_DrainTracking_InFlightCounting(t *testing.T) {
	q := NewDoubleEndedQueue(NewQueueConfig().WithDrainTracking()).(*doubleEndedQueueImpl)
	defer q.Shutdown()

	assert.NoError(t, q.Put("a"))
	assert.NoError(t, q.PutFront("b"))
	assert.Equal(t, int64(0), q.inFlight.Load(), "Put/PutFront must not touch the in-flight counter")

	// GetBack 从队尾弹出，在途计数 +1（与 Get 共享同一簿记分支）。
	v, err := q.GetBack()
	assert.NoError(t, err)
	assert.Equal(t, "a", v)
	assert.Equal(t, int64(1), q.inFlight.Load(), "GetBack must increment in-flight like Get")

	// Get 从队首弹出，再 +1。
	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "b", v)
	assert.Equal(t, int64(2), q.inFlight.Load())

	// Done 配对递减，全部完成后归零，ShutdownWithDrain 据此判定排空完成。
	q.Done("a")
	assert.Equal(t, int64(1), q.inFlight.Load())
	q.Done("b")
	assert.Equal(t, int64(0), q.inFlight.Load())
}

// TestDoubleEndedQueueImpl_Idempotent_PutFrontWhileProcessing 验证幂等模式下
// 元素处于处理中时 PutFront 仅打挂起标记不重复入队，Done 后统一重入队至队尾
// （前插语义在该路径退化）。
func TestDoubleEndedQueueImpl_Idempotent_PutFrontWhileProcessing(t *testing.T) {
	q := NewDoubleEndedQueue(NewQueueConfig().WithValueIdempotent())
	defer q.Shutdown()

	assert.NoError(t, q.Put("job"))   // [job]
	assert.NoError(t, q.Put("other")) // [job,other]

	// job 被 Get 取出进入 processing。
	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "job", v) // [other]

	// 处理中 PutFront 同值：接受（挂起标记），但尚不入队。
	assert.NoError(t, q.PutFront("job"), "PutFront while processing must be accepted as a pending mark")
	assert.Equal(t, 1, q.Len(), "pending mark must not enter the list before Done")
	assert.Equal(t, []any{"other"}, q.Values())

	// Done 触发重入队：统一追加至队尾而非队首（前插语义退化）。
	q.Done("job")
	assert.Equal(t, 2, q.Len(), "Done must requeue the pending element")
	assert.Equal(t, []any{"other", "job"}, q.Values(), "requeue appends to the back, front semantics degrade")

	// 消费序钉住重入队位置：先 other 后 job。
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
// 在空队列上阻塞后可被 PutFront 唤醒（PutFront 入队后经 notifyWaitersLocked 广播）。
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

	// 确保等待者已注册再 PutFront，构造“先等待后入队”的唤醒路径。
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

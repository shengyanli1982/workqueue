package workqueue

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestBoundedBlockingQueue_PutWithContext_BlockUntilGet(t *testing.T) {
	q := NewBoundedBlockingQueue(NewBoundedBlockingQueueConfig().WithCapacity(1))
	defer q.Shutdown()

	assert.NoError(t, q.Put("first"))

	result := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		result <- q.PutWithContext(ctx, "second")
	}()

	time.Sleep(30 * time.Millisecond)
	select {
	case err := <-result:
		t.Fatalf("put should block but returned: %v", err)
	default:
	}

	v, err := q.GetWithContext(context.Background())
	assert.NoError(t, err)
	assert.Equal(t, "first", v)

	assert.NoError(t, <-result)

	v, err = q.GetWithContext(context.Background())
	assert.NoError(t, err)
	assert.Equal(t, "second", v)
}

func TestBoundedBlockingQueue_GetWithContext_Timeout(t *testing.T) {
	q := NewBoundedBlockingQueue(NewBoundedBlockingQueueConfig().WithCapacity(1))
	defer q.Shutdown()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()

	_, err := q.GetWithContext(ctx)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestBoundedBlockingQueue_PutWithContext_Timeout(t *testing.T) {
	q := NewBoundedBlockingQueue(NewBoundedBlockingQueueConfig().WithCapacity(1))
	defer q.Shutdown()

	assert.NoError(t, q.Put("first"))

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()

	err := q.PutWithContext(ctx, "second")
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestBoundedBlockingQueue_ShutdownWakeup(t *testing.T) {
	q := NewBoundedBlockingQueue(NewBoundedBlockingQueueConfig().WithCapacity(1))

	result := make(chan error, 1)
	go func() {
		_, err := q.GetWithContext(context.Background())
		result <- err
	}()

	time.Sleep(20 * time.Millisecond)
	q.Shutdown()

	err := <-result
	assert.ErrorIs(t, err, ErrQueueIsClosed)
}

func TestBoundedBlockingQueue_GetWithContext_ReleasesSlotOnGetError(t *testing.T) {
	q := NewBoundedBlockingQueue(NewBoundedBlockingQueueConfig().WithCapacity(1)).(*boundedBlockingQueueImpl)
	defer q.Shutdown()

	// 模拟异常路径：items 信号已就绪，但底层队列为空。
	<-q.slots
	q.items <- struct{}{}

	// 阻塞消费在关停竞态下应将 ErrQueueIsEmpty 对齐为 ErrQueueIsClosed。
	_, err := q.GetWithContext(context.Background())
	assert.ErrorIs(t, err, ErrQueueIsClosed)

	// 错误路径必须释放槽位，后续入队不阻塞。
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	assert.NoError(t, q.PutWithContext(ctx, "ok"))
}

// TestBoundedBlockingQueue_Get_AlignsEmptyToClosed 验证阻塞 Get() 与 GetWithContext
// 语义对齐：关停竞态下 ErrQueueIsEmpty 应对齐为 ErrQueueIsClosed，槽位正常释放。
func TestBoundedBlockingQueue_Get_AlignsEmptyToClosed(t *testing.T) {
	q := NewBoundedBlockingQueue(NewBoundedBlockingQueueConfig().WithCapacity(1)).(*boundedBlockingQueueImpl)
	defer q.Shutdown()

	// 模拟异常路径：items 信号已就绪，但底层队列为空。
	<-q.slots
	q.items <- struct{}{}

	_, err := q.Get()
	assert.ErrorIs(t, err, ErrQueueIsClosed)

	// 错误路径必须释放槽位：后续容量 1 的入队不阻塞。
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	assert.NoError(t, q.PutWithContext(ctx, "ok"))
}

// TestBoundedBlockingQueue_RejectsIdempotentConfig 验证幂等配置在构造时 fail-fast（panic）：
// 幂等挂起标记与 Done 重入队破坏了双 channel 信号与内层元素的 1:1 配对，会导致 Get 永久阻塞。
func TestBoundedBlockingQueue_RejectsIdempotentConfig(t *testing.T) {
	config := NewBoundedBlockingQueueConfig().WithCapacity(8)
	config.WithValueIdempotent()

	assert.PanicsWithValue(t,
		"workqueue: BoundedBlockingQueue does not support WithValueIdempotent: "+
			"idempotent pending-marker and Done-requeue break the 1:1 pairing "+
			"between items tokens and inner elements, hanging Get forever; "+
			"use Queue, LIFOQueue, DoubleEndedQueue, FairQueue, ParkingLotQueue, "+
			"RetryQueue, LeasedQueue, DeadLetterQueue or TimerQueue for idempotent semantics",
		func() { NewBoundedBlockingQueue(config) },
	)
}

// TestBoundedBlockingQueue_ConcurrentPutShutdown_RejectAfterClose 并发 Put + Shutdown 压力测试（-race）：
//   - 运行期间 Put 只返回 nil 或 ErrQueueIsClosed；
//   - Shutdown 后所有 Put 必须返回 ErrQueueIsClosed。
func TestBoundedBlockingQueue_ConcurrentPutShutdown_RejectAfterClose(t *testing.T) {
	const rounds = 50
	for r := 0; r < rounds; r++ {
		q := NewBoundedBlockingQueue(NewBoundedBlockingQueueConfig().WithCapacity(4))

		var wg sync.WaitGroup
		// 生产者持续 Put 直到观察到关停错误。
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for j := 0; j < 10000; j++ {
					value := id*10000 + j
					var err error
					if id%2 == 0 {
						err = q.Put(value)
					} else {
						err = q.PutWithContext(context.Background(), value)
					}
					if err != nil {
						if !errors.Is(err, ErrQueueIsClosed) {
							t.Errorf("round %d: Put returned unexpected error: %v", r, err)
						}
						return
					}
				}
			}(i)
		}
		// 消费者加速槽位周转。
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					if _, err := q.Get(); err != nil {
						return
					}
				}
			}()
		}

		// 变化关停相位，覆盖不同交错时序。
		time.Sleep(time.Duration(r%5) * time.Millisecond)
		q.Shutdown()
		wg.Wait()

		// 钉住：close 后所有 Put 必须返回 ErrQueueIsClosed 而非 nil。
		for i := 0; i < 16; i++ {
			assert.ErrorIs(t, q.Put(i), ErrQueueIsClosed, "Put after Shutdown must be rejected")
			assert.ErrorIs(t, q.PutWithContext(context.Background(), i), ErrQueueIsClosed,
				"PutWithContext after Shutdown must be rejected")
		}
	}
}

// TestBoundedBlockingQueue_FastPath_BlockedWakeupByShutdown 验证快速通道 miss 后落回的阻塞 select 仍被 Shutdown 唤醒，不丢唤醒。
func TestBoundedBlockingQueue_FastPath_BlockedWakeupByShutdown(t *testing.T) {
	t.Run("PutBlockedOnFullQueue", func(t *testing.T) {
		q := NewBoundedBlockingQueue(NewBoundedBlockingQueueConfig().WithCapacity(1))
		assert.NoError(t, q.Put("fill")) // 占满槽位，后续 Put 快速通道 miss

		errc := make(chan error, 1)
		go func() { errc <- q.Put("blocked") }()
		time.Sleep(20 * time.Millisecond) // 确保 goroutine 已进入阻塞 select

		q.Shutdown()
		select {
		case err := <-errc:
			assert.ErrorIs(t, err, ErrQueueIsClosed)
		case <-time.After(2 * time.Second):
			t.Fatal("blocked Put not woken by Shutdown: lost wakeup on fallback select")
		}
	})

	t.Run("GetBlockedOnEmptyQueue", func(t *testing.T) {
		q := NewBoundedBlockingQueue(NewBoundedBlockingQueueConfig().WithCapacity(1))

		errc := make(chan error, 1)
		go func() { _, err := q.Get(); errc <- err }()
		time.Sleep(20 * time.Millisecond) // 确保 goroutine 已进入阻塞 select

		q.Shutdown()
		select {
		case err := <-errc:
			assert.ErrorIs(t, err, ErrQueueIsClosed)
		case <-time.After(2 * time.Second):
			t.Fatal("blocked Get not woken by Shutdown: lost wakeup on fallback select")
		}
	})
}

// TestBoundedBlockingQueue_FastPath_CtxCancelPriority 验证 ctx 已取消时，即便令牌就绪也必须确定性返回 ctx.Err()。
func TestBoundedBlockingQueue_FastPath_CtxCancelPriority(t *testing.T) {
	q := NewBoundedBlockingQueue(NewBoundedBlockingQueueConfig().WithCapacity(1))
	defer q.Shutdown()

	assert.NoError(t, q.Put("v")) // items 令牌就绪

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := q.GetWithContext(ctx)
	assert.ErrorIs(t, err, context.Canceled)

	err = q.PutWithContext(ctx, "x") // 容量已满，应返回取消错误
	assert.ErrorIs(t, err, context.Canceled)

	// 令牌未被取消路径消耗，新 ctx 仍可正常取出。
	v, err := q.GetWithContext(context.Background())
	assert.NoError(t, err)
	assert.Equal(t, "v", v)
}

// TestBoundedBlockingQueue_FastPath_TokenConservation 验证并发压力下令牌守恒：
// slots+items 总数恒等于容量，元素不丢不重。
func TestBoundedBlockingQueue_FastPath_TokenConservation(t *testing.T) {
	const (
		capacity    = 8
		goroutines  = 4
		perRoutine  = 500
		valueOffset = 1_000_000
	)
	q := NewBoundedBlockingQueue(NewBoundedBlockingQueueConfig().WithCapacity(capacity)).(*boundedBlockingQueueImpl)
	defer q.Shutdown()

	var putSum, getSum atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < perRoutine; j++ {
				value := int64(id*perRoutine+j) + valueOffset
				var err error
				if id%2 == 0 {
					err = q.Put(value)
				} else {
					err = q.PutWithContext(context.Background(), value)
				}
				if err != nil {
					t.Errorf("Put must succeed before shutdown: %v", err)
					return
				}
				putSum.Add(value)
			}
		}(i)
	}
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < perRoutine; j++ {
				var (
					v   any
					err error
				)
				if id%2 == 0 {
					v, err = q.Get()
				} else {
					v, err = q.GetWithContext(context.Background())
				}
				if err != nil {
					t.Errorf("Get must succeed before shutdown: %v", err)
					return
				}
				getSum.Add(v.(int64))
			}
		}(i)
	}
	wg.Wait()

	// 令牌守恒：slots + items == capacity，队内元素与 items 信号 1:1。
	assert.Equal(t, capacity, len(q.slots)+len(q.items), "token conservation broken")
	assert.Equal(t, len(q.items), q.Queue.Len(), "items tokens must pair with inner elements")
	assert.Equal(t, putSum.Load(), getSum.Load(), "element loss or duplication detected")
}

// TestBoundedBlockingQueue_FastPath_ConcurrentShutdownDrain 快速通道与 drain 并发测试（-race）：
//   - ShutdownWithDrain 后 Put 不得再成功；
//   - Get 只返回值或 ErrQueueIsClosed；
//   - 关停后所有 goroutine 必须被唤醒。
func TestBoundedBlockingQueue_FastPath_ConcurrentShutdownDrain(t *testing.T) {
	const rounds = 20
	for r := 0; r < rounds; r++ {
		q := NewBoundedBlockingQueue(NewBoundedBlockingQueueConfig().WithCapacity(4)).(*boundedBlockingQueueImpl)
		var drainDone atomic.Bool
		var putOK, getOK atomic.Int64

		var wg sync.WaitGroup
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for j := 0; j < 2000; j++ {
					before := drainDone.Load()
					var err error
					if id%2 == 0 {
						err = q.Put(j)
					} else {
						err = q.PutWithContext(context.Background(), j)
					}
					if err == nil {
						if before {
							t.Errorf("round %d: Put succeeded after drain completed", r)
						}
						putOK.Add(1)
						continue
					}
					if !errors.Is(err, ErrQueueIsClosed) {
						t.Errorf("round %d: Put returned unexpected error: %v", r, err)
					}
					return
				}
			}(i)
		}
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for {
					var err error
					if id%2 == 0 {
						_, err = q.Get()
					} else {
						_, err = q.GetWithContext(context.Background())
					}
					if err != nil {
						if !errors.Is(err, ErrQueueIsClosed) {
							t.Errorf("round %d: Get returned unexpected error: %v", r, err)
						}
						return
					}
					getOK.Add(1)
				}
			}(i)
		}

		// 变化 drain 触发相位，覆盖不同交错时序。
		time.Sleep(time.Duration(r%4) * time.Millisecond)
		drainCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		drainErr := q.ShutdownWithDrain(drainCtx)
		cancel()
		assert.NoError(t, drainErr, "round %d: drain should complete within timeout", r)
		drainDone.Store(true)

		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("round %d: goroutines hung after ShutdownWithDrain: lost wakeup", r)
		}
		assert.LessOrEqual(t, getOK.Load(), putOK.Load(),
			"round %d: consumed more items than produced", r)
	}
}

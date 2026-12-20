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

	// G3 契约：阻塞消费永不返回 ErrQueueIsEmpty——令牌与元素配对下该窗口
	// 仅存在于关停竞态，透传的空队列错误对齐为 ErrQueueIsClosed。
	_, err := q.GetWithContext(context.Background())
	assert.ErrorIs(t, err, ErrQueueIsClosed)

	// 本测试的核心意图不变：错误路径必须释放槽位，后续容量 1 的入队不阻塞。
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	assert.NoError(t, q.PutWithContext(ctx, "ok"))
}

// TestBoundedBlockingQueue_Get_AlignsEmptyToClosed 钉住 P1-2 修复：阻塞 Get()
// 入口与 GetWithContext 语义对齐（G3 契约：阻塞消费永不返回 ErrQueueIsEmpty）。
// items 令牌已就绪而内层为空的关停竞态窗口下，透传的 ErrQueueIsEmpty 必须对齐为
// ErrQueueIsClosed，且槽位照常释放。修复前 Get() 原样透传 ErrQueueIsEmpty（RED）。
func TestBoundedBlockingQueue_Get_AlignsEmptyToClosed(t *testing.T) {
	q := NewBoundedBlockingQueue(NewBoundedBlockingQueueConfig().WithCapacity(1)).(*boundedBlockingQueueImpl)
	defer q.Shutdown()

	// 模拟异常路径（与 GetWithContext 对齐测试同构造）：items 信号已就绪，但底层队列为空。
	<-q.slots
	q.items <- struct{}{}

	_, err := q.Get()
	assert.ErrorIs(t, err, ErrQueueIsClosed)

	// 错误路径必须释放槽位：后续容量 1 的入队不阻塞。
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	assert.NoError(t, q.PutWithContext(ctx, "ok"))
}

// TestBoundedBlockingQueue_RejectsIdempotentConfig 钉住 P0 修复：幂等配置必须在
// 构造时 fail-fast（panic）。修复前该组合确定性挂死（单线程可复现）：
// Put(v)→Get()→Put(v) 打挂起标记（内层 list 仍空但 bounded 层已发 items 信号）
// →Get() 吞掉信号返回 ErrQueueIsEmpty→Done(v) 内层重入队 list=[v]，而 bounded
// 层无 Done 覆写、无人补发 items 信号→此后 Get 永久阻塞而 Len()==1。
// 根因：双 channel 信号与内层元素的 1:1 配对假设被幂等挂起标记/Done 重入队破坏。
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

// TestBoundedBlockingQueue_ConcurrentPutShutdown_RejectAfterClose 为 #6(P2) 钉住测试：
// 并发 Put/PutWithContext + Shutdown 压力（-race 运行），断言：
//   - 运行期间 Put 只可能返回 nil 或 ErrQueueIsClosed（不透传其他错误）；
//   - Shutdown 返回后，所有 Put/PutWithContext 必须返回 ErrQueueIsClosed 而非 nil。
//
// Shutdown 本身允许丢弃已入队元素，故不断言丢失为零；本修复在获取槽位后复查
// IsClosed，提前拒绝关停后的入队，缩小“Put 成功后元素被静默丢弃”的窗口。
func TestBoundedBlockingQueue_ConcurrentPutShutdown_RejectAfterClose(t *testing.T) {
	const rounds = 50
	for r := 0; r < rounds; r++ {
		q := NewBoundedBlockingQueue(NewBoundedBlockingQueueConfig().WithCapacity(4))

		var wg sync.WaitGroup
		// 生产者持续 Put 直到观察到关停错误，保证与 Shutdown 存在真实并发重叠。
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
		// 消费者加速槽位周转，触发 Get 后 releaseSlot 回填 slots 的路径。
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

		// 变化关停相位，覆盖“select 阻塞中 / 刚通过 select / 复查点前后”等交错。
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

// TestBoundedBlockingQueue_FastPath_BlockedWakeupByShutdown 钉住快速通道不丢唤醒：
// 快速通道 miss（队列满/空）后落回的阻塞 select 必须仍被 Shutdown 唤醒。
// 若落回路径遗漏 closed case，goroutine 将永久阻塞，由超时分支 FAIL 暴露。
func TestBoundedBlockingQueue_FastPath_BlockedWakeupByShutdown(t *testing.T) {
	t.Run("PutBlockedOnFullQueue", func(t *testing.T) {
		q := NewBoundedBlockingQueue(NewBoundedBlockingQueueConfig().WithCapacity(1))
		assert.NoError(t, q.Put("fill")) // 占满唯一槽位，后续 Put 快速通道必 miss

		errc := make(chan error, 1)
		go func() { errc <- q.Put("blocked") }()
		time.Sleep(20 * time.Millisecond) // 确保 goroutine 已落回阻塞 select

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
		time.Sleep(20 * time.Millisecond) // 确保 goroutine 已落回阻塞 select

		q.Shutdown()
		select {
		case err := <-errc:
			assert.ErrorIs(t, err, ErrQueueIsClosed)
		case <-time.After(2 * time.Second):
			t.Fatal("blocked Get not woken by Shutdown: lost wakeup on fallback select")
		}
	})
}

// TestBoundedBlockingQueue_FastPath_CtxCancelPriority 钉住 ctx 变体快速通道的
// 取消优先语义：ctx 已取消时，即便 items/slots 令牌就绪（快速通道可命中），
// 也必须确定性返回 ctx.Err()。原三路 select 在 ctx.Done 与令牌 case 同时就绪
// 时随机二选一，返回 ctx.Err() 本就是合法结果，此处仅将其确定化。
func TestBoundedBlockingQueue_FastPath_CtxCancelPriority(t *testing.T) {
	q := NewBoundedBlockingQueue(NewBoundedBlockingQueueConfig().WithCapacity(1))
	defer q.Shutdown()

	assert.NoError(t, q.Put("v")) // items 令牌就绪，快速通道本可直接命中

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := q.GetWithContext(ctx)
	assert.ErrorIs(t, err, context.Canceled)

	err = q.PutWithContext(ctx, "x") // 容量 1 已满，无论快慢路径都须返回取消错误
	assert.ErrorIs(t, err, context.Canceled)

	// 令牌未被取消路径消耗：新 ctx 仍可正常取出元素。
	v, err := q.GetWithContext(context.Background())
	assert.NoError(t, err)
	assert.Equal(t, "v", v)
}

// TestBoundedBlockingQueue_FastPath_TokenConservation 钉住快速通道令牌守恒：
// 并发 Put/Get 压力（混合快/慢路径、ctx 与非 ctx 入口）静默后，
// slots+items 令牌总数必须恒等于容量（1:1 配对不泄漏、不重复），
// 且消费到的元素与生产投入完全一致（不丢元素、不重复投递）。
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

	// 静默后令牌守恒：slots + items == capacity，且队内元素与 items 信号 1:1。
	assert.Equal(t, capacity, len(q.slots)+len(q.items), "token conservation broken")
	assert.Equal(t, len(q.items), q.Queue.Len(), "items tokens must pair with inner elements")
	assert.Equal(t, putSum.Load(), getSum.Load(), "element loss or duplication detected")
}

// TestBoundedBlockingQueue_FastPath_ConcurrentShutdownDrain 钉住快速通道与
// drain 并发（-race 运行）：
//   - ShutdownWithDrain 完成后（drainDone 已置位），任何 Put 不得再成功；
//   - 所有 Get 只返回值或 ErrQueueIsClosed，消费总数不超过生产成功总数；
//   - closeNow 后所有阻塞 goroutine 必须被唤醒（wg.Wait 超时即 FAIL）。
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

		// 变化 drain 触发相位，覆盖快速通道命中/miss 与 draining 置位的交错。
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

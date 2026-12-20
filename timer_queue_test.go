package workqueue

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestTimerQueue_Order(t *testing.T) {
	q := NewTimerQueue(nil)
	defer q.Shutdown()

	now := time.Now()
	assert.NoError(t, q.PutAt("late", now.Add(60*time.Millisecond)))
	assert.NoError(t, q.PutAt("early", now.Add(20*time.Millisecond)))

	v1, err := waitQueueGet(t, q, 200*time.Millisecond)
	assert.NoError(t, err)
	assert.Equal(t, "early", v1)

	v2, err := waitQueueGet(t, q, 200*time.Millisecond)
	assert.NoError(t, err)
	assert.Equal(t, "late", v2)
}

func TestTimerQueue_Cancel(t *testing.T) {
	q := NewTimerQueue(nil)
	defer q.Shutdown()

	assert.NoError(t, q.PutAfter("cancel-me", 40*time.Millisecond))
	assert.True(t, q.Cancel("cancel-me"))

	time.Sleep(60 * time.Millisecond)
	_, err := q.Get()
	assert.ErrorIs(t, err, ErrQueueIsEmpty)
}

func TestTimerQueue_PutAfter_Immediate(t *testing.T) {
	q := NewTimerQueue(nil)
	defer q.Shutdown()

	assert.NoError(t, q.PutAfter("immediate", -10*time.Millisecond))

	value, err := waitQueueGet(t, q, 80*time.Millisecond)
	assert.NoError(t, err)
	assert.Equal(t, "immediate", value)
}

func TestTimerQueue_Close(t *testing.T) {
	q := NewTimerQueue(nil)
	q.Shutdown()

	assert.ErrorIs(t, q.PutAfter("x", time.Second), ErrQueueIsClosed)
}

func TestTimerQueue_CancelNotFound(t *testing.T) {
	q := NewTimerQueue(nil)
	defer q.Shutdown()

	assert.False(t, q.Cancel("not-found"))
}

// TestTimerQueue_Cancel_DuplicateComparableValue 同值重复调度后 Cancel 取消唯一节点（D4b）。
func TestTimerQueue_Cancel_DuplicateComparableValue(t *testing.T) {
	q := NewTimerQueue(nil)
	defer q.Shutdown()

	now := time.Now()
	assert.NoError(t, q.PutAt("dup", now.Add(80*time.Millisecond)))
	assert.NoError(t, q.PutAt("dup", now.Add(20*time.Millisecond)))

	assert.True(t, q.Cancel("dup"))

	time.Sleep(120 * time.Millisecond)
	_, err := q.Get()
	assert.ErrorIs(t, err, ErrQueueIsEmpty)
}

// TestTimerQueue_PutAt_Duplicate_RescheduleEarlierDeliversOnce 同值提前重排后恰投递一次（D4b）。
func TestTimerQueue_PutAt_Duplicate_RescheduleEarlierDeliversOnce(t *testing.T) {
	q := NewTimerQueue(nil)
	defer q.Shutdown()

	now := time.Now()
	assert.NoError(t, q.PutAt("dup", now.Add(80*time.Millisecond)))
	assert.NoError(t, q.PutAt("dup", now.Add(20*time.Millisecond)))

	time.Sleep(60 * time.Millisecond)
	value, err := q.Get()
	assert.NoError(t, err, "value should be delivered at the rescheduled 20ms deadline")
	assert.Equal(t, "dup", value)

	// 跨过原到期点后不得有第二次投递。
	time.Sleep(60 * time.Millisecond)
	_, err = q.Get()
	assert.ErrorIs(t, err, ErrQueueIsEmpty, "reschedule must not deliver a second copy at the old deadline")
}

// TestTimerQueue_PutAt_Duplicate_RescheduleLaterDeliversOnce 同值推迟到期后恰投递一次（D4b）。
func TestTimerQueue_PutAt_Duplicate_RescheduleLaterDeliversOnce(t *testing.T) {
	q := NewTimerQueue(nil)
	defer q.Shutdown()

	now := time.Now()
	assert.NoError(t, q.PutAt("dup", now.Add(30*time.Millisecond)))
	assert.NoError(t, q.PutAt("dup", now.Add(120*time.Millisecond)))

	time.Sleep(60 * time.Millisecond)
	_, err := q.Get()
	assert.ErrorIs(t, err, ErrQueueIsEmpty, "old earlier deadline must have been replaced, not delivered")

	value, err := waitQueueGet(t, q, 300*time.Millisecond)
	assert.NoError(t, err, "value should be delivered at the rescheduled 120ms deadline")
	assert.Equal(t, "dup", value)

	_, err = q.Get()
	assert.ErrorIs(t, err, ErrQueueIsEmpty, "reschedule must deliver exactly once")
}

// TestTimerQueue_PutAfter_Immediate_ReplacesPending 立即投递替换待投递同值节点（D4b）。
func TestTimerQueue_PutAfter_Immediate_ReplacesPending(t *testing.T) {
	q := NewTimerQueue(nil)
	defer q.Shutdown()

	assert.NoError(t, q.PutAfter("dup", 250*time.Millisecond))
	assert.NoError(t, q.PutAfter("dup", -10*time.Millisecond))

	value, err := waitQueueGet(t, q, 100*time.Millisecond)
	assert.NoError(t, err, "immediate PutAfter should deliver right away")
	assert.Equal(t, "dup", value)

	// 跨过原到期点后不得有第二次投递。
	time.Sleep(300 * time.Millisecond)
	_, err = q.Get()
	assert.ErrorIs(t, err, ErrQueueIsEmpty, "pending node must be replaced by the immediate delivery")
}

// TestTimerQueue_PutAfter_DirectFail_RestoresPendingSchedule 缺陷 #2 钉住：
// 直通路径内层 Put 失败（幂等去重 ErrElementAlreadyExist）时必须回滚
// 已摘除的旧堆节点——错误已返回，旧调度不得被静默取消（到期仍投递）。
func TestTimerQueue_PutAfter_DirectFail_RestoresPendingSchedule(t *testing.T) {
	config := NewTimerQueueConfig()
	config.WithValueIdempotent()
	q := NewTimerQueue(config)
	defer q.Shutdown()

	// "dup" 已在内层队列：后续直通 Put 必然命中 ErrElementAlreadyExist。
	assert.NoError(t, q.Put("dup"))
	// 旧调度：200ms 后到期（进堆）。
	assert.NoError(t, q.PutAfter("dup", 200*time.Millisecond))

	// 直通重排：内层 Put 失败。修复前旧堆节点已被摘除且不回滚，
	// 旧调度静默丢失（RED：下方 HeapRange 计数为 0）。
	err := q.PutAfter("dup", -10*time.Millisecond)
	assert.ErrorIs(t, err, ErrElementAlreadyExist)

	// 回滚断言 1：旧调度仍在堆中。
	count := 0
	q.HeapRange(func(value any, _ int64) bool {
		count++
		assert.Equal(t, "dup", value)
		return true
	})
	assert.Equal(t, 1, count, "failed direct put must restore the pending schedule, not silently cancel it")

	// 回滚断言 2：先消费掉内层同值项（Get+Done 清空幂等簿记），
	// 旧调度到期后仍投递。
	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "dup", v)
	q.Done(v)

	v2, err := waitQueueGet(t, q, time.Second)
	assert.NoError(t, err, "restored schedule must still deliver at its original deadline")
	assert.Equal(t, "dup", v2)
	q.Done(v2)
}

// TestTimerQueue_Cancel_MidHeap 非堆顶命中：迭代扫描须跨分支定位中间节点
// （含 DeepEqual fallback 的非可比值），未命中值返回 false 且不误删。
func TestTimerQueue_Cancel_MidHeap(t *testing.T) {
	q := NewTimerQueue(nil)
	defer q.Shutdown()

	now := time.Now()
	assert.NoError(t, q.PutAt("a", now.Add(time.Hour)))
	assert.NoError(t, q.PutAt("b", now.Add(2*time.Hour)))
	assert.NoError(t, q.PutAt("c", now.Add(3*time.Hour)))
	assert.NoError(t, q.PutAt([]int{7}, now.Add(90*time.Minute)))

	assert.True(t, q.Cancel("b"), "mid-heap node must be found by the scan")
	assert.True(t, q.Cancel([]int{7}), "non-comparable mid-heap node must match via DeepEqual")
	assert.False(t, q.Cancel("missing"))

	remaining := make(map[string]bool, 2)
	q.HeapRange(func(value any, _ int64) bool {
		if s, ok := value.(string); ok {
			remaining[s] = true
		}
		return true
	})
	assert.True(t, remaining["a"])
	assert.True(t, remaining["c"])
	assert.Len(t, remaining, 2)
}

func TestTimerQueue_Cancel_NonComparableValue(t *testing.T) {
	q := NewTimerQueue(nil)
	defer q.Shutdown()

	assert.NoError(t, q.PutAfter([]int{1, 2, 3}, 40*time.Millisecond))
	assert.True(t, q.Cancel([]int{1, 2, 3}))

	time.Sleep(60 * time.Millisecond)
	_, err := q.Get()
	assert.ErrorIs(t, err, ErrQueueIsEmpty)
}

func TestTimerQueue_HeapRange(t *testing.T) {
	q := NewTimerQueue(nil)
	defer q.Shutdown()

	assert.NoError(t, q.PutAfter("a", 40*time.Millisecond))
	assert.NoError(t, q.PutAfter("b", 20*time.Millisecond))
	assert.NoError(t, q.PutAfter("c", 30*time.Millisecond))

	items := make([]any, 0, 3)
	q.HeapRange(func(value any, _ int64) bool {
		items = append(items, value)
		return true
	})

	assert.Len(t, items, 3)
}

// TestTimerQueue_PutAt_ShutdownRace_NoLeakedNodes 并发压力测试（D3 同族）：
// PutAt/PutAfter × Shutdown 竞态下验证零丢项、堆无幽灵节点。
func TestTimerQueue_PutAt_ShutdownRace_NoLeakedNodes(t *testing.T) {
	const (
		rounds    = 1024
		producers = 16
	)

	for round := 0; round < rounds; round++ {
		q := NewTimerQueue(nil)

		var wg sync.WaitGroup
		errCh := make([]error, producers)
		wg.Add(producers)
		for i := 0; i < producers; i++ {
			go func(index int) {
				defer wg.Done()
				value := fmt.Sprintf("round-%d-item-%d", round, index)
				// 远到期：确保堆状态可用于事后检验。交替走 PutAt/PutAfter。
				if index%2 == 0 {
					errCh[index] = q.PutAt(value, time.Now().Add(time.Hour))
				} else {
					errCh[index] = q.PutAfter(value, time.Hour)
				}
			}(i)
		}

		// 与 producers 并发触发 Shutdown，制造竞态窗口。
		q.Shutdown()
		wg.Wait()

		for i, err := range errCh {
			if err != nil {
				assert.ErrorIs(t, err, ErrQueueIsClosed,
					"round %d producer %d: PutAt/PutAfter must return nil or ErrQueueIsClosed", round, i)
			}
		}

		leaked := 0
		q.HeapRange(func(value any, at int64) bool {
			leaked++
			return true
		})
		assert.Zero(t, leaked,
			"round %d: ghost nodes pushed after Shutdown drained the heap (silent item loss)", round)
		assert.Zero(t, q.Len(), "round %d: queue must be empty after Shutdown", round)

		assert.ErrorIs(t, q.PutAt("post-round", time.Now().Add(time.Hour)), ErrQueueIsClosed,
			"round %d: PutAt after Shutdown must return ErrQueueIsClosed", round)
		assert.ErrorIs(t, q.PutAfter("post-round", time.Hour), ErrQueueIsClosed,
			"round %d: PutAfter after Shutdown must return ErrQueueIsClosed", round)
	}
}

// TestTimerQueue_PutAt_Cancel_Shutdown_Concurrent 三路并发压力测试：
// 每值至多投递一次，Shutdown 后堆零残留，无数据竞争。
func TestTimerQueue_PutAt_Cancel_Shutdown_Concurrent(t *testing.T) {
	const (
		rounds  = 128
		workers = 8
		items   = 100
	)

	for round := 0; round < rounds; round++ {
		q := NewTimerQueue(nil)

		var (
			mu           sync.Mutex
			delivered    = make(map[string]int)  // value -> 观测到的投递次数
			cancelledHit = make(map[string]bool) // value -> Cancel 曾返回 true
		)

		// 消费者：关停前持续取出投递项并计数；队列关闭后 Get 返回 ErrQueueIsClosed 即退出。
		consumerDone := make(chan struct{})
		go func() {
			defer close(consumerDone)
			for {
				value, err := q.Get()
				if err != nil {
					if errors.Is(err, ErrQueueIsClosed) {
						return
					}
					time.Sleep(time.Millisecond)
					continue
				}
				mu.Lock()
				delivered[value.(string)]++
				mu.Unlock()
				q.Done(value)
			}
		}()

		var wg sync.WaitGroup
		wg.Add(workers * 2)
		for i := 0; i < workers; i++ {
			go func(index int) {
				defer wg.Done()
				for j := 0; j < items; j++ {
					value := fmt.Sprintf("round-%d-item-%d-%d", round, index, j)
					if j%2 == 0 {
						// 远到期：节点滞留堆中，参与 Cancel/Shutdown 竞态。
						_ = q.PutAt(value, time.Now().Add(time.Hour))
					} else {
						// 短到期：参与搬运路径，与 Cancel/Shutdown 交织。
						_ = q.PutAfter(value, time.Duration(1+j%5)*time.Millisecond)
					}
					if j%10 == 0 {
						runtime.Gosched() // 让出调度，拉长与 Shutdown 的重叠窗口
					}
				}
			}(i)
			go func(index int) {
				defer wg.Done()
				for j := 0; j < items; j++ {
					value := fmt.Sprintf("round-%d-item-%d-%d", round, index, j)
					if q.Cancel(value) {
						mu.Lock()
						cancelledHit[value] = true
						mu.Unlock()
					}
				}
			}(i)
		}

		// 与活跃的生产者/取消者并发触发 Shutdown（偶数轮立即、奇数轮 1ms 抖动），
		// 交错覆盖"putter 先于/后于 closeNow 清空"两类时序。
		if round%2 == 1 {
			time.Sleep(time.Millisecond)
		}
		q.Shutdown()
		wg.Wait()
		<-consumerDone

		mu.Lock()
		for value, hit := range cancelledHit {
			if !hit {
				continue
			}
			assert.Zero(t, delivered[value],
				"round %d: value %q delivered after Cancel returned true (double delivery)", round, value)
		}
		for value, count := range delivered {
			assert.LessOrEqual(t, count, 1,
				"round %d: value %q delivered %d times (must be at most once)", round, value, count)
		}
		mu.Unlock()

		leaked := 0
		q.HeapRange(func(value any, at int64) bool {
			leaked++
			return true
		})
		assert.Zero(t, leaked, "round %d: heap must be drained after Shutdown", round)
		assert.Zero(t, q.Len(), "round %d: queue must be empty after Shutdown", round)

		assert.False(t, q.Cancel(fmt.Sprintf("round-%d-item-0-0", round)),
			"round %d: Cancel after Shutdown must return false", round)
		assert.False(t, q.Cancel("never-inserted"),
			"round %d: Cancel of absent value must return false", round)
	}
}

// TestTimerQueueImpl_ShutdownDiscardsUndueItems 关停丢弃契约（镜像 delaying Q4a）：
// Shutdown 丢弃未到期调度项，不可被 Get、HeapRange 不可见，计入 discardedScheduled。
func TestTimerQueueImpl_ShutdownDiscardsUndueItems(t *testing.T) {
	q := NewTimerQueue(nil)

	future := time.Now().Add(time.Hour)
	assert.NoError(t, q.PutAt("discard-1", future))
	assert.NoError(t, q.PutAt("discard-2", future.Add(time.Minute)))
	assert.NoError(t, q.PutAt("discard-3", future.Add(2*time.Minute)))

	q.Shutdown()

	_, err := q.Get()
	assert.ErrorIs(t, err, ErrQueueIsClosed, "undue items must not be retrievable after Shutdown")

	// 堆清空，Len 归零。
	assert.Equal(t, 0, q.Len())
	leaked := 0
	q.HeapRange(func(value any, at int64) bool {
		leaked++
		return true
	})
	assert.Zero(t, leaked)

	// discardedScheduled 计数丢弃的调度项。
	impl := q.(*timerQueueImpl)
	assert.Equal(t, int64(3), impl.discardedScheduled.Load(),
		"discardedScheduled must count exactly the undue items dropped at Shutdown")
}

// TestTimerQueueImpl_DiscardedScheduled 镜像 DiscardedDelayed 先例（#15b）：
// DiscardedScheduled() 经可选接口断言读取关停时丢弃的调度项计数。
func TestTimerQueueImpl_DiscardedScheduled(t *testing.T) {
	q := NewTimerQueue(nil)

	// 可选接口断言。
	tq, ok := q.(interface{ DiscardedScheduled() int64 })
	assert.True(t, ok, "timer queue must expose DiscardedScheduled via optional interface")

	// 关停前为 0。
	assert.Zero(t, tq.DiscardedScheduled(), "fresh queue must report zero discarded")

	// 放入未到期项后 Shutdown，按契约丢弃并计数。
	assert.NoError(t, q.PutAfter("undue", time.Hour))
	q.Shutdown()

	assert.GreaterOrEqual(t, tq.DiscardedScheduled(), int64(1),
		"DiscardedScheduled must count the undue item dropped at Shutdown")
}

// TestTimerQueueImpl_DiscardedScheduled_ShutdownWithDrain drain 路径同计数：
// 未到期项不阻塞 drain，最终关闭时丢弃并计入 discardedScheduled。
func TestTimerQueueImpl_DiscardedScheduled_ShutdownWithDrain(t *testing.T) {
	q := NewTimerQueue(NewTimerQueueConfig()).(*timerQueueImpl)

	assert.NoError(t, q.PutAfter("undue-1", time.Hour))
	assert.NoError(t, q.PutAfter("undue-2", 2*time.Hour))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	assert.NoError(t, q.ShutdownWithDrain(ctx), "undue items must not block drain")

	assert.Equal(t, int64(2), q.DiscardedScheduled(),
		"undue items dropped at final close must be counted")
	assert.Zero(t, q.Len())
}

// TestTimerQueueImpl_DiscardedScheduled_SchedulerEarlyExit 内层队列先关停后，
// scheduler 弹出到期项搬运遇 ErrQueueIsClosed 早退，该丢弃项计入
// DiscardedScheduled（对齐 delaying 先例的 rest+1 口径：+1 即当前已出堆
// 未搬运项）；节点已出堆，closeNow 收集不到，不会重复计数。
func TestTimerQueueImpl_DiscardedScheduled_SchedulerEarlyExit(t *testing.T) {
	q := NewTimerQueue(NewTimerQueueConfig()).(*timerQueueImpl)

	// 调度近到期项：留出 scheduler 处于 timer 等待的窗口。
	assert.NoError(t, q.PutAfter("due-soon", 80*time.Millisecond))

	// 仅关内层队列（timer 自身 closed 通道仍开）：到期后 scheduler
	// 照常弹出该项，inner.Put 返回 ErrQueueIsClosed 触发早退。
	q.Queue.Shutdown()

	// 等待 scheduler 早退退出（defer wg.Done 触发）。
	q.wg.Wait()

	assert.Equal(t, int64(1), q.DiscardedScheduled(),
		"the due item dropped by scheduler early-exit must be counted")

	// 最终关闭：堆已空，closeNow 计数 0，同一项不被计两次。
	q.Shutdown()
	assert.Equal(t, int64(1), q.DiscardedScheduled(),
		"closeNow must not double-count the item already dropped by scheduler")
}

// BenchmarkTimerQueue_CancelDeepScan 度量非堆顶命中的 O(n) 扫描路径：
// 256 项在堆，反复取消深处（第 200 位）项并回插，每迭代触发两次
// findNodeLocked 全量线性扫描（Cancel 查找 + PutAt 插入前去重）。
func BenchmarkTimerQueue_CancelDeepScan(b *testing.B) {
	q := NewTimerQueue(nil)
	b.Cleanup(q.Shutdown)

	base := time.Now().Add(time.Hour)
	const heapSize = 256
	const targetIdx = 200
	for i := 0; i < heapSize; i++ {
		if err := q.PutAt(1000+i, base.Add(time.Duration(i)*time.Minute)); err != nil {
			b.Fatalf("put at failed: %v", err)
		}
	}
	target := 1000 + targetIdx

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		q.Cancel(target)
		if err := q.PutAt(target, base.Add(time.Duration(targetIdx)*time.Minute)); err != nil {
			b.Fatalf("re-put failed: %v", err)
		}
	}
}

func waitTimerQueueGet(t *testing.T, q Queue, timeout time.Duration) (any, error) {
	t.Helper()

	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		value, err := q.Get()
		if err == nil {
			return value, nil
		}
		if !errors.Is(err, ErrQueueIsEmpty) {
			return nil, err
		}
		time.Sleep(2 * time.Millisecond)
	}

	return nil, ErrQueueIsEmpty
}

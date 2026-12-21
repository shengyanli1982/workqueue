package workqueue

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	lst "github.com/shengyanli1982/workqueue/v2/internal/container/list"
)

// fairTestKeyFunc 测试用 keyFunc：取 ':' 前缀作为 lane key。
func fairTestKeyFunc(value any) string {
	s := value.(string)
	if i := strings.IndexByte(s, ':'); i >= 0 {
		return s[:i]
	}
	return s
}

// fairPickKeys 返回 n 个映射到互异 lane 的 key，用于构造确定性公平断言。
func fairPickKeys(t *testing.T, lanes, n int) []string {
	t.Helper()

	seen := make(map[int]bool, n)
	keys := make([]string, 0, n)
	for i := 0; len(keys) < n && i < 4096; i++ {
		k := "key-" + strconv.Itoa(i)
		lane := fairLane(k, lanes)
		if seen[lane] {
			continue
		}
		seen[lane] = true
		keys = append(keys, k)
	}
	if len(keys) < n {
		t.Fatalf("cannot pick %d keys in distinct lanes (lanes=%d)", n, lanes)
	}
	return keys
}

// TestFairQueueImpl_SameKeyFIFO 同 key 元素保持 FIFO。
func TestFairQueueImpl_SameKeyFIFO(t *testing.T) {
	keys := fairPickKeys(t, 64, 1)
	q := NewFairQueue(NewFairQueueConfig().WithKeyFunc(fairTestKeyFunc))
	defer q.Shutdown()

	for seq := 1; seq <= 5; seq++ {
		assert.NoError(t, q.Put(keys[0]+":"+strconv.Itoa(seq)))
	}
	assert.Equal(t, 5, q.Len())

	for seq := 1; seq <= 5; seq++ {
		v, err := q.Get()
		assert.NoError(t, err)
		assert.Equal(t, keys[0]+":"+strconv.Itoa(seq), v, "same key must be served FIFO")
		q.Done(v)
	}

	_, err := q.Get()
	assert.ErrorIs(t, err, ErrQueueIsEmpty)
}

// TestFairQueueImpl_CrossKeyRoundRobin 跨 key 严格轮询交替。
func TestFairQueueImpl_CrossKeyRoundRobin(t *testing.T) {
	keys := fairPickKeys(t, 64, 2)
	keyA, keyB := keys[0], keys[1]

	q := NewFairQueue(NewFairQueueConfig().WithKeyFunc(fairTestKeyFunc))
	defer q.Shutdown()

	for seq := 1; seq <= 3; seq++ {
		assert.NoError(t, q.Put(keyA+":"+strconv.Itoa(seq)))
	}
	for seq := 1; seq <= 3; seq++ {
		assert.NoError(t, q.Put(keyB+":"+strconv.Itoa(seq)))
	}

	want := []any{
		keyA + ":1", keyB + ":1",
		keyA + ":2", keyB + ":2",
		keyA + ":3", keyB + ":3",
	}
	for _, w := range want {
		v, err := q.Get()
		assert.NoError(t, err)
		assert.Equal(t, w, v, "cross-key service must strictly alternate")
		q.Done(v)
	}
}

// TestFairQueueImpl_FloodDoesNotStarve 单 key 洪泛不饿死其他 key：
// B 的消费间隔不超过活跃 lane 数。
func TestFairQueueImpl_FloodDoesNotStarve(t *testing.T) {
	keys := fairPickKeys(t, 64, 2)
	keyA, keyB := keys[0], keys[1]

	q := NewFairQueue(NewFairQueueConfig().WithKeyFunc(fairTestKeyFunc))
	defer q.Shutdown()

	const flood = 64
	const few = 3
	const activeLanes = 2 // A、B 映射到互异 lane

	for seq := 1; seq <= flood; seq++ {
		assert.NoError(t, q.Put(keyA+":"+strconv.Itoa(seq)))
	}
	for seq := 1; seq <= few; seq++ {
		assert.NoError(t, q.Put(keyB+":"+strconv.Itoa(seq)))
	}

	// 顺序消费，记录 B 项位置。
	bPositions := make([]int, 0, few)
	for pos := 1; pos <= flood+few; pos++ {
		v, err := q.Get()
		assert.NoError(t, err)
		q.Done(v)
		if fairTestKeyFunc(v) == keyB {
			bPositions = append(bPositions, pos)
		}
	}

	assert.Len(t, bPositions, few, "all flooded-neighbor items must be served")
	assert.LessOrEqual(t, bPositions[0], activeLanes,
		"first B item must be served within one round-robin cycle")
	for i := 1; i < len(bPositions); i++ {
		gap := bPositions[i] - bPositions[i-1]
		assert.LessOrEqual(t, gap, activeLanes,
			"B wait gap %d exceeds active lane count %d: key A floods starve key B", gap, activeLanes)
	}
}

// TestFairQueueImpl_MoreKeysThanLanes key 数超过 lane 数时同桶退化 FIFO，
// 跨 lane 仍轮询，不丢不重。
func TestFairQueueImpl_MoreKeysThanLanes(t *testing.T) {
	const lanes = 2

	// 每个 lane 挑选 2 个 key。
	laneKeys := map[int][]string{}
	for i := 0; len(laneKeys[0]) < 2 || len(laneKeys[1]) < 2; i++ {
		if i >= 4096 {
			t.Fatal("cannot pick 2 keys per lane")
		}
		k := "key-" + strconv.Itoa(i)
		l := fairLane(k, lanes)
		if len(laneKeys[l]) < 2 {
			laneKeys[l] = append(laneKeys[l], k)
		}
	}
	keys := []string{laneKeys[0][0], laneKeys[1][0], laneKeys[0][1], laneKeys[1][1]}

	q := NewFairQueue(NewFairQueueConfig().WithKeyFunc(fairTestKeyFunc).WithLanes(lanes))
	defer q.Shutdown()

	// 按 seq 主序轮转 Put。
	const perKey = 3
	var putOrder []string
	for seq := 1; seq <= perKey; seq++ {
		for _, k := range keys {
			v := k + ":" + strconv.Itoa(seq)
			assert.NoError(t, q.Put(v))
			putOrder = append(putOrder, v)
		}
	}
	assert.Equal(t, len(keys)*perKey, q.Len())

	var popOrder []string
	for {
		v, err := q.Get()
		if err != nil {
			assert.ErrorIs(t, err, ErrQueueIsEmpty)
			break
		}
		q.Done(v)
		popOrder = append(popOrder, v.(string))
	}
	assert.Len(t, popOrder, len(putOrder), "no item may be lost or duplicated")

	// 同 lane 子序列保持入队序。
	filterByLane := func(order []string, lane int) []string {
		var out []string
		for _, v := range order {
			if fairLane(fairTestKeyFunc(v), lanes) == lane {
				out = append(out, v)
			}
		}
		return out
	}
	for lane := 0; lane < lanes; lane++ {
		assert.Equal(t, filterByLane(putOrder, lane), filterByLane(popOrder, lane),
			"lane %d bucket must degrade to FIFO of its insertion order", lane)
	}

	// 同 key 子序列 seq 递增。
	for _, k := range keys {
		var seqs []int
		for _, v := range popOrder {
			if fairTestKeyFunc(v) == k {
				n, err := strconv.Atoi(strings.TrimPrefix(v, k+":"))
				assert.NoError(t, err)
				seqs = append(seqs, n)
			}
		}
		assert.Equal(t, []int{1, 2, 3}, seqs, "per-key order must stay FIFO in the shared bucket")
	}
}

// TestFairQueueImpl_Idempotent FairQueue 支持幂等：重复 Put 拒绝、
// 处理中 Put 打挂起标记、Done 重入队回到原 lane。
func TestFairQueueImpl_Idempotent(t *testing.T) {
	keys := fairPickKeys(t, 64, 2)
	keyA, keyB := keys[0], keys[1]

	config := NewFairQueueConfig().WithKeyFunc(fairTestKeyFunc)
	config.WithValueIdempotent()

	var q FairQueue
	assert.NotPanics(t, func() { q = NewFairQueue(config) },
		"FairQueue must accept WithValueIdempotent without panic")
	defer q.Shutdown()

	assert.NoError(t, q.Put(keyA+":1"))
	assert.ErrorIs(t, q.Put(keyA+":1"), ErrElementAlreadyExist,
		"idempotent dedup must reject duplicate Put")
	assert.NoError(t, q.Put(keyB+":1"))
	assert.Equal(t, 2, q.Len())

	// 首个 Get 消费 A:1。
	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, keyA+":1", v)

	// 处理中 Put：接受挂起标记。
	assert.NoError(t, q.Put(keyA+":1"))
	assert.Equal(t, 1, q.Len(), "pending mark must not add a consumable item")
	assert.Equal(t, []any{keyA + ":1"}, q.(InFlightQueue).InFlight(),
		"idempotent processing set must track the in-flight value")

	// Done 重入队回到原 lane。
	q.Done(keyA + ":1")

	impl := q.(*queueImpl)
	fl := impl.list.(*wrapFairList)
	laneA := fairLane(keyA, len(fl.lanes))
	assert.Equal(t, int64(1), fl.lanes[laneA].Len(),
		"Done requeue must land in the original lane (no lane drift)")
	assert.Equal(t, keyA+":1", fl.lanes[laneA].Front().Value)

	// 重入队后先消费 B:1 再消费 A:1。
	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, keyB+":1", v)
	q.Done(v)

	v, err = q.Get()
	assert.NoError(t, err)
	assert.Equal(t, keyA+":1", v)
	q.Done(v)

	assert.Equal(t, 0, q.Len())
}

// TestFairQueueImpl_ConfigDefaults lanes 非 2 的幂向上取整，
// nil/非正/nil keyFunc 回退默认值。
func TestFairQueueImpl_ConfigDefaults(t *testing.T) {
	c := isFairQueueConfigEffective(NewFairQueueConfig().WithLanes(5))
	assert.Equal(t, 8, c.lanes, "5 must round up to the nearest power of two")

	c = isFairQueueConfigEffective(NewFairQueueConfig().WithLanes(65))
	assert.Equal(t, 128, c.lanes)

	c = isFairQueueConfigEffective(NewFairQueueConfig().WithLanes(64))
	assert.Equal(t, 64, c.lanes, "exact power of two must stay unchanged")

	c = isFairQueueConfigEffective(NewFairQueueConfig().WithLanes(1))
	assert.Equal(t, 1, c.lanes, "1 is a power of two")

	c = isFairQueueConfigEffective(NewFairQueueConfig().WithLanes(0))
	assert.Equal(t, 64, c.lanes, "lanes<=0 falls back to default 64")

	c = isFairQueueConfigEffective(NewFairQueueConfig().WithLanes(-3))
	assert.Equal(t, 64, c.lanes, "negative lanes falls back to default 64")

	c = isFairQueueConfigEffective(nil)
	assert.Equal(t, 64, c.lanes, "nil config falls back to defaults")
	assert.NotNil(t, c.keyFunc)
	assert.Equal(t, defaultRetryKeyFunc("probe"), c.keyFunc("probe"),
		"nil config keyFunc falls back to defaultRetryKeyFunc")

	c = isFairQueueConfigEffective(NewFairQueueConfig().WithKeyFunc(nil))
	assert.Equal(t, defaultRetryKeyFunc("probe"), c.keyFunc("probe"),
		"nil keyFunc falls back to defaultRetryKeyFunc")

	// 端到端验证 lane 数。
	q := NewFairQueue(NewFairQueueConfig().WithLanes(5)).(*queueImpl)
	defer q.Shutdown()
	fl := q.list.(*wrapFairList)
	assert.Equal(t, 8, len(fl.lanes), "effective lane count must be the rounded power of two")
}

// TestFairQueueImpl_ConfigLanesRoundingNoOverflow 极端大输入不溢出，
// 结果钳制到最大可表示 2 的幂。
func TestFairQueueImpl_ConfigLanesRoundingNoOverflow(t *testing.T) {
	// 正 int 可表示的最大 2 的幂。
	const wantMaxLanes = 1 << (strconv.IntSize - 2)

	c := isFairQueueConfigEffective(NewFairQueueConfig().WithLanes(math.MaxInt))
	assert.Equal(t, wantMaxLanes, c.lanes, "MaxInt must clamp to the largest representable power of two")

	c = isFairQueueConfigEffective(NewFairQueueConfig().WithLanes(wantMaxLanes + 1))
	assert.Equal(t, wantMaxLanes, c.lanes, "lanes just above the cap must clamp, not overflow")

	c = isFairQueueConfigEffective(NewFairQueueConfig().WithLanes(wantMaxLanes))
	assert.Equal(t, wantMaxLanes, c.lanes, "the cap itself is a power of two and stays unchanged")

	c = isFairQueueConfigEffective(NewFairQueueConfig().WithLanes(wantMaxLanes/2 + 1))
	assert.Equal(t, wantMaxLanes, c.lanes, "just above 2^61 rounds up to 2^62 without overflow")
}

// TestFairQueueImpl_GetWithContext_BlockWakeup 空队列阻塞消费，Put 后唤醒。
func TestFairQueueImpl_GetWithContext_BlockWakeup(t *testing.T) {
	keys := fairPickKeys(t, 64, 1)
	q := NewFairQueue(NewFairQueueConfig().WithKeyFunc(fairTestKeyFunc))
	defer q.Shutdown()

	bq, ok := q.(BlockingGetQueue)
	assert.True(t, ok, "FairQueue must support blocking consumption")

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

	assert.NoError(t, q.Put(keys[0]+":1"))

	select {
	case v := <-ch:
		assert.Equal(t, keys[0]+":1", v)
		q.Done(v)
	case <-time.After(2 * time.Second):
		t.Fatal("GetWithContext did not wake after Put: lost wakeup")
	}
}

// TestFairQueueImpl_ShutdownWithDrain 优雅关停：drain 等待消费完毕后关闭，
// lane 与活跃环被清空，drain 后 Put 被拒绝。
func TestFairQueueImpl_ShutdownWithDrain(t *testing.T) {
	q := NewFairQueue(NewFairQueueConfig().WithKeyFunc(fairTestKeyFunc))

	assert.NoError(t, q.Put("a:1"))

	drained := make(chan error, 1)
	go func() {
		drained <- q.(DrainableQueue).ShutdownWithDrain(context.Background())
	}()

	// drain 期间消费驱动 drain 完成。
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

	// 关停后 lane 与活跃环归零。
	impl := q.(*queueImpl)
	impl.lock.Lock()
	fl := impl.list.(*wrapFairList)
	total, activeLen := fl.total, len(fl.active)
	impl.lock.Unlock()
	assert.Zero(t, total, "all lanes must be cleared at close")
	assert.Zero(t, activeLen, "active ring must be cleared at close")

	assert.ErrorIs(t, q.Put("a:2"), ErrQueueIsClosed)
}

// TestFairQueueImpl_ValuesLaneOrder Values/Range 快照按 lane 序拼接。
func TestFairQueueImpl_ValuesLaneOrder(t *testing.T) {
	keys := fairPickKeys(t, 64, 2)
	k0, k1 := keys[0], keys[1]
	// 按 lane 下标升序排列 key。
	if fairLane(k0, 64) > fairLane(k1, 64) {
		k0, k1 = k1, k0
	}

	q := NewFairQueue(NewFairQueueConfig().WithKeyFunc(fairTestKeyFunc))
	defer q.Shutdown()

	// 交错 Put，快照按 lane 序输出。
	assert.NoError(t, q.Put(k1+":1"))
	assert.NoError(t, q.Put(k0+":1"))
	assert.NoError(t, q.Put(k1+":2"))
	assert.NoError(t, q.Put(k0+":2"))

	want := []any{k0 + ":1", k0 + ":2", k1 + ":1", k1 + ":2"}
	assert.Equal(t, want, q.Values(), "snapshot must be lane-ordered (ascending lane index, FIFO within lane)")

	var ranged []any
	q.Range(func(v any) bool {
		ranged = append(ranged, v)
		return true
	})
	assert.Equal(t, want, ranged, "Range must visit in the same lane order")

	// Range 提前终止。
	var first []any
	q.Range(func(v any) bool {
		first = append(first, v)
		return false
	})
	assert.Equal(t, want[:1], first)
}

// TestFairQueueImpl_BasicErrors 空队列 Get、nil Put、关停后 Put/Get 的错误契约。
func TestFairQueueImpl_BasicErrors(t *testing.T) {
	q := NewFairQueue(nil)

	_, err := q.Get()
	assert.ErrorIs(t, err, ErrQueueIsEmpty)

	assert.ErrorIs(t, q.Put(nil), ErrElementIsNil)

	assert.NoError(t, q.Put("plain-value"))
	q.Shutdown()

	assert.True(t, q.IsClosed())
	assert.ErrorIs(t, q.Put("after-close"), ErrQueueIsClosed)
	_, err = q.Get()
	assert.ErrorIs(t, err, ErrQueueIsClosed)
	assert.Equal(t, 0, q.Len(), "closeNow must clean all lanes")
}

// TestFairQueueImpl_Concurrent 并发生产消费，每项恰被消费一次，关停后全部退出。
func TestFairQueueImpl_Concurrent(t *testing.T) {
	keys := fairPickKeys(t, 64, 4)

	q := NewFairQueue(NewFairQueueConfig().WithKeyFunc(fairTestKeyFunc))
	bq := q.(BlockingGetQueue)

	const perProducer = 300
	total := len(keys) * perProducer

	var mu sync.Mutex
	consumed := make(map[string]int, total)
	var consumedCount int

	var wgConsumer sync.WaitGroup
	for i := 0; i < 2; i++ {
		wgConsumer.Add(1)
		go func() {
			defer wgConsumer.Done()
			for {
				v, err := bq.GetWithContext(context.Background())
				if err != nil {
					return
				}
				q.Done(v)
				mu.Lock()
				consumed[v.(string)]++
				consumedCount++
				mu.Unlock()
			}
		}()
	}

	var wgProducer sync.WaitGroup
	for _, k := range keys {
		wgProducer.Add(1)
		go func(k string) {
			defer wgProducer.Done()
			for seq := 1; seq <= perProducer; seq++ {
				if err := q.Put(k + ":" + strconv.Itoa(seq)); err != nil {
					return
				}
			}
		}(k)
	}

	wgProducer.Wait()

	deadline := time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		done := consumedCount >= total
		mu.Unlock()
		if done || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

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

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, total, consumedCount, "every item must be consumed exactly once")
	for p, k := range keys {
		for seq := 1; seq <= perProducer; seq++ {
			assert.Equal(t, 1, consumed[k+":"+strconv.Itoa(seq)],
				"producer %d item %d must be consumed exactly once", p, seq)
		}
	}
	assert.Equal(t, 0, q.Len())
}

// TestFairQueueImpl_PutDirectHashZeroAllocs 默认 keyFunc 下常见基本类型
// Put lane 路由必须零分配。
func TestFairQueueImpl_PutDirectHashZeroAllocs(t *testing.T) {
	q := NewFairQueue(nil)
	defer q.Shutdown()

	values := []any{
		int(7), int8(-3), int16(300), int32(123456), int64(-9876543210),
		uint(9), uint8(200), uint16(65000), uint32(4000000000), uint64(18000000000000000000),
		float32(1.5), float64(2.718281828),
		true, "steady-key",
	}

	for _, v := range values {
		t.Run(fmt.Sprintf("%T", v), func(t *testing.T) {
			// 预热进入稳态。
			for i := 0; i < 64; i++ {
				_ = q.Put(v)
				_, _ = q.Get()
			}

			allocs := testing.AllocsPerRun(200, func() {
				_ = q.Put(v)
				_, _ = q.Get()
			})
			assert.Zero(t, allocs, "default keyFunc + %T: Put lane routing must be allocation-free", v)
		})
	}
}

// TestFairQueueImpl_SameValueStableLane 相同值在同一队列实例内始终映射同一 lane。
func TestFairQueueImpl_SameValueStableLane(t *testing.T) {
	values := []any{
		int(42), int64(-7), uint16(60000), float64(3.25), true, "stable-key",
		struct{ Tag string }{Tag: "fallback"}, // 未直哈覆盖类型：走 keyFunc 回退路径
	}

	q := NewFairQueue(nil).(*queueImpl)
	defer q.Shutdown()
	fl := q.list.(*wrapFairList)

	for round := 0; round < 3; round++ {
		for _, v := range values {
			assert.NoError(t, q.Put(v))
		}
	}

	laneOf := make(map[any]int, len(values))
	var conflicts []string
	for lane := range fl.lanes {
		fl.lanes[lane].Range(func(node *lst.Node) bool {
			if prev, ok := laneOf[node.Value]; ok && prev != lane {
				conflicts = append(conflicts, fmt.Sprintf("%T(%v) found in lane %d and lane %d",
					node.Value, node.Value, prev, lane))
			}
			laneOf[node.Value] = lane
			return true
		})
	}
	assert.Empty(t, conflicts, "same value must always route to the same lane within a queue instance")

	// 路由稳定性不得破坏完整性。
	drained := 0
	for {
		_, err := q.Get()
		if err != nil {
			assert.ErrorIs(t, err, ErrQueueIsEmpty)
			break
		}
		drained++
	}
	assert.Equal(t, len(values)*3, drained, "every item must be consumable exactly once")
}

// TestFairQueueImpl_CustomKeyFuncRoutingUnchanged 自定义 keyFunc 时路由
// 由 keyFunc 输出决定，直哈快路径不得劫持。
func TestFairQueueImpl_CustomKeyFuncRoutingUnchanged(t *testing.T) {
	q := NewFairQueue(NewFairQueueConfig().WithKeyFunc(fairTestKeyFunc)).(*queueImpl)
	defer q.Shutdown()
	fl := q.list.(*wrapFairList)
	lanes := len(fl.lanes)

	assert.NoError(t, q.Put("alpha:1"))
	assert.NoError(t, q.Put("alpha:2"))
	assert.NoError(t, q.Put("beta:1"))

	laneA, laneB := fairLane("alpha", lanes), fairLane("beta", lanes)
	assert.Equal(t, int64(2), fl.lanes[laneA].Len(),
		"same-key items must route by keyFunc output ('alpha') into fairLane('alpha')")
	assert.Equal(t, int64(1), fl.lanes[laneB].Len(),
		"item must route by keyFunc output ('beta') into fairLane('beta')")
	assert.Equal(t, "alpha:1", fl.lanes[laneA].Front().Value, "same-key items must be FIFO within the lane")
}

// TestFairQueueImpl_DefaultKeyFuncFallbackComplexValue 默认 keyFunc 下未直哈
// 覆盖的类型回退 keyFunc 字符串路径，同值恒同 lane。
func TestFairQueueImpl_DefaultKeyFuncFallbackComplexValue(t *testing.T) {
	type fairPoint struct{ X, Y int }

	q := NewFairQueue(nil).(*queueImpl)
	defer q.Shutdown()
	fl := q.list.(*wrapFairList)

	assert.NoError(t, q.Put(fairPoint{1, 2}))
	assert.NoError(t, q.Put(fairPoint{1, 2}))
	assert.NoError(t, q.Put(fairPoint{3, 4}))
	assert.Equal(t, 3, q.Len())

	laneOf := make(map[fairPoint][]int)
	for lane := range fl.lanes {
		fl.lanes[lane].Range(func(node *lst.Node) bool {
			if p, ok := node.Value.(fairPoint); ok {
				laneOf[p] = append(laneOf[p], lane)
			}
			return true
		})
	}
	same := laneOf[fairPoint{1, 2}]
	assert.Len(t, same, 2, "both equal struct items must be routed into lanes")
	if len(same) == 2 {
		assert.Equal(t, same[0], same[1], "equal struct values must share one lane via keyFunc fallback")
	}
	assert.Len(t, laneOf[fairPoint{3, 4}], 1)

	v, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, fairPoint{1, 2}, v, "first served item must be the first inserted equal value")
}

// TestFairValueLane_DeterministicAndInRange 直哈函数确定性且结果在 [0, lanes)。
func TestFairValueLane_DeterministicAndInRange(t *testing.T) {
	values := []any{
		int(7), int8(-3), int16(300), int32(123456), int64(-9876543210),
		uint(9), uint8(200), uint16(65000), uint32(4000000000), uint64(18000000000000000000),
		float32(1.5), float64(2.718281828),
		true, false, "some-key", "",
	}

	for _, lanes := range []int{1, 2, 8, 64, 1024} {
		for _, v := range values {
			l1, ok1 := fairValueLane(v, lanes)
			l2, ok2 := fairValueLane(v, lanes)
			assert.True(t, ok1, "%T must take the direct-hash path", v)
			assert.True(t, ok2, "%T must take the direct-hash path", v)
			assert.Equal(t, l1, l2, "same %T value must hash to the same lane", v)
			assert.GreaterOrEqual(t, l1, 0, "lane must be non-negative")
			assert.Less(t, l1, lanes, "lane must stay in [0, lanes)")
		}
	}
}

// TestFairValueLane_FallbackForUncoveredTypes 未覆盖类型返回 ok=false。
func TestFairValueLane_FallbackForUncoveredTypes(t *testing.T) {
	values := []any{
		nil,
		struct{ X int }{1},
		&struct{ X int }{1},
		[]int{1, 2, 3},
		map[string]int{"a": 1},
		complex64(1 + 2i),
		complex128(3 + 4i),
		time.Second,
	}

	for _, v := range values {
		_, ok := fairValueLane(v, 64)
		assert.False(t, ok, "%T must fall back to the keyFunc string path", v)
	}
}

// TestFairValueLane_DistributionNoDegeneration 分布健康度：任一 lane 命中数
// 不低于均匀期望的一半。
func TestFairValueLane_DistributionNoDegeneration(t *testing.T) {
	const lanes = 64
	const n = 1 << 16
	const floor = n / lanes / 2

	counts := make([]int, lanes)
	for i := 0; i < n; i++ {
		lane, ok := fairValueLane(i, lanes)
		assert.True(t, ok)
		counts[lane]++
	}
	for lane, c := range counts {
		assert.GreaterOrEqual(t, c, floor, "int direct hash: lane %d degenerate (%d hits < %d)", lane, c, floor)
	}

	for i := range counts {
		counts[i] = 0
	}
	for i := 0; i < n; i++ {
		lane, ok := fairValueLane("k-"+strconv.Itoa(i), lanes)
		assert.True(t, ok)
		counts[lane]++
	}
	for lane, c := range counts {
		assert.GreaterOrEqual(t, c, floor, "string FNV: lane %d degenerate (%d hits < %d)", lane, c, floor)
	}
}

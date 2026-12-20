package workqueue

import (
	"context"
	"testing"
	"time"

	"github.com/shengyanli1982/workqueue/v2/internal/container/set"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// countingSet 包装 Set 实现并统计各方法调用次数，
// 证明自定义 setCreator 路径（compatBookkeeping）实际使用注入的 Set。
type countingSet struct {
	inner          Set
	addCalls       int
	removeCalls    int
	containsCalls  int
	tryAddCalls    int
	tryRemoveCalls int
	listCalls      int
	lenCalls       int
	cleanupCalls   int
}

func (s *countingSet) Add(item any)    { s.addCalls++; s.inner.Add(item) }
func (s *countingSet) Remove(item any) { s.removeCalls++; s.inner.Remove(item) }
func (s *countingSet) Contains(item any) bool {
	s.containsCalls++
	return s.inner.Contains(item)
}
func (s *countingSet) TryAdd(item any) bool {
	s.tryAddCalls++
	return s.inner.TryAdd(item)
}
func (s *countingSet) TryRemove(item any) bool {
	s.tryRemoveCalls++
	return s.inner.TryRemove(item)
}
func (s *countingSet) List() []any { s.listCalls++; return s.inner.List() }
func (s *countingSet) Len() int    { s.lenCalls++; return s.inner.Len() }
func (s *countingSet) Cleanup()    { s.cleanupCalls++; s.inner.Cleanup() }

// newCountingSetCreator 返回记录创建实例的自定义 setCreator。
func newCountingSetCreator(created *int) (NewSetFunc, *[]*countingSet) {
	instances := &[]*countingSet{}
	return func() Set {
		*created++
		cs := &countingSet{inner: set.New()}
		*instances = append(*instances, cs)
		return cs
	}, instances
}

// TestIdempotent_DefaultUsesFastBookkeeping 默认配置走单 map 快速路径，
// state/processing 字段为共享 FlagSet 的 Set 视图（派生队列兼容面）。
func TestIdempotent_DefaultUsesFastBookkeeping(t *testing.T) {
	q := NewQueue(NewQueueConfig().WithValueIdempotent())
	impl := q.(*queueImpl)

	assert.IsType(t, fastBookkeeping{}, impl.idem)
	assert.IsType(t, flagStateView{}, impl.state)
	assert.IsType(t, flagProcessingView{}, impl.processing)
}

// TestIdempotent_NilSetCreatorFallsBackToFast WithSetCreator(nil) 经配置
// 归一化回落默认构造器，快速路径恢复。
func TestIdempotent_NilSetCreatorFallsBackToFast(t *testing.T) {
	q := NewQueue(NewQueueConfig().WithValueIdempotent().WithSetCreator(nil))
	impl := q.(*queueImpl)

	assert.IsType(t, fastBookkeeping{}, impl.idem)
	assert.NoError(t, q.Put("a"))
	v, err := q.Get()
	require.NoError(t, err)
	assert.Equal(t, "a", v)
	q.Done(v)
}

// TestIdempotent_CustomSetCreator_UsedAndSemanticsPreserved 验证公共契约红线：
// 用户注入 setCreator 时幂等簿记实际使用其 Set 实现（双实例），
// InFlight 返回自定义 processing Set 的 List 内容，挂起重入队语义不变。
func TestIdempotent_CustomSetCreator_UsedAndSemanticsPreserved(t *testing.T) {
	created := 0
	creator, instances := newCountingSetCreator(&created)

	q := NewQueue(NewQueueConfig().WithValueIdempotent().WithSetCreator(creator))
	impl := q.(*queueImpl)

	assert.Equal(t, 2, created, "state 与 processing 双 Set 均须经自定义构造器创建")
	assert.IsType(t, compatBookkeeping{}, impl.idem)

	stateSet := (*instances)[0]
	procSet := (*instances)[1]

	// Put：state.TryAdd 被实际调用。
	require.NoError(t, q.Put("job"))
	assert.Positive(t, stateSet.tryAddCalls)

	// Get：state.TryRemove + processing.TryAdd 被实际调用。
	v, err := q.Get()
	require.NoError(t, err)
	assert.Equal(t, "job", v)
	assert.Positive(t, stateSet.tryRemoveCalls)
	assert.Positive(t, procSet.tryAddCalls)

	// InFlight 返回自定义 processing Set 的 List()。
	iq := q.(InFlightQueue)
	assert.Equal(t, []any{"job"}, iq.InFlight())
	assert.Positive(t, procSet.listCalls)

	// 处理中 Put：挂起标记经 state.TryAdd（返回值忽略），不重复入队。
	require.NoError(t, q.Put("job"))
	assert.Equal(t, 0, q.Len(), "挂起标记不产生立即可消费项")

	// Done：processing.TryRemove 判否路径 + state.Contains 挂起判定 → 重入队。
	q.Done(v)
	assert.Positive(t, procSet.tryRemoveCalls)
	assert.Positive(t, stateSet.containsCalls)
	assert.Equal(t, 1, q.Len(), "挂起标记经 Done 重入队")
	assert.Empty(t, iq.InFlight())

	// 再消费 + Done（无挂起）→ 完全清理；重复 Done 为 no-op。
	v2, err := q.Get()
	require.NoError(t, err)
	q.Done(v2)
	q.Done(v2)
	assert.Equal(t, 0, q.Len())
	assert.Equal(t, 0, impl.processing.Len())
	assert.Equal(t, 0, impl.state.Len())

	// Shutdown 经自定义 Set 的 Cleanup。
	q.Shutdown()
	assert.Positive(t, stateSet.cleanupCalls)
	assert.Positive(t, procSet.cleanupCalls)
}

// TestIdempotent_CustomSetCreator_DuplicateAndDrain 自定义路径的判重与
// drain 判定（isDrained 走 processing.Len()）行为不变。
func TestIdempotent_CustomSetCreator_DuplicateAndDrain(t *testing.T) {
	q := NewQueue(NewQueueConfig().WithValueIdempotent().
		WithSetCreator(func() Set { return set.New() }))

	require.NoError(t, q.Put("a"))
	assert.ErrorIs(t, q.Put("a"), ErrElementAlreadyExist)

	_, err := q.Get()
	require.NoError(t, err)

	// v 处理中：drain 不满足，超时返回 ctx 错误。
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	assert.ErrorIs(t, q.(DrainableQueue).ShutdownWithDrain(ctx), context.DeadlineExceeded)
}

// idemOp 等价性测试的单个操作。
type idemOp struct {
	kind  string // put / get / done / drainCheck
	value any
}

// assertIdemSnapshotEqual 对比 fast/compat 两队列的可观测状态。
func assertIdemSnapshotEqual(t *testing.T, fastQ, compatQ Queue, step string) {
	t.Helper()

	assert.Equal(t, fastQ.Len(), compatQ.Len(), step+": Len")
	assert.Equal(t, fastQ.Values(), compatQ.Values(), step+": Values")

	fImpl := fastQ.(*queueImpl)
	cImpl := compatQ.(*queueImpl)
	assert.ElementsMatch(t, fImpl.state.List(), cImpl.state.List(), step+": state 成员")
	assert.Equal(t, fImpl.processing.Len(), cImpl.processing.Len(), step+": processing 数")
	assert.ElementsMatch(t,
		fastQ.(InFlightQueue).InFlight(),
		compatQ.(InFlightQueue).InFlight(), step+": InFlight")
}

// TestIdempotent_FastCompat_Equivalence fast（默认单 map）与 compat（自定义
// 双 Set）两实现按相同操作序列推进，每步对比全部可观测状态。
func TestIdempotent_FastCompat_Equivalence(t *testing.T) {
	scenarios := map[string][]idemOp{
		"基础周期": {
			{kind: "put", value: "a"},
			{kind: "put", value: "b"},
			{kind: "get"},
			{kind: "doneLast"},
			{kind: "get"},
			{kind: "doneLast"},
		},
		"挂起重入队": {
			{kind: "put", value: "a"},
			{kind: "get"},
			{kind: "put", value: "a"}, // 处理中 Put → 挂起
			{kind: "put", value: "a"}, // 挂起幂等
			{kind: "doneLast"},        // 重入队
			{kind: "get"},
			{kind: "doneLast"},
		},
		"重复判定": {
			{kind: "put", value: "a"},
			{kind: "put", value: "a"}, // dup
			{kind: "get"},
			{kind: "put", value: "a"}, // 处理中 → 挂起（非 dup）
			{kind: "doneLast"},
			{kind: "put", value: "a"}, // 在队 → dup
			{kind: "get"},
			{kind: "doneLast"},
			{kind: "doneLast"}, // no-op
		},
		"混合类型退化": {
			{kind: "put", value: "str"},
			{kind: "put", value: 42},
			{kind: "put", value: int64(7)},
			{kind: "get"},
			{kind: "put", value: 42}, // 处理中挂起
			{kind: "doneLast"},
			{kind: "get"},
			{kind: "get"},
			{kind: "doneLast"},
			{kind: "doneLast"},
		},
		"空队列操作": {
			{kind: "get"},      // 空 → ErrQueueIsEmpty
			{kind: "doneLast"}, // nil Done no-op 路径由 put 前置值兜底
			{kind: "put", value: "x"},
			{kind: "get"},
			{kind: "doneLast"},
		},
	}

	for name, ops := range scenarios {
		t.Run(name, func(t *testing.T) {
			fastQ := NewQueue(NewQueueConfig().WithValueIdempotent())
			defer fastQ.Shutdown()
			compatQ := NewQueue(NewQueueConfig().WithValueIdempotent().
				WithSetCreator(func() Set { return set.New() }))
			defer compatQ.Shutdown()

			var lastF, lastC any
			for i, op := range ops {
				step := name + "#" + string(rune('0'+i)) + op.kind
				switch op.kind {
				case "put":
					errF := fastQ.Put(op.value)
					errC := compatQ.Put(op.value)
					assert.Equal(t, errC, errF, step+": Put 错误一致")
				case "get":
					vF, errF := fastQ.Get()
					vC, errC := compatQ.Get()
					assert.Equal(t, errC, errF, step+": Get 错误一致")
					assert.Equal(t, vC, vF, step+": Get 值一致")
					lastF, lastC = vF, vC
				case "doneLast":
					fastQ.Done(lastF)
					compatQ.Done(lastC)
				}
				assertIdemSnapshotEqual(t, fastQ, compatQ, step)
			}
		})
	}
}

// TestIdempotent_FastPath_DequeViewCombination 默认快速路径下 deque 直接访问
// q.state/q.processing 视图的组合簿记（PutFront/GetBack 镜像路径）正确。
func TestIdempotent_FastPath_DequeViewCombination(t *testing.T) {
	q := NewDeque(NewQueueConfig().WithValueIdempotent())
	defer q.Shutdown()

	require.NoError(t, q.Put("a"))
	require.NoError(t, q.PutFront("b")) // b 插队首
	assert.ErrorIs(t, q.PutFront("a"), ErrElementAlreadyExist)

	v, err := q.GetBack() // 队尾弹出 a
	require.NoError(t, err)
	assert.Equal(t, "a", v)

	// a 处理中：PutFront 打挂起标记，Done 重入队至队尾。
	require.NoError(t, q.PutFront("a"))
	assert.Equal(t, 1, q.Len())
	q.Done(v)
	assert.Equal(t, 2, q.Len())
	assert.Equal(t, []any{"b", "a"}, q.Values())

	// 簿记视图一致性：state = {b, a}，processing 空。
	impl := q.(*doubleEndedQueueImpl)
	assert.ElementsMatch(t, []any{"b", "a"}, impl.state.List())
	assert.Equal(t, 0, impl.processing.Len())
}

// TestIdempotent_FastPath_ParkingLotViewCombination 默认快速路径下停车场
// Park（processing.TryRemove + state.TryRemove 分步清位）与 Unpark
// （state.TryAdd 重建）经视图组合后单区域不变量保持。
func TestIdempotent_FastPath_ParkingLotViewCombination(t *testing.T) {
	config := NewParkingLotQueueConfig()
	config.WithValueIdempotent()
	q := NewParkingLotQueue(config)
	defer q.Shutdown()

	require.NoError(t, q.Put("a"))
	v, err := q.Get()
	require.NoError(t, err)

	// 处理中 Put 打挂起标记，Park 清除挂起（防双区域表示）。
	require.NoError(t, q.Put("a"))
	require.NoError(t, q.Park(v))

	impl := q.(*parkingLotQueueImpl)
	assert.Equal(t, 0, impl.state.Len(), "Park 后主队列簿记清空")
	assert.Equal(t, 0, impl.processing.Len())
	assert.Equal(t, 1, impl.LenParked())

	// parked 期间同值 Put 被 parkedSet 拦截。
	assert.ErrorIs(t, q.Put("a"), ErrElementAlreadyExist)

	// Unpark 重建 state 条目并搬回主队列。
	assert.True(t, q.Unpark("a"))
	assert.Equal(t, 1, q.Len())
	assert.Equal(t, 1, impl.state.Len())

	// 再消费并 Done：完全清理。
	v2, err := q.Get()
	require.NoError(t, err)
	assert.Equal(t, "a", v2)
	q.Done(v2)
	assert.Equal(t, 0, impl.state.Len())
	assert.Equal(t, 0, impl.processing.Len())
}

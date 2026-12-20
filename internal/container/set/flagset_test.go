package set

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestFlagSet_PutMark_Transitions 验证 PutMark 三态转换与状态位联动。
func TestFlagSet_PutMark_Transitions(t *testing.T) {
	s := NewFlagSet()

	// 首次 Put：Added，state 成员（inQueue 位）。
	assert.Equal(t, PutMarkAdded, s.PutMark("a"))
	assert.True(t, s.StateContains("a"))
	assert.False(t, s.ProcessingContains("a"))

	// 在队重复 Put：Duplicate，无变化。
	assert.Equal(t, PutMarkDuplicate, s.PutMark("a"))
	assert.True(t, s.StateContains("a"))

	// 弹出搬运：state 成员性消失，processing 置位，计数 +1。
	s.PopTransfer("a")
	assert.False(t, s.StateContains("a"))
	assert.True(t, s.ProcessingContains("a"))
	assert.Equal(t, 1, s.ProcessingLen())

	// 处理中 Put：Pending（挂起标记），state 成员性恢复。
	assert.Equal(t, PutMarkPending, s.PutMark("a"))
	assert.True(t, s.StateContains("a"))
	assert.True(t, s.ProcessingContains("a"))

	// 处理中重复 Put：仍 Pending（幂等）。
	assert.Equal(t, PutMarkPending, s.PutMark("a"))

	// Done 有挂起：Requeue，保留 state 成员性（inQueue），清 processing/pending。
	assert.Equal(t, DoneRequeue, s.DoneClear("a"))
	assert.True(t, s.StateContains("a"))
	assert.False(t, s.ProcessingContains("a"))
	assert.Equal(t, 0, s.ProcessingLen())

	// 重入队后重复 Put：Duplicate。
	assert.Equal(t, PutMarkDuplicate, s.PutMark("a"))

	// 再弹出并 Done（无挂起）：Complete，条目完全清除。
	s.PopTransfer("a")
	assert.Equal(t, DoneComplete, s.DoneClear("a"))
	assert.False(t, s.StateContains("a"))
	assert.False(t, s.ProcessingContains("a"))
	assert.Equal(t, 0, s.ProcessingLen())
	assert.Equal(t, 0, s.StateLen())

	// 非处理中元素 DoneClear：NotProcessing。
	assert.Equal(t, DoneNotProcessing, s.DoneClear("a"))
}

// TestFlagSet_ProcessingCount 验证 processingCount 在混合序列下与实际
// processing 位条目数恒等。
func TestFlagSet_ProcessingCount(t *testing.T) {
	s := NewFlagSet()

	s.PutMark("a")
	s.PutMark("b")
	s.PutMark("c")
	s.PopTransfer("a")
	s.PopTransfer("b")
	assert.Equal(t, 2, s.ProcessingLen())
	assert.Equal(t, 2, len(s.ProcessingList()))

	s.PutMark("a") // a 挂起
	assert.Equal(t, DoneRequeue, s.DoneClear("a"))
	assert.Equal(t, 1, s.ProcessingLen())

	assert.Equal(t, DoneComplete, s.DoneClear("b"))
	assert.Equal(t, 0, s.ProcessingLen())

	// 视图原语路径的计数维护（deque/parking_lot 兼容视图使用）。
	assert.True(t, s.ProcessingTryAdd("c"))
	assert.Equal(t, 1, s.ProcessingLen())
	assert.False(t, s.ProcessingTryAdd("c")) // 已置位，不重复计数
	assert.Equal(t, 1, s.ProcessingLen())
	assert.True(t, s.ProcessingTryRemove("c"))
	assert.Equal(t, 0, s.ProcessingLen())
	assert.False(t, s.ProcessingTryRemove("c"))
	assert.Equal(t, 0, s.ProcessingLen())
}

// TestFlagSet_ViewPrimitives 验证 state/processing 视图原语语义与旧双 Set 等价。
func TestFlagSet_ViewPrimitives(t *testing.T) {
	s := NewFlagSet()

	// StateTryAdd：首加 true，在队重复 false（等价旧 state.TryAdd 判重）。
	assert.True(t, s.StateTryAdd("x"))
	assert.False(t, s.StateTryAdd("x"))
	assert.True(t, s.StateContains("x"))

	// StateTryRemove：清 inQueue|pending，返回原成员性。
	assert.True(t, s.StateTryRemove("x"))
	assert.False(t, s.StateContains("x"))
	assert.False(t, s.StateTryRemove("x"))

	// 处理中元素：StateTryRemove 仅清 pending，不动 processing 位
	//（parking_lot Park 分两步清位的组合语义）。
	s.PutMark("y")
	s.PopTransfer("y")
	s.PutMark("y") // 置 pending
	assert.True(t, s.ProcessingTryRemove("y"))
	assert.True(t, s.StateContains("y"))  // pending 仍在
	assert.True(t, s.StateTryRemove("y")) // 清 pending
	assert.False(t, s.StateContains("y"))
	assert.False(t, s.ProcessingContains("y"))
	assert.Equal(t, 0, s.ProcessingLen())

	// 异型元素的读/删是 no-op，不触发退化（与 Set 一致）。
	s2 := NewFlagSet()
	s2.PutMark("str")
	assert.False(t, s2.StateContains(42))
	assert.False(t, s2.StateTryRemove(42))
	assert.False(t, s2.ProcessingContains(42))
	assert.False(t, s2.ProcessingTryRemove(42))
	assert.Equal(t, kindString, s2.kind)
}

// TestFlagSet_TypeSpecialization 验证四种标量类型各自走特化 map。
func TestFlagSet_TypeSpecialization(t *testing.T) {
	cases := []struct {
		name string
		item any
		kind setKind
	}{
		{"string", "task", kindString},
		{"int", 42, kindInt},
		{"int64", int64(42), kindInt64},
		{"uint64", uint64(42), kindUint64},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := NewFlagSet()
			assert.Equal(t, PutMarkAdded, s.PutMark(c.item))
			assert.Equal(t, c.kind, s.kind)
			assert.Equal(t, PutMarkDuplicate, s.PutMark(c.item))
			s.PopTransfer(c.item)
			assert.Equal(t, PutMarkPending, s.PutMark(c.item))
			assert.Equal(t, DoneRequeue, s.DoneClear(c.item))
			assert.Equal(t, 1, s.StateLen())
			assert.Equal(t, []any{c.item}, s.StateList())
		})
	}
}

// TestFlagSet_Demotion 验证写入异型元素时整体不可逆退化到 map[any]，
// 退化后原有条目与挂起/处理状态完整保留。
func TestFlagSet_Demotion(t *testing.T) {
	s := NewFlagSet()

	s.PutMark("str")
	s.PutMark("s2")
	s.PopTransfer("s2") // s2 处理中
	s.PutMark("s2")     // s2 挂起

	assert.Equal(t, PutMarkAdded, s.PutMark(7)) // 异型写入触发退化
	assert.Equal(t, kindAny, s.kind)

	// 退化后原状态完整：str 在队、s2 挂起处理中、7 在队。
	assert.True(t, s.StateContains("str"))
	assert.True(t, s.StateContains("s2"))
	assert.True(t, s.ProcessingContains("s2"))
	assert.Equal(t, 1, s.ProcessingLen())
	assert.Equal(t, PutMarkDuplicate, s.PutMark("str"))
	assert.Equal(t, PutMarkPending, s.PutMark("s2"))
	assert.Equal(t, DoneRequeue, s.DoneClear("s2"))

	// any 路径继续正常工作。
	assert.Equal(t, PutMarkAdded, s.PutMark(3.14))
	assert.Equal(t, 4, s.StateLen()) // str、s2（重入队）、7、3.14 均为 state 成员
}

// TestFlagSet_ZeroEntryDeletion 验证 flags 清零后底层 key 被删除（防 map 膨胀）。
func TestFlagSet_ZeroEntryDeletion(t *testing.T) {
	s := NewFlagSet()

	for i := 0; i < 100; i++ {
		s.PutMark(i)
		s.PopTransfer(i)
		assert.Equal(t, DoneComplete, s.DoneClear(i))
	}

	// 白盒断言：全部条目清除后底层 map 不残留 key。
	assert.Equal(t, 0, len(s.mInt))
	assert.Equal(t, 0, s.ProcessingLen())

	// 挂起重入队后再完成，同样不残留（"k" 为异型写入，已退化到 mAny）。
	s.PutMark("k")
	s.PopTransfer("k")
	s.PutMark("k")
	s.DoneClear("k") // Requeue：flags=inQueue，key 保留
	assert.Equal(t, kindAny, s.kind)
	assert.Equal(t, 1, len(s.mAny))
	s.PopTransfer("k")
	s.DoneClear("k") // Complete：delete
	assert.Equal(t, 0, len(s.mAny))
}

// TestFlagSet_ListsAndLens 验证快照与计数方法。
func TestFlagSet_ListsAndLens(t *testing.T) {
	s := NewFlagSet()
	assert.Empty(t, s.StateList())
	assert.Empty(t, s.ProcessingList())
	assert.Equal(t, 0, s.StateLen())
	assert.Equal(t, 0, s.ProcessingLen())

	s.PutMark("a")
	s.PutMark("b")
	s.PutMark("c")
	s.PopTransfer("b")
	s.PutMark("b") // b 挂起

	assert.ElementsMatch(t, []any{"a", "b", "c"}, s.StateList()) // a/c 在队，b 挂起
	assert.Equal(t, []any{"b"}, s.ProcessingList())
	assert.Equal(t, 3, s.StateLen())
	assert.Equal(t, 1, s.ProcessingLen())
}

// TestFlagSet_Cleanup 验证清空重置全部状态。
func TestFlagSet_Cleanup(t *testing.T) {
	s := NewFlagSet()
	s.PutMark("a")
	s.PopTransfer("a")

	s.Cleanup()

	assert.Equal(t, kindNone, s.kind)
	assert.Equal(t, 0, s.ProcessingLen())
	assert.False(t, s.StateContains("a"))
	assert.Equal(t, 0, s.StateLen())

	// Cleanup 后可重新使用并再次特化。
	assert.Equal(t, PutMarkAdded, s.PutMark(int64(9)))
	assert.Equal(t, kindInt64, s.kind)
}

// TestFlagSet_CapacityHint 验证容量构造器不影响语义。
func TestFlagSet_CapacityHint(t *testing.T) {
	s := NewFlagSetWithCapacity(64)
	assert.Equal(t, PutMarkAdded, s.PutMark("a"))
	assert.Equal(t, 64, s.initCap)
}

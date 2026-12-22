package set

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestSet_StringSemantics 固化 string 元素的全生命周期语义，
// 任何内部优化（含类型特化）必须保持这些断言逐条成立。
func TestSet_StringSemantics(t *testing.T) {
	s := New()
	defer s.Cleanup()

	// 空集合：查询/移除均为空操作。
	assert.Zero(t, s.Len())
	assert.Empty(t, s.List())
	assert.False(t, s.Contains("a"))
	assert.False(t, s.TryRemove("a"))

	// Add / Contains。
	s.Add("a")
	assert.True(t, s.Contains("a"))
	assert.Equal(t, 1, s.Len())

	// 重复 Add 幂等。
	s.Add("a")
	assert.Equal(t, 1, s.Len())

	// TryAdd：新增返回 true，重复返回 false。
	assert.True(t, s.TryAdd("b"))
	assert.False(t, s.TryAdd("a"))
	assert.False(t, s.TryAdd("b"))
	assert.Equal(t, 2, s.Len())

	// Remove / TryRemove。
	s.Remove("b")
	assert.False(t, s.Contains("b"))
	assert.False(t, s.TryRemove("b"))
	assert.True(t, s.TryRemove("a"))
	assert.False(t, s.Contains("a"))
	assert.Zero(t, s.Len())

	// 清空后可复用。
	assert.True(t, s.TryAdd("c"))
	assert.True(t, s.Contains("c"))

	// List 返回全部元素。
	s.Add("d")
	assert.ElementsMatch(t, []any{"c", "d"}, s.List())

	// Cleanup 清空全部状态。
	s.Cleanup()
	assert.Zero(t, s.Len())
	assert.Empty(t, s.List())
	assert.False(t, s.Contains("c"))

	// Cleanup 后仍可写入。
	assert.True(t, s.TryAdd("e"))
	assert.Equal(t, 1, s.Len())
	assert.True(t, s.Contains("e"))
}

// TestSet_Int64Semantics 固化 int64 元素的全生命周期语义。
func TestSet_Int64Semantics(t *testing.T) {
	s := NewWithCapacity(8)
	defer s.Cleanup()

	// 空集合：查询/移除均为空操作。
	assert.Zero(t, s.Len())
	assert.Empty(t, s.List())
	assert.False(t, s.Contains(int64(1)))
	assert.False(t, s.TryRemove(int64(1)))

	// Add / Contains（含负数与零边界）。
	s.Add(int64(0))
	s.Add(int64(-1))
	s.Add(int64(1))
	assert.True(t, s.Contains(int64(0)))
	assert.True(t, s.Contains(int64(-1)))
	assert.True(t, s.Contains(int64(1)))
	assert.Equal(t, 3, s.Len())

	// 重复 Add 幂等。
	s.Add(int64(1))
	assert.Equal(t, 3, s.Len())

	// TryAdd：新增返回 true，重复返回 false。
	assert.True(t, s.TryAdd(int64(2)))
	assert.False(t, s.TryAdd(int64(0)))
	assert.False(t, s.TryAdd(int64(2)))
	assert.Equal(t, 4, s.Len())

	// Remove / TryRemove。
	s.Remove(int64(-1))
	assert.False(t, s.Contains(int64(-1)))
	assert.False(t, s.TryRemove(int64(-1)))
	assert.True(t, s.TryRemove(int64(0)))
	assert.Equal(t, 2, s.Len())

	// List 返回全部元素。
	assert.ElementsMatch(t, []any{int64(1), int64(2)}, s.List())

	// Cleanup 清空且可复用。
	s.Cleanup()
	assert.Zero(t, s.Len())
	assert.Empty(t, s.List())
	assert.True(t, s.TryAdd(int64(9)))
	assert.True(t, s.Contains(int64(9)))
}

// TestSet_MixedTypeSemantics 固化混合类型语义：不同静态类型的元素
// 绝不合并（与 map[any]struct{} 元素同一性规则一致）。
func TestSet_MixedTypeSemantics(t *testing.T) {
	s := New()
	defer s.Cleanup()

	type custom struct{ A int }

	s.Add("a")
	s.Add(1)
	s.Add(int64(1))
	s.Add(uint64(1))
	s.Add(float64(1))
	s.Add(custom{A: 1})
	s.Add(nil)

	assert.Equal(t, 7, s.Len())

	// 各类型各自可见。
	assert.True(t, s.Contains("a"))
	assert.True(t, s.Contains(1))
	assert.True(t, s.Contains(int64(1)))
	assert.True(t, s.Contains(uint64(1)))
	assert.True(t, s.Contains(float64(1)))
	assert.True(t, s.Contains(custom{A: 1}))
	assert.True(t, s.Contains(nil))

	// 相似值但不同类型互不命中。
	assert.False(t, s.Contains("1"))
	assert.False(t, s.Contains(int8(1)))
	assert.False(t, s.Contains(int32(1)))
	assert.False(t, s.Contains(uint(1)))
	assert.False(t, s.Contains(true))

	// TryAdd 对已存在的各类型元素返回 false。
	assert.False(t, s.TryAdd("a"))
	assert.False(t, s.TryAdd(int64(1)))
	assert.False(t, s.TryAdd(nil))

	// 移除一种类型不影响其他类型。
	assert.True(t, s.TryRemove(int64(1)))
	assert.False(t, s.Contains(int64(1)))
	assert.True(t, s.Contains(1))
	assert.True(t, s.Contains(uint64(1)))
	assert.True(t, s.Contains(float64(1)))
	assert.Equal(t, 6, s.Len())

	// 删除不存在的类型返回 false。
	assert.False(t, s.TryRemove(int32(1)))
	assert.False(t, s.TryRemove("b"))

	// List 返回全部剩余元素。
	assert.ElementsMatch(t,
		[]any{"a", 1, uint64(1), float64(1), custom{A: 1}, nil},
		s.List())

	// 已删除的类型可重新加入。
	assert.True(t, s.TryAdd(int64(1)))
	assert.True(t, s.Contains(int64(1)))
	assert.Equal(t, 7, s.Len())

	// Cleanup 全部清空。
	s.Cleanup()
	assert.Zero(t, s.Len())
	assert.Empty(t, s.List())
	assert.False(t, s.Contains("a"))
	assert.False(t, s.Contains(nil))
}

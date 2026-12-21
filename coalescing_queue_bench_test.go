package workqueue

// coalescing_queue_bench_test.go CoalescingQueue 基准：折叠命中（同 key Put 原位换值）
// 与折叠未命中（新 key Put 入队）两条路径、Get 索引清理吞吐，以及并发吞吐。
//
// 口径说明：nil 配置走默认 keyFunc（defaultRetryKeyFunc）；值取 int。

import "testing"

// BenchmarkCoalescingQueue_PutFoldHit 测量折叠命中路径：首元素预置后同值重复 Put，
// 索引命中→原位换值（latest-wins），零节点操作、零 map 写入，队深恒 1。
func BenchmarkCoalescingQueue_PutFoldHit(b *testing.B) {
	q := NewCoalescingQueue(nil)
	b.Cleanup(q.Shutdown)

	_ = q.Put(42) // 预置首入队元素：计时循环内全部 Put 命中折叠路径

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.Put(42)
	}
}

// BenchmarkCoalescingQueue_PutMissAndGet 测量折叠未命中路径：队列恒空，
// 同值 Put 必走新 key 入队，随后 Get 弹出并清理索引，队深有界。
func BenchmarkCoalescingQueue_PutMissAndGet(b *testing.B) {
	q := NewCoalescingQueue(nil)
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.Put(7) // 上一迭代已 Get 清空索引：恒为 miss 入队路径
		_, _ = q.Get()
	}
}

// BenchmarkCoalescingQueue_Get 测量出队路径：预填 b.N 个唯一键后逐个 Get，
// 每次 Get 含 map 索引清理与条目/节点归还。
func BenchmarkCoalescingQueue_Get(b *testing.B) {
	q := NewCoalescingQueue(nil)
	b.Cleanup(q.Shutdown)

	for i := 0; i < b.N; i++ {
		_ = q.Put(i)
	}

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_, _ = q.Get()
	}
}

// BenchmarkCoalescingQueue_PutGet_Parallel 测量合并队列并发 Put+Get 吞吐：
// 值域限 64 个键，高频命中折叠路径。
func BenchmarkCoalescingQueue_PutGet_Parallel(b *testing.B) {
	q := NewCoalescingQueue(nil)
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			_ = q.Put(i % 64) // 小键空间：并发 Put 高频折叠
			_, _ = q.Get()    // 并发下可能为空，忽略错误：仍计入锁竞争成本
			i++
		}
	})
}

// coalescingBenchKeySpace 恒定索引口径的键空间大小。
const coalescingBenchKeySpace = 1024

// BenchmarkCoalescingQueue_GetConstantIndex 测量恒定索引口径的出队吞吐：
// 预填 1024 个唯一键后循环 Get+同值 Put 补充，索引表大小恒为 1024，队深恒=1024。
// 与 BenchmarkCoalescingQueue_Get 的巨型索引口径（b.N 唯一键）对照，
// 分离结构成本与索引规模放大的影响。
func BenchmarkCoalescingQueue_GetConstantIndex(b *testing.B) {
	q := NewCoalescingQueue(nil)
	b.Cleanup(q.Shutdown)

	for i := 0; i < coalescingBenchKeySpace; i++ {
		_ = q.Put(i) // 预填：1024 个唯一键，索引表达到恒定规模
	}

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		v, _ := q.Get() // 弹出队首：按条目内 key 清理单 map 索引（表大小 transient 1023）
		_ = q.Put(v)    // 同 key 重入队：必 miss，索引条目重建（表大小复原 1024）
	}
}

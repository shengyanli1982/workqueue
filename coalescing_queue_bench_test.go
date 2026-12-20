package workqueue

// coalescing_queue_bench_test.go CoalescingQueue 基准：折叠命中（同 key Put
// 原位换值）与折叠未命中（新 key Put 入队）两条路径、Get 索引清理吞吐，
// 以及 RunParallel 并发吞吐。风格镜像 delaying_queue_bench_test.go 与
// parallel_bench_test.go。
//
// 口径说明：nil 配置走默认 keyFunc（defaultRetryKeyFunc，"int:N" 稳定键，
// 每次 Put 锁外构建 key 字符串，计入默认用法的真实成本）；值取 int
// （仓库 bench 惯例），小整数装箱走运行时静态缓存不额外分配。

import "testing"

// BenchmarkCoalescingQueue_PutFoldHit 测量折叠命中路径：首元素预置后同值
// 重复 Put，索引命中→原位改写包装条目 val（latest-wins），零节点操作、
// 零 map 写入，队列深度恒 1，无入队/唤醒成本。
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
// 同值 Put 必走新 key 入队（单 map 写入包装条目 + 链表追加 + 唤醒检查），
// 随后 Get 弹出包装条目、按条目内 key 清理单 map 索引并归还条目与节点，
// 队深有界。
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

// BenchmarkCoalescingQueue_Get 测量出队路径：预填 b.N 个唯一键元素后逐出，
// 每次 Get 含 popFrontLocked 的单 map 索引清理（delete ×1，key 取自包装
// 条目）与条目、节点归还池。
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
// 值域限 64 个键，并发 Put 高频命中折叠路径（索引锁竞争 + 原位换值）。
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

// coalescingBenchKeySpace 恒定索引口径的键空间大小：索引表规模钉死在常量，
// 与 BenchmarkCoalescingQueue_Get 的巨型索引口径（b.N 唯一键）对照。
const coalescingBenchKeySpace = 1024

// BenchmarkCoalescingQueue_GetConstantIndex 测量恒定索引口径的出队吞吐：
// 预填 1024 个唯一键后循环 Get+同值 Put 补充，Get 弹出包装条目、按条目内
// key 清理单 map 索引，Put 同 key 重入队（索引刚被清理，必走 miss 新入队
// 路径）重建条目，
// 索引表大小恒为 1024，队深恒=1024。对照 BenchmarkCoalescingQueue_Get 的
// 巨型索引口径（预填 b.N 唯一键，索引表随 b.N 线性增长，map 桶扩容/
// cache miss/GC 扫描成本被口径放大进 ns/op）：本口径把索引规模钉死在
// 常量，分离结构成本（链表弹出+单 map 索引删除+条目/节点归还）与索引规模放大，
// 数字可与基类 Queue 的恒定深度基准直接对照。每次 Put 锁外构建 key
// 字符串的成本与现有口径一致（defaultRetryKeyFunc），计入真实用法成本。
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

package workqueue

// fair_queue_bench_test.go FairQueue 基准：Put/Get 串行吞吐、RunParallel 并发
// 吞吐与 lanes 数量敏感性（1/64/1024）。风格镜像 delaying_queue_bench_test.go
// 与 parallel_bench_test.go。
//
// 口径说明：lanes 敏感性采用恒定队深负载（预填 fairBenchDepth 个元素后
// Put+Get 配对循环），活跃环大小与 lane 数成正比，轮询 cursor 推进与 lane
// 弹空摘环（O(环长) 搬移）成本随 lanes 变化可观察；值取 int（仓库 bench
// 惯例，keyFunc 为默认 defaultRetryKeyFunc，"int:N" 键经 FNV 哈希散布各 lane）。

import "testing"

// fairBenchDepth lanes 敏感性 bench 的恒定队列深度：足够大使多 lane 同时活跃。
const fairBenchDepth = 1024

// BenchmarkFairQueue_Put 测量公平队列入队吞吐（lane 路由 + 活跃环挂入）。
// 无消费侧，队列深度随 b.N 增长（同 BenchmarkQueue_Put 口径）。
func BenchmarkFairQueue_Put(b *testing.B) {
	q := NewFairQueue(nil)
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.Put(i)
	}
}

// BenchmarkFairQueue_Get 测量公平队列出队吞吐（跨 lane 轮询 Pop + 弹空摘环）。
func BenchmarkFairQueue_Get(b *testing.B) {
	q := NewFairQueue(nil)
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

// BenchmarkFairQueue_PutAndGet 测量入队/出队配对吞吐（队深≈1，活跃环极小，
// 作为 lanes 敏感性系列的浅队深对照基线）。
func BenchmarkFairQueue_PutAndGet(b *testing.B) {
	q := NewFairQueue(nil)
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.Put(i)
		_, _ = q.Get()
	}
}

// fairBenchPutGetAtDepth 恒定队深 Put+Get 负载：预填 depth 个元素后循环内
// Put+Get 配对（队深不变），活跃环规模随 lanes 伸缩，暴露 lane 数敏感性。
func fairBenchPutGetAtDepth(b *testing.B, lanes, depth int) {
	b.Helper()

	q := NewFairQueue(NewFairQueueConfig().WithLanes(lanes))
	b.Cleanup(q.Shutdown)

	for i := 0; i < depth; i++ {
		_ = q.Put(i)
	}

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.Put(i % depth)
		_, _ = q.Get()
	}
}

// BenchmarkFairQueue_Lanes1_PutAndGet lanes=1 敏感性基线：活跃环恒为 1，
// 轮询与摘环机制退化为纯 FIFO，作为下界参照。
func BenchmarkFairQueue_Lanes1_PutAndGet(b *testing.B) {
	fairBenchPutGetAtDepth(b, 1, fairBenchDepth)
}

// BenchmarkFairQueue_Lanes64_PutAndGet lanes=64（默认值）敏感性：
// 每 lane 平均 16 个元素，摘环频次与环长均为中间形态。
func BenchmarkFairQueue_Lanes64_PutAndGet(b *testing.B) {
	fairBenchPutGetAtDepth(b, 64, fairBenchDepth)
}

// BenchmarkFairQueue_Lanes1024_PutAndGet lanes=1024 敏感性：元素散布满 lane，
// 每次 Pop 近乎必然弹空 lane，测量摘环搬移（O(环长) copy）的上界成本。
func BenchmarkFairQueue_Lanes1024_PutAndGet(b *testing.B) {
	fairBenchPutGetAtDepth(b, 1024, fairBenchDepth)
}

// BenchmarkFairQueue_PutGet_Parallel 测量公平队列并发 Put+Get 吞吐
// （单锁 + lane 路由的锁竞争成本）。
func BenchmarkFairQueue_PutGet_Parallel(b *testing.B) {
	q := NewFairQueue(nil)
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			_ = q.Put(i)
			_, _ = q.Get() // 并发下可能为空，忽略错误：仍计入锁竞争成本
			i++
		}
	})
}

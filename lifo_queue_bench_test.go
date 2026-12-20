package workqueue

// lifo_queue_bench_test.go LIFOQueue 基准：入队吞吐（增长口径）与压栈/弹栈
// 配对吞吐（恒定深度口径）。风格镜像 queue_bench_test.go 与
// fair_queue_bench_test.go。
//
// 口径说明：LIFOQueue 复用 queueImpl，仅容器换为尾部弹出的
// wrapInternalStack（Put 经 PushBack 尾入，Get 经 PopBack 尾出，尾入尾出
// 即栈语义）；值取 int（仓库 bench 惯例）。Put 单独基准为增长口径：无消费
// 侧，栈深随 b.N 增长，每迭代从空 freelist 新取链表节点，节点分配计入
// ns/op（与 BenchmarkQueue_Put / BenchmarkFairQueue_Put 同口径，仅作增长
// 参考）；核心口径为 PutAndGet 恒定深度：节点经 Get 锁内归还 freelist、
// 下次 Put 复用，稳态零节点分配，测量纯结构成本。

import "testing"

// BenchmarkLIFOQueue_Put 测量栈入队吞吐（增长口径）：无消费侧，栈深随
// b.N 增长，每迭代分配一个链表节点（freelist 空，无归还来源）。
func BenchmarkLIFOQueue_Put(b *testing.B) {
	q := NewLIFOQueue(nil)
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.Put(i)
	}
}

// BenchmarkLIFOQueue_PutAndGet 测量压栈/弹栈配对吞吐（恒定深度口径）：
// Put 尾入 + Get 尾出（最后压入的最先弹出），栈深恒≈1，节点在
// freelist 上循环复用，稳态零分配，测量 LIFO 结构的纯收发成本。
func BenchmarkLIFOQueue_PutAndGet(b *testing.B) {
	q := NewLIFOQueue(nil)
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.Put(i)
		_, _ = q.Get()
	}
}

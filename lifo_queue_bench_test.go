package workqueue

// lifo_queue_bench_test.go LIFOQueue 基准：入队吞吐（增长口径）与压栈/弹栈
// 配对吞吐（恒定深度口径）。
//
// 口径说明：LIFOQueue 复用 queueImpl，容器换为尾部弹出的栈结构（Put 尾入，
// Get 尾出，即栈语义）；值取 int。Put 单独基准为增长口径（栈深随 b.N 增长，
// 每迭代分配一个链表节点）；核心口径为 PutAndGet 恒定深度（节点 freelist
// 循环复用，稳态零分配）。

import "testing"

// BenchmarkLIFOQueue_Put 测量栈入队吞吐（增长口径）：无消费侧，栈深随 b.N 增长。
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
// Put 尾入 + Get 尾出，栈深恒≈1，节点 freelist 循环复用，稳态零分配。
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

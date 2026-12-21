package workqueue

// circular_queue_bench_test.go CircularQueue 基准：满环逐出稳态入队、浅环配对收发、
// 满环弹出+补充（Get 焦点）。
//
// 口径说明：CircularQueue 为固定容量环形缓冲，满时新元素逐出最旧元素，Put 永不拒绝；
// Get 从 head 弹出（FIFO 消费序）。容量取默认值 1024。三类口径：
// Put 为逐出稳态（预填满后继续入队，稳态零分配）；PutAndGet 为恒定深度口径（浅环无逐出）；
// Get 为满环弹出+补充口径（环恒满，测量深环弹出成本）。值取 int。

import "testing"

// circularBenchCapacity 环形基准容量，与默认配置一致。
const circularBenchCapacity = 1024

// newCircularBenchQueue 构造固定容量的环形基准队列。
func newCircularBenchQueue() CircularQueue {
	return NewCircularQueue(NewCircularQueueConfig().WithCapacity(circularBenchCapacity))
}

// BenchmarkCircularQueue_Put 测量满环逐出稳态入队吞吐：预填至满后继续 Put，
// 每次入队逐出最旧节点，队深恒=容量，稳态零分配。
func BenchmarkCircularQueue_Put(b *testing.B) {
	q := newCircularBenchQueue()
	b.Cleanup(q.Shutdown)

	for i := 0; i < circularBenchCapacity; i++ {
		_ = q.Put(i)
	}

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.Put(i)
	}
}

// BenchmarkCircularQueue_PutAndGet 测量浅环配对收发吞吐（恒定深度口径）：
// Put+Get 配对，环远未满不触发逐出，稳态零分配，作为逐出口径的对照基线。
func BenchmarkCircularQueue_PutAndGet(b *testing.B) {
	q := newCircularBenchQueue()
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.Put(i)
		_, _ = q.Get()
	}
}

// BenchmarkCircularQueue_Get 测量满环弹出吞吐（Get 焦点口径）：预填至满，
// 循环内 Get 先弹 + Put 追加复原，环恒满无逐出，测量深环弹出的稳态成本。
func BenchmarkCircularQueue_Get(b *testing.B) {
	q := newCircularBenchQueue()
	b.Cleanup(q.Shutdown)

	for i := 0; i < circularBenchCapacity; i++ {
		_ = q.Put(i)
	}

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_, _ = q.Get() // 先弹（head 前移）再补（tail 追加）：环恒满、无逐出
		_ = q.Put(i)
	}
}

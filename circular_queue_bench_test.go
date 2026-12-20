package workqueue

// circular_queue_bench_test.go CircularQueue 基准：满环逐出稳态入队（环
// 滑动）、浅环配对收发（恒定深度）、满环弹出+补充（Get 焦点）。风格镜像
// queue_bench_test.go 与 fair_queue_bench_test.go。
//
// 口径说明：CircularQueue 为固定容量环形缓冲，满时新元素逐出最旧元素
// （节点经 recycle 归还 queueImpl 内嵌 freelist，head 前移），Put 永不
// 拒绝；Get 从 head 弹出（FIFO 消费序）。容量取默认值 1024。三类口径：
// Put 为逐出稳态（预填至容量满后继续 Put，每次入队同步逐出最旧，节点在
// ring 与 freelist 间 1 深度循环复用，稳态零分配，与无消费增长口径
// 本质不同——环形容量上限使无界增长工件不存在）；PutAndGet 为恒定深度
// 口径（栈深≈1，环远未满，无逐出，测量浅环纯收发）；Get 为满环弹出+
// 补充口径（Get 先行腾位、Put 追加复原，环恒满，队列深恒=容量，测量
// 深环弹出的稳态成本）。值取 int（仓库 bench 惯例）。

import "testing"

// circularBenchCapacity 环形基准容量：与默认配置一致，预填至满进入逐出稳态。
const circularBenchCapacity = 1024

// newCircularBenchQueue 构造固定容量的环形基准队列。
func newCircularBenchQueue() CircularQueue {
	return NewCircularQueue(NewCircularQueueConfig().WithCapacity(circularBenchCapacity))
}

// BenchmarkCircularQueue_Put 测量满环逐出稳态入队吞吐：预填至容量满后
// 继续 Put，每次入队逐出最旧节点（recycle 归还 freelist，head 前移，
// 环滑动），下迭代复用刚归还的节点，队深恒=容量，稳态零节点分配。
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
// Put 追加 + Get 弹出配对，队深恒≈1，环远未满不触发逐出，节点 freelist
// 循环复用，稳态零分配，作为逐出口径的浅环对照基线。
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

// BenchmarkCircularQueue_Get 测量满环弹出吞吐（Get 焦点口径）：预填至
// 容量满，循环内 Get 先行弹出队首（腾位）+ Put 追加队尾（复原，不满
// 不逐出），队深恒=容量，节点 freelist 循环复用，稳态零分配；Get 恒
// 命中深环 head，测量深环弹出的稳态成本。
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

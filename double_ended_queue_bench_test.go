package workqueue

// double_ended_queue_bench_test.go DoubleEndedQueue 基准：双端四个操作
// （Put=队尾入、Get=队首出、PutFront=队首入、GetBack=队尾出）按端点组合
// 的配对吞吐：异端 FIFO 主路径（Put+Get）、异端 FIFO 双端 API 路径
// （PutFront+GetBack）、同端 LIFO 栈路径（Put+GetBack）、混合双端全 API。
// 风格镜像 queue_bench_test.go 与 fair_queue_bench_test.go。
//
// 口径说明：全部为恒定深度口径（配对收发，队深有界，节点经 Get/GetBack
// 锁内归还 freelist、下次入队复用，稳态零节点分配）；同端出入为栈语义
// （LIFO），异端出入为队列语义（FIFO）；值取 int（仓库 bench 惯例）。

import "testing"

// BenchmarkDoubleEndedQueue_PutAndGet 测量 FIFO 主路径吞吐（恒定深度
// 口径）：Put 队尾入 + Get 队首出（异端组合，元素穿越链表），队深恒≈1，
// 与基类 BenchmarkQueue_PutAndGet 结构一致，作为双端队列的主路径基线。
func BenchmarkDoubleEndedQueue_PutAndGet(b *testing.B) {
	q := NewDoubleEndedQueue(nil)
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.Put(i)
		_, _ = q.Get()
	}
}

// BenchmarkDoubleEndedQueue_PutFrontGetBack 测量双端 API 的 FIFO 路径
// 吞吐（恒定深度口径）：PutFront 队首入 + GetBack 队尾出（异端组合，
// 元素穿越链表），语义与主路径等价但全程走双端特有方法，作为双端 API
// 与基础 Put/Get 的成本对照。
func BenchmarkDoubleEndedQueue_PutFrontGetBack(b *testing.B) {
	q := NewDoubleEndedQueue(nil)
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.PutFront(i)
		_, _ = q.GetBack()
	}
}

// BenchmarkDoubleEndedQueue_PutGetBack 测量尾端栈路径吞吐（恒定深度
// 口径）：Put 队尾入 + GetBack 队尾出（同端组合，LIFO 语义，后入先出），
// 队深恒≈1，测量同端配对下双端路径的栈式收发成本。
func BenchmarkDoubleEndedQueue_PutGetBack(b *testing.B) {
	q := NewDoubleEndedQueue(nil)
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.Put(i)
		_, _ = q.GetBack()
	}
}

// BenchmarkDoubleEndedQueue_MixedPutGet 测量混合双端吞吐（恒定深度口径）：
// 每迭代两端各入各出一个（Put 尾入 + PutFront 首入 + Get 首出 +
// GetBack 尾出），四个双端操作全参与，队深恒≈2，一次基准覆盖双端全 API
// 的稳态混合成本。
func BenchmarkDoubleEndedQueue_MixedPutGet(b *testing.B) {
	q := NewDoubleEndedQueue(nil)
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.Put(i)       // 尾入
		_ = q.PutFront(i)  // 首入
		_, _ = q.Get()     // 首出：弹出刚 PutFront 的元素
		_, _ = q.GetBack() // 尾出：弹出刚 Put 的元素
	}
}

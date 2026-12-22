package workqueue

// double_ended_queue_bench_test.go DoubleEndedQueue 基准：双端四个操作
// （Put=队尾入、Get=队首出、PutFront=队首入、GetBack=队尾出）按端点组合
// 的配对吞吐：异端 FIFO（Put+Get）、异端双端 API（PutFront+GetBack）、
// 同端 LIFO（Put+GetBack）、混合全 API。
//
// 口径说明：全部为恒定深度口径（配对收发，队深有界，节点 freelist 循环复用，
// 稳态零分配）；同端出入为栈语义（LIFO），异端出入为队列语义（FIFO）；值取 int。

import "testing"

// BenchmarkDoubleEndedQueue_PutAndGet 测量 FIFO 主路径吞吐（恒定深度口径）：
// Put 队尾入 + Get 队首出（异端组合），队深恒≈1，作为双端队列的主路径基线。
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

// BenchmarkDoubleEndedQueue_PutFrontGetBack 测量双端 API 的 FIFO 路径吞吐
// （恒定深度口径）：PutFront 队首入 + GetBack 队尾出，作为双端 API 与
// 基础 Put/Get 的成本对照。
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

// BenchmarkDoubleEndedQueue_PutGetBack 测量尾端栈路径吞吐（恒定深度口径）：
// Put 队尾入 + GetBack 队尾出（同端组合，LIFO 语义），队深恒≈1。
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
// 每迭代四个双端操作全参与（Put+PutFront+Get+GetBack），队深恒≈2，
// 一次基准覆盖双端全 API 的稳态混合成本。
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

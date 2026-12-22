package workqueue

import "testing"

func BenchmarkDelayingQueue_Put(b *testing.B) {
	q := NewDelayingQueue(nil)
	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.Put(i)
	}
}

func BenchmarkDelayingQueue_PutWithDelay(b *testing.B) {
	q := NewDelayingQueue(nil)
	b.ReportAllocs()
	b.ResetTimer()

	defaultDelay := int64(100)

	for i := 0; i < b.N; i++ {
		_ = q.PutWithDelay(i, defaultDelay)
	}
}

func BenchmarkDelayingQueue_Get(b *testing.B) {
	q := NewDelayingQueue(nil)

	for i := 0; i < b.N; i++ {
		_ = q.Put(i)
	}

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_, _ = q.Get()
	}
}

func BenchmarkDelayingQueue_PutAndGet(b *testing.B) {
	q := NewDelayingQueue(nil)
	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.Put(i)
		_, _ = q.Get()
	}
}

// BenchmarkDelayingQueue_PutWithDelayAndGet 测量 PutWithDelay(delay=0)→Get→Done 全链：
// delay=0 走直通分支直接入内层队列（不进延迟堆、无 scheduler 搬运），
// Get 必命中、稳态工作集有界。
func BenchmarkDelayingQueue_PutWithDelayAndGet(b *testing.B) {
	q := NewDelayingQueue(nil)
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.PutWithDelay(i, 0)
		v := getWithSpin(b, q)
		q.Done(v)
	}
}

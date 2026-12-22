package workqueue

// batching_queue_bench_test.go BatchingQueue 基准：size 触发成批路径与并发吞吐。
//
// 口径说明：batchSize 固定为 batchingBenchSize（常量批宽）；bench 循环内
// size 触发恒抢先于 batchTimeout，不掺入 timeout 路径。BatchCycle 以一个
// 完整批周期（入队 + 成批 + 出队 + 确认）为一次迭代，ns/op 为批粒度摊销成本。

import "testing"

// batchingBenchSize bench 统一批宽（size 触发阈值）。
const batchingBenchSize = 8

// BenchmarkBatchingQueue_Put_SizeTrigger 测量 size 触发下的入队吞吐，
// 每 8 次 Put 同步成批投递，ns/op 为单元素摊销成本。
func BenchmarkBatchingQueue_Put_SizeTrigger(b *testing.B) {
	q := NewBatchingQueue(NewBatchingQueueConfig().WithBatchSize(batchingBenchSize))
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.Put(i)
	}
}

// BenchmarkBatchingQueue_BatchCycle 测量完整批周期：Put 攒满成批 → Get 整批 → Done 确认。
func BenchmarkBatchingQueue_BatchCycle(b *testing.B) {
	q := NewBatchingQueue(NewBatchingQueueConfig().WithBatchSize(batchingBenchSize))
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		for j := 0; j < batchingBenchSize; j++ {
			if err := q.Put(i*batchingBenchSize + j); err != nil {
				b.Fatal(err)
			}
		}
		v, err := q.Get()
		if err != nil {
			b.Fatal(err)
		}
		q.Done(v)
	}
}

// BenchmarkBatchingQueue_Flush 测量手动 Flush 触发路径，对比 size 触发的成本。
func BenchmarkBatchingQueue_Flush(b *testing.B) {
	q := NewBatchingQueue(NewBatchingQueueConfig().WithBatchSize(batchingBenchSize))
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		// 半批宽入队后手动成批：Flush 走独立锁路径（非 Put 锁内同步成批）。
		for j := 0; j < batchingBenchSize/2; j++ {
			if err := q.Put(i*batchingBenchSize + j); err != nil {
				b.Fatal(err)
			}
		}
		if !q.Flush() {
			b.Fatal("Flush must form a batch from the pending buffer")
		}
		v, err := q.Get()
		if err != nil {
			b.Fatal(err)
		}
		q.Done(v)
	}
}

// BenchmarkBatchingQueue_PutGet_Parallel 测量批队列并发 Put+Get 吞吐。
func BenchmarkBatchingQueue_PutGet_Parallel(b *testing.B) {
	q := NewBatchingQueue(NewBatchingQueueConfig().WithBatchSize(batchingBenchSize))
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			_ = q.Put(i)
			if v, err := q.Get(); err == nil {
				q.Done(v) // 整批确认：批粒度 Done 闭环
			}
			i++
		}
	})
}

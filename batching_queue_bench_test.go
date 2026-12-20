package workqueue

// batching_queue_bench_test.go BatchingQueue 基准：size 触发成批路径
// （主触发源）与 RunParallel 并发吞吐。风格镜像 delaying_queue_bench_test.go
// 与 parallel_bench_test.go。
//
// 口径说明：batchSize 固定为 batchingBenchSize（常量批宽，隔离默认 100 的
// 大批宽内存噪声）；batchTimeout 保持默认 1s——bench 循环内 size 触发恒
// 抢先于批窗口到期，测量不掺入 timeout 路径。BatchCycle 以一个完整批周期
// （8 元素入队 + 成批 + 整批出队 + 确认）为一次迭代，ns/op 为批粒度摊销
// 成本；纯 Get bench 需 8×b.N 预填（b.N 自动扩缩下有内存放大风险），
// 出队路径由 BatchCycle 的整批 Get 覆盖。

import "testing"

// batchingBenchSize bench 统一批宽（size 触发阈值）。
const batchingBenchSize = 8

// BenchmarkBatchingQueue_Put_SizeTrigger 测量元素入队吞吐：每 8 次 Put 由
// 第 8 次在 pendingLock 内同步成批投递内层，ns/op 为单元素摊销成本
// （含 1/8 的成批税：批切片 swap 分配 + 内层 Put）。无消费侧，
// 内层批深度随 b.N/8 增长（同 BenchmarkQueue_Put 无消费增长口径）。
func BenchmarkBatchingQueue_Put_SizeTrigger(b *testing.B) {
	q := NewBatchingQueue(NewBatchingQueueConfig().WithBatchSize(batchingBenchSize))
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.Put(i)
	}
}

// BenchmarkBatchingQueue_BatchCycle 测量完整批周期（size 触发主路径）：
// 8×Put 攒满同步成批 → Get 整批（[]any）→ Done 整批确认，
// 队深恒定有界，一次迭代 = 一个批。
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

// BenchmarkBatchingQueue_Flush 测量手动触发路径：不足批宽的 pending 缓冲
// 经 Flush 强制成批（trigger="flush"），对比 size 触发的同构成本。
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

// BenchmarkBatchingQueue_PutGet_Parallel 测量批队列并发吞吐：worker Put
// 元素并尝试整批消费（批未成形时 Get 多为 ErrQueueIsEmpty，计入
// pendingLock 与内层锁的双重竞争成本），生产/消费速率自然配平。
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

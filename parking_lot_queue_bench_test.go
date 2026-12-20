package workqueue

// parking_lot_queue_bench_test.go ParkingLotQueue 基准：Put/Get 串行吞吐、
// RunParallel 并发吞吐，以及 Park/Unpark 停放-搬回链路的专项测量。
// 风格镜像 delaying_queue_bench_test.go 与 parallel_bench_test.go。
//
// 口径说明：nil 配置走非幂等默认（parkedSet 为 nil，Park/Unpark 无簿记
// 校验），值取 int（仓库 bench 惯例）；Unpark 为停放链线性扫描定位，
// ParkUnpark bench 队深恒 1（扫描即中），UnparkDeepScan 点名链尾元素
// 测量最坏扫描路径随停放深度的成本斜率。

import "testing"

// BenchmarkParkingLotQueue_Put 测量停车场队列入队吞吐（委托内层 queueImpl）。
func BenchmarkParkingLotQueue_Put(b *testing.B) {
	q := NewParkingLotQueue(nil)
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.Put(i)
	}
}

// BenchmarkParkingLotQueue_Get 测量停车场队列出队吞吐。
func BenchmarkParkingLotQueue_Get(b *testing.B) {
	q := NewParkingLotQueue(nil)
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

// BenchmarkParkingLotQueue_PutAndGet 测量入队/出队配对吞吐（停车场透传基线，
// 作为 Park/Unpark 专项 bench 的对照）。
func BenchmarkParkingLotQueue_PutAndGet(b *testing.B) {
	q := NewParkingLotQueue(nil)
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.Put(i)
		_, _ = q.Get()
	}
}

// BenchmarkParkingLotQueue_ParkUnpark 测量 Park→Unpark 单元素往返全周期：
// Put→Get→Park→Unpark→Get→Done，含停放链 PushBack、单节点扫描命中、
// 摘链搬回主队列与二次消费，队深恒定有界。
func BenchmarkParkingLotQueue_ParkUnpark(b *testing.B) {
	q := NewParkingLotQueue(nil)
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.Put(i)
		v, err := q.Get()
		if err != nil {
			b.Fatal(err)
		}
		if err := q.Park(v); err != nil {
			b.Fatal(err)
		}
		if !q.Unpark(v) {
			b.Fatal("Unpark must hit the just-parked value")
		}
		v2, err := q.Get()
		if err != nil {
			b.Fatal(err)
		}
		q.Done(v2)
	}
}

// BenchmarkParkingLotQueue_UnparkAll 测量 UnparkAll 批量搬回：每轮停放
// parkBatch 个元素后一次性整链搬回（含 values 快照分配与逐元素 OnUnpark
// 锁外派发），随后整批消费，队深恒定有界。
func BenchmarkParkingLotQueue_UnparkAll(b *testing.B) {
	const parkBatch = 16

	q := NewParkingLotQueue(nil)
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		for j := 0; j < parkBatch; j++ {
			_ = q.Put(i*parkBatch + j)
			v, err := q.Get()
			if err != nil {
				b.Fatal(err)
			}
			if err := q.Park(v); err != nil {
				b.Fatal(err)
			}
		}
		if n := q.UnparkAll(); n != parkBatch {
			b.Fatalf("UnparkAll must move %d elements, got %d", parkBatch, n)
		}
		for j := 0; j < parkBatch; j++ {
			if _, err := q.Get(); err != nil {
				b.Fatal(err)
			}
		}
	}
}

// BenchmarkParkingLotQueue_UnparkDeepScan 测量 Unpark 线性扫描的最坏路径
// 成本斜率：预置 deep 个停放元素，每轮点名停放链队尾元素（扫描走满整链
// 才命中），耗尽后经 StopTimer 隔离重填，保持扫描深度恒定。
func BenchmarkParkingLotQueue_UnparkDeepScan(b *testing.B) {
	const deep = 256

	q := NewParkingLotQueue(nil)
	b.Cleanup(q.Shutdown)

	// parked 按停放 FIFO 序记录值：parked[deep-1] 即链尾（最坏扫描目标）。
	parked := make([]any, deep)
	refill := func() {
		for j := 0; j < deep; j++ {
			_ = q.Put(j)
			v, err := q.Get()
			if err != nil {
				b.Fatal(err)
			}
			if err := q.Park(v); err != nil {
				b.Fatal(err)
			}
			parked[j] = v
		}
	}
	refill()

	b.ReportAllocs()
	b.ResetTimer()

	remaining := deep
	for i := 0; i < b.N; i++ {
		if remaining == 0 {
			// 重填成本不计入扫描测量（每 deep 轮一次，StopTimer 隔离）。
			b.StopTimer()
			refill()
			b.StartTimer()
			remaining = deep
		}
		if !q.Unpark(parked[remaining-1]) {
			b.Fatal("Unpark must hit the chain-tail value")
		}
		remaining--
		if _, err := q.Get(); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkParkingLotQueue_PutGet_Parallel 测量停车场队列并发 Put+Get 吞吐。
func BenchmarkParkingLotQueue_PutGet_Parallel(b *testing.B) {
	q := NewParkingLotQueue(nil)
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

// BenchmarkParkingLotQueue_ParkUnpark_Parallel 测量并发停放-搬回周期：
// 每 worker 执行 Put→Get→Park→Unpark→Get→Done；非幂等 best-effort 语义下
// 值可跨 worker 交错消费/停放，Park/Unpark 仍按本 worker Got 值成对行使，
// 停放链与主队列深度有界（每迭代 1 Put + 1 搬回，对应 2 Get）。
func BenchmarkParkingLotQueue_ParkUnpark_Parallel(b *testing.B) {
	q := NewParkingLotQueue(nil)
	b.Cleanup(q.Shutdown)

	b.ReportAllocs()
	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			_ = q.Put(i)
			if v, err := q.Get(); err == nil {
				if q.Park(v) == nil {
					q.Unpark(v)
				}
				if v2, err2 := q.Get(); err2 == nil {
					q.Done(v2)
				}
			}
			i++
		}
	})
}

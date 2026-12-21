package workqueue

// ratelimiting_queue_bench_test.go 覆盖限流队列入队/消费热路径。
//
// 口径说明：PutWithLimited 系列使用 benchRateLimiter（高速率大 burst 令牌桶），
// 测量的是"限流判定→令牌充足→直通 Put"热路径；令牌不足分支不作为 bench 口径。
// 已知陷阱：-bench 正则为前缀匹配，单目标运行请用 ^...$ 锚定。

import "testing"

// benchRateLimiter 构造限流 bench 统一使用的高速率大 burst 令牌桶：
// When() 恒为 0，PutWithLimited 走直通 Put 分支，稳态工作集有界。
func benchRateLimiter() Limiter {
	return NewBucketRateLimiterImpl(1e9, 1e9)
}

func BenchmarkRateLimitingQueue_Put(b *testing.B) {
	q := NewRateLimitingQueue(nil)
	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.Put(i)
	}
}

// BenchmarkRateLimitingQueue_PutWithLimited 测量 PutWithLimited 令牌充足热路径。
func BenchmarkRateLimitingQueue_PutWithLimited(b *testing.B) {
	config := NewRateLimitingQueueConfig().WithLimiter(benchRateLimiter())
	q := NewRateLimitingQueue(config)
	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.PutWithLimited(i)
	}
}

func BenchmarkRateLimitingQueue_Get(b *testing.B) {
	q := NewRateLimitingQueue(nil)

	for i := 0; i < b.N; i++ {
		_ = q.Put(i)
	}

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_, _ = q.Get()
	}
}

func BenchmarkRateLimitingQueue_PutAndGet(b *testing.B) {
	q := NewRateLimitingQueue(nil)
	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.Put(i)
		_, _ = q.Get()
	}
}

// BenchmarkRateLimitingQueue_PutWithLimitedAndGet 测量 PutWithLimited→Get 闭环热路径：
// 令牌充足直通入队，同轮 Get 必命中，稳态工作集有界。
func BenchmarkRateLimitingQueue_PutWithLimitedAndGet(b *testing.B) {
	config := NewRateLimitingQueueConfig().WithLimiter(benchRateLimiter())
	q := NewRateLimitingQueue(config)
	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_ = q.PutWithLimited(i)
		_, _ = q.Get()
	}
}

package main

import (
	"context"
	"fmt"
	"time"

	wkq "github.com/shengyanli1982/workqueue/v2"
)

// uploadCallback 观察成批和丢弃事件：OnBatch/OnDiscard 在锁外触发，
// trigger 标识触发来源（size/timeout/flush/drain）。
type uploadCallback struct{}

func (c *uploadCallback) OnPut(value any)  {}
func (c *uploadCallback) OnGet(value any)  {}
func (c *uploadCallback) OnDone(value any) {}
func (c *uploadCallback) OnBatch(batch []any, trigger string) {
	fmt.Printf("batch formed (trigger=%s, size=%d)\n", trigger, len(batch))
}
func (c *uploadCallback) OnDiscard(values []any) {
	fmt.Printf("discarded at shutdown: %d log lines\n", len(values))
}

func main() {
	// BatchingQueue：适合日志批量上报场景。攒满 5 条立即成批（size 触发），
	// 不足则等待 200ms 后成批（timeout 触发）；消费者每次 Get 到的是整批（[]any）。
	q := wkq.NewBatchingQueue(
		wkq.NewBatchingQueueConfig().
			WithBatchSize(5).
			WithBatchTimeout(200 * time.Millisecond).
			WithCallback(&uploadCallback{}),
	)
	defer q.Shutdown()

	// 阻塞消费：GetWithContext 在批未就绪时自动阻塞，就绪后自动唤醒。
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	consumed := make(chan struct{})
	go func() {
		defer close(consumed)
		bq := q.(wkq.BlockingGetQueue)
		for i := 0; i < 2; i++ {
			batch, err := bq.GetWithContext(ctx)
			if err != nil {
				return
			}
			lines := batch.([]any)
			fmt.Printf("uploading %d log lines: %v\n", len(lines), lines)
			q.Done(batch) // 整批确认
		}
	}()

	// 场景一：size 触发——连发 5 条攒满 batchSize，立即成批。
	for i := 1; i <= 5; i++ {
		_ = q.Put(fmt.Sprintf("log-line-%d", i))
	}
	fmt.Println("pending after 5 puts (size trigger):", q.PendingLen()) // 0：已同步成批

	// 场景二：timeout 触发——只来 2 条，等待 200ms 超时后成批。
	_ = q.Put("log-line-6")
	_ = q.Put("log-line-7")
	fmt.Println("pending while window is open:", q.PendingLen()) // 2：缓冲期

	<-consumed

	fmt.Println("queue length after both batches consumed:", q.Len()) // 0

	// 优雅关停：ShutdownWithDrain 会将残留 pending 强制成批（trigger="drain"），不丢数据；
	// 若直接 Shutdown，残留 pending 会被丢弃并通过 OnDiscard 回调通知。
	fmt.Println("--- graceful shutdown: drain force-forms the final batch ---")
	_ = q.Put("log-line-8")
	drainDone := make(chan error, 1)
	go func() {
		drainDone <- q.(wkq.DrainableQueue).ShutdownWithDrain(context.Background())
	}()

	batch, err := q.(wkq.BlockingGetQueue).GetWithContext(ctx)
	if err == nil {
		fmt.Printf("final upload (drain): %v\n", batch)
		q.Done(batch)
	}
	if err := <-drainDone; err != nil {
		fmt.Println("drain error:", err)
	}
	if dq, ok := q.(interface{ DiscardedPending() int64 }); ok {
		fmt.Println("discarded pending at close:", dq.DiscardedPending()) // 0：drain 不丢数据
	}
}

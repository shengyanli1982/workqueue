package main

import (
	"fmt"
	"strconv"
	"strings"
	"sync"

	wkq "github.com/shengyanli1982/workqueue/v2"
)

// tenantKeyFunc 从 "tenant:seq" 格式的值中提取租户前缀作为 lane key。
// keyFunc 在队列锁内执行，必须快速且无副作用。
func tenantKeyFunc(value any) string {
	s := value.(string)
	if i := strings.IndexByte(s, ':'); i >= 0 {
		return s[:i]
	}
	return s
}

func main() {
	// FairQueue：按 key 分 lane 的公平队列——同 key FIFO、跨 key round-robin。
	// 单个 key 大量入队不会饿死其他 key。
	q := wkq.NewFairQueue(wkq.NewFairQueueConfig().WithKeyFunc(tenantKeyFunc))
	defer q.Shutdown()

	// 多生产者入队：noisy 租户发 12 项，quiet 租户只发 3 项。
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for seq := 1; seq <= 12; seq++ {
			_ = q.Put("noisy:" + strconv.Itoa(seq))
		}
	}()
	go func() {
		defer wg.Done()
		for seq := 1; seq <= 3; seq++ {
			_ = q.Put("quiet:" + strconv.Itoa(seq))
		}
	}()
	wg.Wait()

	fmt.Println("queue length:", q.Len()) // 15

	// 顺序消费：两条 lane 轮流出的，quiet 的每项最多等待 2 次就被消费，
	// 不会被排在 noisy 的 12 项之后（普通 FIFO 则不然）。
	for {
		value, err := q.Get()
		if err != nil {
			fmt.Println("queue drained")
			break
		}
		fmt.Println("consumed:", value)
		q.Done(value)
	}
}

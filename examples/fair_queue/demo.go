package main

import (
	"fmt"
	"strconv"
	"strings"
	"sync"

	wkq "github.com/shengyanli1982/workqueue/v2"
)

// tenantKeyFunc 值形如 "tenant:seq"，取租户前缀作为 lane key。
// keyFunc 在队列锁内执行，必须快速、无副作用（契约见 wkq.FairKeyFunc）。
func tenantKeyFunc(value any) string {
	s := value.(string)
	if i := strings.IndexByte(s, ':'); i >= 0 {
		return s[:i]
	}
	return s
}

func main() {
	// FairQueue：按 key 划分 lane 的公平队列——同 key FIFO、跨 key round-robin。
	// 单一 key 洪泛无法独占出队带宽，其他 key 不会被饿死。
	q := wkq.NewFairQueue(wkq.NewFairQueueConfig().WithKeyFunc(tenantKeyFunc))
	defer q.Shutdown()

	// 多生产者按 key 入队：noisy 租户洪泛 12 项，quiet 租户仅 3 项。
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

	// 顺序消费：两条活跃 lane 轮询，quiet 的每一项至多等待 2 次出队即被服务，
	// 而不是排在 noisy 的 12 项之后（对比普通 FIFO 队列）。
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

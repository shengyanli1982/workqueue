package main

import (
	"errors"
	"fmt"

	wkq "github.com/shengyanli1982/workqueue/v2"
)

func main() {
	// CircularQueue：固定容量环形队列，满时自动覆盖最旧元素（保持 FIFO 消费序）。
	// 与 BoundedBlockingQueue 不同，满时不阻塞生产者，而是丢弃最早入队的元素。
	q := wkq.NewCircularQueue(wkq.NewCircularQueueConfig().WithCapacity(3))
	defer q.Shutdown()

	fmt.Println("capacity:", q.Cap()) // 3

	// 写入 5 个元素，容量为 3，最旧的 1、2 被覆盖，仅保留最新的 3、4、5。
	for i := 1; i <= 5; i++ {
		_ = q.Put(i)
	}

	fmt.Println("length after overflow:", q.Len()) // 3
	fmt.Println("survivors (newest):", q.Values()) // [3 4 5]

	// 消费顺序仍为 FIFO：3 -> 4 -> 5。
	for {
		value, err := q.Get()
		if err != nil {
			if errors.Is(err, wkq.ErrQueueIsEmpty) {
				fmt.Println("ring is empty now")
			}
			break
		}
		fmt.Println("consumed:", value)
		q.Done(value)
	}
}

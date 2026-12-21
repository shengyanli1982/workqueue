package main

import (
	"fmt"

	wkq "github.com/shengyanli1982/workqueue/v2"
)

func main() {
	// DoubleEndedQueue（别名 Deque）：支持两端操作的双端队列。
	// Put/Get 为 FIFO 方向（队尾入、队首出），PutFront/GetBack 提供反方向操作。
	q := wkq.NewDoubleEndedQueue(wkq.NewQueueConfig())
	defer q.Shutdown()

	_ = q.Put("middle")     // [middle]
	_ = q.PutFront("front") // [front, middle]
	_ = q.Put("back")       // [front, middle, back]

	fmt.Println("sequence (front->back):", q.Values()) // [front middle back]

	// Get 从队首取出，GetBack 从队尾取出。
	if front, err := q.Get(); err == nil {
		fmt.Println("Get (front):", front) // front
		q.Done(front)
	}
	if back, err := q.GetBack(); err == nil {
		fmt.Println("GetBack (back):", back) // back
		q.Done(back)
	}
	if middle, err := q.Get(); err == nil {
		fmt.Println("Get (front):", middle) // middle
		q.Done(middle)
	}

	fmt.Println("length after draining:", q.Len()) // 0
}

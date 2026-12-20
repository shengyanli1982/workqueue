package main

import (
	"fmt"

	wkq "github.com/shengyanli1982/workqueue/v2"
)

func main() {
	// DoubleEndedQueue（别名 Deque）：Put/Get 为 FIFO 方向（队尾入、队首出），
	// PutFront/GetBack 提供队首插入与队尾弹出，四个方向协同工作。
	q := wkq.NewDoubleEndedQueue(wkq.NewQueueConfig())
	defer q.Shutdown()

	_ = q.Put("middle")     // [middle]
	_ = q.PutFront("front") // [front, middle]
	_ = q.Put("back")       // [front, middle, back]

	fmt.Println("sequence (front->back):", q.Values()) // [front middle back]

	// Get 从队首弹出，GetBack 从队尾弹出。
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

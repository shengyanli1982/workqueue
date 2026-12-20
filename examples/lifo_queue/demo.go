package main

import (
	"errors"
	"fmt"

	wkq "github.com/shengyanli1982/workqueue/v2"
)

func main() {
	// LIFOQueue（别名 Stack）：后进先出，最近入队的元素最先被消费。
	// 适用于回溯、深度优先遍历、撤销栈等按插入逆序消费的场景。
	q := wkq.NewLIFOQueue(wkq.NewQueueConfig())
	defer q.Shutdown()

	_ = q.Put("task-1")
	_ = q.Put("task-2")
	_ = q.Put("task-3")

	// 入队顺序 task-1 -> task-2 -> task-3，出队顺序为逆序：task-3 -> task-2 -> task-1。
	for {
		value, err := q.Get()
		if err != nil {
			if errors.Is(err, wkq.ErrQueueIsEmpty) {
				fmt.Println("stack is empty now")
			}
			break
		}
		fmt.Println("consumed:", value)
		q.Done(value)
	}

	// Stack 是 LIFOQueue 的别名，NewStack 与 NewLIFOQueue 行为等同。
	var s wkq.Stack = wkq.NewStack(nil)
	defer s.Shutdown()
	_ = s.Put(1)
	_ = s.Put(2)
	top, _ := s.Get()
	fmt.Println("stack top:", top) // 2（最后入队的最先弹出）
}

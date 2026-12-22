package workqueue

import (
	lst "github.com/shengyanli1982/workqueue/v2/internal/container/list"
)

// LIFOQueue 后进先出队列（栈）：最近入队的元素最先被消费。
// 为 Queue 的类型别名，内部容器替换为尾部弹出的栈结构。
// 注意：Values/Range 快照为插入序（head→tail），与 LIFO 消费序相反。
type LIFOQueue = Queue

// Stack 为 LIFOQueue 的别名，在栈语义场景下提供更直观的名称。
type Stack = LIFOQueue

// NewLIFOQueue 创建后进先出队列（栈），内部容器为尾部弹出的栈结构。
func NewLIFOQueue(config *QueueConfig) LIFOQueue {
	return newQueue(&wrapInternalStack{List: lst.New()}, config)
}

// NewStack 创建栈（后进先出队列），等价于 NewLIFOQueue。
func NewStack(config *QueueConfig) Stack {
	return NewLIFOQueue(config)
}

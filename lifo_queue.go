package workqueue

import (
	lst "github.com/shengyanli1982/workqueue/v2/internal/container/list"
)

// LIFOQueue 后进先出队列（栈）：最近入队的元素最先被消费。
// 复用基础队列的幂等簿记、阻塞消费与优雅关停能力，仅将内部容器替换为
// 尾部弹出的 wrapInternalStack。适用于回溯、深度优先遍历、撤销栈等
// 需要按插入逆序消费的场景。为 Queue 的类型别名。
// 注意：Values/Range 快照为插入序（head→tail），与 LIFO 消费序相反。
type LIFOQueue = Queue

// Stack 为 LIFOQueue 的别名，在栈语义场景下提供更直观的名称。
type Stack = LIFOQueue

// NewLIFOQueue 创建后进先出队列。
// 复用 newQueue 与基础 queueImpl，容器采用尾部弹出的 wrapInternalStack。
func NewLIFOQueue(config *QueueConfig) LIFOQueue {
	return newQueue(&wrapInternalStack{List: lst.New()}, lst.NewNodePool(), config)
}

// NewStack 创建栈（后进先出队列），等价于 NewLIFOQueue。
func NewStack(config *QueueConfig) Stack {
	return NewLIFOQueue(config)
}

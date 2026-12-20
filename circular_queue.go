package workqueue

import (
	lst "github.com/shengyanli1982/workqueue/v2/internal/container/list"
)

// circularList 固定容量环形容器，实现 container 接口。
// 环形缓冲 buf 存放 *lst.Node，head 指向最旧元素（队首），count 为当前元素数；
// 满时 Push 逐出队首最旧元素并归还节点池，实现"覆盖最旧"语义。
// 与 queueImpl 共用一把锁，所有方法在持锁临界区内被串行调用，无需额外同步。
type circularList struct {
	buf      []*lst.Node
	head     int
	count    int
	capacity int
	pool     *lst.NodePool
}

// newCircularList 创建指定容量的环形容器，容量由配置校验保证为正整数。
func newCircularList(capacity int, pool *lst.NodePool) *circularList {
	return &circularList{
		buf:      make([]*lst.Node, capacity),
		capacity: capacity,
		pool:     pool,
	}
}

// Push 将节点入队到队尾；满时先逐出队首最旧节点（归还池）再放入。
func (c *circularList) Push(value any) {
	node := value.(*lst.Node)

	if c.count == c.capacity {
		// 满：逐出最旧元素，节点归还池，head 前移。
		c.pool.Put(c.buf[c.head])
		c.buf[c.head] = nil
		c.head = (c.head + 1) % c.capacity
		c.count--
	}

	tail := (c.head + c.count) % c.capacity
	c.buf[tail] = node
	c.count++
}

// Pop 弹出并返回队首（最旧）节点，空时返回 nil。
func (c *circularList) Pop() any {
	if c.count == 0 {
		return nil
	}

	node := c.buf[c.head]
	c.buf[c.head] = nil
	c.head = (c.head + 1) % c.capacity
	c.count--

	return node
}

// Slice 按环形顺序（队首到队尾）收集全部节点值。
func (c *circularList) Slice() []any {
	items := make([]any, 0, c.count)
	for i := 0; i < c.count; i++ {
		node := c.buf[(c.head+i)%c.capacity]
		items = append(items, node.Value)
	}
	return items
}

// Range 按环形顺序（队首到队尾）遍历全部节点，fn 返回 false 时提前终止。
func (c *circularList) Range(fn func(value any) bool) {
	for i := 0; i < c.count; i++ {
		if !fn(c.buf[(c.head+i)%c.capacity]) {
			break
		}
	}
}

// Len 返回当前元素数量。
func (c *circularList) Len() int64 {
	return int64(c.count)
}

// Cleanup 清空环形容器引用，重置为空状态。节点本身不在此释放，
// 由调用方（closeNow）先经 Range 收集再统一归还池。
func (c *circularList) Cleanup() {
	for i := range c.buf {
		c.buf[i] = nil
	}
	c.head = 0
	c.count = 0
}

// circularQueueImpl 固定容量环形队列，复用基础 queueImpl，仅将容器替换为 circularList。
type circularQueueImpl struct {
	*queueImpl
	capacity int64
}

// NewCircularQueue 创建固定容量环形队列，满时覆盖最旧元素（保持 FIFO 消费序）。
//
// 不支持 WithValueIdempotent：环形覆盖在容器层直接逐出最旧元素，绕过 Get/Done
// 路径，被逐出的值会滞留在幂等 pending 集合（state/processing）中导致去重错乱。
// 构造期 fail-fast；幂等语义请使用 Queue/LIFOQueue/DoubleEndedQueue/FairQueue/
// ParkingLotQueue/RetryQueue/LeasedQueue/DeadLetterQueue/TimerQueue。
func NewCircularQueue(config *CircularQueueConfig) CircularQueue {

	config = isCircularQueueConfigEffective(config)

	if config.idempotent {
		panic("workqueue: CircularQueue does not support WithValueIdempotent: " +
			"ring overwrite evicts the oldest element outside the Get/Done path, " +
			"leaving its value stranded in the idempotent pending set and corrupting dedup; " +
			"use Queue, LIFOQueue, DoubleEndedQueue, FairQueue, ParkingLotQueue, " +
			"RetryQueue, LeasedQueue, DeadLetterQueue or TimerQueue for idempotent semantics")
	}

	// ring 与 newQueue 共享同一节点池：Put 入队经 pool.Get，覆盖逐出与 Get 出队
	// 经 pool.Put，节点生命周期在同一池上闭合，避免逐出节点泄漏。
	pool := lst.NewNodePool()
	ring := newCircularList(config.capacity, pool)

	return &circularQueueImpl{
		queueImpl: newQueue(ring, pool, &config.QueueConfig),
		capacity:  int64(config.capacity),
	}
}

// Cap 返回环形队列容量上限。返回 int64 的选型与内部 container.Len
// 的计数类型对齐，容量与长度口径同型，避免跨层比较时的类型转换。
func (q *circularQueueImpl) Cap() int64 {
	return q.capacity
}

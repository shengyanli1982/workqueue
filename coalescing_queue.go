package workqueue

import (
	"context"

	lst "github.com/shengyanli1982/workqueue/v2/internal/container/list"
)

// coalescingEntry 合并队列的私有包装条目，将 key 与 val 同置。
// 消费路径弹出节点后直接取 key 清理索引，无需反向索引。
type coalescingEntry struct {
	key string
	val any
}

// coalescingQueueImpl 合并队列实现：嵌入 *queueImpl 复用基础队列能力，
// 覆写 Put/Get/GetWithContext 与关停路径，其余方法由嵌入提升；
// Values/Range 因 Node.Value 存私有包装条目而覆写解包，防止包装泄漏。
//
// 外层 list 字段遮蔽嵌入 queueImpl.list，二者指向同一底层链表，
// 消费路径经类型化 list 弹出队首，与容器簿记天然同步。
//
// 单向 key 索引：index 为 key→entry 正向索引，用于 Put 折叠判定。
// 消费路径弹出节点→解包取 key→删除 index 条目，每次 Get 仅一次 map 操作。
// 不变量：index 与链表一一对应，建立与清理均在同一锁段内完成。
type coalescingQueueImpl struct {
	*queueImpl
	list          *lst.List
	keyFunc       RetryKeyFunc
	index         map[string]*coalescingEntry
	entryFreelist []*coalescingEntry // 条目空闲栈，由 q.lock 保护
}

// coalescingEntryFreelistCap 条目空闲栈容量上界，有界防膨胀（满时直接丢弃交 GC）。
const coalescingEntryFreelistCap = 1024

// getEntryLocked 从空闲栈弹出条目，栈空时新分配。调用方必须持有 q.lock。
func (q *coalescingQueueImpl) getEntryLocked() *coalescingEntry {
	if n := len(q.entryFreelist); n > 0 {
		e := q.entryFreelist[n-1]
		q.entryFreelist[n-1] = nil // 清槽位引用，避免底层数组滞留 GC 根
		q.entryFreelist = q.entryFreelist[:n-1]
		return e
	}
	return &coalescingEntry{}
}

// putEntryLocked 清空条目引用后有界压回空闲栈，栈满时丢弃交 GC。
// key/val 必须在归还时清空，避免滞留 GC 根。调用方须持有 q.lock，
// 且调用前索引条目已删除。
func (q *coalescingQueueImpl) putEntryLocked(e *coalescingEntry) {
	e.key = ""
	e.val = nil
	if len(q.entryFreelist) < coalescingEntryFreelistCap {
		q.entryFreelist = append(q.entryFreelist, e)
	}
}

// NewCoalescingQueue 创建合并队列：同 key 重复 Put 折叠为队内至多一个待处理
// 元素（值 latest-wins，保持首次入队位置），Get 后同 key 新 Put 产生独立新元素。
//
// 不支持 WithValueIdempotent：幂等集合按全值去重，与 key 折叠失同步，
// 构造期 fail-fast。
func NewCoalescingQueue(config *CoalescingQueueConfig) CoalescingQueue {

	config = isCoalescingQueueConfigEffective(config)

	if config.idempotent {
		panic("workqueue: CoalescingQueue does not support WithValueIdempotent: " +
			"coalescing replaces the queued value in place while the idempotent state set dedups by full value, " +
			"the two fall out of sync and the replaced old value stays stranded in the state set, " +
			"wrongly rejecting later Puts of that value with ErrElementAlreadyExist; " +
			"use Queue, LIFOQueue, DoubleEndedQueue, FairQueue, ParkingLotQueue, " +
			"RetryQueue, LeasedQueue, DeadLetterQueue or TimerQueue for idempotent semantics")
	}

	l := lst.New()

	impl := &coalescingQueueImpl{
		list:    l,
		keyFunc: config.keyFunc,
		index:   make(map[string]*coalescingEntry),
	}
	impl.queueImpl = newQueue(&wrapInternalList{List: l}, &config.QueueConfig)

	return impl
}

// Put 将元素入队：队内已有同 key 待处理元素时折叠（latest-wins，保持首次入队位置）；
// 否则追加队尾并唤醒阻塞消费者。
// keyFunc 是用户代码，必须在锁外调用。折叠时不触发 OnPut、不重复唤醒等待者，
// 仅锁外触发 OnCoalesce(old, new)。
func (q *coalescingQueueImpl) Put(value any) error {

	if q.IsClosed() || q.draining.Load() {
		return ErrQueueIsClosed
	}

	if value == nil {
		return ErrElementIsNil
	}

	// keyFunc 是用户代码，必须在锁外调用。
	key := q.keyFunc(value)

	var old any
	coalesced := false

	q.lock.Lock()
	// 锁内复查 closed/draining：与 isDrained 末次轮询经同一把锁串行化，
	// 关闭 drain 放行至 closeNow 的偷渡窗口。
	if q.closed.Load() || q.draining.Load() {
		q.lock.Unlock()
		return ErrQueueIsClosed
	}
	if e, ok := q.index[key]; ok {
		// 命中同 key 待处理元素：原位替换值完成折叠，索引与队列位置均不变。
		old = e.val
		e.val = value
		coalesced = true
	} else {
		e := q.getEntryLocked()
		e.key = key
		e.val = value
		last := q.getNodeLocked()
		last.Value = e
		q.index[key] = e
		q.list.PushBack(last)
		q.notifyWaitersLocked()
	}
	q.lock.Unlock()

	if coalesced {
		// OnCoalesce 是用户代码，锁外触发。
		q.config.callback.(CoalescingQueueCallback).OnCoalesce(old, value)
		return nil
	}

	q.config.callback.OnPut(value)
	return nil
}

// popFrontLocked 弹出队首节点并清理 key 索引，弹出条目取值后清引用归还空闲栈。
// 索引清理先于节点归还，保持幽灵索引防护纪律。
// 调用方须持有 q.lock 且保证队列非空，负责锁内归还节点与解锁后触发回调。
func (q *coalescingQueueImpl) popFrontLocked() (front *lst.Node, value any) {

	front = q.list.PopFront()
	e := front.Value.(*coalescingEntry)
	value = e.val

	delete(q.index, e.key)
	q.putEntryLocked(e)

	if q.trackInFlight {
		q.inFlight.Add(1)
	}

	return front, value
}

// Get 非阻塞弹出队首元素。弹出路径经 popFrontLocked 同步清理 key 索引并解包用户 val。
// 队列空返回 ErrQueueIsEmpty，关停返回 ErrQueueIsClosed；锁内归还节点，出锁后触发 OnGet。
func (q *coalescingQueueImpl) Get() (any, error) {

	if q.IsClosed() {
		return nil, ErrQueueIsClosed
	}

	q.lock.Lock()

	if q.list.Len() == 0 {
		q.lock.Unlock()
		return nil, ErrQueueIsEmpty
	}

	front, value := q.popFrontLocked()
	q.putNodeLocked(front)

	q.lock.Unlock()

	q.config.callback.OnGet(value)

	return value, nil
}

// GetWithContext 阻塞直到消费到值、ctx 完成或队列关闭，永不返回 ErrQueueIsEmpty。
// 惰性创建 waiter + 快照获取 + 等待者注册在同一临界区完成，无丢失唤醒。
func (q *coalescingQueueImpl) GetWithContext(ctx context.Context) (value any, err error) {

	for {
		if q.IsClosed() {
			return nil, ErrQueueIsClosed
		}

		q.lock.Lock()

		if q.closed.Load() {
			q.lock.Unlock()
			return nil, ErrQueueIsClosed
		}

		if q.list.Len() > 0 {
			front, value := q.popFrontLocked()
			q.putNodeLocked(front) // 锁内归还节点，镜像 Get

			q.lock.Unlock()

			q.config.callback.OnGet(value)

			return value, nil
		}

		// 惰性创建 waiter：首次等待时才分配 broadcast channel。
		if q.broadcast == nil {
			q.broadcast = make(chan struct{})
		}
		signal := q.broadcast
		q.waiters.Add(1)
		q.lock.Unlock()

		select {
		case <-signal:
			q.waiters.Add(-1) // 重新进入循环判定
		case <-q.closedCh:
			q.waiters.Add(-1)
			return nil, ErrQueueIsClosed
		case <-ctx.Done():
			q.waiters.Add(-1)
			return nil, ctx.Err()
		}
	}
}

// Values 返回当前在队元素的快照副本（解包后的用户 val），副本可安全修改。
// 覆写基类实现：Node.Value 存私有包装条目，需解包防止泄漏。
func (q *coalescingQueueImpl) Values() []any {

	q.lock.Lock()
	items := make([]any, 0, q.list.Len())
	q.list.Range(func(node *lst.Node) bool {
		items = append(items, node.Value.(*coalescingEntry).val)
		return true
	})
	q.lock.Unlock()
	return items
}

// Range 持锁遍历在队元素（解包后的用户 val），fn 返回 false 时提前终止。
// fn 在锁内执行，禁止在 fn 中回调本队列任何方法（死锁风险）。
func (q *coalescingQueueImpl) Range(fn func(any) bool) {

	if fn == nil {
		return
	}

	q.lock.Lock()
	q.list.Range(func(node *lst.Node) bool {
		return fn(node.Value.(*coalescingEntry).val)
	})
	q.lock.Unlock()
}

// Shutdown 立即关停并清空 key 索引。先委托嵌入 queueImpl 完成 closeNow，
// 再持锁清空索引，防止容器清理后残留幽灵引用。
func (q *coalescingQueueImpl) Shutdown() {
	q.queueImpl.Shutdown()

	q.clearIndex()
}

// ShutdownWithDrain 优雅关停：委托嵌入 queueImpl 等待 drain 完成后关闭，
// 再清空 key 索引。drain 期间新 Put 被拒绝，Get/Done 正常。
func (q *coalescingQueueImpl) ShutdownWithDrain(ctx context.Context) error {
	err := q.queueImpl.ShutdownWithDrain(ctx)

	q.clearIndex()

	return err
}

// clearIndex 取锁后重建索引为空表并丢弃条目空闲栈。
// closeNow 已置位 closed 并清空容器，此后 Put/Get 全部被拒绝；
// 空闲栈丢弃后直接解除底层数组引用交 GC。
func (q *coalescingQueueImpl) clearIndex() {
	q.lock.Lock()
	q.index = make(map[string]*coalescingEntry)
	q.entryFreelist = nil
	q.lock.Unlock()
}

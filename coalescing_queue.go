package workqueue

import (
	"context"

	lst "github.com/shengyanli1982/workqueue/v2/internal/container/list"
)

// coalescingEntry 合并队列的私有包装条目：key 与用户 val 同置一处。链表节点
// 的 Value 持有它，消费路径弹出节点后直接取 key 清理索引——无需 node→key
// 反向索引反查，也无需在锁内调用用户 keyFunc。
type coalescingEntry struct {
	key string
	val any
}

// coalescingQueueImpl 合并队列实现：嵌入 *queueImpl 复用基础队列能力
// （嵌入先例为 doubleEndedQueueImpl），覆写 Put/Get/GetWithContext 与两个
// 关停路径，其余方法（Done/Len/InFlight/IsDraining 等）由嵌入提升；
// Values/Range 因 Node.Value 存私有包装条目而覆写解包，防止包装泄漏到
// 公开 API。
//
// 外层 list 字段（深度 0）遮蔽嵌入 queueImpl.list（container，深度 1），二者
// 指向同一底层链表：消费路径经类型化 list 直接弹出队首，与容器簿记天然同步。
//
// 单向 key 索引：index 为 key→包装条目正向索引（Put 折叠命中判定），包装
// 条目同时存于链表节点 Value（index[e.key]==e 当且仅当 e 在链表上）。
// 消费路径弹出节点→解包取 key 与用户 val→删除 index 条目，每 Get 恰一次
// map 操作（替代旧双向索引的三连 map：rev 反查 + index 删除 + rev 删除）。
// 不变量：index 与链表一一对应，二者的建立与清理均在同一锁段内完成。
type coalescingQueueImpl struct {
	*queueImpl
	list          *lst.List
	keyFunc       RetryKeyFunc
	index         map[string]*coalescingEntry
	entryFreelist []*coalescingEntry // 条目空闲栈，由 q.lock 保护（镜像 freelist 先例）
}

// coalescingEntryFreelistCap 条目空闲栈容量上界，镜像 nodeFreelistCap 的
// 有界防膨胀设计（满时归还的条目直接丢弃交 GC）。
const coalescingEntryFreelistCap = 1024

// getEntryLocked 从条目空闲栈弹出栈顶条目，栈空时新分配。弹出条目已在归还时
// 清 key/val 引用（新分配条目为零值），可直接覆盖使用。调用方必须持有 q.lock
// ——空闲栈复用队列单锁（镜像 getNodeLocked 的先例）。
func (q *coalescingQueueImpl) getEntryLocked() *coalescingEntry {
	if n := len(q.entryFreelist); n > 0 {
		e := q.entryFreelist[n-1]
		q.entryFreelist[n-1] = nil // 清槽位引用，避免底层数组经已弹出条目滞留 GC 根
		q.entryFreelist = q.entryFreelist[:n-1]
		return e
	}
	return &coalescingEntry{}
}

// putEntryLocked 清空条目引用后有界压回空闲栈；栈满时丢弃交 GC。
// key/val 引用必须在归还时清空：驻留条目不得经空闲栈滞留用户值与 key
// 字符串的 GC 根（镜像 putNodeLocked 的 Reset 纪律）。调用方必须持有 q.lock，
// 且调用前索引条目已删除（delete 使用 e.key，清空前完成）。
func (q *coalescingQueueImpl) putEntryLocked(e *coalescingEntry) {
	e.key = ""
	e.val = nil
	if len(q.entryFreelist) < coalescingEntryFreelistCap {
		q.entryFreelist = append(q.entryFreelist, e)
	}
}

// NewCoalescingQueue 创建合并队列：同 key 重复 Put 折叠为队内至多一个待处理
// 元素（值 latest-wins、保持首次入队位置），元素被 Get 后同 key 新 Put 产生
// 独立新元素（v1 不做 processing-挂起折叠）。
//
// 不支持 WithValueIdempotent：幂等 state 集合按全值去重，与 key 索引失同步——
// 折叠原位替换节点值后，旧值残留 state 集合，导致后续 Put 该旧值被误拒
// （ErrElementAlreadyExist）。构造期 fail-fast；幂等语义请使用
// Queue/LIFOQueue/DoubleEndedQueue/FairQueue/ParkingLotQueue/RetryQueue/
// LeasedQueue/DeadLetterQueue/TimerQueue。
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

// Put 将元素入队：队内已有同 key 待处理元素时折叠——原位替换为最新值
// （latest-wins）并保持首次入队位置；否则作为新元素追加队尾并唤醒阻塞消费者。
// 逐行镜像 queueImpl.Put 非幂等分支的锁纪律（fast-path 预判 + 锁内复查 closed）；
// keyFunc 是用户代码，必须锁外调用。取节点移入锁内（freelist 由 q.lock 保护，
// 镜像 queueImpl.Put）：折叠命中路径完全不取节点，消除旧"锁外取了又归还"的
// 空往返。折叠时不触发 OnPut（无新元素入队）、不重复唤醒等待者（队内既有元素
// 入队时已唤醒过），仅锁外触发 OnCoalesce(old, new)。
func (q *coalescingQueueImpl) Put(value any) error {

	if q.IsClosed() || q.draining.Load() {
		return ErrQueueIsClosed
	}

	if value == nil {
		return ErrElementIsNil
	}

	// keyFunc 在锁外完成（用户代码，禁止入临界区）。
	key := q.keyFunc(value)

	var old any
	coalesced := false

	q.lock.Lock()
	// 锁内复查 closed/draining（镜像 queueImpl.Put）：与 isDrained 末次轮询
	// 经同一把锁串行化，关闭 drain 放行至 closeNow 的偷渡窗口。
	if q.closed.Load() || q.draining.Load() {
		q.lock.Unlock()
		return ErrQueueIsClosed
	}
	if e, ok := q.index[key]; ok {
		// 命中同 key 待处理元素：原位替换值完成折叠，索引与队列位置均不变。
		// 包装条目同置 key 与 val，直接改 e.val 即同步链表可见值——零节点
		// 操作、零 map 写入（与旧双向索引的折叠路径成本持平）。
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
		// OnCoalesce 是用户代码，锁外触发。嵌套层回调经
		// isCoalescingQueueConfigEffective 恒为同一 CoalescingQueueCallback
		// 实例，类型断言必然成功。
		q.config.callback.(CoalescingQueueCallback).OnCoalesce(old, value)
		return nil
	}

	q.config.callback.OnPut(value)
	return nil
}

// popFrontLocked 持锁弹出队首节点并清理 key 索引（包装条目同置 key，无需
// rev 反查，全程无用户代码），弹出条目取值后清引用归还空闲栈（索引删除之后，
// delete 已用 e.key 完成），同时完成 drainTracking 计数（镜像 popLocked
// 非幂等簿记；幂等分支不存在——构造期已拒绝）。索引清理与条目归还先于节点
// 归还 freelist（调用方顺序不变量）：保持"先删索引后归还"的幽灵索引防护
// 纪律与基类路径一致。调用方须持有 q.lock 且保证队列非空，并负责锁内归还
// 节点与解锁后触发回调。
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

// Get 非阻塞弹出队首元素。镜像 queueImpl.Get 的锁纪律，唯一差异是弹出路径
// 经 popFrontLocked 同步清理 key 索引并解包用户 val。队列空返回 ErrQueueIsEmpty，
// 关停返回 ErrQueueIsClosed；锁内归还节点（索引清理之后，幽灵索引防护不变），
// 出锁后触发 OnGet 回调。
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
// 逐行镜像 queueImpl.GetWithContext 的 waiter/broadcast 快照循环（惰性创建 +
// 快照获取 + 等待者注册同一临界区，无丢失唤醒），唯一差异是弹出路径经
// popFrontLocked 同步清理 key 索引并解包用户 val。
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

		// 惰性创建 + 快照获取 + 等待者注册在同一临界区完成。
		if q.broadcast == nil {
			q.broadcast = make(chan struct{})
		}
		signal := q.broadcast
		q.waiters.Add(1)
		q.lock.Unlock()

		select {
		case <-signal:
			q.waiters.Add(-1) // 重入循环重新判定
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
// 覆写基类实现：Node.Value 存私有包装条目，基类 Slice 会把包装泄漏给用户；
// 契约（快照、容量预估、锁纪律）与 queueImpl.Values 一致。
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
// 覆写基类实现：Node.Value 存私有包装条目，基类 Range 会把包装泄漏给用户。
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

// Shutdown 立即关停并清空 key 索引。先委托嵌入 queueImpl 完成 closeNow
// （清空容器并丢弃节点交 GC），再持锁清空索引，防止容器清理后残留指向
// 已丢弃条目的幽灵引用。委托调用完成后才取锁，无锁重入。
func (q *coalescingQueueImpl) Shutdown() {
	q.queueImpl.Shutdown()

	q.clearIndex()
}

// ShutdownWithDrain 优雅关停：委托嵌入 queueImpl 等待在队项清空且 in-flight
// 完成后关闭，再持锁清空 key 索引。drain 期间新 Put 被拒绝，Get/Done 正常。
func (q *coalescingQueueImpl) ShutdownWithDrain(ctx context.Context) error {
	err := q.queueImpl.ShutdownWithDrain(ctx)

	q.clearIndex()

	return err
}

// clearIndex 取锁后重建索引为空表并丢弃条目空闲栈（重置先例为
// retryQueueImpl.Shutdown）。closeNow 已在委托路径中置位 closed 并清空容器，
// 此后 Put/Get 全部被拒绝，索引重建与任何并发路径经同一把锁串行化；
// 空闲栈丢弃镜像 closeNow 置 freelist=nil——关停后永不再被消费，直接解除
// 底层数组引用交 GC（驻留条目已清 key/val 引用，不滞留用户值）。
func (q *coalescingQueueImpl) clearIndex() {
	q.lock.Lock()
	q.index = make(map[string]*coalescingEntry)
	q.entryFreelist = nil
	q.lock.Unlock()
}

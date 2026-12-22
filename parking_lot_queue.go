package workqueue

import (
	"context"
	"sync/atomic"

	lst "github.com/shengyanli1982/workqueue/v2/internal/container/list"
)

// parkingLotQueueImpl 停车场队列实现：嵌入 *queueImpl 复用基础队列能力，
// 停车场为 container 之外的独立链表区域，覆写 Put 与关停路径，其余方法由嵌入提升。
//
// 锁纪律：停车场复用内层单锁 q.lock，parked 链/parkedSet/主队列簿记在同一临界区内
// 建立与清理。幂等模式下同一 value 恒恰处于 queued/processing/parked 三个区域之一。
// OnPark/OnUnpark 是用户代码，一律锁外触发。
//
// drain 协同：停放项不参与 isDrained 判定，Park 已将元素移出 processing 或递减 inFlight，
// 因此停放项不阻塞 ShutdownWithDrain。drain 期间 Park 放行（消费者可让出 drain），
// Unpark/UnparkAll 则拒绝：避免末次 isDrained 放行后搬回的元素被 closeNow 静默清空（TOCTOU），
// 拒绝使元素滞留停放区、随关停经 clearParked 丢弃计数（簿记闭环）。
type parkingLotQueueImpl struct {
	*queueImpl

	// parked 停车场链：独立于主队列 container，head→tail 即停放 FIFO 序。
	parked *lst.List

	// parkedSet 停车场值集合：仅幂等模式创建，非幂等模式为 nil。
	parkedSet Set

	// discardedParked 关停时丢弃的停放项累计计数。
	discardedParked atomic.Int64
}

// NewParkingLotQueue 创建停车场队列。queueImpl 内嵌 freelist（q.lock 保护）
// 同时服务主队列 container 与停车场链，幂等模式下 Park/Unpark 与 Put/Get/Done
// 协同维护单区域不变量。
func NewParkingLotQueue(config *ParkingLotQueueConfig) ParkingLotQueue {

	config = isParkingLotQueueConfigEffective(config)

	l := lst.New()

	impl := &parkingLotQueueImpl{parked: lst.New()}
	impl.queueImpl = newQueue(&wrapInternalList{List: l}, &config.QueueConfig)

	if config.idempotent {
		impl.parkedSet = config.setCreator()
	}

	return impl
}

// Put 覆写嵌入 queueImpl：幂等模式下增加 parkedSet 检查，非幂等模式直接委托。
// parked 视同已存在（规格决策）：停放期间同值 Put 返回 ErrElementAlreadyExist。
// 检查必须与幂等标记在同一临界区完成，否则与并发 Park 存在 TOCTOU 窗口，
// 同一 value 会同时进入主队列与停车场（双区域违例）。
func (q *parkingLotQueueImpl) Put(value any) error {

	if !q.config.idempotent {
		return q.queueImpl.Put(value)
	}

	if q.IsClosed() || q.draining.Load() {
		return ErrQueueIsClosed
	}

	if value == nil {
		return ErrElementIsNil
	}

	// freelist 由 q.lock 保护，取节点在锁内完成，拒绝路径零节点操作。
	q.lock.Lock()
	// 锁内复查 closed/draining：drain 期间 Park 放行为规格决策，见 Park 注释。
	if q.closed.Load() || q.draining.Load() {
		q.lock.Unlock()
		return ErrQueueIsClosed
	}
	if q.parkedSet.Contains(value) {
		// 停放视同已存在：防止同一 value 在主队列和停车场两个区域同时存在。
		q.lock.Unlock()
		return ErrElementAlreadyExist
	}
	// putMark 合并原语完成 processing 判定 + state 打标/判重的组合簿记，
	// parkedSet 拦截保留在前（独立区域判定必需）。
	switch q.idem.putMark(value) {
	case idemPending:
		// 元素处理中：已打挂起标记，重入队推迟到 Done 时完成。
		q.lock.Unlock()
	case idemDuplicate:
		q.lock.Unlock()
		return ErrElementAlreadyExist
	default: // idemAdded
		last := q.getNodeLocked()
		last.Value = value
		q.list.Push(last)
		q.notifyWaitersLocked()
		q.lock.Unlock()
	}

	q.config.callback.OnPut(value)
	return nil
}

// Park 将处理中元素（已 Get 未 Done）停入停车场，内部完成 Done 等价簿记：
// 幂等模式移出 processing 并清除挂起标记、登记 parkedSet；
// 非幂等模式 best-effort：无簿记校验，drainTracking 启用时递减在途计数。
//
// fast-path 仅检查 closed 不检查 draining——drain 期间 Park 放行（规格决策），
// 消费者可借此让出 drain。锁内复查 closed 防止关停窗口丢失；OnPark 锁外触发。
func (q *parkingLotQueueImpl) Park(value any) error {

	if q.IsClosed() {
		return ErrQueueIsClosed
	}

	if value == nil {
		return ErrElementIsNil
	}

	q.lock.Lock()
	if q.closed.Load() {
		q.lock.Unlock()
		return ErrQueueIsClosed
	}

	if q.config.idempotent {
		if !q.processing.TryRemove(value) {
			q.lock.Unlock()
			return ErrElementNotProcessing
		}
		// 清除挂起标记：parked 期间同值 Put 由 parkedSet 拦截，标记残留会导致重复入队。
		q.state.TryRemove(value)
		q.parkedSet.TryAdd(value)
	} else if q.trackInFlight {
		// 在途计数递减，停放项不阻塞 drain。
		q.decrementInFlight()
	}

	last := q.getNodeLocked()
	last.Value = value
	q.parked.PushBack(last)
	q.lock.Unlock()

	// OnPark 是用户代码，锁外触发。
	q.config.callback.(ParkingLotQueueCallback).OnPark(value)
	return nil
}

// Unpark 将停放元素点名搬回主队列队尾并唤醒阻塞消费者。
// 定位节点为线性扫描（点名操作频次低，链表遍历换取零额外索引）。
// 摘链复用同一节点；幂等模式重建 state 条目后 Push 回主队列。
// 关停后安全 no-op 返回 false；drain 期间拒绝（与 Put 的 drain 拒绝对齐），
// 避免末次 isDrained 放行后搬回的元素被 closeNow 静默清空。
// OnUnpark 锁外触发，拒绝路径不触发。
func (q *parkingLotQueueImpl) Unpark(value any) bool {

	// fast-path：drain 窗口拒绝。
	if q.IsClosed() || q.draining.Load() {
		return false
	}

	q.lock.Lock()

	// 锁内复查 closed/draining：fast-path 读取在锁竞争期间可能已过时，
	// 双检查关闭 drain 放行至 closeNow 的 TOCTOU 窗口。
	if q.closed.Load() || q.draining.Load() {
		q.lock.Unlock()
		return false
	}

	if q.config.idempotent && !q.parkedSet.TryRemove(value) {
		q.lock.Unlock()
		return false
	}

	// 线性扫描停放链定位首个匹配节点。
	var target *lst.Node
	q.parked.Range(func(node *lst.Node) bool {
		if matchTimerValue(node.Value, value) {
			target = node
			return false
		}
		return true
	})
	if target == nil {
		// 幂等模式下 parkedSet 命中而链扫描未命中不可达（两者恒在同一临界区同步增删）；
		// 此分支仅覆盖非幂等未命中。
		q.lock.Unlock()
		return false
	}

	// 摘链复用同一节点，直接搬回主队列队尾。
	q.parked.Remove(target)
	if q.config.idempotent {
		q.state.TryAdd(value)
	}
	q.list.Push(target)
	q.notifyWaitersLocked()

	q.lock.Unlock()

	// OnUnpark 是用户代码，锁外触发。
	q.config.callback.(ParkingLotQueueCallback).OnUnpark(value)
	return true
}

// UnparkAll 按停放 FIFO 序将全部停放元素搬回主队列队尾，返回实际搬回数量。
// 锁内整链搬运并收集 value 列表，解锁后逐元素触发 OnUnpark。
// 关停后安全 no-op 返回 0；drain 期间拒绝（理由同 Unpark），元素滞留停放区随关停丢弃计数。
func (q *parkingLotQueueImpl) UnparkAll() int {

	// fast-path：drain 窗口拒绝。
	if q.IsClosed() || q.draining.Load() {
		return 0
	}

	q.lock.Lock()

	// 锁内复查 closed/draining：双检查关闭 drain 窗口。
	if q.closed.Load() || q.draining.Load() {
		q.lock.Unlock()
		return 0
	}

	count := int(q.parked.Len())
	if count == 0 {
		q.lock.Unlock()
		return 0
	}

	values := make([]any, 0, count)
	for q.parked.Len() > 0 {
		// 按停放 FIFO 序搬回主队列队尾。
		node := q.parked.PopFront()
		values = append(values, node.Value)
		if q.config.idempotent {
			q.state.TryAdd(node.Value)
		}
		q.list.Push(node)
	}
	if q.config.idempotent {
		q.parkedSet.Cleanup()
	}
	q.notifyWaitersLocked()

	q.lock.Unlock()

	// OnUnpark 逐元素锁外触发。
	cb := q.config.callback.(ParkingLotQueueCallback)
	for _, value := range values {
		cb.OnUnpark(value)
	}
	return len(values)
}

// LenParked 返回停车场当前停放元素数量。
func (q *parkingLotQueueImpl) LenParked() int {

	q.lock.Lock()
	count := int(q.parked.Len())
	q.lock.Unlock()
	return count
}

// Parked 返回停车场元素的停放序快照副本，副本可安全修改。
func (q *parkingLotQueueImpl) Parked() []any {

	q.lock.Lock()
	items := q.parked.Slice()
	q.lock.Unlock()
	return items
}

// DiscardedParked 返回关停时丢弃的停放项累计计数，原子读取，并发安全。
func (q *parkingLotQueueImpl) DiscardedParked() int64 {
	return q.discardedParked.Load()
}

// Shutdown 立即关停并清空停车场。先委托嵌入 queueImpl 完成 closeNow
// （closeNow 仅清理 container 区域，停车场须由本覆写兜底），再持锁清空停放链。
func (q *parkingLotQueueImpl) Shutdown() {
	q.queueImpl.Shutdown()

	q.clearParked()
}

// ShutdownWithDrain 优雅关停：委托嵌入 queueImpl 等待 drain 完成后关闭
// （停放项不参与判定），再清空停车场并计数丢弃项。
func (q *parkingLotQueueImpl) ShutdownWithDrain(ctx context.Context) error {
	err := q.queueImpl.ShutdownWithDrain(ctx)

	q.clearParked()

	return err
}

// clearParked 关停后清空停车场：锁内清链/清集合，节点直接丢弃交 GC 不回收
// （closed 已置位、Park 被拒绝，停放节点永不再复用），丢弃数计入 discardedParked。
// 重复调用为安全 no-op。
func (q *parkingLotQueueImpl) clearParked() {

	q.lock.Lock()
	count := q.parked.Len()
	q.parked.Cleanup()
	if q.config.idempotent {
		q.parkedSet.Cleanup()
	}
	q.lock.Unlock()

	q.discardedParked.Add(count)
}

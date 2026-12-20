package workqueue

import (
	"context"
	"encoding/binary"
	"sync"
	"sync/atomic"
	"time"
)

// leasedItem 租约表中的单条记录：元素值与租约到期时间。
type leasedItem struct {
	value    any
	deadline time.Time
}

// LeaseInfo 是单个在租租约的只读快照。
type LeaseInfo struct {
	// LeaseID 为租约唯一标识（不透明令牌：仅保证唯一、非空、可作 map key，
	// 调用方不得解析或依赖其内部格式）。
	LeaseID string

	// Value 为租约持有的元素。
	Value any

	// Deadline 为租约到期时间，到期后由 reaper 回收重入队。
	Deadline time.Time
}

// leasedQueueImpl 租约队列：GetWithLease 弹出元素并登记租约，
// 消费方通过 Ack 确认或 Nack 重入队；过期租约由 reaper 自动回收，
// 实现 at-least-once 交付。
type leasedQueueImpl struct {
	Queue
	config *LeasedQueueConfig

	lock    sync.Mutex
	leases  map[string]leasedItem
	leaseID atomic.Uint64

	closed chan struct{}
	once   sync.Once
	wg     sync.WaitGroup

	// draining drain 开始时置位，拒绝新的用户 Put；
	// Nack/reaper 的归还路径不受影响。
	draining atomic.Bool

	// inTransit 直通内层 Put 的在途操作数（用户 Put / Nack / reaper 归还），
	// 参与 drain 判定：removeLease 认领租约后、元素入队前的过渡区间既不在
	// 租约表也不在队列，untracked 模式无内层簿记兜底，drainedForShutdown
	// 必须感知在途入队，防止末次判定从间隙放行导致入队成功后被 closeNow
	// 静默丢弃（镜像 timerQueueImpl/delayingQueueImpl 的 inTransit 先例）。
	inTransit atomic.Int64

	// discardedLeased 关停时丢弃的在租租约累计计数
	// （暴露方式镜像 delayingQueueImpl.DiscardedDelayed：impl 方法、非接口成员）。
	discardedLeased atomic.Int64
}

// NewLeasedQueue 创建租约队列。
func NewLeasedQueue(config *LeasedQueueConfig) LeasedQueue {
	config = isLeasedQueueConfigEffective(config)

	q := &leasedQueueImpl{
		Queue:  NewQueue(&config.QueueConfig),
		config: config,
		leases: make(map[string]leasedItem),
		closed: make(chan struct{}),
	}

	q.wg.Add(1)
	go q.requeueExpiredLeases()

	return q
}

// nextLeaseID 生成不透明租约 ID：单调递增序号按 8 字节大端序二进制编码为
// string——免除法转换（base-36 的 strconv 路径含硬件除法，profile 热点）、
// 单次分配（含 string 转换，缓冲区不逃逸）、字典序与序号一致。调用方仅应
// 将其作为不透明令牌使用（唯一、非空、可作 map key），不得解析内部格式。
func (q *leasedQueueImpl) nextLeaseID() string {
	var raw [8]byte
	binary.BigEndian.PutUint64(raw[:], q.leaseID.Add(1))
	return string(raw[:])
}

// GetWithLease 弹出元素并登记租约，返回值与租约 ID。
// timeout<=0 时回退到 config.leaseDuration；pop 在锁外完成，
// 租约登记持锁，避免回调重入死锁。
func (q *leasedQueueImpl) GetWithLease(timeout time.Duration) (value any, leaseID string, err error) {
	if timeout <= 0 {
		timeout = q.config.leaseDuration
	}
	if timeout <= 0 {
		return nil, "", ErrInvalidLeaseDuration
	}

	value, err = q.Queue.Get()
	if err != nil {
		return nil, "", err
	}

	leaseID = q.nextLeaseID()
	deadline := time.Now().Add(timeout)

	q.lock.Lock()

	if q.leases == nil {
		// 关停已清理租约表，元素随关停丢弃。
		q.lock.Unlock()
		return nil, "", ErrQueueIsClosed
	}

	q.leases[leaseID] = leasedItem{
		value:    value,
		deadline: deadline,
	}
	q.lock.Unlock()

	return value, leaseID, nil
}

// GetWithLeaseWithContext 是 GetWithLease 的阻塞变体：支持 ctx 取消，
// 语义与 GetWithLease 一致。
func (q *leasedQueueImpl) GetWithLeaseWithContext(ctx context.Context, timeout time.Duration) (value any, leaseID string, err error) {
	if timeout <= 0 {
		timeout = q.config.leaseDuration
	}
	if timeout <= 0 {
		return nil, "", ErrInvalidLeaseDuration
	}

	value, err = q.Queue.(BlockingGetQueue).GetWithContext(ctx)
	if err != nil {
		return nil, "", err
	}

	leaseID = q.nextLeaseID()
	deadline := time.Now().Add(timeout)

	q.lock.Lock()

	if q.leases == nil {
		q.lock.Unlock()
		return nil, "", ErrQueueIsClosed
	}

	q.leases[leaseID] = leasedItem{
		value:    value,
		deadline: deadline,
	}
	q.lock.Unlock()

	return value, leaseID, nil
}

// Ack 确认租约：移除租约记录并调用 Done 释放处理中追踪。租约不存在时返回 ErrLeaseNotFound。
func (q *leasedQueueImpl) Ack(leaseID string) error {
	item, ok := q.removeLease(leaseID)
	if !ok {
		return ErrLeaseNotFound
	}

	q.Queue.Done(item.value)
	return nil
}

// Nack 否定确认：移除租约、元素重入队并触发 OnNack。
// claim-first 语义：先移除租约再入队，避免与 reaper 竞态导致重复入队。
// 入队失败时租约按原 deadline 恢复，元素不丢失。
// 归还全程计 inTransit 占位：removeLease 认领后、元素入队前的过渡区间
// 既不在租约表也不在队列（untracked 模式无内层簿记兜底），
// drainedForShutdown 必须感知在途归还，防止末次判定从间隙放行后
// Nack 静默成功的元素被 closeNow 丢弃。
func (q *leasedQueueImpl) Nack(leaseID string, reason error) error {
	q.inTransit.Add(1)

	item, ok := q.removeLease(leaseID)
	if !ok {
		q.inTransit.Add(-1)
		return ErrLeaseNotFound
	}

	if err := q.Queue.Put(item.value); err != nil {
		q.restoreLease(leaseID, item)
		q.inTransit.Add(-1)
		return err
	}

	q.Queue.Done(item.value)
	q.inTransit.Add(-1)
	q.config.callback.OnNack(item.value, reason)
	return nil
}

// ExtendLease 续租：将指定租约的到期时间重置为当前时间 + timeout。
// timeout<=0 返回 ErrInvalidLeaseDuration；租约不存在返回 ErrLeaseNotFound。
func (q *leasedQueueImpl) ExtendLease(leaseID string, timeout time.Duration) error {
	if timeout <= 0 {
		return ErrInvalidLeaseDuration
	}

	q.lock.Lock()
	item, ok := q.leases[leaseID]
	if ok {
		item.deadline = time.Now().Add(timeout)
		q.leases[leaseID] = item
	}
	q.lock.Unlock()

	if !ok {
		return ErrLeaseNotFound
	}

	return nil
}

// LeaseInfos 返回当前全部在租租约的只读快照，调用方可安全遍历。
func (q *leasedQueueImpl) LeaseInfos() []LeaseInfo {
	q.lock.Lock()

	infos := make([]LeaseInfo, 0, len(q.leases))
	for id, item := range q.leases {
		infos = append(infos, LeaseInfo{
			LeaseID:  id,
			Value:    item.value,
			Deadline: item.deadline,
		})
	}

	q.lock.Unlock()

	return infos
}

func (q *leasedQueueImpl) Shutdown() {
	q.once.Do(q.closeNow)

	q.Queue.Shutdown()
}

// ShutdownWithDrain 优雅关停：置位 draining 拒绝新入队，等待内层队列
// drained ∧ leases 清空；超时或取消时强制关闭并返回 ctx.Err()。
func (q *leasedQueueImpl) ShutdownWithDrain(ctx context.Context) error {

	if q.IsClosed() {
		return nil
	}

	q.draining.Store(true)

	inner := q.Queue.(*queueImpl)

	err := waitForDrain(ctx, inner.IsClosed, func() bool {
		return q.drainedForShutdown(inner)
	})

	// 与 Shutdown 一致的关闭顺序。
	q.once.Do(q.closeNow)
	q.Queue.Shutdown()

	return err
}

// drainedForShutdown 判定 drain 完成：无在途入队 ∧ 无在租项 ∧ 内层队列已 drained。
// 持锁跨越内层判定，避免 TOCTOU；内层簿记覆盖过渡窗口。
// inTransit 覆盖直通 Put/Nack/reaper 归还的"已出租约表、未入内层队列"
// 过渡区间（untracked 模式无内层簿记兜底）。
func (q *leasedQueueImpl) drainedForShutdown(inner *queueImpl) bool {

	q.lock.Lock()
	defer q.lock.Unlock()

	if q.inTransit.Load() != 0 {
		return false
	}

	if len(q.leases) != 0 {
		return false
	}

	return inner.isDrained()
}

// IsDraining 返回是否处于排空阶段。三态语义见 DrainingQueue 接口。
func (q *leasedQueueImpl) IsDraining() bool {
	return q.draining.Load()
}

// DiscardedLeased 返回关停时丢弃的在租租约累计计数。原子读取，并发安全
// （暴露方式镜像 delayingQueueImpl.DiscardedDelayed：impl 方法、
// 非 LeasedQueue 接口成员）。
func (q *leasedQueueImpl) DiscardedLeased() int64 {
	return q.discardedLeased.Load()
}

// Put 覆写嵌入 Queue：drain 期间拒绝新用户入队。
// 直通入队计 inTransit 占位并在增计数后复查 IsClosed/draining（复查条件
// 对齐 timerQueueImpl/delayingQueueImpl 的 putDirect 先例）：增计数保证
// drainedForShutdown 感知在途入队（末次判定不会从"锁外检查通过后停摆"
// 的间隙放行），复查拒绝线性化序在 drain 置位之后的入队，共同关闭
// "偷渡入内层后被 closeNow 静默丢弃"的 TOCTOU 窗口（协议镜像
// timerQueueImpl.putDirect）。不能改为置位内层 draining——Nack/reaper
// 归还路径依赖 drain 期间 inner.Put 成功（被拒会使租约永不清空、drain 悬挂）。
func (q *leasedQueueImpl) Put(value any) error {

	if q.draining.Load() {
		return ErrQueueIsClosed
	}

	q.inTransit.Add(1)
	if q.IsClosed() || q.draining.Load() {
		q.inTransit.Add(-1)
		return ErrQueueIsClosed
	}

	err := q.Queue.Put(value)
	q.inTransit.Add(-1)
	return err
}

// closeNow 停止 reaper 并清空 leases：残留在租租约随关停丢弃并计入
// discardedLeased（簿记闭环，镜像 delayingQueueImpl 丢弃计数先例）。
func (q *leasedQueueImpl) closeNow() {
	close(q.closed)
	q.wg.Wait()

	q.lock.Lock()
	q.discardedLeased.Add(int64(len(q.leases)))
	q.leases = nil
	q.lock.Unlock()
}

// restoreLease 按原样恢复租约：claim 后入队失败或陈旧化复查路径均经此恢复。
// leases 已被 closeNow 清 nil 时随关停丢弃并计入 discardedLeased——
// closeNow 只统计仍在表内的租约，本路径的租约在 closeNow 前已被 claim 出表，
// 两处经同一把锁互斥，不会重复计数（簿记闭环，绝不静默丢失）。
func (q *leasedQueueImpl) restoreLease(leaseID string, item leasedItem) {
	q.lock.Lock()
	if q.leases != nil {
		q.leases[leaseID] = item
	} else {
		q.discardedLeased.Add(1)
	}
	q.lock.Unlock()
}

// removeLease 移除指定租约并返回其完整记录（供失败/陈旧化路径原样恢复）：
// 空 ID 或未命中返回 ok=false。
func (q *leasedQueueImpl) removeLease(leaseID string) (item leasedItem, ok bool) {
	if leaseID == "" {
		return leasedItem{}, false
	}

	q.lock.Lock()
	item, ok = q.leases[leaseID]
	if ok {
		delete(q.leases, leaseID)
	}
	q.lock.Unlock()

	if !ok {
		return leasedItem{}, false
	}
	return item, true
}

// requeueExpiredLeases reaper 协程：按 scanInterval 周期扫描过期租约，
// 将过期元素重新入队并释放租约，实现 at-least-once 交付保障。
// 入队失败时租约按原 deadline 重新登记，下次扫描再试（见 requeueCollected）。
func (q *leasedQueueImpl) requeueExpiredLeases() {
	ticker := time.NewTicker(q.config.scanInterval)
	defer func() {
		ticker.Stop()
		q.wg.Done()
	}()

	var expiredBuf []expiredLease

	for {
		select {
		case <-q.closed:
			return
		case <-ticker.C:
			now := time.Now()
			expired := q.collectExpired(now, expiredBuf[:0])
			q.requeueCollected(expired)
			expiredBuf = expired
		}
	}
}

// requeueCollected 处理过期租约：claim-first 移除后做陈旧化复查，
// deadline 已变（被续期）则恢复跳过，否则入队；失败时恢复待下轮重试。
// 归还全程计 inTransit 占位，理由镜像 Nack。
func (q *leasedQueueImpl) requeueCollected(expired []expiredLease) {
	for _, e := range expired {
		q.inTransit.Add(1)

		item, ok := q.removeLease(e.id)
		if !ok {
			q.inTransit.Add(-1)
			continue
		}
		// 陈旧化复查：deadline 已变说明被续期，恢复并跳过。
		if !item.deadline.Equal(e.deadline) {
			q.restoreLease(e.id, item)
			q.inTransit.Add(-1)
			continue
		}
		if err := q.Queue.Put(item.value); err != nil {
			q.restoreLease(e.id, item)
			q.inTransit.Add(-1)
			continue
		}
		q.Queue.Done(item.value)
		q.inTransit.Add(-1)
	}
}

// expiredLease 过期租约的中间表示，deadline 作为陈旧化复查基准。
type expiredLease struct {
	id       string
	deadline time.Time
}

// collectExpired 收集过期租约条目（不移除），buf 为复用缓冲区。
func (q *leasedQueueImpl) collectExpired(now time.Time, buf []expiredLease) []expiredLease {
	q.lock.Lock()
	for id, item := range q.leases {
		if !item.deadline.After(now) {
			buf = append(buf, expiredLease{id: id, deadline: item.deadline})
		}
	}
	q.lock.Unlock()
	return buf
}

package workqueue

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
)

// boundedBlockingQueueImpl 有界阻塞队列，基于双 channel 信号量：
// slots 控制可用槽位，items 控制已入队信号，closed 广播关停事件。
type boundedBlockingQueueImpl struct {
	Queue
	config *BoundedBlockingQueueConfig

	slots chan struct{}
	items chan struct{}

	closed chan struct{}
	once   sync.Once

	// draining drain 开始时置位，拒绝新的 Put/PutWithContext。
	draining atomic.Bool
}

// NewBoundedBlockingQueue 创建有界阻塞队列。
//
// 不支持 WithValueIdempotent：幂等标记与 Done 重入队会破坏双 channel 信号
// 与元素的 1:1 配对，导致 Get 永久阻塞。构造期 fail-fast 拒绝该组合；
// 幂等语义请使用 Queue/LIFOQueue/DoubleEndedQueue/FairQueue/ParkingLotQueue/
// RetryQueue/LeasedQueue/DeadLetterQueue/TimerQueue。
func NewBoundedBlockingQueue(config *BoundedBlockingQueueConfig) BoundedBlockingQueue {
	config = isBoundedBlockingQueueConfigEffective(config)

	if config.idempotent {
		panic("workqueue: BoundedBlockingQueue does not support WithValueIdempotent: " +
			"idempotent pending-marker and Done-requeue break the 1:1 pairing " +
			"between items tokens and inner elements, hanging Get forever; " +
			"use Queue, LIFOQueue, DoubleEndedQueue, FairQueue, ParkingLotQueue, " +
			"RetryQueue, LeasedQueue, DeadLetterQueue or TimerQueue for idempotent semantics")
	}

	capacity := config.capacity
	if capacity <= 0 {
		capacity = 1024
		config.capacity = capacity
	}

	q := &boundedBlockingQueueImpl{
		Queue:  NewQueue(&config.QueueConfig),
		config: config,
		slots:  make(chan struct{}, capacity),
		items:  make(chan struct{}, capacity),
		closed: make(chan struct{}),
	}

	for i := 0; i < capacity; i++ {
		q.slots <- struct{}{}
	}

	return q
}

// Cap 返回队列容量上限。
func (q *boundedBlockingQueueImpl) Cap() int {
	return q.config.capacity
}

// Put 阻塞式入队：获取槽位后投入内层队列并发送 items 信号。
// 队列满时阻塞，关闭或 drain 中返回 ErrQueueIsClosed。
func (q *boundedBlockingQueueImpl) Put(value any) error {
	if q.IsClosed() || q.draining.Load() {
		return ErrQueueIsClosed
	}
	if value == nil {
		return ErrElementIsNil
	}

	// 快速通道：非阻塞取槽位，命中直达获取后复查；
	// miss（队列满或信号已被 closeNow 排空）落回原阻塞 select（仍含 closed case）。
	if !q.acquireSlotFast() {
		select {
		case <-q.closed:
			return ErrQueueIsClosed
		case <-q.slots:
		}
	}

	// 获取槽位后复查：等待期间的 drain/Shutdown 不得再接收新元素。
	if q.draining.Load() || q.IsClosed() {
		q.releaseSlot()
		return ErrQueueIsClosed
	}

	err := q.Queue.Put(value)
	if err != nil {
		q.releaseSlot()
		return err
	}

	q.items <- struct{}{}
	return nil
}

// Get 阻塞式出队：获取 items 信号后取出元素并归还槽位。
// 队列空时阻塞，关闭时返回 ErrQueueIsClosed。
func (q *boundedBlockingQueueImpl) Get() (value any, err error) {
	if q.IsClosed() {
		return nil, ErrQueueIsClosed
	}

	// 快速通道：非阻塞取 items 信号，命中直接出队；
	// miss 落回阻塞 select（仍含 closed case，不丢关停唤醒）。
	if !q.acquireItemFast() {
		select {
		case <-q.closed:
			return nil, ErrQueueIsClosed
		case <-q.items:
		}
	}

	value, err = q.Queue.Get()
	if err != nil {
		q.releaseSlot()
		// 对齐为 ErrQueueIsClosed：保证阻塞消费入口永不返回 ErrQueueIsEmpty。
		if errors.Is(err, ErrQueueIsEmpty) {
			return nil, ErrQueueIsClosed
		}
		return nil, err
	}

	q.releaseSlot()
	return value, nil
}

// PutWithContext 是 Put 的上下文变体：支持 ctx 取消，语义与 Put 一致。
func (q *boundedBlockingQueueImpl) PutWithContext(ctx context.Context, value any) error {
	if q.IsClosed() || q.draining.Load() {
		return ErrQueueIsClosed
	}
	if value == nil {
		return ErrElementIsNil
	}

	// 快速通道：先非阻塞判定 ctx 取消（未取消时 Done() 为 nil 或未就绪 channel，
	// default 零成本命中），再尝试非阻塞取槽位；miss 落回原三路阻塞 select。
	// 已取消的 ctx 确定性返回 ctx.Err()——原三路 select 在 ctx.Done 与 slots
	// 同时就绪时本就随机二选一，此处仅将合法结果之一确定化，优先响应取消。
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	if !q.acquireSlotFast() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-q.closed:
			return ErrQueueIsClosed
		case <-q.slots:
		}
	}

	if q.draining.Load() || q.IsClosed() {
		q.releaseSlot()
		return ErrQueueIsClosed
	}

	err := q.Queue.Put(value)
	if err != nil {
		q.releaseSlot()
		return err
	}

	q.items <- struct{}{}
	return nil
}

// GetWithContext 是 Get 的上下文变体：支持 ctx 取消，语义与 Get 一致。
func (q *boundedBlockingQueueImpl) GetWithContext(ctx context.Context) (any, error) {
	if q.IsClosed() {
		return nil, ErrQueueIsClosed
	}

	// 快速通道：先非阻塞判定 ctx 取消，再尝试非阻塞取 items 信号；
	// miss 落回原三路阻塞 select。ctx 取消优先语义与 PutWithContext 一致。
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	if !q.acquireItemFast() {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-q.closed:
			return nil, ErrQueueIsClosed
		case <-q.items:
		}
	}

	value, err := q.Queue.Get()
	if err != nil {
		q.releaseSlot()
		if errors.Is(err, ErrQueueIsEmpty) {
			return nil, ErrQueueIsClosed
		}
		return nil, err
	}

	q.releaseSlot()
	return value, nil
}

func (q *boundedBlockingQueueImpl) Shutdown() {
	q.closeNow()
}

// ShutdownWithDrain 优雅关停：置位 draining 拒绝新入队，等待内层队列 drained；
// 超时或取消时强制关闭并返回 ctx.Err()。
func (q *boundedBlockingQueueImpl) ShutdownWithDrain(ctx context.Context) error {

	if q.IsClosed() {
		return nil
	}

	q.draining.Store(true)

	inner := q.Queue.(*queueImpl)
	// 置位内层 draining：获取槽位后的复查（Put/PutWithContext）与委托的
	// inner.Put 非同一原子段，复查通过后 inner.Put 仍可能停摆，在 drain
	// 放行至 closeNow 的窗口内偷渡入内层被静默丢弃。内层 draining 与末次
	// isDrained 经同一把内层锁串行化，inner.Put 的锁内复查彻底关闭该窗口
	// （内层修复自动覆盖委托路径，Put 侧无需追加检查）。本队列无归还/搬运
	// 路径依赖 drain 期间 inner.Put 成功，置位内层 draining 无副作用。
	inner.draining.Store(true)

	err := waitForDrain(ctx, inner.IsClosed, inner.isDrained)

	q.closeNow()

	return err
}

// IsDraining 返回是否处于排空阶段。三态语义见 DrainingQueue 接口。
func (q *boundedBlockingQueueImpl) IsDraining() bool {
	return q.draining.Load()
}

func (q *boundedBlockingQueueImpl) closeNow() {
	q.once.Do(func() { close(q.closed) })
	q.Queue.Shutdown()

	// 排空 items 和 slots channel，释放残留信号。
	for {
		select {
		case <-q.items:
		default:
			goto drainSlots
		}
	}

drainSlots:
	for {
		select {
		case <-q.slots:
		default:
			return
		}
	}
}

// acquireSlotFast 非阻塞尝试获取一个槽位令牌（Put/PutWithContext 快速通道）。
// 单 case select+default 编译为 selectnbs，跳过多路 selectgo 的 sellock
// 加锁与轮询开销（热路径优化点）。
//
// 竞态安全性（与 closeNow 并发时 hit/miss 均闭环）：
//   - closed 已关闭但 closeNow 尚未排空 slots 时命中残留令牌：获取槽位后的
//     draining/IsClosed 复查会拒绝入队并经 releaseSlot 配平令牌，与慢路径
//     select 随机选中 slots case 的行为一致，无令牌泄漏；
//   - closeNow 已排空 slots：必然 miss，调用方落回的阻塞 select 含 closed
//     case 且此时 closed 已就绪，立即命中关停分支，不丢关停唤醒。
func (q *boundedBlockingQueueImpl) acquireSlotFast() bool {
	select {
	case <-q.slots:
		return true
	default:
		return false
	}
}

// acquireItemFast 非阻塞尝试获取一个 items 信号（Get/GetWithContext 快速通道）。
// 编译路径与竞态论证同 acquireSlotFast：
//   - 关停竞态窗口内命中残留令牌时，内层队列可能已排空，Queue.Get 的错误
//     经既有对齐路径处理（releaseSlot 归还槽位 + ErrQueueIsEmpty 对齐为
//     ErrQueueIsClosed），与慢路径 select 随机选中 items case 的行为一致；
//   - closeNow 已排空 items：必然 miss，落回的阻塞 select 含 closed case，
//     立即命中关停分支，不丢唤醒。
func (q *boundedBlockingQueueImpl) acquireItemFast() bool {
	select {
	case <-q.items:
		return true
	default:
		return false
	}
}

func (q *boundedBlockingQueueImpl) releaseSlot() {
	select {
	case q.slots <- struct{}{}:
	default:
	}
}

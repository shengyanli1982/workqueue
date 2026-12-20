package workqueue

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// batchingQueueImpl 批处理队列实现：嵌入 Queue 接口（组合优先，先例为
// boundedBlockingQueueImpl），内层基础队列承载批元素——整批 []any 作为
// 单个元素入队。内部自持 timer goroutine 但对外不暴露延迟调度能力
// （嵌 Queue 系先例为 TimerQueue）。
//
// 锁纪律（锁序铁律：pendingLock→内层锁，单向）：
//   - flushPendingLocked 持 pendingLock 调内层 Put，保证批投递序=成批序；
//     严禁任何内层持锁路径反向取 pendingLock（外层回调一律锁外触发，
//     内层回调恒为基础 Nop——接线偏差见 WithCallback 注释，NewBatchingQueue
//     构造期 fail-fast 拒绝非 Nop 内层回调，持锁成批路径内因此无用户代码）；
//   - Len 两段式取锁不嵌套（镜像 delayingQueueImpl.Len）；
//   - timer goroutine 的 flush 路径与 Put/Flush 共用同一 flushPendingLocked
//     辅助（Locked 后缀约定：调用方须已持有 pendingLock）；
//   - OnPut/OnBatch/OnDiscard/OnGet/OnDone 一律锁外触发（用户代码）。
//
// Values/Range/InFlight/IsClosed 等其余方法由嵌入 Queue 委托提升，
// 值域为批（[]any）。
type batchingQueueImpl struct {
	Queue
	config *BatchingQueueConfig

	// pending 待批缓冲（FIFO append 序），pendingLock 保护。
	pending     []any
	pendingLock sync.Mutex

	// timer goroutine 三件套（镜像 timer_queue.go）：closed 退出信号、
	// wake 容量 1 折叠唤醒、once+wg 保证 goroutine 恰好一次退出并被等待。
	closed chan struct{}
	wake   chan struct{}
	once   sync.Once
	wg     sync.WaitGroup

	// draining drain 开始时置位，拒绝新 Put（先例镜像 delayingQueueImpl）。
	draining atomic.Bool
	// discardedPending 关停时丢弃的待批元素累计计数（先例镜像 discardedDelayed）。
	discardedPending atomic.Int64
}

// NewBatchingQueue 创建批处理队列并启动 timer goroutine。
//
// 不支持 WithValueIdempotent：投递内层的批值为 []any（切片不可比较），
// 幂等集合对其 state.TryAdd 将在哈希时触发 runtime panic（hash of
// unhashable type）。构造期 fail-fast 拒绝；幂等语义请使用
// Queue/LIFOQueue/DoubleEndedQueue/FairQueue/ParkingLotQueue/RetryQueue/
// LeasedQueue/DeadLetterQueue/TimerQueue。
//
// 不支持经内嵌 QueueConfig.WithCallback 配置内层回调：内层回调必须保持
// 基础 Nop（接线偏差见 BatchingQueueConfig.WithCallback 注释）。size 触发的
// 成批路径在 pendingLock 临界区内调内层 Put，非 Nop 内层回调会在持锁期间
// 触发用户代码，回调重入取 pendingLock 时构成 sync.Mutex 不可重入死锁。
// 构造期 fail-fast 拒绝（显式设置基础 Nop 实例合法，行为等价默认接线）；
// 批处理事件请使用 BatchingQueueConfig.WithCallback。
func NewBatchingQueue(config *BatchingQueueConfig) BatchingQueue {
	config = isBatchingQueueConfigEffective(config)

	if config.idempotent {
		panic("workqueue: BatchingQueue does not support WithValueIdempotent: " +
			"the value delivered into the inner queue is a []any batch which is not comparable, " +
			"the idempotent state set's TryAdd on it triggers a runtime panic (hash of unhashable type); " +
			"use Queue, LIFOQueue, DoubleEndedQueue, FairQueue, ParkingLotQueue, " +
			"RetryQueue, LeasedQueue, DeadLetterQueue or TimerQueue for idempotent semantics")
	}

	// 内层回调接线防御（P2-CORR-1）：经内嵌 QueueConfig.WithCallback（公开
	// API 路径）设置的非基础 Nop 回调会在持 pendingLock 的成批路径内触发
	// 用户代码，回调重入取 pendingLock 构成确定性死锁，构造期拒绝。
	if _, isBaseNop := config.QueueConfig.callback.(*queueCallbackImpl); !isBaseNop {
		panic("workqueue: BatchingQueue does not allow configuring the embedded QueueConfig callback: " +
			"the inner queue callback must stay the base Nop implementation; " +
			"a non-Nop inner callback fires during batch delivery while the outer pendingLock is still held " +
			"(lock order pendingLock -> inner lock is one-way), so any call back into Put/Flush/Len/PendingLen " +
			"deadlocks on the non-reentrant mutex; " +
			"use BatchingQueueConfig.WithCallback to receive batching events")
	}

	q := &batchingQueueImpl{
		Queue:   NewQueue(&config.QueueConfig),
		config:  config,
		pending: make([]any, 0, config.batchSize),
		wake:    make(chan struct{}, 1),
		closed:  make(chan struct{}),
	}

	q.wg.Add(1)
	go q.timer()

	return q
}

// Put 将元素送入待批缓冲：首元素进入空缓冲时通知 timer goroutine 开启批窗口；
// len 达到 batchSize 时锁内同步成批（trigger="size"）。fast-path 预判 +
// 锁内复查 closed/draining 防止关停窗口丢失（锁纪律镜像 queueImpl.Put）。
// size 触发的内层 Put 在 pendingLock 内执行——锁序 pendingLock→内层锁单向，
// 保证批投递序=成批序。OnPut 逐元素锁外触发；成批成功后 OnBatch 锁外补发。
func (q *batchingQueueImpl) Put(value any) error {

	if q.isShutdown() || q.draining.Load() {
		return ErrQueueIsClosed
	}

	if value == nil {
		return ErrElementIsNil
	}

	var batch []any
	var batched bool

	q.pendingLock.Lock()
	// 锁内复查：关停/drain 开始后不得再缓冲（镜像 queueImpl.Put 锁内复查）。
	if q.isShutdown() || q.draining.Load() {
		q.pendingLock.Unlock()
		return ErrQueueIsClosed
	}

	q.pending = append(q.pending, value)
	if len(q.pending) == 1 {
		// 首元素进空缓冲：通知 timer goroutine 开启批窗口（容量 1 折叠唤醒）。
		q.notifyWake()
	}
	if len(q.pending) >= q.config.batchSize {
		// size 触发：锁内同步成批（内层 Put 在 pendingLock 内，锁序单向）。
		batch, batched = q.flushPendingLocked()
	}
	q.pendingLock.Unlock()

	// 回调是用户代码，一律锁外触发：先 OnPut（元素受理），后成批事件。
	q.config.callback.OnPut(value)
	q.fireFlushCallbacks(batch, batched, "size")
	return nil
}

// Flush 手动触发成批：将 pending 缓冲整体作为一批投递内层（trigger="flush"）。
// pending 为空返回 false，重复调用幂等安全。OnBatch 锁外触发。
func (q *batchingQueueImpl) Flush() bool {
	return q.flush("flush")
}

// flush 触发成批并锁外回调，返回是否成功投递批。timer goroutine（timeout）
// 与 Flush（manual）共用；Put 的 size 触发与 ShutdownWithDrain 的强制成批
// 在已持有 pendingLock 的路径上直接调 flushPendingLocked（防锁重入）。
func (q *batchingQueueImpl) flush(trigger string) bool {
	q.pendingLock.Lock()
	batch, batched := q.flushPendingLocked()
	q.pendingLock.Unlock()

	q.fireFlushCallbacks(batch, batched, trigger)
	return batched
}

// flushPendingLocked 将当前 pending 缓冲整体作为一批投递内层队列，
// 调用方须持有 pendingLock。pending 空返回 (nil, false)；swap 摘批
// （pending 置新切片）后在锁内调内层 Put——锁序 pendingLock→内层锁单向，
// 保证批投递序=成批序。摘出的 batch 与投递内层的批为同一切片实例
// （共享底层数组，无防御性拷贝），OnBatch 回调与消费侧 Get 返回的批
// 引用同一数组，只读契约见 BatchingQueueCallback.OnBatch。
// 内层 Put 失败（防御路径：关停窗口竞态下内层已关）
// 时批走丢弃路径：计入 discardedPending 并返回 (batch, false)，
// 由调用方锁外触发 OnDiscard。trigger 由调用方在锁外回调时携带。
func (q *batchingQueueImpl) flushPendingLocked() (batch []any, batched bool) {
	if len(q.pending) == 0 {
		return nil, false
	}

	batch = q.pending
	q.pending = make([]any, 0, q.config.batchSize) // swap 摘批：pending 置新切片

	if err := q.Queue.Put(batch); err != nil {
		// 防御路径：内层已关（关停顺序推理下不可达，见 Shutdown 注释），
		// 批计入丢弃计数，OnDiscard 由调用方锁外触发。
		q.discardedPending.Add(int64(len(batch)))
		return batch, false
	}
	return batch, true
}

// fireFlushCallbacks 按 flushPendingLocked 结果锁外触发成批回调：
// batched=true → OnBatch(batch, trigger)；batch 非 nil 但未投递（防御
// 丢弃路径）→ OnDiscard(batch)。OnBatch 收到的 batch 即已投递内层的
// 同一切片实例（共享底层数组），回调内禁止修改（契约见接口注释）。
func (q *batchingQueueImpl) fireFlushCallbacks(batch []any, batched bool, trigger string) {
	if batched {
		q.config.callback.OnBatch(batch, trigger)
	} else if batch != nil {
		q.config.callback.OnDiscard(batch)
	}
}

// Get 非阻塞弹出队首批（值域为 []any）：委托内层，成功路径锁外触发外层
// OnGet（回调接线偏差的补位：内层回调恒为 Nop，消费侧事件由外层覆写补发）。
func (q *batchingQueueImpl) Get() (any, error) {
	value, err := q.Queue.Get()
	if err != nil {
		return nil, err
	}

	q.config.callback.OnGet(value)
	return value, nil
}

// GetWithContext 阻塞直到批就绪、ctx 完成或队列关闭，永不返回 ErrQueueIsEmpty。
// 待批缓冲期内层无元素，消费者自然阻塞；批成批投递内层时由内层 broadcast
// 机制唤醒等待者——零额外唤醒代码。委托内层，成功路径锁外触发外层 OnGet。
func (q *batchingQueueImpl) GetWithContext(ctx context.Context) (any, error) {
	value, err := q.Queue.(BlockingGetQueue).GetWithContext(ctx)
	if err != nil {
		return nil, err
	}

	q.config.callback.OnGet(value)
	return value, nil
}

// Done 整批确认：批即 Get 返回的值（[]any），直接委托内层（非幂等
// best-effort 语义，drainTracking 启用时按批粒度递减在途计数）。
// 镜像 queueImpl.Done：关停后直接返回，外层 OnDone 仅成功路径锁外触发。
func (q *batchingQueueImpl) Done(value any) {
	if q.Queue.IsClosed() {
		return
	}

	q.Queue.Done(value)
	q.config.callback.OnDone(value)
}

// Len 返回总元素数：待批缓冲元素数 + 内层已投递批数。
// 两段式取锁不嵌套（镜像 delayingQueueImpl.Len）：两个计数取自不同时刻，
// 并发下 Len 为瞬时近似值（与延迟/定时队列"堆项+内层项"两段式求和同口径）。
func (q *batchingQueueImpl) Len() int {
	q.pendingLock.Lock()
	pending := len(q.pending)
	q.pendingLock.Unlock()
	return pending + q.Queue.Len()
}

// PendingLen 返回待批缓冲当前元素数量。
func (q *batchingQueueImpl) PendingLen() int {
	q.pendingLock.Lock()
	count := len(q.pending)
	q.pendingLock.Unlock()
	return count
}

// IsDraining 返回是否处于排空阶段。三态语义见 DrainingQueue 可选接口。
func (q *batchingQueueImpl) IsDraining() bool {
	return q.draining.Load()
}

// DiscardedPending 返回关停时丢弃的待批元素累计计数。原子读取，并发安全
// （暴露方式镜像 delayingQueueImpl.DiscardedDelayed：impl 方法、非接口成员）。
func (q *batchingQueueImpl) DiscardedPending() int64 {
	return q.discardedPending.Load()
}

// Shutdown 立即关停：先停 timer goroutine（once/close/wg.Wait 三件套，
// goroutine 恰好一次退出并被等待，无泄漏），再摘取 pending 缓冲丢弃并计数
// （OnDiscard 锁外触发），最后委托内层 Shutdown——已投递内层的批随内层
// 清理丢弃（与普通元素立即关停语义一致）。重复调用安全：once 守卫 close、
// wg.Wait 幂等、pending 已摘空不重复计数/回调。
//
// 关停顺序推理：close(closed) 先于摘 pending，此后 Put 锁内复查必然拒绝，
// pending 不会再增长；timer goroutine 经 wg.Wait 确认退出后才摘 pending，
// 不存在"摘取后 goroutine 再成批"的窗口，内层 Put 防御路径不可达。
func (q *batchingQueueImpl) Shutdown() {
	q.once.Do(func() { close(q.closed) })
	q.wg.Wait()

	q.pendingLock.Lock()
	pending := q.pending
	q.pending = nil
	q.pendingLock.Unlock()

	if len(pending) > 0 {
		q.discardedPending.Add(int64(len(pending)))
		// OnDiscard 是用户代码，锁外触发。
		q.config.callback.OnDiscard(pending)
	}

	q.Queue.Shutdown()
}

// ShutdownWithDrain 优雅关停：置位 draining 拒绝新 Put → 将 pending 缓冲
// 强制成批（trigger="drain"）投递内层 → 停 timer goroutine → 委托内层
// ShutdownWithDrain。drain 判定零改动：批已是内层普通元素，消费者正常
// Get/Done 即可，waitForDrain 现有判定对批自动成立（不丢数据）。
// ctx 超时或取消时内层强制关闭并返回 ctx.Err()。
func (q *batchingQueueImpl) ShutdownWithDrain(ctx context.Context) error {

	if q.IsClosed() {
		return nil
	}

	q.draining.Store(true)

	// 强制成批：pending 元素以批的形式进入内层，参与 drain 判定。
	q.flush("drain")

	// 与 Shutdown 相同的关停次序停 timer goroutine（once 守卫，
	// 与并发 Shutdown 调用安全共享）。
	q.once.Do(func() { close(q.closed) })
	q.wg.Wait()

	return q.Queue.(DrainableQueue).ShutdownWithDrain(ctx)
}

// timer 批窗口计时 goroutine（三件套镜像 timer_queue.go 的 scheduler：
// closed 退出信号 + wake 容量 1 折叠唤醒 + once/wg 恰好一次退出并被等待）：
// 三路 select——closed 退出；wake 开窗计时（首元素开窗语义，对齐 kafka-go
// linger.ms：窗口起点为首元素进入空缓冲的时刻，后续元素不重置、不延长）；
// timer.C 到期将整个 pending 成批（trigger="timeout"，回调经 flush 锁外触发）。
func (q *batchingQueueImpl) timer() {
	defer q.wg.Done()

	// 创建后立即 Stop 并清空：timer 仅在批窗口开启时武装（镜像 timer_queue.go）。
	timer := time.NewTimer(time.Hour)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	defer func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	}()

	for {
		select {
		case <-q.closed:
			return
		case <-q.wake:
			// 首元素进空缓冲：重置批窗口。pending 为空说明信号是过期残留
			// （size/manual 成批已消费掉元素后的折叠余波），跳过不武装。
			if q.PendingLen() > 0 {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(q.config.batchTimeout)
			}
		case <-timer.C:
			// 批窗口到期：pending 整体成批（pending 空时 flush 幂等安全）。
			q.flush("timeout")
		}
	}
}

// notifyWake 非阻塞发送唤醒信号，容量 1 的缓冲 channel 自然折叠并发唤醒
// （镜像 timer_queue.go 的 notifyWake）。
func (q *batchingQueueImpl) notifyWake() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// isShutdown 报告立即关停/优雅关停是否已开始（closed 信号已发出）。
// closed channel 先于内层 Shutdown 关闭——关停窗口内 Put 必须据此拒绝，
// 不能只看内层 IsClosed（委托关闭前其仍为 false）。
func (q *batchingQueueImpl) isShutdown() bool {
	select {
	case <-q.closed:
		return true
	default:
		return false
	}
}

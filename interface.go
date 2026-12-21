package workqueue

import (
	"context"
	"time"

	hp "github.com/shengyanli1982/workqueue/v2/internal/container/heap"
	lst "github.com/shengyanli1982/workqueue/v2/internal/container/list"
)

// DrainableQueue 支持优雅关停的可选接口（io.Closer 风格），调用方经类型断言使用。
type DrainableQueue = interface {
	ShutdownWithDrain(ctx context.Context) error
}

// BlockingGetQueue 支持阻塞式消费的可选接口，调用方经类型断言使用：GetWithContext
// 阻塞直到有值、ctx 完成或队列关闭，永不返回 ErrQueueIsEmpty；未使用阻塞消费的队列零开销。
type BlockingGetQueue = interface {
	GetWithContext(ctx context.Context) (value any, err error)
}

// InFlightQueue 暴露处理中元素（已 Get 未 Done）的可选接口（io.Closer 风格，经类型断言使用）：
// 仅幂等模式（WithValueIdempotent）维护 per-value 集合，非幂等实现的 InFlight 返回 nil。
type InFlightQueue = interface {
	InFlight() []any
}

// DrainingQueue 暴露排空状态的可选接口，调用方经类型断言使用。三态 open → draining → closed：
// IsDraining=true 表示排空中且未关闭（Put 被拒绝，Get/Done 正常）；两者皆 true 表示已关闭；Shutdown() 立即关闭的队列 IsDraining 恒为 false。
type DrainingQueue = interface {
	IsDraining() bool
}

// Queue 定义基础队列语义：消费端 Get 成功后应调用 Done。
type Queue = interface {
	Put(value any) error
	Get() (value any, err error)
	Done(value any)
	Len() int
	Values() []any
	Range(fn func(value any) bool)
	Shutdown()
	IsClosed() bool
}

// DelayingQueue 在普通队列基础上支持按延迟时间入队。
type DelayingQueue = interface {
	Queue
	PutWithDelay(value any, delay int64) error
	// CancelDelay 取消堆中尚未搬运的延迟项，命中返回 true，未命中返回 false。
	CancelDelay(value any) bool
	HeapRange(fn func(value any, delay int64) bool)
}

// PriorityQueue 在普通队列基础上支持按优先级入队。
type PriorityQueue = interface {
	Queue
	PutWithPriority(value any, priority int64) error
	HeapRange(fn func(value any, priority int64) bool)
}

// RateLimitingQueue 在 DelayingQueue 基础上提供限流入队能力。
type RateLimitingQueue = interface {
	DelayingQueue
	PutWithLimited(value any) error
}

// RetryQueue 在 DelayingQueue 基础上提供失败重试能力。
type RetryQueue = interface {
	DelayingQueue
	// Retry 按重试策略将 value 重新入队。成功时内部已完成 Done(value)，
	// 调用方不得重复调用 Done（否则可能误减在途计数）。
	Retry(value any, reason error) error
	Forget(value any)
	NumRequeues(value any) int
	// RequeueCounts 返回重试计数快照，key 为 RetryKeyFunc 产出的重试 key。
	RequeueCounts() map[string]int
}

// DeadLetter 保存失败终态任务及其诊断元数据。
type DeadLetter struct {
	ID          string
	Payload     any
	SourceQueue string
	Attempts    int
	LastError   string
	FailedAt    time.Time
	Meta        map[string]string
}

// DeadLetterQueue 在 Queue 基础上提供死信治理能力。
type DeadLetterQueue = interface {
	Queue
	PutDead(letter *DeadLetter) error
	GetDead() (*DeadLetter, error)
	AckDead(letter *DeadLetter) error
	RequeueDead(letter *DeadLetter, target Queue) error
	RangeDead(fn func(letter *DeadLetter) bool)
}

// LeasedQueue 在基础队列上提供租约消费语义。
// 关停时仍残留的在租租约被丢弃并计数（DiscardedLeased）。
type LeasedQueue = interface {
	Queue
	GetWithLease(timeout time.Duration) (value any, leaseID string, err error)
	Ack(leaseID string) error
	Nack(leaseID string, reason error) error
	ExtendLease(leaseID string, timeout time.Duration) error
	// LeaseInfos 返回在租租约快照，副本可安全修改。
	LeaseInfos() []LeaseInfo
}

// BoundedBlockingQueue 在基础队列上提供容量限制和阻塞读写。
type BoundedBlockingQueue = interface {
	Queue
	Cap() int
	PutWithContext(ctx context.Context, value any) error
	GetWithContext(ctx context.Context) (value any, err error)
}

// CircularQueue 固定容量环形队列，满时覆盖最旧元素而非阻塞生产者（保持 FIFO 消费序）。
// 不支持幂等配置，构造时 panic 拒绝（fail-fast）。Cap 返回 int64 以保持容量与长度口径同型。
type CircularQueue = interface {
	Queue
	Cap() int64
}

// RingBuffer 为 CircularQueue 的别名，在环形缓冲区语义场景下提供更直观的名称。
type RingBuffer = CircularQueue

// DoubleEndedQueue 双端队列（deque）：Put/Get 为 FIFO 方向（队尾入、队首出），
// PutFront/GetBack 提供队首插入与队尾弹出。幂等模式下元素处于处理中时，PutFront 的语义退化为追加至队尾。
type DoubleEndedQueue = interface {
	Queue
	PutFront(value any) error
	GetBack() (value any, err error)
}

// Deque 为 DoubleEndedQueue 的别名，在双端队列场景下提供更简洁的名称。
type Deque = DoubleEndedQueue

// TimerQueue 在基础队列上提供按绝对时间调度入队。
// 关停时堆中未搬运的调度项被丢弃并计数（DiscardedScheduled）。
type TimerQueue = interface {
	Queue
	PutAt(value any, at time.Time) error
	PutAfter(value any, after time.Duration) error
	Cancel(value any) bool
	HeapRange(fn func(value any, at int64) bool)
}

// FairQueue 按 key 划分 lane 的公平队列：同 key FIFO、跨 key round-robin，
// 防止单一 key 洪泛饿死其他 key；key 数超过 lane 数时同桶退化 FIFO。
// keyFunc 在队列锁内执行，非基本类型值须自定义 keyFunc（详见 FairKeyFunc）。
type FairQueue = interface {
	Queue
}

// CoalescingQueue 合并队列：同 key 重复 Put 折叠为队内至多一个待处理元素，
// 值 latest-wins，保持首次入队位置，适用于高频状态同步类场景。
// 不支持 WithValueIdempotent，构造时 panic 拒绝（fail-fast）。
// Get 后同 key 新 Put 产生独立新元素，不做跨状态折叠。
type CoalescingQueue = interface {
	Queue
}

// ParkingLotQueue 外部信号驱动的停放队列：无定时器、无后台协程，停放与搬回由调用方显式触发。
// 停放项不参与 drain 判定；drain 期间 Unpark/UnparkAll 拒绝；关停时停放项丢弃并计数（DiscardedParked）。
type ParkingLotQueue = interface {
	Queue
	// Park 将处理中元素（已 Get 未 Done）停入停车场，内部完成 Done 等价簿记，调用方不得再对该值调用 Done。
	// 幂等模式不在处理中返回 ErrElementNotProcessing（非幂等 best-effort）；关停后返回 ErrQueueIsClosed；drain 期间不拒绝。
	Park(value any) error
	// Unpark 将停放元素搬回主队列队尾并唤醒消费者，命中返回 true；未停放/关停后/drain 期间返回 false。
	Unpark(value any) bool
	// UnparkAll 按停放 FIFO 序搬回全部停放元素，返回实际搬回数量；关停后/drain 期间返回 0。
	UnparkAll() int
	// LenParked 返回停车场当前元素数量。
	LenParked() int
	// Parked 返回停车场元素 FIFO 快照，副本可安全修改。
	Parked() []any
}

// BatchingQueue 批处理队列：元素先进入待批缓冲（pending），攒满 batchSize、批窗口到期
// 或 Flush 手动触发后，整批（[]any）作为单个元素投递内层队列；Get 返回整批，Done 整批确认。
// 批内批间 FIFO 保序；批窗口为首元素开窗（对齐 kafka-go linger.ms）；不设 pending 上限，
// 调用方自行监控 PendingLen；不支持 WithValueIdempotent，构造时 panic 拒绝（fail-fast）。
// 两级关停：Shutdown 立即丢弃 pending（计数 DiscardedPending）；
// ShutdownWithDrain 先将 pending 强制成批投递（trigger="drain"）再排空内层。
type BatchingQueue = interface {
	Queue
	// Flush 立即触发成批，返回是否实际成批；pending 为空返回 false，重复调用幂等安全。
	Flush() bool
	// PendingLen 返回待批缓冲当前元素数量。
	PendingLen() int
}

// QueueCallback 定义基础队列生命周期回调。
type QueueCallback = interface {
	OnPut(value any)
	OnGet(value any)
	OnDone(value any)
}

// DelayingQueueCallback 扩展延迟队列回调。
type DelayingQueueCallback = interface {
	QueueCallback
	OnDelay(value any, delay int64)
	OnPullError(value any, reason error)
}

// TimerQueueCallback 扩展定时队列回调。
type TimerQueueCallback = interface {
	QueueCallback
	OnSchedule(value any, at int64)
	// OnScheduleError 在调度项搬入内层队列失败时触发。幂等模式去重错误
	// （ErrElementAlreadyExist）也经本回调上报，实现方需自行区分。
	// 关停窗口的 ErrQueueIsClosed 不触发本回调。
	OnScheduleError(value any, reason error)
}

// PriorityQueueCallback 扩展优先队列回调。
type PriorityQueueCallback = interface {
	QueueCallback
	OnPriority(value any, priority int64)
}

// RateLimitingQueueCallback 扩展限流队列回调。
type RateLimitingQueueCallback = interface {
	DelayingQueueCallback
	OnLimited(value any)
}

// RetryQueueCallback 扩展重试队列回调。
type RetryQueueCallback = interface {
	DelayingQueueCallback
	OnRetry(value any, attempt int, delay time.Duration, reason error)
	OnRetryExhausted(value any, attempt int, reason error)
	OnForget(value any)
}

// DeadLetterQueueCallback 扩展死信队列回调。
type DeadLetterQueueCallback = interface {
	QueueCallback
	OnDead(letter *DeadLetter)
	OnAckDead(letter *DeadLetter)
	OnRequeueDead(letter *DeadLetter, target Queue)
}

// LeasedQueueCallback 扩展租约队列回调。
type LeasedQueueCallback = interface {
	QueueCallback
	OnNack(value any, reason error)
}

// CoalescingQueueCallback 扩展合并队列回调。
type CoalescingQueueCallback = interface {
	QueueCallback
	// OnCoalesce 在同 key Put 折叠时触发（锁外）：oldValue 为被替换旧值，
	// newValue 为本次 Put 的最新值。
	OnCoalesce(oldValue any, newValue any)
}

// ParkingLotQueueCallback 扩展停车场队列回调。
type ParkingLotQueueCallback = interface {
	QueueCallback
	// OnPark 在元素成功停入停车场后触发（锁外）。
	OnPark(value any)
	// OnUnpark 在停放元素搬回主队列后触发（锁外）；UnparkAll 逐元素按 FIFO 序触发。
	OnUnpark(value any)
}

// BatchingQueueCallback 扩展批处理队列回调。
type BatchingQueueCallback = interface {
	QueueCallback
	// OnBatch 在整批成功投递内层队列后触发（锁外）。trigger 取值：
	// "size"（攒满）、"timeout"（窗口到期）、"flush"（手动）、"drain"（关停强制）。
	// 注意：batch 与在队元素共享底层数组，回调内只读，不可修改；需要留存时自行复制。
	OnBatch(batch []any, trigger string)
	// OnDiscard 在立即关停（Shutdown）丢弃 pending 缓冲时触发（锁外），
	// values 为被丢弃的待批元素（Put 序）。
	OnDiscard(values []any)
}

// Limiter 决定元素下一次允许入队的等待时长。
type Limiter = interface {
	When(value any) time.Duration
}

// LimiterForgetter 是 Limiter 的可选扩展（io.Closer 风格），持有 per-item 状态的
// Limiter 可实现此接口，item 处理成功后调用 Forget 清理退避状态。
type LimiterForgetter = interface {
	Forget(value any)
}

// RetryPolicy 决定元素下一次重试的等待时长以及是否继续重试。
type RetryPolicy = interface {
	NextDelay(value any, attempt int, reason error) (delay time.Duration, retry bool)
}

// RetryKeyFunc 生成重试计数所使用的稳定 key。
type RetryKeyFunc = func(value any) string

// FairKeyFunc 生成公平队列划分 lane 所使用的稳定 key。
// 在队列锁内执行，必须快速、无副作用，禁止回调本队列方法（死锁风险）。
// 同值必须恒得同 key，否则 Done 重入队会发生 lane 漂移。
//
// 默认实现覆盖基本类型（int 族/uint 族/float/string/bool）的零分配快路径；
// 非基本类型（struct/指针/slice 等）须通过 WithKeyFunc 自定义实现。
type FairKeyFunc = func(value any) string

// Set 抽象了幂等模式下使用的集合能力。
type Set = interface {
	Add(item any)
	Remove(item any)
	Contains(item any) bool
	TryAdd(item any) bool
	TryRemove(item any) bool
	List() []any
	Len() int
	Cleanup()
}

// container 统一了列表和堆两种内部容器的最小行为集。
type container = interface {
	Push(value any)
	Pop() any
	Slice() []any
	Range(fn func(value any) bool)
	Len() int64
	Cleanup()
}

// wrapInternalList 适配 list.List 到 container。
type wrapInternalList struct{ *lst.List }

func (sl *wrapInternalList) Push(value any) { sl.List.PushBack(value.(*lst.Node)) }
func (sl *wrapInternalList) Pop() any       { return sl.List.PopFront() }
func (sl *wrapInternalList) Range(fn func(value any) bool) {
	sl.List.Range(func(node *lst.Node) bool { return fn(node) })
}

// wrapInternalHeap 适配 heap.RBTree 到 container。
type wrapInternalHeap struct{ *hp.RBTree }

func (sh *wrapInternalHeap) Push(value any) { sh.RBTree.Push(value.(*lst.Node)) }
func (sh *wrapInternalHeap) Pop() any       { return sh.RBTree.Pop() }
func (sh *wrapInternalHeap) Range(fn func(value any) bool) {
	sh.RBTree.Range(func(node *lst.Node) bool { return fn(node) })
}

// wrapInternalStack 适配 list.List 到 container 的栈语义适配器（尾插尾出，后进先出）。
// Range 因签名差异需显式桥接。
type wrapInternalStack struct{ *lst.List }

func (sl *wrapInternalStack) Push(value any) { sl.List.PushBack(value.(*lst.Node)) }
func (sl *wrapInternalStack) Pop() any       { return sl.List.PopBack() }
func (sl *wrapInternalStack) Range(fn func(value any) bool) {
	sl.List.Range(func(node *lst.Node) bool { return fn(node) })
}

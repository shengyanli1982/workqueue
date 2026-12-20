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

// BlockingGetQueue 支持阻塞式消费的可选接口（io.Closer 风格），调用方经类型断言使用。
// GetWithContext 阻塞直到有值、ctx 完成或队列关闭，永不返回 ErrQueueIsEmpty；
// 未使用阻塞消费的队列默认路径零开销（惰性广播机制）。
type BlockingGetQueue = interface {
	GetWithContext(ctx context.Context) (value any, err error)
}

// InFlightQueue 暴露处理中元素（已 Get 未 Done）的可选接口（io.Closer 风格），
// 调用方经类型断言使用。仅幂等模式（WithValueIdempotent）维护 per-value 集合，
// 非幂等实现的 InFlight 返回 nil。
type InFlightQueue = interface {
	InFlight() []any
}

// DrainingQueue 暴露排空状态的可选接口（io.Closer 风格），调用方经类型断言使用。
//
// 队列三态：open → draining → closed。drain 期间 IsClosed 保持 false：
//   - IsDraining=true ∧ IsClosed=false：排空中，新 Put 被拒绝，Get/Done 正常；
//   - 两者皆 true：排空完成已关闭；
//   - Shutdown() 立即关闭的队列 IsDraining 恒为 false。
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
	// 调用方不得重复调用 Done（非幂等 + drainTracking 下会误减在途计数）。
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
// 关停时仍残留的在租租约被丢弃并计数（DiscardedLeased，镜像
// DiscardedDelayed 经可选接口断言暴露，非本接口成员）。
type LeasedQueue = interface {
	Queue

	GetWithLease(timeout time.Duration) (value any, leaseID string, err error)

	Ack(leaseID string) error

	Nack(leaseID string, reason error) error

	ExtendLease(leaseID string, timeout time.Duration) error

	// LeaseInfos 返回当前在租租约的快照副本，副本可安全修改。
	LeaseInfos() []LeaseInfo
}

// BoundedBlockingQueue 在基础队列上提供容量限制和阻塞读写。
type BoundedBlockingQueue = interface {
	Queue

	Cap() int

	PutWithContext(ctx context.Context, value any) error

	GetWithContext(ctx context.Context) (value any, err error)
}

// CircularQueue 固定容量环形队列，满时自动覆盖最旧元素（保持 FIFO 消费序）。
// 与 BoundedBlockingQueue 不同，满时不阻塞生产者，而是丢弃最早入队的元素；
// 不支持幂等配置，构造时 panic 拒绝（fail-fast）。
// Cap 返回 int64：选型与内部 container.Len 的计数类型对齐，
// 容量与长度口径同型，避免跨层比较时的 int/int64 转换。
type CircularQueue = interface {
	Queue

	Cap() int64
}

// DoubleEndedQueue 双端队列（deque）：Put/Get 为 FIFO 方向（队尾入、队首出），
// PutFront/GetBack 提供队首插入与队尾弹出。复用基础队列的幂等簿记、阻塞消费
// 与优雅关停能力。别名为 Deque。
// 幂等模式下元素处于处理中时，PutFront 仅打挂起标记，Done 重入队统一
// 追加至队尾（前插语义在该路径退化）。
type DoubleEndedQueue = interface {
	Queue

	PutFront(value any) error

	GetBack() (value any, err error)
}

// Deque 为 DoubleEndedQueue 的别名，在双端队列场景下提供更简洁的名称。
type Deque = DoubleEndedQueue

// TimerQueue 在基础队列上提供按绝对时间调度入队。
// 关停时堆中未搬运的调度项被丢弃并计数（DiscardedScheduled，镜像
// DiscardedDelayed 经可选接口断言暴露，非本接口成员）。
type TimerQueue = interface {
	Queue

	PutAt(value any, at time.Time) error

	PutAfter(value any, after time.Duration) error

	Cancel(value any) bool

	HeapRange(fn func(value any, at int64) bool)
}

// FairQueue 按 key 划分 lane 的公平队列：同 key FIFO、跨 key round-robin，
// 防止单一 key 洪泛饿死其他 key；key 数超过 lane 数时同桶退化 FIFO。
// v1 无新增方法，复用基础队列的幂等簿记、阻塞消费与优雅关停能力。
// keyFunc 在队列锁内执行；默认实现对非基本类型值走反射格式化，
// 复杂值场景必须自定义 keyFunc（警示见 FairKeyFunc）。
type FairQueue = interface {
	Queue
}

// CoalescingQueue 合并队列：同 key 重复 Put 折叠为队内至多一个待处理元素，
// 值 latest-wins，保持首次入队位置，适用于高频状态同步类场景。
// 不支持 WithValueIdempotent，构造时 panic 拒绝（fail-fast）。
// v1 边界：元素被 Get 后同 key 新 Put 产生独立新元素，不做 processing-挂起折叠。
type CoalescingQueue = interface {
	Queue
}

// ParkingLotQueue 停车场队列：外部信号驱动的显式停放/搬回。与其他扩展队列的
// 正交边界——RetryQueue 由失败驱动（处理失败按策略自动重入队）、
// DelayingQueue/TimerQueue 由时间驱动（到期自动入队）、LeasedQueue 由超时驱动
// （租约到期自动回队）；ParkingLotQueue 不计失败、无定时器、无后台协程，
// 停放与搬回完全由调用方显式触发（如依赖就绪、资源释放、外部事件到来）。
//
// 停车场语义：
//   - Park 将处理中元素（已 Get 未 Done）搬入停车场，内部完成 Done 等价簿记，
//     停放项不参与 drain 判定、不阻塞 ShutdownWithDrain；
//   - Unpark 点名搬回主队列队尾并唤醒阻塞消费者；UnparkAll 按停放 FIFO 序全部搬回；
//     drain 期间两者拒绝（元素滞留停放区，随关停丢弃并计数）；
//   - 关停时停放项被丢弃并计数（DiscardedParked，镜像 DiscardedDelayed 经
//     可选接口断言暴露，非本接口成员）。
type ParkingLotQueue = interface {
	Queue

	// Park 将处理中元素（已 Get 未 Done）停入停车场。成功时内部已完成 Done
	// 等价簿记（幂等：移出 processing 并清除挂起标记；非幂等：递减在途计数），
	// 调用方不得再对该值调用 Done。
	// 幂等模式 value 不在处理中时返回 ErrElementNotProcessing；非幂等模式
	// best-effort（对齐 Done 的非幂等语义，无簿记校验）。关停后返回
	// ErrQueueIsClosed；drain 期间不拒绝 Park（停放项让出 drain 判定，放行）。
	Park(value any) error

	// Unpark 将停放元素点名搬回主队列队尾并唤醒阻塞消费者。
	// 命中返回 true，未停放返回 false；关停后安全 no-op 返回 false。
	// drain 期间拒绝（返回 false，与 Put 的 drain 拒绝对齐）：元素滞留
	// 停放区，随关停丢弃并计数（DiscardedParked）。
	Unpark(value any) bool

	// UnparkAll 按停放 FIFO 序将全部停放元素搬回主队列队尾，返回实际搬回数量。
	// 关停后安全 no-op 返回 0；drain 期间拒绝（返回 0）：元素滞留停放区，
	// 随关停丢弃并计数（DiscardedParked）。
	UnparkAll() int

	// LenParked 返回停车场当前元素数量。
	LenParked() int

	// Parked 返回停车场元素的 FIFO 序（停放序）快照副本，副本可安全修改。
	Parked() []any
}

// BatchingQueue 批处理队列：Put 的元素先进入待批缓冲（pending），size（攒满
// batchSize）、timeout（批窗口到期）、manual（Flush）任一触发后，整批（[]any）
// 作为单个元素投递内层队列；Get 返回批、Done 整批确认（批即 Get 返回值，
// 直接委托内层）。
//
// 语义与边界：
//   - Len = pending 元素数 + 内层已投递批数；PendingLen 单独返回待批缓冲元素数；
//   - 缓冲期 GetWithContext 阻塞等待，批就绪投递内层后自动唤醒（复用内层
//     broadcast 机制，零额外唤醒代码）；
//   - 批内批间 FIFO 保序：批投递序 = 成批序，批内序 = Put 序；
//   - 批窗口为首元素开窗语义（对齐 kafka-go linger.ms）：首元素进入空缓冲
//     即开始计时，后续元素不重置、不延长窗口；
//   - v1 不设 pending 上限：消费停滞时缓冲持续增长，调用方自行监控 PendingLen；
//   - 不支持 WithValueIdempotent，构造时 panic 拒绝（fail-fast）：批值 []any
//     不可比较，幂等集合无法承载。
//
// 两级关停：Shutdown 立即关停并丢弃 pending（计数经 DiscardedPending 可选
// 接口断言暴露，镜像 DiscardedDelayed 先例，非本接口成员）；ShutdownWithDrain
// 先将 pending 强制成批投递内层（trigger="drain"，不丢数据）再委托内层排空。
type BatchingQueue = interface {
	Queue

	// Flush 手动触发成批：将 pending 缓冲整体作为一批投递内层队列。
	// 返回是否实际成批；pending 为空返回 false，重复调用幂等安全。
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

	// OnScheduleError 在调度项搬入内层队列失败时触发。幂等模式下同值去重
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

	// OnCoalesce 在同 key Put 折叠发生时触发（锁外）：oldValue 为被替换的
	// 队内旧值，newValue 为本次 Put 的最新值。
	OnCoalesce(oldValue any, newValue any)
}

// ParkingLotQueueCallback 扩展停车场队列回调。
type ParkingLotQueueCallback = interface {
	QueueCallback

	// OnPark 在元素成功停入停车场后触发（锁外）；失败的 Park 不触发。
	OnPark(value any)

	// OnUnpark 在停放元素搬回主队列后触发（锁外）；UnparkAll 逐元素按
	// FIFO 停放序触发。未命中的 Unpark 不触发。
	OnUnpark(value any)
}

// BatchingQueueCallback 扩展批处理队列回调。
type BatchingQueueCallback = interface {
	QueueCallback

	// OnBatch 在整批成功投递内层队列后触发（锁外）。trigger 取值枚举：
	//   - "size"：pending 攒满 batchSize 同步成批；
	//   - "timeout"：批窗口（batchTimeout）到期成批；
	//   - "flush"：Flush 手动触发成批；
	//   - "drain"：ShutdownWithDrain 强制成批。
	//
	// 共享切片契约：batch 与在队元素是同一 []any 切片实例（共享底层数组），
	// 回调内只读、禁止任何修改（改写/排序/原地 append 会写穿队内元素）；
	// 与 Values/Parked 的快照副本语义不同，此处不做防御性拷贝
	// （保持成批路径零额外分配）。需要留存批内容时自行复制。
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
// key 在队列锁内执行（container Push 位于 Put/Done 重入队的临界区内）：
// 必须快速、无副作用，禁止在 fn 中回调本队列任何方法（死锁风险），
// 契约同 queueImpl.Range 的 fn。
// 稳定 key 要求：同值必须恒得同 key，否则 Done 重入队会发生 lane 漂移。
//
// 警示：默认实现（defaultRetryKeyFunc）本体仅对 string/int/int64/uint64/bool
// 五种类型有字符串化特化，但 FairQueue 以默认 keyFunc 构造时实际直哈覆盖
// 面更宽——int/int8-int64、uint/uint8-uint64、uintptr、float32/64、bool、
// string 均经 fairValueLane 直哈快路径定位 lane（零分配零格式化，不落入
// 回退），仅直哈未覆盖类型（struct/指针/slice 等）才在锁内走
// fmt.Sprintf("%T:%#v") 反射格式化（伴随堆分配，嵌套结构代价更高）；
// 锁内执行会显著放大临界区，高并发下吞吐塌方、延迟长尾。
// 入队值为直哈未覆盖类型时必须经 FairQueueConfig.WithKeyFunc 自定义廉价
// 实现，禁止在高并发热路径使用默认实现。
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

// wrapInternalStack 适配 list.List 到 container，Pop 方向为栈语义（尾部弹出）。
// Push 尾插、Pop 尾出实现后进先出；Slice/Len/Cleanup 复用嵌入 List 的能力，
// 其中 Range 因签名差异（func(*Node)bool vs func(any)bool）需显式桥接。
type wrapInternalStack struct{ *lst.List }

func (sl *wrapInternalStack) Push(value any) { sl.List.PushBack(value.(*lst.Node)) }
func (sl *wrapInternalStack) Pop() any       { return sl.List.PopBack() }
func (sl *wrapInternalStack) Range(fn func(value any) bool) {
	sl.List.Range(func(node *lst.Node) bool { return fn(node) })
}

package workqueue

import (
	"github.com/shengyanli1982/workqueue/v2/internal/container/set"
)

// idempotentBookkeeping 幂等簿记内部接口：将 queueImpl 热路径
// （Put/popLocked/Done/isDrained/InFlight/closeNow）的双集合操作合并为
// 语义级原语。默认配置走 fastBookkeeping（单 map 标志位，Put+Get+Done
// 稳态周期 3 次 map 操作）；用户经 WithSetCreator 注入自定义集合时走
// compatBookkeeping（双 Set，逐行复刻历史实现，含自定义 Set 的迭代顺序
// 等全部语义）。构造时一次分支，热路径仅经接口分发，无默认/自定义判断。
//
// 锁纪律：全部方法必须在持有 q.lock 的临界区内调用（与旧双 Set 簿记一致）。
type idempotentBookkeeping interface {
	// putMark 执行 Put 的幂等判定与标记，返回：
	// idemAdded（不在队不处理中，调用方应入队）、
	// idemPending（元素处理中，已打挂起标记，真实重入队推迟到 Done）、
	// idemDuplicate（元素已在队，调用方应返回 ErrElementAlreadyExist）。
	putMark(value any) int

	// popTransfer 将弹出元素的簿记从在队搬运至处理中。
	popTransfer(value any)

	// doneClear 执行 Done 的簿记清理，返回：
	// idemNotProcessing（非处理中元素，Done 为安全 no-op）、
	// idemRequeue（处理完成且有挂起标记，调用方应重入队并唤醒等待者）、
	// idemComplete（处理完成且无挂起，簿记已清除）。
	doneClear(value any) int

	// processingLen 返回处理中元素数量（isDrained 判定用）。
	processingLen() int

	// processingList 返回处理中元素快照（InFlight 用）。
	processingList() []any

	// cleanup 清空全部簿记（closeNow 用）。
	cleanup()
}

// putMark 结果常量：与 set.FlagSet 结果常量逐值对齐（显式引用，消除
// fast 路径热分支的映射转换），compat 实现返回同一组值。
const (
	idemAdded     = set.PutMarkAdded
	idemPending   = set.PutMarkPending
	idemDuplicate = set.PutMarkDuplicate
)

// doneClear 结果常量：与 set.FlagSet 结果常量逐值对齐（同上）。
const (
	idemNotProcessing = set.DoneNotProcessing
	idemRequeue       = set.DoneRequeue
	idemComplete      = set.DoneComplete
)

// fastBookkeeping 默认路径：基于 set.FlagSet 的单 map 标志位实现。
// 每个原语一次 map 读改写，替代旧双 Set 的每周期 6 次探测。
type fastBookkeeping struct {
	fs *set.FlagSet
}

func (b fastBookkeeping) putMark(value any) int { return b.fs.PutMark(value) }

func (b fastBookkeeping) popTransfer(value any) { b.fs.PopTransfer(value) }

func (b fastBookkeeping) doneClear(value any) int { return b.fs.DoneClear(value) }

func (b fastBookkeeping) processingLen() int    { return b.fs.ProcessingLen() }
func (b fastBookkeeping) processingList() []any { return b.fs.ProcessingList() }
func (b fastBookkeeping) cleanup()              { b.fs.Cleanup() }

// compatBookkeeping 自定义 setCreator 路径：包装双 Set，逐行复刻历史
// 双集合簿记，用户 Set 实现的全部语义（成员判定、迭代顺序、List 快照）
// 原样保留。
type compatBookkeeping struct {
	state      Set
	processing Set
}

func (b compatBookkeeping) putMark(value any) int {
	if b.processing.Contains(value) {
		// 元素处理中：打挂起标记，真实重入队推迟到 Done 时完成。
		b.state.TryAdd(value)
		return idemPending
	}
	if !b.state.TryAdd(value) {
		return idemDuplicate
	}
	return idemAdded
}

func (b compatBookkeeping) popTransfer(value any) {
	b.state.TryRemove(value)
	b.processing.TryAdd(value)
}

func (b compatBookkeeping) doneClear(value any) int {
	if !b.processing.TryRemove(value) {
		return idemNotProcessing
	}
	if b.state.Contains(value) {
		return idemRequeue
	}
	return idemComplete
}

func (b compatBookkeeping) processingLen() int    { return b.processing.Len() }
func (b compatBookkeeping) processingList() []any { return b.processing.List() }

func (b compatBookkeeping) cleanup() {
	b.state.Cleanup()
	b.processing.Cleanup()
}

// flagStateView 将 set.FlagSet 适配为公开 Set 接口，语义 = 旧 state 集合
// （成员性 = 在队或挂起）。仅供直接访问 q.state 的派生队列
// （doubleEndedQueueImpl/parkingLotQueueImpl）兼容使用；queueImpl 热路径
// 走 fastBookkeeping 合并原语，不经本视图。
type flagStateView struct {
	fs *set.FlagSet
}

func (v flagStateView) Add(item any)            { v.fs.StateAdd(item) }
func (v flagStateView) Remove(item any)         { v.fs.StateTryRemove(item) }
func (v flagStateView) Contains(item any) bool  { return v.fs.StateContains(item) }
func (v flagStateView) TryAdd(item any) bool    { return v.fs.StateTryAdd(item) }
func (v flagStateView) TryRemove(item any) bool { return v.fs.StateTryRemove(item) }
func (v flagStateView) List() []any             { return v.fs.StateList() }
func (v flagStateView) Len() int                { return v.fs.StateLen() }
func (v flagStateView) Cleanup()                { v.fs.Cleanup() }

// flagProcessingView 将 set.FlagSet 适配为公开 Set 接口，语义 = 旧
// processing 集合（成员性 = 已 Get 未 Done）。用途同 flagStateView。
type flagProcessingView struct {
	fs *set.FlagSet
}

func (v flagProcessingView) Add(item any)            { v.fs.ProcessingTryAdd(item) }
func (v flagProcessingView) Remove(item any)         { v.fs.ProcessingTryRemove(item) }
func (v flagProcessingView) Contains(item any) bool  { return v.fs.ProcessingContains(item) }
func (v flagProcessingView) TryAdd(item any) bool    { return v.fs.ProcessingTryAdd(item) }
func (v flagProcessingView) TryRemove(item any) bool { return v.fs.ProcessingTryRemove(item) }
func (v flagProcessingView) List() []any             { return v.fs.ProcessingList() }
func (v flagProcessingView) Len() int                { return v.fs.ProcessingLen() }
func (v flagProcessingView) Cleanup()                { v.fs.Cleanup() }

// newIdempotentBookkeeping 按配置构造幂等簿记与配套 state/processing 视图。
// 自定义 setCreator 时创建用户 Set 双实例（历史行为）；默认配置时创建共享
// 单 FlagSet，q.state/q.processing 字段指向其 Set 视图（派生队列直接访问
// 字段的兼容路径）。
func newIdempotentBookkeeping(config *QueueConfig) (idem idempotentBookkeeping, state, processing Set) {
	if config.customSet {
		state = config.setCreator()
		processing = config.setCreator()
		idem = compatBookkeeping{state: state, processing: processing}
		return idem, state, processing
	}

	fs := set.NewFlagSetWithCapacity(64)
	idem = fastBookkeeping{fs: fs}
	return idem, flagStateView{fs: fs}, flagProcessingView{fs: fs}
}

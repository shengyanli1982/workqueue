package workqueue

import (
	"github.com/shengyanli1982/workqueue/v2/internal/container/set"
)

// idempotentBookkeeping 幂等簿记内部接口，将热路径的双集合操作封装为语义级原语。
// 默认走 fastBookkeeping；用户注入自定义集合时走 compatBookkeeping。
// 锁纪律：全部方法必须在持有 q.lock 的临界区内调用。
type idempotentBookkeeping interface {
	// putMark 执行 Put 幂等判定，返回 idemAdded / idemPending / idemDuplicate。
	putMark(value any) int

	// popTransfer 将弹出元素的簿记从在队搬运至处理中。
	popTransfer(value any)

	// doneClear 执行 Done 簿记清理，返回 idemNotProcessing / idemRequeue / idemComplete。
	doneClear(value any) int

	// processingLen 返回处理中元素数量（isDrained 判定用）。
	processingLen() int

	// processingList 返回处理中元素快照（InFlight 用）。
	processingList() []any

	// cleanup 清空全部簿记（closeNow 用）。
	cleanup()
}

// putMark 结果常量，与 set.FlagSet 逐值对齐。
const (
	idemAdded     = set.PutMarkAdded
	idemPending   = set.PutMarkPending
	idemDuplicate = set.PutMarkDuplicate
)

// doneClear 结果常量，与 set.FlagSet 逐值对齐。
const (
	idemNotProcessing = set.DoneNotProcessing
	idemRequeue       = set.DoneRequeue
	idemComplete      = set.DoneComplete
)

// fastBookkeeping 默认路径，基于 set.FlagSet 的单 map 标志位实现。
type fastBookkeeping struct {
	fs *set.FlagSet
}

func (b fastBookkeeping) putMark(value any) int { return b.fs.PutMark(value) }

func (b fastBookkeeping) popTransfer(value any) { b.fs.PopTransfer(value) }

func (b fastBookkeeping) doneClear(value any) int { return b.fs.DoneClear(value) }

func (b fastBookkeeping) processingLen() int    { return b.fs.ProcessingLen() }
func (b fastBookkeeping) processingList() []any { return b.fs.ProcessingList() }
func (b fastBookkeeping) cleanup()              { b.fs.Cleanup() }

// compatBookkeeping 自定义 setCreator 路径，双 Set 复刻历史簿记语义。
type compatBookkeeping struct {
	state      Set
	processing Set
}

func (b compatBookkeeping) putMark(value any) int {
	if b.processing.Contains(value) {
		// 处理中元素打挂起标记，重入队推迟到 Done。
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

// flagStateView 将 FlagSet 适配为 Set 接口（语义 = 旧 state 集合），
// 供直接访问 q.state 的派生队列兼容使用。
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

// flagProcessingView 将 FlagSet 适配为 Set 接口（语义 = 旧 processing 集合），
// 用途同 flagStateView。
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

// newIdempotentBookkeeping 按配置构造幂等簿记与 state/processing 视图。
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

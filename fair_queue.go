package workqueue

import (
	lst "github.com/shengyanli1982/workqueue/v2/internal/container/list"
)

// FNV-1a（64 位）哈希常量：内联计算避免 hash.Hash 接口分配。
const (
	fnvOffset64 = uint64(14695981039346656037)
	fnvPrime64  = uint64(1099511628211)
)

// fairLane 计算 key 的 lane 下标：内联 FNV-1a 哈希 + 掩码定位，零分配。
// lanes 必须为 2 的幂（isFairQueueConfigEffective 已保证向上取整）。
func fairLane(key string, lanes int) int {
	h := fnvOffset64
	for i := 0; i < len(key); i++ {
		h ^= uint64(key[i])
		h *= fnvPrime64
	}
	return int(h & uint64(lanes-1))
}

// wrapFairList 公平调度容器，实现 container 接口（放置本文件的先例为 circularList）。
// lanes 为固定数量（2 的幂）的 FIFO 子链表，元素按 key 哈希落入 lane：
// 同 lane 内 FIFO，Pop 跨 lane 轮询（round-robin），单一 key 洪泛无法独占出队带宽。
// active 为活跃 lane 环（仅含非空 lane 的下标，环序即服务序），cursor 为环中
// 下一个服务位置；lane 由空转非空时挂入环尾，弹空时摘除，环不变量保证
// active[cursor] 恒为非空 lane。
// 与 queueImpl 共用一把锁，所有方法在持锁临界区内被串行调用，无需额外同步。
// keyFunc 在锁内执行（Push 位于 Put/Done 重入队的临界区内），契约见 FairKeyFunc；
// 默认 keyFunc 对非基本类型值走 fmt.Sprintf("%T:%#v") 反射格式化，
// 复杂值高并发场景必须自定义（警示见 FairKeyFunc/NewFairQueue）。
type wrapFairList struct {
	lanes   []*lst.List
	active  []int // 非空 lane 下标环（环序即服务序）
	cursor  int   // 环中下一个服务位置
	total   int64
	keyFunc FairKeyFunc
}

// newWrapFairList 创建公平调度容器，lanes 由配置校验保证为正的 2 的幂。
func newWrapFairList(keyFunc FairKeyFunc, lanes int) *wrapFairList {
	lists := make([]*lst.List, lanes)
	for i := range lists {
		lists[i] = lst.New()
	}
	return &wrapFairList{
		lanes:   lists,
		keyFunc: keyFunc,
	}
}

// Push 将节点按 key 路由到所属 lane 尾部（同 lane FIFO）；
// lane 由空转非空时挂入活跃环，等待轮询服务。
func (f *wrapFairList) Push(value any) {
	node := value.(*lst.Node)

	lane := fairLane(f.keyFunc(node.Value), len(f.lanes))

	empty := f.lanes[lane].Len() == 0
	f.lanes[lane].PushBack(node)
	if empty {
		f.active = append(f.active, lane)
	}
	f.total++
}

// Pop 自 cursor 起服务活跃环中的 lane：弹出其队首节点，严格轮询——
// lane 弹空则摘环（cursor 原位自然指向下一 lane），否则 cursor 后移一位。
// 环空返回 nil：调用侧（queueImpl.Get/popLocked）在同一把锁内先经 Len()>0
// 判定，环不变量（total>0 ⇔ 环非空）保证该分支实际不可达。
func (f *wrapFairList) Pop() any {
	if len(f.active) == 0 {
		return nil
	}

	if f.cursor >= len(f.active) {
		f.cursor = 0
	}

	lane := f.active[f.cursor]
	node := f.lanes[lane].PopFront()
	f.total--

	if f.lanes[lane].Len() == 0 {
		// lane 弹空：摘除活跃环，下一 lane 平移至 cursor 位。
		f.active = append(f.active[:f.cursor], f.active[f.cursor+1:]...)
		if f.cursor >= len(f.active) {
			f.cursor = 0
		}
	} else {
		f.cursor = (f.cursor + 1) % len(f.active)
	}

	return node
}

// Slice 按 lane 序（lane 下标升序、lane 内 head→tail）收集全部节点值。
// 快照为 lane 拼接序，无跨 lane 全局顺序保证。
func (f *wrapFairList) Slice() []any {
	items := make([]any, 0, f.total)
	for _, l := range f.lanes {
		l.Range(func(node *lst.Node) bool {
			items = append(items, node.Value)
			return true
		})
	}
	return items
}

// Range 按 lane 序遍历全部节点（fn 收到 *lst.Node，与 wrapInternalList 一致），
// fn 返回 false 时提前终止。无跨 lane 全局顺序保证。
func (f *wrapFairList) Range(fn func(value any) bool) {
	for _, l := range f.lanes {
		cont := true
		l.Range(func(node *lst.Node) bool {
			cont = fn(node)
			return cont
		})
		if !cont {
			return
		}
	}
}

// Len 返回全部 lane 的元素总数。
func (f *wrapFairList) Len() int64 {
	return f.total
}

// Cleanup 清空全部 lane 与活跃环，重置为空状态。节点本身不在此释放，
// 由调用方（closeNow）统一丢弃交 GC（丢弃论证见 queueImpl.closeNow）。
func (f *wrapFairList) Cleanup() {
	for _, l := range f.lanes {
		l.Cleanup()
	}
	f.active = f.active[:0]
	f.cursor = 0
	f.total = 0
}

// NewFairQueue 创建公平队列：按 key 划分 lane，同 key FIFO、跨 key round-robin，
// 防止单一 key 洪泛饿死其他 key；key 数超过 lane 数时同桶退化 FIFO。
// 复用 newQueue 与基础 queueImpl，仅将容器替换为 wrapFairList，
// 幂等簿记、阻塞消费与优雅关停能力全量继承（WithValueIdempotent 正常支持）。
// 回调复用 QueueCallback，无独立扩展。
//
// 警示：keyFunc 在队列锁内执行（Put/Done 重入队临界区）。默认 keyFunc 仅对
// string/int/int64/uint64/bool 有特化快路径，非基本类型值（struct/指针/slice
// 等）一律走 fmt.Sprintf("%T:%#v") 反射格式化，显著放大临界区；此类值必须
// 经 WithKeyFunc 自定义廉价实现，禁止在高并发热路径使用默认配置
// （契约与详细警示见 FairKeyFunc）。
func NewFairQueue(config *FairQueueConfig) FairQueue {
	config = isFairQueueConfigEffective(config)

	return newQueue(newWrapFairList(config.keyFunc, config.lanes), &config.QueueConfig)
}

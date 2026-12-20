package workqueue

import (
	"math"
	"reflect"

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

// mix64 将 64 位输入混合为分布均匀的哈希值（splitmix64 终结器：两轮奇数乘
// 加三轮异或右移，雪崩特性保证低位掩码取 lane 不出现退化分布）。
// 服务 fairValueLane 的固定宽度数值直哈，与 fairLane 的字符串 FNV 并存。
func mix64(x uint64) uint64 {
	x ^= x >> 33
	x *= 0xff51afd7ed558ccd
	x ^= x >> 33
	x *= 0xc4ceb9fe1a85ec53
	x ^= x >> 33
	return x
}

// fairValueLane 默认 keyFunc 的直哈快路径：对常见基本类型免字符串化直接哈希
// 定位 lane——整型/uintptr 取位模式经 mix64，浮点取 IEEE 位模式经 mix64，
// bool 以 0/1 经 mix64，string 复用 fairLane 的 FNV-1a，全程零分配零格式化。
// 直哈结果与字符串化 FNV 无一致性要求（key 用后即弃），仅保证同值恒同 lane
// 且分布均匀；类型未覆盖时返回 ok=false，由调用方回退 keyFunc 字符串路径
// （路由契约不变）。
func fairValueLane(value any, lanes int) (lane int, ok bool) {
	var h uint64
	switch v := value.(type) {
	case string:
		return fairLane(v, lanes), true
	case int:
		h = mix64(uint64(v))
	case int8:
		h = mix64(uint64(v))
	case int16:
		h = mix64(uint64(v))
	case int32:
		h = mix64(uint64(v))
	case int64:
		h = mix64(uint64(v))
	case uint:
		h = mix64(uint64(v))
	case uint8:
		h = mix64(uint64(v))
	case uint16:
		h = mix64(uint64(v))
	case uint32:
		h = mix64(uint64(v))
	case uint64:
		h = mix64(v)
	case uintptr:
		h = mix64(uint64(v))
	case float32:
		h = mix64(uint64(math.Float32bits(v)))
	case float64:
		h = mix64(math.Float64bits(v))
	case bool:
		if v {
			h = mix64(1)
		} else {
			h = mix64(0)
		}
	default:
		return 0, false
	}
	return int(h & uint64(lanes-1)), true
}

// isDefaultKeyFunc 判定 keyFunc 是否为 defaultRetryKeyFunc 的同一函数值。
// Go 函数值仅可与 nil 比较，故经 reflect 比较代码指针；仅在容器构造期调用
// 一次，不进入 Push 热路径。
func isDefaultKeyFunc(fn FairKeyFunc) bool {
	return fn != nil && reflect.ValueOf(fn).Pointer() == reflect.ValueOf(defaultRetryKeyFunc).Pointer()
}

// wrapFairList 公平调度容器，实现 container 接口（放置本文件的先例为 circularList）。
// lanes 为固定数量（2 的幂）的 FIFO 子链表，元素按 key 哈希落入 lane：
// 同 lane 内 FIFO，Pop 跨 lane 轮询（round-robin），单一 key 洪泛无法独占出队带宽。
// active 为活跃 lane 环（仅含非空 lane 的下标，环序即服务序），cursor 为环中
// 下一个服务位置；lane 由空转非空时挂入环尾，弹空时摘除，环不变量保证
// active[cursor] 恒为非空 lane。
// 与 queueImpl 共用一把锁，所有方法在持锁临界区内被串行调用，无需额外同步。
// keyFunc 在锁内执行（Push 位于 Put/Done 重入队的临界区内），契约见 FairKeyFunc；
// 默认 keyFunc 时常见基本类型经直哈快路径定位 lane（零分配零格式化，见
// fairValueLane），未覆盖类型仍走 fmt.Sprintf("%T:%#v") 反射格式化，
// 复杂值高并发场景必须自定义（警示见 FairKeyFunc/NewFairQueue）。
type wrapFairList struct {
	lanes   []*lst.List
	active  []int // 非空 lane 下标环（环序即服务序）
	cursor  int   // 环中下一个服务位置
	total   int64
	keyFunc FairKeyFunc
	fastKey bool // keyFunc 为默认实现：常见基本类型走 fairValueLane 直哈快路径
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
		fastKey: isDefaultKeyFunc(keyFunc),
	}
}

// Push 将节点按 key 路由到所属 lane 尾部（同 lane FIFO）；
// lane 由空转非空时挂入活跃环，等待轮询服务。
func (f *wrapFairList) Push(value any) {
	node := value.(*lst.Node)

	// 默认 keyFunc 且值为常见基本类型：直哈定位 lane（锁内零分配零格式化）；
	// 自定义 keyFunc 或类型未覆盖时回退 keyFunc 字符串路径（路由契约不变）。
	lane, fast := 0, false
	if f.fastKey {
		lane, fast = fairValueLane(node.Value, len(f.lanes))
	}
	if !fast {
		lane = fairLane(f.keyFunc(node.Value), len(f.lanes))
	}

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
// 警示：keyFunc 在队列锁内执行（Put/Done 重入队临界区）。默认 keyFunc 下
// 常见基本类型（整型/浮点/bool/string）经直哈快路径零分配定位 lane（见
// fairValueLane）；其余类型（struct/指针/slice 等）仍走
// fmt.Sprintf("%T:%#v") 反射格式化，显著放大临界区，此类值必须
// 经 WithKeyFunc 自定义廉价实现，禁止在高并发热路径使用默认配置
// （契约与详细警示见 FairKeyFunc）。
func NewFairQueue(config *FairQueueConfig) FairQueue {
	config = isFairQueueConfigEffective(config)

	return newQueue(newWrapFairList(config.keyFunc, config.lanes), &config.QueueConfig)
}

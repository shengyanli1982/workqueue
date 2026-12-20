package set

// FlagSet 标志位定义：幂等队列双集合簿记（state/processing）合并到单 map，
// 每个 key 对应一个 uint8 标志位组合。
//
// map 操作计数论证（Put+Get+Done 稳态周期）：
//   - 旧双 Set：Put = processing.Contains(1 读) + state.TryAdd(1 读 1 写)，
//     popLocked = state.TryRemove(1 读 1 删) + processing.TryAdd(1 读 1 写)，
//     Done = processing.TryRemove(1 读 1 删) + state.Contains(1 读)，
//     合计 6 次探测横跨两张 map（两次哈希 + 两处缓存行）；
//   - 单 map flags：PutMark / PopTransfer / DoneClear 各 1 次读改写，
//     合计 3 次探测、同一 key 只哈希一次，探测数 6→3。
//
// 与旧双集合的等价映射：
//   - state 成员性 ⟺ FlagInQueue|FlagPending 置位（在队或挂起）；
//   - processing 成员性 ⟺ FlagProcessing 置位。
//
// 不变式（由调用方临界区维护）：
//   - FlagPending 仅在 FlagProcessing 置位时可被置位（挂起仅产生于处理中的 Put）；
//   - flags==0 的条目必须删除 key（防 map 膨胀）；
//   - processingCount 恒等于 FlagProcessing 置位条目数；
//   - 列表内元素 ⟹ flags 恰为 FlagInQueue：该不变式排除了不可达防御态
//     （Processing|Pending 元素出现在列表中）——对该态 PopTransfer 保留
//     Pending 位，与旧双 Set 的 state.TryRemove 清除行为存在良性差异，
//     在本不变式下不可观测。
//
// 类型特化与退化规则与 Set 一致：首次写入探测元素类型，string/int/int64/uint64
// 走专用标量 map，其他类型落入通用 map[any]uint8；写入异型元素整体不可逆退化，
// 异型读/删除是空操作，不触发退化。存储惰性创建，首写时按类型建表。
type FlagSet struct {
	kind    setKind
	initCap int

	// processingCount FlagProcessing 置位条目数，由写原语增量维护，
	// 使 ProcessingLen O(1)（isDrained 轮询高频调用，避免全表遍历）。
	processingCount int

	mStr    map[string]uint8
	mInt    map[int]uint8
	mInt64  map[int64]uint8
	mUint64 map[uint64]uint8
	mAny    map[any]uint8
}

// FlagSet 标志位。
const (
	FlagInQueue    uint8 = 1 << 0 // 元素在队列中
	FlagProcessing uint8 = 1 << 1 // 元素已 Get 未 Done
	FlagPending    uint8 = 1 << 2 // 处理中收到 Put，Done 时重入队
)

// stateMask state 视图成员性掩码：在队或挂起。
const stateMask = FlagInQueue | FlagPending

// PutMark 结果常量。
const (
	PutMarkAdded     = iota // 不在队且不处理中：已置 FlagInQueue，调用方应入队
	PutMarkPending          // 元素处理中：已置 FlagPending，真实重入队推迟到 Done
	PutMarkDuplicate        // 元素已在队：无任何变更，调用方应拒绝重复入队
)

// DoneClear 结果常量。
const (
	DoneNotProcessing = iota // 元素不在处理中：无变更，Done 应视为 no-op
	DoneRequeue              // 处理完成且有挂起标记：已置 FlagInQueue，调用方应重入队
	DoneComplete             // 处理完成且无挂起：条目已删除
)

// NewFlagSet 创建空的标志集合，底层 map 惰性创建。
func NewFlagSet() *FlagSet {
	return &FlagSet{}
}

// NewFlagSetWithCapacity 创建指定初始容量的标志集合。
func NewFlagSetWithCapacity(capacity int) *FlagSet {
	return &FlagSet{initCap: capacity}
}

// PutMark 执行幂等 Put 的判定与标记（单 map 读改写）：
// 处理中置挂起位返回 PutMarkPending；已在队返回 PutMarkDuplicate；
// 否则置在队位返回 PutMarkAdded。
func (s *FlagSet) PutMark(item any) int {
	switch s.kind {
	case kindNone:
		s.insertFirst(item, FlagInQueue)
		return PutMarkAdded
	case kindString:
		v, ok := item.(string)
		if !ok {
			return s.putMarkMixed(item)
		}
		return flagPutMark(s.mStr, v)
	case kindInt:
		v, ok := item.(int)
		if !ok {
			return s.putMarkMixed(item)
		}
		return flagPutMark(s.mInt, v)
	case kindInt64:
		v, ok := item.(int64)
		if !ok {
			return s.putMarkMixed(item)
		}
		return flagPutMark(s.mInt64, v)
	case kindUint64:
		v, ok := item.(uint64)
		if !ok {
			return s.putMarkMixed(item)
		}
		return flagPutMark(s.mUint64, v)
	default: // kindAny
		return flagPutMark(s.mAny, item)
	}
}

// PopTransfer 将弹出元素的簿记从在队搬运至处理中（单 map 读改写）：
// 清在队位、置处理位并维护 processingCount。等价旧
// state.TryRemove + processing.TryAdd 组合。
func (s *FlagSet) PopTransfer(item any) {
	switch s.kind {
	case kindNone:
		return
	case kindString:
		v, ok := item.(string)
		if !ok {
			return
		}
		s.popTransferFlag(flagPopTransfer(s.mStr, v))
	case kindInt:
		v, ok := item.(int)
		if !ok {
			return
		}
		s.popTransferFlag(flagPopTransfer(s.mInt, v))
	case kindInt64:
		v, ok := item.(int64)
		if !ok {
			return
		}
		s.popTransferFlag(flagPopTransfer(s.mInt64, v))
	case kindUint64:
		v, ok := item.(uint64)
		if !ok {
			return
		}
		s.popTransferFlag(flagPopTransfer(s.mUint64, v))
	default: // kindAny
		s.popTransferFlag(flagPopTransfer(s.mAny, item))
	}
}

// DoneClear 执行 Done 的簿记清理（单 map 读改写）：
// 非处理中返回 DoneNotProcessing（无变更）；有挂起标记则转为在队位并返回
// DoneRequeue；否则删除条目返回 DoneComplete。等价旧
// processing.TryRemove + state.Contains 组合（含重入队时 state 保留语义）。
func (s *FlagSet) DoneClear(item any) int {
	var result int

	switch s.kind {
	case kindNone:
		return DoneNotProcessing
	case kindString:
		v, ok := item.(string)
		if !ok {
			return DoneNotProcessing
		}
		result = flagDoneClear(s.mStr, v)
	case kindInt:
		v, ok := item.(int)
		if !ok {
			return DoneNotProcessing
		}
		result = flagDoneClear(s.mInt, v)
	case kindInt64:
		v, ok := item.(int64)
		if !ok {
			return DoneNotProcessing
		}
		result = flagDoneClear(s.mInt64, v)
	case kindUint64:
		v, ok := item.(uint64)
		if !ok {
			return DoneNotProcessing
		}
		result = flagDoneClear(s.mUint64, v)
	default: // kindAny
		result = flagDoneClear(s.mAny, item)
	}

	if result != DoneNotProcessing {
		s.processingCount--
	}

	return result
}

// StateContains 判断元素是否为 state 视图成员（在队或挂起）。
func (s *FlagSet) StateContains(item any) bool {
	return s.hasBits(item, stateMask)
}

// ProcessingContains 判断元素是否处理中。
func (s *FlagSet) ProcessingContains(item any) bool {
	return s.hasBits(item, FlagProcessing)
}

// StateAdd 无条件标记 state 成员性：处理中元素置挂起位，否则置在队位。
// 等价旧 state.Add。
func (s *FlagSet) StateAdd(item any) {
	s.PutMark(item)
}

// StateTryAdd 等价旧 state.TryAdd：元素已在队返回 false；处理中置挂起位、
// 空闲置在队位并返回 true。处理中场景恒返回 true（旧实现首次 true 后续
// false），差异仅对返回值敏感的调用点可见——现有调用点在处理中分支均忽略
// 返回值，判重调用点均在非处理中分支，语义等价。
func (s *FlagSet) StateTryAdd(item any) bool {
	return s.PutMark(item) != PutMarkDuplicate
}

// StateTryRemove 清除 state 成员位（在队|挂起），保留处理位，返回原成员性。
// 等价旧 state.TryRemove；flags 清零时删除 key。
func (s *FlagSet) StateTryRemove(item any) bool {
	return s.clearBits(item, stateMask)
}

// ProcessingTryAdd 置处理位并维护 processingCount，返回是否新置位。
// 等价旧 processing.TryAdd。
func (s *FlagSet) ProcessingTryAdd(item any) bool {
	added := s.setBits(item, FlagProcessing)
	if added {
		s.processingCount++
	}
	return added
}

// ProcessingTryRemove 清处理位并维护 processingCount，返回原是否置位。
// 等价旧 processing.TryRemove；仅清处理位，挂起/在队位保留（parking_lot
// Park 分步清位组合语义），flags 清零时删除 key。
func (s *FlagSet) ProcessingTryRemove(item any) bool {
	removed := s.clearBits(item, FlagProcessing)
	if removed {
		s.processingCount--
	}
	return removed
}

// ProcessingLen 返回处理中元素数量，O(1)。等价旧 processing.Len。
func (s *FlagSet) ProcessingLen() int {
	return s.processingCount
}

// ProcessingList 收集处理中元素快照。等价旧 processing.List。
func (s *FlagSet) ProcessingList() []any {
	return s.collect(FlagProcessing)
}

// StateList 收集 state 视图成员（在队或挂起）快照。等价旧 state.List。
func (s *FlagSet) StateList() []any {
	return s.collect(stateMask)
}

// StateLen 返回 state 视图成员数量（遍历计数，非热路径）。等价旧 state.Len。
func (s *FlagSet) StateLen() int {
	switch s.kind {
	case kindNone:
		return 0
	case kindString:
		return flagCount(s.mStr, stateMask)
	case kindInt:
		return flagCount(s.mInt, stateMask)
	case kindInt64:
		return flagCount(s.mInt64, stateMask)
	case kindUint64:
		return flagCount(s.mUint64, stateMask)
	default: // kindAny
		return flagCount(s.mAny, stateMask)
	}
}

// Cleanup 清空所有底层 map 并重置计数，类型重置为 kindNone。
func (s *FlagSet) Cleanup() {
	s.kind = kindNone
	s.processingCount = 0
	s.mStr = nil
	s.mInt = nil
	s.mInt64 = nil
	s.mUint64 = nil
	s.mAny = nil
}

// flagPutMark PutMark 的泛型 map 实现：单次读改写完成三态判定。
// key 不存在时读到零值 flags，天然覆盖“新元素”分支，无需存在性探测。
func flagPutMark[K comparable](m map[K]uint8, k K) int {
	f := m[k]
	if f&FlagProcessing != 0 {
		if f&FlagPending == 0 {
			m[k] = f | FlagPending // 已挂起时跳过冗余写
		}
		return PutMarkPending
	}
	if f&FlagInQueue != 0 {
		return PutMarkDuplicate
	}
	m[k] = f | FlagInQueue
	return PutMarkAdded
}

// flagPopTransfer PopTransfer 的泛型 map 实现，返回是否新置处理位
// （正常流程弹出时必未处理，判断仅作防御性计数保护）。
func flagPopTransfer[K comparable](m map[K]uint8, k K) bool {
	f := m[k]
	m[k] = (f &^ FlagInQueue) | FlagProcessing
	return f&FlagProcessing == 0
}

// flagDoneClear DoneClear 的泛型 map 实现。
func flagDoneClear[K comparable](m map[K]uint8, k K) int {
	f := m[k]
	if f&FlagProcessing == 0 {
		return DoneNotProcessing
	}
	if f&FlagPending != 0 {
		m[k] = FlagInQueue // 重入队：清处理/挂起位，保留 state 成员性
		return DoneRequeue
	}
	delete(m, k)
	return DoneComplete
}

// flagHasBits 位判定泛型实现。
func flagHasBits[K comparable](m map[K]uint8, k K, mask uint8) bool {
	return m[k]&mask != 0
}

// flagSetBits 置位泛型实现，返回是否新置位（mask 位原已全置则无变更）。
func flagSetBits[K comparable](m map[K]uint8, k K, mask uint8) bool {
	f := m[k]
	if f&mask == mask {
		return false
	}
	m[k] = f | mask
	return true
}

// flagClearBits 清位泛型实现，返回原是否置位；flags 清零时删除 key。
func flagClearBits[K comparable](m map[K]uint8, k K, mask uint8) bool {
	f := m[k]
	if f&mask == 0 {
		return false
	}
	f &^= mask
	if f == 0 {
		delete(m, k)
	} else {
		m[k] = f
	}
	return true
}

// flagCollect 按掩码收集元素快照的泛型实现。
func flagCollect[K comparable](m map[K]uint8, mask uint8) []any {
	list := make([]any, 0, len(m))
	for k, f := range m {
		if f&mask != 0 {
			list = append(list, k)
		}
	}
	return list
}

// flagCount 按掩码统计元素数量的泛型实现。
func flagCount[K comparable](m map[K]uint8, mask uint8) int {
	n := 0
	for _, f := range m {
		if f&mask != 0 {
			n++
		}
	}
	return n
}

// hasBits 位判定的 kind 分派。异型元素返回 false（不触发退化）。
func (s *FlagSet) hasBits(item any, mask uint8) bool {
	switch s.kind {
	case kindNone:
		return false
	case kindString:
		v, ok := item.(string)
		return ok && flagHasBits(s.mStr, v, mask)
	case kindInt:
		v, ok := item.(int)
		return ok && flagHasBits(s.mInt, v, mask)
	case kindInt64:
		v, ok := item.(int64)
		return ok && flagHasBits(s.mInt64, v, mask)
	case kindUint64:
		v, ok := item.(uint64)
		return ok && flagHasBits(s.mUint64, v, mask)
	default: // kindAny
		return flagHasBits(s.mAny, item, mask)
	}
}

// setBits 置位的 kind 分派。空集首写建表；异型写入不可逆退化。
func (s *FlagSet) setBits(item any, mask uint8) bool {
	switch s.kind {
	case kindNone:
		s.insertFirst(item, mask)
		return true
	case kindString:
		v, ok := item.(string)
		if !ok {
			return s.setBitsMixed(item, mask)
		}
		return flagSetBits(s.mStr, v, mask)
	case kindInt:
		v, ok := item.(int)
		if !ok {
			return s.setBitsMixed(item, mask)
		}
		return flagSetBits(s.mInt, v, mask)
	case kindInt64:
		v, ok := item.(int64)
		if !ok {
			return s.setBitsMixed(item, mask)
		}
		return flagSetBits(s.mInt64, v, mask)
	case kindUint64:
		v, ok := item.(uint64)
		if !ok {
			return s.setBitsMixed(item, mask)
		}
		return flagSetBits(s.mUint64, v, mask)
	default: // kindAny
		return flagSetBits(s.mAny, item, mask)
	}
}

// clearBits 清位的 kind 分派。异型元素是空操作（不触发退化）。
func (s *FlagSet) clearBits(item any, mask uint8) bool {
	switch s.kind {
	case kindNone:
		return false
	case kindString:
		v, ok := item.(string)
		if !ok {
			return false
		}
		return flagClearBits(s.mStr, v, mask)
	case kindInt:
		v, ok := item.(int)
		if !ok {
			return false
		}
		return flagClearBits(s.mInt, v, mask)
	case kindInt64:
		v, ok := item.(int64)
		if !ok {
			return false
		}
		return flagClearBits(s.mInt64, v, mask)
	case kindUint64:
		v, ok := item.(uint64)
		if !ok {
			return false
		}
		return flagClearBits(s.mUint64, v, mask)
	default: // kindAny
		return flagClearBits(s.mAny, item, mask)
	}
}

// collect 快照收集的 kind 分派。
func (s *FlagSet) collect(mask uint8) []any {
	switch s.kind {
	case kindNone:
		return make([]any, 0)
	case kindString:
		return flagCollect(s.mStr, mask)
	case kindInt:
		return flagCollect(s.mInt, mask)
	case kindInt64:
		return flagCollect(s.mInt64, mask)
	case kindUint64:
		return flagCollect(s.mUint64, mask)
	default: // kindAny
		return flagCollect(s.mAny, mask)
	}
}

// popTransferFlag PopTransfer 的计数维护。
func (s *FlagSet) popTransferFlag(newlyProcessing bool) {
	if newlyProcessing {
		s.processingCount++
	}
}

// insertFirst 处理空集合首次写入：探测类型并创建对应 map，写入初始 flags。
//
//go:noinline
func (s *FlagSet) insertFirst(item any, flags uint8) {
	switch v := item.(type) {
	case string:
		s.kind = kindString
		s.mStr = make(map[string]uint8, s.initCap)
		s.mStr[v] = flags
	case int:
		s.kind = kindInt
		s.mInt = make(map[int]uint8, s.initCap)
		s.mInt[v] = flags
	case int64:
		s.kind = kindInt64
		s.mInt64 = make(map[int64]uint8, s.initCap)
		s.mInt64[v] = flags
	case uint64:
		s.kind = kindUint64
		s.mUint64 = make(map[uint64]uint8, s.initCap)
		s.mUint64[v] = flags
	default:
		s.kind = kindAny
		s.mAny = make(map[any]uint8, s.initCap)
		s.mAny[item] = flags
	}
}

// demoteToAny 将特化集合整体迁移到 map[any]uint8（不可逆），释放专用 map。
// 迁移仅搬运 flags 不改位，processingCount 不变。
//
//go:noinline
func (s *FlagSet) demoteToAny() {
	m := make(map[any]uint8, s.totalLen()+1)

	switch s.kind {
	case kindString:
		for k, f := range s.mStr {
			m[k] = f
		}
		s.mStr = nil
	case kindInt:
		for k, f := range s.mInt {
			m[k] = f
		}
		s.mInt = nil
	case kindInt64:
		for k, f := range s.mInt64 {
			m[k] = f
		}
		s.mInt64 = nil
	case kindUint64:
		for k, f := range s.mUint64 {
			m[k] = f
		}
		s.mUint64 = nil
	default:
		return // kindAny/kindNone 无需迁移
	}

	s.mAny = m
	s.kind = kindAny
}

// totalLen 返回当前特化 map 的条目总数（含全部 flags 组合）。
func (s *FlagSet) totalLen() int {
	switch s.kind {
	case kindString:
		return len(s.mStr)
	case kindInt:
		return len(s.mInt)
	case kindInt64:
		return len(s.mInt64)
	case kindUint64:
		return len(s.mUint64)
	default:
		return len(s.mAny)
	}
}

//go:noinline
func (s *FlagSet) putMarkMixed(item any) int {
	s.demoteToAny()
	return flagPutMark(s.mAny, item)
}

//go:noinline
func (s *FlagSet) setBitsMixed(item any, mask uint8) bool {
	s.demoteToAny()
	return flagSetBits(s.mAny, item, mask)
}

package workqueue

import (
	"fmt"
	"math/bits"
	"strconv"
	"time"

	"github.com/shengyanli1982/workqueue/v2/internal/container/set"
)

// NewSetFunc 用于自定义幂等集合实现。
type NewSetFunc = func() Set

// defaultNewSetFunc 为默认幂等集合构造器，创建初始容量为 64 的集合。
var defaultNewSetFunc = func() Set { return set.NewWithCapacity(64) }

// defaultRetryKeyFunc 默认 key 生成函数，以 "类型:值" 格式生成唯一键。
// 基本类型走零分配快路径，其余回退反射格式化；非基本类型入队应自定义 keyFunc。
var defaultRetryKeyFunc = func(value any) string {
	if value == nil {
		return ""
	}

	switch v := value.(type) {
	case string:
		buf := make([]byte, 0, len(v)+16)
		buf = append(buf, "string:"...)
		buf = strconv.AppendQuote(buf, v)
		return string(buf)
	case int:
		var buf [24]byte
		b := append(buf[:0], "int:"...)
		b = strconv.AppendInt(b, int64(v), 10)
		return string(b)
	case int64:
		var buf [32]byte
		b := append(buf[:0], "int64:"...)
		b = strconv.AppendInt(b, v, 10)
		return string(b)
	case uint64:
		var buf [38]byte
		b := append(buf[:0], "uint64:0x"...)
		b = strconv.AppendUint(b, v, 16)
		return string(b)
	case bool:
		if v {
			return "bool:true"
		}
		return "bool:false"
	}

	return fmt.Sprintf("%T:%#v", value, value)
}

// QueueConfig 定义基础队列配置。
type QueueConfig struct {
	callback      QueueCallback
	idempotent    bool
	setCreator    NewSetFunc
	customSet     bool // 是否注入了自定义幂等集合
	drainTracking bool // 非幂等模式下启用 in-flight 计数，供 drain 判定使用
}

// NewQueueConfig 返回带默认值的基础队列配置。
func NewQueueConfig() *QueueConfig {
	return &QueueConfig{
		callback:   NewNopQueueCallbackImpl(),
		setCreator: defaultNewSetFunc,
	}
}

// WithCallback 设置队列回调。
func (c *QueueConfig) WithCallback(cb QueueCallback) *QueueConfig {
	c.callback = cb
	return c
}

// WithValueIdempotent 开启值幂等模式，入队值必须可比较（slice/map/func 等会 panic）。
func (c *QueueConfig) WithValueIdempotent() *QueueConfig {
	c.idempotent = true

	return c
}

// WithSetCreator 设置自定义幂等集合构造器，替换默认实现。
func (c *QueueConfig) WithSetCreator(fn NewSetFunc) *QueueConfig {
	c.setCreator = fn
	c.customSet = true

	return c
}

// WithDrainTracking 为非幂等模式启用 in-flight 计数，使 drain 能感知在途项。
func (c *QueueConfig) WithDrainTracking() *QueueConfig {
	c.drainTracking = true

	return c
}

func isQueueConfigEffective(c *QueueConfig) *QueueConfig {
	if c != nil {
		if c.callback == nil {
			c.callback = NewNopQueueCallbackImpl()
		}

		if c.setCreator == nil {
			c.setCreator = defaultNewSetFunc
			c.customSet = false // nil 回落默认构造器，恢复单 map 快速路径
		}
	} else {
		c = NewQueueConfig()
	}

	return c
}

// DelayingQueueConfig 定义延迟队列配置。
type DelayingQueueConfig struct {
	QueueConfig
	callback DelayingQueueCallback
}

// NewDelayingQueueConfig 返回带默认值的延迟队列配置。
func NewDelayingQueueConfig() *DelayingQueueConfig {
	return &DelayingQueueConfig{
		QueueConfig: *NewQueueConfig(),

		callback: NewNopDelayingQueueCallbackImpl(),
	}
}

// WithCallback 设置回调，同步覆写内嵌基础回调。
func (c *DelayingQueueConfig) WithCallback(cb DelayingQueueCallback) *DelayingQueueConfig {
	c.callback = cb
	c.QueueConfig.callback = cb

	return c
}

func isDelayingQueueConfigEffective(c *DelayingQueueConfig) *DelayingQueueConfig {
	if c != nil {
		if c.callback == nil {
			c.callback = NewNopDelayingQueueCallbackImpl()
		}

		if c.QueueConfig.callback == nil {
			c.QueueConfig.callback = NewNopQueueCallbackImpl()
		}
	} else {
		c = NewDelayingQueueConfig()
	}

	return c
}

// PriorityQueueConfig 定义优先级队列配置。
type PriorityQueueConfig struct {
	QueueConfig
	callback PriorityQueueCallback
}

// NewPriorityQueueConfig 返回带默认值的优先级队列配置。
func NewPriorityQueueConfig() *PriorityQueueConfig {
	return &PriorityQueueConfig{
		QueueConfig: *NewQueueConfig(),

		callback: NewNopPriorityQueueCallbackImpl(),
	}
}

// WithCallback 设置回调，同步覆写内嵌基础回调。
func (c *PriorityQueueConfig) WithCallback(cb PriorityQueueCallback) *PriorityQueueConfig {
	c.callback = cb
	c.QueueConfig.callback = cb

	return c
}

func isPriorityQueueConfigEffective(c *PriorityQueueConfig) *PriorityQueueConfig {
	if c != nil {
		if c.callback == nil {
			c.callback = NewNopPriorityQueueCallbackImpl()
		}

		if c.QueueConfig.callback == nil {
			c.QueueConfig.callback = NewNopQueueCallbackImpl()
		}
	} else {
		c = NewPriorityQueueConfig()
	}

	return c
}

// LeasedQueueConfig 定义租约队列配置。
type LeasedQueueConfig struct {
	QueueConfig
	callback      LeasedQueueCallback
	leaseDuration time.Duration
	scanInterval  time.Duration
}

// NewLeasedQueueConfig 返回带默认值的租约队列配置。
func NewLeasedQueueConfig() *LeasedQueueConfig {
	return &LeasedQueueConfig{
		QueueConfig:   *NewQueueConfig(),
		callback:      NewNopLeasedQueueCallbackImpl(),
		leaseDuration: 30 * time.Second,
		scanInterval:  100 * time.Millisecond,
	}
}

// WithLeaseDuration 设置默认租约时长。
func (c *LeasedQueueConfig) WithLeaseDuration(duration time.Duration) *LeasedQueueConfig {
	c.leaseDuration = duration
	return c
}

// WithScanInterval 设置租约扫描间隔。
func (c *LeasedQueueConfig) WithScanInterval(interval time.Duration) *LeasedQueueConfig {
	c.scanInterval = interval
	return c
}

// WithCallback 设置回调，同步覆写内嵌基础回调。
func (c *LeasedQueueConfig) WithCallback(cb LeasedQueueCallback) *LeasedQueueConfig {
	c.callback = cb
	c.QueueConfig.callback = cb

	return c
}

func isLeasedQueueConfigEffective(c *LeasedQueueConfig) *LeasedQueueConfig {
	if c != nil {
		c.QueueConfig = *isQueueConfigEffective(&c.QueueConfig)

		if c.callback == nil {
			c.callback = NewNopLeasedQueueCallbackImpl()
		}
		if c.leaseDuration <= 0 {
			c.leaseDuration = 30 * time.Second
		}
		if c.scanInterval <= 0 {
			c.scanInterval = 100 * time.Millisecond
		}
	} else {
		c = NewLeasedQueueConfig()
	}
	return c
}

// BoundedBlockingQueueConfig 定义有界阻塞队列配置。
type BoundedBlockingQueueConfig struct {
	QueueConfig
	capacity int
}

// NewBoundedBlockingQueueConfig 返回带默认值的有界阻塞队列配置。
func NewBoundedBlockingQueueConfig() *BoundedBlockingQueueConfig {
	return &BoundedBlockingQueueConfig{
		QueueConfig: *NewQueueConfig(),
		capacity:    1024,
	}
}

// WithCapacity 设置队列容量上限。
func (c *BoundedBlockingQueueConfig) WithCapacity(capacity int) *BoundedBlockingQueueConfig {
	c.capacity = capacity
	return c
}

func isBoundedBlockingQueueConfigEffective(c *BoundedBlockingQueueConfig) *BoundedBlockingQueueConfig {
	if c != nil {
		c.QueueConfig = *isQueueConfigEffective(&c.QueueConfig)

		if c.capacity <= 0 {
			c.capacity = 1024
		}
	} else {
		c = NewBoundedBlockingQueueConfig()
	}

	return c
}

// CircularQueueConfig 定义环形队列配置。
type CircularQueueConfig struct {
	QueueConfig
	capacity int
}

// NewCircularQueueConfig 返回带默认值的环形队列配置。
func NewCircularQueueConfig() *CircularQueueConfig {
	return &CircularQueueConfig{
		QueueConfig: *NewQueueConfig(),
		capacity:    1024,
	}
}

// WithCapacity 设置环形队列容量上限。
func (c *CircularQueueConfig) WithCapacity(capacity int) *CircularQueueConfig {
	c.capacity = capacity
	return c
}

func isCircularQueueConfigEffective(c *CircularQueueConfig) *CircularQueueConfig {
	if c != nil {
		c.QueueConfig = *isQueueConfigEffective(&c.QueueConfig)

		if c.capacity <= 0 {
			c.capacity = 1024
		}
	} else {
		c = NewCircularQueueConfig()
	}

	return c
}

// TimerQueueConfig 定义定时队列配置。
type TimerQueueConfig struct {
	QueueConfig
	callback TimerQueueCallback
}

// NewTimerQueueConfig 返回带默认值的定时队列配置。
func NewTimerQueueConfig() *TimerQueueConfig {
	return &TimerQueueConfig{
		QueueConfig: *NewQueueConfig(),

		callback: NewNopTimerQueueCallbackImpl(),
	}
}

// WithCallback 设置回调，同步覆写内嵌基础回调。
func (c *TimerQueueConfig) WithCallback(cb TimerQueueCallback) *TimerQueueConfig {
	c.callback = cb
	c.QueueConfig.callback = cb

	return c
}

func isTimerQueueConfigEffective(c *TimerQueueConfig) *TimerQueueConfig {
	if c != nil {
		c.QueueConfig = *isQueueConfigEffective(&c.QueueConfig)

		if c.callback == nil {
			c.callback = NewNopTimerQueueCallbackImpl()
		}
		if c.QueueConfig.callback == nil {
			c.QueueConfig.callback = NewNopQueueCallbackImpl()
		}
	} else {
		c = NewTimerQueueConfig()
	}
	return c
}

// RetryQueueConfig 定义重试队列配置。
type RetryQueueConfig struct {
	DelayingQueueConfig
	callback RetryQueueCallback
	policy   RetryPolicy
	keyFunc  RetryKeyFunc

	deadLetterQueue  DeadLetterQueue
	deadLetterSource string
}

// NewRetryQueueConfig 返回带默认值的重试队列配置。
func NewRetryQueueConfig() *RetryQueueConfig {
	return &RetryQueueConfig{
		DelayingQueueConfig: *NewDelayingQueueConfig(),
		callback:            NewNopRetryQueueCallbackImpl(),
		policy:              NewExponentialRetryPolicy(100*time.Millisecond, 30*time.Second, 5),
		keyFunc:             defaultRetryKeyFunc,
	}
}

// WithCallback 设置回调，同步覆写各层嵌套回调。
func (c *RetryQueueConfig) WithCallback(cb RetryQueueCallback) *RetryQueueConfig {
	c.callback = cb
	c.DelayingQueueConfig.callback = cb
	c.DelayingQueueConfig.QueueConfig.callback = cb
	return c
}

// WithPolicy 设置重试策略。
func (c *RetryQueueConfig) WithPolicy(policy RetryPolicy) *RetryQueueConfig {
	c.policy = policy
	return c
}

// WithKeyFunc 设置重试 key 生成函数。
func (c *RetryQueueConfig) WithKeyFunc(fn RetryKeyFunc) *RetryQueueConfig {
	c.keyFunc = fn
	return c
}

// WithDeadLetterQueue 设置死信队列，重试耗尽时自动转入死信。
func (c *RetryQueueConfig) WithDeadLetterQueue(dlq DeadLetterQueue, sourceName string) *RetryQueueConfig {
	c.deadLetterQueue = dlq
	c.deadLetterSource = sourceName
	return c
}

// isRetryQueueConfigEffective 补全重试队列配置默认值。
func isRetryQueueConfigEffective(c *RetryQueueConfig) *RetryQueueConfig {
	if c != nil {
		c.DelayingQueueConfig = *isDelayingQueueConfigEffective(&c.DelayingQueueConfig)

		if c.callback == nil {
			c.callback = NewNopRetryQueueCallbackImpl()
		}
		c.DelayingQueueConfig.callback = c.callback
		c.DelayingQueueConfig.QueueConfig.callback = c.callback

		if c.policy == nil {
			c.policy = NewExponentialRetryPolicy(100*time.Millisecond, 30*time.Second, 5)
		}
		if c.keyFunc == nil {
			c.keyFunc = defaultRetryKeyFunc
		}
	} else {
		c = NewRetryQueueConfig()
	}

	return c
}

// DeadLetterQueueConfig 定义死信队列配置。
type DeadLetterQueueConfig struct {
	QueueConfig
	callback DeadLetterQueueCallback
}

// NewDeadLetterQueueConfig 返回带默认值的死信队列配置。
func NewDeadLetterQueueConfig() *DeadLetterQueueConfig {
	return &DeadLetterQueueConfig{
		QueueConfig: *NewQueueConfig(),
		callback:    NewNopDeadLetterQueueCallbackImpl(),
	}
}

// WithCallback 设置回调，同步覆写内嵌基础回调。
func (c *DeadLetterQueueConfig) WithCallback(cb DeadLetterQueueCallback) *DeadLetterQueueConfig {
	c.callback = cb
	c.QueueConfig.callback = cb
	return c
}

func isDeadLetterQueueConfigEffective(c *DeadLetterQueueConfig) *DeadLetterQueueConfig {
	if c != nil {
		c.QueueConfig = *isQueueConfigEffective(&c.QueueConfig)

		if c.callback == nil {
			c.callback = NewNopDeadLetterQueueCallbackImpl()
		}
		c.QueueConfig.callback = c.callback
	} else {
		c = NewDeadLetterQueueConfig()
	}

	return c
}

// RateLimitingQueueConfig 定义限流队列配置。
type RateLimitingQueueConfig struct {
	DelayingQueueConfig
	callback RateLimitingQueueCallback
	limiter  Limiter
}

// NewRateLimitingQueueConfig 返回带默认值的限流队列配置。
func NewRateLimitingQueueConfig() *RateLimitingQueueConfig {
	return &RateLimitingQueueConfig{
		DelayingQueueConfig: *NewDelayingQueueConfig(),

		callback: NewNopRateLimitingQueueCallbackImpl(),

		limiter: NewNopRateLimiterImpl(),
	}
}

// WithCallback 设置回调，同步覆写各层嵌套回调。
func (c *RateLimitingQueueConfig) WithCallback(cb RateLimitingQueueCallback) *RateLimitingQueueConfig {
	c.callback = cb
	c.DelayingQueueConfig.callback = cb
	c.DelayingQueueConfig.QueueConfig.callback = cb

	return c
}

// WithLimiter 设置限流器实现。
func (c *RateLimitingQueueConfig) WithLimiter(limiter Limiter) *RateLimitingQueueConfig {
	c.limiter = limiter

	return c
}

// isRateLimitingQueueConfigEffective 补全限流队列配置默认值。
func isRateLimitingQueueConfigEffective(c *RateLimitingQueueConfig) *RateLimitingQueueConfig {
	if c != nil {
		c.DelayingQueueConfig.QueueConfig = *isQueueConfigEffective(&c.DelayingQueueConfig.QueueConfig)

		if c.callback == nil {
			c.callback = NewNopRateLimitingQueueCallbackImpl()
		}
		if c.DelayingQueueConfig.callback == nil {
			c.DelayingQueueConfig.callback = NewNopDelayingQueueCallbackImpl()
		}
		if c.DelayingQueueConfig.QueueConfig.callback == nil {
			c.DelayingQueueConfig.QueueConfig.callback = NewNopQueueCallbackImpl()
		}

		if c.limiter == nil {
			c.limiter = NewNopRateLimiterImpl()
		}
	} else {
		c = NewRateLimitingQueueConfig()
	}
	return c
}

// FairQueueConfig 定义公平队列配置。
type FairQueueConfig struct {
	QueueConfig
	keyFunc FairKeyFunc
	lanes   int
}

// NewFairQueueConfig 返回带默认值的公平队列配置。
func NewFairQueueConfig() *FairQueueConfig {
	return &FairQueueConfig{
		QueueConfig: *NewQueueConfig(),
		keyFunc:     defaultRetryKeyFunc,
		lanes:       defaultFairLanes,
	}
}

// WithKeyFunc 设置公平队列 key 生成函数，非基本类型入队必须自定义。
func (c *FairQueueConfig) WithKeyFunc(fn FairKeyFunc) *FairQueueConfig {
	c.keyFunc = fn
	return c
}

// WithLanes 设置 lane 数量，非 2 的幂会自动向上取整。
func (c *FairQueueConfig) WithLanes(lanes int) *FairQueueConfig {
	c.lanes = lanes
	return c
}

// defaultFairLanes 默认 lane 数量。
const defaultFairLanes = 64

// maxFairLanes lane 数量上限，超出时钳制到此值。
const maxFairLanes = 1 << (strconv.IntSize - 2)

// isFairQueueConfigEffective 补全公平队列配置默认值，lanes 非 2 的幂时自动向上取整。
func isFairQueueConfigEffective(c *FairQueueConfig) *FairQueueConfig {
	if c != nil {
		c.QueueConfig = *isQueueConfigEffective(&c.QueueConfig)

		if c.keyFunc == nil {
			c.keyFunc = defaultRetryKeyFunc
		}
		if c.lanes <= 0 {
			c.lanes = defaultFairLanes
		}
		if c.lanes&(c.lanes-1) != 0 {
			// 向上取整到最近 2 的幂；超出正 int 可表示范围时钳制到上限。
			if c.lanes > maxFairLanes {
				c.lanes = maxFairLanes
			} else {
				c.lanes = 1 << bits.Len64(uint64(c.lanes))
			}
		}
	} else {
		c = NewFairQueueConfig()
	}

	return c
}

// CoalescingQueueConfig 定义合并队列配置。
type CoalescingQueueConfig struct {
	QueueConfig
	callback CoalescingQueueCallback
	keyFunc  RetryKeyFunc
}

// NewCoalescingQueueConfig 返回带默认值的合并队列配置。
func NewCoalescingQueueConfig() *CoalescingQueueConfig {
	return &CoalescingQueueConfig{
		QueueConfig: *NewQueueConfig(),
		callback:    NewNopCoalescingQueueCallbackImpl(),
		keyFunc:     defaultRetryKeyFunc,
	}
}

// WithCallback 设置回调，同步覆写内嵌基础回调。
func (c *CoalescingQueueConfig) WithCallback(cb CoalescingQueueCallback) *CoalescingQueueConfig {
	c.callback = cb
	c.QueueConfig.callback = cb

	return c
}

// WithKeyFunc 设置合并 key 生成函数。
func (c *CoalescingQueueConfig) WithKeyFunc(fn RetryKeyFunc) *CoalescingQueueConfig {
	c.keyFunc = fn
	return c
}

// isCoalescingQueueConfigEffective 补全合并队列配置默认值。
func isCoalescingQueueConfigEffective(c *CoalescingQueueConfig) *CoalescingQueueConfig {
	if c == nil {
		c = NewCoalescingQueueConfig()
	}

	c.QueueConfig = *isQueueConfigEffective(&c.QueueConfig)

	if c.callback == nil {
		c.callback = NewNopCoalescingQueueCallbackImpl()
	}
	if c.keyFunc == nil {
		c.keyFunc = defaultRetryKeyFunc
	}
	c.QueueConfig.callback = c.callback

	return c
}

// ParkingLotQueueConfig 定义停车场队列配置。
type ParkingLotQueueConfig struct {
	QueueConfig
	callback ParkingLotQueueCallback
}

// NewParkingLotQueueConfig 返回带默认值的停车场队列配置。
func NewParkingLotQueueConfig() *ParkingLotQueueConfig {
	return &ParkingLotQueueConfig{
		QueueConfig: *NewQueueConfig(),
		callback:    NewNopParkingLotQueueCallbackImpl(),
	}
}

// WithCallback 设置回调，同步覆写内嵌基础回调。
func (c *ParkingLotQueueConfig) WithCallback(cb ParkingLotQueueCallback) *ParkingLotQueueConfig {
	c.callback = cb
	c.QueueConfig.callback = cb

	return c
}

// isParkingLotQueueConfigEffective 补全停车场队列配置默认值。
func isParkingLotQueueConfigEffective(c *ParkingLotQueueConfig) *ParkingLotQueueConfig {
	if c == nil {
		c = NewParkingLotQueueConfig()
	}

	c.QueueConfig = *isQueueConfigEffective(&c.QueueConfig)

	if c.callback == nil {
		c.callback = NewNopParkingLotQueueCallbackImpl()
	}
	c.QueueConfig.callback = c.callback

	return c
}

// BatchingQueueConfig 定义批处理队列配置。
type BatchingQueueConfig struct {
	QueueConfig
	callback     BatchingQueueCallback
	batchSize    int           // 批大小阈值
	batchTimeout time.Duration // 批窗口时长
}

// NewBatchingQueueConfig 返回带默认值的批处理队列配置。
func NewBatchingQueueConfig() *BatchingQueueConfig {
	return &BatchingQueueConfig{
		QueueConfig:  *NewQueueConfig(),
		callback:     NewNopBatchingQueueCallbackImpl(),
		batchSize:    100,
		batchTimeout: time.Second,
	}
}

// WithBatchSize 设置批大小阈值。
func (c *BatchingQueueConfig) WithBatchSize(size int) *BatchingQueueConfig {
	c.batchSize = size
	return c
}

// WithBatchTimeout 设置批窗口时长。
func (c *BatchingQueueConfig) WithBatchTimeout(timeout time.Duration) *BatchingQueueConfig {
	c.batchTimeout = timeout
	return c
}

// WithCallback 设置批处理队列回调（仅设外层，不同步内嵌基础回调）。
func (c *BatchingQueueConfig) WithCallback(cb BatchingQueueCallback) *BatchingQueueConfig {
	c.callback = cb
	return c
}

// isBatchingQueueConfigEffective 补全批处理队列配置默认值。
func isBatchingQueueConfigEffective(c *BatchingQueueConfig) *BatchingQueueConfig {
	if c == nil {
		c = NewBatchingQueueConfig()
	}

	c.QueueConfig = *isQueueConfigEffective(&c.QueueConfig)

	if c.callback == nil {
		c.callback = NewNopBatchingQueueCallbackImpl()
	}
	if c.batchSize <= 0 {
		c.batchSize = 100
	}
	if c.batchTimeout <= 0 {
		c.batchTimeout = time.Second
	}

	return c
}

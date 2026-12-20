package workqueue

import "time"

// queueCallbackImpl QueueCallback 空实现基类。
type queueCallbackImpl struct{}

// NewNopQueueCallbackImpl 返回空实现回调。
func NewNopQueueCallbackImpl() *queueCallbackImpl { return &queueCallbackImpl{} }

func (impl *queueCallbackImpl) OnPut(any)  {}
func (impl *queueCallbackImpl) OnGet(any)  {}
func (impl *queueCallbackImpl) OnDone(any) {}

// delayingQueueCallbackImpl DelayingQueueCallback 空实现。
type delayingQueueCallbackImpl struct{ queueCallbackImpl }

// NewNopDelayingQueueCallbackImpl 返回空实现延迟回调。
func NewNopDelayingQueueCallbackImpl() *delayingQueueCallbackImpl {
	return &delayingQueueCallbackImpl{}
}

func (impl *delayingQueueCallbackImpl) OnDelay(any, int64)     {}
func (impl *delayingQueueCallbackImpl) OnPullError(any, error) {}

// timerQueueCallbackImpl TimerQueueCallback 空实现。
type timerQueueCallbackImpl struct{ queueCallbackImpl }

// NewNopTimerQueueCallbackImpl 返回空实现定时回调。
func NewNopTimerQueueCallbackImpl() *timerQueueCallbackImpl {
	return &timerQueueCallbackImpl{}
}

func (impl *timerQueueCallbackImpl) OnSchedule(any, int64)      {}
func (impl *timerQueueCallbackImpl) OnScheduleError(any, error) {}

// priorityQueueCallbackImpl PriorityQueueCallback 空实现。
type priorityQueueCallbackImpl struct{ queueCallbackImpl }

// NewNopPriorityQueueCallbackImpl 返回空实现优先级回调。
func NewNopPriorityQueueCallbackImpl() *priorityQueueCallbackImpl {
	return &priorityQueueCallbackImpl{}
}

func (impl *priorityQueueCallbackImpl) OnPriority(any, int64) {}

// ratelimitingQueueCallbackImpl RateLimitingQueueCallback 空实现。
type ratelimitingQueueCallbackImpl struct{ delayingQueueCallbackImpl }

// NewNopRateLimitingQueueCallbackImpl 返回空实现限流回调。
func NewNopRateLimitingQueueCallbackImpl() *ratelimitingQueueCallbackImpl {
	return &ratelimitingQueueCallbackImpl{}
}

func (impl *ratelimitingQueueCallbackImpl) OnLimited(any) {}

// retryQueueCallbackImpl RetryQueueCallback 空实现。
type retryQueueCallbackImpl struct{ delayingQueueCallbackImpl }

// NewNopRetryQueueCallbackImpl 返回空实现重试回调。
func NewNopRetryQueueCallbackImpl() *retryQueueCallbackImpl {
	return &retryQueueCallbackImpl{}
}

func (impl *retryQueueCallbackImpl) OnRetry(any, int, time.Duration, error) {}
func (impl *retryQueueCallbackImpl) OnRetryExhausted(any, int, error)       {}
func (impl *retryQueueCallbackImpl) OnForget(any)                           {}

// deadLetterQueueCallbackImpl DeadLetterQueueCallback 空实现。
type deadLetterQueueCallbackImpl struct{ queueCallbackImpl }

// NewNopDeadLetterQueueCallbackImpl 返回空实现死信回调。
func NewNopDeadLetterQueueCallbackImpl() *deadLetterQueueCallbackImpl {
	return &deadLetterQueueCallbackImpl{}
}

func (impl *deadLetterQueueCallbackImpl) OnDead(*DeadLetter)               {}
func (impl *deadLetterQueueCallbackImpl) OnAckDead(*DeadLetter)            {}
func (impl *deadLetterQueueCallbackImpl) OnRequeueDead(*DeadLetter, Queue) {}

// leasedQueueCallbackImpl LeasedQueueCallback 空实现。
type leasedQueueCallbackImpl struct{ queueCallbackImpl }

// NewNopLeasedQueueCallbackImpl 返回空实现租约回调。
func NewNopLeasedQueueCallbackImpl() *leasedQueueCallbackImpl {
	return &leasedQueueCallbackImpl{}
}

func (impl *leasedQueueCallbackImpl) OnNack(any, error) {}

// coalescingQueueCallbackImpl CoalescingQueueCallback 空实现。
type coalescingQueueCallbackImpl struct{ queueCallbackImpl }

// NewNopCoalescingQueueCallbackImpl 返回空实现合并回调。
func NewNopCoalescingQueueCallbackImpl() *coalescingQueueCallbackImpl {
	return &coalescingQueueCallbackImpl{}
}

func (impl *coalescingQueueCallbackImpl) OnCoalesce(any, any) {}

// parkingLotQueueCallbackImpl ParkingLotQueueCallback 空实现。
type parkingLotQueueCallbackImpl struct{ queueCallbackImpl }

// NewNopParkingLotQueueCallbackImpl 返回空实现停车场回调。
func NewNopParkingLotQueueCallbackImpl() *parkingLotQueueCallbackImpl {
	return &parkingLotQueueCallbackImpl{}
}

func (impl *parkingLotQueueCallbackImpl) OnPark(any)   {}
func (impl *parkingLotQueueCallbackImpl) OnUnpark(any) {}

// batchingQueueCallbackImpl BatchingQueueCallback 空实现。
type batchingQueueCallbackImpl struct{ queueCallbackImpl }

// NewNopBatchingQueueCallbackImpl 返回空实现批处理回调。
func NewNopBatchingQueueCallbackImpl() *batchingQueueCallbackImpl {
	return &batchingQueueCallbackImpl{}
}

func (impl *batchingQueueCallbackImpl) OnBatch([]any, string) {}
func (impl *batchingQueueCallbackImpl) OnDiscard([]any)       {}

package workqueue

import "time"

// queueCallbackImpl QueueCallback Nop 实现，可嵌入派生回调类型。
type queueCallbackImpl struct{}

// NewNopQueueCallbackImpl 返回 QueueCallback 的 Nop 实现。
func NewNopQueueCallbackImpl() *queueCallbackImpl { return &queueCallbackImpl{} }

func (impl *queueCallbackImpl) OnPut(any)  {}
func (impl *queueCallbackImpl) OnGet(any)  {}
func (impl *queueCallbackImpl) OnDone(any) {}

// delayingQueueCallbackImpl DelayingQueueCallback Nop 实现。
type delayingQueueCallbackImpl struct{ queueCallbackImpl }

func NewNopDelayingQueueCallbackImpl() *delayingQueueCallbackImpl {
	return &delayingQueueCallbackImpl{}
}

func (impl *delayingQueueCallbackImpl) OnDelay(any, int64)     {}
func (impl *delayingQueueCallbackImpl) OnPullError(any, error) {}

// timerQueueCallbackImpl TimerQueueCallback Nop 实现。
type timerQueueCallbackImpl struct{ queueCallbackImpl }

func NewNopTimerQueueCallbackImpl() *timerQueueCallbackImpl {
	return &timerQueueCallbackImpl{}
}

func (impl *timerQueueCallbackImpl) OnSchedule(any, int64)      {}
func (impl *timerQueueCallbackImpl) OnScheduleError(any, error) {}

// priorityQueueCallbackImpl PriorityQueueCallback Nop 实现。
type priorityQueueCallbackImpl struct{ queueCallbackImpl }

func NewNopPriorityQueueCallbackImpl() *priorityQueueCallbackImpl {
	return &priorityQueueCallbackImpl{}
}

func (impl *priorityQueueCallbackImpl) OnPriority(any, int64) {}

// ratelimitingQueueCallbackImpl RateLimitingQueueCallback Nop 实现。
type ratelimitingQueueCallbackImpl struct{ delayingQueueCallbackImpl }

func NewNopRateLimitingQueueCallbackImpl() *ratelimitingQueueCallbackImpl {
	return &ratelimitingQueueCallbackImpl{}
}

func (impl *ratelimitingQueueCallbackImpl) OnLimited(any) {}

// retryQueueCallbackImpl RetryQueueCallback Nop 实现。
type retryQueueCallbackImpl struct{ delayingQueueCallbackImpl }

func NewNopRetryQueueCallbackImpl() *retryQueueCallbackImpl {
	return &retryQueueCallbackImpl{}
}

func (impl *retryQueueCallbackImpl) OnRetry(any, int, time.Duration, error) {}
func (impl *retryQueueCallbackImpl) OnRetryExhausted(any, int, error)       {}
func (impl *retryQueueCallbackImpl) OnForget(any)                           {}

// deadLetterQueueCallbackImpl DeadLetterQueueCallback Nop 实现。
type deadLetterQueueCallbackImpl struct{ queueCallbackImpl }

func NewNopDeadLetterQueueCallbackImpl() *deadLetterQueueCallbackImpl {
	return &deadLetterQueueCallbackImpl{}
}

func (impl *deadLetterQueueCallbackImpl) OnDead(*DeadLetter)               {}
func (impl *deadLetterQueueCallbackImpl) OnAckDead(*DeadLetter)            {}
func (impl *deadLetterQueueCallbackImpl) OnRequeueDead(*DeadLetter, Queue) {}

// leasedQueueCallbackImpl LeasedQueueCallback Nop 实现。
type leasedQueueCallbackImpl struct{ queueCallbackImpl }

func NewNopLeasedQueueCallbackImpl() *leasedQueueCallbackImpl {
	return &leasedQueueCallbackImpl{}
}

func (impl *leasedQueueCallbackImpl) OnNack(any, error) {}

// coalescingQueueCallbackImpl CoalescingQueueCallback Nop 实现。
type coalescingQueueCallbackImpl struct{ queueCallbackImpl }

func NewNopCoalescingQueueCallbackImpl() *coalescingQueueCallbackImpl {
	return &coalescingQueueCallbackImpl{}
}

func (impl *coalescingQueueCallbackImpl) OnCoalesce(any, any) {}

// parkingLotQueueCallbackImpl ParkingLotQueueCallback Nop 实现。
type parkingLotQueueCallbackImpl struct{ queueCallbackImpl }

func NewNopParkingLotQueueCallbackImpl() *parkingLotQueueCallbackImpl {
	return &parkingLotQueueCallbackImpl{}
}

func (impl *parkingLotQueueCallbackImpl) OnPark(any)   {}
func (impl *parkingLotQueueCallbackImpl) OnUnpark(any) {}

// batchingQueueCallbackImpl BatchingQueueCallback Nop 实现。
type batchingQueueCallbackImpl struct{ queueCallbackImpl }

func NewNopBatchingQueueCallbackImpl() *batchingQueueCallbackImpl {
	return &batchingQueueCallbackImpl{}
}

func (impl *batchingQueueCallbackImpl) OnBatch([]any, string) {}
func (impl *batchingQueueCallbackImpl) OnDiscard([]any)       {}

package workqueue

import (
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestRetryQueue_RetryAndRequeue(t *testing.T) {
	config := NewRetryQueueConfig().WithPolicy(NewExponentialRetryPolicy(50*time.Millisecond, 50*time.Millisecond, 3))
	q := NewRetryQueue(config)
	defer q.Shutdown()

	err := q.Put("task")
	assert.NoError(t, err)

	value, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "task", value)

	err = q.Retry(value, errors.New("failed"))
	assert.NoError(t, err)
	assert.Equal(t, 1, q.NumRequeues("task"))

	assert.Eventually(t, func() bool {
		v, getErr := q.Get()
		if getErr != nil {
			return false
		}
		return v == "task"
	}, 2*time.Second, 20*time.Millisecond)
}

func TestRetryQueue_RetryExhausted(t *testing.T) {
	config := NewRetryQueueConfig().WithPolicy(NewExponentialRetryPolicy(0, 0, 1))
	q := NewRetryQueue(config)
	defer q.Shutdown()

	err := q.Put("task")
	assert.NoError(t, err)

	value, err := q.Get()
	assert.NoError(t, err)

	err = q.Retry(value, errors.New("first failed"))
	assert.NoError(t, err)

	var ok bool
	assert.Eventually(t, func() bool {
		value, err = q.Get()
		ok = err == nil
		return ok
	}, 2*time.Second, 20*time.Millisecond)
	assert.True(t, ok)

	err = q.Retry(value, errors.New("second failed"))
	assert.ErrorIs(t, err, ErrRetryExhausted)
	assert.Equal(t, 0, q.NumRequeues("task"))
}

func TestRetryQueue_Forget(t *testing.T) {
	config := NewRetryQueueConfig().WithPolicy(NewExponentialRetryPolicy(0, 0, 3))
	q := NewRetryQueue(config)
	defer q.Shutdown()

	err := q.Put("task")
	assert.NoError(t, err)

	value, err := q.Get()
	assert.NoError(t, err)

	err = q.Retry(value, errors.New("failed"))
	assert.NoError(t, err)
	assert.Equal(t, 1, q.NumRequeues("task"))

	q.Forget("task")
	assert.Equal(t, 0, q.NumRequeues("task"))
}

func TestRetryQueue_EmptyRetryKey(t *testing.T) {
	config := NewRetryQueueConfig().
		WithKeyFunc(func(any) string { return "" }).
		WithPolicy(NewExponentialRetryPolicy(0, 0, 1))
	q := NewRetryQueue(config)
	defer q.Shutdown()

	err := q.Put("task")
	assert.NoError(t, err)

	value, err := q.Get()
	assert.NoError(t, err)

	err = q.Retry(value, errors.New("failed"))
	assert.ErrorIs(t, err, ErrRetryKeyEmpty)
}

// immediateRetryPolicy 始终返回零延迟。
type immediateRetryPolicy struct {
	maxRetries int
}

func (p *immediateRetryPolicy) NextDelay(_ any, attempt int, _ error) (time.Duration, bool) {
	if p.maxRetries >= 0 && attempt > p.maxRetries {
		return 0, false
	}
	return 0, true
}

// fixedDelayRetryPolicy 返回固定延迟。
type fixedDelayRetryPolicy struct {
	delay      time.Duration
	maxRetries int
}

func (p *fixedDelayRetryPolicy) NextDelay(_ any, attempt int, _ error) (time.Duration, bool) {
	if p.maxRetries >= 0 && attempt > p.maxRetries {
		return 0, false
	}
	return p.delay, true
}

// TestRetryQueue_Idempotent_RetryImmediate 幂等模式下 Retry 立即路径：元素重新入队可再次 Get。
func TestRetryQueue_Idempotent_RetryImmediate(t *testing.T) {
	config := NewRetryQueueConfig().WithPolicy(&immediateRetryPolicy{maxRetries: 3})
	config.WithValueIdempotent()
	q := NewRetryQueue(config)
	defer q.Shutdown()

	assert.NoError(t, q.Put("pay-callback"))

	value, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "pay-callback", value)

	err = q.Retry(value, errors.New("process failed"))
	assert.NoError(t, err, "Retry must succeed in idempotent mode (D2 immediate path)")

	requeued, err := waitQueueGet(t, q, time.Second)
	assert.NoError(t, err, "retried element must be gettable again")
	assert.Equal(t, "pay-callback", requeued)
}

// TestRetryQueue_Idempotent_RetryDelayed 幂等模式下 Retry 延迟路径：到期后可再次 Get。
func TestRetryQueue_Idempotent_RetryDelayed(t *testing.T) {
	config := NewRetryQueueConfig().WithPolicy(&fixedDelayRetryPolicy{delay: 30 * time.Millisecond, maxRetries: 3})
	config.WithValueIdempotent()
	q := NewRetryQueue(config)
	defer q.Shutdown()

	assert.NoError(t, q.Put("pay-callback-delay"))

	value, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "pay-callback-delay", value)

	err = q.Retry(value, errors.New("process failed"))
	assert.NoError(t, err)

	// 等待 puller 转运。
	requeued, err := waitQueueGet(t, q, 2*time.Second)
	assert.NoError(t, err, "delayed-retried element must be transported by puller and gettable again")
	assert.Equal(t, "pay-callback-delay", requeued)
}

// TestRetryQueue_Idempotent_RetryDelayed_DedupWithUserPut 延迟到期前用户 Put 同值，puller 转运时去重丢弃。
func TestRetryQueue_Idempotent_RetryDelayed_DedupWithUserPut(t *testing.T) {
	config := NewRetryQueueConfig().WithPolicy(&fixedDelayRetryPolicy{delay: 100 * time.Millisecond, maxRetries: 3})
	config.WithValueIdempotent()
	q := NewRetryQueue(config)
	defer q.Shutdown()

	assert.NoError(t, q.Put("dedup-case"))

	value, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "dedup-case", value)

	assert.NoError(t, q.Retry(value, errors.New("process failed")))

	// 用户重新 Put 同值。
	assert.NoError(t, q.Put("dedup-case"))

	requeued, err := waitQueueGet(t, q, 2*time.Second)
	assert.NoError(t, err)
	assert.Equal(t, "dedup-case", requeued)

	// 确认延迟项被去重丢弃。
	time.Sleep(600 * time.Millisecond)
	_, err = q.Get()
	assert.ErrorIs(t, err, ErrQueueIsEmpty, "discarded duplicate must not produce a second copy")
}

type testRetryQueueCallback struct {
	mu sync.Mutex

	retries   []any
	exhausted []any
	forgets   []any
}

func (c *testRetryQueueCallback) OnPut(any) {}

func (c *testRetryQueueCallback) OnGet(any) {}

func (c *testRetryQueueCallback) OnDone(any) {}

func (c *testRetryQueueCallback) OnDelay(any, int64) {}

func (c *testRetryQueueCallback) OnPullError(any, error) {}

func (c *testRetryQueueCallback) OnRetry(value any, _ int, _ time.Duration, _ error) {
	c.mu.Lock()
	c.retries = append(c.retries, value)
	c.mu.Unlock()
}

func (c *testRetryQueueCallback) OnRetryExhausted(value any, _ int, _ error) {
	c.mu.Lock()
	c.exhausted = append(c.exhausted, value)
	c.mu.Unlock()
}

func (c *testRetryQueueCallback) OnForget(value any) {
	c.mu.Lock()
	c.forgets = append(c.forgets, value)
	c.mu.Unlock()
}

// TestRetryQueue_DeadLetterBridge_Exhausted 验证重试耗尽时自动转入死信队列。
func TestRetryQueue_DeadLetterBridge_Exhausted(t *testing.T) {
	dlq := NewDeadLetterQueue(nil)
	defer dlq.Shutdown()

	config := NewRetryQueueConfig().
		WithPolicy(NewExponentialRetryPolicy(0, 0, 1)).
		WithDeadLetterQueue(dlq, "retry-main")
	q := NewRetryQueue(config)
	defer q.Shutdown()

	assert.NoError(t, q.Put("task"))

	value, err := q.Get()
	assert.NoError(t, err)
	assert.NoError(t, q.Retry(value, errors.New("first failed")))

	var ok bool
	assert.Eventually(t, func() bool {
		value, err = q.Get()
		ok = err == nil
		return ok
	}, 2*time.Second, 20*time.Millisecond)
	assert.True(t, ok)

	err = q.Retry(value, errors.New("second failed"))
	assert.ErrorIs(t, err, ErrRetryExhausted)

	letter, err := dlq.GetDead()
	assert.NoError(t, err, "exhausted value must land in the dead letter queue")
	assert.Equal(t, "task", letter.Payload)
	assert.Equal(t, "retry-main", letter.SourceQueue)
	assert.Equal(t, 2, letter.Attempts)
	assert.Equal(t, "second failed", letter.LastError)
	assert.NotEmpty(t, letter.ID)
	assert.False(t, letter.FailedAt.IsZero())
	assert.Nil(t, letter.Meta)
}

// TestRetryQueue_DeadLetterBridge_IDMonotonic 验证死信 ID 单调递增。
func TestRetryQueue_DeadLetterBridge_IDMonotonic(t *testing.T) {
	dlq := NewDeadLetterQueue(nil)
	defer dlq.Shutdown()

	config := NewRetryQueueConfig().
		WithPolicy(&fixedDelayRetryPolicy{delay: 5 * time.Millisecond, maxRetries: 1}).
		WithDeadLetterQueue(dlq, "retry-main")
	q := NewRetryQueue(config)
	defer q.Shutdown()

	const rounds = 3
	prev := uint64(0)
	for r := 0; r < rounds; r++ {
		assert.NoError(t, q.Put("task"))

		value, err := q.Get()
		assert.NoError(t, err)
		assert.NoError(t, q.Retry(value, errors.New("transient")))

		var ok bool
		assert.Eventually(t, func() bool {
			value, err = q.Get()
			ok = err == nil
			return ok
		}, 2*time.Second, 5*time.Millisecond)
		assert.True(t, ok)

		assert.ErrorIs(t, q.Retry(value, errors.New("fatal")), ErrRetryExhausted)

		letter, err := dlq.GetDead()
		assert.NoError(t, err)

		id, err := strconv.ParseUint(letter.ID, 36, 64)
		assert.NoError(t, err, "dead letter ID must be base36 encoded")
		assert.Greater(t, id, prev, "IDs must be strictly increasing across exhaustions")
		prev = id
	}
}

// dlqInspectingCallback 记录耗尽时死信队列长度。
type dlqInspectingCallback struct {
	dlq          Queue
	lenAtExhaust int
	exhaustCalls int
}

func (c *dlqInspectingCallback) OnPut(any)                              {}
func (c *dlqInspectingCallback) OnGet(any)                              {}
func (c *dlqInspectingCallback) OnDone(any)                             {}
func (c *dlqInspectingCallback) OnDelay(any, int64)                     {}
func (c *dlqInspectingCallback) OnPullError(any, error)                 {}
func (c *dlqInspectingCallback) OnRetry(any, int, time.Duration, error) {}
func (c *dlqInspectingCallback) OnForget(any)                           {}

func (c *dlqInspectingCallback) OnRetryExhausted(any, int, error) {
	c.exhaustCalls++
	c.lenAtExhaust = c.dlq.Len()
}

// TestRetryQueue_DeadLetterBridge_AfterExhaustedCallback 验证 PutDead 发生在 OnRetryExhausted 回调之后。
func TestRetryQueue_DeadLetterBridge_AfterExhaustedCallback(t *testing.T) {
	dlq := NewDeadLetterQueue(nil)
	defer dlq.Shutdown()

	callback := &dlqInspectingCallback{dlq: dlq}
	config := NewRetryQueueConfig().
		WithPolicy(&fixedDelayRetryPolicy{delay: 5 * time.Millisecond, maxRetries: 1}).
		WithCallback(callback).
		WithDeadLetterQueue(dlq, "retry-main")
	q := NewRetryQueue(config)
	defer q.Shutdown()

	assert.NoError(t, q.Put("task"))

	value, err := q.Get()
	assert.NoError(t, err)
	assert.NoError(t, q.Retry(value, errors.New("transient")))

	var ok bool
	assert.Eventually(t, func() bool {
		value, err = q.Get()
		ok = err == nil
		return ok
	}, 2*time.Second, 5*time.Millisecond)
	assert.True(t, ok)

	err = q.Retry(value, errors.New("fatal"))
	assert.ErrorIs(t, err, ErrRetryExhausted)

	assert.Equal(t, 1, callback.exhaustCalls)
	assert.Equal(t, 0, callback.lenAtExhaust, "letter must not be in DLQ before OnRetryExhausted returns")
	assert.Equal(t, 1, dlq.Len(), "letter must be in DLQ after Retry returns")
}

// TestRetryQueue_DeadLetterBridge_PutDeadFailure 验证 PutDead 失败时 Retry 仍返回 ErrRetryExhausted，回调仍触发。
func TestRetryQueue_DeadLetterBridge_PutDeadFailure(t *testing.T) {
	dlq := NewDeadLetterQueue(nil)
	dlq.Shutdown() // 使 PutDead 失败

	callback := &testRetryQueueCallback{}
	config := NewRetryQueueConfig().
		WithPolicy(&fixedDelayRetryPolicy{delay: 5 * time.Millisecond, maxRetries: 1}).
		WithCallback(callback).
		WithDeadLetterQueue(dlq, "retry-main")
	q := NewRetryQueue(config)
	defer q.Shutdown()

	assert.NoError(t, q.Put("task"))

	value, err := q.Get()
	assert.NoError(t, err)
	assert.NoError(t, q.Retry(value, errors.New("transient")))

	var ok bool
	assert.Eventually(t, func() bool {
		value, err = q.Get()
		ok = err == nil
		return ok
	}, 2*time.Second, 5*time.Millisecond)
	assert.True(t, ok)

	err = q.Retry(value, errors.New("fatal"))
	assert.ErrorIs(t, err, ErrRetryExhausted, "Retry must keep returning ErrRetryExhausted when PutDead fails")

	callback.mu.Lock()
	assert.Equal(t, []any{"task"}, callback.exhausted, "OnRetryExhausted must fire even when PutDead fails")
	callback.mu.Unlock()
	assert.Equal(t, 0, dlq.Len(), "no letter can land in a closed DLQ")
}

// TestRetryQueue_RetryExhausted_WithoutDLQ 未配置死信时耗尽路径：attempts 归零，队列继续可用。
func TestRetryQueue_RetryExhausted_WithoutDLQ(t *testing.T) {
	config := NewRetryQueueConfig().WithPolicy(NewExponentialRetryPolicy(0, 0, 1))
	q := NewRetryQueue(config)
	defer q.Shutdown()

	assert.NoError(t, q.Put("task"))

	value, err := q.Get()
	assert.NoError(t, err)
	assert.NoError(t, q.Retry(value, errors.New("first failed")))

	var ok bool
	assert.Eventually(t, func() bool {
		value, err = q.Get()
		ok = err == nil
		return ok
	}, 2*time.Second, 20*time.Millisecond)
	assert.True(t, ok)

	err = q.Retry(value, errors.New("second failed"))
	assert.ErrorIs(t, err, ErrRetryExhausted)
	assert.Equal(t, 0, q.NumRequeues("task"))

	// 耗尽后可重新走重试周期。
	assert.NoError(t, q.Put("task"))
	value, err = q.Get()
	assert.NoError(t, err)
	assert.NoError(t, q.Retry(value, errors.New("new round")))
	assert.Equal(t, 1, q.NumRequeues("task"))
}

// zeroDelayPolicy 零延迟策略：attempt > 2 时拒绝。
type zeroDelayPolicy struct{}

func (p *zeroDelayPolicy) NextDelay(_ any, attempt int, _ error) (time.Duration, bool) {
	if attempt > 2 {
		return 0, false
	}
	return 0, true
}

// TestRetryQueue_ZeroDelayPolicy_AttemptsAccumulate 零延迟下 attempts 逐次累积，第 3 次耗尽并重置。
func TestRetryQueue_ZeroDelayPolicy_AttemptsAccumulate(t *testing.T) {
	config := NewRetryQueueConfig().WithPolicy(&zeroDelayPolicy{})
	q := NewRetryQueue(config)
	defer q.Shutdown()

	assert.NoError(t, q.Put("task"))

	value, err := q.Get()
	assert.NoError(t, err)

	assert.NoError(t, q.Retry(value, errors.New("fail-1")))
	assert.Equal(t, 1, q.NumRequeues("task"), "attempts must accumulate on the immediate path")

	value, err = q.Get()
	assert.NoError(t, err)

	assert.NoError(t, q.Retry(value, errors.New("fail-2")))
	assert.Equal(t, 2, q.NumRequeues("task"))

	value, err = q.Get()
	assert.NoError(t, err)

	err = q.Retry(value, errors.New("fail-3"))
	assert.ErrorIs(t, err, ErrRetryExhausted)
	assert.Equal(t, 0, q.NumRequeues("task"), "exhaustion must reset attempts")
}

// TestRetryQueue_ZeroDelayPolicy_ExhaustsInsteadOfRetryingForever 零延迟策略必然耗尽，不无限重试。
func TestRetryQueue_ZeroDelayPolicy_ExhaustsInsteadOfRetryingForever(t *testing.T) {
	config := NewRetryQueueConfig().WithPolicy(&zeroDelayPolicy{})
	q := NewRetryQueue(config)
	defer q.Shutdown()

	assert.NoError(t, q.Put("task"))

	const maxCalls = 10
	exhausted := false
	for i := 0; i < maxCalls; i++ {
		value, err := q.Get()
		assert.NoError(t, err)

		err = q.Retry(value, errors.New("keep failing"))
		if errors.Is(err, ErrRetryExhausted) {
			exhausted = true
			assert.Equal(t, 3, i+1, "must exhaust exactly at the third Retry call")
			break
		}
		assert.NoError(t, err)
	}
	assert.True(t, exhausted, "zero-delay policy must exhaust; infinite retry detected")
}

// TestRetryQueue_ZeroDelayPolicy_DeadLetterBridge 零延迟耗尽时死信桥正常触发。
func TestRetryQueue_ZeroDelayPolicy_DeadLetterBridge(t *testing.T) {
	dlq := NewDeadLetterQueue(nil)
	defer dlq.Shutdown()

	config := NewRetryQueueConfig().
		WithPolicy(&zeroDelayPolicy{}).
		WithDeadLetterQueue(dlq, "retry-main")
	q := NewRetryQueue(config)
	defer q.Shutdown()

	assert.NoError(t, q.Put("task"))

	for i := 0; i < 2; i++ {
		value, err := q.Get()
		assert.NoError(t, err)
		assert.NoError(t, q.Retry(value, errors.New("transient")))
	}

	value, err := q.Get()
	assert.NoError(t, err)
	assert.ErrorIs(t, q.Retry(value, errors.New("fatal")), ErrRetryExhausted)

	letter, err := dlq.GetDead()
	if !assert.NoError(t, err, "zero-delay exhaustion must reach the dead letter bridge") {
		return
	}
	assert.Equal(t, "task", letter.Payload)
	assert.Equal(t, "retry-main", letter.SourceQueue)
	assert.Equal(t, 3, letter.Attempts)
	assert.Equal(t, "fatal", letter.LastError)
}

func TestRetryQueue_Callback(t *testing.T) {
	callback := &testRetryQueueCallback{}
	config := NewRetryQueueConfig().
		WithCallback(callback).
		WithPolicy(NewExponentialRetryPolicy(0, 0, 1))
	q := NewRetryQueue(config)
	defer q.Shutdown()

	err := q.Put("task")
	assert.NoError(t, err)

	value, err := q.Get()
	assert.NoError(t, err)

	err = q.Retry(value, errors.New("failed"))
	assert.NoError(t, err)

	var ok bool
	assert.Eventually(t, func() bool {
		value, err = q.Get()
		ok = err == nil
		return ok
	}, 2*time.Second, 20*time.Millisecond)
	assert.True(t, ok)
	err = q.Retry(value, errors.New("failed-again"))
	assert.ErrorIs(t, err, ErrRetryExhausted)

	q.Forget("task")

	callback.mu.Lock()
	defer callback.mu.Unlock()
	assert.Equal(t, []any{"task"}, callback.retries)
	assert.Equal(t, []any{"task"}, callback.exhausted)
	assert.Equal(t, []any{"task"}, callback.forgets)
}

// TestRetryQueue_RequeueCounts 验证 RequeueCounts 返回 attempts 快照。
func TestRetryQueue_RequeueCounts(t *testing.T) {
	config := NewRetryQueueConfig().WithPolicy(NewExponentialRetryPolicy(0, 0, 3))
	q := NewRetryQueue(config)
	defer q.Shutdown()

	assert.NoError(t, q.Put("task-a"))
	assert.NoError(t, q.Put("task-b"))

	value, err := q.Get()
	assert.NoError(t, err)
	assert.NoError(t, q.Retry(value, errors.New("fail")))

	value, err = q.Get()
	assert.NoError(t, err)
	assert.NoError(t, q.Retry(value, errors.New("fail")))
	assert.NoError(t, q.Retry(value, errors.New("fail-again")))

	counts := q.RequeueCounts()
	keyA := fmt.Sprintf("%T:%#v", "task-a", "task-a")
	keyB := fmt.Sprintf("%T:%#v", "task-b", "task-b")
	assert.Len(t, counts, 2)
	assert.Equal(t, 1, counts[keyA], "key must be the default RetryKeyFunc output, not the raw value")
	assert.Equal(t, 2, counts[keyB])
}

// TestRetryQueue_RequeueCounts_CustomKeyFunc 自定义 key 函数时 map key 正确。
func TestRetryQueue_RequeueCounts_CustomKeyFunc(t *testing.T) {
	config := NewRetryQueueConfig().
		WithPolicy(NewExponentialRetryPolicy(0, 0, 3)).
		WithKeyFunc(func(value any) string { return "custom-" + value.(string) })
	q := NewRetryQueue(config)
	defer q.Shutdown()

	assert.NoError(t, q.Put("task"))

	value, err := q.Get()
	assert.NoError(t, err)
	assert.NoError(t, q.Retry(value, errors.New("fail")))

	counts := q.RequeueCounts()
	assert.Len(t, counts, 1)
	assert.Equal(t, 1, counts["custom-task"])
}

// TestRetryQueue_RequeueCounts_EmptyAndCopyMutation 快照为副本，篡改不影响内部状态。
func TestRetryQueue_RequeueCounts_EmptyAndCopyMutation(t *testing.T) {
	config := NewRetryQueueConfig().WithPolicy(NewExponentialRetryPolicy(0, 0, 3))
	q := NewRetryQueue(config)
	defer q.Shutdown()

	empty := q.RequeueCounts()
	assert.NotNil(t, empty)
	empty["probe"] = 42

	assert.NoError(t, q.Put("task"))

	value, err := q.Get()
	assert.NoError(t, err)
	assert.NoError(t, q.Retry(value, errors.New("fail")))

	counts := q.RequeueCounts()
	for key := range counts {
		counts[key] = 999
	}
	counts["injected"] = 7

	fresh := q.RequeueCounts()
	key := fmt.Sprintf("%T:%#v", "task", "task")
	assert.Len(t, fresh, 1)
	assert.Equal(t, 1, fresh[key], "mutating the snapshot must not affect internal attempts")
}

// TestRetryQueue_RequeueCounts_SnapshotDetached 快照脱锁，并发操作不被阻塞。
func TestRetryQueue_RequeueCounts_SnapshotDetached(t *testing.T) {
	config := NewRetryQueueConfig().WithPolicy(NewExponentialRetryPolicy(0, 0, -1))
	q := NewRetryQueue(config)
	defer q.Shutdown()

	stop := make(chan struct{})
	trafficDone := make(chan struct{})
	go func() {
		defer close(trafficDone)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if q.Put(i) == nil {
				if value, err := q.Get(); err == nil {
					_ = q.Retry(value, errors.New("transient"))
					q.Forget(value)
				}
			}
		}
	}()

	snapDone := make(chan struct{})
	go func() {
		defer close(snapDone)
		for i := 0; i < 200; i++ {
			_ = q.RequeueCounts()
		}
	}()

	select {
	case <-snapDone:
	case <-time.After(3 * time.Second):
		close(stop)
		<-trafficDone
		t.Fatal("RequeueCounts blocked while concurrent Retry/Forget traffic is running")
	}

	close(stop)
	<-trafficDone
}

// TestRetryQueue_PutFailure_NoAttemptDrift 幂等模式下 Retry 内层 Put 失败时 attempts 不漂移。
func TestRetryQueue_PutFailure_NoAttemptDrift(t *testing.T) {
	config := NewRetryQueueConfig().WithPolicy(&immediateRetryPolicy{maxRetries: 5})
	config.WithValueIdempotent()
	q := NewRetryQueue(config)
	defer q.Shutdown()

	assert.NoError(t, q.Put("task"))

	value, err := q.Get()
	assert.NoError(t, err)
	assert.Equal(t, "task", value)

	// 第一次 Retry，attempts=1。
	assert.NoError(t, q.Retry(value, errors.New("fail-1")))
	assert.Equal(t, 1, q.NumRequeues("task"))

	// 第二次 Retry：元素已在队，Put 返回 ErrElementAlreadyExist。
	err = q.Retry(value, errors.New("fail-2"))
	assert.ErrorIs(t, err, ErrElementAlreadyExist)

	// 失败的 Retry 不得漂移计数。
	assert.Equal(t, 1, q.NumRequeues("task"), "failed Put must roll back the claimed attempt (#8a drift)")

	key := fmt.Sprintf("%T:%#v", "task", "task")
	counts := q.RequeueCounts()
	assert.Equal(t, 1, counts[key], "RequeueCounts must not leak the rolled-back attempt")
}

// barrierExhaustPolicy 并发耗尽测试策略：阻塞到所有调用方进入耗尽决策点后统一放行。
type barrierExhaustPolicy struct {
	expected int
	release  chan struct{}

	mu    sync.Mutex
	calls int
}

func (p *barrierExhaustPolicy) NextDelay(_ any, attempt int, _ error) (time.Duration, bool) {
	if attempt <= 1 {
		return 0, true
	}

	p.mu.Lock()
	p.calls++
	last := p.calls == p.expected
	p.mu.Unlock()
	if last {
		close(p.release)
	}
	<-p.release

	return 0, false
}

// TestRetryQueue_ConcurrentExhaustion_FiresExactlyOnce 并发耗尽时副作用恰好触发一次。
func TestRetryQueue_ConcurrentExhaustion_FiresExactlyOnce(t *testing.T) {
	const n = 8

	dlq := NewDeadLetterQueue(nil)
	defer dlq.Shutdown()

	policy := &barrierExhaustPolicy{expected: n, release: make(chan struct{})}
	callback := &testRetryQueueCallback{}
	config := NewRetryQueueConfig().
		WithPolicy(policy).
		WithCallback(callback).
		WithDeadLetterQueue(dlq, "retry-main")
	q := NewRetryQueue(config)
	defer q.Shutdown()

	assert.NoError(t, q.Put("task"))
	value, err := q.Get()
	assert.NoError(t, err)

	// 预置 attempts=1。
	assert.NoError(t, q.Retry(value, errors.New("transient")))
	assert.Equal(t, 1, q.NumRequeues("task"))

	// 并发 Retry 同时进入耗尽分支。
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = q.Retry("task", errors.New("fatal"))
		}(i)
	}
	wg.Wait()

	for i := 0; i < n; i++ {
		assert.ErrorIs(t, errs[i], ErrRetryExhausted, "every concurrent exhausted Retry must return ErrRetryExhausted")
	}

	callback.mu.Lock()
	assert.Len(t, callback.exhausted, 1, "OnRetryExhausted must fire exactly once under concurrent retries (#8b)")
	callback.mu.Unlock()

	assert.Equal(t, 1, dlq.Len(), "exactly one dead letter must be produced (#8b)")
	assert.Equal(t, 0, q.NumRequeues("task"), "exhaustion must reset attempts exactly once")
}

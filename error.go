package workqueue

import (
	"errors"
)

var (
	ErrQueueIsClosed        = errors.New("queue is shutting down") // 已关闭或正在关闭
	ErrQueueIsEmpty         = errors.New("queue is empty")         // 无可用元素
	ErrElementIsNil         = errors.New("element is nil")         // 入队元素为 nil
	ErrElementAlreadyExist  = errors.New("element already exist")  // 幂等模式下重复入队
	ErrInvalidQueueCapacity = errors.New("invalid queue capacity") // 容量非法
	ErrInvalidLeaseDuration = errors.New("invalid lease duration") // 租约时长非法
	ErrLeaseNotFound        = errors.New("lease not found")        // 租约不存在或已过期
	ErrRetryExhausted       = errors.New("retry exhausted")        // 重试耗尽
	ErrRetryKeyEmpty        = errors.New("retry key is empty")     // retry key 为空
	ErrInvalidDeadLetter    = errors.New("invalid dead letter")    // 死信配置非法
	ErrInvalidTargetQueue   = errors.New("invalid target queue")   // 回放目标队列非法
	ErrElementNotProcessing = errors.New("element not processing") // 幂等 Park: 元素非处理态
)

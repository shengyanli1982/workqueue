// Package workqueue 提供生产级工作队列库，涵盖从简单 FIFO 到复杂调度场景的完整队列族。
//
// 队列类型：
//
//   - Queue：基础 FIFO 队列，支持幂等入队与阻塞消费
//   - DelayingQueue：延迟队列，元素按指定延迟时间到期后入队
//   - PriorityQueue：优先级队列，按优先级高低排序消费
//   - RateLimitingQueue：限流队列，基于 Limiter 策略控制入队速率
//   - RetryQueue：重试队列，失败元素按 RetryPolicy 策略自动重试
//   - DeadLetterQueue：死信队列，收集重试耗尽或不可恢复的失败元素
//   - LeasedQueue：租约队列，消费方获取带租约的元素，超时未确认自动回队
//   - BoundedBlockingQueue：有界阻塞队列，固定容量，满时阻塞生产者、空时阻塞消费者
//   - TimerQueue：定时队列，按绝对时间点或相对时长调度入队
//   - LIFOQueue：后进先出队列（别名 Stack），最近入队的元素最先被消费
//   - CircularQueue：环形队列（别名 RingBuffer），固定容量，满时覆盖最旧元素
//   - DoubleEndedQueue：双端队列（别名 Deque），支持 PutFront 队首插入与 GetBack 队尾弹出
//   - FairQueue：公平队列，按 key 划分 lane，同 key FIFO、跨 key round-robin，防止单一 key 洪泛饿死其他 key
//   - CoalescingQueue：合并队列，同 key 重复 Put 折叠为一个待处理元素，值 latest-wins
//   - ParkingLotQueue：停车场队列，Park 将处理中元素暂停，Unpark 恢复至队尾；纯信号驱动，无定时器与后台协程
//   - BatchingQueue：批处理队列，元素按 size/timeout/手动 Flush 触发条件成批投递，Get/Done 以整批为单位
//
// 核心设计理念：
//
//   - 幂等语义：开启 WithValueIdempotent 后，相同值不会被重复入队。
//     大部分队列均支持；少数队列因内部结构不兼容，构造时 panic 拒绝（fail-fast）
//   - 优雅关停：所有队列均支持 Shutdown 立即关停与 ShutdownWithDrain 等待在途项处理完毕
//   - drain 窗口正确性协议：所有 Put 路径须消除 drain 置位期间的 TOCTOU 竞态，
//     防止数据在排空过程中被静默丢弃。按队列内部结构采用不同策略关闭该窗口，
//     这是保证 ShutdownWithDrain 契约正确性的必要开销
//   - 阻塞消费：通过 GetWithContext 或 BoundedBlockingQueue 实现生产者-消费者模型的自然阻塞
//   - 回调驱动：每种队列类型提供对应的 Callback 接口，覆盖全生命周期事件
//
// 快速示例：
//
//	q := workqueue.NewQueue(workqueue.NewQueueConfig().WithValueIdempotent())
//	defer q.Shutdown()
//
//	_ = q.Put("task-1")
//	value, err := q.Get()
//	if err == nil {
//	    // 处理 value
//	    q.Done(value)
//	}
package workqueue

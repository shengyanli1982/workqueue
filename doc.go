// Package workqueue 提供生产级工作队列库，涵盖从简单 FIFO 到复杂调度场景的完整队列族。
//
// 队列类型：
//
//   - Queue：基础 FIFO 队列，支持幂等入队与阻塞消费
//   - DelayingQueue：延迟队列，元素按指定延迟时间到期后入队
//   - PriorityQueue：优先级队列，按优先级高低排序消费（不支持幂等配置，构造时 panic 拒绝）
//   - RateLimitingQueue：限流队列，基于 Limiter 策略控制入队速率
//   - RetryQueue：重试队列，失败元素按 RetryPolicy 策略自动重试
//   - DeadLetterQueue：死信队列，收集重试耗尽或不可恢复的失败元素
//   - LeasedQueue：租约队列，消费方获取带租约的元素，超时未确认自动回队
//   - BoundedBlockingQueue：有界阻塞队列，固定容量、满时阻塞生产者、空时阻塞消费者（不支持幂等配置，构造时 panic 拒绝）
//   - TimerQueue：定时队列，按绝对时间点或相对时长调度入队
//   - LIFOQueue：后进先出队列（别名 Stack），最近入队的元素最先被消费
//   - CircularQueue：环形队列，固定容量、满时覆盖最旧元素（不支持幂等配置，构造时 panic 拒绝）
//   - DoubleEndedQueue：双端队列（别名 Deque），支持 PutFront 队首插入与 GetBack 队尾弹出
//   - FairQueue：公平队列，按 key 划分 lane，同 key FIFO、跨 key round-robin，防止单一 key 洪泛饿死其他 key
//   - CoalescingQueue：合并队列，同 key 重复 Put 折叠为队内至多一个待处理元素，值 latest-wins 并保持首次入队位置（不支持幂等配置，构造时 panic 拒绝）
//   - ParkingLotQueue：停车场队列，外部信号驱动的显式 Park（处理中元素停入停车场）/Unpark（点名搬回队尾）；不计失败、无定时器、无后台协程，与 Retry（失败驱动）/Delaying（时间驱动）/Leased（超时驱动）正交边界，停放项不阻塞优雅关停
//   - BatchingQueue：批处理队列，Put 元素先进待批缓冲，size/timeout（首元素开窗）/手动 Flush 任一触发后整批（[]any）作为单元素投递内层，Get/Done 以整批为单位；两级关停——Shutdown 立即关停丢弃 pending 并计数（DiscardedPending），ShutdownWithDrain 先强制成批（trigger="drain"）再排空不丢数据（不支持幂等配置，构造时 panic 拒绝）
//
// 核心设计理念：
//
//   - 幂等语义：开启 WithValueIdempotent 后，相同值不会被重复入队。
//     支持范围为复用基础队列幂等簿记的队列（Queue/LIFOQueue/DoubleEndedQueue/
//     FairQueue/ParkingLotQueue/RetryQueue/LeasedQueue/DeadLetterQueue/TimerQueue
//     等）；BoundedBlockingQueue、PriorityQueue、CircularQueue、CoalescingQueue
//     与 BatchingQueue 因结构不兼容（信号量令牌配对/堆序无法与挂起标记、
//     Done 重入队协同/环形覆盖会使被逐出值滞留在幂等 pending 集合中/
//     折叠原位换值与全值去重失同步/批值 []any 不可比较），
//     构造时 panic 拒绝该配置（fail-fast）
//   - 优雅关停：所有队列均支持 Shutdown 立即关停与 ShutdownWithDrain 等待在途项处理完毕
//   - drain 窗口正确性协议：所有 Put 路径须关闭"锁外快速检查通过后停摆、drain 置位后
//     偷渡入容器、再被 closeNow 静默丢弃"的 TOCTOU 窗口，按结构分三族：
//     ①锁内 draining 复查（queueImpl/deque/coalescing/parking_lot/priority，
//     容器即锁内结构，一次 atomic load，plain 路径 <3%）；
//     ②inTransit 计数协议（timer/delaying/leased 直通路径，持锁跨 inner.Put 会使
//     用户回调持锁触发、违反回调锁纪律，故以 SC 原子 Dekker 式增计数→复查→减计数，
//     直通路径串行 +8~14ns/op：DelayingQueue_PutAndGet +29~35%、
//     TimerQueue_PutAtGet +15.2%、12 worker 并行 +13~28%，因 inTransit 单缓存线竞争）；
//     ③内层 draining 置位复用（bounded/DLQ，无路径依赖 drain 期间 inner.Put 成功，
//     置位无副作用）。该成本是消除"排空窗口 Put 静默丢数据"（违反
//     ShutdownWithDrain/DrainingQueue 契约）的正确性对价，经评估接受；勿以合并原子字/
//     分片计数收回（收益 3-6ns，并发协议风险不对称），该开销不是性能退化。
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

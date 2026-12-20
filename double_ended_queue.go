package workqueue

import (
	lst "github.com/shengyanli1982/workqueue/v2/internal/container/list"
)

// doubleEndedQueueImpl 双端队列实现：嵌入 *queueImpl 复用基础队列的全部能力
// （幂等簿记、阻塞消费、优雅关停），并额外持有类型化 list 引用以支持队首插入
// 与队尾弹出（持有类型化容器引用的先例为 priorityQueueImpl.sorting）。
//
// 外层 list 字段（深度 0）遮蔽嵌入 queueImpl.list（container，深度 1），二者
// 指向同一底层链表：queueImpl.Put/Get 经 container 走 PushBack/PopFront（FIFO），
// PutFront/GetBack 经类型化 list 走 PushFront/PopBack（双端）。
type doubleEndedQueueImpl struct {
	*queueImpl
	list *lst.List
}

// NewDoubleEndedQueue 创建双端队列。复用 newQueue 与基础 queueImpl，
// 容器采用 wrapInternalList，并保留同一链表的类型化引用供双端操作。
// 幂等模式完全支持（PutFront/GetBack 与 Put/Get 共享同一套簿记）。
func NewDoubleEndedQueue(config *QueueConfig) DoubleEndedQueue {
	pool := lst.NewNodePool()
	l := lst.New()

	impl := &doubleEndedQueueImpl{list: l}
	impl.queueImpl = newQueue(&wrapInternalList{List: l}, pool, config)

	return impl
}

// NewDeque 创建双端队列（Deque），等价于 NewDoubleEndedQueue。
func NewDeque(config *QueueConfig) Deque {
	return NewDoubleEndedQueue(config)
}

// PutFront 将元素插入队首。逐行镜像 queueImpl.Put 的幂等/非幂等双路径与锁纪律，
// 唯一差异是入队方向为队首（list.PushFront）。锁内复查 closed 防止关停窗口丢失；
// 入队后唤醒阻塞消费者，出锁后触发 OnPut 回调。
// 幂等模式下元素处于处理中时，PutFront 仅打挂起标记，Done 重入队统一
// 追加至队尾（前插语义在该路径退化）。
func (q *doubleEndedQueueImpl) PutFront(value any) error {

	if q.IsClosed() || q.draining.Load() {
		return ErrQueueIsClosed
	}

	if value == nil {
		return ErrElementIsNil
	}

	if q.config.idempotent {
		// 锁外取节点，拒绝路径在锁外归还池，缩短临界区。
		last := q.elementpool.Get()
		last.Value = value
		q.lock.Lock()
		if q.closed.Load() {
			q.lock.Unlock()
			q.elementpool.Put(last)
			return ErrQueueIsClosed
		}
		if q.processing.Contains(value) {
			// 元素处理中：打挂起标记，真实重入队推迟到 Done 时完成。
			q.state.TryAdd(value)
			q.lock.Unlock()
			q.elementpool.Put(last)
		} else {
			if !q.state.TryAdd(value) {
				q.lock.Unlock()
				q.elementpool.Put(last)
				return ErrElementAlreadyExist
			}
			q.list.PushFront(last)
			q.notifyWaitersLocked()
			q.lock.Unlock()
		}
	} else {
		last := q.elementpool.Get()
		last.Value = value
		q.lock.Lock()
		if q.closed.Load() {
			q.lock.Unlock()
			q.elementpool.Put(last)
			return ErrQueueIsClosed
		}
		q.list.PushFront(last)
		q.notifyWaitersLocked()
		q.lock.Unlock()
	}

	q.config.callback.OnPut(value)
	return nil
}

// GetBack 非阻塞弹出队尾元素。逐行镜像 queueImpl.Get 与 popLocked 的簿记
// （幂等：state.TryRemove + processing.TryAdd；非幂等：drainTracking 时 inFlight 计数），
// 唯一差异是弹出方向为队尾（list.PopBack）。队列空返回 ErrQueueIsEmpty，
// 关停返回 ErrQueueIsClosed；出锁后归还节点并触发 OnGet 回调。
func (q *doubleEndedQueueImpl) GetBack() (any, error) {

	if q.IsClosed() {
		return nil, ErrQueueIsClosed
	}

	q.lock.Lock()

	if q.list.Len() == 0 {
		q.lock.Unlock()
		return nil, ErrQueueIsEmpty
	}

	back := q.list.PopBack()
	value := back.Value

	if q.config.idempotent {
		q.state.TryRemove(value)
		q.processing.TryAdd(value)
	} else if q.trackInFlight {
		q.inFlight.Add(1)
	}

	q.lock.Unlock()

	q.elementpool.Put(back)

	q.config.callback.OnGet(value)

	return value, nil
}

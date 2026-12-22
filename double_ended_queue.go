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

// NewDoubleEndedQueue 创建双端队列，支持队首插入与队尾弹出。
// 幂等簿记、节点复用等能力与基础队列共享。
func NewDoubleEndedQueue(config *QueueConfig) DoubleEndedQueue {
	l := lst.New()

	impl := &doubleEndedQueueImpl{list: l}
	impl.queueImpl = newQueue(&wrapInternalList{List: l}, config)

	return impl
}

// NewDeque 创建双端队列（Deque），等价于 NewDoubleEndedQueue。
func NewDeque(config *QueueConfig) Deque {
	return NewDoubleEndedQueue(config)
}

// PutFront 将元素插入队首。锁纪律与幂等/非幂等双路径同 queueImpl.Put，
// 差异仅在入队方向（PushFront）。
// 幂等模式下元素正处于处理中时，PutFront 仅打挂起标记，Done 重入队统一
// 追加至队尾（前插语义在该路径退化）。
func (q *doubleEndedQueueImpl) PutFront(value any) error {

	if q.IsClosed() || q.draining.Load() {
		return ErrQueueIsClosed
	}

	if value == nil {
		return ErrElementIsNil
	}

	q.lock.Lock()
	if q.closed.Load() || q.draining.Load() {
		q.lock.Unlock()
		return ErrQueueIsClosed
	}

	if q.config.idempotent {
		// putMark 原子完成状态打标与判重，与 queueImpl.Put 同款调用。
		switch q.idem.putMark(value) {
		case idemPending:
			// 元素处理中，真实重入队推迟到 Done 时完成，不唤醒等待者。
			q.lock.Unlock()
		case idemDuplicate:
			q.lock.Unlock()
			return ErrElementAlreadyExist
		default: // idemAdded
			last := q.getNodeLocked()
			last.Value = value
			q.list.PushFront(last)
			q.notifyWaitersLocked()
			q.lock.Unlock()
		}
	} else {
		last := q.getNodeLocked()
		last.Value = value
		q.list.PushFront(last)
		q.notifyWaitersLocked()
		q.lock.Unlock()
	}

	q.config.callback.OnPut(value)
	return nil
}

// GetBack 非阻塞弹出队尾元素。簿记逻辑同 queueImpl.Get，
// 差异仅在弹出方向（PopBack）。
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
		// popTransfer 原子完成状态搬运（在队→处理中），与 queueImpl.popLocked 同款调用。
		q.idem.popTransfer(value)
	} else if q.trackInFlight {
		q.inFlight.Add(1)
	}

	q.putNodeLocked(back)

	q.lock.Unlock()

	q.config.callback.OnGet(value)

	return value, nil
}

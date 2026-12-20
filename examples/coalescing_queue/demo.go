package main

import (
	"errors"
	"fmt"

	wkq "github.com/shengyanli1982/workqueue/v2"
)

// stateKeyFunc 值形如 map[string]any{"id":..., "state":...}，按用户 ID 生成折叠 key：
// 同一用户的高频状态更新在队内至多保留一个待处理元素。
func stateKeyFunc(value any) string {
	return "user:" + value.(map[string]any)["id"].(string)
}

// stateSyncCallback 观察折叠事件：OnCoalesce 在队内旧值被新值替换时锁外触发。
type stateSyncCallback struct {
	folded int
}

func (c *stateSyncCallback) OnPut(value any)  {}
func (c *stateSyncCallback) OnGet(value any)  {}
func (c *stateSyncCallback) OnDone(value any) {}
func (c *stateSyncCallback) OnCoalesce(oldValue any, newValue any) {
	c.folded++
	fmt.Printf("coalesced: user %v state %v -> %v\n",
		oldValue.(map[string]any)["id"],
		oldValue.(map[string]any)["state"],
		newValue.(map[string]any)["state"])
}

func main() {
	// CoalescingQueue：高频状态同步场景——同 key 重复 Put 折叠（值 latest-wins、
	// 保持首次入队位置），消费端只需处理最新状态，天然削峰。
	cb := &stateSyncCallback{}
	q := wkq.NewCoalescingQueue(wkq.NewCoalescingQueueConfig().
		WithKeyFunc(stateKeyFunc).
		WithCallback(cb))
	defer q.Shutdown()

	// 用户 u1 的状态快速变化 typing -> online -> idle：队内只剩一个待处理元素；
	// u2 正常入队。注意 WithValueIdempotent 不受支持，构造时会 panic 拒绝。
	_ = q.Put(map[string]any{"id": "u1", "state": "typing"})
	_ = q.Put(map[string]any{"id": "u1", "state": "online"})
	_ = q.Put(map[string]any{"id": "u1", "state": "idle"})
	_ = q.Put(map[string]any{"id": "u2", "state": "online"})

	fmt.Println("queue length after 4 puts:", q.Len()) // 2：u1、u2 各一个元素

	for {
		value, err := q.Get()
		if err != nil {
			if errors.Is(err, wkq.ErrQueueIsEmpty) {
				fmt.Println("queue drained")
			}
			break
		}
		m := value.(map[string]any)
		fmt.Printf("consumed latest state: user=%v state=%v\n", m["id"], m["state"])
		q.Done(value)
	}
	fmt.Println("coalesce events:", cb.folded) // 2

	// 元素被 Get 后同 key 新 Put 产生独立新元素（消费路径已清理索引，无幽灵折叠）。
	_ = q.Put(map[string]any{"id": "u1", "state": "away"})
	fmt.Println("length after fresh put:", q.Len()) // 1
}

package main

import (
	"context"
	"fmt"

	wkq "github.com/shengyanli1982/workqueue/v2"
)

// dependencyCallback 观察停放/搬回事件：OnPark/OnUnpark 均在锁外触发。
type dependencyCallback struct {
	parked   int
	unparked int
}

func (c *dependencyCallback) OnPut(value any)  {}
func (c *dependencyCallback) OnGet(value any)  {}
func (c *dependencyCallback) OnDone(value any) {}
func (c *dependencyCallback) OnPark(value any) {
	c.parked++
	fmt.Printf("parked (dependency not ready): %v\n", value)
}
func (c *dependencyCallback) OnUnpark(value any) {
	c.unparked++
	fmt.Printf("unparked (event arrived): %v\n", value)
}

// dependencies 模拟外部依赖就绪表：任务名 -> 依赖的数据源。
var dependencies = map[string]string{
	"task-report":  "data-sync",
	"task-index":   "data-sync",
	"task-profile": "user-db",
}

func main() {
	// ParkingLotQueue：外部信号驱动的显式停放/搬回——不计失败、无定时器、
	// 无后台协程，与 Retry（失败驱动）/Delaying（时间驱动）/Leased（超时驱动）正交。
	cb := &dependencyCallback{}
	config := wkq.NewParkingLotQueueConfig().WithCallback(cb)
	config.WithValueIdempotent()
	q := wkq.NewParkingLotQueue(config)
	defer q.Shutdown()

	_ = q.Put("task-report")
	_ = q.Put("task-email")
	_ = q.Put("task-index")
	_ = q.Put("task-profile")

	// 外部依赖就绪状态：data-sync 尚未完成。
	readySources := map[string]bool{"user-db": true}

	// 第一轮消费：依赖未就绪的任务停入停车场（Park 内部已完成 Done 等价簿记，
	// 调用方不得再 Done），就绪的正常处理。
	fmt.Println("--- round 1: consume with data-sync NOT ready ---")
	for q.Len() > 0 {
		value, err := q.Get()
		if err != nil {
			break
		}
		task := value.(string)
		if source, needs := dependencies[task]; needs && !readySources[source] {
			if err := q.Park(task); err != nil {
				fmt.Println("park failed:", err)
			}
			continue
		}
		fmt.Printf("processed: %v\n", task)
		q.Done(task)
	}
	fmt.Println("main queue length:", q.Len())   // 0：就绪任务已处理完
	fmt.Println("parked length:", q.LenParked()) // 2：task-report、task-index
	fmt.Println("parked snapshot:", q.Parked())  // [task-report task-index]（停放 FIFO 序）

	// 点名搬回：单个任务的依赖被外部事件提前满足。
	fmt.Println("--- event: task-index dependency resolved manually ---")
	if q.Unpark("task-index") {
		value, err := q.Get()
		if err == nil {
			fmt.Printf("processed after unpark: %v\n", value)
			q.Done(value)
		}
	}
	fmt.Println("unpark miss returns false:", q.Unpark("task-index")) // 已搬回，未命中

	// 批量搬回：data-sync 完成事件到来，剩余停放任务按 FIFO 序全部回队。
	fmt.Println("--- event: data-sync completed, UnparkAll ---")
	readySources["data-sync"] = true
	fmt.Println("moved back:", q.UnparkAll()) // 1：仅剩 task-report
	for q.Len() > 0 {
		value, err := q.Get()
		if err != nil {
			break
		}
		fmt.Printf("processed: %v\n", value)
		q.Done(value)
	}

	// 关停语义：停放项不阻塞 ShutdownWithDrain，drain 期间 Park 放行；
	// 关停时残留停放项被丢弃并计数（DiscardedParked 经可选接口断言暴露）。
	fmt.Println("--- shutdown semantics: parked items never block drain ---")
	_ = q.Put("task-late")
	value, err := q.Get()
	if err == nil {
		_ = q.Park(value)
	}
	if err := q.(wkq.DrainableQueue).ShutdownWithDrain(context.Background()); err != nil {
		fmt.Println("drain error:", err)
	}
	if dq, ok := q.(interface{ DiscardedParked() int64 }); ok {
		fmt.Println("discarded parked at close:", dq.DiscardedParked()) // 1
	}
	fmt.Printf("callback totals: parked=%d unparked=%d\n", cb.parked, cb.unparked) // 3 2
}

<div align="center">
  <img src="assets/logo.png" alt="logo" width="500px">
</div>

[![Go Report Card](https://goreportcard.com/badge/github.com/shengyanli1982/workqueue/v2)](https://goreportcard.com/report/github.com/shengyanli1982/workqueue/v2)
[![Build Status](https://github.com/shengyanli1982/workqueue/actions/workflows/test.yaml/badge.svg)](https://github.com/shengyanli1982/workqueue/actions)
[![Go Reference](https://pkg.go.dev/badge/github.com/shengyanli1982/workqueue/v2.svg)](https://pkg.go.dev/github.com/shengyanli1982/workqueue/v2)
[![Ask DeepWiki](https://deepwiki.com/badge.svg)](https://deepwiki.com/shengyanli1982/workqueue)

# WorkQueue v2

`workqueue` is a production-oriented queue toolkit for Go teams that want high throughput, clear failure semantics, and predictable behavior under concurrency.

You can start with a simple FIFO queue, then evolve to LIFO (stack), circular (overwrite-oldest), double-ended (deque), fair (multi-tenant lanes), coalescing (latest-wins state sync), parking-lot (explicit hold/release), batching (size/time-triggered bulk delivery), delayed, prioritized, leased, retryable, dead-letter, timed, bounded-blocking, or rate-limited execution without changing your mental model.

## Why Teams Choose WorkQueue

- **One library, full queue lifecycle**: from basic async jobs to backpressure, retries, leases, and dead letters.
- **Built for hot paths**: embedded bounded node freelists, short lock critical sections, and `O(log n)` scheduling structures.
- **Clear reliability semantics**: explicit errors, shutdown guarantees, idempotent mode, retry policy, and lease expiration recovery.
- **Cross-platform confidence**: CI runs `go test -v ./...` on Linux, macOS, and Windows.
- **Evidence over slogans**: the repo includes `509` tests and `167` benchmarks (counted as top-level Test/Benchmark functions).

## Queue Portfolio

| Queue                  | Best for                   | Key capability                                                                                                                                                    |
| ---------------------- | -------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `Queue`                | Standard async processing  | FIFO with optional idempotent dedup (queued vs. in-processing tracked separately); blocking `GetWithContext`, graceful `ShutdownWithDrain`, `InFlight` inspection |
| `DelayingQueue`        | Deferred execution         | Event-driven exact scheduling (heap-top timer, no polling jitter, zero wakeups when idle) and per-item `CancelDelay`                                              |
| `PriorityQueue`        | SLA-based scheduling       | Priority-driven ordering (rejects `WithValueIdempotent` at construction)                                                                                          |
| `RateLimitingQueue`    | Producer throttling        | Limiter-driven delay (built-in token bucket, per-item exponential backoff, `MaxOf` composition)                                                                   |
| `RetryQueue`           | Transient failure recovery | Retry with pluggable policy (exponential built-in); automatic dead-letter promotion on exhaustion (`WithDeadLetterQueue`)                                         |
| `DeadLetterQueue`      | Failure isolation          | Dead-letter capture, ack, and requeue                                                                                                                             |
| `LeasedQueue`          | At-least-once workers      | Lease ID, ack/nack/extend, expired lease requeue, plus `OnNack` reason callback and `LeaseInfos` inspection; leases still held at close are discarded and counted (`DiscardedLeased`) |
| `BoundedBlockingQueue` | Backpressure control       | Capacity-limited blocking `Put/Get` with `context.Context` (rejects `WithValueIdempotent` at construction)                                                        |
| `TimerQueue`           | Scheduled tasks            | Exact-time enqueue (`PutAt`/`PutAfter`), cancellation, and in-place update on same-value reschedule; undue items are discarded at close (`DiscardedScheduled`) |
| `LIFOQueue` (alias `Stack`) | Undo stacks, DFS, backtracking | Last-in-first-out ordering (most recent element consumed first); reuses base-queue idempotent dedup, blocking `GetWithContext`, and graceful `ShutdownWithDrain` |
| `CircularQueue` (alias `RingBuffer`) | Bounded latest-wins buffers | Fixed-capacity ring that overwrites the oldest element when full (non-blocking producers), `Cap()` inspection (rejects `WithValueIdempotent` at construction)    |
| `DoubleEndedQueue` (alias `Deque`) | Work stealing, sliding-window scheduling | FIFO `Put`/`Get` plus `PutFront`/`GetBack` for front insertion and back removal; full idempotent dedup support                                                   |
| `FairQueue`            | Multi-tenant fair scheduling | Key-partitioned lanes: FIFO within a key, round-robin across keys, so one flooding key cannot starve the others; `WithLanes` sizing, buckets degrade to FIFO when keys outnumber lanes (idempotent-compatible); the default keyFunc hashes 15 basic types inline for zero-alloc lane routing |
| `CoalescingQueue`      | High-frequency state sync    | Duplicate `Put`s under the same key fold into a single pending element (latest-wins, original position kept) with an `OnCoalesce` callback; a fresh `Put` after `Get` creates a new element; single-map index with pooled entries (rejects `WithValueIdempotent` at construction) |
| `ParkingLotQueue`      | Dependency-gated processing  | Explicit `Park`/`Unpark` of in-processing elements driven by external signals (no failure counting, no timers, no background goroutine); parked items never block `ShutdownWithDrain` and are discarded at close (`DiscardedParked`) |
| `BatchingQueue`        | Log/metric bulk upload       | Buffers `Put`s into a pending batch delivered as one `[]any` element on size, timeout (window opens at the first element), or manual `Flush` trigger; whole-batch `Get`/`Done`, blocking `GetWithContext` wakes on batch readiness, `ShutdownWithDrain` force-forms the final batch (no data loss) while `Shutdown` discards pending (`DiscardedPending`); construction fails fast (panic) if the embedded `QueueConfig` carries a non-Nop callback, since batch delivery must not fire user code under the pending lock (rejects `WithValueIdempotent` at construction) |

## Quick Start

Requires Go 1.23+ (CI matrix: 1.23.x–1.26.x on Linux, macOS, and Windows).

```bash
go get github.com/shengyanli1982/workqueue/v2
```

```go
package main

import (
	"errors"
	"fmt"

	wkq "github.com/shengyanli1982/workqueue/v2"
)

func main() {
	q := wkq.NewQueue(
		wkq.NewQueueConfig().WithValueIdempotent(),
	)
	defer q.Shutdown()

	_ = q.Put("job-1")
	if err := q.Put("job-1"); errors.Is(err, wkq.ErrElementAlreadyExist) {
		fmt.Println("dedup works: duplicate job ignored")
	}

	value, err := q.Get()
	if err != nil {
		fmt.Println("get failed:", err)
		return
	}
	fmt.Println("consumed:", value)
	q.Done(value)

	_, err = q.Get()
	if errors.Is(err, wkq.ErrQueueIsEmpty) {
		fmt.Println("queue is empty now")
	}
}

```

```bash
$ go run demo.go
dedup works: duplicate job ignored
consumed: job-1
queue is empty now
```

## Performance Notes

WorkQueue is optimized for sustained throughput and memory stability:

- Queue/list nodes are recycled through a bounded LIFO freelist embedded in each queue (cap 1024), guarded by the queue's own lock — no external pool and no extra synchronization on the hot path.
- Node get/return are nanosecond slice operations inside the critical section; a returned node is simply dropped for the GC when the freelist is full, and the whole freelist is released at shutdown.
- Delayed and timed scheduling is backed by the internal `container/heap` package — a red-black tree ordered by priority — and its scheduling nodes are recycled through a dedicated `sync.Pool`-backed node pool, separate from the embedded base-queue freelists.
- Retry path avoids unnecessary delay-heap hops when delay is sub-millisecond.
- Idempotent dedup bookkeeping is merged into a single flag map: each key carries one `uint8` combining the queued/in-processing/pending flags, so a steady-state Put+Get+Done cycle probes the map 3 times instead of 6 across two sets, and the in-flight count is O(1). The map stays type-specialized (`string`/`int`/`int64`/`uint64` fast paths) to avoid interface boxing on the hot path; mixed-type writes irreversibly demote to the generic map, and a custom `WithSetCreator` falls back to the legacy two-set bookkeeping.
- `DelayingQueue` scheduling is event-driven: an exact heap-top timer replaces fixed-interval polling, so the scheduler only wakes when an item is due and an idle queue costs nothing.
- `FairQueue` lane routing with the default keyFunc type-switches the 15 basic types (`string`, all `int`/`uint` widths, `uintptr`, `float32`/`float64`, `bool`) directly into an inline hash — zero allocations and no key stringification inside the lock critical section (measured `PutAndGet` −46%). Custom keyFuncs keep the original formatting path, and types outside the switch fall back to it unchanged.
- `CoalescingQueue` folds the former bidirectional dual-map index into a single map of `coalescingEntry{key, val}` wrappers; entries are recycled through an embedded LIFO freelist (cap 1024, same design as the node freelists), and the Get path performs one map operation instead of three (measured constant-index `Get` −33%).
- `DoubleEndedQueue` and `ParkingLotQueue` route their idempotent branches through the same merged bookkeeping primitives as the base queue, removing 1–2 redundant map probes per idempotent operation.
- `BatchingQueue` fails fast at construction: a non-Nop callback on the embedded `QueueConfig` panics immediately instead of being fired later during batch delivery while the pending lock is held, closing a re-entrancy deadlock window.

Run local benchmarks:

```bash
# go test -run=^$ -bench . -benchmem -benchtime=2s .
goos: windows
goarch: amd64
cpu: 12th Gen Intel(R) Core(TM) i5-12400F
# Queue (base FIFO)
BenchmarkQueue_Put-12                                   71540992       54.45 ns/op       71 B/op       1 allocs/op
BenchmarkQueue_Get-12                                  100000000       34.41 ns/op        0 B/op       0 allocs/op
BenchmarkQueue_PutAndGet-12                             65446096       41.58 ns/op        7 B/op       0 allocs/op
BenchmarkQueue_PutGetDone-12                            63465703       38.13 ns/op        7 B/op       0 allocs/op
BenchmarkQueue_PutGet_Parallel-12                       28490839       79.81 ns/op        7 B/op       0 allocs/op
# Queue (idempotent mode)
BenchmarkQueue_Idempotent_Put-12                        13201682       249.8 ns/op      125 B/op       3 allocs/op
BenchmarkQueue_Idempotent_Get-12                        25503778       131.2 ns/op        0 B/op       0 allocs/op
BenchmarkQueue_Idempotent_PutAndGet-12                  15322636       257.5 ns/op       82 B/op       1 allocs/op
BenchmarkQueue_Idempotent_PutGetDone-12                 28836448       89.47 ns/op        8 B/op       0 allocs/op
BenchmarkQueue_Idempotent_DuplicatePut-12              139874240       19.70 ns/op        0 B/op       0 allocs/op
BenchmarkQueue_Idempotent_Put_String-12                  8886172       366.7 ns/op      196 B/op       3 allocs/op
BenchmarkQueue_Idempotent_Done-12                       25917198       132.5 ns/op        0 B/op       0 allocs/op
# DelayingQueue
BenchmarkDelayingQueue_Put-12                           22865416       103.1 ns/op       72 B/op       1 allocs/op
BenchmarkDelayingQueue_PutWithDelay-12                  11386662       224.7 ns/op       76 B/op       2 allocs/op
BenchmarkDelayingQueue_Get-12                          146655242       16.39 ns/op        0 B/op       0 allocs/op
BenchmarkDelayingQueue_PutAndGet-12                     49997708       48.00 ns/op        7 B/op       0 allocs/op
BenchmarkDelayingQueue_PutWithDelayAndGet-12            46303441       54.43 ns/op        7 B/op       0 allocs/op
# PriorityQueue
BenchmarkPriorityQueue_Put-12                           23354232       121.5 ns/op       71 B/op       1 allocs/op
BenchmarkPriorityQueue_PutWithPriority-12               23501416       119.6 ns/op       71 B/op       1 allocs/op
BenchmarkPriorityQueue_Get-12                           97547492       24.47 ns/op        0 B/op       0 allocs/op
BenchmarkPriorityQueue_PutAndGet-12                     59759616       40.29 ns/op        7 B/op       0 allocs/op
BenchmarkPriorityQueue_PutWithPriorityAndGet-12         53503951       39.47 ns/op        7 B/op       0 allocs/op
# RateLimitingQueue
BenchmarkRateLimitingQueue_Put-12                       52712612       66.51 ns/op       71 B/op       1 allocs/op
BenchmarkRateLimitingQueue_PutWithLimited-12            17388872       138.3 ns/op      135 B/op       2 allocs/op
BenchmarkRateLimitingQueue_Get-12                      140322598       17.02 ns/op        0 B/op       0 allocs/op
BenchmarkRateLimitingQueue_PutAndGet-12                 46545002       49.85 ns/op        7 B/op       0 allocs/op
BenchmarkRateLimitingQueue_PutWithLimitedAndGet-12      22145859       106.5 ns/op       71 B/op       1 allocs/op
# LIFOQueue
BenchmarkLIFOQueue_Put-12                               42514596       50.19 ns/op       71 B/op       1 allocs/op
BenchmarkLIFOQueue_PutAndGet-12                         63931124       38.15 ns/op        7 B/op       0 allocs/op
# CircularQueue
BenchmarkCircularQueue_Put-12                          100000000       25.94 ns/op        8 B/op       0 allocs/op
BenchmarkCircularQueue_PutAndGet-12                     65491458       37.37 ns/op        7 B/op       0 allocs/op
# DoubleEndedQueue
BenchmarkDoubleEndedQueue_PutAndGet-12                  62386760       38.54 ns/op        7 B/op       0 allocs/op
BenchmarkDoubleEndedQueue_PutFrontGetBack-12            65919939       36.89 ns/op        7 B/op       0 allocs/op
BenchmarkDoubleEndedQueue_PutGetBack-12                 63652879       37.34 ns/op        7 B/op       0 allocs/op
# FairQueue
BenchmarkFairQueue_Put-12                               30431595       75.40 ns/op       71 B/op       1 allocs/op
BenchmarkFairQueue_Get-12                              100000000       43.00 ns/op        0 B/op       0 allocs/op
BenchmarkFairQueue_PutAndGet-12                         55877107       42.86 ns/op        7 B/op       0 allocs/op
BenchmarkFairQueue_Lanes64_PutAndGet-12                 55655142       42.71 ns/op        6 B/op       0 allocs/op
BenchmarkFairQueue_PutGet_Parallel-12                   25118396       92.60 ns/op        7 B/op       0 allocs/op
# CoalescingQueue
BenchmarkCoalescingQueue_PutFoldHit-12                  78719236       33.15 ns/op        8 B/op       1 allocs/op
BenchmarkCoalescingQueue_PutMissAndGet-12               36185122       72.01 ns/op        5 B/op       1 allocs/op
BenchmarkCoalescingQueue_PutGet_Parallel-12             19791136       150.6 ns/op        7 B/op       1 allocs/op
BenchmarkCoalescingQueue_GetConstantIndex-12            28927860       97.35 ns/op        7 B/op       1 allocs/op
# ParkingLotQueue
BenchmarkParkingLotQueue_Put-12                         38033840       55.30 ns/op       71 B/op       1 allocs/op
BenchmarkParkingLotQueue_PutAndGet-12                   62223235       39.31 ns/op        7 B/op       0 allocs/op
BenchmarkParkingLotQueue_ParkUnpark-12                  27001514       90.22 ns/op        7 B/op       0 allocs/op
# BatchingQueue
BenchmarkBatchingQueue_Put_SizeTrigger-12               35845504       66.57 ns/op       35 B/op       1 allocs/op
BenchmarkBatchingQueue_BatchCycle-12                     5608998       428.9 ns/op      216 B/op      10 allocs/op
BenchmarkBatchingQueue_Flush-12                          7997760       285.2 ns/op      184 B/op       6 allocs/op
# Wrapper queues (dead-letter, retry, leased, bounded-blocking, timer)
BenchmarkDeadLetterQueue_PutGetAck-12                   12280322       185.5 ns/op      464 B/op       4 allocs/op
BenchmarkRetryQueue_RetryPath-12                        16266531       149.6 ns/op        7 B/op       0 allocs/op
BenchmarkLeasedQueue_GetAck-12                          19025542       128.1 ns/op       16 B/op       1 allocs/op
BenchmarkBoundedBlockingQueue_PutGet-12                 23433014       103.2 ns/op        7 B/op       0 allocs/op
BenchmarkTimerQueue_PutAtGet-12                         34199287       71.13 ns/op        7 B/op       0 allocs/op
BenchmarkTimerQueue_Cancel-12                           21531750       111.0 ns/op       16 B/op       2 allocs/op
```

Idempotent-mode `Get`/`Done` carry in-flight tracking (the queued/in-processing/pending flags in the merged idempotent map), so they cost more than the plain FIFO path; the overhead scales with the number of in-flight elements.

**Drain-window correctness is a deliberate cost.** Every `Put` path must close the TOCTOU gap where an operation stalled past its lock-free fast-path check could sneak into the container after draining starts, only to be silently dropped by the final close (violating the `ShutdownWithDrain` contract). Three protocols cover it, by structure:

- **Under-lock draining recheck** — `Queue`, `DoubleEndedQueue`, `CoalescingQueue`, `ParkingLotQueue`, `PriorityQueue` (the container lives inside the queue lock): one extra atomic load, `<3%` on the plain path.
- **`inTransit` counting** — `DelayingQueue`, `TimerQueue`, `LeasedQueue` direct paths (holding the wrapper lock across `inner.Put` would fire user callbacks under lock, breaking callback-lock discipline): an SC-atomic Dekker-style increment → recheck → decrement around every direct put. Costs `+8~14 ns/op` serial (`DelayingQueue_PutAndGet` `+29~35%`, `TimerQueue_PutAtGet` `+15.2%`, `RetryQueue_RetryPath` `+16~28%`, `RateLimitingQueue_PutWithLimited` `+9.2%`) and `+13~28%` at 12 workers from single-cache-line contention on the counter.
- **Inner draining-flag reuse** — `BoundedBlockingQueue`, `DeadLetterQueue`: drain sets the inner queue's draining flag so delegated `inner.Put`s are rejected by the inner under-lock recheck; no path depends on inner puts succeeding during drain, so the flag is side-effect-free.

A/B measured on i5-12400F, 12 workers, `-benchtime=2s`. This overhead is the accepted price of eliminating silent data loss in the drain window; reclaiming the 3~6 ns via merged atomic words or sharded counters was evaluated and rejected — the concurrency-protocol risk is asymmetric to the gain. Do not mistake these loads/increments for a regression to optimize away.

## Graceful Shutdown & Blocking Consumption

**Graceful shutdown.** All queue variants implement `ShutdownWithDrain(ctx context.Context) error`, exposed through the optional `DrainableQueue` interface (io.Closer-style type assertion):

- Once draining starts, new `Put`s are rejected (`ErrQueueIsClosed`) while `Get`/`Done` keep working so consumers can finish.
- Drain-phase visibility: `IsDraining()`, exposed through the optional `DrainingQueue` interface (io.Closer-style type assertion), reports `true` while `ShutdownWithDrain` is in progress (`IsClosed()` stays `false`), so a producer rejected with `ErrQueueIsClosed` can tell "draining" from "closed". After the drain completes both report `true`; after an immediate `Shutdown()`, `IsDraining()` stays `false`.
- The call waits until queued items and in-flight items (`Get`-ed but not yet `Done`-ed) complete, then closes. On ctx timeout or cancel it force-closes and returns `ctx.Err()`.
- Non-idempotent queues without drain tracking only wait for queued items to empty; in-flight elements are not visible there by design.
- Delayed/timed items that have not fired are discarded at final close (counted in `discardedDelayed` / `DiscardedScheduled`); leases still held at close are discarded and counted in `DiscardedLeased`; an item is never delivered earlier than promised.

**Blocking consumption.** Queues support `GetWithContext(ctx context.Context) (any, error)`, exposed through the optional `BlockingGetQueue` interface:

- Blocks until a value is available, ctx completes, or the queue closes; it never returns `ErrQueueIsEmpty`.
- Wakeup latency measured at p99 ~20µs locally.
- Opt-in: queues that never call it pay nothing on the default path.
- `LeasedQueue` additionally provides `GetWithLeaseWithContext(ctx, timeout)` via type assertion.

**Idempotent in-flight semantics.** In idempotent mode, a `Put` for an element that is in processing (`Get`-ed, not yet `Done`-ed) is accepted, and the element is re-enqueued at `Done` time — the controller resync pattern. Idempotent mode is supported by the queues built on the base-queue bookkeeping (`Queue`, `LIFOQueue`, `DoubleEndedQueue`, `FairQueue`, `ParkingLotQueue`, `RetryQueue`, `LeasedQueue`, `DeadLetterQueue`, `TimerQueue`, etc.); `BoundedBlockingQueue`, `PriorityQueue`, `CircularQueue`, `CoalescingQueue`, and `BatchingQueue` reject `WithValueIdempotent` with a panic at construction, because their semaphore-token pairing / heap ordering / ring overwrite / in-place value folding / non-comparable `[]any` batch values are structurally incompatible with pending-marker and `Done`-requeue semantics.

```go
ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
defer cancel()

q := wkq.NewQueue(wkq.NewQueueConfig().WithValueIdempotent())

// Blocking get: waits for a value, ctx completion, or queue close.
bq := q.(wkq.BlockingGetQueue)
go func() {
	value, err := bq.GetWithContext(ctx)
	if err == nil {
		fmt.Println("consumed:", value)
		q.Done(value)
	}
}()

_ = q.Put("job-1")

// Graceful shutdown: reject new puts, wait for queued and in-flight work.
if err := q.(wkq.DrainableQueue).ShutdownWithDrain(ctx); err != nil {
	fmt.Println("forced close:", err) // ctx timeout or cancel
}
```

## Observability

`MetricsRecorder` is a built-in recorder with no third-party dependencies. It implements all eleven callback interfaces, so a single recorder can be passed to `WithCallback` on any queue config:

```go
rec := wkq.NewMetricsRecorder()
q := wkq.NewQueue(wkq.NewQueueConfig().WithCallback(rec))

// ... run workload ...

s := rec.Snapshot() // Adds, Gets, Dones, Retries, RetryExhausteds, PullErrors, ScheduleErrors, Coalesces, Parks, Unparks, Batches, Discards, Unfinished
depth := q.Len()    // depth stays pull-style: combine it with the counters yourself
```

- The hot path is atomic increments only: zero allocations, no third-party dependencies.
- `Snapshot()` reports cumulative counts; one recorder can serve a single queue or aggregate several.

Inspection APIs (all return lock-internal copies, safe to iterate without touching queue internals):

| API                                                 | Reports                                                                                                                                                                       |
| --------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `LeasedQueue.LeaseInfos()`                          | every live lease: lease ID, held value, deadline                                                                                                                              |
| `RetryQueue.RequeueCounts()`                        | retry counts keyed by `RetryKeyFunc`                                                                                                                                          |
| `InFlight()` (optional `InFlightQueue` interface)   | in-processing elements in idempotent mode (`Get`-ed, not yet `Done`-ed); returns nil in non-idempotent mode                                                                   |
| `IsDraining()` (optional `DrainingQueue` interface) | drain-phase state: `true` while `ShutdownWithDrain` is in progress (`IsClosed()` still `false`); both `true` once drained and closed; `false` after an immediate `Shutdown()` |
| `ParkingLotQueue.Parked()` / `LenParked()`           | parked elements snapshot (FIFO park order) and count; parked items never block drain and are discarded at close (`DiscardedParked()` via type assertion)                     |

## Retry & Rate-limiting Additions

**Rate limiters** (all implement `Limiter`):

- `NewBucketRateLimiterImpl(rate, burst)` — global token bucket.
- `NewItemExponentialFailureRateLimiter(base, max)` — per-item exponential backoff: first wait is `base`, doubling on each failure, capped at `max`. Values must be comparable (they serve as map keys).
- `NewMaxOfRateLimiter(limiters...)` — compose limiters, taking the longest wait.
- `NewItemFastSlowRateLimiterImpl(fastDelay, slowDelay, maxFastAttempts)` — per-item fast/slow limiter: the first `maxFastAttempts` waits are `fastDelay`, every later wait is `slowDelay`; `Forget` puts an item back into its fast phase. Values must be comparable (they serve as map keys).
- `NewWithMaxWaitRateLimiter(limiter, maxWait)` — wrap a limiter and cap every wait at `maxWait`; always implements `LimiterForgetter` (delegated when the inner limiter does, no-op otherwise).
- `NewItemExponentialFailureRateLimiterWithJitter(base, max, ratio)` / `NewExponentialRetryPolicyWithJitter(base, max, maxRetries, ratio)` — exponential backoff with downward jitter applied after capping: delays spread uniformly over `[delay×(1-ratio), delay]`, never exceeding the cap; `ratio <= 0` disables jitter (identical to the plain constructors), `ratio > 1` is clamped to full jitter.
- Limiters that keep per-item state can implement the optional `LimiterForgetter` interface; holders call `Forget` after an item is processed to remove its backoff state and keep internal tables from growing unbounded.

**Dead-letter bridge.** `RetryQueueConfig.WithDeadLetterQueue(dlq, sourceName)` forwards items to a dead-letter queue automatically once the retry policy is exhausted:

```go
dlq := wkq.NewDeadLetterQueue(wkq.NewDeadLetterQueueConfig())

q := wkq.NewRetryQueue(
	wkq.NewRetryQueueConfig().
		WithPolicy(wkq.NewExponentialRetryPolicy(10*time.Millisecond, time.Second, 3)).
		WithDeadLetterQueue(dlq, "retry-main"),
)
```

When the policy refuses further retries, the value is put into the dead-letter queue with `Attempts`, `LastError`, and `FailedAt` filled in, and `Retry` still returns `ErrRetryExhausted`. Without this option, exhaustion behavior is unchanged.

## Reliability by Design

- **Shutdown safety**: every queue variant exposes `Shutdown()` (immediate close with guarded one-time behavior, semantics unchanged) and `ShutdownWithDrain(ctx)` (graceful close; see [Graceful Shutdown & Blocking Consumption](#graceful-shutdown--blocking-consumption)).
- **In-flight safety**: in idempotent mode, queued and in-processing elements are tracked in separate sets, so a re-`Put` of an in-flight element is accepted and the element is safely re-enqueued at `Done` time. (Supported by `Queue`/`LIFOQueue`/`DoubleEndedQueue`/`FairQueue`/`ParkingLotQueue`/`RetryQueue`/`LeasedQueue`/`DeadLetterQueue`/`TimerQueue`, etc.; `BoundedBlockingQueue`, `PriorityQueue`, `CircularQueue`, `CoalescingQueue`, and `BatchingQueue` reject the config at construction.)
- **Typed failure contracts**: explicit errors such as `ErrQueueIsClosed`, `ErrQueueIsEmpty`, `ErrRetryExhausted`, `ErrLeaseNotFound`.
- **Recovery primitives**: retry with policy, dead-letter workflows, lease-expiration requeue.
- **Observability hooks**: callbacks for put/get/done, delay, priority, retry, dead-letter, rate-limited, and nack events; see [Observability](#observability) for the built-in recorder and inspection APIs.

## Example Projects

Runnable demos:

- [`examples/queue`](./examples/queue/demo.go)
- [`examples/delaying_queue`](./examples/delaying_queue/demo.go)
- [`examples/priority_queue`](./examples/priority_queue/demo.go)
- [`examples/ratelimiting_queue`](./examples/ratelimiting_queue/demo.go)
- [`examples/retry_queue`](./examples/retry_queue/demo.go)
- [`examples/dead_letter_queue`](./examples/dead_letter_queue/demo.go)
- [`examples/leased_queue`](./examples/leased_queue/demo.go)
- [`examples/timer_queue`](./examples/timer_queue/demo.go)
- [`examples/bounded_blocking_queue`](./examples/bounded_blocking_queue/demo.go)
- [`examples/lifo_queue`](./examples/lifo_queue/demo.go)
- [`examples/circular_queue`](./examples/circular_queue/demo.go)
- [`examples/double_ended_queue`](./examples/double_ended_queue/demo.go)
- [`examples/fair_queue`](./examples/fair_queue/demo.go)
- [`examples/coalescing_queue`](./examples/coalescing_queue/demo.go)
- [`examples/parking_lot_queue`](./examples/parking_lot_queue/demo.go)
- [`examples/batching_queue`](./examples/batching_queue/demo.go)
- [`examples/rate_limiters`](./examples/rate_limiters/demo.go)

Run any demo directly:

```bash
go run ./examples/<queue_dir>
```

## API Reference

- GoDoc: <https://pkg.go.dev/github.com/shengyanli1982/workqueue/v2>

## DeepWiki

- <https://deepwiki.com/shengyanli1982/workqueue>

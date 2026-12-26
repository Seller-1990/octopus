package task

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestDrainInFlightWaitsForActualFnCompletion(t *testing.T) {
	var finished atomic.Bool
	go executeEntryFn(func() {
		time.Sleep(200 * time.Millisecond)
		finished.Store(true)
	})

	// 给 beginInFlightTask 一点时间登记（与真实并发触发一致，不依赖睡眠断言，轮询计数）。
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		inFlightMu.Lock()
		c := inFlightCount
		inFlightMu.Unlock()
		if c >= 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	if ok := drainInFlightTasks(2 * time.Second); !ok {
		t.Fatal("expected drain to succeed within 2s")
	}
	if !finished.Load() {
		t.Fatal("drain returned before task fn actually finished")
	}
}

func TestDrainTracksInnerFnBeyondWatchdogWrapper(t *testing.T) {
	origGrace := taskOverrunGraceVal.Load()
	taskOverrunGraceVal.Store(int64(10 * time.Millisecond))
	t.Cleanup(func() { taskOverrunGraceVal.Store(origGrace) })

	var finished atomic.Bool
	entry := &taskEntry{
		name:    "drain-inner-fn",
		timeout: 50 * time.Millisecond,
		fn: func() {
			time.Sleep(400 * time.Millisecond)
			finished.Store(true)
		},
	}
	start := time.Now()
	// 看门狗在 timeout(50ms)+grace(10ms) 后就返回，但内层 fn 仍在跑。
	runTaskFn(entry, "test")
	if finished.Load() {
		t.Fatal("expected inner fn still running right after watchdog return")
	}

	if ok := drainInFlightTasks(2 * time.Second); !ok {
		t.Fatal("expected drain to wait for inner fn and succeed")
	}
	elapsed := time.Since(start)
	if !finished.Load() || elapsed < 350*time.Millisecond {
		t.Fatalf("drain returned too early (elapsed=%s finished=%v), watchdog wrapper was counted instead of inner fn", elapsed, finished.Load())
	}
}

func TestDrainInFlightTimeoutIsBounded(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	go executeEntryFn(func() {
		<-release
	})
	time.Sleep(20 * time.Millisecond) // 等 goroutine 登记计数

	start := time.Now()
	if ok := drainInFlightTasks(100 * time.Millisecond); ok {
		t.Fatal("expected drain timeout with blocked fn")
	}
	elapsed := time.Since(start)
	if elapsed < 90*time.Millisecond || elapsed > time.Second {
		t.Fatalf("unexpected bounded drain duration: %s", elapsed)
	}
}

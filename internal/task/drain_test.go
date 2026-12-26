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

func TestStopAllDrainBarrierRejectsLateTasks(t *testing.T) {
	// 只测试内存栅栏本身，不碰全局 StopAllTasks 的 once/全局 stopCh。
	inFlightMu.Lock()
	prevStopping := inFlightStopping
	inFlightStopping = true
	inFlightMu.Unlock()
	t.Cleanup(func() {
		inFlightMu.Lock()
		inFlightStopping = prevStopping
		inFlightMu.Unlock()
	})

	var ran atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		executeEntryFn(func() { ran.Store(true) })
	}()
	<-done
	if ran.Load() {
		t.Fatal("executeEntryFn must refuse new work once inFlightStopping is set")
	}
	inFlightMu.Lock()
	count := inFlightCount
	inFlightMu.Unlock()
	if count != 0 {
		t.Fatalf("expected inFlightCount stays 0 after barrier, got %d", count)
	}
	if !drainInFlightTasks(50 * time.Millisecond) {
		t.Fatal("drain with barrier and zero count should return immediately")
	}
}

func TestDrainInFlightTimeoutIsBounded(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{})
	defer close(release)
	go executeEntryFn(func() {
		close(started)
		<-release
	})
	<-started // executeEntryFn 在进入 fn 前已完成计数登记

	start := time.Now()
	if ok := drainInFlightTasks(100 * time.Millisecond); ok {
		t.Fatal("expected drain timeout with blocked fn")
	}
	elapsed := time.Since(start)
	if elapsed < 90*time.Millisecond || elapsed > time.Second {
		t.Fatalf("unexpected bounded drain duration: %s", elapsed)
	}
}

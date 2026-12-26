package task

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestStopAllTasksIsIdempotentAndStopsTicker(t *testing.T) {
	resetSchedulerForTest(t)
	previous := taskOverrunGraceVal.Load()
	t.Cleanup(func() {
		taskOverrunGraceVal.Store(previous)
		resetSchedulerForTest(t)
	})
	taskOverrunGraceVal.Store(int64(50 * time.Millisecond))

	var runs atomic.Int64
	Register("stop-all-probe", 10*time.Millisecond, false, func() {
		runs.Add(1)
	})
	startScheduler()
	deadline := time.Now().Add(time.Second)
	for runs.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if runs.Load() == 0 {
		t.Fatal("task did not run before StopAllTasks")
	}

	StopAllTasks()
	StopAllTasks()
	StopAllTasks()
	baseline := runs.Load()
	time.Sleep(50 * time.Millisecond)
	if got := runs.Load(); got != baseline {
		t.Fatalf("ticker kept triggering after StopAllTasks: before=%d after=%d", baseline, got)
	}
	Register("stop-all-after", 5*time.Millisecond, true, func() {
		runs.Add(1)
	})
	time.Sleep(30 * time.Millisecond)
	if got := runs.Load(); got != baseline {
		t.Fatalf("task registered after StopAllTasks triggered: before=%d after=%d", baseline, got)
	}
}

func TestTaskOverrunWatchdogCountsAndLogsStack(t *testing.T) {
	resetSchedulerForTest(t)
	previous := taskOverrunGraceVal.Load()
	t.Cleanup(func() {
		taskOverrunGraceVal.Store(previous)
		resetSchedulerForTest(t)
	})
	taskOverrunGraceVal.Store(int64(40 * time.Millisecond))

	release := make(chan struct{})
	entry := &taskEntry{
		name:    "overrun-probe",
		timeout: 20 * time.Millisecond,
		fn: func() {
			<-release
		},
	}
	before := TaskOverrunCount()
	start := time.Now()
	triggerTask(entry, "test")
	deadline := time.Now().Add(time.Second)
	for TaskOverrunCount() == before && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := TaskOverrunCount(); got != before+1 {
		t.Fatalf("expected overrun count %d, got %d", before+1, got)
	}
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("watchdog took too long: %s", elapsed)
	}
	close(release)
	deadline = time.Now().Add(time.Second)
	for entry.running.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if entry.running.Load() {
		t.Fatal("task execution flag never cleared after fn returned")
	}
}

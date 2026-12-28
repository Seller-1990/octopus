package task

import (
	"context"
	"testing"
	"time"
)

// TestStopAllTasksCancelsTaskRunContext 验证停机时 StopAllTasks 会取消任务根上下文，
// 使使用 taskRunContext 的在途任务立即退出，而不是阻塞到 drain 超时或自身长超时。
func TestStopAllTasksCancelsTaskRunContext(t *testing.T) {
	resetSchedulerForTest(t)

	started := make(chan struct{})
	exited := make(chan struct{})
	Register("task-ctx-cancel-probe", time.Hour, false, func() {
		ctx, cancel := context.WithTimeout(taskRunContext(), 10*time.Second)
		defer cancel()
		close(started)
		<-ctx.Done()
		close(exited)
	})

	tasksMu.RLock()
	entry := tasks["task-ctx-cancel-probe"]
	tasksMu.RUnlock()
	if entry == nil {
		t.Fatal("probe task was not registered")
	}

	triggerTask(entry, "test")
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("probe task did not start")
	}

	stopStart := time.Now()
	stopDone := make(chan struct{})
	go func() {
		StopAllTasks()
		close(stopDone)
	}()

	select {
	case <-stopDone:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("StopAllTasks did not finish within 1.5s: in-flight task context was not canceled on shutdown")
	}
	if elapsed := time.Since(stopStart); elapsed > 1500*time.Millisecond {
		t.Fatalf("StopAllTasks took %v, want prompt cancellation", elapsed)
	}
	select {
	case <-exited:
	default:
		t.Fatal("StopAllTasks returned before task fn exited on ctx cancellation")
	}
}

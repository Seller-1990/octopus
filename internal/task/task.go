package task

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bestruirui/octopus/internal/utils/log"
	"github.com/bestruirui/octopus/internal/utils/safe"
)

// taskOverrunGrace 任务 fn 在配置的 ctx 超时之外再多给一段宽限期；
// 超时后仍不返回视为失控，记录栈摘要并计数，避免永远占着 running 标志与 goroutine。
const taskOverrunGrace = 30 * time.Second

type taskEntry struct {
	name        string
	fn          func()
	timeout     time.Duration
	runOnStart  bool
	phase       time.Duration
	ticker      *time.Ticker
	stopCh      chan struct{}
	doneCh      chan struct{}
	updateCh    chan struct{}
	stopOnce    sync.Once
	interval    atomic.Int64
	loopStarted atomic.Bool
	running     atomic.Bool
}

var (
	tasks               = make(map[string]*taskEntry)
	tasksMu             sync.RWMutex
	schedulerStarted    atomic.Bool
	stopAllOnce         sync.Once
	tasksStopped        atomic.Bool
	taskOverruns        atomic.Uint64
	taskOverrunGraceVal atomic.Int64
	testAllowRegister   func() bool

	shutdownDrainTimeout = 8 * time.Second

	// taskRunCtx 是所有后台任务的超时父上下文：停机时 stopAllTasksAndDrain 先取消它，
	// 让在途 HTTP/DB 任务立即收到 ctx.Done，而不是干等自身分钟级超时或 drain 上限。
	runCtxMu         sync.Mutex
	runCtx           context.Context
	runCancel        context.CancelFunc
	inFlightMu       sync.Mutex
	inFlightStopping bool
	inFlightCount    int
	inFlightZeroCh   = closedSignalChan()
)

// taskRunContext 返回当前调度周期的任务根上下文。StopAllTasks 取消后，若测试或下一次
// 初始化已将 tasksStopped 复位为 false，则按需惰性重建未取消的根上下文。
func taskRunContext() context.Context {
	runCtxMu.Lock()
	defer runCtxMu.Unlock()
	if runCtx == nil || (runCtx.Err() != nil && !tasksStopped.Load()) {
		runCtx, runCancel = context.WithCancel(context.Background())
	}
	return runCtx
}

func closedSignalChan() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

func init() {
	taskOverrunGraceVal.Store(int64(taskOverrunGrace))
}

// executeEntryFn 在 entry.fn() 本体真正执行期间持有在途计数。
// 注意：runTaskFn 的看门狗超时只会返回包装 goroutine，不会终止内层 fn goroutine，
// 因此计数必须挂在 fn 本体上直到其真实返回，避免停机在 fn 仍写 SQLite 时关闭 DB。
func executeEntryFn(fn func()) {
	inFlightMu.Lock()
	if inFlightStopping {
		// 停机 drain 已开始：拒绝新任务进入，保证在途计数只减不增。
		inFlightMu.Unlock()
		return
	}
	if inFlightCount == 0 {
		inFlightZeroCh = make(chan struct{})
	}
	inFlightCount++
	inFlightMu.Unlock()

	defer func() {
		inFlightMu.Lock()
		inFlightCount--
		if inFlightCount == 0 {
			close(inFlightZeroCh)
		}
		inFlightMu.Unlock()
	}()
	fn()
}

// drainInFlightTasks 在有界 timeout 内等待当前所有在途 fn 本体退出。
func drainInFlightTasks(timeout time.Duration) bool {
	inFlightMu.Lock()
	zeroCh := inFlightZeroCh
	remaining := inFlightCount
	inFlightMu.Unlock()
	if remaining == 0 {
		return true
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-zeroCh:
		return true
	case <-timer.C:
		inFlightMu.Lock()
		left := inFlightCount
		inFlightMu.Unlock()
		log.Warnf("task shutdown drain timed out after %s with %d task fn(s) still running; continuing shutdown", timeout, left)
		return false
	}
}

// StopAllTasks 停止所有已注册任务的调度循环（幂等），并在有界预算内等待在途任务 fn 退出。
// 在 LIFO shutdown 钩子中本钩子最先执行（task.Init 晚于 db.Close/flush 注册），
// 保证停任务发生在 RelayLogFlushPending 和 db.Close 之前。
func StopAllTasks() {
	stopAllOnce.Do(func() {
		stopAllTasksAndDrain(shutdownDrainTimeout)
	})
}

func stopAllTasksAndDrain(timeout time.Duration) {
	tasksStopped.Store(true)
	// 在 inFlightMu 下设置停止栅栏，先于 drain 快照：此后 executeEntryFn 不会再新增计数。
	inFlightMu.Lock()
	inFlightStopping = true
	inFlightMu.Unlock()

	tasksMu.Lock()
	entries := make([]*taskEntry, 0, len(tasks))
	for _, entry := range tasks {
		entries = append(entries, entry)
	}
	tasksMu.Unlock()
	for _, entry := range entries {
		entry.stopOnce.Do(func() {
			close(entry.stopCh)
		})
	}
	runCtxMu.Lock()
	if runCancel != nil {
		runCancel()
	}
	runCtxMu.Unlock()
	drainInFlightTasks(timeout)
}

// TaskOverrunCount 返回触发硬超时看门狗的任务执行次数。
func TaskOverrunCount() uint64 {
	return taskOverruns.Load()
}

// Register 注册一个定时任务
// runOnStart: 是否在启动时立即执行一次
func Register(name string, interval time.Duration, runOnStart bool, fn func()) {
	registerTask(name, interval, 0, 0, runOnStart, fn)
}

// RegisterWithPhase 注册带相位偏移的定时任务：首个 ticker 事件延后 phase
// 再触发。用于错开同周期任务，避免多个周期写者同相启动、每次同时抢
// SQLite 写锁（N2：stats_save 与 usage_maintenance 同为 10 分钟且同相，
// 观测到 usage 聚合每轮 busy_timeout 超时失败）。
func RegisterWithPhase(name string, interval, phase time.Duration, runOnStart bool, fn func()) {
	registerTask(name, interval, phase, 0, runOnStart, fn)
}

// RegisterWithTimeout 注册带执行超时预算的定时任务，超时预算同时驱动看门狗的硬超时判定。
func RegisterWithTimeout(name string, interval, phase, timeout time.Duration, runOnStart bool, fn func()) {
	registerTask(name, interval, phase, timeout, runOnStart, fn)
}

func registerTask(name string, interval, phase, timeout time.Duration, runOnStart bool, fn func()) {
	tasksMu.Lock()
	stopped := tasksStopped.Load()
	registerAllowed := !stopped && (testAllowRegister == nil || testAllowRegister())
	if _, exists := tasks[name]; exists {
		tasksMu.Unlock()
		log.Warnf("task %s already registered, skipping", name)
		return
	}
	if !registerAllowed {
		tasksMu.Unlock()
		return
	}

	entry := &taskEntry{
		name:       name,
		fn:         fn,
		timeout:    timeout,
		runOnStart: runOnStart,
		phase:      phase,
		stopCh:     make(chan struct{}),
		doneCh:     make(chan struct{}),
		updateCh:   make(chan struct{}, 1),
	}
	entry.interval.Store(int64(max(interval, 0)))
	tasks[name] = entry
	tasksMu.Unlock()

	if stopped {
		entry.stopOnce.Do(func() {
			close(entry.stopCh)
		})
		return
	}
	if schedulerStarted.Load() {
		startTaskLoop(entry)
	}
	log.Debugf("task %s registered with interval %v, phase %v, runOnStart: %v", name, interval, phase, runOnStart)
}

// Update 更新任务的执行间隔
// 当 interval 为 0 时暂停任务；后续设置为正数会复用原函数并重新启动。
func Update(name string, interval time.Duration) {
	tasksMu.RLock()
	entry, exists := tasks[name]
	tasksMu.RUnlock()
	if !exists {
		log.Warnf("task %s not found", name)
		return
	}

	entry.interval.Store(int64(max(interval, 0)))
	select {
	case entry.updateCh <- struct{}{}:
		log.Infof("task %s interval updated to %v", name, interval)
	default:
		// A pending notification will read the latest atomic interval.
	}
}

// RUN 启动所有已注册任务。
// 调用方（cmd/start.go）在独立 goroutine 中执行；各任务循环自带生命周期，
// 启动后 RUN 直接返回——不再 park 一个无意义的常驻 goroutine（F21），
// 主流程由 shutdown.Listen 阻塞。
func RUN() {
	startScheduler()
}

func startScheduler() {
	tasksMu.RLock()
	allowed := !tasksStopped.Load() && (testAllowRegister == nil || testAllowRegister())
	tasksMu.RUnlock()
	if !allowed {
		return
	}
	schedulerStarted.Store(true)
	tasksMu.RLock()
	for _, entry := range tasks {
		startTaskLoop(entry)
	}
	tasksMu.RUnlock()
}

func startTaskLoop(entry *taskEntry) {
	if entry == nil || !entry.loopStarted.CompareAndSwap(false, true) {
		return
	}
	safe.Go("task-loop:"+entry.name, func() {
		runTask(entry)
	})
}

func runTask(entry *taskEntry) {
	defer close(entry.doneCh)

	// 相位偏移：先等 phase 再执行启动触发与 ticker，使同周期任务彼此错开
	// （仅启动时生效；Update 重置 ticker 沿用既有相位语义）。
	// F16：runOnStart 触发此前发生在相位等待之前，全部启动任务在 t=0 齐发，
	// 相位错峰对启动批失效——SQLite 单写者下恰是写竞争最重的时刻。
	if entry.phase > 0 {
		select {
		case <-time.After(entry.phase):
		case <-entry.stopCh:
			return
		}
	}

	// 根据配置决定是否在启动时立即执行
	if entry.runOnStart && time.Duration(entry.interval.Load()) > 0 {
		triggerTask(entry, "startup")
	}

	var tickerC <-chan time.Time
	resetTicker := func() {
		if entry.ticker != nil {
			entry.ticker.Stop()
			entry.ticker = nil
		}
		interval := time.Duration(entry.interval.Load())
		if interval > 0 {
			entry.ticker = time.NewTicker(interval)
			tickerC = entry.ticker.C
		} else {
			tickerC = nil
		}
	}
	resetTicker()
	defer func() {
		if entry.ticker != nil {
			entry.ticker.Stop()
		}
	}()

	for {
		select {
		case <-tickerC:
			triggerTask(entry, "ticker")
		case <-entry.updateCh:
			resetTicker()
		case <-entry.stopCh:
			return
		}
	}
}

func triggerTask(entry *taskEntry, trigger string) {
	if entry == nil {
		return
	}
	if !entry.running.CompareAndSwap(false, true) {
		log.Warnf("task %s skipped: previous run still in progress (trigger=%s)", entry.name, trigger)
		return
	}
	safe.Go("task-exec:"+entry.name+":"+trigger, func() {
		defer entry.running.Store(false)
		runTaskFn(entry, trigger)
	})
}

func runTaskFn(entry *taskEntry, trigger string) {
	if entry.timeout <= 0 {
		executeEntryFn(entry.fn)
		return
	}
	grace := time.Duration(taskOverrunGraceVal.Load())
	deadline := time.NewTimer(entry.timeout + grace)
	defer deadline.Stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		executeEntryFn(entry.fn)
	}()
	select {
	case <-done:
		return
	case <-deadline.C:
		taskOverruns.Add(1)
		log.Errorf("task %s overrun (trigger=%s, timeout=%s, grace=%s): fn did not return; goroutine stack summary:\n%s",
			entry.name, trigger, entry.timeout, grace, goroutineStackSummary())
	}
}

func goroutineStackSummary() string {
	buf := make([]byte, 16<<10)
	n := runtime.Stack(buf, false)
	return string(buf[:n])
}

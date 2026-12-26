package shutdown

import (
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

type logger interface {
	Infof(template string, args ...interface{})
	Errorf(template string, args ...interface{})
	Warnf(template string, args ...interface{})
	Debugf(template string, args ...interface{})
}

var ilog logger
var funcs []func() error
var stateMu sync.Mutex
var requestCh chan struct{}
var requestOnce *sync.Once
var shutdownOnce *sync.Once

var shutdownTimeout = 25 * time.Second

func Init(log logger) {
	stateMu.Lock()
	defer stateMu.Unlock()
	ilog = log
	funcs = make([]func() error, 0)
	requestCh = make(chan struct{})
	requestOnce = &sync.Once{}
	shutdownOnce = &sync.Once{}
}

func Register(fn func() error) {
	stateMu.Lock()
	defer stateMu.Unlock()
	funcs = append(funcs, fn)
}

func Listen() {
	quit := make(chan os.Signal, 1)
	// 注意：不要加入 SIGHUP——其惯用语义是"重载配置"而非终止，
	// SSH 断开/supervisor 重载发送 SIGHUP 会导致服务意外退出。
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(quit)
	ilog.Infof("Program started, press Ctrl+C to exit")

	stateMu.Lock()
	requested := requestCh
	stateMu.Unlock()
	select {
	case sig := <-quit:
		ilog.Warnf("Received exit signal: %v", sig)
	case <-requested:
		ilog.Warnf("Received application shutdown request")
	}
	Shutdown()
}

func Shutdown() {
	stateMu.Lock()
	once := shutdownOnce
	stateMu.Unlock()
	if once == nil {
		return
	}
	once.Do(func() {
		stateMu.Lock()
		hooks := append([]func() error(nil), funcs...)
		stateMu.Unlock()
		deadline := time.NewTimer(shutdownTimeout)
		defer deadline.Stop()
		for i := len(hooks) - 1; i >= 0; i-- {
			select {
			case <-deadline.C:
				ilog.Errorf("Shutdown global deadline %s exceeded; %d hook(s) not executed (starting at index %d)", shutdownTimeout, i+1, i)
				return
			default:
			}
			done := make(chan error, 1)
			go func(index int) {
				done <- hooks[index]()
			}(i)
			select {
			case err := <-done:
				if err != nil {
					ilog.Errorf("Closing functions execution failed: %v", err)
				}
			case <-deadline.C:
				ilog.Errorf("Shutdown global deadline %s exceeded while hook %d was running; remaining %d hook(s) skipped", shutdownTimeout, i, i)
				return
			}
		}
		ilog.Infof("Shutdown completed successfully")
	})
}

// Request asks the goroutine blocked in Listen to run the normal shutdown path.
func Request() {
	stateMu.Lock()
	ch := requestCh
	once := requestOnce
	stateMu.Unlock()
	if ch == nil || once == nil {
		return
	}
	once.Do(func() { close(ch) })
}

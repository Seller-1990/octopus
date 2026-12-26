package shutdown

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

type testLogger struct {
	mu     sync.Mutex
	errors []string
	infos  []string
}

func (l *testLogger) Infof(template string, args ...interface{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.infos = append(l.infos, fmt.Sprintf(template, args...))
}
func (l *testLogger) Errorf(template string, args ...interface{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.errors = append(l.errors, fmt.Sprintf(template, args...))
}
func (l *testLogger) Warnf(string, ...interface{})  {}
func (l *testLogger) Debugf(string, ...interface{}) {}

func (l *testLogger) errorText() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return fmt.Sprint(l.errors)
}

func (l *testLogger) infoText() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return fmt.Sprint(l.infos)
}

func TestRequestRunsShutdownHooksOnceInReverseOrder(t *testing.T) {
	Init(&testLogger{})

	var mu sync.Mutex
	order := make([]string, 0, 2)
	register := func(name string) {
		Register(func() error {
			mu.Lock()
			defer mu.Unlock()
			order = append(order, name)
			return nil
		})
	}
	register("first")
	register("second")

	done := make(chan struct{})
	go func() {
		Listen()
		close(done)
	}()
	Request()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Listen did not return after Request")
	}

	Request()
	Shutdown()
	mu.Lock()
	defer mu.Unlock()
	if got := fmt.Sprint(order); got != "[second first]" {
		t.Fatalf("shutdown hook order = %s, want [second first]", got)
	}
}

func TestShutdownGlobalDeadlineStopsWaiting(t *testing.T) {
	originalTimeout := shutdownTimeout
	shutdownTimeout = 200 * time.Millisecond
	defer func() { shutdownTimeout = originalTimeout }()

	log := &testLogger{}
	Init(log)

	var mu sync.Mutex
	order := make([]string, 0, 3)
	register := func(name string, fn func() error) {
		Register(fn)
	}
	register("first", func() error {
		mu.Lock()
		order = append(order, "first")
		mu.Unlock()
		return nil
	})
	register("second", func() error {
		mu.Lock()
		order = append(order, "second")
		mu.Unlock()
		time.Sleep(5 * time.Second)
		return nil
	})
	register("third", func() error {
		mu.Lock()
		order = append(order, "third")
		mu.Unlock()
		return nil
	})

	start := time.Now()
	Shutdown()
	elapsed := time.Since(start)
	if elapsed >= time.Second {
		t.Fatalf("Shutdown took %s, want <1s", elapsed)
	}
	Shutdown()

	mu.Lock()
	gotOrder := fmt.Sprint(order)
	mu.Unlock()
	if gotOrder != "[third second]" {
		t.Fatalf("executed hook order = %s, want [third second]", gotOrder)
	}
	if errText := log.errorText(); !strings.Contains(errText, "deadline") || !strings.Contains(errText, "hook 1") {
		t.Fatalf("expected deadline error log with hook index, got %s", errText)
	}
	if infoText := log.infoText(); strings.Contains(infoText, "Shutdown completed successfully") {
		t.Fatalf("unexpected success log after deadline: %s", infoText)
	}
}

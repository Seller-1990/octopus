package server

import (
	"fmt"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/conf"
	"github.com/bestruirui/octopus/internal/op"
)

func TestServerCloseWithOpenManagementSSEStreams(t *testing.T) {
	previousConf := conf.AppConfig
	t.Cleanup(func() { conf.AppConfig = previousConf })
	t.Setenv("OCTOPUS_IMAGES_BODY_TMP_DIR", t.TempDir())

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()

	conf.AppConfig.Server.Host = "127.0.0.1"
	conf.AppConfig.Server.Port = port
	conf.AppConfig.Server.TrustedProxies = nil
	conf.AppConfig.Log.Access.Enabled = false

	if err := Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = Close()
		}
	})

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	const streams = 6
	var wg sync.WaitGroup

	for i := 0; i < streams; i++ {
		token, err := op.RelayLogStreamTokenCreate()
		if err != nil {
			t.Fatalf("token: %v", err)
		}
		path := fmt.Sprintf("/api/v1/notify/stream?token=%s", token)
		if i%2 == 1 {
			path = fmt.Sprintf("/api/v1/log/overview/stream?token=%s", token)
		}
		wg.Add(1)
		go func(u string) {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodGet, u, nil)
			client := &http.Client{}
			resp, err := client.Do(req)
			if err == nil {
				buf := make([]byte, 64)
				_, _ = resp.Body.Read(buf)
				_ = resp.Body.Close()
			}
		}(base + path)
	}
	time.Sleep(250 * time.Millisecond)

	start := time.Now()
	closeErr := Close()
	dt := time.Since(start)
	closed = true

	doneWait := make(chan struct{})
	go func() { wg.Wait(); close(doneWait) }()
	select {
	case <-doneWait:
	case <-time.After(2 * time.Second):
		t.Fatal("SSE reader goroutines did not finish within 2s after Close()")
	}

	if closeErr != nil || dt > time.Second {
		t.Fatalf("Close() with open SSE streams took %v (want <1s) and err=%v (want nil, no Shutdown deadline exceeded)", dt.Round(time.Millisecond), closeErr)
	}
}

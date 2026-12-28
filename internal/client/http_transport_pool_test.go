package client

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConcurrentUpstreamLoadReusesKeepAliveConnections(t *testing.T) {
	var newConns atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Small delay guarantees all 20 client workers overlap in flight, forcing
		// connections into idle pool simultaneously on response return.
		time.Sleep(3 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	srv.Config.ConnState = func(c net.Conn, state http.ConnState) {
		if state == http.StateNew {
			newConns.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()

	c, err := GetHTTPClientSystemProxy(false)
	if err != nil {
		t.Fatalf("GetHTTPClientSystemProxy failed: %v", err)
	}

	// Warm one connection into pool before measurement.
	warmReq, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	warmResp, err := c.Do(warmReq)
	if err != nil {
		t.Fatalf("warmup request failed: %v", err)
	}
	_, _ = io.Copy(io.Discard, warmResp.Body)
	_ = warmResp.Body.Close()

	before := newConns.Load()
	const workers = 20
	const perWorker = 25
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < perWorker; j++ {
				req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
				resp, err := c.Do(req)
				if err != nil {
					errCh <- err
					return
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					errCh <- &statusErr{code: resp.StatusCode}
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent request failed: %v", err)
	}

	opened := newConns.Load() - before
	// With an adequate per-host idle pool (>= workers), 20 workers need ~20 persistent
	// sockets across all 25 waves. With Go's default MaxIdleConnsPerHost=2, almost every
	// wave opens ~18 fresh sockets (hundreds total).
	if opened > 60 {
		t.Fatalf("opened %d new TCP connections for %d requests across %d workers, want <= 60 (keep-alive pool too small)", opened, workers*perWorker, workers)
	}
}

type statusErr struct{ code int }

func (e *statusErr) Error() string {
	return "unexpected HTTP status " + strconv.Itoa(e.code)
}

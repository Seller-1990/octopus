package handlers

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestLiveStreamLifecycleConcurrentStopAndReset(t *testing.T) {
	InitLiveStreamContext()
	defer InitLiveStreamContext()

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				if id%2 == 0 {
					StopLiveStreams()
				} else {
					_ = LiveStreamContext()
				}
			}
		}(g)
	}
	wg.Wait()
	StopLiveStreams()
	select {
	case <-LiveStreamContext().Done():
	default:
		t.Fatal("LiveStreamContext should be canceled after StopLiveStreams")
	}
	// Reset restores a non-canceled context.
	InitLiveStreamContext()
	select {
	case <-LiveStreamContext().Done():
		t.Fatal("LiveStreamContext should be active after InitLiveStreamContext")
	default:
	}
}

func TestHTTPServerShutdownClosesLiveStreamsAndDrainsSlowRequest(t *testing.T) {
	InitLiveStreamContext()
	defer InitLiveStreamContext()

	mux := http.NewServeMux()
	mux.HandleFunc("/live", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-LiveStreamContext().Done():
		}
	})
	started := make(chan struct{})
	mux.HandleFunc("/slow-normal", func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-time.After(200 * time.Millisecond):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("done"))
		case <-r.Context().Done():
		}
	})

	ts := httptest.NewUnstartedServer(mux)
	ts.Config.RegisterOnShutdown(StopLiveStreams)
	ts.Start()
	defer ts.Close()

	// Open live stream in background.
	liveDone := make(chan struct{})
	go func() {
		defer close(liveDone)
		client := &http.Client{}
		resp, err := client.Get(ts.URL + "/live")
		if err == nil {
			buf := make([]byte, 8)
			_, _ = resp.Body.Read(buf)
			_ = resp.Body.Close()
		}
	}()
	time.Sleep(50 * time.Millisecond)

	type slowRes struct {
		code int
		body string
	}
	slowDone := make(chan slowRes, 1)
	go func() {
		resp, err := http.Get(ts.URL + "/slow-normal")
		if err != nil {
			slowDone <- slowRes{code: -1}
			return
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		slowDone <- slowRes{code: resp.StatusCode, body: string(b)}
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("slow request did not reach handler before shutdown")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	start := time.Now()
	if err := ts.Config.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown err=%v (elapsed=%v)", err, time.Since(start))
	}
	t.Logf("measured Shutdown with live SSE elapsed=%s", time.Since(start).Round(time.Millisecond))

	select {
	case <-liveDone:
	case <-time.After(2 * time.Second):
		t.Fatal("live SSE connection did not finish after Shutdown")
	}
	res := <-slowDone
	if res.code != http.StatusOK || res.body != "done" {
		t.Fatalf("slow in-flight request not drained properly: %+v", res)
	}
}

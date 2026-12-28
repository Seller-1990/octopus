package handlers

import (
	"context"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/op"
	"github.com/gin-gonic/gin"
)

func TestLiveSSEHeaderFlushWithinBudgetProperty(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/notify", streamNotify)
	r.GET("/overview", streamLiveOverview)

	srv := httptest.NewServer(r)
	defer srv.Close()

	rng := rand.New(rand.NewSource(20261228))
	paths := []string{"/notify", "/overview"}

	for round := 0; round < 12; round++ {
		// Open 1-4 concurrent streams per round and measure time until HTTP headers arrive.
		n := 1 + rng.Intn(4)
		var mu sync.Mutex
		bodies := make([]io.ReadCloser, 0, n)
		t.Cleanup(func() {
			mu.Lock()
			for _, b := range bodies {
				_ = b.Close()
			}
			mu.Unlock()
		})

		start := time.Now()
		for i := 0; i < n; i++ {
			token, err := op.RelayLogStreamTokenCreate()
			if err != nil {
				t.Fatalf("token create: %v", err)
			}
			path := paths[rng.Intn(len(paths))]
			req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+path+"?token="+token, nil)
			client := &http.Client{Timeout: 800 * time.Millisecond}
			resp, err := client.Do(req)
			elapsed := time.Since(start)
			if err != nil {
				t.Fatalf("round %d stream %d (%s): SSE response headers not flushed within 800ms (elapsed=%v): %v", round, i, path, elapsed.Round(time.Millisecond), err)
			}
			if resp.StatusCode != http.StatusOK {
				_ = resp.Body.Close()
				t.Fatalf("status=%d, want 200", resp.StatusCode)
			}
			mu.Lock()
			bodies = append(bodies, resp.Body)
			mu.Unlock()
			time.Sleep(time.Duration(rng.Intn(3)) * time.Millisecond)
		}
		mu.Lock()
		for _, b := range bodies {
			_ = b.Close()
		}
		bodies = bodies[:0]
		mu.Unlock()
	}
}

func TestLiveSSEEndpointContentTypeStillSSE(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/notify", streamNotify)
	srv := httptest.NewServer(r)
	defer srv.Close()

	token, _ := op.RelayLogStreamTokenCreate()
	req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/notify?token=%s", srv.URL, token), nil)
	client := &http.Client{Timeout: 2 * time.Second}
	ctx, cancel := context.WithTimeout(req.Context(), 2*time.Second)
	defer cancel()
	req = req.WithContext(ctx)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if got := resp.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", got)
	}
}

// Command mockbench 提供第一阶段冻结口径的模拟上游服务器与固定负载发生器，
// 用于在完全相同负载下做 A/B 吞吐与内存对比。不依赖仓库内部包，可独立构建。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	nonStreamResp = `{"id":"chatcmpl-mock","object":"chat.completion","created":1700000000,"model":"mock-model","choices":[{"index":0,"message":{"role":"assistant","content":"Hello world from mock model."},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":8,"total_tokens":18}}`
	modelListResp = `{"object":"list","data":[{"id":"mock-model","object":"model","created":1700000000,"owned_by":"mock"}]}`
)

func buildSSEBody() string {
	chunks := make([]string, 100)
	for i := 0; i < 100; i++ {
		chunks[i] = fmt.Sprintf("data: {\"id\":\"chatcmpl-mock\",\"object\":\"chat.completion.chunk\",\"created\":1700000000,\"model\":\"mock-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"tok%d \"},\"finish_reason\":null}]}\n\n", i)
	}
	return strings.Join(chunks, "") + "data: {\"id\":\"chatcmpl-mock\",\"object\":\"chat.completion.chunk\",\"created\":1700000000,\"model\":\"mock-model\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":100,\"total_tokens\":110}}\n\ndata: [DONE]\n\n"
}

func runServer(addr string) error {
	sseBody := buildSSEBody()
	srv := &http.Server{
		Addr:              addr,
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/models" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, modelListResp)
				return
			}
			raw, _ := io.ReadAll(r.Body)
			if strings.Contains(string(raw), `"stream":true`) || strings.Contains(string(raw), `"stream": true`) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				// 与基线相同：分两次写入并 flush，避免压测器自身受 100 次系统调用瓶颈限制。
				_, _ = io.WriteString(w, sseBody[:len(sseBody)/2])
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				_, _ = io.WriteString(w, sseBody[len(sseBody)/2:])
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, nonStreamResp)
		}),
	}
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

func runLoad(targetURL, token, body string, n, conc int) error {
	tr := &http.Transport{
		MaxIdleConns:        conc * 2,
		MaxIdleConnsPerHost: conc * 2,
		MaxConnsPerHost:     conc * 2,
		IdleConnTimeout:     60 * time.Second,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 30 * time.Second}
	doOne := func() (int, time.Duration, int64) {
		req, err := http.NewRequest(http.MethodPost, targetURL, strings.NewReader(body))
		if err != nil {
			return -1, 0, 0
		}
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		t0 := time.Now()
		resp, err := client.Do(req)
		if err != nil {
			return -1, 0, 0
		}
		ln, _ := io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, time.Since(t0), ln
	}
	for i := 0; i < 50; i++ {
		doOne()
	}
	var okCount atomic.Int64
	var totalBytes atomic.Int64
	lat := make([]time.Duration, n)
	var mu sync.Mutex
	idx := 0
	tStart := time.Now()
	var wg sync.WaitGroup
	for c := 0; c < conc; c++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				if idx >= n {
					mu.Unlock()
					return
				}
				cur := idx
				idx++
				mu.Unlock()
				code, dt, ln := doOne()
				if code == http.StatusOK {
					okCount.Add(1)
					totalBytes.Add(ln)
				}
				mu.Lock()
				lat[cur] = dt
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	wall := time.Since(tStart).Seconds()
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	ok := okCount.Load()
	res := map[string]any{
		"n": n, "conc": conc, "ok": ok, "errors": n - int(ok),
		"p50_ms":    float64(lat[n/2].Nanoseconds()) / 1e6,
		"p95_ms":    float64(lat[int(float64(n)*0.95)].Nanoseconds()) / 1e6,
		"p99_ms":    float64(lat[int(float64(n)*0.99)].Nanoseconds()) / 1e6,
		"max_ms":    float64(lat[n-1].Nanoseconds()) / 1e6,
		"wall_ms":   wall * 1000,
		"rps":       float64(n) / wall,
		"avg_bytes": float64(totalBytes.Load()) / float64(max64(1, ok)),
	}
	b, err := json.Marshal(res)
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(append(b, '\n'))
	return err
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func main() {
	mode := flag.String("mode", "server", "server or load")
	addr := flag.String("addr", "127.0.0.1:18992", "listen address")
	targetURL := flag.String("url", "", "target url for load")
	token := flag.String("token", "", "bearer token")
	body := flag.String("body", `{"model":"mock-model","stream":false,"messages":[{"role":"user","content":"hi"}]}`, "request body")
	n := flag.Int("n", 2000, "requests")
	conc := flag.Int("conc", 16, "concurrency")
	flag.Parse()

	var err error
	switch *mode {
	case "server":
		err = runServer(*addr)
	case "load":
		err = runLoad(*targetURL, *token, *body, *n, *conc)
	default:
		err = fmt.Errorf("unknown mode %q", *mode)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

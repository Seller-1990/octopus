package main

import (
	"strings"
	"testing"
)

// TestFrozenWorkloadByteSizes 锁定冻结压测负载的字节规模，防止尺子被悄悄改动。
func TestFrozenWorkloadByteSizes(t *testing.T) {
	if len(nonStreamResp) != 279 {
		t.Fatalf("nonStreamResp length = %d, want 279 bytes", len(nonStreamResp))
	}
	sse := buildSSEBody()
	if len(sse) != 18139 {
		t.Fatalf("SSE payload length = %d, want 18139 bytes", len(sse))
	}
	if !strings.Contains(sse, `"usage":{"prompt_tokens":10,"completion_tokens":100,"total_tokens":110}`) {
		t.Fatal("SSE workload must carry usage in terminal chunk for billing measurement")
	}
	if !strings.HasSuffix(sse, "data: [DONE]\n\n") {
		t.Fatal("SSE workload must end with [DONE]")
	}
}

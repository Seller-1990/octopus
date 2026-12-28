package relay

import (
	"runtime"
	"testing"
)

func TestIsEmptyRawNonStreamBodyVerdictsUnchanged(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"", true},
		{"   \n\t ", true},
		{"null", true}, // json.Unmarshal into struct on "null" leaves zero-value fields
		{"{}", true},
		{"[]", false}, // array unmarshal into struct errors -> non-empty per baseline
		{"plain text error", false},
		{`{"choices":[]}`, true},
		{`{"choices":[{"message":{"content":"hi"}}]}`, false},
		{`{"data":[],"output":[],"content":[]}`, true},
		{`{"data":[1]}`, false},
		{`{"error":null}`, true},
		{`{"error":{}}`, true},
		{`{"error":{"message":"bad"}}`, false},
		{`{"choices":[],"content":"ok"}`, false},
	}
	for _, tc := range cases {
		if got := isEmptyRawNonStreamBody([]byte(tc.in)); got != tc.want {
			t.Errorf("isEmptyRawNonStreamBody(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestIsEmptyRawNonStreamBodyZeroHeapAllocations(t *testing.T) {
	if raceDetectorEnabled {
		t.Skip("race detector shadow bookkeeping perturbs runtime.MemStats.TotalAlloc; budget enforced in non-race builds")
	}
	sample := []byte(`{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"mock-model","choices":[{"index":0,"message":{"role":"assistant","content":"hello world response payload"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":100,"total_tokens":110}}`)
	// Warmup before measuring.
	for i := 0; i < 100; i++ {
		_ = isEmptyRawNonStreamBody(sample)
	}
	const n = 20000
	var m1, m2 runtime.MemStats
	runtime.ReadMemStats(&m1)
	for i := 0; i < n; i++ {
		_ = isEmptyRawNonStreamBody(sample)
	}
	runtime.ReadMemStats(&m2)
	avgBytes := float64(m2.TotalAlloc-m1.TotalAlloc) / float64(n)
	t.Logf("isEmptyRawNonStreamBody average heap alloc = %.2f B/call", avgBytes)
	if avgBytes > 1 {
		t.Fatalf("expected zero heap allocation in isEmptyRawNonStreamBody, got %.2f B/call", avgBytes)
	}
}

func BenchmarkIsEmptyRawNonStreamBody(b *testing.B) {
	sample := []byte(`{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"mock-model","choices":[{"index":0,"message":{"role":"assistant","content":"hello world response payload"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":100,"total_tokens":110}}`)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = isEmptyRawNonStreamBody(sample)
	}
}

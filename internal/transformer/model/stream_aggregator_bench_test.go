package model

import "testing"

func BenchmarkStreamAggregator1000Deltas(b *testing.B) {
	c := "tok"
	tmpl := &InternalLLMResponse{
		ID: "chatcmpl-bench", Object: "chat.completion.chunk", Created: 1700000000, Model: "m",
		Choices: []Choice{{Index: 0, Delta: &Message{Role: "assistant", Content: MessageContent{Content: &c}}}},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		agg := &StreamAggregator{}
		for j := 0; j < 1000; j++ {
			agg.Add(tmpl)
		}
		out := agg.BuildAndReset()
		if out == nil {
			b.Fatal("nil result")
		}
	}
}

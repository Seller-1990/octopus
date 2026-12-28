package model

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"runtime"
	"sort"
	"testing"
)

var retainedAggregatorSink *StreamAggregator

// measureAggregatorRetainedHeap 测量仅被聚合器引用的分片在 GC 后驻留的堆字节数。
func measureAggregatorRetainedHeap(n int) uint64 {
	retainedAggregatorSink = nil
	runtime.GC()
	runtime.GC()
	var m1, m2 runtime.MemStats
	agg := &StreamAggregator{}
	retainedAggregatorSink = agg
	runtime.ReadMemStats(&m1)
	for i := 0; i < n; i++ {
		content := "hello world"
		agg.Add(&InternalLLMResponse{
			ID:      fmt.Sprintf("chatcmpl-retain-%d", i%3),
			Object:  "chat.completion.chunk",
			Created: 1700000000,
			Model:   "gpt-test",
			Choices: []Choice{{Index: 0, Delta: &Message{Role: "assistant", Content: MessageContent{Content: &content}}}},
		})
	}
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&m2)
	runtime.KeepAlive(agg)
	runtime.KeepAlive(retainedAggregatorSink)
	retainedAggregatorSink = nil
	return m2.HeapAlloc - m1.HeapAlloc
}

func medianUint64(vals []uint64) uint64 {
	sort.Slice(vals, func(i, j int) bool { return vals[i] < vals[j] })
	return vals[len(vals)/2]
}

func TestStreamAggregatorDoesNotRetainAllChunkStructs(t *testing.T) {
	var g1000, g2000 []uint64
	for i := 0; i < 3; i++ {
		g1000 = append(g1000, measureAggregatorRetainedHeap(1000))
		g2000 = append(g2000, measureAggregatorRetainedHeap(2000))
	}
	m1, m2 := medianUint64(g1000), medianUint64(g2000)
	perChunk := float64(int64(m2)-int64(m1)) / 1000.0
	t.Logf("retained heap slope per chunk: %.1f B/chunk (m1000=%.1fKiB, m2000=%.1fKiB)", perChunk, float64(m1)/1024, float64(m2)/1024)
	if perChunk > 200 {
		t.Fatalf("stream aggregator retains chunk structures: %.1f B/chunk > 200 B/chunk budget", perChunk)
	}
}

func TestStreamAggregatorDifferentialRandomized(t *testing.T) {
	rng := rand.New(rand.NewSource(424242))
	texts := []string{"a", "bc", "", "汉字", "line\nbreak", "quote\""}
	for iter := 0; iter < 1500; iter++ {
		agg := &StreamAggregator{}
		// reference using independent retained-chunk implementation (oracle built below)
		oracle := newOracleAggregator()
		steps := 5 + rng.Intn(60)
		for s := 0; s < steps; s++ {
			act := rng.Intn(12)
			switch act {
			case 0:
				agg.Add(nil)
				oracle.Add(nil)
			case 1:
				c := &InternalLLMResponse{Object: "[DONE]"}
				agg.Add(c)
				oracle.Add(c)
			case 2:
				got := agg.BuildAndReset()
				want := oracle.BuildAndReset()
				gb, _ := json.Marshal(got)
				wb, _ := json.Marshal(want)
				if string(gb) != string(wb) {
					t.Fatalf("iter %d step %d BuildAndReset mismatch:\n got=%s\nwant=%s", iter, s, gb, wb)
				}
			case 3:
				agg.Reset()
				oracle.Reset()
			case 4, 5:
				got := agg.Response()
				want := oracle.Response()
				gb, _ := json.Marshal(got)
				wb, _ := json.Marshal(want)
				if string(gb) != string(wb) {
					t.Fatalf("iter %d step %d Response mismatch:\n got=%s\nwant=%s", iter, s, gb, wb)
				}
			default:
				c := randAggChunk(rng, texts, iter)
				agg.Add(c)
				oracle.Add(c)
			}
		}
		gb, _ := json.Marshal(agg.BuildAndReset())
		wb, _ := json.Marshal(oracle.BuildAndReset())
		if string(gb) != string(wb) {
			t.Fatalf("iter %d final mismatch:\n got=%s\nwant=%s", iter, gb, wb)
		}
	}
}

func randAggChunk(rng *rand.Rand, texts []string, seed int) *InternalLLMResponse {
	c := &InternalLLMResponse{
		ID:                fmt.Sprintf("id-%d", rng.Intn(3)),
		Object:            "chat.completion.chunk",
		Created:           int64(1700000000 + rng.Intn(5)),
		Model:             []string{"m1", "", "m2"}[rng.Intn(3)],
		SystemFingerprint: "fp",
		ServiceTier:       "default",
	}
	if rng.Intn(5) == 0 {
		c.Usage = &Usage{PromptTokens: int64(rng.Intn(100)), CompletionTokens: int64(rng.Intn(100)), TotalTokens: 110}
	}
	nCh := 1 + rng.Intn(3)
	for i := 0; i < nCh; i++ {
		ct := texts[rng.Intn(len(texts))]
		d := &Message{Role: []string{"", "assistant"}[rng.Intn(2)]}
		if rng.Intn(6) != 0 {
			d.Content.Content = &ct
		}
		if rng.Intn(5) == 0 {
			r := "think-" + ct
			d.ReasoningContent = &r
		}
		if rng.Intn(6) == 0 {
			d.ToolCalls = []ToolCall{{
				Index: rng.Intn(2), ID: []string{"", "tc1", "tc2"}[rng.Intn(3)], Type: "function",
			}}
			d.ToolCalls[0].Function.Name = []string{"", "fnA", "fnB"}[rng.Intn(3)]
			d.ToolCalls[0].Function.Arguments = `{"x":` + texts[rng.Intn(2)] + `}`
			if rng.Intn(2) == 0 {
				d.ToolCalls[0].Function.Arguments = `1}`
			}
		}
		if rng.Intn(20) == 0 {
			d.Audio = &struct {
				Data       string `json:"data,omitempty"`
				ExpiresAt  int64  `json:"expires_at,omitempty"`
				ID         string `json:"id,omitempty"`
				Transcript string `json:"transcript,omitempty"`
			}{ID: "au1", ExpiresAt: int64(10 + rng.Intn(3)), Data: "DA", Transcript: "TR"}
		}
		ch := Choice{Index: rng.Intn(3), Delta: d}
		if rng.Intn(8) == 0 {
			fr := "stop"
			ch.FinishReason = &fr
		}
		c.Choices = append(c.Choices, ch)
	}
	return c
}

package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/bestruirui/octopus/internal/transformer/inbound"
	"github.com/bestruirui/octopus/internal/transformer/model"
	"github.com/bestruirui/octopus/internal/transformer/outbound"
)

func streamAggInboundTypes() []inbound.InboundType {
	return []inbound.InboundType{
		inbound.InboundTypeOpenAIChat,
		inbound.InboundTypeOpenAIResponse,
		inbound.InboundTypeAnthropic,
	}
}

func streamAggOutboundFixtures() []struct {
	name  string
	out   outbound.OutboundType
	lines []string
} {
	return []struct {
		name  string
		out   outbound.OutboundType
		lines []string
	}{
		{
			name: "openai_chat",
			out:  outbound.OutboundTypeOpenAIChat,
			lines: []string{
				`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1700000000,"model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`,
				`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1700000000,"model":"gpt-4o","choices":[{"index":0,"delta":{"content":"Hello "},"finish_reason":null}]}`,
				`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1700000000,"model":"gpt-4o","choices":[{"index":0,"delta":{"content":"世界"},"finish_reason":null}]}`,
				`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1700000000,"model":"gpt-4o","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_","arguments":"{\"ci"}}]},"finish_reason":null}]}`,
				`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1700000000,"model":"gpt-4o","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"weather","arguments":"ty\":\"SF\"}"}}]},"finish_reason":"tool_calls"}]}`,
				`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1700000000,"model":"gpt-4o","choices":[],"usage":{"prompt_tokens":30,"completion_tokens":15,"total_tokens":45,"prompt_tokens_details":{"cached_tokens":5}}}`,
				`[DONE]`,
			},
		},
		{
			name: "openai_responses",
			out:  outbound.OutboundTypeOpenAIResponse,
			lines: []string{
				`{"type":"response.created","response":{"id":"resp_1","model":"gpt-4o"}}`,
				`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","call_id":"call_1","name":"get_weather"}}`,
				`{"type":"response.function_call_arguments.delta","output_index":1,"call_id":"call_1","name":"get_weather","delta":"{\"city\":"}`,
				`{"type":"response.function_call_arguments.delta","output_index":1,"call_id":"call_1","delta":"\"SF\"}"}`,
				`{"type":"response.completed","response":{"id":"resp_1","model":"gpt-4o","status":"completed","usage":{"input_tokens":20,"output_tokens":12,"total_tokens":32}}}`,
			},
		},
		{
			name: "anthropic_messages",
			out:  outbound.OutboundTypeAnthropic,
			lines: []string{
				`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-3-5","content":[],"usage":{"input_tokens":120,"output_tokens":1}}}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello "}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"world"}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{}}}`,
				`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"city\":\"SF\"}"}}`,
				`{"type":"content_block_stop","index":1}`,
				`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":55,"cache_read_input_tokens":80}}`,
				`{"type":"message_stop"}`,
			},
		},
	}
}

func marshalStreamAggResult(t *testing.T, in model.Inbound) string {
	t.Helper()
	r, err := in.GetInternalResponse(context.Background())
	if err != nil {
		t.Fatalf("GetInternalResponse error: %v", err)
	}
	b, mErr := json.Marshal(r)
	if mErr != nil {
		t.Fatalf("marshal internal response: %v", mErr)
	}
	return string(b)
}

func TestStreamAggregationInboundCrossPathEquivalence(t *testing.T) {
	ctx := context.Background()
	for _, inType := range streamAggInboundTypes() {
		for _, fix := range streamAggOutboundFixtures() {
			outA := outbound.Get(fix.out)
			if outA == nil {
				t.Fatalf("outbound adapter %v missing", fix.out)
			}
			// 1) Chunk path equivalence: TransformStream -> TransformStream vs TransformStream -> AggregateStreamChunk.
			inLegacy := inbound.Get(inType)
			inAggOnly := inbound.Get(inType)
			agg, ok := inAggOnly.(model.StreamAggregationInbound)
			if !ok {
				t.Fatalf("inbound adapter %T (type=%v) does not implement StreamAggregationInbound", inAggOnly, inType)
			}
			agg.AggregateStreamChunk(nil) // nil must be a safe no-op

			for _, line := range fix.lines {
				chunk, err := outA.TransformStream(ctx, []byte(line))
				if err != nil {
					continue
				}
				_, _ = inLegacy.TransformStream(ctx, chunk)
				agg.AggregateStreamChunk(chunk)
			}
			gotRef := marshalStreamAggResult(t, inLegacy)
			gotNew := marshalStreamAggResult(t, inAggOnly)
			if gotRef != gotNew {
				t.Fatalf("chunk-path aggregation mismatch in=%v out=%s:\nlegacy=%s\nnew=%s", inType, fix.name, gotRef, gotNew)
			}

			// 2) Event path equivalence when outbound exposes TransformStreamEvent.
			if outEv, ok := outA.(model.OutboundStreamEventTransformer); ok {
				inEvLegacy := inbound.Get(inType)
				inEvAgg := inbound.Get(inType)
				aggEv := inEvAgg.(model.StreamAggregationInbound)
				aggEv.AggregateStreamEvents(nil)
				inEvTransformer := inEvLegacy.(model.InboundStreamEventTransformer)
				for _, line := range fix.lines {
					events, terr := outEv.TransformStreamEvent(ctx, []byte(line))
					if terr != nil || len(events) == 0 {
						continue
					}
					_, _ = inEvTransformer.TransformStreamEvents(ctx, events)
					aggEv.AggregateStreamEvents(events)
				}
				refEv := marshalStreamAggResult(t, inEvLegacy)
				newEv := marshalStreamAggResult(t, inEvAgg)
				if refEv != newEv {
					t.Fatalf("event-path aggregation mismatch in=%v out=%s:\nlegacy=%s\nnew=%s", inType, fix.name, refEv, newEv)
				}
			}
		}
	}
}

func TestStreamAggregationInboundDoneDoesNotPolluteAggregate(t *testing.T) {
	ctx := context.Background()
	for _, inType := range streamAggInboundTypes() {
		inA := inbound.Get(inType)
		agg, ok := inA.(model.StreamAggregationInbound)
		if !ok {
			t.Fatalf("inbound %T missing StreamAggregationInbound", inA)
		}
		done := &model.InternalLLMResponse{Object: "[DONE]"}
		agg.AggregateStreamChunk(done)
		agg.AggregateStreamEvents(nil)
		resp, err := inA.GetInternalResponse(ctx)
		if err != nil {
			t.Fatalf("GetInternalResponse: %v", err)
		}
		if resp != nil && resp.Object == "[DONE]" {
			t.Fatalf("[DONE] marker leaked into aggregated response for %v", inType)
		}
	}
}

func FuzzStreamAggregationInboundEquivalence(f *testing.F) {
	f.Add(int64(0), int64(0), "")
	f.Add(int64(1), int64(1), "{\"a\":1} ")
	f.Add(int64(2), int64(2), "text世界partial")
	f.Add(int64(7), int64(13), "\"}\u0000\n\r")

	f.Fuzz(func(t *testing.T, inIdx, outIdx int64, extra string) {
		inTypes := streamAggInboundTypes()
		inType := inTypes[int(inIdx%int64(len(inTypes))+int64(len(inTypes)))%len(inTypes)]
		fixes := streamAggOutboundFixtures()
		fix := fixes[int(outIdx%int64(len(fixes))+int64(len(fixes)))%len(fixes)]

		// Build a mutated sequence from the fixture lines plus fuzz-controlled tail edits.
		lines := append([]string(nil), fix.lines...)
		if strings.TrimSpace(extra) != "" && len(extra) <= 4096 {
			for i := 0; i < len(lines); i += 2 {
				lines[i] = lines[i] + extra
			}
		}
		// Deterministic extra frame from fuzz input (bounded).
		extraJSON := fmt.Sprintf(`{"id":"fuzz","object":"chat.completion.chunk","created":1700000000,"choices":[{"index":0,"delta":{"content":%q}}]}`, extra)
		lines = append(lines, extraJSON, `[DONE]`, `{"broken":`)

		ctx := context.Background()
		outA := outbound.Get(fix.out)

		inLegacy := inbound.Get(inType)
		inAgg := inbound.Get(inType)
		agg := inAgg.(model.StreamAggregationInbound)
		for _, line := range lines {
			chunk, err := outA.TransformStream(ctx, []byte(line))
			if err != nil || chunk == nil {
				continue
			}
			_, _ = inLegacy.TransformStream(ctx, chunk)
			agg.AggregateStreamChunk(chunk)
		}
		ref := marshalStreamAggResult(t, inLegacy)
		got := marshalStreamAggResult(t, inAgg)
		if ref != got {
			t.Fatalf("fuzz mismatch in=%v out=%s:\nref=%s\ngot=%s", inType, fix.name, ref, got)
		}
	})
}

func buildOpenAIChatSSEBench(deltaCount int) string {
	var b strings.Builder
	b.WriteString("data: {\"id\":\"chatcmpl-bench\",\"object\":\"chat.completion.chunk\",\"created\":1700000000,\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\"},\"finish_reason\":null}]}\n\n")
	for i := 0; i < deltaCount; i++ {
		fmt.Fprintf(&b, "data: {\"id\":\"chatcmpl-bench\",\"object\":\"chat.completion.chunk\",\"created\":1700000000,\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"token-%d \"},\"finish_reason\":null}]}\n\n", i)
	}
	b.WriteString("data: {\"id\":\"chatcmpl-bench\",\"object\":\"chat.completion.chunk\",\"created\":1700000000,\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":120,\"total_tokens\":130}}\n\n")
	b.WriteString("data: [DONE]\n\n")
	return b.String()
}

var passthroughObserverBenchSink int64

func BenchmarkPassthroughObserverAggregate(b *testing.B) {
	ctx := context.Background()
	chatSSE := buildOpenAIChatSSEBench(100)
	anthSSE := buildBenchAnthropicSSE(100)

	cases := []struct {
		name string
		in   inbound.InboundType
		out  outbound.OutboundType
		sse  string
	}{
		{"chat_in_chat_out", inbound.InboundTypeOpenAIChat, outbound.OutboundTypeOpenAIChat, chatSSE},
		{"response_in_chat_out", inbound.InboundTypeOpenAIResponse, outbound.OutboundTypeOpenAIChat, chatSSE},
		{"anthropic_in_chat_out", inbound.InboundTypeAnthropic, outbound.OutboundTypeOpenAIChat, chatSSE},
		{"chat_in_anthropic_out", inbound.InboundTypeOpenAIChat, outbound.OutboundTypeAnthropic, anthSSE},
		{"anthropic_in_anthropic_out", inbound.InboundTypeAnthropic, outbound.OutboundTypeAnthropic, anthSSE},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			payload := []byte(tc.sse)
			// Sanity outside timer: ensure measured loop really aggregates content (not dead-code eliminated).
			probeRA := &relayAttempt{
				relayRequest: &relayRequest{inAdapter: inbound.Get(tc.in)},
				outAdapter:   outbound.Get(tc.out),
			}
			probeObs := newPassthroughMetricsObserver(probeRA)
			probeObs.observe(ctx, payload)
			probeObs.finish(ctx)
			probeResp, probeErr := probeRA.inAdapter.GetInternalResponse(ctx)
			if probeErr != nil || probeResp == nil || len(probeResp.Choices) == 0 || probeResp.Usage == nil || probeResp.Usage.CompletionTokens == 0 {
				b.Fatalf("benchmark probe did not aggregate expected content/usage: resp=%v err=%v", probeResp, probeErr)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				ra := &relayAttempt{
					relayRequest: &relayRequest{inAdapter: inbound.Get(tc.in)},
					outAdapter:   outbound.Get(tc.out),
				}
				obs := newPassthroughMetricsObserver(ra)
				obs.observe(ctx, payload)
				obs.finish(ctx)
				r, err := ra.inAdapter.GetInternalResponse(ctx)
				if err != nil {
					b.Fatal(err)
				}
				if r != nil && r.Usage != nil {
					passthroughObserverBenchSink += r.Usage.CompletionTokens
				}
			}
		})
	}
}

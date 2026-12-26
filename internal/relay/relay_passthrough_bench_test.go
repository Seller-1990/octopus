package relay

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bestruirui/octopus/internal/transformer/inbound"
	transformerModel "github.com/bestruirui/octopus/internal/transformer/model"
	"github.com/bestruirui/octopus/internal/transformer/outbound"
	"github.com/gin-gonic/gin"
)

func buildBenchAnthropicSSE(deltaCount int) string {
	var sb strings.Builder
	sb.WriteString("event: message_start\n")
	sb.WriteString(`data: {"type":"message_start","message":{"id":"msg_bench","type":"message","role":"assistant","model":"claude-haiku-4-5-20251001","content":[],"usage":{"input_tokens":120,"output_tokens":1}}}` + "\n\n")
	sb.WriteString("event: content_block_start\n")
	sb.WriteString(`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n")
	for i := range deltaCount {
		fmt.Fprintf(&sb, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"chunk %d payload text\"}}\n\n", i)
	}
	sb.WriteString("event: content_block_stop\n")
	sb.WriteString(`data: {"type":"content_block_stop","index":0}` + "\n\n")
	sb.WriteString("event: message_delta\n")
	sb.WriteString(`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":240}}` + "\n\n")
	sb.WriteString("event: message_stop\n")
	sb.WriteString(`data: {"type":"message_stop"}` + "\n\n")
	return sb.String()
}

func BenchmarkHandleStreamResponsePassthroughV2(b *testing.B) {
	gin.SetMode(gin.TestMode)
	for _, deltaCount := range []int{50, 1000} {
		rawSSE := buildBenchAnthropicSSE(deltaCount)
		b.Run(fmt.Sprintf("deltas=%d", deltaCount), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(rawSSE)))
			for b.Loop() {
				recorder := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(recorder)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
				internalReq := &transformerModel.InternalLLMRequest{
					Model:        "claude-haiku-4-5-20251001",
					Stream:       boolPtr(true),
					RawAPIFormat: transformerModel.APIFormatAnthropicMessage,
				}
				ra := &relayAttempt{
					relayRequest: &relayRequest{
						c:               c,
						inAdapter:       inbound.Get(inbound.InboundTypeAnthropic),
						internalRequest: internalReq,
						metrics:         NewRelayMetrics(1, internalReq.Model, nil, internalReq),
						apiKeyID:        1,
						requestModel:    internalReq.Model,
					},
					outAdapter: outbound.Get(outbound.OutboundTypeAnthropic),
				}
				resp := &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(bytes.NewReader([]byte(rawSSE))),
				}
				pt := ra.outAdapter.(transformerModel.PassthroughCapable)
				if err := ra.handleStreamResponsePassthroughV2(context.Background(), resp, pt.PassthroughConfig()); err != nil {
					b.Fatalf("passthrough stream: %v", err)
				}
				if !bytes.Equal(recorder.Body.Bytes(), []byte(rawSSE)) {
					b.Fatalf("client SSE bytes changed")
				}
			}
		})
	}
}

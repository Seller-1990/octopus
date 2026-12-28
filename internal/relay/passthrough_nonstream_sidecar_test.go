package relay

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/bestruirui/octopus/internal/transformer/inbound"
	model "github.com/bestruirui/octopus/internal/transformer/model"
	"github.com/bestruirui/octopus/internal/transformer/outbound"
	"github.com/gin-gonic/gin"
)

// spyPassthroughInbound 包装真实入站适配器，记录是否走了带编码的 TransformResponse。
type spyPassthroughInbound struct {
	model.Inbound
	transformResponseCalls int
}

func (s *spyPassthroughInbound) TransformResponse(ctx context.Context, response *model.InternalLLMResponse) ([]byte, error) {
	s.transformResponseCalls++
	return s.Inbound.TransformResponse(ctx, response)
}

// StoreNonStreamResponse 测试侧直接委托给底层入站的轻量存储（若实现），
// 在基线上不存在该方法时回退到原 TransformResponse 以保持可编译与行为对照。
func (s *spyPassthroughInbound) StoreNonStreamResponse(response *model.InternalLLMResponse) {
	if st, ok := s.Inbound.(interface {
		StoreNonStreamResponse(*model.InternalLLMResponse)
	}); ok {
		st.StoreNonStreamResponse(response)
		return
	}
	_, _ = s.Inbound.TransformResponse(context.Background(), response)
}

type passthroughNonStreamCase struct {
	name       string
	inType     inbound.InboundType
	outType    outbound.OutboundType
	rawFmt     model.APIFormat
	contentTyp string
	body       string
}

func nonStreamPassthroughCases() []passthroughNonStreamCase {
	return []passthroughNonStreamCase{
		{
			name:       "chat",
			inType:     inbound.InboundTypeOpenAIChat,
			outType:    outbound.OutboundTypeOpenAIChat,
			rawFmt:     model.APIFormatOpenAIChatCompletion,
			contentTyp: "application/json; charset=utf-8",
			body:       `{"id":"chatcmpl-1","object":"chat.completion","created":1700000000,"model":"gpt-4o-upstream","choices":[{"index":0,"message":{"role":"assistant","content":"hello world","tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"abc\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":42,"completion_tokens":17,"total_tokens":59,"prompt_tokens_details":{"cached_tokens":8}}}`,
		},
		{
			name:       "anthropic",
			inType:     inbound.InboundTypeAnthropic,
			outType:    outbound.OutboundTypeAnthropic,
			rawFmt:     model.APIFormatAnthropicMessage,
			contentTyp: "application/json",
			body:       `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"thinking","thinking":"let me think","signature":"sig-xyz"},{"type":"text","text":"answer"}],"stop_reason":"end_turn","usage":{"input_tokens":31,"output_tokens":12,"cache_read_input_tokens":5}}`,
		},
		{
			name:       "openai_responses_collect_metrics_false",
			inType:     inbound.InboundTypeOpenAIResponse,
			outType:    outbound.OutboundTypeOpenAIResponse,
			rawFmt:     model.APIFormatOpenAIResponse,
			contentTyp: "application/json",
			body:       `{"id":"resp_123","object":"response","created_at":1700000000,"status":"completed","model":"gpt-4.1","output":[{"type":"reasoning","id":"rs_1","summary":[]},{"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"hi there","annotations":[]}]}],"usage":{"input_tokens":20,"output_tokens":9,"total_tokens":29,"input_tokens_details":{"cached_tokens":4}}}`,
		},
		{
			name:       "openai_embedding_collect_metrics_false",
			inType:     inbound.InboundTypeOpenAIEmbedding,
			outType:    outbound.OutboundTypeOpenAIEmbedding,
			rawFmt:     model.APIFormatOpenAIEmbedding,
			contentTyp: "application/json",
			body:       `{"object":"list","model":"text-embedding-3-small","data":[{"object":"embedding","index":0,"embedding":[0.125,-0.25,0.5,0.75]},{"object":"embedding","index":1,"embedding":[0.5,0.25,-0.125,0.75]}],"usage":{"prompt_tokens":7,"total_tokens":7}}`,
		},
	}
}

func newPassthroughNonStreamAttempt(inb model.Inbound, outb model.Outbound, rawFmt model.APIFormat) (*relayAttempt, *httptest.ResponseRecorder) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/test", nil)
	internalReq := &model.InternalLLMRequest{Model: "test-model", RawAPIFormat: rawFmt}
	ra := &relayAttempt{
		relayRequest: &relayRequest{
			c:               c,
			inAdapter:       inb,
			internalRequest: internalReq,
			metrics:         NewRelayMetrics(1, internalReq.Model, nil, internalReq),
			requestModel:    internalReq.Model,
		},
		outAdapter: outb,
	}
	return ra, recorder
}

func TestHandleResponsePassthroughDoesNotReencodeForClient(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range nonStreamPassthroughCases() {
		t.Run(tc.name, func(t *testing.T) {
			baseIn := inbound.Get(tc.inType)
			spy := &spyPassthroughInbound{Inbound: baseIn}
			outb := outbound.Get(tc.outType)
			// use proper RawAPIFormat for each adapter so inAdapter behavior matches
			ra, recorder := newPassthroughNonStreamAttempt(spy, outb, tc.rawFmt)
			pt := outb.(model.PassthroughCapable)
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{tc.contentTyp}},
				Body:       io.NopCloser(strings.NewReader(tc.body)),
			}
			if err := ra.handleResponsePassthrough(context.Background(), resp, pt.PassthroughConfig()); err != nil {
				t.Fatalf("handleResponsePassthrough failed: %v", err)
			}
			if !bytes.Equal(recorder.Body.Bytes(), []byte(tc.body)) {
				t.Fatalf("client body changed: got %q want %q", recorder.Body.String(), tc.body)
			}
			if recorder.Header().Get("Content-Type") != tc.contentTyp {
				t.Fatalf("content-type changed: got %q want %q", recorder.Header().Get("Content-Type"), tc.contentTyp)
			}
			if spy.transformResponseCalls != 0 {
				t.Fatalf("sidecar metrics called inAdapter.TransformResponse %d times (re-encoding discarded client JSON), want 0", spy.transformResponseCalls)
			}
		})
	}
}

func TestHandleResponsePassthroughMetricsAndStoredResponseParity(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	for _, tc := range nonStreamPassthroughCases() {
		t.Run(tc.name, func(t *testing.T) {
			pt := outbound.Get(tc.outType).(model.PassthroughCapable)
			cfg := pt.PassthroughConfig()

			// reference decode via outAdapter
			refRA, _ := newPassthroughNonStreamAttempt(inbound.Get(tc.inType), outbound.Get(tc.outType), tc.rawFmt)
			refInternal, err := refRA.outAdapter.TransformResponse(ctx, &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{tc.contentTyp}},
				Body:       io.NopCloser(strings.NewReader(tc.body)),
			})
			if err != nil || refInternal == nil {
				t.Fatalf("reference TransformResponse failed: err=%v", err)
			}

			ra, recorder := newPassthroughNonStreamAttempt(inbound.Get(tc.inType), outbound.Get(tc.outType), tc.rawFmt)
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{tc.contentTyp}},
				Body:       io.NopCloser(strings.NewReader(tc.body)),
			}
			if err := ra.handleResponsePassthrough(ctx, resp, cfg); err != nil {
				t.Fatalf("handleResponsePassthrough: %v", err)
			}
			if recorder.Body.String() != tc.body {
				t.Fatal("client bytes mismatch")
			}
			// inAdapter storedResponse must always hold internal response (for Responses replay fallback and metrics)
			gotStored, err := ra.inAdapter.GetInternalResponse(ctx)
			if err != nil || gotStored == nil {
				t.Fatalf("GetInternalResponse must return stored non-stream response, got=%v err=%v", gotStored, err)
			}
			if !reflect.DeepEqual(refInternal, gotStored) {
				t.Fatalf("stored internal response differs from outAdapter decode")
			}
			if cfg.CollectMetrics {
				if ra.metrics.InternalResponse == nil || !reflect.DeepEqual(refInternal, ra.metrics.InternalResponse) {
					t.Fatalf("CollectMetrics=true: metrics.InternalResponse not populated equivalently")
				}
				if !ra.responseCollected.Load() {
					t.Fatal("CollectMetrics=true: responseCollected flag not set")
				}
			} else {
				if ra.metrics.InternalResponse != nil || ra.responseCollected.Load() {
					t.Fatal("CollectMetrics=false: must not populate billing metrics.InternalResponse")
				}
			}
		})
	}
}

func TestHandleResponsePassthroughNonJSONSidecarStillSucceeds(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := "opaque non-json payload"
	tc := nonStreamPassthroughCases()[0]
	ra, recorder := newPassthroughNonStreamAttempt(inbound.Get(tc.inType), outbound.Get(tc.outType), tc.rawFmt)
	pt := outbound.Get(tc.outType).(model.PassthroughCapable)
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/octet-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
	if err := ra.handleResponsePassthrough(context.Background(), resp, pt.PassthroughConfig()); err != nil {
		t.Fatalf("non-JSON passthrough body must still succeed, got %v", err)
	}
	if recorder.Body.String() != body {
		t.Fatalf("body mismatch: %q", recorder.Body.String())
	}
}

func buildLargeNonStreamBody(kind string, targetSize int) string {
	switch kind {
	case "chat":
		// build choices with padding content to hit targetSize
		pad := strings.Repeat("x", 200)
		var sb strings.Builder
		sb.WriteString(`{"id":"chatcmpl-big","object":"chat.completion","created":1700000000,"model":"gpt-4o","choices":[`)
		sb.WriteString(`{"index":0,"message":{"role":"assistant","content":"`)
		for sb.Len() < targetSize {
			sb.WriteString(pad)
		}
		sb.WriteString(`","tool_calls":[{"id":"call_1","type":"function","function":{"name":"search","arguments":"{\"q\":\"test\"}"}}]},"finish_reason":"stop"}],"usage":{"prompt_tokens":1200,"completion_tokens":500,"total_tokens":1700}}`)
		return sb.String()
	case "responses":
		pad := strings.Repeat("x", 200)
		var sb strings.Builder
		sb.WriteString(`{"id":"resp_big","object":"response","created_at":1700000000,"status":"completed","model":"gpt-4.1","output":[{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"thinking"}]},{"type":"message","id":"m1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"`)
		for sb.Len() < targetSize {
			sb.WriteString(pad)
		}
		sb.WriteString(`","annotations":[]}]}],"usage":{"input_tokens":1000,"output_tokens":400,"total_tokens":1400}}`)
		return sb.String()
	case "embedding":
		var sb strings.Builder
		sb.WriteString(`{"object":"list","model":"text-embedding-3-large","data":[`)
		vec := make([]string, 1536)
		for i := range vec {
			vec[i] = fmt.Sprintf("%.6f", float64(i%13)*0.013)
		}
		vstr := strings.Join(vec, ",")
		for i := 0; i < 8; i++ {
			if i > 0 {
				sb.WriteByte(',')
			}
			fmt.Fprintf(&sb, `{"object":"embedding","index":%d,"embedding":[%s]}`, i, vstr)
		}
		sb.WriteString(`],"usage":{"prompt_tokens":256,"total_tokens":256}}`)
		return sb.String()
	}
	return "{}"
}

func BenchmarkHandleResponsePassthroughSidecar(b *testing.B) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name    string
		inType  inbound.InboundType
		outType outbound.OutboundType
		kind    string
		size    int
	}{
		{"chat_32KB", inbound.InboundTypeOpenAIChat, outbound.OutboundTypeOpenAIChat, "chat", 32768},
		{"chat_256KB", inbound.InboundTypeOpenAIChat, outbound.OutboundTypeOpenAIChat, "chat", 262144},
		{"responses_32KB_collect_false", inbound.InboundTypeOpenAIResponse, outbound.OutboundTypeOpenAIResponse, "responses", 32768},
		{"responses_256KB_collect_false", inbound.InboundTypeOpenAIResponse, outbound.OutboundTypeOpenAIResponse, "responses", 262144},
		{"embedding_8x1536_collect_false", inbound.InboundTypeOpenAIEmbedding, outbound.OutboundTypeOpenAIEmbedding, "embedding", 0},
	}
	for _, tc := range cases {
		body := buildLargeNonStreamBody(tc.kind, tc.size)
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(body)))
			for i := 0; i < b.N; i++ {
				inb := inbound.Get(tc.inType)
				outb := outbound.Get(tc.outType)
				pt := outb.(model.PassthroughCapable)
				recorder := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(recorder)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/test", nil)
				internalReq := &model.InternalLLMRequest{Model: "test-model", RawAPIFormat: model.APIFormatOpenAIChatCompletion}
				ra := &relayAttempt{
					relayRequest: &relayRequest{
						c:               c,
						inAdapter:       inb,
						internalRequest: internalReq,
						metrics:         NewRelayMetrics(1, internalReq.Model, nil, internalReq),
					},
					outAdapter: outb,
				}
				resp := &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
				}
				if err := ra.handleResponsePassthrough(context.Background(), resp, pt.PassthroughConfig()); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

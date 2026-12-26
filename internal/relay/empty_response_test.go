package relay

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/transformer/inbound"
	transformerModel "github.com/bestruirui/octopus/internal/transformer/model"
	"github.com/bestruirui/octopus/internal/transformer/outbound"
	"github.com/gin-gonic/gin"
)

func newTestNonStreamRelayAttempt(c *gin.Context) *relayAttempt {
	internalReq := &transformerModel.InternalLLMRequest{Model: "gpt-4o"}
	return &relayAttempt{
		relayRequest: &relayRequest{
			c:               c,
			inAdapter:       inbound.Get(inbound.InboundTypeOpenAIChat),
			internalRequest: internalReq,
			metrics:         NewRelayMetrics(1, internalReq.Model, nil, internalReq),
		},
		outAdapter: outbound.Get(outbound.OutboundTypeOpenAIChat),
		channel:    &model.Channel{Type: outbound.OutboundTypeOpenAIChat},
	}
}

func TestHandleResponseRejectsEmptyUpstreamResponse(t *testing.T) {
	for name, tc := range map[string]struct {
		body      string
		wantEmpty bool
	}{
		"empty body":    {body: ``, wantEmpty: true},
		"empty object":  {body: `{}`, wantEmpty: true},
		"unknown shape": {body: `{"code":0,"msg":"ok"}`, wantEmpty: true},
		"no choices":    {body: `{"id":"c1","object":"chat.completion","model":"gpt-4o","choices":[]}`, wantEmpty: true},
		"normal":        {body: `{"id":"c1","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`},
	} {
		t.Run(name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			ra := newTestNonStreamRelayAttempt(c)
			err := ra.handleResponse(context.Background(), &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tc.body))})
			if tc.wantEmpty {
				if tc.body == "" {
					if err == nil {
						t.Fatalf("expected non-nil error for empty upstream body")
					}
				} else if !errors.Is(err, errEmptyUpstreamResponse) {
					t.Fatalf("expected errEmptyUpstreamResponse, got: %v", err)
				}
				if isClientCancellation(context.Background(), err) {
					t.Fatalf("empty upstream error must not be classified as client cancellation (would block failover): %v", err)
				}
				if recorder.Body.Len() != 0 {
					t.Fatalf("empty response must not be written to client, got %q", recorder.Body.String())
				}
				return
			}
			if err != nil || !strings.Contains(recorder.Body.String(), `"content":"hi"`) {
				t.Fatalf("normal response should pass through, err=%v body=%q", err, recorder.Body.String())
			}
		})
	}
}

func TestHandleResponsePassthroughRejectsEmptyBeforeWritingClient(t *testing.T) {
	for name, tc := range map[string]struct {
		body      string
		wantEmpty bool
	}{
		"whitespace":     {body: "  \n ", wantEmpty: true},
		"empty object":   {body: `{}`, wantEmpty: true},
		"unknown shape":  {body: `{"code":0,"msg":"ok"}`, wantEmpty: true},
		"no choices":     {body: `{"id":"c1","choices":[]}`, wantEmpty: true},
		"raw embeddings": {body: `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1,0.2]}]}`},
		"responses out":  {body: `{"id":"r1","object":"response","output":[{"type":"message","content":[{"type":"output_text","text":"hi"}]}]}`},
		"error object":   {body: `{"error":{"message":"upstream overloaded","type":"server_error"}}`},
		"normal chat":    {body: `{"id":"c1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}]}`},
	} {
		t.Run(name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			ra := newTestNonStreamRelayAttempt(c)
			err := ra.handleResponsePassthrough(
				context.Background(),
				&http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(tc.body))},
				transformerModel.PassthroughConfig{},
			)
			if tc.wantEmpty {
				if !errors.Is(err, errEmptyUpstreamResponse) {
					t.Fatalf("expected errEmptyUpstreamResponse, got %v", err)
				}
				if recorder.Body.Len() != 0 {
					t.Fatalf("passthrough empty response must not be written to client, got %q", recorder.Body.String())
				}
				return
			}
			if err != nil {
				t.Fatalf("expected body to pass through, got %v", err)
			}
			if strings.TrimSpace(recorder.Body.String()) != strings.TrimSpace(tc.body) {
				t.Fatalf("passthrough body mismatch: got %q want %q", recorder.Body.String(), tc.body)
			}
		})
	}
}

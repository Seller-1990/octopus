package relay

import (
	"bytes"
	"context"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/bestruirui/octopus/internal/transformer/inbound"
	transformerModel "github.com/bestruirui/octopus/internal/transformer/model"
	"github.com/bestruirui/octopus/internal/transformer/outbound"
	"github.com/gin-gonic/gin"
	"github.com/tmaxmax/go-sse"
)

func referenceSSEReadData(raw []byte, maxEventSize int) ([]string, bool) {
	out := make([]string, 0)
	cfg := &sse.ReadConfig{MaxEventSize: maxEventSize}
	for ev, err := range sse.Read(bytes.NewReader(raw), cfg) {
		if err != nil {
			return out, false
		}
		out = append(out, ev.Data)
	}
	return out, true
}

func TestPassthroughMetricsObserverMatchesGoSSEAcrossChunkSplits(t *testing.T) {
	fixtures := map[string][]byte{
		"lf_and_comments": []byte(": heartbeat\n\ndata: {\"a\":1}\n\n: ping\ndata: {\"b\":2}\n\n"),
		"crlf_mixed":      []byte("event: message_start\r\ndata: {\"x\":1}\r\n\r\nid: 42\r\ndata: line2\r\ndata: third line\r\n\r\n"),
		"cr_only":         []byte("data: a\rdato: ignored\rdata: b\r\r\n"),
		"multiline":       []byte("data: first\ndata: second\n\ndata:\n\ndata:  leading and trailing \n\n"),
		"dirty_fields":    []byte("event: only_event_no_data\n\nid: abc\n\nid: bad\x00id\n\nretry: 100\n\nretry: notnum\n\n"),
		"utf8_bom":        append([]byte{0xEF, 0xBB, 0xBF}, []byte("data: {\"text\":\"中文测试\"}\n\n")...),
		"no_final_nl":     []byte("data: {\"a\":1}\n\ndata: {\"tail\":\"no newline\"}"),
		"one_final_nl":    []byte("data: {\"a\":1}\n\ndata: {\"tail\":\"one newline\"}\n"),
		"no_blank_eof":    []byte("\n\n\ndata: x\n\n\n\n"),
	}

	for name, raw := range fixtures {
		t.Run(name, func(t *testing.T) {
			// no_final_nl 场景下 sse.Read 发出前序事件后报尾帧 EOF 错误，参考列表即已发出的前缀事件。
			want, _ := referenceSSEReadData(raw, 4096)
			chunkSizes := []int{1, 2, 3, 5, 16, 4096}
			for _, sz := range chunkSizes {
				var got []string
				o := &passthroughMetricsObserver{
					maxEventSize: 4096,
					handleData:   func(_ context.Context, data []byte) { got = append(got, string(data)) },
				}
				for off := 0; off < len(raw); off += sz {
					end := off + sz
					if end > len(raw) {
						end = len(raw)
					}
					o.observe(context.Background(), raw[off:end])
				}
				o.finish(context.Background())
				o.finish(context.Background()) // 幂等检查
				if len(got) == 0 && len(want) > 0 || len(got) != len(want) || !reflect.DeepEqual(got, want) {
					// nil 与空切片差异归一
					if len(got) != len(want) {
						t.Fatalf("chunk size %d: got %d data events %q, want %d %q", sz, len(got), got, len(want), want)
					}
					for i := range got {
						if got[i] != want[i] {
							t.Fatalf("chunk size %d event %d: got %q, want %q", sz, i, got[i], want[i])
						}
					}
				}
			}

			// 随机碎块边界（模拟 TCP 任意到达切分）
			rng := rand.New(rand.NewPCG(42, uint64(len(raw))))
			for trial := range 20 {
				var got []string
				o := &passthroughMetricsObserver{
					maxEventSize: 4096,
					handleData:   func(_ context.Context, data []byte) { got = append(got, string(data)) },
				}
				for off := 0; off < len(raw); {
					n := 1 + rng.IntN(23)
					end := min(off+n, len(raw))
					o.observe(context.Background(), raw[off:end])
					off = end
				}
				o.finish(context.Background())
				if len(got) != len(want) {
					t.Fatalf("trial %d random chunks: got %d events %q, want %d %q", trial, len(got), got, len(want), want)
				}
				for i := range got {
					if got[i] != want[i] {
						t.Fatalf("trial %d event %d: got %q, want %q", trial, i, got[i], want[i])
					}
				}
			}
		})
	}
}

func TestPassthroughMetricsObserverOversizeStopsMetricsNotForwarding(t *testing.T) {
	raw := "data: {\"ok\":1}\n\n" + "data: " + strings.Repeat("x", 2000) + "\n\n" + "data: {\"after\":2}\n\n"

	// 与 go-sse 在小 MaxEventSize 下的中止输出对齐（前面合法事件已发，超限事件本身不发，后续不再发）。
	want, complete := referenceSSEReadData([]byte(raw), 512)
	if complete {
		t.Fatalf("expected reference sse.Read to fail on oversized line")
	}

	var got []string
	o := &passthroughMetricsObserver{
		maxEventSize: 512,
		handleData:   func(_ context.Context, data []byte) { got = append(got, string(data)) },
		onSkip:       func(string) {},
	}
	// 1 字节碎块喂入，验证跨块超大行不会先误发半截 JSON。
	for i := 0; i < len(raw); i++ {
		o.observe(context.Background(), []byte(raw[i:i+1]))
	}
	o.finish(context.Background())
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("oversize behavior mismatch: got %v, want %v", got, want)
	}
}

type fragmentedReader struct {
	data []byte
	pos  int
	rng  *rand.Rand
}

func (r *fragmentedReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	n := 1 + r.rng.IntN(97)
	if n > len(p) {
		n = len(p)
	}
	end := min(r.pos+n, len(r.data))
	copied := copy(p[:end-r.pos], r.data[r.pos:end])
	r.pos += copied
	return copied, nil
}

func (r *fragmentedReader) Close() error { return nil }

func newAnthropicPassthroughAttempt() (*relayAttempt, *httptest.ResponseRecorder) {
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
	return ra, recorder
}

func TestHandleStreamResponsePassthroughV2_IncrementalMetricsMatchLegacyReplay(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rawSSE := buildBenchAnthropicSSE(120)
	// 额外混入心跳注释和 EOF 无空行尾帧，验证增量路径在真实 adapter 下也与回放一致。
	rawSSE += ": trailing keepalive\n\n"

	// 1) 基线参考：把整流交给 sse.Read 后回放给 adapter（与旧 collectPassthroughMetrics 等价）
	raRef, _ := newAnthropicPassthroughAttempt()
	readCfg := &sse.ReadConfig{MaxEventSize: maxSSEEventSize}
	outEv := raRef.outAdapter.(transformerModel.OutboundStreamEventTransformer)
	inEv := raRef.inAdapter.(transformerModel.InboundStreamEventTransformer)
	for ev, err := range sse.Read(strings.NewReader(rawSSE), readCfg) {
		if err != nil {
			t.Fatalf("sse.Read ref: %v", err)
		}
		if events, terr := outEv.TransformStreamEvent(context.Background(), []byte(ev.Data)); terr == nil && len(events) > 0 {
			_, _ = inEv.TransformStreamEvents(context.Background(), events)
		}
	}
	// 注意：GetInternalResponse 内部 BuildAndReset 读一次即清空聚合器，等价性断言只读一次。

	// 2) 新路径：上游以 1~97B 随机碎片返回（关闭 CollectMetrics 以便测试直接读取一次聚合结果做对比）
	raNew, newRecorder := newAnthropicPassthroughAttempt()
	frag := &fragmentedReader{data: []byte(rawSSE), rng: rand.New(rand.NewPCG(7, 7))}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       frag,
	}
	pt := raNew.outAdapter.(transformerModel.PassthroughCapable)
	cfg := pt.PassthroughConfig()
	cfg.CollectMetrics = false
	if err := raNew.handleStreamResponsePassthroughV2(context.Background(), resp, cfg); err != nil {
		t.Fatalf("handleStreamResponsePassthroughV2: %v", err)
	}

	if !bytes.Equal(newRecorder.Body.Bytes(), []byte(rawSSE)) {
		t.Fatalf("client passthrough bytes differ from upstream raw stream")
	}
	refResp, err := raRef.inAdapter.GetInternalResponse(context.Background())
	if err != nil {
		t.Fatalf("ref GetInternalResponse: %v", err)
	}
	newResp, err := raNew.inAdapter.GetInternalResponse(context.Background())
	if err != nil {
		t.Fatalf("new GetInternalResponse: %v", err)
	}
	if refResp == nil || newResp == nil {
		t.Fatalf("expected non-nil internal responses, ref=%v new=%v", refResp, newResp)
	}
	if !reflect.DeepEqual(refResp.Usage, newResp.Usage) {
		t.Fatalf("usage mismatch:\nref=%+v\nnew=%+v", refResp.Usage, newResp.Usage)
	}
	if len(newResp.Choices) == 0 {
		t.Fatalf("expected non-empty choices in incremental response")
	}
	if !reflect.DeepEqual(refResp.Choices, newResp.Choices) {
		t.Fatalf("assembled choices mismatch between replay and incremental path")
	}

	// 3) CollectMetrics=true 时验证指标确实写入 RelayMetrics（供计费/日志使用）
	raMetrics, metricsRecorder := newAnthropicPassthroughAttempt()
	metricsResp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(bytes.NewReader([]byte(rawSSE))),
	}
	cfgOn := pt.PassthroughConfig()
	cfgOn.CollectMetrics = true
	if err := raMetrics.handleStreamResponsePassthroughV2(context.Background(), metricsResp, cfgOn); err != nil {
		t.Fatalf("handleStreamResponsePassthroughV2 (CollectMetrics=true): %v", err)
	}
	if !bytes.Equal(metricsRecorder.Body.Bytes(), []byte(rawSSE)) {
		t.Fatalf("CollectMetrics=true client passthrough bytes differ")
	}
	if raMetrics.metrics.InternalResponse == nil || raMetrics.metrics.InternalResponse.Usage == nil ||
		raMetrics.metrics.InternalResponse.Usage.PromptTokens <= 0 || raMetrics.metrics.InternalResponse.Usage.CompletionTokens <= 0 {
		t.Fatalf("expected collected usage in RelayMetrics, got %+v", raMetrics.metrics.InternalResponse)
	}
}

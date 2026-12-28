package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"testing"
)

func readReqBody(t *testing.T, body io.ReadCloser) []byte {
	t.Helper()
	defer func() { _ = body.Close() }()
	b, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read request body: %v", err)
	}
	return b
}

func TestChatTransformRequestRawKeepsOriginalBytesWhenNoRewriteNeeded(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		body string
	}{
		{
			name: "non_stream_unchanged_model",
			body: "{\n  \"model\": \"same-model\", \"messages\": [{\"role\":\"user\",\"content\":\"a < b & c\"}], \"custom_ext\": {\"z\":1,\"a\":2}  }",
		},
		{
			name: "stream_explicit_stream_options_no_inject_needed",
			body: `{"model":"same-model","stream":true,"stream_options":{"include_usage":false},"messages":[]}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := &ChatOutbound{}
			req, err := out.TransformRequestRaw(ctx, []byte(tc.body), "same-model", "http://127.0.0.1:12345/v1", "sk-test", nil)
			if err != nil {
				t.Fatalf("TransformRequestRaw failed: %v", err)
			}
			got := readReqBody(t, req.Body)
			if !bytes.Equal(got, []byte(tc.body)) {
				t.Fatalf("expected original raw bytes to pass through unchanged when no model/stream_options rewrite is needed:\n got: %s\nwant: %s", got, tc.body)
			}
		})
	}
}

func TestChatTransformRequestRawStillRewritesWhenNeeded(t *testing.T) {
	ctx := context.Background()
	out := &ChatOutbound{}

	// 1) Model rename must still rewrite and preserve unknown fields.
	body1 := `{"model":"client-model","messages":[{"role":"user","content":"hi"}],"custom_extension":{"keep":true}}`
	req1, err := out.TransformRequestRaw(ctx, []byte(body1), "upstream-model", "http://127.0.0.1:12345/v1", "sk-test", nil)
	if err != nil {
		t.Fatalf("rename TransformRequestRaw failed: %v", err)
	}
	var m1 map[string]any
	if err := json.Unmarshal(readReqBody(t, req1.Body), &m1); err != nil {
		t.Fatalf("decode rewritten body: %v", err)
	}
	if m1["model"] != "upstream-model" {
		t.Fatalf("rewritten model = %v, want upstream-model", m1["model"])
	}
	ext1, _ := m1["custom_extension"].(map[string]any)
	if ext1 == nil || ext1["keep"] != true {
		t.Fatalf("custom_extension lost on model rename: %+v", m1)
	}

	// 2) Stream with same model but missing stream_options must inject include_usage=true.
	body2 := `{"model":"same-model","stream":true,"messages":[]}`
	req2, err := out.TransformRequestRaw(ctx, []byte(body2), "same-model", "http://127.0.0.1:12345/v1", "sk-test", nil)
	if err != nil {
		t.Fatalf("stream inject TransformRequestRaw failed: %v", err)
	}
	var m2 map[string]any
	if err := json.Unmarshal(readReqBody(t, req2.Body), &m2); err != nil {
		t.Fatalf("decode injected body: %v", err)
	}
	so, ok := m2["stream_options"].(map[string]any)
	if !ok || so["include_usage"] != true {
		t.Fatalf("expected stream_options.include_usage=true injection, got: %+v", m2)
	}
}

func BenchmarkChatTransformRequestRawSameModel(b *testing.B) {
	raw := []byte(`{"model":"same-model","stream":false,"messages":[{"role":"user","content":"hello world benchmark payload with some tokens"}],"max_tokens":100}`)
	out := &ChatOutbound{}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req, err := out.TransformRequestRaw(ctx, raw, "same-model", "http://127.0.0.1:12345/v1", "sk-test", nil)
		if err != nil {
			b.Fatal(err)
		}
		_ = req
	}
}

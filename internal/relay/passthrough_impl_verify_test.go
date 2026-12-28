package relay

import (
	"bytes"
	"fmt"
	"math/rand"
	"net/http"
	"strings"
	"testing"

	dbmodel "github.com/bestruirui/octopus/internal/model"
	transformermodel "github.com/bestruirui/octopus/internal/transformer/model"
)

func TestApplyParamOverrideWithRawHintPassthroughNoCopyAndOverrideApplied(t *testing.T) {
	raw := []byte(`{"model":"a","messages":[{"role":"user","content":"hi"}]}`)
	internalReq := &transformermodel.InternalLLMRequest{Model: "a"}
	ra := &relayAttempt{
		relayRequest: &relayRequest{
			rawBody:         raw,
			internalRequest: internalReq,
			metrics:         NewRelayMetrics(1, "a", raw, internalReq),
		},
		channel: &dbmodel.Channel{ID: 1},
	}
	outReq, err := http.NewRequest(http.MethodPost, "http://127.0.0.1/v1/chat/completions", bytes.NewReader(ra.rawBody))
	if err != nil {
		t.Fatal(err)
	}
	if err := ra.applyParamOverrideWithRawHint(outReq, ra.rawBody); err != nil {
		t.Fatal(err)
	}
	if len(ra.metrics.transportPayload) == 0 || &ra.metrics.transportPayload[0] != &ra.rawBody[0] {
		t.Fatal("passthrough payload without param override should reference rawBody slice directly without copy")
	}

	ov := `{"temperature":0.3}`
	ra.channel.ParamOverride = &ov
	outReq2, _ := http.NewRequest(http.MethodPost, "http://127.0.0.1/v1/chat/completions", bytes.NewReader(ra.rawBody))
	if err := ra.applyParamOverrideWithRawHint(outReq2, ra.rawBody); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ra.metrics.transportPayload), `"temperature":0.3`) {
		t.Fatalf("expected param override reflected in transportPayload, got %s", ra.metrics.transportPayload)
	}
	got, _ := readOutboundRequestBody(outReq2)
	if !strings.Contains(string(got), `"temperature":0.3`) {
		t.Fatalf("outbound request body must contain override, got %s", got)
	}
}

func TestIsEmptyRawNonStreamBodyParityWithReference(t *testing.T) {
	rng := rand.New(rand.NewSource(20261228))
	vals := []string{`null`, `[]`, `{}`, `""`, `"a b"`, `"a{b}\"c"`, `0`, `false`, `{"a":1}`, `[{"choices":[]}]`}
	var randVal func(depth int) string
	randVal = func(depth int) string {
		if depth > 3 {
			return vals[rng.Intn(len(vals))]
		}
		switch rng.Intn(5) {
		case 0:
			parts := make([]string, rng.Intn(4))
			for i := range parts {
				parts[i] = randVal(depth + 1)
			}
			return "[" + strings.Join(parts, " ,") + "]"
		case 1:
			return `{"choices":` + randVal(depth+1) + `}`
		default:
			return vals[rng.Intn(len(vals))]
		}
	}
	keys := []string{"choices", "data", "output", "content", "error", "extra", `"cho\u0069ces"`, `"Choices"`, `"ERROR"`}
	for iter := 0; iter < 3000; iter++ {
		var b strings.Builder
		b.WriteString("{\n")
		fields := make([]string, rng.Intn(7))
		for i := range fields {
			k := keys[rng.Intn(len(keys))]
			if k[0] != '"' {
				k = `"` + k + `"`
			}
			fields[i] = fmt.Sprintf("%s : %s", k, randVal(0))
		}
		b.WriteString(strings.Join(fields, ",\n"))
		b.WriteString("\n}")
		in := []byte(b.String())
		got := isEmptyRawNonStreamBody(in)
		want := isEmptyRawNonStreamBodyReference(bytes.TrimSpace(in))
		if got != want {
			t.Fatalf("parity mismatch on %s: got %v want %v", in, got, want)
		}
	}
	for _, scalar := range []string{"null", "123", `"hello"`, "true", "false", "[]"} {
		// null/标量走顶层非对象分支，参考实现语义见函数内注释。
		ref := isEmptyRawNonStreamBodyReference([]byte(scalar))
		if scalar != "null" {
			ref = false
		}
		if got := isEmptyRawNonStreamBody([]byte(scalar)); got != ref {
			t.Fatalf("scalar %s: got %v want %v", scalar, got, ref)
		}
	}
}

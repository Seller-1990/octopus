package helper

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type customTestEnvelope struct {
	items []string
}

func (c *customTestEnvelope) modelList() []string {
	out := make([]string, len(c.items))
	copy(out, c.items)
	return out
}

func oracleDecodeModelJSONResponse(statusCode int, contentType string, bodyBytes []byte, result modelListEnvelope, maxBodyBytes int) error {
	if statusCode < 200 || statusCode >= 300 {
		return formatModelHTTPError(statusCode, contentType, bodyBytes)
	}
	trimmed := bytes.TrimSpace(bodyBytes)
	if len(trimmed) == 0 {
		return fmt.Errorf("decode response failed: upstream returned an empty body")
	}
	if trimmed[0] != '{' {
		return fmt.Errorf("decode response failed: unexpected JSON kind, want object")
	}
	if len(trimmed) > maxBodyBytes {
		return fmt.Errorf("decode response failed: %w (%d bytes)", errModelFetchBodyTooLarge, maxBodyBytes)
	}
	if err := json.Unmarshal(trimmed, result); err != nil {
		return fmt.Errorf("decode response failed: %w", err)
	}
	switch envelope := result.(type) {
	case *openAIModelListEnvelope:
		if envelope.Data == nil {
			return fmt.Errorf("decode response failed: response has no model list field (data/models)")
		}
	case *geminiModelListEnvelope:
		if envelope.Models == nil {
			return fmt.Errorf("decode response failed: response has no model list field (data/models)")
		}
	case *anthropicModelListEnvelope:
		if envelope.Data == nil {
			return fmt.Errorf("decode response failed: response has no model list field (data/models)")
		}
	}
	return nil
}

func modelEnvelopeDiffReason(a, b modelListEnvelope) string {
	switch ea := a.(type) {
	case *openAIModelListEnvelope:
		eb, ok := b.(*openAIModelListEnvelope)
		if !ok {
			return "envelope type mismatch"
		}
		if !slices.Equal(ea.modelList(), eb.modelList()) {
			return fmt.Sprintf("modelList mismatch: got %v want %v", ea.modelList(), eb.modelList())
		}
		if (ea.Data == nil) != (eb.Data == nil) {
			return fmt.Sprintf("Data nil mismatch: got nil=%t want nil=%t", ea.Data == nil, eb.Data == nil)
		}
		if ea.Object != eb.Object {
			return fmt.Sprintf("Object mismatch: got %q want %q", ea.Object, eb.Object)
		}
	case *geminiModelListEnvelope:
		eb, ok := b.(*geminiModelListEnvelope)
		if !ok {
			return "envelope type mismatch"
		}
		if !slices.Equal(ea.modelList(), eb.modelList()) {
			return fmt.Sprintf("modelList mismatch: got %v want %v", ea.modelList(), eb.modelList())
		}
		if (ea.Models == nil) != (eb.Models == nil) {
			return "Models nil mismatch"
		}
		if ea.NextPageToken != eb.NextPageToken {
			return fmt.Sprintf("NextPageToken mismatch: got %q want %q", ea.NextPageToken, eb.NextPageToken)
		}
		if ea.Kind != eb.Kind {
			return fmt.Sprintf("Kind mismatch: got %q want %q", ea.Kind, eb.Kind)
		}
	case *anthropicModelListEnvelope:
		eb, ok := b.(*anthropicModelListEnvelope)
		if !ok {
			return "envelope type mismatch"
		}
		if !slices.Equal(ea.modelList(), eb.modelList()) {
			return fmt.Sprintf("modelList mismatch: got %v want %v", ea.modelList(), eb.modelList())
		}
		if (ea.Data == nil) != (eb.Data == nil) {
			return "Data nil mismatch"
		}
		if ea.HasMore != eb.HasMore || ea.LastID != eb.LastID || ea.FirstID != eb.FirstID {
			return fmt.Sprintf("pagination mismatch: got (%t,%q,%q) want (%t,%q,%q)", ea.HasMore, ea.LastID, ea.FirstID, eb.HasMore, eb.LastID, eb.FirstID)
		}
	default:
		if !slices.Equal(a.modelList(), b.modelList()) {
			return "custom envelope modelList mismatch"
		}
	}
	return ""
}

func assertModelDecodeParity(t *testing.T, status int, ct string, body []byte, makeEnv func() modelListEnvelope) {
	t.Helper()
	got := makeEnv()
	want := makeEnv()
	maxBody := len(body)*2 + 1024
	errGot := decodeModelJSONResponse(status, ct, body, got, maxBody)
	errWant := oracleDecodeModelJSONResponse(status, ct, body, want, maxBody)
	if (errGot == nil) != (errWant == nil) {
		t.Fatalf("error parity mismatch for body %q: got err=%v, want err=%v", body, errGot, errWant)
	}
	if errGot == nil {
		if reason := modelEnvelopeDiffReason(got, want); reason != "" {
			t.Fatalf("result parity mismatch (%s) for body %q", reason, body)
		}
		switch env := got.(type) {
		case *openAIModelListEnvelope:
			if env.Data == nil {
				t.Fatalf("I-80 violated: Data is nil on nil error for %q", body)
			}
		case *geminiModelListEnvelope:
			if env.Models == nil {
				t.Fatalf("I-80 violated: Models is nil on nil error for %q", body)
			}
		case *anthropicModelListEnvelope:
			if env.Data == nil {
				t.Fatalf("I-80 violated: Data is nil on nil error for %q", body)
			}
		}
	}
}

func modelEnvelopeConstructors() map[string]func() modelListEnvelope {
	return map[string]func() modelListEnvelope{
		"openai":    func() modelListEnvelope { return &openAIModelListEnvelope{} },
		"gemini":    func() modelListEnvelope { return &geminiModelListEnvelope{} },
		"anthropic": func() modelListEnvelope { return &anthropicModelListEnvelope{} },
		"custom":    func() modelListEnvelope { return &customTestEnvelope{} },
	}
}

func differentialCorpusBodies() []string {
	return []string{
		`{"object":"list","data":[{"id":"gpt-4o","object":"model","created":1700000000,"owned_by":"openai"},{"id":"m2"}]}`,
		`{"data":[]}`,
		`{"data":[null,{},{"id":"last"}]}`,
		`{"data":[{"id":""}]}`,
		`{"data":[{"id":"\u0061\uD83D\uDE00\n\\\""}]}`,
		"{\"data\":[{\"id\":\"\xff\xfe\"}]}",
		`{"data":[{"id":"nested","meta":{"id":"decoy","data":[{"id":"trap"}]},"list":[{"id":"trap2"}]}]}`,
		`{"Data":[{"ID":"case1","Id":"ignored-case1"}]}`,
		`{"data":[{"id":"first","ID":"second"}]}`,
		`{"id":"top","Data":[{"id":"a"}],"data":[{"id":"b"}]}`,
		`{"data":[{"id":"a"}],"data":[{"id":"b"}]}`,
		`{"dAtA":[{"id":"0"}],"dAtA":[{}]}`,
		`{"data":[{"id":"0"}],"data":[null]}`,
		`{"data":[{"id":"0"}],"data":null,"data":[{}]}`,
		`{"data":null,"data":[{}]}`,
		`{"data":[{"id":"a"}],"data":null}`,
		`{"data":null,"data":[{"id":"c"}]}`,
		`{"data":[{"id":"a"}],"\u0064ata":[{"id":"b"}]}`,
		`{"\u0064\u0061\u0074\u0061":[{"\u0069\u0064":"esc-key"}]}`,
		`{"Kind":"x","data":[{"id":"m"}]}`,
		`{"ſ":"x","data":[{"id":"m"}]}`,
		`{"data":[{"created":-0,"id":"neg0"}]}`,
		`{"data":[{"created":9223372036854775807,"id":"maxint"}]}`,
		`{"data":[{"created":-9223372036854775808,"id":"minint"}]}`,
		`{"object":"list","kind":"k","models":[{"name":"models/m1","displayName":"M1"},{"name":"bare","displayName":"B"}],"nextPageToken":"tok-2"}`,
		`{"models":[],"nextPageToken":"tok-empty"}`,
		`{"Models":[{"Name":"models/case"}],"NextPageToken":"tok-case"}`,
		`{"models":[{"name":"models/m"}],"nextPageToken":"a","nextpagetoken":"b"}`,
		`{"models":[{"name":"a"},{"name":"b"}],"nextPageToken":"x","nextPageToken":"y"}`,
		`{"models":[{"name":"a"}],"\u006eextPageToken":"esc-tok"}`,
		`{"data":[{"id":"a1","created_at":"2024-01-01T00:00:00Z","display_name":"D","type":"model"}],"has_more":true,"last_id":"a1","first_id":"a1"}`,
		`{"data":[{"id":"b1"}],"has_more":false,"last_id":"b1","first_id":"b1"}`,
		`{"data":[],"has_more":false}`,
		`{"data":[{"id":"a"}],"HasMore":true,"LastID":"last-case","FirstID":"first-case"}`,
		`{"data":[{"id":"a"}],"has_more":true,"has_more":null,"last_id":"L","last_id":null}`,
		`{}`,
		`{"object":"list"}`,
		`{"models":{}}`,
		`{"data":null}`,
		`{"models":null}`,
		`{"data":"not-an-array"}`,
		`{"data":[1,2]}`,
		`{"data":["id-str"]}`,
		`{"data":[true]}`,
		`{"data":[{"id":123}]}`,
		`{"data":[{"id":true}]}`,
		`{"data":[{"id":{}}]}`,
		`{"data":[{"id":[1]}]}`,
		`{"data":[{"id":null,"object":null,"created":null,"owned_by":null}]}`,
		`{"data":[{"object":123,"id":"ok-id"}]}`,
		`{"data":[{"owned_by":123,"id":"ok-id"}]}`,
		`{"data":[{"created":"1700","id":"m"}]}`,
		`{"data":[{"created":1.5,"id":"m"}]}`,
		`{"data":[{"created":1700000000e0,"id":"m"}]}`,
		`{"data":[{"created":1700000000e3,"id":"m"}]}`,
		`{"data":[{"created":9223372036854775808,"id":"m"}]}`,
		`{"data":[{"created":true,"id":"m"}]}`,
		`{"object":123,"data":[{"id":"m"}]}`,
		`{"object":false,"data":[{"id":"m"}]}`,
		`{"kind":1,"models":[{"name":"models/m"}]}`,
		`{"models":[{"displayName":123,"name":"models/m"}]}`,
		`{"models":[{"description":[],"name":"models/m"}]}`,
		`{"models":[{"name":42}]}`,
		`{"models":[{"name":null}]}`,
		`{"nextPageToken":99,"models":[{"name":"models/m"}]}`,
		`{"data":[{"id":"a"}],"has_more":"true","last_id":"a"}`,
		`{"data":[{"id":"a"}],"has_more":1,"last_id":"a"}`,
		`{"data":[{"id":"a"}],"last_id":[]}`,
		`{"data":[{"id":"a"}],"first_id":false}`,
		`{"data":[{"id":"claude-x","created_at":123,"display_name":"ok","type":"model"}]}`,
		`{"data":[{"id":"claude-x","type":99}]}`,
		`{"data":[{"id":"x"}]} trailing garbage`,
		`{"data":[{"id":"x"}]} {"data":[]}`,
		`{"data":[{"id":"x"}]}` + "\x00",
		`{"data":[}`,
		`{"data":[{"id":"unclosed}]}`,
		`{"data":[{"id":"bad\qescape"}]}`,
		`{"data":[{"id":"bad\uZZZZescape"}]}`,
		`{ "data" : [ { "id" : "spaced" } ] , "nextPageToken" : "" }`,
		"\n\t\r " + `{"data":[{"id":"ws"}]}` + "  \n\r\t",
	}
}

func TestModelListDecodeDifferentialCorpus(t *testing.T) {
	bodies := append(differentialCorpusBodies(), "", "   ", `null`, `[]`, `123`, `"str"`, `true`, "\xef\xbb\xbf{\"data\":[]}")
	constructors := modelEnvelopeConstructors()
	for name, makeEnv := range constructors {
		t.Run(name, func(t *testing.T) {
			for _, body := range bodies {
				assertModelDecodeParity(t, http.StatusOK, "application/json", []byte(body), makeEnv)
			}
			for _, tc := range []struct {
				status int
				ct     string
				body   string
			}{
				{400, "application/json", `{"error":{"message":"bad request"}}`},
				{429, "application/json", `{"message":"rate limit"}`},
				{500, "text/html", `<html><title>502 Bad Gateway</title><body>down</body></html>`},
				{502, "text/html", `{"data":[{"id":"looks-valid-but-status-502"}]}`},
			} {
				assertModelDecodeParity(t, tc.status, tc.ct, []byte(tc.body), makeEnv)
			}
		})
	}
}

func randomJSONTokenForEnvelope(rng *rand.Rand) string {
	tokens := []string{
		`"id"`, `"ID"`, `"name"`, `"Name"`, `"created"`, `"object"`, `"owned_by"`, `"displayName"`, `"display_name"`, `"description"`,
		`"\u0069d"`, `"id\n"`, `"nest\u212a"`,
		`"m1"`, `""`, `"a\u0041b"`, `"\uD83D\uDE00"`, `"\\path\\x"`, `null`, `123`, `-12`, `1.25`, `1e3`, `true`, `false`,
		`1700000000`, `9223372036854775807`, `[1,2]`, `{"id":"decoy"}`, `{}`, `"a\u0000b"`,
	}
	return tokens[rng.IntN(len(tokens))]
}

func randomJSONValueForEnvelope(rng *rand.Rand, itemKey string) string {
	switch rng.IntN(10) {
	case 0, 1:
		n := rng.IntN(6)
		var sb strings.Builder
		sb.WriteByte('[')
		for i := 0; i < n; i++ {
			if i > 0 {
				sb.WriteByte(',')
			}
			switch rng.IntN(6) {
			case 0:
				sb.WriteString(`null`)
			case 1:
				sb.WriteString(`{}`)
			case 2:
				sb.WriteString(`"` + itemKey + `"`)
			case 3:
				sb.WriteString(`{"` + itemKey + `":` + randomJSONTokenForEnvelope(rng) + `,"meta":{"id":"decoy"}}`)
			default:
				var members []string
				for m := 0; m < rng.IntN(4)+1; m++ {
					members = append(members, fmt.Sprintf(`"%s":%s`, []string{itemKey, strings.ToUpper(itemKey), "created", "object", "name", "extra"}[rng.IntN(6)], randomJSONTokenForEnvelope(rng)))
				}
				sb.WriteString(`{` + strings.Join(members, `,`) + `}`)
			}
		}
		sb.WriteByte(']')
		return sb.String()
	case 2:
		return `null`
	case 3:
		return `"wrong-list-type"`
	case 4:
		return `{"nested":1}`
	default:
		n := rng.IntN(4)
		var sb strings.Builder
		sb.WriteByte('[')
		for i := 0; i < n; i++ {
			if i > 0 {
				sb.WriteByte(',')
			}
			fmt.Fprintf(&sb, `{%s:%s}`, randomJSONTokenForEnvelope(rng), randomJSONTokenForEnvelope(rng))
		}
		sb.WriteByte(']')
		return sb.String()
	}
}

func randomEnvelopeBytes(rng *rand.Rand) []byte {
	topKeys := []string{"data", "Data", "models", "Models", "object", "kind", "nextPageToken", "NextPageToken", "has_more", "last_id", "first_id", "extra"}
	itemKeyFor := map[string]string{"data": "id", "Data": "id", "models": "name", "Models": "name"}
	var members []string
	count := rng.IntN(6)
	for i := 0; i < count; i++ {
		k := topKeys[rng.IntN(len(topKeys))]
		ik := itemKeyFor[k]
		if ik == "" {
			ik = "id"
		}
		val := randomJSONValueForEnvelope(rng, ik)
		encodedKey := k
		if rng.IntN(8) == 0 {
			encodedKey = strings.ReplaceAll(k, "d", `\u0064`)
		}
		members = append(members, strconv.Quote(encodedKey)+":"+val)
	}
	sep := ","
	if rng.IntN(4) == 0 {
		sep = " , \n"
	}
	body := " \n" + `{` + strings.Join(members, sep) + `}` + " \t"
	switch rng.IntN(10) {
	case 0:
		body += ` {"trailing":true}`
	case 1:
		body = body[:max(0, len(body)-rng.IntN(min(5, len(body))))]
	case 2:
		body += string([]byte{0, 0xff, ' '})
	}
	return []byte(body)
}

func TestModelListDecodeGeneratedProperty(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261228, 1001))
	constructors := modelEnvelopeConstructors()
	for i := 0; i < 4000; i++ {
		body := randomEnvelopeBytes(rng)
		name := []string{"openai", "gemini", "anthropic", "custom"}[rng.IntN(4)]
		assertModelDecodeParity(t, http.StatusOK, "application/json", body, constructors[name])
	}
}

func FuzzDecodeModelJSONResponseDifferential(f *testing.F) {
	f.Add(uint8(0), []byte(`{"data":[{"id":"a","created":1700000000}],"object":"list"}`))
	f.Add(uint8(1), []byte(`{"models":[{"name":"models/m1"}],"nextPageToken":"tok"}`))
	f.Add(uint8(2), []byte(`{"data":[{"id":"a1"}],"has_more":true,"last_id":"a1"}`))
	for _, s := range differentialCorpusBodies() {
		for k := uint8(0); k < 3; k++ {
			f.Add(k, []byte(s))
		}
	}
	constructors := []func() modelListEnvelope{
		func() modelListEnvelope { return &openAIModelListEnvelope{} },
		func() modelListEnvelope { return &geminiModelListEnvelope{} },
		func() modelListEnvelope { return &anthropicModelListEnvelope{} },
	}
	f.Fuzz(func(t *testing.T, kind uint8, body []byte) {
		if len(body) > 1<<20 {
			t.Skip()
		}
		makeEnv := constructors[int(kind)%len(constructors)]
		assertModelDecodeParity(t, http.StatusOK, "application/json", body, makeEnv)
	})
}

func TestReadModelFetchBodyExactLimitProperty(t *testing.T) {
	// Regression: 2xx body of exactly maxModelFetchErrorBytes (16 KiB) must NOT be
	// mistaken for the non-2xx error summary cap when it is within limit.
	bigLimit := 1 << 20
	exactCapBody := bytes.Repeat([]byte("x"), maxModelFetchErrorBytes)
	got, err := readModelFetchBody(&http.Response{
		StatusCode:    http.StatusOK,
		ContentLength: int64(len(exactCapBody)),
		Body:          io.NopCloser(bytes.NewReader(exactCapBody)),
	}, bigLimit)
	if err != nil || !bytes.Equal(got, exactCapBody) {
		t.Fatalf("2xx body of exact %d bytes with limit %d must succeed, got len=%d err=%v", maxModelFetchErrorBytes, bigLimit, len(got), err)
	}

	// Property: for any limit, 2xx success iff bodyLen <= limit, returned bytes match input,
	// regardless of Content-Length hints (exact, chunked -1, over-reported, under-reported).
	deltas := []int{-1, 0, 1}
	for _, limit := range []int{0, 1, 16, maxModelFetchErrorBytes - 1, maxModelFetchErrorBytes, maxModelFetchErrorBytes + 1, 65536} {
		for _, delta := range deltas {
			bodyLen := limit + delta
			if bodyLen < 0 {
				continue
			}
			body := bytes.Repeat([]byte("b"), bodyLen)
			for _, cl := range []int64{int64(bodyLen), -1, int64(bodyLen) + 500, int64(max(0, bodyLen-50))} {
				got, err := readModelFetchBody(&http.Response{
					StatusCode:    http.StatusOK,
					ContentLength: cl,
					Body:          io.NopCloser(bytes.NewReader(body)),
				}, limit)
				wantTooLarge := bodyLen > limit
				if wantTooLarge && !errors.Is(err, errModelFetchBodyTooLarge) {
					t.Fatalf("limit=%d bodyLen=%d cl=%d: expected errModelFetchBodyTooLarge, got err=%v", limit, bodyLen, cl, err)
				}
				if !wantTooLarge && err != nil {
					t.Fatalf("limit=%d bodyLen=%d cl=%d: expected success, got err=%v", limit, bodyLen, cl, err)
				}
				if !wantTooLarge && !bytes.Equal(got, body) {
					t.Fatalf("limit=%d bodyLen=%d cl=%d: returned body corrupted (len=%d)", limit, bodyLen, cl, len(got))
				}
			}
		}
	}

	// Non-2xx error body remains bounded to maxModelFetchErrorBytes without error.
	errBody := bytes.Repeat([]byte("e"), maxModelFetchErrorBytes*2)
	got, err = readModelFetchBody(&http.Response{
		StatusCode:    http.StatusBadGateway,
		ContentLength: int64(len(errBody)),
		Body:          io.NopCloser(bytes.NewReader(errBody)),
	}, 1<<20)
	if err != nil || len(got) != maxModelFetchErrorBytes {
		t.Fatalf("non-2xx body should be capped at %d with nil err, got len=%d err=%v", maxModelFetchErrorBytes, len(got), err)
	}
}

func FuzzReadModelFetchBodyBoundary(f *testing.F) {
	f.Add(int32(16384), int32(16384), uint8(0))
	f.Add(int32(16384), int32(16383), uint8(1))
	f.Add(int32(16384), int32(16385), uint8(2))
	f.Add(int32(0), int32(1), uint8(3))
	f.Fuzz(func(t *testing.T, limitRaw, nRaw int32, mode uint8) {
		limit := int(limitRaw & 0x1fffff)
		n := int(nRaw & 0x1fffff)
		if n > (2<<20) || limit > (2<<20) {
			t.Skip()
		}
		body := bytes.Repeat([]byte("z"), n)
		cl := int64(n)
		switch mode % 4 {
		case 1:
			cl = -1
		case 2:
			cl = int64(n) + 4096
		case 3:
			cl = int64(n) / 2
		}
		got, err := readModelFetchBody(&http.Response{
			StatusCode:    http.StatusOK,
			ContentLength: cl,
			Body:          io.NopCloser(bytes.NewReader(body)),
		}, limit)
		if n > limit {
			if !errors.Is(err, errModelFetchBodyTooLarge) {
				t.Fatalf("limit=%d n=%d: want too-large error, got err=%v", limit, n, err)
			}
			return
		}
		if err != nil || !bytes.Equal(got, body) {
			t.Fatalf("limit=%d n=%d: want exact body, got len=%d err=%v", limit, n, len(got), err)
		}
	})
}

func buildShapedModelListPayload(target int, kind string) []byte {
	var one string
	switch kind {
	case "openai":
		one = `{"id":"model-%06d","object":"model","created":1700000000,"owned_by":"openai"}`
	case "gemini":
		one = `{"name":"models/model-%06d","displayName":"Model %06d","description":"a model description field with some text"}`
	default:
		one = `{"id":"model-%06d","created_at":"2024-01-01T00:00:00Z","display_name":"Model %06d","type":"model"}`
	}
	buf := bytes.NewBuffer(make([]byte, 0, target))
	if kind == "gemini" {
		buf.WriteString(`{"kind":"ModelList","models":[`)
	} else {
		buf.WriteString(`{"object":"list","data":[`)
	}
	approx := len(one)
	count := max(1, target/max(1, approx))
	for i := range count {
		if i > 0 {
			buf.WriteByte(',')
		}
		switch kind {
		case "gemini", "anthropic":
			fmt.Fprintf(buf, one, i, i)
		default:
			fmt.Fprintf(buf, one, i)
		}
	}
	switch kind {
	case "gemini":
		buf.WriteString(`],"nextPageToken":"next-page-token-abc"}`)
	case "anthropic":
		buf.WriteString(`],"has_more":false,"last_id":"model-last","first_id":"model-000000"}`)
	default:
		buf.WriteString(`]}`)
	}
	return buf.Bytes()
}

func BenchmarkModelListDecodeShapes(b *testing.B) {
	for _, kind := range []string{"openai", "gemini", "anthropic"} {
		for _, size := range []int{10 << 10, 1 << 20, 10 << 20} {
			payload := buildShapedModelListPayload(size, kind)
			b.Run(fmt.Sprintf("%s/size=%d", kind, size), func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(len(payload)))
				for b.Loop() {
					var err error
					switch kind {
					case "openai":
						var env openAIModelListEnvelope
						err = decodeModelJSONResponse(200, "application/json", payload, &env, len(payload)+1024)
					case "gemini":
						var env geminiModelListEnvelope
						err = decodeModelJSONResponse(200, "application/json", payload, &env, len(payload)+1024)
					default:
						var env anthropicModelListEnvelope
						err = decodeModelJSONResponse(200, "application/json", payload, &env, len(payload)+1024)
					}
					if err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

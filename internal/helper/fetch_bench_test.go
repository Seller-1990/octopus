package helper

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
)

func BenchmarkFetchModelsEnvelope(b *testing.B) {
	b.ReportAllocs()
	for _, size := range []int{10 << 10, 1 << 20, 10 << 20} {
		payload := buildModelListEnvelope(b, size)
		b.Run(fmt.Sprintf("size=%d", size), func(b *testing.B) {
			limits := defaultModelFetchLimits()
			limits.bodyBytes = max(size*2, maxModelFetchErrorBytes+1)
			for b.Loop() {
				var result openAIModelListEnvelope
				if err := decodeModelJSONResponse(200, "application/json", payload, &result, limits.bodyBytes); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func buildModelListEnvelope(b *testing.B, targetBytes int) []byte {
	b.Helper()
	entry := model.OpenAIModel{Object: "model", Created: 1700000000, OwnedBy: "openai"}
	one, err := json.Marshal(entry)
	if err != nil {
		b.Fatal(err)
	}
	count := max(1, targetBytes/(len(one)+1))
	buf := bytes.NewBuffer(make([]byte, 0, targetBytes))
	buf.WriteString(`{"object":"list","data":[`)
	encoder := json.NewEncoder(buf)
	for i := range count {
		if i > 0 {
			buf.WriteByte(',')
		}
		entry.ID = fmt.Sprintf("model-%06d", i)
		if err := encoder.Encode(entry); err != nil {
			b.Fatal(err)
		}
	}
	buf.WriteString("]}")
	return buf.Bytes()
}

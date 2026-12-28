package stream

import (
	"context"
	"errors"
	"math/rand"
	"net/http"
	"testing"
)

type failAfterWriter struct {
	header http.Header
	allow  int
}

func (w *failAfterWriter) Write(p []byte) (int, error) {
	if w.allow <= 0 {
		return 0, errors.New("downstream write failed")
	}
	w.allow--
	return len(p), nil
}
func (w *failAfterWriter) Flush()              {}
func (w *failAfterWriter) Written() bool       { return true }
func (w *failAfterWriter) Header() http.Header { return w.header }
func (w *failAfterWriter) WriteHeader(int)     {}

func TestStreamProcessorTerminalPropertyPartitionInvariance(t *testing.T) {
	raw := []byte("data: {\"type\":\"response.created\"}\n\n" +
		"data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\"}}\n\n")
	// Without explicit event line, relying on JSON type detection too.
	rawJSONOnly := []byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r2\"}}\n\n")

	terminalSet := map[string]struct{}{"response.completed": {}}
	runWithChunks := func(chunks [][]byte) string {
		// Write fails on the very last chunk, simulating downstream disconnect right after terminal frame.
		w := &failAfterWriter{header: http.Header{}, allow: len(chunks) - 1}
		p := NewStreamProcessor(StreamConfig{
			Source:          newMockStreamSource(chunks),
			Writer:          w,
			Context:         context.Background(),
			BufferRawStream: false,
			TerminalEvents:  terminalSet,
		})
		_ = p.Run()
		return p.Result().TerminalEvent
	}

	for _, payload := range [][]byte{raw, rawJSONOnly} {
		// 1. Every possible single cut position (2 chunks).
		for cut := 0; cut <= len(payload); cut++ {
			chunks := [][]byte{append([]byte(nil), payload[:cut]...), append([]byte(nil), payload[cut:]...)}
			// Skip trailing empty chunk if cut==len (empty chunks skipped anyway, fine).
			if got := runWithChunks(chunks); got != "response.completed" {
				t.Fatalf("2-chunk split at byte %d lost terminal event (got %q)", cut, got)
			}
		}
		// 2. Random multi-chunk splits, including 1-byte chunks.
		rng := rand.New(rand.NewSource(4242))
		for iter := 0; iter < 300; iter++ {
			var chunks [][]byte
			step := 1 + rng.Intn(17)
			if iter%2 == 0 {
				step = 1
			}
			for off := 0; off < len(payload); off += step {
				end := off + step
				if end > len(payload) {
					end = len(payload)
				}
				chunks = append(chunks, append([]byte(nil), payload[off:end]...))
			}
			if got := runWithChunks(chunks); got != "response.completed" {
				t.Fatalf("random split iter=%d step=%d lost terminal event (got %q)", iter, step, got)
			}
		}
	}
}

func FuzzStreamProcessorTerminalPartition(f *testing.F) {
	f.Add("response.completed", 7)
	f.Add("message_stop", 3)
	f.Fuzz(func(t *testing.T, eventType string, cutSeed int) {
		if eventType == "" || len(eventType) > 64 {
			return
		}
		for _, r := range eventType {
			if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && r != '.' && r != '_' {
				return
			}
		}
		terminalSet := map[string]struct{}{eventType: {}}
		raw := []byte("data: {\"type\":\"" + eventType + "\"}\n\n")
		var chunks [][]byte
		cut := (cutSeed%len(raw) + len(raw)) % len(raw)
		chunks = append(chunks, append([]byte(nil), raw[:cut]...), append([]byte(nil), raw[cut:]...))
		w := &failAfterWriter{header: http.Header{}, allow: len(chunks) - 1}
		p := NewStreamProcessor(StreamConfig{
			Source:          newMockStreamSource(chunks),
			Writer:          w,
			Context:         context.Background(),
			BufferRawStream: false,
			TerminalEvents:  terminalSet,
		})
		_ = p.Run()
		if got := p.Result().TerminalEvent; got != eventType {
			t.Fatalf("cut at %d lost terminal event %q (got %q)", cut, eventType, got)
		}
	})
}

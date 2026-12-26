package task

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/transformer/outbound"
)

func TestSyncFetchChannelsConcurrently(t *testing.T) {
	const channelCount = 12
	var inFlight atomic.Int64
	var maxInFlight atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current := inFlight.Add(1)
		for {
			peak := maxInFlight.Load()
			if current <= peak || maxInFlight.CompareAndSwap(peak, current) {
				break
			}
		}
		defer inFlight.Add(-1)
		time.Sleep(20 * time.Millisecond)
		channelID := strings.TrimSuffix(r.URL.Query().Get("channel"), "/models")
		_, _ = fmt.Fprintf(w, `{"data":[{"id":"%s-1"},{"id":"%s-2"}]}`, channelID, channelID)
	}))
	defer server.Close()

	channels := make([]model.Channel, 0, channelCount)
	for i := range channelCount {
		channels = append(channels, model.Channel{
			ID:       i + 1,
			Name:     fmt.Sprintf("channel-%d", i),
			Type:     outbound.OutboundTypeOpenAIChat,
			BaseUrls: []model.BaseUrl{{URL: fmt.Sprintf("%s?channel=%d", server.URL, i)}},
			Keys:     []model.ChannelKey{{Enabled: true, ChannelKey: "managed-key"}},
		})
	}

	results := fetchChannelsConcurrently(context.Background(), channels, 4)
	if len(results) != channelCount {
		t.Fatalf("expected %d results, got %d", channelCount, len(results))
	}
	for i, result := range results {
		if result.err != nil {
			t.Fatalf("channel %d failed: %v", i, result.err)
		}
		want := []string{fmt.Sprintf("%d-1", i), fmt.Sprintf("%d-2", i)}
		if !reflect.DeepEqual(result.models, want) {
			t.Fatalf("channel %d models mismatch: got %v want %v", i, result.models, want)
		}
	}
	if peak := maxInFlight.Load(); peak < 2 || peak > 4 {
		t.Fatalf("expected concurrency between 2 and 4, got %d", peak)
	}
}

func TestSyncStageTimeoutsAreIndependent(t *testing.T) {
	parent, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	deadlines := make([]time.Time, 0, 3)
	runChannelPostProcessStage(parent, 2*time.Second, func(ctx context.Context) {
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("stage context has no deadline")
		}
		deadlines = append(deadlines, deadline)
	})
	runChannelPostProcessStage(parent, 3*time.Second, func(ctx context.Context) {
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("stage context has no deadline")
		}
		deadlines = append(deadlines, deadline)
	})
	if len(deadlines) != 2 || deadlines[0].Equal(deadlines[1]) {
		t.Fatalf("expected independent stage deadlines, got %v", deadlines)
	}
	if err := parent.Err(); err != nil {
		t.Fatalf("parent context affected by completed stage: %v", err)
	}
}

func TestSyncChannelFetchResultOrderIndependent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"},{"id":"m2"}]}`))
	}))
	defer server.Close()

	channels := []model.Channel{
		{ID: 1, Name: "first", Type: outbound.OutboundTypeOpenAIChat,
			BaseUrls: []model.BaseUrl{{URL: server.URL}}, Keys: []model.ChannelKey{{ChannelKey: "k"}}},
		{ID: 2, Name: "second", Type: outbound.OutboundTypeOpenAIChat,
			BaseUrls: []model.BaseUrl{{URL: server.URL}}, Keys: []model.ChannelKey{{ChannelKey: "k"}}},
	}
	results := fetchChannelsConcurrently(context.Background(), channels, 8)
	seenTotal := make(map[string]struct{})
	total := make([]string, 0)
	for _, result := range results {
		for _, name := range result.models {
			if _, ok := seenTotal[name]; ok {
				continue
			}
			seenTotal[name] = struct{}{}
			total = append(total, name)
		}
	}
	if !reflect.DeepEqual(total, []string{"m1", "m2"}) {
		t.Fatalf("expected deduplicated models across channels, got %v", total)
	}
}

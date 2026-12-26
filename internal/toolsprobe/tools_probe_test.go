package toolsprobe

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/transformer/outbound"
)

func TestToolsProbeDefaultConcurrencyAndSingleflight(t *testing.T) {
	if toolsProbeConcurrency < 2 {
		t.Fatalf("default concurrency must be > 1, got %d", toolsProbeConcurrency)
	}
	channel := model.Channel{
		ID:   42,
		Type: outbound.OutboundTypeOpenAIChat,
		Keys: []model.ChannelKey{{ID: 1, ChannelKey: "sk-test", Enabled: true}},
	}
	var calls atomic.Int32
	const goroutines = 8
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, _ = toolsProbeDo(context.Background(), channel, "GPT-4", "", func() (model.ToolsProbeResult, error) {
				calls.Add(1)
				time.Sleep(20 * time.Millisecond)
				return model.ToolsProbeResult{State: model.ToolsProbeStateAccepted, Supports: true}, nil
			})
		}()
	}
	close(start)
	wg.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected singleflight to collapse %d calls into 1, got %d", goroutines, got)
	}
}

func TestToolsProbeBackoffCancelable(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := toolsProbeBackoff(ctx, time.Hour); err != context.Canceled {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if got := probeRetryAfter("3"); got != 3*time.Second {
		t.Fatalf("unexpected retry-after: %v", got)
	}
	if got := probeRetryAfter("60"); got != 5*time.Second {
		t.Fatalf("retry-after must be capped at 5s, got %v", got)
	}
	if got := probeRetryAfter("n/a"); got != 0 {
		t.Fatalf("invalid retry-after must be 0, got %v", got)
	}
}

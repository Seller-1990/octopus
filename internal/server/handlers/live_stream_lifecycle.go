package handlers

import (
	"context"
	"sync"
)

// Management SSE streams are long-lived subscriptions, not billable LLM relays.
// They listen on liveStreamCtx in addition to the per-request context so
// http.Server.Shutdown can drain them immediately instead of waiting for its
// 10s timeout on idle 15s-heartbeat loops.
var (
	liveStreamMu     sync.Mutex
	liveStreamCtx    context.Context
	liveStreamCancel context.CancelFunc
)

func init() {
	InitLiveStreamContext()
}

// InitLiveStreamContext prepares a fresh shutdown context for a server run.
func InitLiveStreamContext() {
	liveStreamMu.Lock()
	defer liveStreamMu.Unlock()
	if liveStreamCancel != nil {
		liveStreamCancel()
	}
	liveStreamCtx, liveStreamCancel = context.WithCancel(context.Background())
}

// LiveStreamContext returns the context canceled when management SSE streams should end.
func LiveStreamContext() context.Context {
	liveStreamMu.Lock()
	defer liveStreamMu.Unlock()
	return liveStreamCtx
}

// StopLiveStreams closes all active management SSE streams. Safe to call repeatedly.
func StopLiveStreams() {
	liveStreamMu.Lock()
	cancel := liveStreamCancel
	liveStreamMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

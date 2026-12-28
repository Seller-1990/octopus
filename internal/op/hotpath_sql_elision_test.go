package op

import (
	"runtime"
	"testing"
	"time"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

func TestUnboundChannelSkipsBindingSQLInHeaderAndUsageDimensions(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	clearSiteChannelBindingCache()
	defer clearSiteChannelBindingCache()

	// Warm in-memory binding cache while schema is intact (0 bindings in DB).
	if _, err := allSiteChannelBindings(ctx); err != nil {
		t.Fatalf("warm allSiteChannelBindings failed: %v", err)
	}

	if err := dbpkg.GetDB().WithContext(ctx).Exec("ALTER TABLE site_channel_bindings RENAME COLUMN channel_id TO channel_id_probe").Error; err != nil {
		t.Fatalf("rename column for probe failed: %v", err)
	}
	restored := false
	defer func() {
		if !restored {
			_ = dbpkg.GetDB().Exec("ALTER TABLE site_channel_bindings RENAME COLUMN channel_id_probe TO channel_id").Error
		}
	}()

	const unboundID = 424242
	policy, err := ResolveHeaderPolicy(ctx, unboundID, 0, 0)
	if err != nil {
		t.Fatalf("ResolveHeaderPolicy for unbound channel queried SQL or failed: %v", err)
	}
	if !policy.ForwardClientHeaders {
		t.Fatal("expected default ForwardClientHeaders=true for channel with no header policy")
	}

	batch := []usagePendingRecord{{request: model.UsageRequestFact{ChannelID: unboundID, RelayLogID: 1}}}
	if err := enrichUsageDimensions(ctx, batch); err != nil {
		t.Fatalf("enrichUsageDimensions for unbound channel queried SQL or failed: %v", err)
	}
	if batch[0].request.SiteID != 0 || batch[0].request.SiteName != "" {
		t.Fatalf("unbound channel should keep zero site dimension, got %+v", batch[0].request)
	}

	if err := dbpkg.GetDB().WithContext(ctx).Exec("ALTER TABLE site_channel_bindings RENAME COLUMN channel_id_probe TO channel_id").Error; err != nil {
		t.Fatalf("restore column failed: %v", err)
	}
	restored = true
}

func TestAppendRelayLogRecentZeroAllocationsAndPreservesOrder(t *testing.T) {
	resetRelayLogStateForTest()
	defer resetRelayLogStateForTest()

	base := time.Now().Unix()
	// Warm up beyond initial cap and trim threshold.
	for i := 0; i < relayLogRecentMaxSize*3; i++ {
		appendRelayLogRecent(model.RelayLog{ID: int64(i + 1), Time: base})
	}
	runtime.GC()
	var m1, m2 runtime.MemStats
	runtime.ReadMemStats(&m1)
	const runs = relayLogRecentMaxSize * 20
	for i := 0; i < runs; i++ {
		appendRelayLogRecent(model.RelayLog{ID: 999999, Time: base})
	}
	runtime.ReadMemStats(&m2)
	avgBytes := float64(m2.TotalAlloc-m1.TotalAlloc) / float64(runs)
	if avgBytes >= 64 {
		t.Fatalf("appendRelayLogRecent allocates %.1f bytes per append after warmup, want < 64 (in-place reuse)", avgBytes)
	}

	// Verify exact order and retention semantics against simple slice model.
	resetRelayLogStateForTest()
	modelSlice := []model.RelayLog{}
	for i := 0; i < relayLogRecentMaxSize*4+17; i++ {
		id := int64(i + 1)
		appendRelayLogRecent(model.RelayLog{ID: id})
		modelSlice = append(modelSlice, model.RelayLog{ID: id})
		if len(modelSlice) > relayLogRecentMaxSize {
			keep := relayLogRecentMaxSize / 2
			modelSlice = append(modelSlice[:0:0], modelSlice[len(modelSlice)-keep:]...)
		}
	}
	relayLogRecentLock.Lock()
	defer relayLogRecentLock.Unlock()
	if len(relayLogRecent) != len(modelSlice) {
		t.Fatalf("relayLogRecent len = %d, want %d", len(relayLogRecent), len(modelSlice))
	}
	for i := range relayLogRecent {
		if relayLogRecent[i].ID != modelSlice[i].ID {
			t.Fatalf("order mismatch at %d: got %d want %d", i, relayLogRecent[i].ID, modelSlice[i].ID)
		}
	}
}

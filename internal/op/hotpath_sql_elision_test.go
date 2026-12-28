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

func TestChannelBalanceRequestMemoDoesNotLeakAcrossRequests(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	clearSiteChannelBindingCache()
	defer clearSiteChannelBindingCache()

	site, account := createSiteOpTestSiteAccount(t, ctx, "memo-site", "memo-account")
	_ = site
	if err := dbpkg.GetDB().WithContext(ctx).Model(account).Update("balance", 77.5).Error; err != nil {
		t.Fatalf("set initial balance failed: %v", err)
	}
	channel := model.Channel{Name: "memo-channel", Model: "mock-model", Enabled: true}
	if err := ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("ChannelCreate failed: %v", err)
	}
	binding := model.SiteChannelBinding{
		SiteID: site.ID, SiteAccountID: account.ID, GroupKey: model.SiteDefaultGroupKey, ChannelID: channel.ID,
	}
	if err := dbpkg.GetDB().WithContext(ctx).Create(&binding).Error; err != nil {
		t.Fatalf("create binding failed: %v", err)
	}
	clearSiteChannelBindingCache()

	items := []model.GroupItem{{ChannelID: channel.ID}}
	reqCtx := WithChannelBalanceMemo(ctx)
	got1 := channelBalanceByChannel(reqCtx, items)[channel.ID]
	if got1 != 77.5 {
		t.Fatalf("first balance lookup = %v, want 77.5", got1)
	}

	// Balance changes mid-request (external writer): same request memo returns snapshot,
	// fresh request context must observe new value.
	if err := dbpkg.GetDB().WithContext(ctx).Model(account).Update("balance", 88.0).Error; err != nil {
		t.Fatalf("update balance failed: %v", err)
	}
	gotMemo := channelBalanceByChannel(reqCtx, items)[channel.ID]
	if gotMemo != 77.5 {
		t.Fatalf("within same request context balance memo was not reused: got %v, want 77.5", gotMemo)
	}
	nextReqCtx := WithChannelBalanceMemo(ctx)
	gotNext := channelBalanceByChannel(nextReqCtx, items)[channel.ID]
	if gotNext != 88.0 {
		t.Fatalf("next request context leaked stale balance memo: got %v, want 88.0", gotNext)
	}
}

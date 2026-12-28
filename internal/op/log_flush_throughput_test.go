package op

import (
	"sync"
	"testing"
	"time"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

func TestRelayLogEnqueueFullQueueWaitsForBackgroundFlushInsteadOfSelfFlush(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatalf("settingRefreshCache failed: %v", err)
	}
	resetRelayLogStateForTest()
	defer resetRelayLogStateForTest()
	// Always recreate relay_logs even if test fails early so later tests are unaffected.
	defer func() {
		if migErr := dbpkg.GetDB().AutoMigrate(&model.RelayLog{}); migErr != nil {
			t.Errorf("recreate relay_logs table failed: %v", migErr)
		}
	}()

	const baseID int64 = 7_000_000_000
	relayLogPendingLock.Lock()
	for i := 0; i < relayLogQueueSize; i++ {
		r := model.RelayLog{
			ID: baseID + int64(i), Time: time.Now().Unix(), RequestModelName: "mock-model",
			ChannelId: 1, ChannelName: "ch", ActualModelName: "mock-model",
			Outcome: model.RequestOutcomeSuccess, Success: true,
		}
		relayLogPending = append(relayLogPending, r)
		relayLogUsagePending[r.ID] = usageFactsFromRelayLog(r)
		relayLogPendingBytes += relayLogApproxBytes(r)
	}
	relayLogPendingLock.Unlock()

	// Drop relay_logs so ANY self-flush by the enqueueing request goroutine fails
	// immediately with a SQL error (on baseline it calls relayLogFlushPendingBatch).
	if err := dbpkg.GetDB().WithContext(ctx).Exec("DROP TABLE relay_logs").Error; err != nil {
		t.Fatalf("drop relay_logs for probe failed: %v", err)
	}

	// Simulate the background writer popping 200 items from the memory queue at 20ms.
	spaceFreed := make(chan struct{})
	go func() {
		time.Sleep(20 * time.Millisecond)
		relayLogPendingLock.Lock()
		freed := relayLogPending[:relayLogBatchSize]
		for i := range freed {
			delete(relayLogUsagePending, freed[i].ID)
		}
		relayLogPending = relayLogPending[relayLogBatchSize:]
		relayLogPendingLock.Unlock()
		signalRelayLogFlush()
		close(spaceFreed)
	}()

	newRow := model.RelayLog{
		ID: baseID + relayLogQueueSize + 1, Time: time.Now().Unix(), RequestModelName: "mock-model",
		ChannelId: 1, ChannelName: "ch", ActualModelName: "mock-model",
		Outcome: model.RequestOutcomeSuccess, Success: true,
	}
	enqueueDone := make(chan error, 1)
	go func() {
		enqueueDone <- enqueueRelayLogPending(ctx, newRow, usageFactsFromRelayLog(newRow))
	}()

	<-spaceFreed
	select {
	case err := <-enqueueDone:
		if err != nil {
			t.Fatalf("enqueueRelayLogPending self-flushed to DB or failed instead of waiting for queue space: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("enqueueRelayLogPending timed out waiting for background flush")
	}

	wantPending := relayLogQueueSize - relayLogBatchSize + 1
	if got := RelayLogPendingLen(); got != wantPending {
		t.Fatalf("pending queue len = %d, want %d", got, wantPending)
	}
	// Recreate table and verify the remaining pending logs flush cleanly with 0 loss.
	if migrateErr := dbpkg.GetDB().WithContext(ctx).AutoMigrate(&model.RelayLog{}); migrateErr != nil {
		t.Fatalf("recreate relay_logs table failed: %v", migrateErr)
	}
	if err := RelayLogFlushPending(ctx); err != nil {
		t.Fatalf("RelayLogFlushPending after recreate failed: %v", err)
	}
	var persisted int64
	if err := dbpkg.GetDB().WithContext(ctx).Model(&model.RelayLog{}).Count(&persisted).Error; err != nil {
		t.Fatalf("count relay_logs failed: %v", err)
	}
	if persisted != int64(wantPending) {
		t.Fatalf("persisted relay_logs after flush = %d, want %d (all remaining + newly enqueued preserved)", persisted, wantPending)
	}
}

func TestRelayLogConcurrentBackpressurePreservesPairingAndDimensions(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatalf("settingRefreshCache failed: %v", err)
	}
	resetRelayLogStateForTest()
	defer resetRelayLogStateForTest()

	site, account := createSiteOpTestSiteAccount(t, ctx, "bp-site", "bp-account")
	channel := model.Channel{Name: "bp-channel", Model: "mock-model", Enabled: true}
	if err := ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("ChannelCreate failed: %v", err)
	}
	binding := model.SiteChannelBinding{
		SiteID: site.ID, SiteAccountID: account.ID, GroupKey: model.SiteDefaultGroupKey, ChannelID: channel.ID,
	}
	if err := dbpkg.GetDB().WithContext(ctx).Create(&binding).Error; err != nil {
		t.Fatalf("create site channel binding failed: %v", err)
	}

	stop := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = relayLogFlushPendingBatch(ctx, relayLogBatchSize)
			_ = usageFactsDrainPending(ctx, relayLogWriterMaxBatches)
			time.Sleep(2 * time.Millisecond)
		}
	}()

	const producers = 8
	perProducer := relayLogQueueSize/producers + 80
	var wg sync.WaitGroup
	errCh := make(chan error, producers)
	for p := 0; p < producers; p++ {
		wg.Add(1)
		go func(seed int) {
			defer wg.Done()
			for i := 0; i < perProducer; i++ {
				r := model.RelayLog{
					ID: 8_000_000_000 + int64(seed*1_000_000+i), Time: time.Now().Unix(),
					RequestModelName: "mock-model", ChannelId: channel.ID, ChannelName: channel.Name,
					ActualModelName: "mock-model", InputTokens: 5, OutputTokens: 9,
					Outcome: model.RequestOutcomeSuccess, Success: true,
				}
				if err := RelayLogAdd(ctx, r); err != nil {
					errCh <- err
					return
				}
			}
		}(p)
	}
	wg.Wait()
	close(errCh)
	close(stop)
	<-drainDone
	for err := range errCh {
		t.Fatalf("concurrent RelayLogAdd failed: %v", err)
	}

	if err := RelayLogFlushPending(ctx); err != nil {
		t.Fatalf("RelayLogFlushPending failed: %v", err)
	}
	want := int64(producers * perProducer)
	var logCount, factCount int64
	if err := dbpkg.GetDB().WithContext(ctx).Model(&model.RelayLog{}).Count(&logCount).Error; err != nil {
		t.Fatal(err)
	}
	if err := dbpkg.GetDB().WithContext(ctx).Model(&model.UsageRequestFact{}).Count(&factCount).Error; err != nil {
		t.Fatal(err)
	}
	if logCount != want || factCount != want {
		t.Fatalf("pair conservation broken: relay_logs=%d usage_facts=%d want=%d", logCount, factCount, want)
	}
	var wrongSite int64
	if err := dbpkg.GetDB().WithContext(ctx).Model(&model.UsageRequestFact{}).
		Where("site_id <> ? OR site_name <> ?", site.ID, site.Name).Count(&wrongSite).Error; err != nil {
		t.Fatal(err)
	}
	if wrongSite != 0 {
		t.Fatalf("%d usage facts lost request-time site attribution (expected site_id=%d)", wrongSite, site.ID)
	}
}

func TestRelayLogBatchFlushAtomicityAcrossSQLChunks(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatalf("settingRefreshCache failed: %v", err)
	}
	resetRelayLogStateForTest()
	defer resetRelayLogStateForTest()

	const n = 450
	for i := 0; i < n; i++ {
		r := model.RelayLog{
			Time: time.Now().Unix(), RequestModelName: "mock-model", ChannelId: 1, ChannelName: "ch",
			ActualModelName: "mock-model", InputTokens: 3, OutputTokens: 7, Outcome: model.RequestOutcomeSuccess, Success: true,
		}
		if err := RelayLogAdd(ctx, r); err != nil {
			t.Fatalf("RelayLogAdd #%d failed: %v", i, err)
		}
	}
	if err := RelayLogFlushPending(ctx); err != nil {
		t.Fatalf("RelayLogFlushPending failed: %v", err)
	}
	if got := RelayLogPendingLen(); got != 0 {
		t.Fatalf("pending queue not empty after flush: %d", got)
	}
	var logCount, factCount int64
	dbpkg.GetDB().Model(&model.RelayLog{}).Count(&logCount)
	dbpkg.GetDB().Model(&model.UsageRequestFact{}).Count(&factCount)
	if logCount != n || factCount != n {
		t.Fatalf("row counts mismatch after chunked flush: logs=%d facts=%d want %d", logCount, factCount, n)
	}
}

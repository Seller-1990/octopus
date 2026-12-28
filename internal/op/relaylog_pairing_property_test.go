package op

import (
	"fmt"
	"math/rand"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

// TestRelayLogAndUsagePairingUnderRandomFaultsProperty 属性不变量：
// 在任意并发入队顺序、任意刷库批次大小、任意 usage_request_facts 注入失败时刻下，
// 最终刷库完成时必须满足：成功入队的日志全部落库且不重复，且 relay_logs 与
// usage_request_facts 按 relay_log_id 精确 1:1 配对（孤儿任一方为 0）。
func TestRelayLogAndUsagePairingUnderRandomFaultsProperty(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatalf("settingRefreshCache: %v", err)
	}
	resetRelayLogStateForTest()
	t.Cleanup(func() {
		_ = dbpkg.GetDB().Exec("DROP TRIGGER IF EXISTS fail_usage_prop_inject").Error
		resetRelayLogStateForTest()
	})

	const baseID int64 = 880000000000

	const triggerSQL = `CREATE TRIGGER fail_usage_prop_inject BEFORE INSERT ON usage_request_facts BEGIN SELECT RAISE(ABORT, 'prop injected usage failure'); END`
	const dropTriggerSQL = `DROP TRIGGER IF EXISTS fail_usage_prop_inject`

	batchChoices := []int{1, 3, 7, 23, 50, 199, 200, 400}
	var injectedErrs atomic.Int64

	for round := 0; round < 3; round++ {
		const producers = 3
		const perProducer = 20
		expectedThisRound := producers * perProducer

		// 记录每轮预期 ID 集，开启触发器与后台刷库并发交错。
		seqBase := baseID + int64(round)*10000

		var flusherStop atomic.Bool
		var flusherWG sync.WaitGroup
		flusherWG.Add(1)
		go func(seed int64) {
			defer flusherWG.Done()
			rng := rand.New(rand.NewSource(seed))
			for !flusherStop.Load() {
				bs := batchChoices[rng.Intn(len(batchChoices))]
				if err := relayLogFlushPendingBatch(ctx, bs); err != nil {
					injectedErrs.Add(1)
				}
				time.Sleep(time.Duration(rng.Intn(3)) * time.Millisecond)
			}
		}(int64(7000 + round))

		// 协调者随机开关故障触发器
		toggleStop := make(chan struct{})
		toggleDone := make(chan struct{})
		go func(seed int64) {
			defer close(toggleDone)
			rng := rand.New(rand.NewSource(seed))
			for {
				select {
				case <-toggleStop:
					return
				default:
				}
				_ = dbpkg.GetDB().Exec(triggerSQL).Error
				time.Sleep(time.Duration(2+rng.Intn(6)) * time.Millisecond)
				_ = dbpkg.GetDB().Exec(dropTriggerSQL).Error
				time.Sleep(time.Duration(2+rng.Intn(6)) * time.Millisecond)
			}
		}(int64(9000 + round))

		var prodWG sync.WaitGroup
		for p := 0; p < producers; p++ {
			prodWG.Add(1)
			go func(pid int) {
				defer prodWG.Done()
				for j := 0; j < perProducer; j++ {
					id := seqBase + int64(pid*1000+j)
					err := RelayLogAdd(ctx, model.RelayLog{
						ID:               id,
						Time:             time.Now().Unix(),
						RequestModelName: fmt.Sprintf("prop-model-%d", id%7),
						ActualModelName:  "prop-model",
						Success:          true,
						Outcome:          model.RequestOutcomeSuccess,
						InputTokens:      int(10 + j),
						OutputTokens:     int(20 + j),
					})
					if err != nil {
						t.Errorf("RelayLogAdd failed id=%d: %v", id, err)
						return
					}
				}
			}(p)
		}
		prodWG.Wait()
		close(toggleStop)
		<-toggleDone
		flusherStop.Store(true)
		flusherWG.Wait()
		if err := dbpkg.GetDB().Exec(dropTriggerSQL).Error; err != nil {
			t.Fatalf("drop trigger: %v", err)
		}

		if err := RelayLogFlushPending(ctx); err != nil {
			t.Fatalf("round %d final flush failed: %v", round, err)
		}
		if got := RelayLogPendingLen(); got != 0 {
			t.Fatalf("round %d: pending queue not empty after flush: %d", round, got)
		}

		minID := seqBase
		maxID := seqBase + 3999
		var logCount, distinctLogCount, factCount, orphanLogs, orphanFacts int64
		db := dbpkg.GetDB().WithContext(ctx)
		db.Table("relay_logs").Where("id BETWEEN ? AND ?", minID, maxID).Count(&logCount)
		db.Table("relay_logs").Where("id BETWEEN ? AND ?", minID, maxID).Distinct("id").Count(&distinctLogCount)
		db.Table("usage_request_facts").Where("relay_log_id BETWEEN ? AND ?", minID, maxID).Count(&factCount)
		db.Table("relay_logs AS r").Joins("LEFT JOIN usage_request_facts u ON u.relay_log_id = r.id").
			Where("r.id BETWEEN ? AND ? AND u.relay_log_id IS NULL", minID, maxID).Count(&orphanLogs)
		db.Table("usage_request_facts AS u").Joins("LEFT JOIN relay_logs r ON r.id = u.relay_log_id").
			Where("u.relay_log_id BETWEEN ? AND ? AND r.id IS NULL", minID, maxID).Count(&orphanFacts)

		if logCount != int64(expectedThisRound) || distinctLogCount != logCount {
			t.Fatalf("round %d: relay_logs count=%d distinct=%d, want exactly %d unique rows", round, logCount, distinctLogCount, expectedThisRound)
		}
		if factCount != logCount || orphanLogs != 0 || orphanFacts != 0 {
			t.Fatalf("round %d: pairing broken: facts=%d logs=%d orphanLogs=%d orphanFacts=%d", round, factCount, logCount, orphanLogs, orphanFacts)
		}
	}

	t.Logf("fault injection exercised %d failed flush attempts across 3 rounds of %d logs (all paired exactly once)", injectedErrs.Load(), 3*3*20)
	if injectedErrs.Load() == 0 {
		t.Fatal("fault injection never triggered a failed flush — test would be vacuously green")
	}
}

package op

import (
	"context"
	"testing"
	"time"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

// TestSaveCacheFlushesPendingWithoutRetentionPrune 验证停机收尾的 SaveCache：
//   - 必须把内存中待落盘的 relay log 刷入数据库（不丢数据）；
//   - 不应顺带执行过期日志清理（保留期清理由周期任务负责，停机删旧行既慢又非收尾职责）。
func TestSaveCacheFlushesPendingWithoutRetentionPrune(t *testing.T) {
	ctx := context.Background()
	setupVacuumTestDB(t)
	DiscardRelayLogPending()
	t.Cleanup(func() {
		DiscardRelayLogPending()
	})

	g := dbpkg.GetDB()
	if err := g.Save(&model.Setting{Key: model.SettingKeyRelayLogKeepEnabled, Value: "true"}).Error; err != nil {
		t.Fatalf("set keep enabled: %v", err)
	}
	if err := g.Save(&model.Setting{Key: model.SettingKeyRelayLogKeepPeriod, Value: "1"}).Error; err != nil {
		t.Fatalf("set keep period: %v", err)
	}
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatalf("settingRefreshCache: %v", err)
	}
	if err := statsRefreshCache(ctx); err != nil {
		t.Fatalf("statsRefreshCache: %v", err)
	}

	now := time.Now().Unix()
	expired := model.RelayLog{
		ID:               900001,
		Time:             now - 5*24*3600, // 5 天前，超过 1 天保留期
		RequestModelName: "expired-log-for-retention",
		ChannelId:        1,
		ChannelName:      "ch",
		Success:          true,
		Outcome:          model.RequestOutcomeSuccess,
	}
	if err := g.Create(&expired).Error; err != nil {
		t.Fatalf("insert expired relay log: %v", err)
	}
	if err := g.Create(&model.UsageRequestFact{
		RelayLogID: expired.ID,
		Time:       expired.Time,
		Outcome:    model.RequestOutcomeSuccess,
	}).Error; err != nil {
		t.Fatalf("insert expired usage fact: %v", err)
	}

	if err := RelayLogAdd(ctx, model.RelayLog{
		Time:             now,
		RequestModelName: "pending-log-must-flush",
		ChannelId:        1,
		ChannelName:      "ch",
		Success:          true,
		Outcome:          model.RequestOutcomeSuccess,
	}); err != nil {
		t.Fatalf("RelayLogAdd: %v", err)
	}
	if RelayLogPendingLen() == 0 {
		t.Fatal("expected pending relay log queued before SaveCache")
	}

	if err := SaveCache(); err != nil {
		t.Fatalf("SaveCache failed: %v", err)
	}

	if got := RelayLogPendingLen(); got != 0 {
		t.Fatalf("SaveCache left %d pending relay logs unflushed", got)
	}
	var pendingCount int64
	if err := g.Model(&model.RelayLog{}).Where("request_model_name = ?", "pending-log-must-flush").Count(&pendingCount).Error; err != nil {
		t.Fatalf("count flushed log: %v", err)
	}
	if pendingCount != 1 {
		t.Fatalf("flushed relay log rows = %d, want 1", pendingCount)
	}

	var expiredCount int64
	if err := g.Model(&model.RelayLog{}).Where("id = ?", expired.ID).Count(&expiredCount).Error; err != nil {
		t.Fatalf("count expired log: %v", err)
	}
	if expiredCount != 1 {
		t.Fatalf("SaveCache ran retention cleanup and deleted expired log id=%d (count=%d); retention pruning belongs to the scheduled task", expired.ID, expiredCount)
	}
}

package sitesync

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

const (
	incomeLogNormalMaxPages    = 2
	incomeLogReconcileMaxPages = 12
	incomeLogReconcileInterval = 12 * time.Hour
)

var incomeLogReconcileLast = struct {
	mu   sync.Mutex
	when map[int]time.Time
}{when: make(map[int]time.Time)}

type incomeLogReconcileContextKey struct{}

func incomeLogPageLimit(ctx context.Context, accountID int, now time.Time) int {
	if incomeLogReconcileDue(ctx, accountID, now) {
		return incomeLogReconcileMaxPages
	}
	return incomeLogNormalMaxPages
}

func incomeLogReconcileDue(ctx context.Context, accountID int, now time.Time) bool {
	if ctx.Value(incomeLogReconcileContextKey{}) != nil {
		return true
	}
	if accountID <= 0 || db.GetDB() == nil {
		return false
	}
	var account model.SiteAccount
	if err := db.GetDB().WithContext(ctx).Select("last_sync_at").First(&account, accountID).Error; err != nil {
		return false
	}
	if account.LastSyncAt == nil || account.LastSyncAt.IsZero() {
		return true
	}
	if now.Sub(*account.LastSyncAt) >= incomeLogReconcileInterval {
		return true
	}
	incomeLogReconcileLast.mu.Lock()
	defer incomeLogReconcileLast.mu.Unlock()
	last, ok := incomeLogReconcileLast.when[accountID]
	if !ok || now.Sub(last) >= incomeLogReconcileInterval {
		incomeLogReconcileLast.when[accountID] = now
		return true
	}
	return false
}

func incomeLogItemWatermark(item map[string]any) string {
	for _, field := range []string{"created_at", "create_time", "timestamp", "id"} {
		if value := jsonString(item[field]); value != "" {
			return field + "=" + value
		}
		if value := anyToInt64(item[field]); value > 0 {
			return field + "=" + strconv.FormatInt(value, 10)
		}
	}
	return ""
}

func incomeLogReachedWatermark(items []map[string]any, watermark string) bool {
	if watermark == "" || len(items) == 0 {
		return false
	}
	for _, item := range items {
		if incomeLogItemWatermark(item) == watermark {
			return true
		}
	}
	return false
}

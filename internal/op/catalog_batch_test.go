package op

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type catalogSQLCounter struct {
	mu     sync.Mutex
	counts map[string]int
}

func (l *catalogSQLCounter) LogMode(logger.LogLevel) logger.Interface      { return l }
func (l *catalogSQLCounter) Info(context.Context, string, ...interface{})  {}
func (l *catalogSQLCounter) Warn(context.Context, string, ...interface{})  {}
func (l *catalogSQLCounter) Error(context.Context, string, ...interface{}) {}
func (l *catalogSQLCounter) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	sql, _ := fc()
	head, _, _ := strings.Cut(sql, " ")
	l.mu.Lock()
	l.counts[strings.ToUpper(head)]++
	l.mu.Unlock()
}

func (l *catalogSQLCounter) total() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	total := 0
	for _, count := range l.counts {
		total += count
	}
	return total
}

func (l *catalogSQLCounter) snapshot() map[string]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	cp := make(map[string]int, len(l.counts))
	for verb, count := range l.counts {
		cp[verb] = count
	}
	return cp
}

func (l *catalogSQLCounter) reset() {
	l.mu.Lock()
	l.counts = map[string]int{}
	l.mu.Unlock()
}

func registerCatalogSQLCounter(t *testing.T, conn *gorm.DB, counter *catalogSQLCounter) {
	t.Helper()
	record := func(verb string) func(*gorm.DB) {
		return func(*gorm.DB) {
			counter.Trace(context.Background(), time.Time{}, func() (string, int64) { return verb, 0 }, nil)
		}
	}
	registrations := []struct {
		register func(string, func(*gorm.DB)) error
		hook     string
		name     string
		fn       func(*gorm.DB)
	}{
		{conn.Callback().Query().Before("gorm:query").Register, "query", "catalog_sql_count:query", record("SELECT")},
		{conn.Callback().Create().Before("gorm:create").Register, "create", "catalog_sql_count:create", record("INSERT")},
		{conn.Callback().Update().Before("gorm:update").Register, "update", "catalog_sql_count:update", record("UPDATE")},
		{conn.Callback().Delete().Before("gorm:delete").Register, "delete", "catalog_sql_count:delete", record("DELETE")},
		{conn.Callback().Raw().Before("gorm:raw").Register, "raw", "catalog_sql_count:raw", record("SELECT")},
	}
	for _, entry := range registrations {
		if err := entry.register(entry.name, entry.fn); err != nil {
			t.Fatalf("register %s sql counter: %v", entry.hook, err)
		}
	}
}

func TestCatalogSyncSQLCountBoundedAndEquivalent(t *testing.T) {
	_ = setupCatalogProvisionTest(t)
	counter := &catalogSQLCounter{counts: map[string]int{}}

	measure := func(t *testing.T, modelCount int) int {
		t.Helper()
		ctx := setupCatalogProvisionTest(t)
		useAutoCatalogProvisioning(t)
		registerCatalogSQLCounter(t, dbpkg.GetDB(), counter)
		counter.reset()
		names := make([]string, 0, modelCount)
		for i := range modelCount {
			names = append(names, fmt.Sprintf("sqlcount-model-%03d", i))
		}
		ch := model.Channel{Name: "sqlcount-channel", Model: strings.Join(names, ","), Enabled: true}
		if err := ChannelCreate(&ch, ctx); err != nil {
			t.Fatalf("create channel: %v", err)
		}
		counter.reset()
		result, err := CatalogSync(ctx)
		if err != nil {
			t.Fatalf("CatalogSync: %v", err)
		}
		if result.CanonicalCreated != modelCount || result.GroupsCreated != modelCount ||
			result.GroupItemsCreated != modelCount || result.CandidatesCreated != modelCount {
			t.Fatalf("result mismatch for N=%d: %+v", modelCount, result)
		}
		var canonicalCount, groupCount, itemCount, candidateCount int64
		db := dbpkg.GetDB().WithContext(ctx)
		if err := db.Model(&model.CanonicalModel{}).Count(&canonicalCount).Error; err != nil {
			t.Fatalf("count canonicals: %v", err)
		}
		if err := db.Model(&model.Group{}).Count(&groupCount).Error; err != nil {
			t.Fatalf("count groups: %v", err)
		}
		if err := db.Model(&model.GroupItem{}).Count(&itemCount).Error; err != nil {
			t.Fatalf("count group items: %v", err)
		}
		if err := db.Model(&model.RouteCandidate{}).Count(&candidateCount).Error; err != nil {
			t.Fatalf("count candidates: %v", err)
		}
		if int(canonicalCount) != modelCount || int(groupCount) != modelCount ||
			int(itemCount) != modelCount || int(candidateCount) != modelCount {
			t.Fatalf("row counts mismatch for N=%d: canonical=%d group=%d item=%d candidate=%d",
				modelCount, canonicalCount, groupCount, itemCount, candidateCount)
		}
		return counter.total()
	}

	smallTotal := measure(t, 50)
	smallCounts := counter.snapshot()
	t.Logf("N=50 SQL=%v total=%d", smallCounts, smallTotal)
	largeTotal := measure(t, 200)
	largeCounts := counter.snapshot()
	t.Logf("N=200 SQL=%v total=%d", largeCounts, largeTotal)

	if largeTotal >= smallTotal*2 {
		t.Fatalf("SQL count grew linearly: N=50 %d, N=200 %d", smallTotal, largeTotal)
	}
	if largeTotal > 100 {
		t.Fatalf("SQL count exceeded bound for N=200: %d (%v)", largeTotal, largeCounts)
	}
}

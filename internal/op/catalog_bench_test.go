package op

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"gorm.io/gorm"
)

func setupCatalogBench(b *testing.B) (context.Context, *gorm.DB, model.Channel) {
	b.Helper()
	if dbpkg.GetDB() != nil {
		_ = dbpkg.Close()
	}
	dbPath := b.TempDir() + "/catalog-bench.db"
	if err := dbpkg.InitDB("sqlite", dbPath, false); err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = dbpkg.Close() })
	ctx := context.Background()
	settingCache.Set(model.SettingKeyCatalogGroupProvisioning, string(model.CatalogGroupProvisioningAuto))
	b.Cleanup(func() { settingCache.Del(model.SettingKeyCatalogGroupProvisioning) })
	ids := make([]int, 0)
	for id := range channelCache.GetAll() {
		ids = append(ids, id)
	}
	channelCache.Del(ids...)
	b.Cleanup(func() { channelCache.Del(ids...) })
	return ctx, dbpkg.GetDB(), model.Channel{}
}

func benchmarkCatalogSync(b *testing.B, modelCount int) {
	ctx, _, _ := setupCatalogBench(b)
	names := make([]string, 0, modelCount)
	for i := range modelCount {
		names = append(names, fmt.Sprintf("bench-model-%04d", i))
	}
	ch := model.Channel{Name: "bench-channel", Model: strings.Join(names, ","), Enabled: true}
	if err := ChannelCreate(&ch, ctx); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := CatalogSync(ctx); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCatalogSync100(b *testing.B) {
	benchmarkCatalogSync(b, 100)
}

func BenchmarkCatalogSync1000(b *testing.B) {
	benchmarkCatalogSync(b, 1000)
}

func BenchmarkCatalogDiff1000(b *testing.B) {
	ctx, conn, _ := setupCatalogBench(b)
	names := make([]string, 0, 1000)
	for i := range 1000 {
		names = append(names, fmt.Sprintf("diff-model-%04d", i))
	}
	ch := model.Channel{Name: "diff-channel", Model: strings.Join(names, ","), Enabled: true}
	if err := ChannelCreate(&ch, ctx); err != nil {
		b.Fatal(err)
	}
	channels := []model.Channel{ch}
	b.ReportAllocs()
	for b.Loop() {
		_ = conn.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var groups []model.Group
			if err := tx.Preload("Items").Find(&groups).Error; err != nil {
				return err
			}
			_, _, err := catalogSyncBuildDiff(
				tx, channels, groups, map[int]model.SiteChannelBinding{},
				model.CatalogGroupProvisioningAuto, time.Now(), &model.CatalogSyncResult{},
			)
			return err
		})
	}
}

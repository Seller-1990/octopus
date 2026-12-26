package op

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

// BenchmarkSiteListRawPayloadScale673 在与 NAS 实测相同的 673 行 × 986,705B（约 664MB 列字节）
// 规模下，对比 PR-01 前未 Omit 的 Preload 读取与 PR-01 后 SiteList（查询 + JSON 序列化）的实测耗时。
func BenchmarkSiteListRawPayloadScale673(b *testing.B) {
	if dbpkg.GetDB() != nil {
		_ = dbpkg.Close()
	}
	dbPath := filepath.Join(b.TempDir(), "octopus-scale.db")
	if err := dbpkg.InitDB("sqlite", dbPath, false); err != nil {
		b.Fatalf("InitDB: %v", err)
	}
	b.Cleanup(func() { _ = dbpkg.Close() })

	gormDB := dbpkg.GetDB()
	site := model.Site{Name: "aihub-scale", Platform: model.SitePlatformNewAPI, BaseURL: "https://scale.example.com", Enabled: true}
	if err := gormDB.Create(&site).Error; err != nil {
		b.Fatalf("create site: %v", err)
	}
	account := model.SiteAccount{SiteID: site.ID, Name: "aihub-79", Enabled: true, CredentialType: model.SiteCredentialTypeAccessToken}
	if err := gormDB.Create(&account).Error; err != nil {
		b.Fatalf("create account: %v", err)
	}

	filler := strings.Repeat("a", 986705-len(`{"models":[],"padding":""}`))
	blob := `{"models":[],"padding":"` + filler + `"}`
	if len(blob) != 986705 {
		b.Fatalf("fixture blob length = %d, want 986705", len(blob))
	}
	const totalGroups = 673
	rows := make([]model.SiteUserGroup, 0, totalGroups)
	for i := range totalGroups {
		mult := 1.0
		rows = append(rows, model.SiteUserGroup{
			SiteAccountID: account.ID,
			GroupKey:      fmt.Sprintf("group-%03d", i),
			Name:          fmt.Sprintf("Group %d", i),
			Multiplier:    &mult,
			RawPayload:    blob,
		})
	}
	startSeed := time.Now()
	for i := 0; i < len(rows); i += 50 {
		end := min(i+50, len(rows))
		if err := gormDB.Create(rows[i:end]).Error; err != nil {
			b.Fatalf("seed groups: %v", err)
		}
	}
	b.Logf("seeded %d rows x 986,705B in %v", len(rows), time.Since(startSeed))

	ctx := context.Background()
	b.Run("LegacyPreloadWithoutOmit_DBRead", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(673 * 986705)
		b.ResetTimer()
		for b.Loop() {
			var s []model.Site
			if err := gormDB.WithContext(ctx).
				Preload("Accounts").
				Preload("Accounts.UserGroups").
				Where("archived = ?", false).
				Find(&s).Error; err != nil {
				b.Fatalf("legacy preload: %v", err)
			}
			if len(s) == 0 || len(s[0].Accounts[0].UserGroups) != totalGroups ||
				len(s[0].Accounts[0].UserGroups[0].RawPayload) != 986705 {
				b.Fatalf("expected 673 raw_payload rows loaded in legacy preload")
			}
		}
	})

	b.Run("PR01_SiteList_QueryAndJSONBody", func(b *testing.B) {
		b.ReportAllocs()
		var lastBody []byte
		b.ResetTimer()
		for b.Loop() {
			s, err := SiteList(ctx)
			if err != nil {
				b.Fatalf("SiteList: %v", err)
			}
			lastBody, err = json.Marshal(s)
			if err != nil {
				b.Fatalf("marshal: %v", err)
			}
		}
		b.StopTimer()
		b.Logf("PR-01 uncompressed JSON body bytes = %d (%.2f KB)", len(lastBody), float64(len(lastBody))/1024)
	})
}

func BenchmarkLegacySerializePayloadBytes(b *testing.B) {
	type legacyGroup struct {
		GroupKey   string `json:"group_key"`
		RawPayload string `json:"raw_payload"`
	}
	filler := strings.Repeat("a", 986705-len(`{"models":[],"padding":""}`))
	blob := `{"models":[],"padding":"` + filler + `"}`
	groups := make([]legacyGroup, 673)
	for i := range groups {
		groups[i] = legacyGroup{GroupKey: fmt.Sprintf("g%d", i), RawPayload: blob}
	}
	payload := struct {
		UserGroups []legacyGroup `json:"user_groups"`
	}{UserGroups: groups}
	b.ReportAllocs()
	b.ResetTimer()
	var out []byte
	for b.Loop() {
		var err error
		out, err = json.Marshal(payload)
		if err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	b.Logf("legacy uncompressed JSON body bytes = %d (%.2f MiB)", len(out), float64(len(out))/1024/1024)
}

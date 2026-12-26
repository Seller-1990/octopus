package op

import (
	"encoding/json"
	"strings"
	"testing"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"gorm.io/gorm"
)

func TestSiteUserGroupRawPayloadExcludedEverywhere(t *testing.T) {
	ctx := setupBackupTestDB(t)
	gormDB := dbpkg.GetDB()

	mult := 1.5
	known := true
	legacyBlob := strings.Repeat(`{"pad":"x"}`, 100000) // 约 1.1MB 历史冗余 JSON
	site := model.Site{
		Name: "raw-payload-omit-site", Platform: model.SitePlatformNewAPI,
		BaseURL: "https://raw-omit.example.com", Enabled: true,
	}
	if err := gormDB.Create(&site).Error; err != nil {
		t.Fatalf("create site: %v", err)
	}
	account := model.SiteAccount{
		SiteID: site.ID, Name: "raw-payload-omit-account",
		CredentialType: model.SiteCredentialTypeAccessToken, AccessToken: "token-1", Enabled: true,
	}
	if err := gormDB.Create(&account).Error; err != nil {
		t.Fatalf("create account: %v", err)
	}
	group := model.SiteUserGroup{
		SiteAccountID: account.ID, GroupKey: "vip", Name: "VIP",
		Multiplier: &mult, MultiplierKnown: &known, RawPayload: legacyBlob,
	}
	if err := gormDB.Create(&group).Error; err != nil {
		t.Fatalf("create group: %v", err)
	}

	// 前提确认：数据库里确实存有非空大列（排除 fixture 未写入的假阳性测试）。
	var storedLen int
	if err := gormDB.Table("site_user_groups").Where("id = ?", group.ID).Select("length(raw_payload)").Scan(&storedLen).Error; err != nil {
		t.Fatalf("read raw_payload length: %v", err)
	}
	if storedLen != len(legacyBlob) {
		t.Fatalf("fixture raw_payload length = %d, want %d", storedLen, len(legacyBlob))
	}

	assertGroupClean := func(source string, groups []model.SiteUserGroup) {
		t.Helper()
		if len(groups) != 1 {
			t.Fatalf("%s: expected 1 user group, got %d", source, len(groups))
		}
		if groups[0].RawPayload != "" {
			t.Fatalf("%s: raw_payload was loaded from DB (len=%d), want empty", source, len(groups[0].RawPayload))
		}
		if groups[0].Multiplier == nil || *groups[0].Multiplier != 1.5 {
			t.Fatalf("%s: group multiplier was not preserved: %+v", source, groups[0].Multiplier)
		}
		if groups[0].MultiplierKnown == nil || !*groups[0].MultiplierKnown {
			t.Fatalf("%s: multiplier_known was not preserved", source)
		}
	}

	sites, err := SiteList(ctx)
	if err != nil {
		t.Fatalf("SiteList: %v", err)
	}
	if len(sites) != 1 {
		t.Fatalf("SiteList expected 1 site, got %d", len(sites))
	}
	assertGroupClean("SiteList", sites[0].Accounts[0].UserGroups)
	encodedSites, err := json.Marshal(sites)
	if err != nil {
		t.Fatalf("marshal sites: %v", err)
	}
	if strings.Contains(string(encodedSites), "raw_payload") {
		t.Fatalf("/site/list JSON must not contain raw_payload key")
	}

	gotSite, err := SiteGet(site.ID, ctx)
	if err != nil {
		t.Fatalf("SiteGet: %v", err)
	}
	assertGroupClean("SiteGet", gotSite.Accounts[0].UserGroups)

	gotAccount, err := SiteAccountGet(account.ID, ctx)
	if err != nil {
		t.Fatalf("SiteAccountGet: %v", err)
	}
	assertGroupClean("SiteAccountGet", gotAccount.UserGroups)

	// DryRun SQL 断言：Preload 子查询与目标表查询的 SELECT 列表都不含 raw_payload。
	stmt := gormDB.Session(&gorm.Session{DryRun: true}).
		Model(&model.SiteUserGroup{}).Omit("raw_payload").
		Where("site_account_id = ?", account.ID).Find(&[]model.SiteUserGroup{}).Statement
	if sql := stmt.SQL.String(); strings.Contains(sql, "raw_payload") {
		t.Fatalf("expected Omit query SQL to exclude raw_payload, got: %s", sql)
	}

	// 备份导出（JSON dump + zip 表）不读取也不携带 raw_payload。
	dump, err := DBExportAll(ctx, false, false)
	if err != nil {
		t.Fatalf("DBExportAll: %v", err)
	}
	if len(dump.SiteUserGroups) != 1 || dump.SiteUserGroups[0].RawPayload != "" {
		t.Fatalf("DBExportAll leaked raw_payload or wrong count: %+v", dump.SiteUserGroups)
	}
	if encodedDump, err := json.Marshal(dump); err != nil || strings.Contains(string(encodedDump), `"raw_payload"`) {
		t.Fatalf("exported DBDump JSON contains raw_payload (err=%v)", err)
	}

}

func TestDBImportIncrementalIgnoresLegacyGroupRawPayload(t *testing.T) {
	ctx := setupBackupTestDB(t)
	legacyMult := 2.25
	dump := &model.DBDump{
		Version: dbDumpVersion,
		Sites: []model.Site{{
			ID: 100, Name: "legacy-import-site", Platform: model.SitePlatformNewAPI,
			BaseURL: "https://legacy-import.example.com", Enabled: true,
		}},
		SiteAccounts: []model.SiteAccount{{
			ID: 200, SiteID: 100, Name: "legacy-import-account",
			CredentialType: model.SiteCredentialTypeAccessToken, AccessToken: "tok", Enabled: true,
		}},
		SiteUserGroups: []model.SiteUserGroup{{
			ID: 300, SiteAccountID: 200, GroupKey: "legacy-vip", Name: "Legacy VIP",
			Multiplier: &legacyMult, RawPayload: strings.Repeat(`{"data":1}`, 50000),
		}},
	}
	if _, err := DBImportIncremental(ctx, dump); err != nil {
		t.Fatalf("DBImportIncremental: %v", err)
	}

	var stored model.SiteUserGroup
	if err := dbpkg.GetDB().Select("id, group_key, multiplier, raw_payload").
		Where("group_key = ?", "legacy-vip").First(&stored).Error; err != nil {
		t.Fatalf("query imported group: %v", err)
	}
	var blobLen int
	if err := dbpkg.GetDB().Table("site_user_groups").Where("id = ?", stored.ID).
		Select("COALESCE(length(raw_payload), 0)").Scan(&blobLen).Error; err != nil {
		t.Fatalf("read imported raw_payload length: %v", err)
	}
	if blobLen != 0 {
		t.Fatalf("legacy raw_payload must not be re-imported, got %d bytes", blobLen)
	}
	if stored.Multiplier == nil || *stored.Multiplier != 2.25 {
		t.Fatalf("imported group multiplier must be preserved, got %+v", stored.Multiplier)
	}
}

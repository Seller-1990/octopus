package sitesync

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
)

type pr06TestServer struct {
	server       *httptest.Server
	modelCalls   atomic.Int32
	statusCode   int
	retryAfter   string
	groups       []map[string]any
	models       []string
	multipliers  map[string]any
	pricingCalls atomic.Int32
}

func newPR06TestServer(t *testing.T) *pr06TestServer {
	t.Helper()
	fixture := &pr06TestServer{
		statusCode:  http.StatusOK,
		models:      []string{"gpt-4o-mini", "claude-3-5-sonnet"},
		multipliers: map[string]any{"vip": 2.5},
		groups: []map[string]any{
			{"group_key": "vip", "name": "VIP"},
		},
	}
	fixture.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if fixture.statusCode != http.StatusOK {
			if fixture.retryAfter != "" {
				w.Header().Set("Retry-After", fixture.retryAfter)
			}
			w.WriteHeader(fixture.statusCode)
			_, _ = w.Write([]byte(`{"success":false,"message":"upstream rejected"}`))
			return
		}
		switch r.URL.Path {
		case "/models", "/v1/models":
			fixture.modelCalls.Add(1)
			items := make([]map[string]any, 0, len(fixture.models))
			for _, name := range fixture.models {
				items = append(items, map[string]any{"id": name})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": items})
		case "/api/token/":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{
				map[string]any{"key": "sk-test-key", "group": "vip", "group_name": "VIP", "status": 1},
			}})
		case "/api/user/self/groups", "/api/user_group_map":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": fixture.groups})
		case "/api/pricing":
			fixture.pricingCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"group_ratio": fixture.multipliers, "data": []any{}})
		case "/api/user/self":
			_, _ = w.Write([]byte(`{"success":true,"data":{"quota":1000000,"used_quota":100,"today_income":0.1}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(fixture.server.Close)
	return fixture
}

func (f *pr06TestServer) newAccount(t *testing.T, ctx context.Context) (*model.Site, *model.SiteAccount) {
	t.Helper()
	siteRecord := &model.Site{
		Name: "PR06 Site", Platform: model.SitePlatformNewAPI,
		BaseURL: f.server.URL, Enabled: true,
	}
	if err := op.SiteCreate(siteRecord, ctx); err != nil {
		t.Fatalf("SiteCreate: %v", err)
	}
	account := &model.SiteAccount{
		SiteID: siteRecord.ID, Name: "PR06 Account",
		CredentialType: model.SiteCredentialTypeAccessToken,
		AccessToken:    "sk-test-session", Enabled: true, AutoSync: true,
	}
	if err := op.SiteAccountCreate(account, ctx); err != nil {
		t.Fatalf("SiteAccountCreate: %v", err)
	}
	return siteRecord, account
}

func setupPR06DB(t *testing.T) context.Context {
	t.Helper()
	if dbpkg.GetDB() != nil {
		_ = dbpkg.Close()
	}
	if err := dbpkg.InitDB("sqlite", t.TempDir()+"/pr06.db", false); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = dbpkg.Close() })
	return context.Background()
}

func TestPR06DedupsModelsAcrossSyncAndPricing(t *testing.T) {
	ctx := setupPR06DB(t)
	fixture := newPR06TestServer(t)
	siteRecord, account := fixture.newAccount(t, ctx)

	roundCtx, endRound := startSiteModelFetchRound(ctx)
	defer endRound()
	snapshot, err := syncAccountStateWithRecovery(roundCtx, siteRecord, account)
	if err != nil {
		t.Fatalf("syncAccountStateWithRecovery: %v", err)
	}
	token := model.SiteToken{Token: "sk-test-key", GroupKey: "vip"}
	for range 3 {
		if _, err := dedupedFetchModelsForSiteToken(roundCtx, siteRecord, account, token); err != nil {
			t.Fatalf("deduped fetch: %v", err)
		}
	}
	if got := fixture.modelCalls.Load(); got != 1 {
		t.Fatalf("models requests = %d, want 1", got)
	}
	if len(snapshot.groups) == 0 {
		t.Fatal("expected groups in sync snapshot")
	}
}

func TestPR06PricingSingleProjection(t *testing.T) {
	ctx := setupPR06DB(t)
	fixture := newPR06TestServer(t)
	siteRecord, account := fixture.newAccount(t, ctx)
	if err := refreshSitePricingQuotes(ctx, siteRecord, account, "sk-test-session"); err != nil {
		t.Fatalf("refreshSitePricingQuotes: %v", err)
	}
	if got := fixture.pricingCalls.Load(); got != 1 {
		t.Fatalf("pricing requests = %d, want 1", got)
	}
}

func TestPR06DifferentialUpsertPreservesManualOverrides(t *testing.T) {
	ctx := setupPR06DB(t)
	fixture := newPR06TestServer(t)
	_, account := fixture.newAccount(t, ctx)

	manualMultiplier := 3.75
	manualGroup := model.SiteUserGroup{
		SiteAccountID: account.ID, GroupKey: "manual", Name: "Manual",
		Multiplier: &manualMultiplier,
	}
	if err := dbpkg.GetDB().WithContext(ctx).Create(&manualGroup).Error; err != nil {
		t.Fatalf("create manual group: %v", err)
	}
	manualModel := model.SiteModel{
		SiteAccountID: account.ID, GroupKey: "manual", ModelName: "manual-only",
		RouteType:   model.SiteModelRouteTypeOpenAIChat,
		RouteSource: model.SiteModelRouteSourceManualOverride, ManualOverride: true,
	}
	if err := dbpkg.GetDB().WithContext(ctx).Create(&manualModel).Error; err != nil {
		t.Fatalf("create manual model: %v", err)
	}

	snapshot := &syncSnapshot{
		accessToken:        account.AccessToken,
		credentialRevision: account.CredentialRevision,
		groups: []model.SiteUserGroup{
			{GroupKey: "vip", Name: "VIP"},
			{GroupKey: "manual", Name: "Manual"},
		},
		tokens: []model.SiteToken{
			{Name: "vip", Token: "sk-test-key", GroupKey: "vip", Enabled: true, Source: "sync"},
		},
		status:  model.SiteExecutionStatusSuccess,
		message: "ok",
	}
	if err := persistSyncSnapshot(ctx, account.ID, snapshot); err != nil {
		t.Fatalf("persistSyncSnapshot: %v", err)
	}
	var groups []model.SiteUserGroup
	if err := dbpkg.GetDB().WithContext(ctx).Where("site_account_id = ?", account.ID).Order("group_key").Find(&groups).Error; err != nil {
		t.Fatalf("load groups: %v", err)
	}
	if len(groups) != 2 {
		t.Fatalf("groups = %d, want 2 (manual group kept)", len(groups))
	}
	for _, group := range groups {
		if group.GroupKey == "manual" && (group.ID != manualGroup.ID || group.Multiplier == nil || *group.Multiplier != manualMultiplier) {
			t.Fatalf("manual multiplier/ID lost: %+v", group)
		}
	}
	var models []model.SiteModel
	if err := dbpkg.GetDB().WithContext(ctx).Where("site_account_id = ?", account.ID).Find(&models).Error; err != nil {
		t.Fatalf("load models: %v", err)
	}
	foundManualModel := false
	for _, item := range models {
		if item.ModelName == "manual-only" {
			foundManualModel = true
			if item.ID != manualModel.ID || !item.ManualOverride {
				t.Fatalf("manual model row ID/override lost: %+v", item)
			}
		}
	}
	if !foundManualModel {
		t.Fatal("manual model was deleted")
	}
}

func TestPR06AuthQuarantineAndSubsetOverride(t *testing.T) {
	ctx := setupPR06DB(t)
	fixture := newPR06TestServer(t)
	siteRecord, account := fixture.newAccount(t, ctx)
	fixture.statusCode = http.StatusUnauthorized
	if _, err := SyncAccount(ctx, account.ID); err == nil {
		t.Fatal("expected unauthorized sync error")
	}
	fresh, err := op.SiteAccountGet(account.ID, ctx)
	if err != nil {
		t.Fatalf("SiteAccountGet: %v", err)
	}
	if fresh.LastAuthFailureClass != AuthFailureClassUnauthorized || fresh.LastAuthFailureAt == nil {
		t.Fatalf("401 failure not recorded: class=%q at=%v", fresh.LastAuthFailureClass, fresh.LastAuthFailureAt)
	}
	if !isAccountAuthQuarantined(fresh, time.Now()) {
		t.Fatal("account should be in 6h quarantine")
	}

	infos := SiteBatchAccountInfos(ctx, []int{account.ID})
	if len(infos) != 1 || !infos[0].Quarantined {
		t.Fatalf("batch should mark account quarantined: %+v", infos)
	}

	fixture.statusCode = http.StatusOK
	if _, err := SyncAccount(ctx, account.ID); err != nil {
		t.Fatalf("explicit subset retry failed: %v", err)
	}
	fresh, err = op.SiteAccountGet(account.ID, ctx)
	if err != nil {
		t.Fatalf("SiteAccountGet: %v", err)
	}
	if fresh.LastAuthFailureClass != "" || fresh.LastAuthFailureAt != nil {
		t.Fatalf("success did not clear auth failure: %+v", fresh)
	}

	fixture.statusCode = http.StatusUnauthorized
	if _, err := SyncAccount(ctx, account.ID); err == nil {
		t.Fatal("expected second unauthorized sync error")
	}
	newToken := "sk-rotated-session"
	updated, err := op.SiteAccountUpdate(&model.SiteAccountUpdateRequest{ID: account.ID, AccessToken: &newToken}, ctx)
	if err != nil {
		t.Fatalf("SiteAccountUpdate: %v", err)
	}
	if updated.LastAuthFailureClass != "" || updated.LastAuthFailureAt != nil || updated.CredentialRevision == fresh.CredentialRevision {
		t.Fatalf("credential update did not clear quarantine: %+v", updated)
	}
	_ = siteRecord
}

func TestPR06RateLimitRetryAfterCooldown(t *testing.T) {
	ctx := setupPR06DB(t)
	fixture := newPR06TestServer(t)
	siteRecord, account := fixture.newAccount(t, ctx)
	fixture.statusCode = http.StatusTooManyRequests
	fixture.retryAfter = "120"
	if _, err := SyncAccount(ctx, account.ID); err == nil {
		t.Fatal("expected 429 error")
	}
	entry, ok := lookupSiteCooldown(siteRecord, account)
	if !ok || entry.category != "rate_limited" {
		t.Fatalf("expected rate_limited cooldown, got %+v ok=%v", entry, ok)
	}
	if remaining := time.Until(entry.expiresAt); remaining < 90*time.Second || remaining > 121*time.Second {
		t.Fatalf("Retry-After 120 not respected: remaining=%s", remaining)
	}
	clearSiteCooldown(siteRecord, account)
}

func TestPR06TriageNoDuplicateAccounts(t *testing.T) {
	ctx := setupPR06DB(t)
	fixture := newPR06TestServer(t)
	_, account := fixture.newAccount(t, ctx)
	fixture.statusCode = http.StatusUnauthorized
	if _, err := SyncAccount(ctx, account.ID); err == nil {
		t.Fatal("expected 401 error")
	}
	triage := BuildHealthTriage(ctx)
	if triage.TotalAffected != 1 || triage.QuarantinedCount != 1 || triage.OmittedGroups != 0 {
		t.Fatalf("unexpected triage totals: %+v", triage)
	}
	seen := make(map[int]int)
	count := 0
	for _, group := range triage.Groups {
		if _, ok := triageActionByCategory[group.Category]; !ok {
			t.Fatalf("unknown category %q", group.Category)
		}
		if group.Count != len(group.Accounts) {
			t.Fatalf("group count mismatch: %+v", group)
		}
		for _, item := range group.Accounts {
			seen[item.AccountID]++
			count++
		}
	}
	if count != triage.TotalAffected || seen[account.ID] != 1 {
		t.Fatalf("duplicate or missing account in triage: seen=%+v count=%d", seen, count)
	}
}

func TestPR06PreviewZeroDBWrites(t *testing.T) {
	ctx := setupPR06DB(t)
	fixture := newPR06TestServer(t)
	_, account := fixture.newAccount(t, ctx)
	before, err := op.SiteAccountGet(account.ID, ctx)
	if err != nil {
		t.Fatalf("SiteAccountGet: %v", err)
	}
	response := PreviewSiteSyncAccounts(ctx, []int{account.ID})
	if response.Totals.AccountCount != 1 || response.Totals.OKCount != 1 || len(response.Accounts) != 1 {
		t.Fatalf("unexpected preview response: %+v", response)
	}
	if len(response.Accounts[0].AddedModels) == 0 {
		t.Fatal("expected added models in preview")
	}
	after, err := op.SiteAccountGet(account.ID, ctx)
	if err != nil {
		t.Fatalf("SiteAccountGet: %v", err)
	}
	if !timeEqualPtr(before.LastSyncAt, after.LastSyncAt) ||
		before.LastSyncStatus != after.LastSyncStatus ||
		before.LastAuthFailureClass != after.LastAuthFailureClass ||
		!timeEqualPtr(before.LastAuthFailureAt, after.LastAuthFailureAt) ||
		before.CredentialRevision != after.CredentialRevision ||
		len(before.UserGroups) != len(after.UserGroups) ||
		len(before.Models) != len(after.Models) {
		t.Fatalf("preview wrote to DB: before=%+v after=%+v", before, after)
	}
	if fixture.modelCalls.Load() == 0 {
		t.Fatal("preview did not fetch upstream models")
	}
}

func timeEqualPtr(left, right *time.Time) bool {
	if left == nil && right == nil {
		return true
	}
	if left == nil || right == nil {
		return false
	}
	return left.Equal(*right)
}

func TestPR06IncomeLogPageLimitPolicy(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	if got := incomeLogPageLimit(ctx, 0, now); got != incomeLogNormalMaxPages {
		t.Fatalf("normal page limit = %d, want %d", got, incomeLogNormalMaxPages)
	}
	reconcileCtx := context.WithValue(ctx, incomeLogReconcileContextKey{}, true)
	if got := incomeLogPageLimit(reconcileCtx, 0, now); got != incomeLogReconcileMaxPages {
		t.Fatalf("reconcile page limit = %d, want %d", got, incomeLogReconcileMaxPages)
	}
}

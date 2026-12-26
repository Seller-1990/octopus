package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/server/resp"
	"github.com/bestruirui/octopus/internal/task"
	"github.com/gin-gonic/gin"
)

func setupPR06HandlerTestContext(method, target string, body []byte) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	request := httptest.NewRequest(method, target, bytes.NewReader(body))
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	c.Request = request
	return c, recorder
}

func decodePR06HandlerResponse(t *testing.T, recorder *httptest.ResponseRecorder) resp.ResponseStruct {
	t.Helper()
	var decoded resp.ResponseStruct
	if err := json.Unmarshal(recorder.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode response: %v body=%s", err, recorder.Body.String())
	}
	return decoded
}

func TestPR06SubsetHandlerValidationAndReentrancy(t *testing.T) {
	if task.SiteSyncSubsetRunning() {
		task.FinishSiteSyncSubset(task.ActiveSubsetBatchKey())
	}
	oldRunner := siteSyncSubsetRunner
	started := make(chan struct{})
	release := make(chan struct{})
	siteSyncSubsetRunner = func(_ context.Context, _ []int) {
		close(started)
		<-release
	}
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
		siteSyncSubsetRunner = oldRunner
	})
	c, recorder := setupPR06HandlerTestContext(http.MethodPost, "/api/v1/site/sync/subset", []byte(`{"account_ids":[]}`))
	syncSiteAccountsSubset(c)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("empty list status = %d, want 400", recorder.Code)
	}

	c, recorder = setupPR06HandlerTestContext(http.MethodPost, "/api/v1/site/sync/subset", []byte(`{"account_ids":[1,2]}`))
	syncSiteAccountsSubset(c)
	if recorder.Code != http.StatusOK {
		t.Fatalf("subset start status = %d, want 200", recorder.Code)
	}
	decoded := decodePR06HandlerResponse(t, recorder)
	data, ok := decoded.Data.(map[string]any)
	if !ok || data["started"] != true {
		t.Fatalf("expected started=true, got %#v", decoded.Data)
	}
	<-started
	c, recorder = setupPR06HandlerTestContext(http.MethodPost, "/api/v1/site/sync/subset", []byte(`{"account_ids":[1,2]}`))
	syncSiteAccountsSubset(c)
	again := decodePR06HandlerResponse(t, recorder)
	againData, ok := again.Data.(map[string]any)
	if !ok || againData["started"] != false || againData["running"] != true {
		t.Fatalf("expected running status on reentrant subset, got %#v", again.Data)
	}
	activeKey := task.ActiveSubsetBatchKey()
	close(release)
	if activeKey != "" {
		task.FinishSiteSyncSubset(activeKey)
	}
	if task.SiteSyncSubsetRunning() {
		t.Fatal("subset lock leaked after start")
	}
}

func TestPR06PreviewHandlerValidation(t *testing.T) {
	c, recorder := setupPR06HandlerTestContext(http.MethodPost, "/api/v1/site/sync/preview", []byte(`{`))
	previewSiteSyncAccounts(c)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("invalid JSON status = %d, want 400", recorder.Code)
	}

	c, recorder = setupPR06HandlerTestContext(http.MethodPost, "/api/v1/site/sync/preview", []byte(`{"account_ids":[]}`))
	previewSiteSyncAccounts(c)
	if recorder.Code != http.StatusOK {
		t.Fatalf("preview status = %d, want 200", recorder.Code)
	}
	decoded := decodePR06HandlerResponse(t, recorder)
	data, ok := decoded.Data.(map[string]any)
	if !ok || data["accounts"] == nil || data["totals"] == nil || data["scope_note"] == nil {
		t.Fatalf("unexpected preview shape: %#v", decoded.Data)
	}
}

func TestPR06TriageAndStatusHandlers(t *testing.T) {
	if dbpkg.GetDB() != nil {
		_ = dbpkg.Close()
	}
	if err := dbpkg.InitDB("sqlite", t.TempDir()+"/handlers-pr06.db", false); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = dbpkg.Close() })
	ctx := context.Background()
	siteRecord := &model.Site{Name: "Triage Site", Platform: model.SitePlatformNewAPI, BaseURL: "https://example.com", Enabled: true}
	if err := op.SiteCreate(siteRecord, ctx); err != nil {
		t.Fatalf("SiteCreate: %v", err)
	}
	account := &model.SiteAccount{
		SiteID: siteRecord.ID, Name: "broken",
		CredentialType: model.SiteCredentialTypeAPIKey, APIKey: "sk-broken", Enabled: true,
	}
	if err := op.SiteAccountCreate(account, ctx); err != nil {
		t.Fatalf("SiteAccountCreate: %v", err)
	}
	if err := dbpkg.GetDB().WithContext(ctx).Model(&model.SiteAccount{}).
		Where("id = ?", account.ID).
		Updates(map[string]any{"last_auth_failure_class": "401"}).Error; err != nil {
		t.Fatalf("mark auth failure: %v", err)
	}
	c, recorder := setupPR06HandlerTestContext(http.MethodGet, "/api/v1/site/health/triage", nil)
	getSiteHealthTriage(c)
	if recorder.Code != http.StatusOK {
		t.Fatalf("triage status = %d, want 200", recorder.Code)
	}
	decoded := decodePR06HandlerResponse(t, recorder)
	data := decoded.Data.(map[string]any)
	if data["omitted_groups"] != float64(0) || data["total_affected"] != float64(1) || data["quarantined_count"] != float64(1) {
		t.Fatalf("unexpected triage data: %#v", data)
	}

	c, recorder = setupPR06HandlerTestContext(http.MethodGet, "/api/v1/site/sync/status", nil)
	getSiteSyncStatus(c)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	statusData := decodePR06HandlerResponse(t, recorder).Data.(map[string]any)
	for _, key := range []string{"running", "last_sync_at", "last_checkin_at", "quarantined_count"} {
		if _, ok := statusData[key]; !ok {
			t.Fatalf("sync status missing %q: %#v", key, statusData)
		}
	}
}

package task

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/sitesync"
)

func setupPR06TaskDB(t *testing.T) context.Context {
	t.Helper()
	if dbpkg.GetDB() != nil {
		_ = dbpkg.Close()
	}
	if err := dbpkg.InitDB("sqlite", t.TempDir()+"/task-pr06.db", false); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = dbpkg.Close() })
	return context.Background()
}

func TestPR06WorkerPoolBoundsAndCancel(t *testing.T) {
	ctx := setupPR06TaskDB(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/models", "/v1/models":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": "gpt-4o-mini"}}})
		case "/api/token/":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"key": "sk-pr06-key", "group": "default", "status": 1}}})
		case "/api/user/self/groups", "/api/user_group_map":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"group_key": "default", "name": "default"}}})
		case "/api/user/self":
			_, _ = w.Write([]byte(`{"success":true,"data":{"quota":1000,"used_quota":0}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	siteRecord := &model.Site{Name: "Pool Host", Platform: model.SitePlatformNewAPI, BaseURL: server.URL, Enabled: true}
	if err := op.SiteCreate(siteRecord, ctx); err != nil {
		t.Fatalf("SiteCreate: %v", err)
	}
	ids := make([]int, 0, 10)
	for range 10 {
		account := &model.SiteAccount{
			SiteID: siteRecord.ID, Name: "acct",
			CredentialType: model.SiteCredentialTypeAccessToken,
			AccessToken:    "sk-pr06-session", Enabled: true, AutoSync: true,
		}
		if err := op.SiteAccountCreate(account, ctx); err != nil {
			t.Fatalf("SiteAccountCreate: %v", err)
		}
		ids = append(ids, account.ID)
	}

	oldGlobal, oldHost, oldDelay := siteSyncGlobalWorkers, siteSyncPerHostWorkers, siteSyncInterAccountDelay
	siteSyncGlobalWorkers, siteSyncPerHostWorkers, siteSyncInterAccountDelay = 4, 2, 0
	t.Cleanup(func() {
		siteSyncGlobalWorkers, siteSyncPerHostWorkers, siteSyncInterAccountDelay = oldGlobal, oldHost, oldDelay
	})
	resetSiteSyncConcurrencyMetrics()

	hooks := siteSyncRunHooks{start: trackSiteSyncStart, end: trackSiteSyncEnd}
	summary := RunSiteSyncAccountsWithHooks(ctx, ids, hooks)
	if summary.Total != 10 || summary.Skipped != 0 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	if got := siteSyncObservedMaxGlobal(); got < 2 || got > 4 {
		t.Fatalf("global concurrency peak = %d, want within [2, 4]", got)
	}
	if got := siteSyncObservedMaxHost(strings.ToLower(strings.TrimPrefix(server.URL, "http://"))); got < 2 || got > 2 {
		t.Fatalf("per-host concurrency peak = %d, want 2", got)
	}

	resetSiteSyncConcurrencyMetrics()
}

func TestPR06CancelBackoffReturnsQuickly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() {
		done <- waitSiteSyncDelay(ctx, 30*time.Second)
	}()
	time.Sleep(10 * time.Millisecond)
	cancel()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("canceled delay returned true")
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("canceled delay did not return within 200ms")
	}
}

func TestPR06SubsetReentrancy(t *testing.T) {
	key, started := TryStartSiteSyncSubset([]int{3, 1, 2})
	if !started || key == "" {
		t.Fatal("first subset did not start")
	}
	if _, again := TryStartSiteSyncSubset([]int{1, 2, 3}); again || !SiteSyncSubsetRunning() {
		t.Fatal("duplicate subset batch was accepted")
	}
	FinishSiteSyncSubset(key)
	if SiteSyncSubsetRunning() {
		t.Fatal("subset remained running after finish")
	}
}

func TestPR06QuarantineSkipAndSubsetOverride(t *testing.T) {
	ctx := setupPR06TaskDB(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		authHeader := r.Header.Get("Authorization") + " " + r.Header.Get("Cookie")
		switch r.URL.Path {
		case "/models", "/v1/models":
			if strings.Contains(authHeader, "sk-good") {
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": "gpt-4o-mini"}}})
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"success":false,"message":"unauthorized"}`))
		case "/api/token/":
			if !strings.Contains(authHeader, "sk-bad") && !strings.Contains(authHeader, "sk-good") {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"success":false,"message":"unauthorized"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"key": "sk-good", "group": "default", "status": 1}}})
		case "/api/user/self/groups", "/api/user_group_map":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"group_key": "default", "name": "default"}}})
		case "/api/user/self":
			_, _ = w.Write([]byte(`{"success":true,"data":{"quota":1000,"used_quota":0}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	siteRecord := &model.Site{Name: "Quarantine Host", Platform: model.SitePlatformNewAPI, BaseURL: server.URL, Enabled: true}
	if err := op.SiteCreate(siteRecord, ctx); err != nil {
		t.Fatalf("SiteCreate: %v", err)
	}
	account := &model.SiteAccount{
		SiteID: siteRecord.ID, Name: "quarantined",
		CredentialType: model.SiteCredentialTypeAPIKey,
		APIKey:         "sk-bad", Enabled: true, AutoSync: true,
	}
	if err := op.SiteAccountCreate(account, ctx); err != nil {
		t.Fatalf("SiteAccountCreate: %v", err)
	}
	oldDelay := siteSyncInterAccountDelay
	siteSyncInterAccountDelay = 0
	t.Cleanup(func() { siteSyncInterAccountDelay = oldDelay })

	if _, err := sitesync.SyncAccount(ctx, account.ID); err == nil {
		t.Fatal("expected unauthorized failure")
	}
	summary := RunSiteSyncAccounts(ctx, []int{account.ID})
	if summary.Skipped != 1 || summary.QuarantinedSkipped != 1 {
		t.Fatalf("quarantined account was not skipped: %+v", summary)
	}
	newToken := "sk-good"
	if _, err := op.SiteAccountUpdate(&model.SiteAccountUpdateRequest{ID: account.ID, APIKey: &newToken}, ctx); err != nil {
		t.Fatalf("SiteAccountUpdate: %v", err)
	}
	summary = RunSiteSyncAccounts(ctx, []int{account.ID})
	if summary.QuarantinedSkipped != 0 || summary.Failed != 0 {
		t.Fatalf("reauthed account did not sync: %+v", summary)
	}
}

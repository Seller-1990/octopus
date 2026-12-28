package sitesync

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
)

func TestSub2APIDetectCustomBrandedTitleViaAuthProbe(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/", "":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>极速AI中转站</title></head><body><div id="app"></div><script src="/assets/index-123.js"></script></body></html>`))
		case "/api/v1/auth/me":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"UNAUTHORIZED","message":"Authorization header is required"}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":404,"message":"Not Found"}`))
		}
	}))
	defer server.Close()

	platform, _, err := DetectPlatform(context.Background(), server.URL)
	if err != nil {
		t.Fatalf("expected custom-branded Sub2API to be detected, got error: %v", err)
	}
	if platform != model.SitePlatformSub2API {
		t.Fatalf("expected platform %s, got %s", model.SitePlatformSub2API, platform)
	}
}

func TestSub2APIDetectWithPastedV1SuffixURL(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><title>Sub2API - AI API Gateway</title></head><body></body></html>`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":404,"message":"Not Found"}`))
		}
	}))
	defer server.Close()

	for _, rawURL := range []string{server.URL + "/v1", server.URL + "/api/v1", server.URL + "/v1/"} {
		platform, _, err := DetectPlatform(context.Background(), rawURL)
		if err != nil {
			t.Fatalf("DetectPlatform(%q) returned error: %v", rawURL, err)
		}
		if platform != model.SitePlatformSub2API {
			t.Fatalf("DetectPlatform(%q) = %s, want %s", rawURL, platform, model.SitePlatformSub2API)
		}
	}
}

func TestSub2APIDetectDoesNotHijackNewAPI(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><title>New API</title></head><body></body></html>`))
		case "/api/v1/auth/me":
			// New API does not mount Sub2API's /api/v1/auth/me; SPA fallback or 404.
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"Invalid URL","type":"invalid_request_error"}}`))
		case "/v1/models":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"invalid_api_key","message":"Invalid API key provided"},"code":"invalid_api_key"}`))
		case "/api/status":
			_, _ = w.Write([]byte(`{"success":true,"message":"","data":{"system_name":"New API"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer server.Close()

	platform, _, err := DetectPlatform(context.Background(), server.URL)
	if err != nil {
		t.Fatalf("expected New API detection, got error: %v", err)
	}
	if platform != model.SitePlatformNewAPI {
		t.Fatalf("expected platform %s, got %s (Sub2API probe hijacked New API)", model.SitePlatformNewAPI, platform)
	}
}

func TestSub2APISiteBaseURLNormalizeAPIPathSuffixes(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"https://s2.example.com/v1", "https://s2.example.com"},
		{"https://s2.example.com/v1/", "https://s2.example.com"},
		{"https://s2.example.com/api/v1", "https://s2.example.com"},
		{"https://s2.example.com/models", "https://s2.example.com"},
		{"https://s2.example.com/deploy/sub/v1", "https://s2.example.com/deploy/sub"},
		{"https://s2.example.com/sub2api", "https://s2.example.com/sub2api"},
	}
	for _, tc := range cases {
		s := &model.Site{Platform: model.SitePlatformSub2API, BaseURL: tc.in}
		s.Normalize()
		if s.BaseURL != tc.want {
			t.Errorf("Normalize BaseURL(%q) = %q, want %q", tc.in, s.BaseURL, tc.want)
		}
	}
}

func writeSub2APICommonSyncResponses(t *testing.T, w http.ResponseWriter, r *http.Request, expectedBearer string) bool {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/v1/models" {
		auth := r.Header.Get("Authorization")
		if auth == "Bearer sk-s2-vip" || auth == "Bearer sk-s2-std" {
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"gpt-5.2","object":"model"},{"id":"claude-sonnet-4-5","object":"model"}]}`))
		} else {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"API_KEY_REQUIRED","message":"API key is required"}`))
		}
		return true
	}
	if r.URL.Path != "/api/v1/keys" && r.URL.Path != "/api/v1/groups/available" {
		return false
	}
	if r.Header.Get("Authorization") != expectedBearer {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":"UNAUTHORIZED","message":"Authorization header is required"}`))
		return true
	}
	switch r.URL.Path {
	case "/api/v1/keys":
		_, _ = w.Write([]byte(`{"code":0,"message":"success","data":{"items":[
			{"id":1,"name":"k-vip","key":"sk-s2-vip","group_id":5,"status":"active","group":{"id":5,"name":"VIP 5","rate_multiplier":0.6}},
			{"id":2,"name":"k-std","key":"sk-s2-std","group_id":6,"status":"active","group":{"id":6,"name":"Std 1x","rate_multiplier":1.0}}
		],"total":2,"page":1,"page_size":100}}`))
	case "/api/v1/groups/available":
		_, _ = w.Write([]byte(`{"code":0,"message":"success","data":[
			{"id":5,"name":"VIP 5","rate_multiplier":0.6},
			{"id":6,"name":"Std 1x","rate_multiplier":1.0}
		]}`))
	}
	return true
}

func TestSub2APISyncWithUsernamePasswordLoginAndPersist(t *testing.T) {
	ctx := setupProjectTestDB(t)
	var loginCalls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/auth/login" && r.Method == http.MethodPost {
			loginCalls.Add(1)
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode login body: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if body["email"] != "alice@example.com" || body["password"] != "{{SECRET_4s42vuiy}}" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":400,"message":"invalid credentials"}`))
				return
			}
			_, _ = w.Write([]byte(`{"code":0,"message":"success","data":{"access_token":"jwt-issued","refresh_token":"rt-issued","expires_in":3600,"user":{"id":9,"username":"alice","email":"alice@example.com"}}}`))
			return
		}
		if writeSub2APICommonSyncResponses(t, w, r, "Bearer jwt-issued") {
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":404,"message":"Not Found"}`))
	}))
	defer server.Close()

	site := &model.Site{Name: "s2-pw-site", Platform: model.SitePlatformSub2API, BaseURL: server.URL, Enabled: true}
	if err := op.SiteCreate(site, ctx); err != nil {
		t.Fatalf("SiteCreate: %v", err)
	}
	account := &model.SiteAccount{
		SiteID:         site.ID,
		Name:           "s2-pw-acc",
		CredentialType: model.SiteCredentialTypeUsernamePassword,
		Username:       "alice@example.com",
		Password:       "{{SECRET_4s42vuiy}}",
		Enabled:        true,
		AutoSync:       true,
	}
	if err := op.SiteAccountCreate(account, ctx); err != nil {
		t.Fatalf("SiteAccountCreate: %v", err)
	}

	result, err := SyncAccount(ctx, account.ID)
	if err != nil {
		t.Fatalf("SyncAccount with username/password failed: %v", err)
	}
	if result == nil || result.Status != model.SiteExecutionStatusSuccess {
		t.Fatalf("expected successful sync result, got %+v", result)
	}
	if loginCalls.Load() == 0 {
		t.Fatal("expected upstream /api/v1/auth/login to be called at least once")
	}

	reloaded, err := op.SiteAccountGet(account.ID, ctx)
	if err != nil {
		t.Fatalf("SiteAccountGet: %v", err)
	}
	if reloaded.AccessToken != "jwt-issued" || reloaded.RefreshToken != "rt-issued" {
		t.Fatalf("expected JWT and refresh token persisted, got access=%q refresh=%q", reloaded.AccessToken, reloaded.RefreshToken)
	}
	if reloaded.TokenExpiresAt <= time.Now().UnixMilli() {
		t.Fatalf("expected TokenExpiresAt in future ms, got %d", reloaded.TokenExpiresAt)
	}
	if reloaded.CredentialType != model.SiteCredentialTypeUsernamePassword {
		t.Fatalf("credential_type must remain username_password for future re-login, got %s", reloaded.CredentialType)
	}
	if len(reloaded.Tokens) != 2 {
		t.Fatalf("expected 2 synced tokens, got %d", len(reloaded.Tokens))
	}
	foundStd1x := false
	for _, g := range reloaded.UserGroups {
		if g.GroupKey == "6" {
			foundStd1x = true
			if g.Multiplier == nil || *g.Multiplier != 1.0 {
				t.Errorf("expected group 6 multiplier 1.0, got %+v", g.Multiplier)
			}
			if g.MultiplierKnown == nil || !*g.MultiplierKnown {
				t.Errorf("Sub2API explicit rate_multiplier 1.0 must be marked MultiplierKnown=true, got %+v", g.MultiplierKnown)
			}
		}
	}
	if !foundStd1x {
		t.Fatalf("expected synced group 6, got %+v", reloaded.UserGroups)
	}
}

func TestSub2APISyncUsernamePasswordReloginWhenTokenAndRefreshFail(t *testing.T) {
	ctx := setupProjectTestDB(t)
	var loginCalls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/auth/login":
			loginCalls.Add(1)
			_, _ = w.Write([]byte(`{"code":0,"data":{"access_token":"jwt-fresh","refresh_token":"rt-fresh","expires_in":3600}}`))
		case "/api/v1/auth/refresh":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":401,"message":"invalid refresh token"}`))
		default:
			if writeSub2APICommonSyncResponses(t, w, r, "Bearer jwt-fresh") {
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	site := &model.Site{Name: "s2-relogin-site", Platform: model.SitePlatformSub2API, BaseURL: server.URL, Enabled: true}
	if err := op.SiteCreate(site, ctx); err != nil {
		t.Fatalf("SiteCreate: %v", err)
	}
	account := &model.SiteAccount{
		SiteID:         site.ID,
		Name:           "s2-relogin-acc",
		CredentialType: model.SiteCredentialTypeUsernamePassword,
		Username:       "alice@example.com",
		Password:       "{{SECRET_4s42vuiy}}",
		AccessToken:    "expired-jwt",
		RefreshToken:   "expired-rt",
		TokenExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
		Enabled:        true,
		AutoSync:       true,
	}
	if err := op.SiteAccountCreate(account, ctx); err != nil {
		t.Fatalf("SiteAccountCreate: %v", err)
	}

	result, err := SyncAccount(ctx, account.ID)
	if err != nil {
		t.Fatalf("SyncAccount should re-login with password after 401/refresh failure, got: %v", err)
	}
	if result == nil || result.Status != model.SiteExecutionStatusSuccess {
		t.Fatalf("unexpected result: %+v", result)
	}
	if loginCalls.Load() == 0 {
		t.Fatal("expected password login fallback to be invoked")
	}
}

func TestSub2APILoginTOTPChallengeReturnsActionableError(t *testing.T) {
	ctx := setupProjectTestDB(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/auth/login" {
			_, _ = w.Write([]byte(`{"code":0,"message":"success","data":{"requires_2fa":true,"temp_token":"tmp-123"}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	site := &model.Site{Name: "s2-totp-site", Platform: model.SitePlatformSub2API, BaseURL: server.URL, Enabled: true}
	if err := op.SiteCreate(site, ctx); err != nil {
		t.Fatalf("SiteCreate: %v", err)
	}
	account := &model.SiteAccount{
		SiteID:         site.ID,
		Name:           "s2-totp-acc",
		CredentialType: model.SiteCredentialTypeUsernamePassword,
		Username:       "alice@example.com",
		Password:       "{{SECRET_4s42vuiy}}",
		Enabled:        true,
	}
	if err := op.SiteAccountCreate(account, ctx); err != nil {
		t.Fatalf("SiteAccountCreate: %v", err)
	}

	_, err := SyncAccount(ctx, account.ID)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "2fa") {
		t.Fatalf("expected actionable 2FA error message, got %v", err)
	}
}

func TestSub2APILoginRejectsNonEmailUsernameClearly(t *testing.T) {
	ctx := setupProjectTestDB(t)
	var hitLogin atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/login" {
			hitLogin.Store(true)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0}`))
	}))
	defer server.Close()

	site := &model.Site{Name: "s2-email-site", Platform: model.SitePlatformSub2API, BaseURL: server.URL, Enabled: true}
	if err := op.SiteCreate(site, ctx); err != nil {
		t.Fatalf("SiteCreate: %v", err)
	}
	account := &model.SiteAccount{
		SiteID:         site.ID,
		Name:           "s2-email-acc",
		CredentialType: model.SiteCredentialTypeUsernamePassword,
		Username:       "not-an-email",
		Password:       "{{SECRET_d4i6ep7x}}",
		Enabled:        true,
	}
	if err := op.SiteAccountCreate(account, ctx); err != nil {
		t.Fatalf("SiteAccountCreate: %v", err)
	}

	_, err := SyncAccount(ctx, account.ID)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "email") {
		t.Fatalf("expected email-format validation error before calling upstream, got %v", err)
	}
	if hitLogin.Load() {
		t.Fatal(fmt.Errorf("must not call upstream /auth/login with invalid email"))
	}
}

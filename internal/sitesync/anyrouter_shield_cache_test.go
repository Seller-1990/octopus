package sitesync

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

func TestAnyRouterShieldCookiesCachedAndEvicted(t *testing.T) {
	var callCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := callCount.Add(1)
		cookie := r.Header.Get("Cookie")
		switch n {
		case 1:
			if strings.Contains(cookie, "acw_tc=") {
				t.Errorf("first request unexpectedly carried acw_tc: %q", cookie)
			}
			http.SetCookie(w, &http.Cookie{Name: "acw_tc", Value: "shield-token-1", Path: "/"})
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "private-session-cookie", Path: "/"})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true}`))
		case 2:
			if !strings.Contains(cookie, "acw_tc=shield-token-1") {
				t.Errorf("second request did not reuse cached shield cookie: %q", cookie)
			}
			if strings.Contains(cookie, "private-session-cookie") {
				t.Errorf("non-shield session cookie must not leak into shield cache: %q", cookie)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true}`))
		default:
			// 模拟盾拒绝：非 JSON 403，应触发缓存驱逐
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<html>shield rejected</html>`))
		}
	}))
	defer srv.Close()

	site := &model.Site{Name: "anyrouter-shield-test", BaseURL: srv.URL, Platform: model.SitePlatformAnyRouter}
	account := &model.SiteAccount{ProxyMode: model.ProxyUsageModeDirect}
	shieldKey := anyRouterShieldCacheKey(site, srv.URL, account)

	// 纯函数验证：不同代理配置与不同 host 必须隔离缓存 key（不发起网络请求）。
	p1, p2 := 11, 12
	kp1 := anyRouterShieldCacheKey(site, srv.URL, &model.SiteAccount{ProxyMode: model.ProxyUsageModePool, ProxyConfigID: &p1})
	kp2 := anyRouterShieldCacheKey(site, srv.URL, &model.SiteAccount{ProxyMode: model.ProxyUsageModePool, ProxyConfigID: &p2})
	if kp1 == kp2 || kp1 == shieldKey {
		t.Fatalf("shield cache key must differ by proxy config: direct=%s p1=%s p2=%s", shieldKey, kp1, kp2)
	}
	if otherHostKey := anyRouterShieldCacheKey(site, "https://other-host.example.com/api", account); otherHostKey == shieldKey {
		t.Fatalf("shield cache key must differ by host")
	}
	anyRouterShieldCookies.Delete(shieldKey)
	t.Cleanup(func() { anyRouterShieldCookies.Delete(shieldKey) })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, _, err := anyRouterRequestJSONWithCookies(ctx, site, http.MethodGet, srv.URL+"/api/test", nil, nil, account); err != nil {
		t.Fatalf("call 1: %v", err)
	}
	cached, ok := anyRouterShieldCookies.Load(shieldKey)
	if !ok {
		t.Fatalf("expected shield cookies cached after successful JSON response")
	}
	if got := cached.(map[string]string)["acw_tc"]; got != "shield-token-1" {
		t.Fatalf("cached acw_tc = %q, want shield-token-1", got)
	}

	if _, _, err := anyRouterRequestJSONWithCookies(ctx, site, http.MethodGet, srv.URL+"/api/test", nil, nil, account); err != nil {
		t.Fatalf("call 2: %v", err)
	}

	if _, _, err := anyRouterRequestJSONWithCookies(ctx, site, http.MethodGet, srv.URL+"/api/test", nil, nil, account); err == nil {
		t.Fatalf("call 3 expected 403 error")
	}
	if _, ok := anyRouterShieldCookies.Load(shieldKey); ok {
		t.Fatalf("shield cookie cache must be evicted when shield rejects request with non-JSON error")
	}
}

func TestAnyRouterRememberUserIDPersistsWithoutTouchingRevision(t *testing.T) {
	if dbpkg.GetDB() != nil {
		_ = dbpkg.Close()
	}
	ctx := context.Background()
	if err := dbpkg.InitDB("sqlite", t.TempDir()+"/anyrouter-userid.db", false); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer func() { _ = dbpkg.Close() }()

	site := model.Site{Name: "ar-userid-site", Platform: model.SitePlatformAnyRouter, BaseURL: "https://ar-userid.example.com", Enabled: true}
	if err := dbpkg.GetDB().Create(&site).Error; err != nil {
		t.Fatalf("create site: %v", err)
	}
	account := model.SiteAccount{
		SiteID: site.ID, Name: "ar-userid-account", CredentialType: model.SiteCredentialTypeAccessToken,
		AccessToken: "tok", Enabled: true, CredentialRevision: 9,
	}
	if err := dbpkg.GetDB().Create(&account).Error; err != nil {
		t.Fatalf("create account: %v", err)
	}
	anyRouterRememberUserID(ctx, &account, 4242)
	if account.PlatformUserID == nil || *account.PlatformUserID != 4242 {
		t.Fatalf("in-memory PlatformUserID not updated: %+v", account.PlatformUserID)
	}

	var reloaded model.SiteAccount
	if err := dbpkg.GetDB().First(&reloaded, account.ID).Error; err != nil {
		t.Fatalf("reload account: %v", err)
	}
	if reloaded.PlatformUserID == nil || *reloaded.PlatformUserID != 4242 {
		t.Fatalf("persisted PlatformUserID not saved: %+v", reloaded.PlatformUserID)
	}
	if reloaded.CredentialRevision != 9 {
		t.Fatalf("credential_revision changed from 9 to %d", reloaded.CredentialRevision)
	}
}

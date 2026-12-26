package sitesync

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/bestruirui/octopus/internal/apperror"
	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/utils/httputil"
)

const (
	AuthFailureClassUnauthorized = "401"
	AuthFailureClassRiskControl  = "403_cf"
	AuthFailureClassRateLimited  = "429"

	authQuarantineWindow       = 6 * time.Hour
	defaultRiskControlCooldown = 30 * time.Minute
	defaultRateLimitCooldown   = 60 * time.Second
	maxRateLimitCooldown       = 15 * time.Minute
	siteSyncAccountTimeout     = 2 * time.Minute
)

var (
	authQuarantineTTL      = authQuarantineWindow
	riskControlCooldownTTL = defaultRiskControlCooldown
)

type cooldownEntry struct {
	category    string
	reason      string
	expiresAt   time.Time
	nextRetryAt time.Time
	accountID   int
}

type cooldownKey struct {
	host  string
	proxy string
}

var siteCooldowns = struct {
	mu     sync.Mutex
	byKey  map[cooldownKey]cooldownEntry
	byAcct map[int]cooldownEntry
}{
	byKey:  make(map[cooldownKey]cooldownEntry),
	byAcct: make(map[int]cooldownEntry),
}

func siteHostKey(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" {
		return strings.ToLower(strings.TrimRight(trimmed, "/"))
	}
	return strings.ToLower(parsed.Host)
}

func siteCooldownProxyKey(siteRecord *model.Site, account *model.SiteAccount) string {
	proxyMode, proxyConfigID := resolveSiteAccountProxy(siteRecord, account)
	if proxyConfigID != nil && *proxyConfigID > 0 {
		return fmt.Sprintf("%s:%d", proxyMode, *proxyConfigID)
	}
	return string(proxyMode)
}

func siteCooldownKeyFor(siteRecord *model.Site, account *model.SiteAccount) cooldownKey {
	host := ""
	if siteRecord != nil {
		host = siteHostKey(siteRecord.BaseURL)
	}
	return cooldownKey{host: host, proxy: siteCooldownProxyKey(siteRecord, account)}
}

func sweepExpiredSiteCooldownsLocked(now time.Time) {
	for key, entry := range siteCooldowns.byKey {
		if !now.Before(entry.expiresAt) {
			delete(siteCooldowns.byKey, key)
		}
	}
	for accountID, entry := range siteCooldowns.byAcct {
		if !now.Before(entry.expiresAt) {
			delete(siteCooldowns.byAcct, accountID)
		}
	}
}

func recordSiteCooldown(siteRecord *model.Site, account *model.SiteAccount, category string, reason string, delay time.Duration) {
	if delay <= 0 || category == "" {
		return
	}
	now := time.Now()
	entry := cooldownEntry{
		category:    category,
		reason:      reason,
		expiresAt:   now.Add(delay),
		nextRetryAt: now.Add(delay),
	}
	if account != nil {
		entry.accountID = account.ID
	}
	siteCooldowns.mu.Lock()
	sweepExpiredSiteCooldownsLocked(now)
	siteCooldowns.byKey[siteCooldownKeyFor(siteRecord, account)] = entry
	if account != nil && account.ID > 0 {
		siteCooldowns.byAcct[account.ID] = entry
	}
	siteCooldowns.mu.Unlock()
}

func lookupSiteCooldown(siteRecord *model.Site, account *model.SiteAccount) (cooldownEntry, bool) {
	now := time.Now()
	siteCooldowns.mu.Lock()
	sweepExpiredSiteCooldownsLocked(now)
	defer siteCooldowns.mu.Unlock()
	if account != nil && account.ID > 0 {
		if entry, ok := siteCooldowns.byAcct[account.ID]; ok {
			return entry, true
		}
	}
	entry, ok := siteCooldowns.byKey[siteCooldownKeyFor(siteRecord, account)]
	return entry, ok
}

func clearSiteCooldown(siteRecord *model.Site, account *model.SiteAccount) {
	siteCooldowns.mu.Lock()
	defer siteCooldowns.mu.Unlock()
	if account != nil && account.ID > 0 {
		delete(siteCooldowns.byAcct, account.ID)
	}
	delete(siteCooldowns.byKey, siteCooldownKeyFor(siteRecord, account))
}

func isAccountAuthQuarantined(account *model.SiteAccount, now time.Time) bool {
	if account == nil || account.LastAuthFailureClass != AuthFailureClassUnauthorized {
		return false
	}
	if account.LastAuthFailureAt == nil {
		if account.LastSyncAt == nil {
			return true
		}
		return now.Sub(*account.LastSyncAt) < authQuarantineTTL
	}
	return now.Sub(*account.LastAuthFailureAt) < authQuarantineTTL
}

func quarantineReason(account *model.SiteAccount, now time.Time) string {
	if account == nil || account.LastAuthFailureAt == nil {
		return ""
	}
	return fmt.Sprintf("凭据失效隔离中（%s），%s 后可自动重试或更新凭据",
		account.LastAuthFailureClass, account.LastAuthFailureAt.Add(authQuarantineTTL).Sub(now).Round(time.Second))
}

type siteFailureClass struct {
	authClass string
	category  string
	reason    string
	cooldown  time.Duration
}

func classifySiteSyncFailure(err error, siteRecord *model.Site, account *model.SiteAccount) siteFailureClass {
	if err == nil {
		return siteFailureClass{}
	}
	if account != nil {
		if status := siteErrorStatusCode(err); status == http.StatusUnauthorized && !IsCloudflareProtectionError(err) {
			return siteFailureClass{
				authClass: AuthFailureClassUnauthorized,
				category:  "unauthorized",
				reason:    "上游返回 401，凭据已失效",
			}
		}
	}
	if status := siteErrorStatusCode(err); status == http.StatusUnauthorized && !IsCloudflareProtectionError(err) {
		return siteFailureClass{
			authClass: AuthFailureClassUnauthorized,
			category:  "unauthorized",
			reason:    "上游返回 401，凭据已失效",
		}
	}
	if IsCloudflareProtectionError(err) || siteBatchReason(err) == SiteBatchReasonCloudflareProtection {
		delay := CloudflareRetryAfter(err)
		if delay <= 0 {
			delay = siteErrorRetryAfter(err)
		}
		if delay <= 0 {
			delay = riskControlCooldownTTL
		}
		return siteFailureClass{
			authClass: AuthFailureClassRiskControl,
			category:  "risk_control",
			reason:    "触发风控或 Cloudflare 拦截，冷却期内暂停该出口请求",
			cooldown:  delay,
		}
	}
	if status := siteErrorStatusCode(err); status > 0 {
		switch status {
		case http.StatusUnauthorized:
			return siteFailureClass{
				authClass: AuthFailureClassUnauthorized,
				category:  "unauthorized",
				reason:    "上游返回 401，凭据已失效",
			}
		case http.StatusForbidden:
			return siteFailureClass{
				authClass: AuthFailureClassRiskControl,
				category:  "risk_control",
				reason:    "上游返回 403，疑似风控拦截",
				cooldown:  riskControlCooldownTTL,
			}
		case http.StatusTooManyRequests:
			return siteFailureClass{
				authClass: AuthFailureClassRateLimited,
				category:  "rate_limited",
				reason:    "上游返回 429，已按 Retry-After 冷却",
				cooldown:  rateLimitCooldown(err),
			}
		}
	}
	reason := siteBatchReason(err)
	switch reason {
	case SiteBatchReasonUnauthorized, SiteBatchReasonLoginFailed,
		SiteBatchReasonAccessTokenRequired, SiteBatchReasonDirectTokenRequired:
		return siteFailureClass{
			authClass: AuthFailureClassUnauthorized,
			category:  "unauthorized",
			reason:    "凭据不可用或登录失败",
		}
	case SiteBatchReasonTimeout, SiteBatchReasonContextDeadlineExceeded, SiteBatchReasonContextCanceled:
		return siteFailureClass{category: "network_timeout", reason: "上游请求超时或网络中断"}
	}
	return siteFailureClass{category: "upstream_error", reason: "上游返回异常"}
}

func rateLimitCooldown(err error) time.Duration {
	header := anyToString(apperror.Params(err)["retryAfterHeader"])
	delay := parseSiteRetryAfter(header)
	if delay <= 0 {
		delay = siteErrorRetryAfter(err)
	}
	if delay <= 0 {
		delay = defaultRateLimitCooldown
	}
	result := httputil.BoundRetryAfter(delay, maxRateLimitCooldown)
	return result
}

func anyToString(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

func recordSiteSyncFailureState(ctx context.Context, siteRecord *model.Site, account *model.SiteAccount, err error) {
	if err == nil || account == nil {
		return
	}
	class := classifySiteSyncFailure(err, siteRecord, account)
	if class.authClass != "" {
		now := time.Now()
		payload := map[string]any{
			"last_auth_failure_class": class.authClass,
			"last_auth_failure_at":    &now,
		}
		if db.GetDB() != nil {
			_ = db.GetDB().WithContext(ctx).Model(&model.SiteAccount{}).
				Where("id = ?", account.ID).Updates(payload).Error
		}
	}
	if class.cooldown > 0 {
		recordSiteCooldown(siteRecord, account, class.category, class.reason, class.cooldown)
	}
}

func clearSiteSyncFailureState(ctx context.Context, siteRecord *model.Site, account *model.SiteAccount) {
	if account == nil {
		return
	}
	if db.GetDB() != nil {
		_ = db.GetDB().WithContext(ctx).Model(&model.SiteAccount{}).
			Where("id = ?", account.ID).
			Updates(map[string]any{"last_auth_failure_class": "", "last_auth_failure_at": nil}).Error
	}
	clearSiteCooldown(siteRecord, account)
}

func startSiteModelFetchRound(ctx context.Context) (context.Context, func()) {
	return withModelFetchDeduper(ctx)
}

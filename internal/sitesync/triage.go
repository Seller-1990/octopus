package sitesync

import (
	"context"
	"sort"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
)

type TriageAccount struct {
	AccountID     int        `json:"account_id"`
	SiteID        int        `json:"site_id"`
	SiteName      string     `json:"site_name"`
	AccountName   string     `json:"account_name"`
	Class         string     `json:"class"`
	LastError     string     `json:"last_error"`
	LastFailureAt *time.Time `json:"last_failure_at"`
	NextRetryAt   *time.Time `json:"next_retry_at"`
}

type TriageGroup struct {
	Category        string          `json:"category"`
	SuggestedAction string          `json:"suggested_action"`
	Count           int             `json:"count"`
	Accounts        []TriageAccount `json:"accounts"`
}

type HealthTriageResponse struct {
	Groups           []TriageGroup `json:"groups"`
	TotalAffected    int           `json:"total_affected"`
	QuarantinedCount int           `json:"quarantined_count"`
	OmittedGroups    int           `json:"omitted_groups"`
}

type SyncStatusResponse struct {
	Running          bool                  `json:"running"`
	LastSyncAt       time.Time             `json:"last_sync_at"`
	LastCheckinAt    time.Time             `json:"last_checkin_at"`
	QuarantinedCount int                   `json:"quarantined_count"`
	LastBatch        *SiteBatchSummaryView `json:"last_batch"`
}

var triageActionByCategory = map[string]string{
	"unauthorized":    "reauth_or_retry",
	"risk_control":    "switch_proxy_or_cooldown",
	"rate_limited":    "respect_retry_after",
	"network_timeout": "retry_subset",
	"upstream_error":  "inspect_and_retry",
}

func triageCategoryForError(err error) string {
	if err == nil {
		return ""
	}
	class := classifySiteSyncFailure(err, nil, nil)
	if _, ok := triageActionByCategory[class.category]; ok {
		return class.category
	}
	return "upstream_error"
}

func triageCategoryForReason(reason SiteBatchReason) string {
	switch reason {
	case SiteBatchReasonUnauthorized, SiteBatchReasonLoginFailed,
		SiteBatchReasonAccessTokenRequired, SiteBatchReasonDirectTokenRequired:
		return "unauthorized"
	case SiteBatchReasonCloudflareProtection:
		return "risk_control"
	case SiteBatchReasonTimeout, SiteBatchReasonContextDeadlineExceeded, SiteBatchReasonContextCanceled:
		return "network_timeout"
	default:
		return "upstream_error"
	}
}

func TriageCategoryForError(err error) string {
	return triageCategoryForError(err)
}

func BuildHealthTriage(ctx context.Context) HealthTriageResponse {
	now := time.Now()
	result := HealthTriageResponse{Groups: []TriageGroup{}, OmittedGroups: 0}
	if db.GetDB() == nil {
		return result
	}
	sites, err := op.SiteList(ctx)
	if err != nil {
		return result
	}
	byCategory := make(map[string][]TriageAccount)
	for siteIndex := range sites {
		siteRecord := &sites[siteIndex]
		for accountIndex := range siteRecord.Accounts {
			account := &siteRecord.Accounts[accountIndex]
			triageAccount, category, ok := triageAccountFromState(siteRecord, account, now)
			if !ok {
				continue
			}
			if account.LastAuthFailureClass == AuthFailureClassUnauthorized && isAccountAuthQuarantined(account, now) {
				result.QuarantinedCount++
			}
			byCategory[category] = append(byCategory[category], triageAccount)
		}
	}

	order := []string{"unauthorized", "risk_control", "rate_limited", "network_timeout", "upstream_error"}
	for _, category := range order {
		accounts := byCategory[category]
		if len(accounts) == 0 {
			continue
		}
		sort.Slice(accounts, func(i, j int) bool { return accounts[i].AccountID < accounts[j].AccountID })
		result.Groups = append(result.Groups, TriageGroup{
			Category:        category,
			SuggestedAction: triageActionByCategory[category],
			Count:           len(accounts),
			Accounts:        accounts,
		})
		result.TotalAffected += len(accounts)
	}
	return result
}

func triageAccountFromState(siteRecord *model.Site, account *model.SiteAccount, now time.Time) (TriageAccount, string, bool) {
	category := ""
	class := ""
	lastError := ""
	var lastFailureAt *time.Time
	var nextRetryAt *time.Time

	if entry, ok := lookupSiteCooldown(siteRecord, account); ok {
		category = entry.category
		class = cooldownClassForCategory(entry.category)
		lastError = entry.reason
		timestamp := entry.nextRetryAt.Add(-cooldownDurationForCategory(entry.category))
		lastFailureAt = &timestamp
		nextRetryAt = &entry.nextRetryAt
	}
	if account.LastAuthFailureClass != "" {
		if category == "" || isAccountAuthQuarantined(account, now) {
			if account.LastAuthFailureClass == AuthFailureClassUnauthorized {
				category = "unauthorized"
				class = AuthFailureClassUnauthorized
			} else if account.LastAuthFailureClass == AuthFailureClassRiskControl && category == "" {
				category = "risk_control"
				class = AuthFailureClassRiskControl
			}
			lastFailureAt = account.LastAuthFailureAt
			if account.LastSyncMessage != "" {
				lastError = account.LastSyncMessage
			} else if lastError == "" {
				lastError = quarantineReason(account, now)
			}
			if category == "unauthorized" && isAccountAuthQuarantined(account, now) {
				base := now
				if account.LastAuthFailureAt != nil {
					base = *account.LastAuthFailureAt
				}
				retryAt := base.Add(authQuarantineTTL)
				nextRetryAt = &retryAt
			}
		}
	}
	if account.LastAuthFailureClass == AuthFailureClassUnauthorized && isAccountAuthQuarantined(account, now) && category != "unauthorized" {
		category = "unauthorized"
		class = AuthFailureClassUnauthorized
		lastFailureAt = account.LastAuthFailureAt
		if account.LastSyncMessage != "" {
			lastError = account.LastSyncMessage
		}
		base := now
		if account.LastAuthFailureAt != nil {
			base = *account.LastAuthFailureAt
		}
		retryAt := base.Add(authQuarantineTTL)
		nextRetryAt = &retryAt
	}
	if category == "" && account.LastSyncStatus == model.SiteExecutionStatusFailed {
		category = triageCategoryForReason(classifySiteBatchMessage(account.LastSyncMessage))
		class = "sync_failed"
		lastError = sanitizeSiteStatusText(account.LastSyncMessage)
		lastFailureAt = account.LastSyncAt
	}
	if category == "" {
		return TriageAccount{}, "", false
	}
	if _, ok := triageActionByCategory[category]; !ok {
		category = "upstream_error"
	}
	return TriageAccount{
		AccountID:     account.ID,
		SiteID:        siteRecord.ID,
		SiteName:      siteRecord.Name,
		AccountName:   account.Name,
		Class:         class,
		LastError:     lastError,
		LastFailureAt: lastFailureAt,
		NextRetryAt:   nextRetryAt,
	}, category, true
}

func cooldownClassForCategory(category string) string {
	switch category {
	case "risk_control":
		return AuthFailureClassRiskControl
	case "rate_limited":
		return AuthFailureClassRateLimited
	default:
		return ""
	}
}

func cooldownDurationForCategory(category string) time.Duration {
	switch category {
	case "risk_control":
		return riskControlCooldownTTL
	case "rate_limited":
		return defaultRateLimitCooldown
	default:
		return 0
	}
}

func BuildSyncStatus(running bool) SyncStatusResponse {
	status := SyncStatusResponse{
		Running:       running,
		LastSyncAt:    LastSyncAllTime(),
		LastCheckinAt: LastCheckinAllTime(),
		LastBatch:     LatestBatchSummary(SiteBatchPhaseSync),
	}
	if db.GetDB() != nil {
		var count int64
		_ = db.GetDB().Model(&model.SiteAccount{}).
			Where("last_auth_failure_class = ? AND last_auth_failure_at IS NOT NULL", AuthFailureClassUnauthorized).
			Count(&count).Error
		status.QuarantinedCount = int(count)
	}
	return status
}

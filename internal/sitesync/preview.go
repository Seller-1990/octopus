package sitesync

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
)

const (
	previewMaxAccounts = 50
	previewConcurrency = 4
	previewTimeout     = 60 * time.Second
)

type PreviewChangedGroup struct {
	GroupKey      string   `json:"group_key"`
	Name          string   `json:"name"`
	OldMultiplier *float64 `json:"old_multiplier"`
	NewMultiplier *float64 `json:"new_multiplier"`
}

type PreviewAccount struct {
	AccountID     int                   `json:"account_id"`
	SiteID        int                   `json:"site_id"`
	SiteName      string                `json:"site_name"`
	AccountName   string                `json:"account_name"`
	OK            bool                  `json:"ok"`
	Error         string                `json:"error"`
	Category      string                `json:"category"`
	AddedModels   []string              `json:"added_models"`
	RemovedModels []string              `json:"removed_models"`
	AddedGroups   []string              `json:"added_groups"`
	ChangedGroups []PreviewChangedGroup `json:"changed_groups"`
}

type PreviewTotals struct {
	AccountCount int `json:"account_count"`
	OKCount      int `json:"ok_count"`
	ErrorCount   int `json:"error_count"`
	Added        int `json:"added"`
	Removed      int `json:"removed"`
	Changed      int `json:"changed"`
}

type PreviewResponse struct {
	Accounts  []PreviewAccount `json:"accounts"`
	Totals    PreviewTotals    `json:"totals"`
	ScopeNote string           `json:"scope_note"`
}

func previewMultiplierEqual(left, right *float64) bool {
	if left == nil && right == nil {
		return true
	}
	if left == nil || right == nil {
		return false
	}
	return *left == *right
}

func previewDiffAccount(siteRecord *model.Site, account *model.SiteAccount, incomingGroups []model.SiteUserGroup, incomingModels []model.SiteModel) PreviewAccount {
	result := PreviewAccount{
		AccountID:     account.ID,
		SiteID:        siteRecord.ID,
		SiteName:      siteRecord.Name,
		AccountName:   account.Name,
		OK:            true,
		AddedModels:   []string{},
		RemovedModels: []string{},
		AddedGroups:   []string{},
		ChangedGroups: []PreviewChangedGroup{},
	}
	existingGroups := make(map[string]model.SiteUserGroup, len(account.UserGroups))
	for _, group := range account.UserGroups {
		existingGroups[model.NormalizeSiteGroupKey(group.GroupKey)] = group
	}
	incomingGroupMap := make(map[string]model.SiteUserGroup, len(incomingGroups))
	for _, group := range incomingGroups {
		key := model.NormalizeSiteGroupKey(group.GroupKey)
		incomingGroupMap[key] = group
		if _, ok := existingGroups[key]; !ok {
			result.AddedGroups = append(result.AddedGroups, key)
			continue
		}
		oldGroup := existingGroups[key]
		if !previewMultiplierEqual(oldGroup.Multiplier, group.Multiplier) {
			result.ChangedGroups = append(result.ChangedGroups, PreviewChangedGroup{
				GroupKey:      key,
				Name:          group.Name,
				OldMultiplier: oldGroup.Multiplier,
				NewMultiplier: group.Multiplier,
			})
		}
	}
	for key, group := range existingGroups {
		if _, ok := incomingGroupMap[key]; !ok {
			result.ChangedGroups = append(result.ChangedGroups, PreviewChangedGroup{
				GroupKey:      key,
				Name:          group.Name,
				OldMultiplier: group.Multiplier,
				NewMultiplier: nil,
			})
		}
	}
	sort.Strings(result.AddedGroups)
	sort.Slice(result.ChangedGroups, func(i, j int) bool {
		return result.ChangedGroups[i].GroupKey < result.ChangedGroups[j].GroupKey
	})

	existingModels := make(map[string]struct{}, len(account.Models))
	for _, item := range account.Models {
		existingModels[model.NormalizeSiteGroupKey(item.GroupKey)+"\x00"+item.ModelName] = struct{}{}
	}
	incomingModelsMap := make(map[string]struct{}, len(incomingModels))
	for _, item := range incomingModels {
		incomingModelsMap[model.NormalizeSiteGroupKey(item.GroupKey)+"\x00"+item.ModelName] = struct{}{}
		if _, ok := existingModels[model.NormalizeSiteGroupKey(item.GroupKey)+"\x00"+item.ModelName]; !ok {
			result.AddedModels = append(result.AddedModels, model.NormalizeSiteGroupKey(item.GroupKey)+"/"+item.ModelName)
		}
	}
	for key := range existingModels {
		if _, ok := incomingModelsMap[key]; !ok {
			result.RemovedModels = append(result.RemovedModels, key)
		}
	}
	sort.Strings(result.AddedModels)
	sort.Strings(result.RemovedModels)
	return result
}

func PreviewSiteSyncAccounts(ctx context.Context, accountIDs []int) PreviewResponse {
	response := PreviewResponse{
		Accounts:  []PreviewAccount{},
		ScopeNote: "dry-run: 仅比对上游分组与模型，不写数据库",
	}
	if db.GetDB() == nil {
		response.ScopeNote = "数据库未初始化"
		return response
	}
	scopeTruncated := false
	if len(accountIDs) == 0 {
		sites, err := op.SiteList(ctx)
		if err != nil {
			response.ScopeNote = "读取站点列表失败：" + sanitizeSiteStatusMessage(err)
			return response
		}
		for siteIndex := range sites {
			siteRecord := &sites[siteIndex]
			if !siteRecord.Enabled {
				continue
			}
			for accountIndex := range siteRecord.Accounts {
				account := &siteRecord.Accounts[accountIndex]
				if !account.Enabled || !account.AutoSync || isAccountAuthQuarantined(account, time.Now()) {
					continue
				}
				accountIDs = append(accountIDs, account.ID)
			}
		}
		if len(accountIDs) > previewMaxAccounts {
			accountIDs = accountIDs[:previewMaxAccounts]
			scopeTruncated = true
		}
		response.ScopeNote = "默认范围：未隔离且启用的前 50 个账号（dry-run，不写数据库）"
	} else {
		response.ScopeNote = "指定账号范围（dry-run，不写数据库）"
		if len(accountIDs) > previewMaxAccounts {
			accountIDs = accountIDs[:previewMaxAccounts]
			scopeTruncated = true
		}
	}
	if scopeTruncated {
		response.ScopeNote += "；已限制为前 50 个账号"
	}

	infos := SiteBatchAccountInfos(ctx, accountIDs)
	results := make([]PreviewAccount, len(infos))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range min(previewConcurrency, max(len(infos), 1)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range jobs {
				info := infos[index]
				results[index] = previewOneAccount(ctx, info)
			}
		}()
	}
	for index := range infos {
		jobs <- index
	}
	close(jobs)
	wg.Wait()

	for _, item := range results {
		response.Accounts = append(response.Accounts, item)
		response.Totals.AccountCount++
		if !item.OK {
			response.Totals.ErrorCount++
			continue
		}
		response.Totals.OKCount++
		response.Totals.Added += len(item.AddedModels) + len(item.AddedGroups)
		response.Totals.Removed += len(item.RemovedModels)
		response.Totals.Changed += len(item.ChangedGroups)
	}
	return response
}

func previewOneAccount(ctx context.Context, info SiteBatchAccountInfo) PreviewAccount {
	siteRecord, account, err := loadSiteAccount(ctx, info.AccountID)
	if err != nil {
		return PreviewAccount{AccountID: info.AccountID, SiteID: info.SiteID, SiteName: info.SiteName, AccountName: info.AccountName, Category: "upstream_error", Error: sanitizeSiteStatusMessage(err)}
	}
	roundCtx, endRound := startSiteModelFetchRound(ctx)
	defer endRound()
	snapshot, syncErr := syncAccountStateWithRecovery(roundCtx, siteRecord, account)
	if syncErr != nil && snapshot == nil {
		category := triageCategoryForError(syncErr)
		return PreviewAccount{AccountID: account.ID, SiteID: siteRecord.ID, SiteName: siteRecord.Name, AccountName: account.Name, Category: category, Error: sanitizeSiteStatusMessage(syncErr)}
	}
	if snapshot == nil {
		return PreviewAccount{AccountID: account.ID, SiteID: siteRecord.ID, SiteName: siteRecord.Name, AccountName: account.Name, Category: "upstream_error", Error: "站点快照为空"}
	}
	accountCopy := *account
	accountCopy.UserGroups = nil
	accountCopy.Models = nil
	if err := db.GetDB().WithContext(ctx).Omit("raw_payload").Where("site_account_id = ?", account.ID).Find(&accountCopy.UserGroups).Error; err != nil {
		return PreviewAccount{AccountID: account.ID, SiteID: siteRecord.ID, SiteName: siteRecord.Name, AccountName: account.Name, Category: "upstream_error", Error: sanitizeSiteStatusMessage(err)}
	}
	if err := db.GetDB().WithContext(ctx).Where("site_account_id = ?", account.ID).Find(&accountCopy.Models).Error; err != nil {
		return PreviewAccount{AccountID: account.ID, SiteID: siteRecord.ID, SiteName: siteRecord.Name, AccountName: account.Name, Category: "upstream_error", Error: sanitizeSiteStatusMessage(err)}
	}
	result := previewDiffAccount(siteRecord, &accountCopy, snapshot.groups, snapshot.models)
	if syncErr != nil {
		result.Category = triageCategoryForError(syncErr)
		result.Error = sanitizeSiteStatusMessage(syncErr)
	}
	return result
}

package sitesync

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/utils/log"
	"gorm.io/gorm"
)

var errSiteAccountCredentialRevisionChanged = errors.New("site account credentials changed during operation")

func loadSiteAccount(ctx context.Context, accountID int) (*model.Site, *model.SiteAccount, error) {
	account, err := op.SiteAccountGet(accountID, ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("site account not found")
	}
	siteRecord, err := op.SiteGet(account.SiteID, ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("site not found")
	}
	return siteRecord, account, nil
}

func listChannelBindingsByAccount(ctx context.Context, accountID int) ([]model.SiteChannelBinding, error) {
	var bindings []model.SiteChannelBinding
	if err := db.GetDB().WithContext(ctx).Where("site_account_id = ?", accountID).Order("id ASC").Find(&bindings).Error; err != nil {
		return nil, err
	}
	return bindings, nil
}

func deleteManagedChannelsByAccount(ctx context.Context, accountID int) error {
	bindings, err := listChannelBindingsByAccount(ctx, accountID)
	if err != nil {
		return err
	}
	for _, binding := range bindings {
		if err := op.ChannelDelManaged(binding.ChannelID, ctx); err != nil {
			if isMissingManagedChannelError(err) {
				log.Warnf("managed channel %d already missing; deleting stale site binding", binding.ChannelID)
				continue
			}
			return fmt.Errorf("failed to delete managed channel %d: %w", binding.ChannelID, err)
		}
	}
	if err := db.GetDB().WithContext(ctx).Where("site_account_id = ?", accountID).Delete(&model.SiteChannelBinding{}).Error; err != nil {
		return err
	}
	op.InvalidateSiteChannelBindingCache()
	return nil
}

func isMissingManagedChannelError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "channel not found")
}

func persistSyncSnapshot(ctx context.Context, accountID int, snapshot *syncSnapshot) error {
	if snapshot == nil {
		return newSnapshotNilError()
	}
	now := time.Now()
	writeRevision := snapshot.credentialRevision
	err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if snapshot.persistCredential {
			updated, err := persistSiteCredentialCAS(tx, accountID, writeRevision, snapshot.accessToken, snapshot.credentialIsCookie)
			if err != nil {
				return err
			}
			if !updated {
				return errSiteAccountCredentialRevisionChanged
			}
			writeRevision++
		}
		// F09：余额接口瞬时失败时（observed=false）不写余额列，保留上一份——
		// 0 值会让 relay 的余额预检跳过该账号投影的全部非免费渠道。
		updatePayload := map[string]any{
			"last_sync_at":      &now,
			"last_sync_status":  snapshot.status,
			"last_sync_message": sanitizeSiteStatusText(snapshot.message),
		}
		if snapshot.balanceObserved {
			updatePayload["balance"] = snapshot.balance
			updatePayload["balance_used"] = snapshot.balanceUsed
			updatePayload["today_income"] = snapshot.todayIncome
		}
		accountResult := tx.Model(&model.SiteAccount{}).
			Where("id = ? AND credential_revision = ?", accountID, writeRevision).
			Updates(updatePayload)
		if accountResult.Error != nil {
			return accountResult.Error
		}
		if accountResult.RowsAffected != 1 {
			return errSiteAccountCredentialRevisionChanged
		}

		var existingGroups []model.SiteUserGroup
		if err := tx.Omit("raw_payload").Where("site_account_id = ?", accountID).Find(&existingGroups).Error; err != nil {
			return err
		}
		existingGroupMap := make(map[string]model.SiteUserGroup, len(existingGroups))
		for _, group := range existingGroups {
			existingGroupMap[model.NormalizeSiteGroupKey(group.GroupKey)] = group
		}

		var existingTokens []model.SiteToken
		if err := tx.Where("site_account_id = ?", accountID).Order("id ASC").Find(&existingTokens).Error; err != nil {
			return err
		}

		var existingModels []model.SiteModel
		if err := tx.Where("site_account_id = ?", accountID).Find(&existingModels).Error; err != nil {
			return err
		}
		existingModelMap := make(map[string]model.SiteModel, len(existingModels))
		for _, item := range existingModels {
			key := model.NormalizeSiteGroupKey(item.GroupKey) + "\x00" + strings.TrimSpace(item.ModelName)
			existingModelMap[key] = item
		}

		groupResultMap := make(map[string]siteGroupSyncResult, len(snapshot.groupResults))
		for _, result := range snapshot.groupResults {
			key := model.NormalizeSiteGroupKey(result.GroupKey)
			if _, ok := groupResultMap[key]; !ok || result.Multiplier != nil {
				groupResultMap[key] = result
			}
		}
		for i := range snapshot.groups {
			snapshot.groups[i].SiteAccountID = accountID
			snapshot.groups[i].GroupKey = model.NormalizeSiteGroupKey(snapshot.groups[i].GroupKey)
			var existing *model.SiteUserGroup
			if item, ok := existingGroupMap[snapshot.groups[i].GroupKey]; ok {
				itemCopy := item
				existing = &itemCopy
				snapshot.groups[i].ProjectionDisabled = item.ProjectionDisabled
				if snapshot.groups[i].Multiplier == nil && item.Multiplier != nil {
					multiplier := *item.Multiplier
					snapshot.groups[i].Multiplier = &multiplier
					// 阶段 2 v2 X2：keep-block 保留数值（站点停发倍率），known 显式降 false
					// （修订 12 选 B：保留数值但按暂定放行；不覆盖同步解析路径已设的 known）
					if snapshot.groups[i].MultiplierKnown == nil {
						known := false
						snapshot.groups[i].MultiplierKnown = &known
					}
				}
				snapshot.groups[i].PolicyBlocked = item.PolicyBlocked
				snapshot.groups[i].PolicyBlockReason = item.PolicyBlockReason
				snapshot.groups[i].PolicyBlockedAt = item.PolicyBlockedAt
			}
			if result, ok := groupResultMap[snapshot.groups[i].GroupKey]; ok {
				applyPersistedGroupSyncState(&snapshot.groups[i], existing, result, now)
				if snapshot.groups[i].Multiplier == nil && result.Multiplier != nil {
					multiplier := *result.Multiplier
					snapshot.groups[i].Multiplier = &multiplier
					if snapshot.groups[i].MultiplierKnown == nil {
						snapshot.groups[i].MultiplierKnown = result.MultiplierKnown
					}
				}
			} else if existing != nil {
				copyPersistedGroupSyncState(&snapshot.groups[i], *existing)
			}
		}
		mergedTokens := mergePersistedSiteTokens(accountID, existingTokens, snapshot.tokens, now)
		incomingModels := preparePersistedSyncModels(accountID, snapshot.models, existingModelMap, now)
		finalModels := mergePersistedSiteModelsByGroup(existingModels, incomingModels, snapshot.groupResults)

		groupDiff := diffSiteGroups(existingGroupMap, snapshot.groups)
		modelDiff := diffSiteModels(existingModelMap, finalModels)
		if err := applySiteStorageDiff(tx, groupDiff); err != nil {
			return err
		}
		if err := tx.Where("site_account_id = ?", accountID).Delete(&model.SiteToken{}).Error; err != nil {
			return err
		}
		if len(mergedTokens) > 0 {
			if err := tx.Create(&mergedTokens).Error; err != nil {
				return err
			}
		}
		if err := applySiteStorageDiff(tx, modelDiff); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	snapshot.credentialRevision = writeRevision
	return nil
}

func shouldPersistSiteCredential(account *model.SiteAccount, credential string) bool {
	credential = strings.TrimSpace(credential)
	if account == nil || credential == "" {
		return false
	}
	if siteCredentialIsCookie(account, credential) {
		if account.SessionCookieEncrypted == "" {
			return true
		}
		stored, err := op.DecryptSecret(account.SessionCookieEncrypted)
		return err != nil || strings.TrimSpace(stored) != credential
	}
	return strings.TrimSpace(account.AccessToken) != credential || account.SessionCookieEncrypted != ""
}

func siteCredentialIsCookie(account *model.SiteAccount, credential string) bool {
	if account != nil {
		switch account.CredentialType {
		case model.SiteCredentialTypeCookie:
			return true
		case model.SiteCredentialTypeAccessToken, model.SiteCredentialTypeAPIKey:
			return account.SessionCookieEncrypted != "" && strings.TrimSpace(account.AccessToken) == ""
		}
	}
	return looksLikeCookieToken(credential)
}

func persistSiteCredentialCAS(tx *gorm.DB, accountID int, revision int64, credential string, cookieCredential bool) (bool, error) {
	credential = strings.TrimSpace(credential)
	if credential == "" {
		return true, nil
	}
	updates := map[string]any{
		"credential_revision": gorm.Expr("credential_revision + 1"),
	}
	if cookieCredential {
		encrypted, err := op.EncryptSecret(credential)
		if err != nil {
			return false, fmt.Errorf("encrypt site session cookie: %w", err)
		}
		updates["access_token"] = ""
		updates["session_cookie_encrypted"] = encrypted
	} else {
		updates["access_token"] = credential
		updates["session_cookie_encrypted"] = ""
	}
	result := tx.Model(&model.SiteAccount{}).
		Where("id = ? AND credential_revision = ?", accountID, revision).
		Updates(updates)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

func preparePersistedSyncModels(accountID int, incoming []model.SiteModel, existingModelMap map[string]model.SiteModel, now time.Time) []model.SiteModel {
	prepared := make([]model.SiteModel, 0, len(incoming))
	for i := range incoming {
		item := incoming[i]
		item.SiteAccountID = accountID
		item.GroupKey = model.NormalizeSiteGroupKey(item.GroupKey)
		key := item.GroupKey + "\x00" + strings.TrimSpace(item.ModelName)
		if existing, ok := existingModelMap[key]; ok {
			item.ID = existing.ID
			item.Disabled = existing.Disabled
			applyPersistedRouteState(&item, &existing, now)
		} else {
			applyPersistedRouteState(&item, nil, now)
		}
		prepared = append(prepared, item)
	}
	return compactPersistedSiteModels(prepared)
}

func copyPersistedGroupSyncState(group *model.SiteUserGroup, existing model.SiteUserGroup) {
	group.ProjectionSuspended = existing.ProjectionSuspended
	group.ProjectionSuspendReason = existing.ProjectionSuspendReason
	group.ProjectionSuspendedAt = existing.ProjectionSuspendedAt
	group.PolicyBlocked = existing.PolicyBlocked
	group.PolicyBlockReason = existing.PolicyBlockReason
	group.PolicyBlockedAt = existing.PolicyBlockedAt
	group.ModelSyncStatus = existing.ModelSyncStatus
	group.ModelSyncMessage = existing.ModelSyncMessage
	group.ModelSyncAuthoritative = existing.ModelSyncAuthoritative
	group.ModelSyncModelCount = existing.ModelSyncModelCount
	group.LastModelSyncAt = existing.LastModelSyncAt
	group.LastModelSyncSuccessAt = existing.LastModelSyncSuccessAt
	group.ModelSyncFailureCount = existing.ModelSyncFailureCount
}

func applyPersistedGroupSyncState(group *model.SiteUserGroup, existing *model.SiteUserGroup, result siteGroupSyncResult, now time.Time) {
	if existing != nil {
		group.ModelSyncFailureCount = existing.ModelSyncFailureCount
		group.LastModelSyncSuccessAt = existing.LastModelSyncSuccessAt
		group.PolicyBlocked = existing.PolicyBlocked
		group.PolicyBlockReason = existing.PolicyBlockReason
		group.PolicyBlockedAt = existing.PolicyBlockedAt
	}
	group.ModelSyncStatus = modelSiteGroupSyncStatus(result.Status)
	group.ModelSyncMessage = sanitizeSiteStatusText(result.Message)
	group.ModelSyncAuthoritative = result.Authoritative
	group.ModelSyncModelCount = result.ModelCount
	group.LastModelSyncAt = &now

	switch result.Status {
	case siteGroupSyncStatusSynced:
		group.ProjectionSuspended = false
		group.ProjectionSuspendReason = ""
		group.ProjectionSuspendedAt = nil
		group.LastModelSyncSuccessAt = &now
		group.ModelSyncFailureCount = 0
	case siteGroupSyncStatusEmpty:
		group.ProjectionSuspended = true
		group.ProjectionSuspendReason = firstNonEmptyString(group.ModelSyncMessage, "上游当前无可用模型，已暂停投影")
		group.ProjectionSuspendedAt = &now
		group.ModelSyncFailureCount = 0
	case siteGroupSyncStatusRemoved:
		group.ProjectionSuspended = false
		group.ProjectionSuspendReason = ""
		group.ProjectionSuspendedAt = nil
		group.ModelSyncFailureCount = 0
	case siteGroupSyncStatusMissingKey:
		group.ProjectionSuspended = true
		group.ProjectionSuspendReason = firstNonEmptyString(group.ModelSyncMessage, "该分组没有可用 Key，已暂停投影")
		group.ProjectionSuspendedAt = &now
		group.ModelSyncFailureCount++
	case siteGroupSyncStatusFailed, siteGroupSyncStatusUnresolved:
		group.ProjectionSuspended = false
		group.ProjectionSuspendReason = ""
		group.ProjectionSuspendedAt = nil
		group.ModelSyncFailureCount++
	default:
		if existing != nil {
			group.ProjectionSuspended = existing.ProjectionSuspended
			group.ProjectionSuspendReason = existing.ProjectionSuspendReason
			group.ProjectionSuspendedAt = existing.ProjectionSuspendedAt
		}
	}
}

func modelSiteGroupSyncStatus(status siteGroupSyncStatus) model.SiteGroupModelSyncStatus {
	switch status {
	case siteGroupSyncStatusSynced:
		return model.SiteGroupModelSyncStatusSynced
	case siteGroupSyncStatusEmpty:
		return model.SiteGroupModelSyncStatusEmpty
	case siteGroupSyncStatusFailed:
		return model.SiteGroupModelSyncStatusFailed
	case siteGroupSyncStatusUnresolved:
		return model.SiteGroupModelSyncStatusUnresolved
	case siteGroupSyncStatusMissingKey:
		return model.SiteGroupModelSyncStatusMissingKey
	case siteGroupSyncStatusRemoved:
		return model.SiteGroupModelSyncStatusRemoved
	default:
		return model.SiteGroupModelSyncStatusIdle
	}
}

func mergePersistedSiteModelsByGroup(existing []model.SiteModel, incoming []model.SiteModel, results []siteGroupSyncResult) []model.SiteModel {
	replaceGroups := make(map[string]struct{})
	for _, result := range results {
		switch result.Status {
		case siteGroupSyncStatusSynced, siteGroupSyncStatusEmpty, siteGroupSyncStatusRemoved:
			replaceGroups[model.NormalizeSiteGroupKey(result.GroupKey)] = struct{}{}
		}
	}

	merged := make([]model.SiteModel, 0, len(existing)+len(incoming))
	for _, item := range existing {
		groupKey := model.NormalizeSiteGroupKey(item.GroupKey)
		if _, ok := replaceGroups[groupKey]; ok {
			continue
		}
		item.GroupKey = groupKey
		item.ModelName = strings.TrimSpace(item.ModelName)
		if item.ModelName == "" {
			continue
		}
		merged = append(merged, item)
	}
	merged = append(merged, incoming...)
	return compactPersistedSiteModels(merged)
}

func mergePersistedSiteTokens(accountID int, existingTokens []model.SiteToken, incomingTokens []model.SiteToken, now time.Time) []model.SiteToken {
	preparedExisting := make([]model.SiteToken, 0, len(existingTokens))
	for _, token := range existingTokens {
		token.SiteAccountID = accountID
		token.GroupKey = model.NormalizeSiteGroupKey(token.GroupKey)
		token.GroupName = model.NormalizeSiteGroupName(token.GroupKey, token.GroupName)
		token.Token = strings.TrimSpace(token.Token)
		token.ValueStatus = model.NormalizeSiteTokenValueStatus(token.ValueStatus, token.Token)
		if token.ValueStatus == model.SiteTokenValueStatusMaskedPending {
			token.Enabled = false
			token.IsDefault = false
		}
		preparedExisting = append(preparedExisting, token)
	}

	readyCandidates := make([]model.SiteToken, 0)
	for _, token := range preparedExisting {
		if !model.IsReadySiteToken(token) || model.IsMaskedSiteTokenValue(token.Token) {
			continue
		}
		readyCandidates = append(readyCandidates, token)
	}

	result := make([]model.SiteToken, 0, len(incomingTokens)+len(preparedExisting))
	usedExistingIDs := make(map[int]struct{}, len(preparedExisting))

	for _, incoming := range incomingTokens {
		incoming.SiteAccountID = accountID
		incoming.GroupKey = model.NormalizeSiteGroupKey(incoming.GroupKey)
		incoming.GroupName = model.NormalizeSiteGroupName(incoming.GroupKey, incoming.GroupName)
		incoming.Token = strings.TrimSpace(incoming.Token)
		incoming.LastSyncAt = &now

		var merged model.SiteToken
		if model.IsMaskedSiteTokenValue(incoming.Token) {
			merged = mergeMaskedIncomingSiteToken(incoming, preparedExisting, readyCandidates, usedExistingIDs)
		} else {
			merged = mergeReadyIncomingSiteToken(incoming, preparedExisting, usedExistingIDs)
		}
		merged.SiteAccountID = accountID
		merged.LastSyncAt = &now
		merged.ValueStatus = model.NormalizeSiteTokenValueStatus(merged.ValueStatus, merged.Token)
		if merged.ValueStatus == model.SiteTokenValueStatusMaskedPending {
			merged.Enabled = false
			merged.IsDefault = false
		}
		result = append(result, merged)
	}

	for _, existing := range preparedExisting {
		if existing.ID != 0 {
			if _, used := usedExistingIDs[existing.ID]; used {
				continue
			}
		}
		if strings.TrimSpace(existing.Source) != "manual" {
			continue
		}
		existing.LastSyncAt = &now
		result = append(result, existing)
	}

	sort.SliceStable(result, func(i, j int) bool {
		if result[i].GroupKey == result[j].GroupKey {
			if result[i].Name == result[j].Name {
				return result[i].ID < result[j].ID
			}
			return result[i].Name < result[j].Name
		}
		return result[i].GroupKey < result[j].GroupKey
	})

	for i := range result {
		result[i].ID = 0
	}

	return result
}

func mergeReadyIncomingSiteToken(incoming model.SiteToken, existingTokens []model.SiteToken, usedExistingIDs map[int]struct{}) model.SiteToken {
	incoming.ValueStatus = model.SiteTokenValueStatusReady
	for _, existing := range existingTokens {
		if existing.ID != 0 {
			if _, used := usedExistingIDs[existing.ID]; used {
				continue
			}
		}
		if !sameComparableSiteTokenValue(existing.Token, incoming.Token) {
			continue
		}
		if model.NormalizeSiteGroupKey(existing.GroupKey) != incoming.GroupKey {
			continue
		}
		incoming.ID = existing.ID
		incomingsToken := strings.TrimSpace(incoming.Token)
		existingToken := strings.TrimSpace(existing.Token)
		if existingToken != "" && existingToken != incomingsToken {
			incoming.Token = existingToken
		}
		incoming.Enabled = existing.Enabled
		if existing.ID != 0 {
			usedExistingIDs[existing.ID] = struct{}{}
		}
		return incoming
	}
	for _, existing := range existingTokens {
		if existing.ID != 0 {
			if _, used := usedExistingIDs[existing.ID]; used {
				continue
			}
		}
		if strings.TrimSpace(existing.Source) == "manual" {
			continue
		}
		if normalizeSiteTokenName(existing.Name) != normalizeSiteTokenName(incoming.Name) {
			continue
		}
		if model.NormalizeSiteGroupKey(existing.GroupKey) != incoming.GroupKey {
			continue
		}
		incoming.ID = existing.ID
		incoming.Enabled = existing.Enabled
		if existing.ID != 0 {
			usedExistingIDs[existing.ID] = struct{}{}
		}
		return incoming
	}
	return incoming
}

func mergeMaskedIncomingSiteToken(incoming model.SiteToken, existingTokens []model.SiteToken, readyCandidates []model.SiteToken, usedExistingIDs map[int]struct{}) model.SiteToken {
	incoming.ValueStatus = model.SiteTokenValueStatusMaskedPending

	for _, existing := range existingTokens {
		if existing.ID != 0 {
			if _, used := usedExistingIDs[existing.ID]; used {
				continue
			}
		}
		if normalizeSiteTokenName(existing.Name) != normalizeSiteTokenName(incoming.Name) {
			continue
		}
		if model.NormalizeSiteGroupKey(existing.GroupKey) != incoming.GroupKey {
			continue
		}
		if model.IsReadySiteToken(existing) && !model.IsMaskedSiteTokenValue(existing.Token) && siteMaskedTokenMatches(existing.Token, incoming.Token) {
			incoming.ID = existing.ID
			incoming.Token = existing.Token
			incoming.ValueStatus = model.SiteTokenValueStatusReady
			incoming.Enabled = existing.Enabled
			usedExistingIDs[existing.ID] = struct{}{}
			return incoming
		}
	}

	matches := make([]model.SiteToken, 0, 2)
	for _, existing := range readyCandidates {
		if existing.ID != 0 {
			if _, used := usedExistingIDs[existing.ID]; used {
				continue
			}
		}
		if model.NormalizeSiteGroupKey(existing.GroupKey) != incoming.GroupKey {
			continue
		}
		if normalizeSiteTokenName(incoming.Name) != "" && normalizeSiteTokenName(existing.Name) != normalizeSiteTokenName(incoming.Name) {
			continue
		}
		if !siteMaskedTokenMatches(existing.Token, incoming.Token) {
			continue
		}
		matches = append(matches, existing)
		if len(matches) > 1 {
			break
		}
	}
	if len(matches) == 1 {
		incoming.ID = matches[0].ID
		incoming.Token = matches[0].Token
		incoming.ValueStatus = model.SiteTokenValueStatusReady
		incoming.Enabled = matches[0].Enabled
		usedExistingIDs[matches[0].ID] = struct{}{}
		return incoming
	}

	for _, existing := range existingTokens {
		if existing.ID != 0 {
			if _, used := usedExistingIDs[existing.ID]; used {
				continue
			}
		}
		if normalizeSiteTokenName(existing.Name) != normalizeSiteTokenName(incoming.Name) {
			continue
		}
		if model.NormalizeSiteGroupKey(existing.GroupKey) != incoming.GroupKey {
			continue
		}
		if model.IsReadySiteToken(existing) && !model.IsMaskedSiteTokenValue(existing.Token) {
			log.Warnf("site token demoted to masked_pending due to mask mismatch (account=%d, group=%s, token_id=%d)", existing.SiteAccountID, existing.GroupKey, existing.ID)
			incoming.ID = existing.ID
			incoming.Enabled = false
			incoming.IsDefault = false
			if existing.ID != 0 {
				usedExistingIDs[existing.ID] = struct{}{}
			}
			return incoming
		}
		incoming.ID = existing.ID
		incomingsToken := strings.TrimSpace(incoming.Token)
		existingToken := strings.TrimSpace(existing.Token)
		if existingToken != "" && existingToken != incomingsToken {
			incoming.Token = existingToken
		}
		incoming.Enabled = false
		incoming.IsDefault = false
		if existing.ID != 0 {
			usedExistingIDs[existing.ID] = struct{}{}
		}
		return incoming
	}

	incoming.Enabled = false
	incoming.IsDefault = false
	return incoming
}

func normalizeSiteTokenName(name string) string {
	return strings.TrimSpace(name)
}

func siteMaskedTokenMatches(fullToken string, maskedToken string) bool {
	return model.SiteMaskedTokenMatches(fullToken, maskedToken)
}

func sameComparableSiteTokenValue(left string, right string) bool {
	normalizedLeft := model.NormalizeComparableSiteTokenValue(left)
	normalizedRight := model.NormalizeComparableSiteTokenValue(right)
	if normalizedLeft == "" || normalizedRight == "" {
		return false
	}
	return normalizedLeft == normalizedRight
}

func compactPersistedSiteModels(items []model.SiteModel) []model.SiteModel {
	if len(items) <= 1 {
		return items
	}
	seen := make(map[string]int, len(items))
	result := make([]model.SiteModel, 0, len(items))
	for _, item := range items {
		groupKey := model.NormalizeSiteGroupKey(item.GroupKey)
		modelName := strings.TrimSpace(item.ModelName)
		if modelName == "" {
			continue
		}
		item.GroupKey = groupKey
		item.ModelName = modelName
		key := groupKey + "\x00" + modelName
		if index, ok := seen[key]; ok {
			// Keep the row with stronger persisted state if duplicates slip through.
			if result[index].ManualOverride || result[index].RouteSource == model.SiteModelRouteSourceRuntimeLearned {
				continue
			}
			if item.ManualOverride || item.RouteSource == model.SiteModelRouteSourceRuntimeLearned {
				result[index] = item
			}
			continue
		}
		seen[key] = len(result)
		result = append(result, item)
	}
	return result
}

func inferSiteModelRouteType(item model.SiteModel) model.SiteModelRouteType {
	return model.InferSiteModelRouteType(item.ModelName)
}

func markRouteMetadataGuessed(rawPayload string, routeType model.SiteModelRouteType) string {
	metadata, ok := model.ParseSiteModelRouteMetadata(rawPayload)
	if !ok {
		metadata = &model.SiteModelRouteMetadata{}
	}
	metadata.RouteType = routeType
	metadata.RouteSupported = true
	metadata.RouteGuessed = true
	return metadata.Marshal()
}

func applyPersistedRouteState(item *model.SiteModel, existing *model.SiteModel, now time.Time) {
	if item == nil {
		return
	}

	if existing != nil && (existing.ManualOverride || existing.RouteSource == model.SiteModelRouteSourceRuntimeLearned) {
		item.RouteType = model.NormalizeSiteModelRouteType(existing.RouteType)
		item.RouteSource = model.NormalizeSiteModelRouteSource(existing.RouteSource, existing.ManualOverride)
		item.ManualOverride = existing.ManualOverride
		item.RouteRawPayload = existing.RouteRawPayload
		item.RouteUpdatedAt = existing.RouteUpdatedAt
		return
	}

	if routeType, routeRawPayload, explicit := resolveExplicitSyncRoute(item, existing); explicit {
		if !model.IsProjectedSiteModelRouteType(routeType) {
			// 最后一步：历史遗留的未识别路由按模型名称猜测，避免模型停留在待人工指定状态。
			routeType = model.InferSiteModelRouteType(item.ModelName)
			routeRawPayload = markRouteMetadataGuessed(routeRawPayload, routeType)
		}
		item.RouteType = routeType
		item.RouteSource = model.SiteModelRouteSourceSyncInferred
		item.ManualOverride = false
		item.RouteRawPayload = routeRawPayload
		if existing != nil &&
			model.NormalizeSiteModelRouteType(existing.RouteType) == routeType &&
			strings.TrimSpace(existing.RouteRawPayload) == strings.TrimSpace(routeRawPayload) &&
			!existing.ManualOverride &&
			existing.RouteSource == model.SiteModelRouteSourceSyncInferred {
			item.RouteUpdatedAt = existing.RouteUpdatedAt
			return
		}
		item.RouteUpdatedAt = &now
		return
	}

	item.RouteType = inferSiteModelRouteType(*item)
	item.RouteSource = model.SiteModelRouteSourceSyncInferred
	item.ManualOverride = false
	item.RouteRawPayload = ""
	if existing != nil &&
		model.NormalizeSiteModelRouteType(existing.RouteType) == item.RouteType &&
		strings.TrimSpace(existing.RouteRawPayload) == "" &&
		!existing.ManualOverride &&
		existing.RouteSource == model.SiteModelRouteSourceSyncInferred {
		item.RouteUpdatedAt = existing.RouteUpdatedAt
		return
	}
	item.RouteUpdatedAt = &now
}

func resolveExplicitSyncRoute(item *model.SiteModel, existing *model.SiteModel) (model.SiteModelRouteType, string, bool) {
	if item != nil {
		if metadata, ok := model.ParseSiteModelRouteMetadata(item.RouteRawPayload); ok {
			return metadata.RouteType, item.RouteRawPayload, true
		}
		if strings.TrimSpace(string(item.RouteType)) != "" {
			routeType := model.NormalizeSiteModelRouteType(item.RouteType)
			return routeType, strings.TrimSpace(item.RouteRawPayload), true
		}
	}
	if existing != nil {
		if metadata, ok := model.ParseSiteModelRouteMetadata(existing.RouteRawPayload); ok {
			return metadata.RouteType, existing.RouteRawPayload, true
		}
	}
	return "", "", false
}

func updateAccountSyncState(ctx context.Context, accountID int, credentialRevision int64, status model.SiteExecutionStatus, message string) error {
	now := time.Now()
	updatePayload := map[string]any{
		"last_sync_at":      &now,
		"last_sync_status":  status,
		"last_sync_message": sanitizeSiteStatusText(message),
	}
	result := db.GetDB().WithContext(ctx).Model(&model.SiteAccount{}).
		Where("id = ? AND credential_revision = ?", accountID, credentialRevision).
		Updates(updatePayload)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errSiteAccountCredentialRevisionChanged
	}
	return nil
}

func updateAccountCheckinState(ctx context.Context, account *model.SiteAccount, status model.SiteExecutionStatus, message string, success bool, accessToken string) error {
	if account == nil {
		return fmt.Errorf("site account is nil")
	}
	now := time.Now()
	updatePayload := map[string]any{
		"last_checkin_at":      &now,
		"last_checkin_status":  status,
		"last_checkin_message": sanitizeSiteStatusText(message),
	}
	account.LastCheckinAt = &now
	account.LastCheckinStatus = status
	if success {
		account.CheckinFailStreak = 0
		updatePayload["checkin_fail_streak"] = 0
		nextAt := buildNextRandomCheckinAt(account, now)
		account.NextAutoCheckinAt = nextAt
		updatePayload["next_auto_checkin_at"] = nextAt
	} else if status == model.SiteExecutionStatusSkipped {
		// 平台不支持签到（skipped）：中性结果——不累计连续失败、不推进退避。
	} else {
		// 失败一律递增连续失败计数：随机账号用它计算退避；固定间隔账号
		// 的重试节奏由调度决定，但同步补签门禁同样依赖该计数封顶重试。
		account.CheckinFailStreak++
		updatePayload["checkin_fail_streak"] = account.CheckinFailStreak
		if !account.Enabled || !account.AutoCheckin || !account.RandomCheckin {
			account.NextAutoCheckinAt = nil
			updatePayload["next_auto_checkin_at"] = nil
		} else {
			nextAt := buildNextRandomCheckinAt(account, now)
			account.NextAutoCheckinAt = nextAt
			updatePayload["next_auto_checkin_at"] = nextAt
		}
	}
	return db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		writeRevision := account.CredentialRevision
		if shouldPersistSiteCredential(account, accessToken) {
			updated, err := persistSiteCredentialCAS(
				tx,
				account.ID,
				writeRevision,
				accessToken,
				siteCredentialIsCookie(account, accessToken),
			)
			if err != nil {
				return err
			}
			if !updated {
				return errSiteAccountCredentialRevisionChanged
			}
			writeRevision++
		}
		// 当日成功保护并入写谓词（对抗复审 P1）：迟到的失败结果不得把当日
		// success 覆写回 failed。守卫必须存在于 UPDATE 的 WHERE 里——仅靠
		// 事务内先 SELECT 再 UPDATE，在 MySQL/PostgreSQL 下并发提交的
		// success 会落在两步之间（SELECT 读不到），TOCTOU 重新打开。
		query := tx.Model(&model.SiteAccount{}).
			Where("id = ? AND credential_revision = ?", account.ID, writeRevision)
		if status != model.SiteExecutionStatusSuccess {
			startOfToday := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
			query = query.Where(
				"(last_checkin_status IS NULL OR last_checkin_status <> ?) OR last_checkin_at IS NULL OR last_checkin_at < ?",
				model.SiteExecutionStatusSuccess,
				startOfToday,
			)
		}
		result := query.Updates(updatePayload)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			// 区分凭据 revision 并发变更与当日成功保护命中：前者是真实冲突，
			// 后者保持当日成功现状、静默返回。
			var current model.SiteAccount
			if err := tx.Select("last_checkin_at", "last_checkin_status").
				Where("id = ?", account.ID).First(&current).Error; err == nil &&
				current.LastCheckinStatus == model.SiteExecutionStatusSuccess &&
				current.LastCheckinAt != nil && !current.LastCheckinAt.IsZero() &&
				isSameLocalDay(*current.LastCheckinAt, now) {
				return nil
			}
			return errSiteAccountCredentialRevisionChanged
		}
		return nil
	})
}

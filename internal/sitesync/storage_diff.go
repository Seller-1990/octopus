package sitesync

import (
	"sort"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const siteStorageBatchSize = 200

type siteStorageDiff struct {
	insertGroups []model.SiteUserGroup
	updateGroups []model.SiteUserGroup
	deleteGroups []int
	insertModels []model.SiteModel
	updateModels []model.SiteModel
	deleteModels []int
}

func diffSiteGroups(existing map[string]model.SiteUserGroup, incoming []model.SiteUserGroup) siteStorageDiff {
	var diff siteStorageDiff
	seen := make(map[string]struct{}, len(incoming))
	for _, group := range incoming {
		key := model.NormalizeSiteGroupKey(group.GroupKey)
		seen[key] = struct{}{}
		old, ok := existing[key]
		if !ok {
			group.GroupKey = key
			diff.insertGroups = append(diff.insertGroups, group)
			continue
		}
		group.ID = old.ID
		group.SiteAccountID = old.SiteAccountID
		group.GroupKey = key
		if !equalSiteUserGroup(old, group) {
			diff.updateGroups = append(diff.updateGroups, group)
		}
	}
	for key, old := range existing {
		if _, ok := seen[key]; !ok && old.ID > 0 {
			diff.deleteGroups = append(diff.deleteGroups, old.ID)
		}
	}
	sortInts(diff.deleteGroups)
	return diff
}

func diffSiteModels(existing map[string]model.SiteModel, incoming []model.SiteModel) siteStorageDiff {
	var diff siteStorageDiff
	seen := make(map[string]struct{}, len(incoming))
	for _, item := range incoming {
		key := model.NormalizeSiteGroupKey(item.GroupKey) + "\x00" + item.ModelName
		seen[key] = struct{}{}
		old, ok := existing[key]
		if !ok {
			item.GroupKey = model.NormalizeSiteGroupKey(item.GroupKey)
			diff.insertModels = append(diff.insertModels, item)
			continue
		}
		item.ID = old.ID
		item.SiteAccountID = old.SiteAccountID
		item.GroupKey = model.NormalizeSiteGroupKey(item.GroupKey)
		if !equalSiteModel(old, item) {
			diff.updateModels = append(diff.updateModels, item)
		}
	}
	for key, old := range existing {
		if _, ok := seen[key]; !ok && old.ID > 0 {
			diff.deleteModels = append(diff.deleteModels, old.ID)
		}
	}
	sortInts(diff.deleteModels)
	return diff
}

func equalSiteUserGroup(left, right model.SiteUserGroup) bool {
	return left.SiteAccountID == right.SiteAccountID &&
		left.GroupKey == right.GroupKey &&
		left.Name == right.Name &&
		equalFloatPtr(left.Multiplier, right.Multiplier) &&
		equalBoolPtr(left.MultiplierKnown, right.MultiplierKnown) &&
		left.ProjectionDisabled == right.ProjectionDisabled &&
		left.ProjectionSuspended == right.ProjectionSuspended &&
		left.ProjectionSuspendReason == right.ProjectionSuspendReason &&
		equalTimePtr(left.ProjectionSuspendedAt, right.ProjectionSuspendedAt) &&
		left.PolicyBlocked == right.PolicyBlocked &&
		left.PolicyBlockReason == right.PolicyBlockReason &&
		equalTimePtr(left.PolicyBlockedAt, right.PolicyBlockedAt) &&
		left.ModelSyncStatus == right.ModelSyncStatus &&
		left.ModelSyncMessage == right.ModelSyncMessage &&
		left.ModelSyncAuthoritative == right.ModelSyncAuthoritative &&
		left.ModelSyncModelCount == right.ModelSyncModelCount &&
		equalTimePtr(left.LastModelSyncAt, right.LastModelSyncAt) &&
		equalTimePtr(left.LastModelSyncSuccessAt, right.LastModelSyncSuccessAt) &&
		left.ModelSyncFailureCount == right.ModelSyncFailureCount
}

func equalSiteModel(left, right model.SiteModel) bool {
	return left.SiteAccountID == right.SiteAccountID &&
		left.GroupKey == right.GroupKey &&
		left.ModelName == right.ModelName &&
		left.Source == right.Source &&
		left.RouteType == right.RouteType &&
		left.RouteSource == right.RouteSource &&
		left.ManualOverride == right.ManualOverride &&
		left.RouteRawPayload == right.RouteRawPayload &&
		equalTimePtr(left.RouteUpdatedAt, right.RouteUpdatedAt) &&
		left.Disabled == right.Disabled
}

func equalFloatPtr(left, right *float64) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}

func equalBoolPtr(left, right *bool) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}

func equalTimePtr(left, right *time.Time) bool {
	if left == nil || right == nil {
		return left == right
	}
	return left.Equal(*right)
}

func sortInts(values []int) {
	sort.Ints(values)
}

func applySiteStorageDiff(tx *gorm.DB, diff siteStorageDiff) error {
	if err := applySiteGroupDiff(tx, diff); err != nil {
		return err
	}
	return applySiteModelDiff(tx, diff)
}

func applySiteGroupDiff(tx *gorm.DB, diff siteStorageDiff) error {
	if len(diff.deleteGroups) > 0 {
		for start := 0; start < len(diff.deleteGroups); start += siteStorageBatchSize {
			end := min(start+siteStorageBatchSize, len(diff.deleteGroups))
			if err := tx.Where("id IN ?", diff.deleteGroups[start:end]).Delete(&model.SiteUserGroup{}).Error; err != nil {
				return err
			}
		}
	}
	if len(diff.insertGroups) > 0 {
		for start := 0; start < len(diff.insertGroups); start += siteStorageBatchSize {
			end := min(start+siteStorageBatchSize, len(diff.insertGroups))
			if err := tx.Create(diff.insertGroups[start:end]).Error; err != nil {
				return err
			}
		}
	}
	return batchUpsertSiteGroups(tx, diff.updateGroups)
}

func applySiteModelDiff(tx *gorm.DB, diff siteStorageDiff) error {
	if len(diff.deleteModels) > 0 {
		for start := 0; start < len(diff.deleteModels); start += siteStorageBatchSize {
			end := min(start+siteStorageBatchSize, len(diff.deleteModels))
			if err := tx.Where("id IN ?", diff.deleteModels[start:end]).Delete(&model.SiteModel{}).Error; err != nil {
				return err
			}
		}
	}
	if len(diff.insertModels) > 0 {
		for start := 0; start < len(diff.insertModels); start += siteStorageBatchSize {
			end := min(start+siteStorageBatchSize, len(diff.insertModels))
			if err := tx.Create(diff.insertModels[start:end]).Error; err != nil {
				return err
			}
		}
	}
	return batchUpsertSiteModels(tx, diff.updateModels)
}

func batchUpsertSiteGroups(tx *gorm.DB, items []model.SiteUserGroup) error {
	for start := 0; start < len(items); start += siteStorageBatchSize {
		end := min(start+siteStorageBatchSize, len(items))
		batch := items[start:end]
		columns := siteGroupUpdateColumns()
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "id"}},
			DoUpdates: clause.AssignmentColumns(columns),
		}).Create(batch).Error; err != nil {
			return err
		}
	}
	return nil
}

func batchUpsertSiteModels(tx *gorm.DB, items []model.SiteModel) error {
	for start := 0; start < len(items); start += siteStorageBatchSize {
		end := min(start+siteStorageBatchSize, len(items))
		batch := items[start:end]
		columns := siteModelUpdateColumns()
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "id"}},
			DoUpdates: clause.AssignmentColumns(columns),
		}).Create(batch).Error; err != nil {
			return err
		}
	}
	return nil
}

func siteGroupUpdateColumns() []string {
	return []string{
		"site_account_id", "group_key", "name", "multiplier", "multiplier_known",
		"projection_disabled", "projection_suspended", "projection_suspend_reason", "projection_suspended_at",
		"policy_blocked", "policy_block_reason", "policy_blocked_at",
		"model_sync_status", "model_sync_message", "model_sync_authoritative", "model_sync_model_count",
		"last_model_sync_at", "last_model_sync_success_at", "model_sync_failure_count",
	}
}

func siteModelUpdateColumns() []string {
	return []string{
		"site_account_id", "group_key", "model_name", "source", "route_type", "route_source",
		"manual_override", "route_raw_payload", "route_updated_at", "disabled",
	}
}

func simulateFullSiteStorageUpsert(existing map[string]model.SiteUserGroup, existingModels map[string]model.SiteModel, incomingGroups []model.SiteUserGroup, incomingModels []model.SiteModel, now time.Time) ([]model.SiteUserGroup, []model.SiteModel) {
	allGroups := make([]model.SiteUserGroup, 0, len(existing)+len(incomingGroups))
	allGroups = append(allGroups, incomingGroups...)
	for _, group := range existing {
		group.ID = 0
		group.LastModelSyncAt = &now
		allGroups = append(allGroups, group)
	}
	allModels := make([]model.SiteModel, 0, len(existingModels)+len(incomingModels))
	allModels = append(allModels, incomingModels...)
	for _, item := range existingModels {
		item.ID = 0
		allModels = append(allModels, item)
	}
	return allGroups, allModels
}

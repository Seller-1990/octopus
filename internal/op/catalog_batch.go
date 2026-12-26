package op

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/modelvendor"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const catalogBatchSize = 200

func catalogBatchChunk[T any](items []T) [][]T {
	if len(items) == 0 {
		return nil
	}
	chunks := make([][]T, 0, (len(items)+catalogBatchSize-1)/catalogBatchSize)
	for start := 0; start < len(items); start += catalogBatchSize {
		end := start + catalogBatchSize
		if end > len(items) {
			end = len(items)
		}
		chunks = append(chunks, items[start:end])
	}
	return chunks
}

type catalogCanonicalRow struct {
	model.CanonicalModel
	VendorManual bool
}

type catalogDiff struct {
	canonicalInserts []model.CanonicalModel
	canonicalUpdates []model.CanonicalModel
	groupInserts     []model.Group
	groupItemInserts []model.GroupItem
	candidateInserts []model.RouteCandidate
	candidateUpdates []model.RouteCandidate
	pendingCanonical map[string]int
	pendingGroup     map[string]int
}

func catalogSyncBatch(
	ctx context.Context,
	channels []model.Channel,
	bindingByChannel map[int]model.SiteChannelBinding,
	nonAuthoritativeChannelIDs map[int]struct{},
	provisioning model.CatalogGroupProvisioning,
	now time.Time,
	result *model.CatalogSyncResult,
) error {
	return db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var groups []model.Group
		if err := tx.Preload("Items").Find(&groups).Error; err != nil {
			return err
		}
		diff, unavailableIDs, err := catalogSyncBuildDiff(
			tx, channels, groups, bindingByChannel, provisioning, now, result,
		)
		if err != nil {
			return err
		}
		if err := catalogFlushDiff(tx, diff); err != nil {
			return err
		}
		for _, chunk := range catalogBatchChunk(unavailableIDs) {
			var existing []model.RouteCandidate
			if err := tx.Where("id IN ?", chunk).Find(&existing).Error; err != nil {
				return err
			}
			if len(existing) == 0 {
				continue
			}
			ids := make([]int, 0, len(existing))
			statusByID := make(map[int]any, len(existing))
			unavailableByID := make(map[int]any, len(existing))
			archivedByID := make(map[int]any, len(existing))
			for _, candidate := range existing {
				if _, nonAuthoritative := nonAuthoritativeChannelIDs[candidate.ChannelID]; nonAuthoritative {
					continue
				}
				if candidate.Status == model.RouteCandidateArchived {
					continue
				}
				unavailableSince := candidate.UnavailableSince
				if unavailableSince == nil {
					value := now
					unavailableSince = &value
					result.MarkedUnavailable++
				}
				status := model.RouteCandidateUnavailable
				var archivedAt any
				if now.Sub(*unavailableSince) >= routeCandidateArchiveAfter {
					value := now
					status = model.RouteCandidateArchived
					archivedAt = &value
					result.Archived++
				}
				ids = append(ids, candidate.ID)
				statusByID[candidate.ID] = status
				unavailableByID[candidate.ID] = unavailableSince
				archivedByID[candidate.ID] = archivedAt
			}
			if len(ids) == 0 {
				continue
			}
			for _, field := range []struct {
				column string
				values map[int]any
			}{
				{"status", statusByID},
				{"unavailable_since", unavailableByID},
				{"archived_at", archivedByID},
			} {
				if err := updateBatchColumn(tx, &model.RouteCandidate{}, ids, field.column, field.values); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func catalogSyncBuildDiff(
	tx *gorm.DB,
	channels []model.Channel,
	groups []model.Group,
	bindingByChannel map[int]model.SiteChannelBinding,
	provisioning model.CatalogGroupProvisioning,
	now time.Time,
	result *model.CatalogSyncResult,
) (*catalogDiff, []int, error) {
	var canonicals []model.CanonicalModel
	if err := tx.Find(&canonicals).Error; err != nil {
		return nil, nil, err
	}
	canonicalByName := make(map[string]*catalogCanonicalRow, len(canonicals))
	canonicalByID := make(map[int]*catalogCanonicalRow, len(canonicals))
	for i := range canonicals {
		row := &catalogCanonicalRow{CanonicalModel: canonicals[i]}
		canonicalByName[canonicals[i].NormalizedName] = row
		canonicalByID[canonicals[i].ID] = row
	}

	groupByNormalized := make(map[string]*model.Group, len(groups))
	for i := range groups {
		groupByNormalized[NormalizeModelIdentity(groups[i].Name)] = &groups[i]
	}
	groupItemByKey := make(map[string]*model.GroupItem)
	for i := range groups {
		for j := range groups[i].Items {
			item := &groups[i].Items[j]
			key := fmt.Sprintf("%d\x00%d\x00%s", item.GroupID, item.ChannelID, item.ModelName)
			groupItemByKey[key] = item
		}
	}

	var aliases []model.ModelAlias
	if err := tx.Find(&aliases).Error; err != nil {
		return nil, nil, err
	}
	aliasCanonical := make(map[string]int, len(aliases))
	for _, alias := range aliases {
		aliasCanonical[alias.NormalizedAlias] = alias.CanonicalModelID
	}

	var candidates []model.RouteCandidate
	if err := tx.Find(&candidates).Error; err != nil {
		return nil, nil, err
	}
	candidateByKey := make(map[string]*model.RouteCandidate, len(candidates))
	for i := range candidates {
		key := fmt.Sprintf("%d\x00%d\x00%s",
			candidates[i].CanonicalModelID,
			candidates[i].ChannelID,
			NormalizeModelIdentity(candidates[i].UpstreamModelName),
		)
		candidateByKey[key] = &candidates[i]
	}

	type source struct {
		channel       model.Channel
		canonicalName string
		upstreamName  string
		priority      int
		weight        int
	}
	sourceByKey := make(map[string]source)
	addSource := func(item source) {
		canonicalName := NormalizeModelIdentity(item.canonicalName)
		upstreamName := strings.TrimSpace(item.upstreamName)
		if canonicalName == "" || upstreamName == "" {
			return
		}
		if item.weight <= 0 {
			item.weight = 1
		}
		key := fmt.Sprintf("%s\x00%d\x00%s", canonicalName, item.channel.ID, upstreamName)
		sourceByKey[key] = item
	}
	channelIDs := make([]int, 0, len(channels))
	for _, channel := range channels {
		channelIDs = append(channelIDs, channel.ID)
		for _, name := range splitChannelModelNames(channel.Model, channel.CustomModel) {
			addSource(source{
				channel:       channel,
				canonicalName: name,
				upstreamName:  name,
				weight:        1,
			})
		}
	}
	for _, group := range groups {
		for _, item := range group.Items {
			channel, ok := channelCache.Get(item.ChannelID)
			if !ok {
				continue
			}
			addSource(source{
				channel:       channel,
				canonicalName: group.Name,
				upstreamName:  item.ModelName,
				priority:      item.Priority,
				weight:        item.Weight,
			})
		}
	}
	sources := make([]source, 0, len(sourceByKey))
	for _, item := range sourceByKey {
		sources = append(sources, item)
	}
	sort.Slice(sources, func(i, j int) bool {
		left := NormalizeModelIdentity(sources[i].canonicalName)
		right := NormalizeModelIdentity(sources[j].canonicalName)
		if left == right {
			if sources[i].channel.ID == sources[j].channel.ID {
				return sources[i].upstreamName < sources[j].upstreamName
			}
			return sources[i].channel.ID < sources[j].channel.ID
		}
		return left < right
	})

	diff := &catalogDiff{
		pendingCanonical: make(map[string]int),
		pendingGroup:     make(map[string]int),
	}
	seenCandidateIDs := make(map[int]struct{})
	skippedModels := make(map[string]struct{})
	for _, item := range sources {
		normalized := NormalizeModelIdentity(item.canonicalName)
		if normalized == "" {
			continue
		}

		canonical := canonicalByName[normalized]
		if canonical == nil {
			if canonicalID := aliasCanonical[normalized]; canonicalID > 0 {
				canonical = canonicalByID[canonicalID]
			}
		}
		namedGroup := groupByNormalized[normalized]
		canonicalDirty := false
		if canonical == nil {
			if provisioning == model.CatalogGroupProvisioningManual && namedGroup == nil {
				skippedModels[normalized] = struct{}{}
				continue
			}
			displayName := strings.TrimSpace(item.canonicalName)
			if namedGroup != nil {
				displayName = namedGroup.Name
			}
			created := model.CanonicalModel{
				Name:            displayName,
				NormalizedName:  normalized,
				Vendor:          modelvendor.Detect(displayName),
				VisionCapable:   resolveVisionCapable(displayName),
				Capabilities:    resolveCapabilities(displayName),
				RoutingStrategy: model.RoutingStrategyBalanced,
				ProtocolPolicy:  model.ProtocolPolicyAuto,
				Enabled:         true,
			}
			createdID := -(len(diff.canonicalInserts) + 1)
			created.ID = createdID
			diff.pendingCanonical[normalized] = createdID
			canonical = &catalogCanonicalRow{CanonicalModel: created}
			canonicalByName[normalized] = canonical
			canonicalByID[createdID] = canonical
			diff.canonicalInserts = append(diff.canonicalInserts, created)
			result.CanonicalCreated++
		} else if canonical.Vendor == "" && !canonical.VendorManual {
			if vendor := modelvendor.Detect(canonical.Name); vendor != "" {
				canonical.Vendor = vendor
				canonicalDirty = true
			}
		} else if canonical.VisionCapable == nil || canonical.Capabilities == nil {
			if caps, ok := modelvendor.LookupCapabilities(canonical.Name); ok {
				vision := caps&uint8(model.CapMultimodal) != 0
				if canonical.Capabilities == nil {
					canonical.Capabilities = &caps
					canonicalDirty = true
				}
				if canonical.VisionCapable == nil {
					canonical.VisionCapable = &vision
					canonicalDirty = true
				}
			}
		}

		group := groupByNormalized[NormalizeModelIdentity(canonical.Name)]
		if group == nil {
			if provisioning == model.CatalogGroupProvisioningManual {
				skippedModels[normalized] = struct{}{}
				continue
			}
			created := model.Group{
				Name:              canonical.Name,
				Mode:              model.GroupModeRoundRobin,
				FirstTokenTimeOut: 120,
				SessionKeepTime:   0,
				MaxRetries:        3,
			}
			createdID := -(len(diff.groupInserts) + 1)
			created.ID = createdID
			diff.pendingGroup[NormalizeModelIdentity(created.Name)] = createdID
			group = &created
			groupByNormalized[NormalizeModelIdentity(created.Name)] = group
			diff.groupInserts = append(diff.groupInserts, created)
			result.GroupsCreated++
		}
		if canonical.Name != group.Name && canonical.NormalizedName == NormalizeModelIdentity(group.Name) {
			canonical.Name = group.Name
			canonicalDirty = true
		}
		if canonicalDirty {
			diff.canonicalUpdates = append(diff.canonicalUpdates, canonical.CanonicalModel)
		}

		groupItemKey := fmt.Sprintf("%d\x00%d\x00%s", group.ID, item.channel.ID, item.upstreamName)
		groupItem := groupItemByKey[groupItemKey]
		priority := item.priority
		weight := item.weight
		if groupItem == nil {
			newItem := model.GroupItem{
				GroupID:   group.ID,
				ChannelID: item.channel.ID,
				ModelName: item.upstreamName,
				Priority:  len(group.Items) + 1,
				Weight:    1,
			}
			groupItem = &newItem
			group.Items = append(group.Items, newItem)
			groupItemByKey[groupItemKey] = groupItem
			diff.groupItemInserts = append(diff.groupItemInserts, newItem)
			result.GroupItemsCreated++
			priority = newItem.Priority
			weight = newItem.Weight
		} else {
			if priority <= 0 {
				priority = groupItem.Priority
			}
			if item.weight <= 0 {
				weight = groupItem.Weight
			}
		}

		status := model.RouteCandidateActive
		if !item.channel.Enabled {
			status = model.RouteCandidateDisabled
		}
		candidateKey := fmt.Sprintf("%d\x00%d\x00%s",
			canonical.ID,
			item.channel.ID,
			NormalizeModelIdentity(item.upstreamName),
		)
		existing := candidateByKey[candidateKey]
		if existing == nil {
			created := model.RouteCandidate{
				CanonicalModelID:  canonical.ID,
				ChannelID:         item.channel.ID,
				UpstreamModelName: item.upstreamName,
				Status:            status,
				Priority:          priority,
				Weight:            weight,
				LastSeenAt:        now,
			}
			if binding, ok := bindingByChannel[item.channel.ID]; ok {
				siteID := binding.SiteID
				accountID := binding.SiteAccountID
				baseGroup, _ := model.ParseSiteChannelBindingKey(binding.GroupKey)
				created.SiteID = &siteID
				created.SiteAccountID = &accountID
				created.SiteGroupKey = baseGroup
			}
			candidateByKey[candidateKey] = &created
			diff.candidateInserts = append(diff.candidateInserts, created)
			result.CandidatesCreated++
			continue
		}

		updated := *existing
		updated.LastSeenAt = now
		updated.UnavailableSince = nil
		updated.ArchivedAt = nil
		if binding, ok := bindingByChannel[item.channel.ID]; ok {
			siteID := binding.SiteID
			accountID := binding.SiteAccountID
			baseGroup, _ := model.ParseSiteChannelBindingKey(binding.GroupKey)
			updated.SiteID = &siteID
			updated.SiteAccountID = &accountID
			updated.SiteGroupKey = baseGroup
		} else {
			updated.SiteID = nil
			updated.SiteAccountID = nil
			updated.SiteGroupKey = ""
		}
		if !existing.Manual {
			updated.Status = projectedRouteCandidateStatus(existing.Status, status, false)
			updated.Priority = priority
			updated.Weight = weight
		}
		diff.candidateUpdates = append(diff.candidateUpdates, updated)
		seenCandidateIDs[updated.ID] = struct{}{}
		result.CandidatesUpdated++
	}

	result.Skipped = len(skippedModels)
	unavailableIDs := make([]int, 0)
	for _, candidate := range candidates {
		if _, ok := seenCandidateIDs[candidate.ID]; ok {
			continue
		}
		if !candidate.Manual && catalogContainsInt(channelIDs, candidate.ChannelID) &&
			candidate.Status != model.RouteCandidateArchived {
			unavailableIDs = append(unavailableIDs, candidate.ID)
		}
	}
	return diff, unavailableIDs, nil
}

func catalogContainsInt(values []int, target int) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func catalogFlushDiff(tx *gorm.DB, diff *catalogDiff) error {
	canonicalIDByName, err := flushCanonicalInserts(tx, diff.canonicalInserts)
	if err != nil {
		return err
	}
	groupIDByName, err := flushGroupInserts(tx, diff.groupInserts)
	if err != nil {
		return err
	}
	resolvedCanonical := make(map[int]int, len(diff.pendingCanonical))
	for name, pendingID := range diff.pendingCanonical {
		if id, ok := canonicalIDByName[name]; ok && id > 0 {
			resolvedCanonical[pendingID] = id
		}
	}
	resolvedGroup := make(map[int]int, len(diff.pendingGroup))
	for name, pendingID := range diff.pendingGroup {
		if id, ok := groupIDByName[name]; ok && id > 0 {
			resolvedGroup[pendingID] = id
		}
	}
	diff.remapReferencesFromDB(canonicalIDByName, groupIDByName, resolvedCanonical, resolvedGroup)

	for i := range diff.groupItemInserts {
		if diff.groupItemInserts[i].GroupID <= 0 {
			return fmt.Errorf("catalog diff unresolved group id %d for model %q", diff.groupItemInserts[i].GroupID, diff.groupItemInserts[i].ModelName)
		}
	}
	for i := range diff.candidateInserts {
		if diff.candidateInserts[i].CanonicalModelID <= 0 {
			return fmt.Errorf("catalog diff unresolved canonical id %d for upstream model %q", diff.candidateInserts[i].CanonicalModelID, diff.candidateInserts[i].UpstreamModelName)
		}
	}

	for _, chunk := range catalogBatchChunk(diff.canonicalUpdates) {
		if err := flushCanonicalUpdates(tx, chunk); err != nil {
			return err
		}
	}
	if err := flushGroupItemInserts(tx, diff.groupItemInserts); err != nil {
		return err
	}
	if err := flushCandidateInserts(tx, diff.candidateInserts); err != nil {
		return err
	}
	for _, chunk := range catalogBatchChunk(diff.candidateUpdates) {
		if err := flushCandidateUpdates(tx, chunk); err != nil {
			return err
		}
	}
	return nil
}

func (d *catalogDiff) remapReferencesFromDB(
	canonicalIDByName, groupIDByName map[string]int, resolvedCanonical, resolvedGroup map[int]int,
) {
	for i := range d.canonicalUpdates {
		if id := canonicalIDByName[d.canonicalUpdates[i].NormalizedName]; id > 0 {
			d.canonicalUpdates[i].ID = id
		} else if id := resolvedCanonical[d.canonicalUpdates[i].ID]; id > 0 {
			d.canonicalUpdates[i].ID = id
		}
	}
	for i := range d.groupItemInserts {
		if id := resolvedGroup[d.groupItemInserts[i].GroupID]; id > 0 {
			d.groupItemInserts[i].GroupID = id
		} else if id := groupIDByName[NormalizeModelIdentity(d.groupItemInserts[i].ModelName)]; id > 0 {
			d.groupItemInserts[i].GroupID = id
		}
	}
	for i := range d.candidateInserts {
		if id := resolvedCanonical[d.candidateInserts[i].CanonicalModelID]; id > 0 {
			d.candidateInserts[i].CanonicalModelID = id
		} else if id := canonicalIDByName[NormalizeModelIdentity(d.candidateInserts[i].UpstreamModelName)]; id > 0 {
			d.candidateInserts[i].CanonicalModelID = id
		}
	}
	for i := range d.candidateUpdates {
		if id := resolvedCanonical[d.candidateUpdates[i].CanonicalModelID]; id > 0 {
			d.candidateUpdates[i].CanonicalModelID = id
		} else if id := canonicalIDByName[NormalizeModelIdentity(d.candidateUpdates[i].UpstreamModelName)]; id > 0 {
			d.candidateUpdates[i].CanonicalModelID = id
		}
	}
}

func flushCanonicalInserts(tx *gorm.DB, inserts []model.CanonicalModel) (map[string]int, error) {
	ids := make(map[string]int, len(inserts))
	for _, chunk := range catalogBatchChunk(inserts) {
		rows := make([]model.CanonicalModel, len(chunk))
		copy(rows, chunk)
		for i := range rows {
			rows[i].ID = 0
		}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows).Error; err != nil {
			return nil, err
		}
		missing := make([]string, 0, len(rows))
		for _, row := range rows {
			if row.ID > 0 {
				ids[row.NormalizedName] = row.ID
			} else {
				missing = append(missing, row.NormalizedName)
			}
		}
		// OnConflict DoNothing 跳过（如同步期间并发创建了同键行）时 row.ID 仍为 0，
		// 必须在同一事务里按唯一键回查真实正 ID，绝不能回退到负数临时 ID。
		if len(missing) > 0 {
			var existing []model.CanonicalModel
			if err := tx.Select("id, normalized_name").Where("normalized_name IN ?", missing).Find(&existing).Error; err != nil {
				return nil, err
			}
			for _, row := range existing {
				if row.ID > 0 {
					ids[row.NormalizedName] = row.ID
				}
			}
		}
	}
	return ids, nil
}

func flushGroupInserts(tx *gorm.DB, inserts []model.Group) (map[string]int, error) {
	ids := make(map[string]int, len(inserts))
	for _, chunk := range catalogBatchChunk(inserts) {
		rows := make([]model.Group, len(chunk))
		copy(rows, chunk)
		for i := range rows {
			rows[i].ID = 0
		}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows).Error; err != nil {
			return nil, err
		}
		missing := make([]string, 0, len(rows))
		for _, row := range rows {
			key := NormalizeModelIdentity(row.Name)
			if row.ID > 0 {
				ids[key] = row.ID
			} else {
				missing = append(missing, row.Name)
			}
		}
		if len(missing) > 0 {
			var existing []model.Group
			if err := tx.Select("id, name").Where("name IN ?", missing).Find(&existing).Error; err != nil {
				return nil, err
			}
			for _, row := range existing {
				if row.ID > 0 {
					ids[NormalizeModelIdentity(row.Name)] = row.ID
				}
			}
		}
	}
	return ids, nil
}

func flushCanonicalUpdates(tx *gorm.DB, chunk []model.CanonicalModel) error {
	ids := make([]int, 0, len(chunk))
	byID := make(map[int]model.CanonicalModel, len(chunk))
	for _, row := range chunk {
		ids = append(ids, row.ID)
		byID[row.ID] = row
	}
	for _, column := range []string{"name", "vendor", "capabilities", "vision_capable"} {
		values := make(map[int]any, len(chunk))
		for _, id := range ids {
			row := byID[id]
			switch column {
			case "name":
				values[id] = row.Name
			case "vendor":
				values[id] = row.Vendor
			case "capabilities":
				values[id] = row.Capabilities
			case "vision_capable":
				values[id] = row.VisionCapable
			}
		}
		if err := updateBatchColumn(tx, &model.CanonicalModel{}, ids, column, values); err != nil {
			return err
		}
	}
	return nil
}

func flushGroupItemInserts(tx *gorm.DB, inserts []model.GroupItem) error {
	for _, chunk := range catalogBatchChunk(inserts) {
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&chunk).Error; err != nil {
			return err
		}
	}
	return nil
}

func flushCandidateInserts(tx *gorm.DB, inserts []model.RouteCandidate) error {
	for _, chunk := range catalogBatchChunk(inserts) {
		if err := tx.Create(&chunk).Error; err != nil {
			return err
		}
	}
	return nil
}

func flushCandidateUpdates(tx *gorm.DB, chunk []model.RouteCandidate) error {
	ids := make([]int, 0, len(chunk))
	byID := make(map[int]model.RouteCandidate, len(chunk))
	for _, row := range chunk {
		ids = append(ids, row.ID)
		byID[row.ID] = row
	}
	for _, column := range []string{
		"site_id", "site_account_id", "site_group_key", "last_seen_at",
		"unavailable_since", "archived_at", "status", "priority", "weight",
	} {
		values := make(map[int]any, len(chunk))
		for _, id := range ids {
			row := byID[id]
			switch column {
			case "site_id":
				values[id] = row.SiteID
			case "site_account_id":
				values[id] = row.SiteAccountID
			case "site_group_key":
				values[id] = row.SiteGroupKey
			case "last_seen_at":
				values[id] = row.LastSeenAt
			case "unavailable_since":
				values[id] = nil
			case "archived_at":
				values[id] = nil
			case "status":
				if !row.Manual {
					values[id] = row.Status
				}
			case "priority":
				if !row.Manual {
					values[id] = row.Priority
				}
			case "weight":
				if !row.Manual {
					values[id] = row.Weight
				}
			}
		}
		if err := updateBatchColumn(tx, &model.RouteCandidate{}, ids, column, values); err != nil {
			return err
		}
	}
	return nil
}

func updateBatchColumn(
	tx *gorm.DB,
	target any,
	ids []int,
	column string,
	values map[int]any,
) error {
	cases := make([]string, 0, len(ids))
	args := make([]any, 0, len(ids)*2)
	for _, id := range ids {
		cases = append(cases, "WHEN ? THEN ?")
		args = append(args, id, values[id])
	}
	expr := "CASE " + "id" + " " + strings.Join(cases, " ") + " END"
	table := ""
	switch target.(type) {
	case *model.CanonicalModel:
		table = "canonical_models"
	case *model.RouteCandidate:
		table = "route_candidates"
	}
	return tx.Exec(
		"UPDATE "+table+" SET "+column+"="+expr+" WHERE id IN (?)",
		append(args, ids)...,
	).Error
}

package sitesync

import (
	"fmt"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
)

func benchmarkPR06Groups(count int, now time.Time) (map[string]model.SiteUserGroup, []model.SiteUserGroup) {
	existing := make(map[string]model.SiteUserGroup, count)
	incoming := make([]model.SiteUserGroup, 0, count)
	for index := range count {
		key := fmt.Sprintf("group-%03d", index)
		multiplier := 1.0 + float64(index%7)*0.1
		known := true
		stored := model.SiteUserGroup{
			ID: index + 1, SiteAccountID: 1, GroupKey: key, Name: key,
			Multiplier: &multiplier, MultiplierKnown: &known,
			ModelSyncStatus: model.SiteGroupModelSyncStatusSynced,
			LastModelSyncAt: &now, LastModelSyncSuccessAt: &now,
		}
		existing[key] = stored
		incoming = append(incoming, stored)
	}
	return existing, incoming
}

func benchmarkPR06AllGroupsMap(existing map[string]model.SiteUserGroup, incoming []model.SiteUserGroup) map[string]model.SiteUserGroup {
	result := make(map[string]model.SiteUserGroup, len(existing))
	for _, group := range incoming {
		result[group.GroupKey] = group
	}
	return result
}

func benchmarkPR06AllGroupsSlice(existing map[string]model.SiteUserGroup, incoming []model.SiteUserGroup) []model.SiteUserGroup {
	result := make([]model.SiteUserGroup, 0, len(existing))
	for _, group := range existing {
		result = append(result, group)
	}
	return result
}

func BenchmarkSiteStorageDiffNoChange(b *testing.B) {
	now := time.Now()
	existing, incoming := benchmarkPR06Groups(673, now)
	allGroupsMap := benchmarkPR06AllGroupsMap(existing, incoming)
	b.ReportAllocs()
	for b.Loop() {
		diff := diffSiteGroups(allGroupsMap, incoming)
		if len(diff.insertGroups) != 0 || len(diff.updateGroups) != 0 || len(diff.deleteGroups) != 0 {
			b.Fatalf("no-change round produced writes: %+v", diff)
		}
	}
}

func BenchmarkSiteStorageFullUpsertSimulation(b *testing.B) {
	now := time.Now()
	existing, incoming := benchmarkPR06Groups(673, now)
	fullGroups := benchmarkPR06AllGroupsSlice(existing, incoming)
	b.ReportAllocs()
	for b.Loop() {
		allGroups, _ := simulateFullSiteStorageUpsert(existing, nil, fullGroups, nil, now)
		if len(allGroups) != 2*len(incoming) {
			b.Fatal("full upsert simulation produced no rows")
		}
	}
}

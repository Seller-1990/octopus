package op

import (
	"testing"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"gorm.io/gorm"
)

func TestCatalogFlushDiffResolvesConflictedInsertIDsFromDB(t *testing.T) {
	ctx := setupCatalogProvisionTest(t)
	db := dbpkg.GetDB().WithContext(ctx)

	existingCanonical := model.CanonicalModel{
		Name:            "Existing-Canon",
		NormalizedName:  "existing-canon",
		RoutingStrategy: model.RoutingStrategyBalanced,
		ProtocolPolicy:  model.ProtocolPolicyAuto,
		Enabled:         true,
	}
	if err := db.Create(&existingCanonical).Error; err != nil {
		t.Fatalf("seed canonical: %v", err)
	}
	existingGroup := model.Group{Name: "existing-group-lower", Mode: model.GroupModeRoundRobin}
	if err := db.Create(&existingGroup).Error; err != nil {
		t.Fatalf("seed group: %v", err)
	}

	groupKey := NormalizeModelIdentity(existingGroup.Name)
	err := db.Transaction(func(tx *gorm.DB) error {
		diff := &catalogDiff{
			canonicalInserts: []model.CanonicalModel{{Name: existingCanonical.Name, NormalizedName: existingCanonical.NormalizedName}},
			groupInserts:     []model.Group{{Name: existingGroup.Name, Mode: model.GroupModeRoundRobin}},
			pendingCanonical: map[string]int{existingCanonical.NormalizedName: -11},
			pendingGroup:     map[string]int{groupKey: -22},
			groupItemInserts: []model.GroupItem{{GroupID: -22, ChannelID: 987654, ModelName: existingGroup.Name}},
			candidateInserts: []model.RouteCandidate{{
				CanonicalModelID:  -11,
				ChannelID:         987654,
				UpstreamModelName: "Existing-Canon",
				Status:            model.RouteCandidateActive,
				Weight:            1,
			}},
		}
		return catalogFlushDiff(tx, diff)
	})
	if err != nil {
		t.Fatalf("catalogFlushDiff with conflicts: %v", err)
	}

	var candidate model.RouteCandidate
	if err := db.Where("channel_id = ? AND upstream_model_name = ?", 987654, "Existing-Canon").First(&candidate).Error; err != nil {
		t.Fatalf("load candidate: %v", err)
	}
	if candidate.CanonicalModelID != existingCanonical.ID || candidate.CanonicalModelID <= 0 {
		t.Fatalf("candidate linked to wrong canonical id %d, want existing %d", candidate.CanonicalModelID, existingCanonical.ID)
	}
	var item model.GroupItem
	if err := db.Where("channel_id = ?", 987654).First(&item).Error; err != nil {
		t.Fatalf("load group item: %v", err)
	}
	if item.GroupID != existingGroup.ID || item.GroupID <= 0 {
		t.Fatalf("group item linked to wrong group id %d, want existing %d", item.GroupID, existingGroup.ID)
	}
}

func TestCatalogFlushDiffRejectsUnresolvedForeignKeys(t *testing.T) {
	ctx := setupCatalogProvisionTest(t)
	db := dbpkg.GetDB().WithContext(ctx)

	err := db.Transaction(func(tx *gorm.DB) error {
		diff := &catalogDiff{
			candidateInserts: []model.RouteCandidate{{
				CanonicalModelID:  -99,
				ChannelID:         888888,
				UpstreamModelName: "unresolved-model",
				Status:            model.RouteCandidateActive,
				Weight:            1,
			}},
		}
		return catalogFlushDiff(tx, diff)
	})
	if err == nil {
		t.Fatal("expected unresolved negative canonical id to fail transaction")
	}
	var count int64
	if err := db.Model(&model.RouteCandidate{}).Where("channel_id = ?", 888888).Count(&count).Error; err != nil {
		t.Fatalf("count candidates: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected rollback with 0 inserted candidates, got %d", count)
	}
}

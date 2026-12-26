package sitesync

import (
	"context"

	"github.com/bestruirui/octopus/internal/model"
)

func NewBatchSummary(phase SiteBatchPhase, opts SiteBatchOptions, total int) *SiteBatchSummary {
	return newSiteBatchSummary(phase, opts, total)
}

func (s *SiteBatchSummary) RecordQuarantinedSkips(count int) {
	if count <= 0 {
		return
	}
	s.Skipped += count
	s.addGroupN(s.skipGroups, 0, "", SiteBatchReasonUnauthorized, count, func(group *SiteBatchOutcomeGroup, n int) {
		group.Skipped += n
	})
}

func (s *SiteBatchSummary) RecordSkip(ctxErr error, count int) {
	s.recordSkip(0, "", contextCancelReason(ctxErr), count)
}

func (s *SiteBatchSummary) RecordFailure(accountID int, err error) {
	siteRecord, account, loadErr := loadSiteAccount(context.Background(), accountID)
	siteID := 0
	platform := model.SitePlatform("")
	if loadErr == nil && siteRecord != nil {
		siteID = siteRecord.ID
		platform = siteRecord.Platform
	}
	s.recordFailure(siteID, platform, accountID, err)
	recordSiteSyncFailureState(context.Background(), siteRecord, account, err)
}

func (s *SiteBatchSummary) RecordResult(accountID int, result *model.SiteSyncResult) {
	if result == nil {
		return
	}
	platform := model.SitePlatform("")
	if siteRecord, account, loadErr := loadSiteAccount(context.Background(), accountID); loadErr == nil && siteRecord != nil {
		platform = siteRecord.Platform
		clearSiteSyncFailureState(context.Background(), siteRecord, account)
	}
	s.recordResult(result.SiteID, platform, accountID, result.Status, result.Message)
}

func (s *SiteBatchSummary) MarkCanceled(ctxErr error) {
	s.markCanceled(ctxErr)
}

func (s *SiteBatchSummary) EmitLog() {
	s.emitLog()
}

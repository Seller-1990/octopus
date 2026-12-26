package handlers

import (
	"context"
	"net/http"
	"time"

	"github.com/bestruirui/octopus/internal/server/resp"
	"github.com/bestruirui/octopus/internal/sitesync"
	"github.com/bestruirui/octopus/internal/task"
	"github.com/bestruirui/octopus/internal/utils/safe"
	"github.com/gin-gonic/gin"
)

const (
	siteSyncSubsetTimeout = 10 * time.Minute
	sitePreviewTimeout    = 60 * time.Second
)

type siteAccountIDsRequest struct {
	AccountIDs []int `json:"account_ids"`
}

func normalizeSiteAccountIDsRequest(c *gin.Context) ([]int, bool) {
	var req siteAccountIDsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.InvalidJSON(c)
		return nil, false
	}
	if len(req.AccountIDs) == 0 {
		resp.Error(c, http.StatusBadRequest, "account_ids is required")
		return nil, false
	}
	seen := make(map[int]struct{}, len(req.AccountIDs))
	ids := make([]int, 0, len(req.AccountIDs))
	for _, id := range req.AccountIDs {
		if id <= 0 {
			resp.Error(c, http.StatusBadRequest, "account_ids must contain positive integers")
			return nil, false
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids, true
}

var siteSyncSubsetRunner = func(ctx context.Context, accountIDs []int) {
	task.RunSiteSyncAccounts(ctx, accountIDs)
}

func syncSiteAccountsSubset(c *gin.Context) {
	ids, ok := normalizeSiteAccountIDsRequest(c)
	if !ok {
		return
	}
	key, started := task.TryStartSiteSyncSubset(ids)
	if !started {
		resp.Success(c, gin.H{"started": false, "running": true, "account_ids": ids})
		return
	}
	safe.Go("site-sync-subset", func() {
		ctx, cancel := context.WithTimeout(context.Background(), siteSyncSubsetTimeout)
		defer cancel()
		defer task.FinishSiteSyncSubset(key)
		siteSyncSubsetRunner(ctx, ids)
	})
	resp.Success(c, gin.H{"started": true, "running": false, "account_ids": ids})
}

func previewSiteSyncAccounts(c *gin.Context) {
	var req siteAccountIDsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.InvalidJSON(c)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), sitePreviewTimeout)
	defer cancel()
	result := sitesync.PreviewSiteSyncAccounts(ctx, req.AccountIDs)
	resp.Success(c, result)
}

func getSiteHealthTriage(c *gin.Context) {
	resp.Success(c, sitesync.BuildHealthTriage(c.Request.Context()))
}

func getSiteSyncStatus(c *gin.Context) {
	resp.Success(c, sitesync.BuildSyncStatus(task.SiteSyncSubsetRunning()))
}

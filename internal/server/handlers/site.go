package handlers

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/apperror"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/server/middleware"
	"github.com/bestruirui/octopus/internal/server/resp"
	"github.com/bestruirui/octopus/internal/server/router"
	sitesvc "github.com/bestruirui/octopus/internal/site"
	"github.com/bestruirui/octopus/internal/sitesync"
	"github.com/bestruirui/octopus/internal/utils/log"
	"github.com/bestruirui/octopus/internal/utils/safe"
	"github.com/gin-gonic/gin"
)

const (
	maxSiteImportUploadBytes       = 16 << 20
	maxSiteImportMultipartOverhead = 1 << 20
)

// siteAccountSecretFields 需要掩码的账号凭证字段集合
// maskSiteAccount 返回账号副本，凭证字段替换为掩码值，其余字段（含模型同步、
// 投影状态等运行时字段）原样保留，避免手写字段映射漏字段破坏前端契约。
// 凭证掩码集合必须与 restoreMaskedAccountFields 的还原集合保持一致。
// 注意不掩码 CFCookie：model.SiteAccount.MarshalJSON 恒定输出空串，
// 客户端永远收不到掩码 cf_cookie，掩码它属于死代码；而运行时结构里
// 也拿不到真值（真值在加密列），还原逻辑无法覆盖该字段。
func maskSiteAccount(account *model.SiteAccount) *model.SiteAccount {
	if account == nil {
		return nil
	}
	masked := *account
	masked.Username = maskSecret(masked.Username)
	masked.Password = maskSecret(masked.Password)
	masked.AccessToken = maskSecret(masked.AccessToken)
	masked.APIKey = maskSecret(masked.APIKey)
	masked.RefreshToken = maskSecret(masked.RefreshToken)
	// Tokens 元素含指针字段，先拷贝 slice 再掩码，避免写穿调用方持有的底层数组
	if len(masked.Tokens) > 0 {
		masked.Tokens = append([]model.SiteToken(nil), masked.Tokens...)
		for i := range masked.Tokens {
			masked.Tokens[i].Token = maskSecret(masked.Tokens[i].Token)
		}
	}
	return &masked
}

// maskSiteList 掩码站点列表中嵌套账号的凭证字段，站点自身字段原样返回。
func maskSiteList(sites []model.Site) []model.Site {
	if sites == nil {
		return nil
	}
	result := make([]model.Site, len(sites))
	for i, site := range sites {
		if len(site.Accounts) > 0 {
			site.Accounts = append([]model.SiteAccount(nil), site.Accounts...)
			for j := range site.Accounts {
				site.Accounts[j] = *maskSiteAccount(&site.Accounts[j])
			}
		}
		result[i] = site
	}
	return result
}

// restoreMaskedAccountFields 用数据库原值替换请求中的掩码凭证字段。
// 前端编辑表单会用列表接口返回的掩码值回填，全量提交时若不还原，
// 掩码字符串会覆盖真实凭证导致站点登录、同步、签到全部失效。
// 判定采用「值等于掩码形式的还原值」精确匹配而非子串嗅探：
// 否则用户真实密码恰好含 **** 时会被静默还原为旧值且无任何报错。
// 字段集合必须与 maskSiteAccount 的掩码集合一致。
func restoreMaskedAccountFields(req *model.SiteAccountUpdateRequest, ctx context.Context) error {
	if req.Username == nil && req.Password == nil && req.AccessToken == nil &&
		req.APIKey == nil && req.RefreshToken == nil {
		return nil
	}
	existing, err := op.SiteAccountGet(req.ID, ctx)
	if err != nil {
		return err
	}
	for _, field := range []*struct {
		value *string
		orig  string
	}{
		{req.Username, existing.Username},
		{req.Password, existing.Password},
		{req.AccessToken, existing.AccessToken},
		{req.APIKey, existing.APIKey},
		{req.RefreshToken, existing.RefreshToken},
	} {
		if field.value != nil && *field.value == maskSecret(field.orig) && maskSecret(field.orig) != "" {
			*field.value = field.orig
		}
	}
	return nil
}

func refreshAccountRandomCheckinScheduleBestEffort(ctx context.Context, accountID int) {
	if err := sitesvc.RefreshAccountRandomCheckinSchedule(ctx, accountID); err != nil {
		log.Warnf("failed to refresh random checkin schedule (account=%d): %v", accountID, err)
	}
}

func init() {
	router.NewGroupRouter("/api/v1/site").
		Use(middleware.Auth()).
		AddRoute(router.NewRoute("/list", http.MethodGet).Handle(listSite)).
		AddRoute(router.NewRoute("/archived", http.MethodGet).Handle(listArchivedSites)).
		AddRoute(router.NewRoute("/import/all-api-hub", http.MethodPost).Handle(importAllAPIHub)).
		AddRoute(router.NewRoute("/import/metapi", http.MethodPost).Handle(importMetAPI)).
		AddRoute(router.NewRoute("/account/sync/:id", http.MethodPost).Handle(syncSiteAccount)).
		AddRoute(router.NewRoute("/account/checkin/:id", http.MethodPost).Handle(checkinSiteAccount)).
		AddRoute(router.NewRoute("/account/checkin-logs", http.MethodGet).Handle(listSiteCheckinLogs)).
		AddRoute(router.NewRoute("/sync-all", http.MethodPost).Handle(syncAllSiteAccounts)).
		AddRoute(router.NewRoute("/checkin-all", http.MethodPost).Handle(checkinAllSiteAccounts)).
		AddRoute(router.NewRoute("/last-sync-time", http.MethodGet).Handle(getSiteLastSyncTime)).
		AddRoute(router.NewRoute("/last-checkin-time", http.MethodGet).Handle(getSiteLastCheckinTime)).
		AddRoute(router.NewRoute("/batch-summary", http.MethodGet).Handle(getSiteBatchSummary)).
		AddRoute(router.NewRoute("/sync/subset", http.MethodPost).Handle(syncSiteAccountsSubset)).
		AddRoute(router.NewRoute("/sync/preview", http.MethodPost).Handle(previewSiteSyncAccounts)).
		AddRoute(router.NewRoute("/sync/status", http.MethodGet).Handle(getSiteSyncStatus)).
		AddRoute(router.NewRoute("/health/triage", http.MethodGet).Handle(getSiteHealthTriage)).
		AddRoute(router.NewRoute("/:id/available-models", http.MethodGet).Handle(getSiteAvailableModels))

	router.NewGroupRouter("/api/v1/site").
		Use(middleware.Auth()).
		Use(middleware.RequireJSON()).
		AddRoute(router.NewRoute("/create", http.MethodPost).Handle(createSite)).
		AddRoute(router.NewRoute("/update", http.MethodPost).Handle(updateSite)).
		AddRoute(router.NewRoute("/enable", http.MethodPost).Handle(enableSite)).
		AddRoute(router.NewRoute("/detect", http.MethodPost).Handle(detectSitePlatform)).
		AddRoute(router.NewRoute("/batch", http.MethodPost).Handle(batchSite)).
		AddRoute(router.NewRoute("/batch/edit", http.MethodPost).Handle(batchEditSite)).
		AddRoute(router.NewRoute("/account/create", http.MethodPost).Handle(createSiteAccount)).
		AddRoute(router.NewRoute("/account/update", http.MethodPost).Handle(updateSiteAccount)).
		AddRoute(router.NewRoute("/account/enable", http.MethodPost).Handle(enableSiteAccount))

	router.NewGroupRouter("/api/v1/site").
		Use(middleware.Auth()).
		AddRoute(router.NewRoute("/delete/:id", http.MethodDelete).Handle(deleteSite)).
		AddRoute(router.NewRoute("/archive/:id", http.MethodPost).Handle(archiveSite)).
		AddRoute(router.NewRoute("/restore/:id", http.MethodPost).Handle(restoreSite)).
		AddRoute(router.NewRoute("/account/delete/:id", http.MethodDelete).Handle(deleteSiteAccount))
}

func listSite(c *gin.Context) {
	sites, err := op.SiteList(c.Request.Context())
	if err != nil {
		log.Errorf("failed to site list: %v", err)
		resp.InternalError(c)
		return
	}
	resp.Success(c, maskSiteList(sites))
}

func importAllAPIHub(c *gin.Context) {
	body, err := readImportPayload(c)
	if err != nil {
		resp.ErrorWithAppError(c, http.StatusBadRequest, err)
		return
	}

	result, syncAccountIDs, err := op.SiteImportAllAPIHub(c.Request.Context(), body)
	if err != nil {
		resp.ErrorWithAppError(c, http.StatusBadRequest, err)
		return
	}

	if len(syncAccountIDs) > 0 {
		ids := append([]int(nil), syncAccountIDs...)
		safe.Go("site-import-sync", func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
			defer cancel()
			sitesvc.SyncAccountsWithOptions(ctx, ids, sitesync.SiteBatchOptions{Trigger: sitesync.SiteBatchTriggerImport})
		})
	}

	resp.Success(c, result)
}

func importMetAPI(c *gin.Context) {
	body, err := readImportPayload(c)
	if err != nil {
		resp.ErrorWithAppError(c, http.StatusBadRequest, err)
		return
	}

	result, err := op.SiteImportMetAPI(c.Request.Context(), body)
	if err != nil {
		resp.ErrorWithAppError(c, http.StatusBadRequest, err)
		return
	}

	resp.Success(c, result)
}

func readImportPayload(c *gin.Context) ([]byte, error) {
	return readImportPayloadWithLimit(c, maxSiteImportUploadBytes)
}

func readImportPayloadWithLimit(c *gin.Context, limit int64) ([]byte, error) {
	contentType := c.GetHeader("Content-Type")
	if strings.Contains(contentType, "multipart/form-data") {
		c.Request.Body = http.MaxBytesReader(
			c.Writer,
			c.Request.Body,
			limit+maxSiteImportMultipartOverhead,
		)
		fileHeader, err := c.FormFile("file")
		if err != nil {
			if siteImportRequestTooLarge(err) {
				return nil, siteImportPayloadTooLargeError()
			}
			return nil, apperror.Wrap(op.CodeSiteImportEmptyPayload, "site import empty payload", err).WithStatus(http.StatusBadRequest)
		}
		if fileHeader.Size > limit {
			return nil, siteImportPayloadTooLargeError()
		}
		file, err := fileHeader.Open()
		if err != nil {
			return nil, apperror.Wrap(op.CodeSiteImportEmptyPayload, "site import empty payload", err).WithStatus(http.StatusBadRequest)
		}
		defer func() { _ = file.Close() }()
		return readLimitedSiteImport(file, limit)
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	return readLimitedSiteImport(c.Request.Body, limit)
}

func readLimitedSiteImport(reader io.Reader, limit int64) ([]byte, error) {
	payload, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		if siteImportRequestTooLarge(err) {
			return nil, siteImportPayloadTooLargeError()
		}
		return nil, err
	}
	if int64(len(payload)) > limit {
		return nil, siteImportPayloadTooLargeError()
	}
	return payload, nil
}

func siteImportRequestTooLarge(err error) bool {
	var maxBytesError *http.MaxBytesError
	return errors.As(err, &maxBytesError) ||
		strings.Contains(strings.ToLower(err.Error()), "request body too large")
}

func siteImportPayloadTooLargeError() error {
	return apperror.New(
		op.CodeSiteImportPayloadTooLarge,
		"site import payload exceeds upload limit",
	).WithStatus(http.StatusRequestEntityTooLarge)
}

func createSite(c *gin.Context) {
	var site model.Site
	if err := c.ShouldBindJSON(&site); err != nil {
		resp.InvalidJSON(c)
		return
	}
	if err := site.Validate(); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if err := op.SiteCreate(&site, c.Request.Context()); err != nil {
		log.Errorf("failed to site create: %v", err)
		resp.InternalError(c)
		return
	}
	resp.Success(c, site)
}

func updateSite(c *gin.Context) {
	var req model.SiteUpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.InvalidJSON(c)
		return
	}
	site, err := op.SiteUpdate(&req, c.Request.Context())
	if err != nil {
		log.Errorf("failed to site update: %v", err)
		resp.InternalError(c)
		return
	}
	siteID := site.ID
	safe.Go("site-update-project", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if err := sitesvc.ProjectSite(ctx, siteID); err != nil {
			log.Warnf("background ProjectSite failed (site=%d): %v", siteID, err)
		}
	})
	resp.Success(c, site)
}

func enableSite(c *gin.Context) {
	var request struct {
		ID      int  `json:"id"`
		Enabled bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&request); err != nil {
		resp.InvalidJSON(c)
		return
	}
	if err := op.SiteEnabled(request.ID, request.Enabled, c.Request.Context()); err != nil {
		log.Errorf("failed to site enabled: %v", err)
		resp.InternalError(c)
		return
	}
	siteID := request.ID
	safe.Go("site-enable-project", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if err := sitesvc.ProjectSite(ctx, siteID); err != nil {
			log.Warnf("background ProjectSite failed (site=%d): %v", siteID, err)
		}
	})
	resp.Success(c, nil)
}

func deleteSite(c *gin.Context) {
	idNum, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	if err := sitesvc.DeleteSite(c.Request.Context(), idNum); err != nil {
		log.Errorf("failed to delete site: %v", err)
		resp.InternalError(c)
		return
	}
	resp.Success(c, nil)
}

func archiveSite(c *gin.Context) {
	idNum, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	if err := sitesvc.ArchiveSite(c.Request.Context(), idNum); err != nil {
		log.Errorf("failed to archive site: %v", err)
		resp.InternalError(c)
		return
	}
	resp.Success(c, nil)
}

func restoreSite(c *gin.Context) {
	idNum, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	if err := sitesvc.RestoreSite(c.Request.Context(), idNum); err != nil {
		log.Errorf("failed to restore site: %v", err)
		resp.InternalError(c)
		return
	}
	resp.Success(c, nil)
}

func listArchivedSites(c *gin.Context) {
	sites, err := sitesvc.ListArchivedSites(c.Request.Context())
	if err != nil {
		log.Errorf("failed to list archived sites: %v", err)
		resp.InternalError(c)
		return
	}
	resp.Success(c, maskSiteList(sites))
}

func createSiteAccount(c *gin.Context) {
	var account model.SiteAccount
	if err := c.ShouldBindJSON(&account); err != nil {
		resp.InvalidJSON(c)
		return
	}
	// create 无原值可还原：掩码值（如从列表复制粘贴）一旦入库会让同步/签到
	// 拿着假凭证持续失败，这里显式拒绝而不是落库
	for _, credential := range []string{account.Username, account.Password, account.AccessToken, account.APIKey, account.RefreshToken} {
		if isMaskedValue(credential) {
			resp.Error(c, http.StatusBadRequest, "credential looks like a masked value; paste the real credential")
			return
		}
	}
	if err := account.Validate(); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if err := op.SiteAccountCreate(&account, c.Request.Context()); err != nil {
		log.Errorf("failed to site account create: %v", err)
		resp.InternalError(c)
		return
	}
	refreshAccountRandomCheckinScheduleBestEffort(c.Request.Context(), account.ID)
	createdAccount, err := op.SiteAccountGet(account.ID, c.Request.Context())
	if err != nil {
		log.Errorf("failed to site account get: %v", err)
		resp.InternalError(c)
		return
	}
	if account.Enabled && account.AutoSync {
		accountID := account.ID
		safe.Go("site-account-create-sync", func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			if _, err := sitesvc.SyncAccount(ctx, accountID); err != nil {
				log.Debugf("background SyncAccount failed (account=%d): %v", accountID, err)
			}
		})
	}
	resp.Success(c, maskSiteAccount(createdAccount))
}

func updateSiteAccount(c *gin.Context) {
	var req model.SiteAccountUpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.InvalidJSON(c)
		return
	}
	if err := restoreMaskedAccountFields(&req, c.Request.Context()); err != nil {
		log.Errorf("failed to get site account %d before update: %v", req.ID, err)
		resp.InternalError(c)
		return
	}
	account, err := op.SiteAccountUpdate(&req, c.Request.Context())
	if err != nil {
		log.Errorf("failed to update site account: %v", err)
		resp.InternalError(c)
		return
	}
	refreshAccountRandomCheckinScheduleBestEffort(c.Request.Context(), account.ID)
	account, err = op.SiteAccountGet(account.ID, c.Request.Context())
	if err != nil {
		log.Errorf("failed to get site account %d after update: %v", account.ID, err)
		resp.InternalError(c)
		return
	}
	accountID := account.ID
	autoSync := account.AutoSync
	safe.Go("site-account-update-project-sync", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if _, err := sitesvc.ProjectAccount(ctx, accountID); err != nil {
			log.Warnf("background ProjectAccount failed (account=%d): %v", accountID, err)
		}
		if autoSync {
			if _, err := sitesvc.SyncAccount(ctx, accountID); err != nil {
				log.Debugf("background SyncAccount failed (account=%d): %v", accountID, err)
			}
		}
	})
	resp.Success(c, maskSiteAccount(account))
}

func enableSiteAccount(c *gin.Context) {
	var request struct {
		ID      int  `json:"id"`
		Enabled bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&request); err != nil {
		resp.InvalidJSON(c)
		return
	}
	if err := op.SiteAccountEnabled(request.ID, request.Enabled, c.Request.Context()); err != nil {
		log.Errorf("failed to site account enabled: %v", err)
		resp.InternalError(c)
		return
	}
	refreshAccountRandomCheckinScheduleBestEffort(c.Request.Context(), request.ID)
	accountID := request.ID
	safe.Go("site-account-enable-project", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if _, err := sitesvc.ProjectAccount(ctx, accountID); err != nil {
			log.Warnf("background ProjectAccount failed (account=%d): %v", accountID, err)
		}
	})
	resp.Success(c, nil)
}

func deleteSiteAccount(c *gin.Context) {
	idNum, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	if err := sitesvc.DeleteSiteAccount(c.Request.Context(), idNum); err != nil {
		log.Errorf("failed to delete site account: %v", err)
		resp.InternalError(c)
		return
	}
	resp.Success(c, nil)
}

func syncSiteAccount(c *gin.Context) {
	idNum, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	result, err := sitesvc.SyncAccount(c.Request.Context(), idNum)
	if err != nil {
		if result != nil {
			resp.Success(c, result)
			return
		}
		resp.ErrorWithAppError(c, http.StatusInternalServerError, err)
		return
	}
	resp.Success(c, result)
}

func checkinSiteAccount(c *gin.Context) {
	idNum, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	result, err := sitesvc.CheckinAccount(c.Request.Context(), idNum)
	if err != nil {
		resp.ErrorWithAppError(c, http.StatusInternalServerError, err)
		return
	}
	resp.Success(c, result)
}

func listSiteCheckinLogs(c *gin.Context) {
	accountID, err := strconv.Atoi(c.Query("account_id"))
	if err != nil || accountID <= 0 {
		resp.InvalidParam(c)
		return
	}
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "20"))
	logs, err := op.SiteCheckinLogList(c.Request.Context(), accountID, limit)
	if err != nil {
		log.Errorf("failed to site checkin log list: %v", err)
		resp.InternalError(c)
		return
	}
	resp.Success(c, logs)
}

func syncAllSiteAccounts(c *gin.Context) {
	safe.Go("site-sync-all", func() {
		sitesvc.SyncAllWithOptions(context.Background(), sitesync.SiteBatchOptions{Trigger: sitesync.SiteBatchTriggerManual})
	})
	resp.Success(c, nil)
}

func checkinAllSiteAccounts(c *gin.Context) {
	safe.Go("site-checkin-all", func() {
		sitesvc.CheckinAllWithOptions(context.Background(), sitesync.SiteBatchOptions{Trigger: sitesync.SiteBatchTriggerManual})
	})
	resp.Success(c, nil)
}

func getSiteLastSyncTime(c *gin.Context) {
	resp.Success(c, sitesvc.LastSyncAllTime())
}

func getSiteLastCheckinTime(c *gin.Context) {
	resp.Success(c, sitesvc.LastCheckinAllTime())
}

// getSiteBatchSummary 返回最近一次 sync/checkin 批次的失败原因分组与样例。
func getSiteBatchSummary(c *gin.Context) {
	phase := sitesync.SiteBatchPhase(c.Query("phase"))
	if phase != sitesync.SiteBatchPhaseCheckin && phase != sitesync.SiteBatchPhaseSync {
		phase = sitesync.SiteBatchPhaseSync
	}
	summary := sitesync.LatestBatchSummary(phase)
	if summary == nil {
		resp.Success(c, nil)
		return
	}
	resp.Success(c, summary)
}

func detectSitePlatform(c *gin.Context) {
	var request struct {
		URL string `json:"url" binding:"required"`
	}
	if err := c.ShouldBindJSON(&request); err != nil {
		resp.InvalidJSON(c)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	platform, defaultRouteType, resolvedBaseURL, err := sitesync.DetectPlatformInfo(ctx, request.URL)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	result := gin.H{"platform": platform}
	if defaultRouteType != "" {
		result["default_route_type"] = defaultRouteType
	}
	if resolvedBaseURL != "" {
		result["base_url"] = resolvedBaseURL
	}
	resp.Success(c, result)
}

func batchSite(c *gin.Context) {
	var req model.SiteBatchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.InvalidJSON(c)
		return
	}
	validActions := map[string]bool{
		"enable": true, "disable": true, "delete": true,
	}
	if !validActions[req.Action] {
		resp.Error(c, http.StatusBadRequest, "invalid action")
		return
	}
	if len(req.IDs) == 0 {
		resp.Error(c, http.StatusBadRequest, "ids is required")
		return
	}

	result, affected, err := op.SiteBatchApply(&req, sitesvc.DeleteSite, c.Request.Context())
	if err != nil {
		log.Errorf("failed to site batch apply: %v", err)
		resp.InternalError(c)
		return
	}
	projectSitesAsync(affected)
	resp.Success(c, result)
}

// projectSitesAsync 在后台逐个刷新站点投影，供批量操作成功后调用。
func projectSitesAsync(ids []int) {
	for _, id := range ids {
		siteID := id
		safe.Go("site-batch-project", func() {
			projCtx, projCancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer projCancel()
			if err := sitesvc.ProjectSite(projCtx, siteID); err != nil {
				log.Warnf("background ProjectSite failed (site=%d): %v", siteID, err)
			}
		})
	}
}

func batchEditSite(c *gin.Context) {
	var req model.SiteBatchEditRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.InvalidJSON(c)
		return
	}
	if len(req.IDs) == 0 {
		resp.Error(c, http.StatusBadRequest, "ids is required")
		return
	}
	req.AddTags = model.NormalizeSiteTags(req.AddTags)
	req.RemoveTags = model.NormalizeSiteTags(req.RemoveTags)
	if err := model.ValidateSiteTags(req.AddTags); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if len(req.AddTags) == 0 && len(req.RemoveTags) == 0 &&
		len(req.Upserts) == 0 && len(req.DeleteKeys) == 0 {
		resp.Error(c, http.StatusBadRequest, "nothing to edit")
		return
	}

	result, affected, err := op.SiteBatchEdit(&req, c.Request.Context())
	if err != nil {
		log.Errorf("failed to site batch edit: %v", err)
		resp.InternalError(c)
		return
	}
	projectSitesAsync(affected)
	resp.Success(c, result)
}

func getSiteAvailableModels(c *gin.Context) {
	idNum, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	models, err := op.SiteAvailableModels(idNum, c.Request.Context())
	if err != nil {
		log.Errorf("failed to site available models: %v", err)
		resp.InternalError(c)
		return
	}
	resp.Success(c, gin.H{"site_id": idNum, "models": models})
}

package sitesync

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/bestruirui/octopus/internal/apperror"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
)

// checkinDisabledMessages 站点侧关闭签到时的固定文案白名单（new-api 系
// fork 的 i18n 词条）。精确匹配防止把「账号已禁用」等真实失败误判为中性；
// 漏匹配只是仍显示失败（可见无害），过匹配是静默（ocr 复审裁决）。
var checkinDisabledMessages = map[string]struct{}{
	"签到功能未启用": {},
}

func isCheckinDisabledMessage(message string) bool {
	_, ok := checkinDisabledMessages[strings.TrimSpace(message)]
	return ok
}

func isAlreadyCheckedInMessage(message string) bool {
	lowered := strings.ToLower(strings.TrimSpace(message))
	if lowered == "" {
		return false
	}
	return strings.Contains(lowered, "already") ||
		strings.Contains(lowered, "already checked") ||
		strings.Contains(lowered, "already check") ||
		strings.Contains(lowered, "checked in today") ||
		strings.Contains(lowered, "already signed") ||
		strings.Contains(lowered, "repeat") ||
		strings.Contains(lowered, "duplicate") ||
		strings.Contains(lowered, "resubmit") ||
		strings.Contains(lowered, "re-submit") ||
		strings.Contains(message, "已签到") ||
		strings.Contains(message, "已经签到") ||
		strings.Contains(message, "签到过") ||
		strings.Contains(message, "重复签到") ||
		strings.Contains(message, "请勿重复") ||
		strings.Contains(message, "今日已签") ||
		strings.Contains(message, "已签过")
}

func syncAccountState(ctx context.Context, siteRecord *model.Site, account *model.SiteAccount) (*syncSnapshot, error) {
	if siteRecord == nil || account == nil {
		return nil, fmt.Errorf("site or account is nil")
	}
	switch siteRecord.Platform {
	case model.SitePlatformAnyRouter:
		return syncAnyRouter(ctx, siteRecord, account)
	case model.SitePlatformNewAPI, model.SitePlatformOneAPI, model.SitePlatformOneHub, model.SitePlatformDoneHub:
		return syncManagementPlatform(ctx, siteRecord, account)
	case model.SitePlatformSub2API:
		return syncSub2API(ctx, siteRecord, account)
	case model.SitePlatformAPI:
		return syncOfficialPlatform(ctx, siteRecord, account)
	default:
		return nil, newUnsupportedSitePlatformError(siteRecord.Platform)
	}
}

func checkinAccountState(ctx context.Context, siteRecord *model.Site, account *model.SiteAccount) (*model.SiteCheckinResult, string, error) {
	if siteRecord == nil || account == nil {
		return nil, "", fmt.Errorf("site or account is nil")
	}
	if siteRecord.ExternalCheckinURL != nil && strings.TrimSpace(*siteRecord.ExternalCheckinURL) != "" {
		return checkinExternal(ctx, siteRecord, account)
	}

	switch siteRecord.Platform {
	case model.SitePlatformDoneHub, model.SitePlatformSub2API, model.SitePlatformAPI:
		return &model.SiteCheckinResult{Status: model.SiteExecutionStatusSkipped, Message: "checkin is not supported by this platform"}, "", nil
	case model.SitePlatformAnyRouter:
		return checkinAnyRouter(ctx, siteRecord, account)
	case model.SitePlatformNewAPI, model.SitePlatformOneAPI, model.SitePlatformOneHub:
		accessToken, err := resolveManagedAccessToken(ctx, siteRecord, account)
		if err != nil {
			return nil, accessToken, err
		}
		payload, err := requestJSONWithManagedAccessToken(ctx, siteRecord, http.MethodPost, buildSiteURL(siteRecord.BaseURL, "/api/user/checkin"), nil, accessToken, account)
		if err != nil {
			lowered := strings.ToLower(err.Error())
			// 404（接口不存在）与 405（方法不允许）都说明该站点没有可用的
			// 签到接口：按 skipped 中性处理。405 用结构化状态码判断，避免
			// 消息内数字（如「余额 405」）误命中。
			if strings.Contains(lowered, "404") || strings.Contains(lowered, "not found") ||
				siteErrorStatusCode(err) == http.StatusNotFound || siteErrorStatusCode(err) == http.StatusMethodNotAllowed {
				return &model.SiteCheckinResult{Status: model.SiteExecutionStatusSkipped, Message: "checkin is not supported by this platform"}, accessToken, nil
			}
			return nil, accessToken, err
		}
		success := jsonBool(payload["success"])
		message := firstNonEmptyString(jsonString(payload["message"]), "checkin success")
		if success || isAlreadyCheckedInMessage(message) {
			return &model.SiteCheckinResult{Status: model.SiteExecutionStatusSuccess, Message: message, Reward: jsonString(nestedValue(payload, "data", "reward"))}, accessToken, nil
		}
		if isCheckinDisabledMessage(message) {
			return &model.SiteCheckinResult{Status: model.SiteExecutionStatusSkipped, Message: message}, accessToken, nil
		}
		return &model.SiteCheckinResult{Status: model.SiteExecutionStatusFailed, Message: message}, accessToken, nil
	default:
		return nil, "", newUnsupportedSitePlatformError(siteRecord.Platform)
	}
}

// checkinExternal 使用站点配置的外部签到 URL 执行通用 JSON 签到。
// 适用于未内置支持的新 API 类站点：POST 到自定义地址，解析 success/message/data.reward。
func checkinExternal(ctx context.Context, siteRecord *model.Site, account *model.SiteAccount) (*model.SiteCheckinResult, string, error) {
	endpoint := strings.TrimRight(strings.TrimSpace(*siteRecord.ExternalCheckinURL), "/")
	if endpoint == "" {
		return nil, "", fmt.Errorf("external checkin url is empty")
	}

	accessToken, err := resolveManagedAccessToken(ctx, siteRecord, account)
	if err != nil {
		accessToken = resolveDirectToken(account)
		if strings.TrimSpace(accessToken) == "" {
			return nil, "", fmt.Errorf("external check-in requires a usable credential")
		}
	}

	payload, err := requestJSONWithManagedAccessToken(ctx, siteRecord, http.MethodPost, endpoint, nil, accessToken, account)
	if err != nil {
		lowered := strings.ToLower(err.Error())
		if strings.Contains(lowered, "404") || strings.Contains(lowered, "not found") ||
			siteErrorStatusCode(err) == http.StatusNotFound || siteErrorStatusCode(err) == http.StatusMethodNotAllowed {
			return &model.SiteCheckinResult{Status: model.SiteExecutionStatusSkipped, Message: "checkin endpoint not found"}, accessToken, nil
		}
		return nil, accessToken, err
	}

	success := jsonBool(payload["success"])
	message := firstNonEmptyString(jsonString(payload["message"]), "checkin success")
	if success || isAlreadyCheckedInMessage(message) {
		return &model.SiteCheckinResult{Status: model.SiteExecutionStatusSuccess, Message: message, Reward: jsonString(nestedValue(payload, "data", "reward"))}, accessToken, nil
	}
	if isCheckinDisabledMessage(message) {
		return &model.SiteCheckinResult{Status: model.SiteExecutionStatusSkipped, Message: message}, accessToken, nil
	}
	return &model.SiteCheckinResult{Status: model.SiteExecutionStatusFailed, Message: message}, accessToken, nil
}

func syncManagementPlatform(ctx context.Context, siteRecord *model.Site, account *model.SiteAccount) (*syncSnapshot, error) {
	if account.CredentialType == model.SiteCredentialTypeAPIKey {
		return syncWithDirectToken(ctx, siteRecord, account, resolveDirectToken(account), "manual")
	}

	accessToken, err := resolveManagedAccessToken(ctx, siteRecord, account)
	if err != nil {
		return nil, err
	}

	tokens, err := fetchManagementTokens(ctx, siteRecord, account, accessToken)
	if err != nil && account.CredentialType == model.SiteCredentialTypeUsernamePassword && account.SessionCookieEncrypted != "" && shouldTryAlternativeManagedAuth(err) {
		account.SessionCookieEncrypted = ""
		accessToken, err = loginManagedSession(ctx, siteRecord, account)
		if err == nil {
			tokens, err = fetchManagementTokens(ctx, siteRecord, account, accessToken)
		}
	}
	if err != nil {
		return nil, err
	}
	groups, err := fetchManagementGroups(ctx, siteRecord, account, accessToken)
	if err != nil {
		groups = nil
	}
	if len(tokens) == 0 && strings.TrimSpace(account.APIKey) != "" {
		tokens = append(tokens, model.SiteToken{Name: "default", Token: strings.TrimSpace(account.APIKey), GroupKey: model.SiteDefaultGroupKey, GroupName: model.SiteDefaultGroupName, Enabled: true, Source: "fallback", IsDefault: true})
	}
	if len(tokens) == 0 {
		return nil, newNoAvailableKeyError()
	}

	groups = mergeSiteGroups(groups, tokens)
	groupResultMap := make(map[string]siteGroupSyncResult, len(groups))
	for _, group := range groups {
		groupResultMap[model.NormalizeSiteGroupKey(group.GroupKey)] = siteGroupSyncResult{
			GroupKey:        model.NormalizeSiteGroupKey(group.GroupKey),
			GroupName:       group.Name,
			Multiplier:      group.Multiplier,
			MultiplierKnown: group.MultiplierKnown,
		}
	}
	groupTokens := pickModelTokensByGroup(tokens)
	sessionModelsLoaded := false
	var cachedSessionModels []string
	var cachedSessionModelsErr error
	loadSessionModels := func() ([]string, error) {
		if sessionModelsLoaded {
			return cachedSessionModels, cachedSessionModelsErr
		}
		sessionModelsLoaded = true
		cachedSessionModels, cachedSessionModelsErr = fetchManagedSessionModels(ctx, siteRecord, account, accessToken)
		return cachedSessionModels, cachedSessionModelsErr
	}
	sessionDetectionsLoaded := false
	var cachedSessionDetections map[string]siteModelRouteDetection
	loadSessionDetections := func() map[string]siteModelRouteDetection {
		if sessionDetectionsLoaded {
			return cachedSessionDetections
		}
		sessionDetectionsLoaded = true
		sessionModels, err := loadSessionModels()
		if err != nil || len(sessionModels) == 0 {
			return nil
		}
		cachedSessionDetections = detectManagedExplicitGroupRoutes(ctx, siteRecord, account, accessToken, sessionModels)
		return cachedSessionDetections
	}
	sessionFallbackFetcher := func(token model.SiteToken) (siteModelFetchResult, error) {
		sessionModels, sessionErr := loadSessionModels()
		if sessionErr != nil {
			return siteModelFetchResult{message: "获取会话模型列表失败，本次保留历史模型"}, sessionErr
		}
		if len(sessionModels) == 0 {
			return siteModelFetchResult{source: siteModelSourceSyncFallback, authoritative: true, message: "上游当前没有可用模型"}, nil
		}
		return filterSessionFallbackModelsByGroup(sessionModels, token.GroupKey, loadSessionDetections()), nil
	}
	siteModels, tokenGroupResults := syncSiteModelsByGroup(
		ctx,
		siteRecord,
		account,
		accessToken,
		groupTokens,
		firstManagedPlatformUserID(account),
		siteModelSourceSync,
		func(token model.SiteToken, allowGlobalFallback bool) (siteModelFetchResult, error) {
			if siteRecord.Platform == model.SitePlatformNewAPI {
				return fetchManagementModels(ctx, siteRecord, account, accessToken, token, sessionFallbackFetcher)
			}
			models, err := dedupedFetchModelsForSiteToken(ctx, siteRecord, account, token)
			message := "上游当前没有可用模型"
			if len(models) > 0 {
				message = fmt.Sprintf("同步到 %d 个模型", len(models))
			}
			return siteModelFetchResult{names: models, source: siteModelSourceSync, authoritative: err == nil, message: message}, err
		},
	)
	siteModels = expandExplicitGroupModelsToGroups(siteModels, groups, tokens)
	groupResults := finalizeSiteGroupSyncResults(account, groups, tokens, siteModels, tokenGroupResults)
	mergeSiteGroupMultiplierMetadata(groupResults, groupResultMap)
	status := buildSyncSnapshotStatus(groupResults)
	balance, balanceUsed, todayIncome, balanceObserved := fetchSiteAccountBalance(ctx, siteRecord, account, accessToken, firstManagedPlatformUserID(account))
	message := buildSyncSnapshotMessage(groupResults)
	snapshot := &syncSnapshot{accessToken: accessToken, groups: groups, tokens: tokens, models: siteModels, groupResults: groupResults, status: status, balance: balance, balanceUsed: balanceUsed, todayIncome: todayIncome, balanceObserved: balanceObserved, message: message}
	if status == model.SiteExecutionStatusFailed {
		return snapshot, buildSyncSnapshotFailure(groupResults)
	}
	return snapshot, nil
}

func syncSub2API(ctx context.Context, siteRecord *model.Site, account *model.SiteAccount) (*syncSnapshot, error) {
	if account.CredentialType == model.SiteCredentialTypeUsernamePassword {
		return nil, fmt.Errorf("sub2api does not support username/password login")
	}
	if account.CredentialType == model.SiteCredentialTypeAPIKey {
		return syncWithDirectToken(ctx, siteRecord, account, resolveDirectToken(account), "manual")
	}

	accessToken, err := ensureFreshSub2APIAccessToken(ctx, siteRecord, account, false)
	if err != nil {
		return nil, err
	}
	snapshot, err := syncSub2APIWithAccessToken(ctx, siteRecord, account, accessToken)
	if err != nil && shouldRetrySub2APIAfterRefresh(err, account) {
		refreshedToken, refreshErr := ensureFreshSub2APIAccessToken(ctx, siteRecord, account, true)
		if refreshErr == nil && stripBearerPrefix(refreshedToken) != stripBearerPrefix(accessToken) {
			return syncSub2APIWithAccessToken(ctx, siteRecord, account, refreshedToken)
		}
	}
	return snapshot, err
}

func syncSub2APIWithAccessToken(ctx context.Context, siteRecord *model.Site, account *model.SiteAccount, accessToken string) (*syncSnapshot, error) {
	accessToken = stripBearerPrefix(accessToken)
	if accessToken == "" {
		return nil, newAccessTokenRequiredError()
	}
	tokens, err := fetchSub2APITokens(ctx, siteRecord, account, accessToken)
	if err != nil {
		return nil, err
	}
	if len(tokens) == 0 && strings.TrimSpace(account.APIKey) != "" {
		tokens = append(tokens, model.SiteToken{Name: "default", Token: strings.TrimSpace(account.APIKey), GroupKey: model.SiteDefaultGroupKey, GroupName: model.SiteDefaultGroupName, Enabled: true, Source: "fallback", IsDefault: true})
	}
	if len(tokens) == 0 {
		return nil, apperror.New(apperror.CodeSiteSub2APIAPIKeyRequired, "sub2api sync requires an API key; create a key on the site and sync again")
	}

	groups, err := fetchSub2APIGroups(ctx, siteRecord, account, accessToken, tokens)
	if err != nil {
		groups = nil
	}
	groups = mergeSiteGroups(groups, tokens)
	groupResultMap := make(map[string]siteGroupSyncResult, len(groups))
	for _, group := range groups {
		groupResultMap[model.NormalizeSiteGroupKey(group.GroupKey)] = siteGroupSyncResult{
			GroupKey:        model.NormalizeSiteGroupKey(group.GroupKey),
			GroupName:       group.Name,
			Multiplier:      group.Multiplier,
			MultiplierKnown: group.MultiplierKnown,
		}
	}
	siteModels, tokenGroupResults := syncSiteModelsByGroup(
		ctx,
		siteRecord,
		account,
		accessToken,
		pickModelTokensByGroup(tokens),
		0,
		siteModelSourceSync,
		func(token model.SiteToken, allowGlobalFallback bool) (siteModelFetchResult, error) {
			models, err := dedupedFetchModelsForSiteToken(ctx, siteRecord, account, token)
			message := "上游当前没有可用模型"
			if len(models) > 0 {
				message = fmt.Sprintf("同步到 %d 个模型", len(models))
			}
			return siteModelFetchResult{names: models, source: siteModelSourceSync, authoritative: err == nil, message: message}, err
		},
	)
	siteModels = expandExplicitGroupModelsToGroups(siteModels, groups, tokens)
	groupResults := finalizeSiteGroupSyncResults(account, groups, tokens, siteModels, tokenGroupResults)
	mergeSiteGroupMultiplierMetadata(groupResults, groupResultMap)
	status := buildSyncSnapshotStatus(groupResults)
	balance, balanceUsed, todayIncome, balanceObserved := fetchSiteAccountBalance(ctx, siteRecord, account, accessToken, 0)
	snapshot := &syncSnapshot{accessToken: accessToken, groups: groups, tokens: tokens, models: siteModels, groupResults: groupResults, status: status, balance: balance, balanceUsed: balanceUsed, todayIncome: todayIncome, balanceObserved: balanceObserved, message: buildSyncSnapshotMessage(groupResults)}
	if status == model.SiteExecutionStatusFailed {
		return snapshot, buildSyncSnapshotFailure(groupResults)
	}
	return snapshot, nil
}

func syncOfficialPlatform(ctx context.Context, siteRecord *model.Site, account *model.SiteAccount) (*syncSnapshot, error) {
	return syncWithDirectToken(ctx, siteRecord, account, resolveDirectToken(account), "manual")
}

func syncWithDirectToken(ctx context.Context, siteRecord *model.Site, account *model.SiteAccount, token string, source string) (*syncSnapshot, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, newDirectTokenRequiredError()
	}
	models, err := dedupedFetchModelsForSiteToken(ctx, siteRecord, account, model.SiteToken{Token: token, GroupKey: model.SiteDefaultGroupKey, GroupName: model.SiteDefaultGroupName, Enabled: true})
	groupToken := model.SiteToken{Name: "default", Token: token, GroupKey: model.SiteDefaultGroupKey, GroupName: model.SiteDefaultGroupName, Enabled: true, Source: source, IsDefault: true}
	siteModels := buildSiteModels(models, model.SiteDefaultGroupKey, source)
	siteModels = applyDetectedRoutesToSiteModels(
		ctx,
		siteRecord,
		account,
		token,
		groupToken,
		firstManagedPlatformUserID(account),
		siteModels,
	)
	baseGroupResult := siteGroupSyncResult{
		GroupKey:      model.SiteDefaultGroupKey,
		GroupName:     model.SiteDefaultGroupName,
		HasKey:        true,
		Authoritative: err == nil,
		ModelCount:    len(siteModels),
	}
	if err != nil {
		baseGroupResult.Status = siteGroupSyncStatusFailed
		baseGroupResult.Message = err.Error()
	} else if len(siteModels) > 0 {
		baseGroupResult.Status = siteGroupSyncStatusSynced
		baseGroupResult.Message = fmt.Sprintf("同步到 %d 个模型", len(siteModels))
	} else {
		baseGroupResult.Status = siteGroupSyncStatusEmpty
		baseGroupResult.Message = "上游当前没有可用模型"
	}
	groupResults := finalizeSiteGroupSyncResults(account, []model.SiteUserGroup{{GroupKey: model.SiteDefaultGroupKey, Name: model.SiteDefaultGroupName}}, []model.SiteToken{groupToken}, siteModels, []siteGroupSyncResult{{
		GroupKey:      baseGroupResult.GroupKey,
		GroupName:     baseGroupResult.GroupName,
		HasKey:        baseGroupResult.HasKey,
		Status:        baseGroupResult.Status,
		Authoritative: baseGroupResult.Authoritative,
		ModelCount:    baseGroupResult.ModelCount,
		Message:       baseGroupResult.Message,
	}})
	status := buildSyncSnapshotStatus(groupResults)
	snapshot := &syncSnapshot{
		accessToken:  strings.TrimSpace(account.AccessToken),
		groups:       []model.SiteUserGroup{{GroupKey: model.SiteDefaultGroupKey, Name: model.SiteDefaultGroupName}},
		tokens:       []model.SiteToken{groupToken},
		models:       siteModels,
		groupResults: groupResults,
		status:       status,
		message:      buildSyncSnapshotMessage(groupResults),
	}
	if err != nil || status == model.SiteExecutionStatusFailed {
		return snapshot, buildSyncSnapshotFailure(groupResults)
	}
	return snapshot, nil
}

func resolveManagedAccessToken(ctx context.Context, siteRecord *model.Site, account *model.SiteAccount) (string, error) {
	switch account.CredentialType {
	case model.SiteCredentialTypeCookie:
		return decryptManagedSessionCookie(account)
	case model.SiteCredentialTypeAccessToken:
		if strings.TrimSpace(account.AccessToken) != "" {
			return strings.TrimSpace(account.AccessToken), nil
		}
		return decryptManagedSessionCookie(account)
	}
	if account.CredentialType != model.SiteCredentialTypeUsernamePassword {
		return "", fmt.Errorf("managed access token is not available for credential type %s", account.CredentialType)
	}
	if account.SessionCookieEncrypted != "" {
		return decryptManagedSessionCookie(account)
	}
	return loginManagedSession(ctx, siteRecord, account)
}

func decryptManagedSessionCookie(account *model.SiteAccount) (string, error) {
	if account == nil || account.SessionCookieEncrypted == "" {
		return "", newAccessTokenRequiredError()
	}
	cookie, err := op.DecryptSecret(account.SessionCookieEncrypted)
	if err != nil {
		return "", fmt.Errorf("decrypt site session cookie: %w", err)
	}
	if strings.TrimSpace(cookie) == "" {
		return "", newAccessTokenRequiredError()
	}
	return strings.TrimSpace(cookie), nil
}

func loginManagedSession(ctx context.Context, siteRecord *model.Site, account *model.SiteAccount) (string, error) {
	payload, cookieHeader, err := anyRouterRequestJSONWithCookieScope(
		ctx,
		siteRecord,
		http.MethodPost,
		buildSiteURL(siteRecord.BaseURL, "/api/user/login"),
		buildSiteURL(siteRecord.BaseURL, "/api/"),
		map[string]any{"username": account.Username, "password": account.Password},
		map[string]string{"X-Requested-With": "XMLHttpRequest"},
		account,
	)
	if err != nil {
		return "", err
	}
	if !jsonBool(payload["success"]) {
		return "", newSiteLoginFailedError(firstNonEmptyString(jsonString(payload["message"]), "login failed"))
	}

	token := jsonString(payload["data"])
	if token == "" {
		if dataMap, ok := payload["data"].(map[string]any); ok {
			token = firstNonEmptyString(jsonString(dataMap["token"]), jsonString(dataMap["access_token"]), jsonString(dataMap["accessToken"]))
		}
	}
	if token == "" {
		token = firstNonEmptyString(jsonString(payload["token"]), jsonString(payload["access_token"]), jsonString(payload["accessToken"]))
	}
	if token == "" && anyRouterHasUsableSessionCookie(cookieHeader) {
		token = cookieHeader
	}
	if token == "" {
		if _, ok := verificationBrowserTransportFromContext(ctx); ok {
			return "", nil
		}
	}
	if token == "" {
		return "", newSiteLoginTokenMissingError()
	}
	return token, nil
}

func resolveDirectToken(account *model.SiteAccount) string {
	if account == nil {
		return ""
	}
	switch account.CredentialType {
	case model.SiteCredentialTypeAPIKey:
		return strings.TrimSpace(account.APIKey)
	case model.SiteCredentialTypeAccessToken:
		return strings.TrimSpace(account.AccessToken)
	}
	if strings.TrimSpace(account.APIKey) != "" {
		return strings.TrimSpace(account.APIKey)
	}
	return strings.TrimSpace(account.AccessToken)
}

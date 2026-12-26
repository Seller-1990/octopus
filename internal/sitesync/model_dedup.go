package sitesync

import (
	"context"
	"strconv"
	"strings"
	"sync"

	"github.com/bestruirui/octopus/internal/model"
)

type inflightModelFetch struct {
	done   chan struct{}
	models *[]string
	err    error
}

type modelFetchDeduper struct {
	mu       sync.Mutex
	inflight map[string]*inflightModelFetch
	round    map[string][]string
}

var activeModelFetchDeduper = &modelFetchDeduper{
	inflight: make(map[string]*inflightModelFetch),
	round:    make(map[string][]string),
}

func siteModelFetchCacheKey(siteRecord *model.Site, account *model.SiteAccount, token model.SiteToken) string {
	baseURL := ""
	platform := model.SitePlatform("")
	revision := int64(0)
	if siteRecord != nil {
		baseURL = strings.TrimRight(strings.TrimSpace(siteRecord.BaseURL), "/")
		platform = siteRecord.Platform
	}
	if account != nil {
		revision = account.CredentialRevision
	}
	return strings.Join([]string{
		platformKeyForCache(platform),
		baseURL,
		model.NormalizeSiteGroupKey(token.GroupKey),
		model.NormalizeSiteSyncTokenValueForPlatform(platform, token.Token),
		strconv.FormatInt(revision, 10),
	}, "\x00")
}

func platformKeyForCache(platform model.SitePlatform) string {
	if platform == "" {
		return "unknown"
	}
	return string(platform)
}

func (d *modelFetchDeduper) fetch(
	ctx context.Context,
	siteRecord *model.Site,
	account *model.SiteAccount,
	token model.SiteToken,
	fetcher func(context.Context) ([]string, error),
) ([]string, error) {
	if d == nil || fetcher == nil {
		return nil, nil
	}
	key := siteModelFetchCacheKey(siteRecord, account, token)
	d.mu.Lock()
	if cached, ok := d.round[key]; ok {
		d.mu.Unlock()
		return append([]string(nil), cached...), nil
	}
	if call, ok := d.inflight[key]; ok {
		d.mu.Unlock()
		select {
		case <-call.done:
			return append([]string(nil), *call.models...), call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &inflightModelFetch{done: make(chan struct{})}
	d.inflight[key] = call
	d.mu.Unlock()

	models, err := fetcher(ctx)
	d.mu.Lock()
	call.models = &models
	call.err = err
	if err == nil {
		d.round[key] = models
	}
	delete(d.inflight, key)
	d.mu.Unlock()
	close(call.done)
	return append([]string(nil), models...), err
}

func (d *modelFetchDeduper) beginRound() func() {
	if d == nil {
		return func() {}
	}
	d.mu.Lock()
	d.round = make(map[string][]string)
	d.mu.Unlock()
	return func() {
		d.mu.Lock()
		d.round = make(map[string][]string)
		d.mu.Unlock()
	}
}

func withModelFetchDeduper(ctx context.Context) (context.Context, func()) {
	endRound := activeModelFetchDeduper.beginRound()
	return context.WithValue(ctx, modelFetchDeduperContextKey{}, activeModelFetchDeduper), endRound
}

type modelFetchDeduperContextKey struct{}

func dedupedFetchModelsForSiteToken(
	ctx context.Context,
	siteRecord *model.Site,
	account *model.SiteAccount,
	token model.SiteToken,
) ([]string, error) {
	deduper, _ := ctx.Value(modelFetchDeduperContextKey{}).(*modelFetchDeduper)
	if deduper == nil {
		return fetchModelsForSiteToken(ctx, siteRecord, account, token)
	}
	return deduper.fetch(ctx, siteRecord, account, token, func(fetchCtx context.Context) ([]string, error) {
		return fetchModelsForSiteToken(fetchCtx, siteRecord, account, token)
	})
}

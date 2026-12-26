package task

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bestruirui/octopus/internal/site"
	"github.com/bestruirui/octopus/internal/sitesync"
	"github.com/bestruirui/octopus/internal/utils/log"
)

var (
	siteSyncGlobalWorkers     = 4
	siteSyncPerHostWorkers    = 2
	siteSyncAccountTimeout    = 2 * time.Minute
	siteSyncInterAccountDelay = 500 * time.Millisecond
)

var siteSyncSubsetActive = struct {
	sync.Mutex
	key string
}{}

func TryStartSiteSyncSubset(accountIDs []int) (string, bool) {
	key := siteSyncSubsetBatchKey(accountIDs)
	siteSyncSubsetActive.Lock()
	defer siteSyncSubsetActive.Unlock()
	if siteSyncSubsetActive.key != "" {
		return siteSyncSubsetActive.key, false
	}
	siteSyncSubsetActive.key = key
	return key, true
}

func FinishSiteSyncSubset(key string) {
	siteSyncSubsetActive.Lock()
	if siteSyncSubsetActive.key == key {
		siteSyncSubsetActive.key = ""
	}
	siteSyncSubsetActive.Unlock()
}

func siteSyncSubsetBatchKey(accountIDs []int) string {
	ids := append([]int(nil), accountIDs...)
	sort.Ints(ids)
	parts := make([]string, len(ids))
	for index, id := range ids {
		parts[index] = strconv.Itoa(id)
	}
	return strings.Join(parts, ",")
}

func SiteSyncSubsetRunning() bool {
	siteSyncSubsetActive.Lock()
	defer siteSyncSubsetActive.Unlock()
	return siteSyncSubsetActive.key != ""
}

func ActiveSubsetBatchKey() string {
	siteSyncSubsetActive.Lock()
	defer siteSyncSubsetActive.Unlock()
	return siteSyncSubsetActive.key
}

var (
	siteSyncInFlightGlobal atomic.Int32
	siteSyncInFlightHosts  = struct {
		sync.Mutex
		counts map[string]int
		max    map[string]int
	}{counts: make(map[string]int), max: make(map[string]int)}
)

type siteSyncJob struct {
	accountID int
	host      string
}

type siteSyncHostLimiter struct {
	mu      sync.Mutex
	active  map[string]int
	pending map[string][]chan struct{}
	limit   int
}

func newSiteSyncHostLimiter(limit int) *siteSyncHostLimiter {
	if limit <= 0 {
		limit = siteSyncPerHostWorkers
	}
	return &siteSyncHostLimiter{
		active:  make(map[string]int),
		pending: make(map[string][]chan struct{}),
		limit:   limit,
	}
}

func (l *siteSyncHostLimiter) acquire(ctx context.Context, host string) bool {
	if host == "" || l.limit <= 1 {
		return true
	}
	l.mu.Lock()
	if l.active[host] < l.limit {
		l.active[host]++
		l.mu.Unlock()
		return true
	}
	release := make(chan struct{})
	l.pending[host] = append(l.pending[host], release)
	l.mu.Unlock()
	select {
	case <-release:
		return true
	case <-ctx.Done():
		l.mu.Lock()
		for index, waiting := range l.pending[host] {
			if waiting == release {
				l.pending[host] = append(l.pending[host][:index], l.pending[host][index+1:]...)
				break
			}
		}
		l.mu.Unlock()
		return false
	}
}

func (l *siteSyncHostLimiter) release(host string) {
	if host == "" || l.limit <= 1 {
		return
	}
	l.mu.Lock()
	if l.active[host] > 0 {
		l.active[host]--
	}
	if len(l.pending[host]) > 0 && l.active[host] < l.limit {
		next := l.pending[host][0]
		l.pending[host] = l.pending[host][1:]
		l.active[host]++
		close(next)
	}
	l.mu.Unlock()
}

func waitSiteSyncDelay(ctx context.Context, delay time.Duration) bool {
	if delay <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func trackSiteSyncStart(host string) {
	current := siteSyncInFlightGlobal.Add(1)
	for {
		peak := siteSyncMaxGlobal.Load()
		if current <= peak || siteSyncMaxGlobal.CompareAndSwap(peak, current) {
			break
		}
	}
	if host == "" {
		return
	}
	siteSyncInFlightHosts.Lock()
	siteSyncInFlightHosts.counts[host]++
	count := siteSyncInFlightHosts.counts[host]
	if count > siteSyncInFlightHosts.max[host] {
		siteSyncInFlightHosts.max[host] = count
	}
	siteSyncInFlightHosts.Unlock()
}

func trackSiteSyncEnd(host string) {
	siteSyncInFlightGlobal.Add(-1)
	if host == "" {
		return
	}
	siteSyncInFlightHosts.Lock()
	if siteSyncInFlightHosts.counts[host] > 0 {
		siteSyncInFlightHosts.counts[host]--
	}
	siteSyncInFlightHosts.Unlock()
}

var siteSyncMaxGlobal atomic.Int32

func resetSiteSyncConcurrencyMetrics() {
	siteSyncMaxGlobal.Store(0)
	siteSyncInFlightHosts.Lock()
	siteSyncInFlightHosts.max = make(map[string]int)
	siteSyncInFlightHosts.Unlock()
}

func siteSyncObservedMaxGlobal() int {
	return int(siteSyncMaxGlobal.Load())
}

func siteSyncObservedMaxHost(host string) int {
	siteSyncInFlightHosts.Lock()
	defer siteSyncInFlightHosts.Unlock()
	return siteSyncInFlightHosts.max[host]
}

type siteSyncRunHooks struct {
	start func(host string)
	end   func(host string)
}

func RunSiteSyncAccountsWithHooks(ctx context.Context, accountIDs []int, hooks siteSyncRunHooks) sitesync.SiteBatchSummary {
	infos := sitesync.SiteBatchAccountInfos(ctx, accountIDs)
	if accountIDs == nil {
		infos = sitesync.SiteBatchEligibleAccountInfos(ctx)
	}
	jobs := make([]siteSyncJob, 0, len(infos))
	quarantined := 0
	for _, info := range infos {
		if info.Quarantined {
			quarantined++
			continue
		}
		jobs = append(jobs, siteSyncJob{accountID: info.AccountID, host: info.Host})
	}
	summary := sitesync.NewBatchSummary(sitesync.SiteBatchPhaseSync, sitesync.SiteBatchOptions{Trigger: sitesync.SiteBatchTriggerManual}, len(infos))
	summary.QuarantinedSkipped = quarantined
	defer summary.EmitLog()
	summary.RecordQuarantinedSkips(quarantined)
	if len(jobs) == 0 {
		if hooks.start == nil {
			sitesync.MarkSyncAllTimeNow()
		}
		return *summary
	}
	workers := min(max(siteSyncGlobalWorkers, 1), len(jobs))
	limiter := newSiteSyncHostLimiter(siteSyncPerHostWorkers)
	jobsChan := make(chan siteSyncJob)
	var wg sync.WaitGroup
	var mu sync.Mutex
	sawSyncedAccount := false

	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobsChan {
				if ctx.Err() != nil {
					summary.RecordSkip(ctx.Err(), 1)
					continue
				}
				if !waitSiteSyncDelay(ctx, siteSyncInterAccountDelay) {
					summary.RecordSkip(ctx.Err(), 1)
					continue
				}
				if !limiter.acquire(ctx, job.host) {
					summary.RecordSkip(ctx.Err(), 1)
					continue
				}
				if hooks.start != nil {
					hooks.start(job.host)
				}
				accountCtx, cancel := context.WithTimeout(ctx, siteSyncAccountTimeout)
				result, err := sitesync.SyncAccountInternal(accountCtx, job.accountID, false)
				cancel()
				if hooks.end != nil {
					hooks.end(job.host)
				}
				limiter.release(job.host)
				mu.Lock()
				if err != nil {
					summary.RecordFailure(job.accountID, err)
				} else {
					sawSyncedAccount = true
					summary.RecordResult(job.accountID, result)
				}
				mu.Unlock()
			}
		}()
	}

	submitted := 0
	for _, job := range jobs {
		select {
		case <-ctx.Done():
			summary.MarkCanceled(ctx.Err())
			summary.RecordSkip(ctx.Err(), len(jobs)-submitted)
			close(jobsChan)
			wg.Wait()
			return *summary
		case jobsChan <- job:
			submitted++
		}
	}
	close(jobsChan)
	wg.Wait()
	if sawSyncedAccount {
		if err := sitesync.RunCatalogSync(ctx); err != nil {
			log.Warnf("batch catalog sync after site sync failed: %v", err)
		}
	}
	if hooks.start == nil {
		sitesync.MarkSyncAllTimeNow()
	}
	return *summary
}

func RunSiteSyncAccounts(ctx context.Context, accountIDs []int) sitesync.SiteBatchSummary {
	return RunSiteSyncAccountsWithHooks(ctx, accountIDs, siteSyncRunHooks{
		start: trackSiteSyncStart,
		end:   trackSiteSyncEnd,
	})
}

func SiteSyncTask() {
	log.Debugf("site sync task started")
	startTime := time.Now()
	defer func() {
		log.Debugf("site sync task finished, update time: %s", time.Since(startTime))
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
	defer cancel()
	RunSiteSyncAccounts(ctx, nil)
}

func SiteCheckinTask() {
	log.Debugf("site checkin task started")
	startTime := time.Now()
	defer func() {
		log.Debugf("site checkin task finished, update time: %s", time.Since(startTime))
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
	defer cancel()
	site.CheckinAll(ctx)
}

func Sub2APIRefreshTask() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	summary, err := site.RefreshDueSub2APIAccounts(ctx, 4)
	if err != nil {
		log.Warnf("sub2api refresh task failed: %v", err)
		return
	}
	log.Debugf("sub2api refresh task finished: selected=%d succeeded=%d failed=%d", summary.Selected, summary.Succeeded, summary.Failed)
}

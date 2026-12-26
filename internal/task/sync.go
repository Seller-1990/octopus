package task

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bestruirui/octopus/internal/helper"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/utils/diff"
	"github.com/bestruirui/octopus/internal/utils/log"
	"github.com/bestruirui/octopus/internal/utils/xstrings"
)

const (
	channelFetchConcurrency   = 8
	channelFetchTimeout       = 5 * time.Minute
	channelPostProcessTimeout = 5 * time.Minute
)

// 写于任务 goroutine、读于 HTTP handler goroutine，必须用 atomic 避免数据竞争。
var lastSyncModelsTime atomic.Pointer[time.Time]

func init() {
	now := time.Now()
	lastSyncModelsTime.Store(&now)
}

type channelFetchResult struct {
	channel model.Channel
	models  []string
	err     error
}

func fetchChannelsConcurrently(ctx context.Context, channels []model.Channel, concurrency int) []channelFetchResult {
	if concurrency <= 0 {
		concurrency = channelFetchConcurrency
	}
	results := make([]channelFetchResult, len(channels))
	jobs := make(chan int)
	var workers sync.WaitGroup
	for range min(concurrency, len(channels)) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for index := range jobs {
				channel := channels[index]
				fetchCtx, cancel := context.WithTimeout(ctx, channelFetchTimeout)
				models, err := helper.FetchModels(fetchCtx, channel)
				cancel()
				results[index] = channelFetchResult{channel: channel, models: models, err: err}
			}
		}()
	}
	for index := range channels {
		jobs <- index
	}
	close(jobs)
	workers.Wait()
	return results
}

// applyChannelFetchResult 在主 goroutine 串行完成 DB/缓存合并，避免并发写 channelCache/llmModelCache。
func applyChannelFetchResult(ctx context.Context, result channelFetchResult, seenTotalNewModels map[string]struct{}, totalNewModels *[]string) {
	channel := result.channel
	if result.err != nil {
		log.Warnf("failed to fetch models for channel %s: %v", channel.Name, result.err)
		return
	}
	oldModels := xstrings.SplitTrimCompact(",", channel.Model)
	newModels := xstrings.TrimCompact(result.models)
	if len(newModels) == 0 {
		// 上游「明确返回空列表」也可能只是空响应/权限异常:全部撤模需要非空列表证据,
		// 空列表只告警不删,历史模型与路由保持不变;部分撤模(列表非空)不受影响。
		log.Warnf("channel %s upstream returned an empty model list; keeping existing models and routes", channel.Name)
		return
	}
	for _, modelName := range newModels {
		modelName = strings.ToLower(strings.TrimSpace(modelName))
		if modelName == "" {
			continue
		}
		if _, ok := seenTotalNewModels[modelName]; ok {
			continue
		}
		seenTotalNewModels[modelName] = struct{}{}
		*totalNewModels = append(*totalNewModels, modelName)
	}
	deletedModels, addedModels := diff.Diff(oldModels, newModels)
	if len(deletedModels) > 0 || len(addedModels) > 0 {
		fetchModelStr := strings.Join(newModels, ",")
		if _, err := op.ChannelUpdate(&model.ChannelUpdateRequest{
			ID:    channel.ID,
			Model: &fetchModelStr,
		}, ctx); err != nil {
			log.Errorf("failed to update channel %s: %v", channel.Name, err)
			return
		}
	}
	// 批量删除消失的模型对应的 GroupItem
	if len(deletedModels) > 0 {
		log.Infof("deleted channel %s models: %v", channel.Name, deletedModels)
		keys := make([]model.GroupIDAndLLMName, len(deletedModels))
		for i, modelName := range deletedModels {
			keys[i] = model.GroupIDAndLLMName{ChannelID: channel.ID, ModelName: modelName}
		}
		if err := op.GroupItemBatchDelByChannelAndModels(keys, ctx); err != nil {
			log.Errorf("failed to batch delete group items for channel %s: %v", channel.Name, err)
		}
	}
	runSyncChannelPostProcess(ctx, &channel, newModels)
}

// runSyncChannelPostProcess 将价格、延迟探测、自动建组拆成独立预算，
// 各阶段串行执行（同一渠道的缓存/DB 写入不并发），前序阶段超时或失败不吞掉后续阶段。
func runSyncChannelPostProcess(ctx context.Context, channel *model.Channel, newModels []string) {
	runChannelPostProcessStage(ctx, channelPostProcessTimeout, func(stageCtx context.Context) {
		modelArray := xstrings.SplitTrimCompactUnique(",", strings.Join(newModels, ","), channel.CustomModel)
		if err := helper.LLMPriceAddToDB(modelArray, stageCtx); err != nil {
			log.Warnf("failed to add models price for channel %s: %v", channel.Name, err)
		}
	})
	runChannelPostProcessStage(ctx, channelPostProcessTimeout, func(stageCtx context.Context) {
		helper.ChannelBaseUrlDelayUpdate(channel, stageCtx)
	})
	runChannelPostProcessStage(ctx, channelPostProcessTimeout, func(stageCtx context.Context) {
		helper.ChannelAutoGroup(channel, stageCtx)
	})
}

func runChannelPostProcessStage(parent context.Context, timeout time.Duration, stage func(context.Context)) {
	stageCtx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	stage(stageCtx)
}

// SyncModelsTask 同步模型任务
func SyncModelsTask() {
	log.Debugf("sync models task started")
	startTime := time.Now()
	defer func() {
		log.Debugf("sync models task finished, sync time: %s", time.Since(startTime))
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	channels, err := op.ChannelList(ctx)
	if err != nil {
		log.Errorf("failed to list channels: %v", err)
		return
	}
	autoSyncChannels := make([]model.Channel, 0, len(channels))
	for _, channel := range channels {
		if channel.AutoSync {
			autoSyncChannels = append(autoSyncChannels, channel)
		}
	}
	results := fetchChannelsConcurrently(ctx, autoSyncChannels, channelFetchConcurrency)
	totalNewModels := make([]string, 0, 128)
	seenTotalNewModels := make(map[string]struct{}, 128)
	for _, result := range results {
		applyChannelFetchResult(ctx, result, seenTotalNewModels, &totalNewModels)
	}
	runChannelPostProcessStage(ctx, channelPostProcessTimeout, func(stageCtx context.Context) {
		if err := helper.LLMPriceAddToDB(totalNewModels, stageCtx); err != nil {
			log.Errorf("failed to add models price: %v", err)
		}
	})
	llmPrice, err := op.LLMList(ctx)
	if err != nil {
		log.Errorf("failed to list models price: %v", err)
		return
	}
	llmPriceNames := make([]string, 0, len(llmPrice))
	for _, price := range llmPrice {
		llmPriceNames = append(llmPriceNames, price.Name)
	}

	deletedNorm, addedNorm := diff.Diff(llmPriceNames, totalNewModels)
	if len(deletedNorm) > 0 {
		if err := helper.LLMPriceDeleteFromDBWithNoPrice(deletedNorm, ctx); err != nil {
			log.Errorf("failed to batch delete models price: %v", err)
		}
	}
	if len(addedNorm) > 0 {
		if err := helper.LLMPriceAddToDB(addedNorm, ctx); err != nil {
			log.Errorf("failed to add models price: %v", err)
		}
	}
	now := time.Now()
	lastSyncModelsTime.Store(&now)
}

func GetLastSyncModelsTime() time.Time {
	if t := lastSyncModelsTime.Load(); t != nil {
		return *t
	}
	return time.Time{}
}

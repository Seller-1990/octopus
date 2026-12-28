package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/client"
	"github.com/bestruirui/octopus/internal/conf"
	"github.com/bestruirui/octopus/internal/helper"
	dbmodel "github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/outlierwindow"
	"github.com/bestruirui/octopus/internal/relay/balancer"
	"github.com/bestruirui/octopus/internal/relay/stream"
	"github.com/bestruirui/octopus/internal/relay/visionbridge"
	"github.com/bestruirui/octopus/internal/server/resp"
	"github.com/bestruirui/octopus/internal/transformer/inbound"
	"github.com/bestruirui/octopus/internal/transformer/model"
	"github.com/bestruirui/octopus/internal/transformer/outbound"
	openaiOutbound "github.com/bestruirui/octopus/internal/transformer/outbound/openai"
	"github.com/bestruirui/octopus/internal/utils/log"
	"github.com/bestruirui/octopus/internal/utils/snowflake"
	"github.com/gin-gonic/gin"
)

type streamHeartbeatWriter interface {
	Write([]byte) (int, error)
	Flush()
}

// streamInactivityTimeout 流内不活跃上限（C250913-02）：上游整条流停摆时
// 兜底判停，防止请求无界堆积。0 表示显式禁用。
func streamInactivityTimeout() time.Duration {
	v, err := op.SettingGetInt(dbmodel.SettingKeyStreamInactivityTimeout)
	if err != nil || v < 0 {
		return 0
	}
	return time.Duration(v) * time.Second
}

func streamHeartbeatInterval() time.Duration {
	interval, err := op.SettingGetInt(dbmodel.SettingKeySSEHeartbeatInterval)
	if err != nil || interval <= 0 {
		return 0
	}
	return time.Duration(interval) * time.Second
}

func newStreamHeartbeatTicker() (*time.Ticker, <-chan time.Time) {
	interval := streamHeartbeatInterval()
	if interval <= 0 {
		return nil, nil
	}
	ticker := time.NewTicker(interval)
	return ticker, ticker.C
}

func writeSSEHeartbeat(writer streamHeartbeatWriter) error {
	if _, err := writer.Write([]byte(":\n\n")); err != nil {
		return err
	}
	writer.Flush()
	return nil
}

func Handler(inboundType inbound.InboundType, c *gin.Context) {
	liveID := snowflake.GenerateID()

	// 解析请求
	rawBody, internalRequest, inAdapter, err := parseRequest(inboundType, c)
	if err != nil {
		return
	}
	startLiveLog(liveID, time.Now(), internalRequest.Model)
	defer finishLiveLogIfRunning(liveID, "relay terminated before completion")

	requestModel := internalRequest.Model
	routingModel := requestModel
	var canonicalModel *dbmodel.CanonicalModel
	if canonical, ok := op.CatalogResolveIdentity(requestModel); ok {
		if !canonical.Enabled {
			failLiveLog(liveID, errors.New("model disabled"))
			resp.ErrorWithCode(c, http.StatusServiceUnavailable, CodeRelayNoAvailableChannel, "model disabled")
			return
		}
		routingModel = canonical.Name
		canonicalModel = &canonical
	}
	supportedModels := c.GetString("supported_models")
	if supportedModels != "" {
		supportedModelsArray := strings.Split(supportedModels, ",")
		if !slices.Contains(supportedModelsArray, requestModel) && !slices.Contains(supportedModelsArray, routingModel) {
			failLiveLog(liveID, errors.New("model not supported"))
			resp.ErrorWithCode(c, http.StatusBadRequest, CodeRelayModelNotSupported, "model not supported")
			return
		}
	}

	apiKeyID := c.GetInt("api_key_id")
	inboundProtocol := inboundProtocolName(inboundType)
	protocolRequirements := op.ProtocolRequirementsFromRequest(internalRequest)
	if protocolRequirements.InboundProtocol == dbmodel.ProtocolUnknown {
		protocolRequirements.InboundProtocol = inboundProtocol
	}

	// 获取通道分组（toolsOnly key 过滤不支持 tools 的渠道模型，v3）
	toolsOnly := false
	visionBridgeOptIn := false
	if apiKey, keyErr := op.APIKeyGet(apiKeyID, c.Request.Context()); keyErr == nil {
		toolsOnly = apiKey.ToolsOnly
		visionBridgeOptIn = apiKey.VisionBridge
	}
	group, err := op.GroupGetEnabledMapForTools(routingModel, c.Request.Context(), toolsOnly)
	if err != nil {
		failLiveLog(liveID, err)
		resp.ErrorWithCode(c, http.StatusNotFound, CodeRelayModelNotFound, "model not found")
		return
	}
	balanceMemoCtx := op.WithChannelBalanceMemo(c.Request.Context())
	group, routePreview, plannedCanonical, err := op.CatalogPlanGroup(
		balanceMemoCtx,
		requestModel,
		protocolRequirements,
		group,
	)
	if err != nil {
		failLiveLog(liveID, err)
		resp.ErrorWithCode(c, http.StatusInternalServerError, CodeRelayNoAvailableChannel, "route planning failed")
		return
	}
	if plannedCanonical != nil {
		canonicalModel = plannedCanonical
	}
	responsesPassthroughRequired := internalRequest.HasOpenAIResponsesPassthrough()
	if len(group.Items) == 0 {
		routeErr := fmt.Errorf("no protocol-compatible channel")
		if toolsOnly {
			routeErr = fmt.Errorf("key is tools-only and no tools-capable channel available")
		}
		metrics := NewRelayMetrics(apiKeyID, requestModel, rawBody, internalRequest)
		metrics.LiveRequestID = liveID
		if canonicalModel != nil {
			metrics.SetRouting(*canonicalModel, 0, inboundProtocol, dbmodel.ProtocolUnknown, "")
		}
		metrics.SetProtocolDecision(
			inboundProtocol,
			dbmodel.ProtocolUnknown,
			"",
			dbmodel.ProtocolPolicyAuto,
			false,
			nil,
		)
		metrics.SetProtocolFailureStage(dbmodel.ProtocolFailureStageRoutePlanning)
		metrics.SaveOutcomeWithChannelStats(c.Request.Context(), dbmodel.RequestOutcomeFailed, routeErr, nil, false)
		if responsesPassthroughRequired {
			resp.ErrorWithCode(c, http.StatusBadRequest, CodeRelayNoAvailableChannel, "当前请求包含 OpenAI Responses 原生工具，仅支持 OpenAI Responses 通道直通")
		} else {
			resp.ErrorWithCode(c, http.StatusServiceUnavailable, CodeRelayNoAvailableChannel, "no protocol-compatible channel")
		}
		return
	}
	protocolDecisions := routeDecisionMap(routePreview)

	// === HTTP Replay 机制 ===
	// 当 HTTP 请求携带 previous_response_id 时，尝试从本地加载上一次成功的 replay 状态，
	// 优先路由到同一渠道/key，并将请求转为自包含形式（合并历史，移除 previous_response_id）。
	var responsesReplayState *wsConversationState
	if inboundType == inbound.InboundTypeOpenAIResponse && internalRequest.RawAPIFormat == model.APIFormatOpenAIResponse {
		if prevID := internalRequest.OpenAIPreviousResponseID(); prevID != "" {
			responsesReplayState = resolveResponsesReplayState(apiKeyID, group.ID, requestModel, internalRequest)
			if responsesReplayState != nil {
				log.Debugf("loaded HTTP replay state (apikey=%d, group=%d, model=%s, previous_response_id=%s, channel=%d, key=%d)",
					apiKeyID, group.ID, requestModel, prevID, responsesReplayState.ChannelID, responsesReplayState.ChannelKeyID)
				// 转换请求为自包含形式（移除 previous_response_id，合并历史）
				// BuildReplayRequest 返回 nil 表示合并失败，应保留原始请求
				if replayed := responsesReplayState.BuildReplayRequest(internalRequest); replayed != nil {
					internalRequest = replayed
					log.Debugf("HTTP replay request transformed (apikey=%d, removed previous_response_id, merged history)", apiKeyID)
				} else {
					log.Warnf("HTTP replay history merge failed (apikey=%d, group=%d, model=%s, previous_response_id=%s), keeping original request",
						apiKeyID, group.ID, requestModel, prevID)
					responsesReplayState = nil // 放弃 replay，使用原始请求
				}
			} else {
				log.Debugf("no HTTP replay state found (apikey=%d, group=%d, model=%s, previous_response_id=%s)",
					apiKeyID, group.ID, requestModel, prevID)
			}
		}
	}

	// 创建迭代器（策略排序 + 粘性优先）
	// 如果有 replay state，注入为 sticky 偏好
	var preferredSticky *balancer.SessionEntry
	if responsesReplayState != nil {
		preferredSticky = responsesReplayStateToSticky(responsesReplayState)
		if preferredSticky != nil {
			log.Debugf("HTTP replay sticky routing preference (channel=%d, key=%d)", preferredSticky.ChannelID, preferredSticky.ChannelKeyID)
		}
	}
	iter := balancer.NewIteratorWithPreference(group, apiKeyID, requestModel, preferredSticky)
	if iter.Len() == 0 {
		failLiveLog(liveID, errors.New("no available channel"))
		resp.ErrorWithCode(c, http.StatusServiceUnavailable, CodeRelayNoAvailableChannel, "no available channel")
		return
	}

	// === Vision Bridge ===
	// 含图请求：视觉可用/能力未知的通道优先（零额外延迟透传），已知纯文本通道退居兜底，
	// 兜底时把图片替换为 VLM 文本描述。触发不依赖上游状态码——Step 0a 实测纯文本上游
	// 收图 100% 静默降质（200 空 choices / 挂起 / 拒答），等不到可识别的报错。
	// 生效条件 = key 级开关 ∧ 全局设置 ∧ 模型被证实无视觉能力。
	var canonicalName string
	var canonicalVision *bool
	if canonicalModel != nil {
		canonicalName = canonicalModel.Name
		canonicalVision = canonicalModel.VisionCapable
	}
	bridgeState := visionbridge.NewRequestState(internalRequest, canonicalName, canonicalVision, visionBridgeOptIn)
	// 续接请求未被改写为自包含时（replay 未命中/合并失败）被钉在发出 response id 的
	// 通道上，重排会把请求先送到不认识该 id 的通道；replay 改写成功后该字段已移除，正常分区。
	if bridgeState != nil && internalRequest.OpenAIPreviousResponseID() == "" {
		iter.StablePartition(bridgeState.PreferChannel)
	}

	// === 早期心跳 ===
	// 在所有 forward / 重试 / 退避之前启动早期心跳协程，覆盖前置阶段（连接慢、failover、退避叠加）
	// 期间向客户端发 SSE 注释字节，避免被 Cloudflare 在 120s 零字节阈值上判 524。
	// 仅对流式请求生效；非流式无法发送 SSE 注释（破坏 application/json 协议），
	// 不施加任何本地超时——上游慢响应应让其自然完成或由上游/CF 自身处理。
	isStream := internalRequest.Stream != nil && *internalRequest.Stream
	hb := startEarlyHeartbeat(c, isStream)
	defer hb.Stop()

	// 初始化 Metrics
	metrics := NewRelayMetrics(apiKeyID, requestModel, rawBody, internalRequest)
	metrics.LiveRequestID = liveID
	if canonicalModel != nil {
		metrics.SetRouting(*canonicalModel, 0, inboundProtocol, dbmodel.ProtocolUnknown, "")
	}
	metrics.SetProtocolDecision(inboundProtocol, dbmodel.ProtocolUnknown, "", dbmodel.ProtocolPolicyAuto, false, nil)
	// 如果触发了 HTTP replay，记录 ws_mode=replay 和 ws_recovery=replay
	if responsesReplayState != nil {
		metrics.SetWSMode(dbmodel.RelayLogWSModeReplay)
		metrics.SetWSRecovery(dbmodel.RelayLogWSRecoveryReplay)
	}
	// 请求级上下文
	req := &relayRequest{
		c:                 c,
		inAdapter:         inAdapter,
		internalRequest:   internalRequest,
		metrics:           metrics,
		apiKeyID:          apiKeyID,
		requestModel:      requestModel,
		groupID:           group.ID,
		groupSessionTTL:   group.SessionKeepTime,
		iter:              iter,
		protocolDecisions: protocolDecisions,
		rawBody:           rawBody,
		heartbeat:         hb,
	}

	var lastErr error
	var lastResult attemptResult
	var lastBridgeErr error

	// 同通道重试次数：启用时使用配置值，否则 1 次（不重试）
	maxSameChannelRetries := 1
	if group.RetryEnabled {
		maxSameChannelRetries = group.MaxRetries
		if maxSameChannelRetries <= 0 {
			maxSameChannelRetries = 3
		}
	}

	liveAttemptIndex := 0

	// 余额预检（请求级一次性查询）：绑定站点账号且余额耗尽的渠道在进入转发前
	// 直接跳过，省掉一次注定失败的上游往返。免费分组（倍率已知为 0）豁免——
	// 免费模型的调用不消耗账号余额，不得因余额为 0 被跳过。
	balanceByChannel := op.ChannelBalanceMap(balanceMemoCtx, group.Items)

	for iter.Next() {
		select {
		case <-c.Request.Context().Done():
			log.Debugf("request context canceled, stopping retry")
			metrics.TransportTermination = dbmodel.TransportTerminationClientCanceled
			metrics.SaveOutcomeWithChannelStats(c.Request.Context(), dbmodel.RequestOutcomeClientCanceled, context.Canceled, iter.Attempts(), false)
			return
		default:
		}

		item := iter.Item()

		// 获取通道
		channel, err := op.ChannelGet(item.ChannelID, c.Request.Context())
		if err != nil {
			log.Warnf("failed to get channel %d: %v", item.ChannelID, err)
			iter.Skip(item.ChannelID, 0, fmt.Sprintf("channel_%d", item.ChannelID), fmt.Sprintf("channel not found: %v", err))
			lastErr = err
			continue
		}
		if !channel.Enabled {
			iter.Skip(channel.ID, 0, channel.Name, "channel disabled")
			continue
		}
		// 站点账号余额不足跳过（免费分组豁免，见循环前的余额预检说明）。
		// 阈值 0.1：部分上游存在余额显示精度/最小扣费预留，0 与极小余额同样视为不可用。
		if !isFreeGroupItem(item) {
			if balance, hasBinding := balanceByChannel[channel.ID]; hasBinding && balance <= 0.1 {
				iter.Skip(channel.ID, 0, channel.Name,
					fmt.Sprintf("insufficient account balance (%.2f), skip channel", balance))
				continue
			}
		}
		// 出站适配器
		outAdapter := outbound.Get(channel.Type)
		if outAdapter == nil {
			iter.Skip(channel.ID, 0, channel.Name, fmt.Sprintf("unsupported channel type: %d", channel.Type))
			continue
		}

		// 类型兼容性检查
		if internalRequest.IsEmbeddingRequest() && !outbound.IsEmbeddingChannelType(channel.Type) {
			iter.Skip(channel.ID, 0, channel.Name, "channel type not compatible with embedding request")
			continue
		}
		if internalRequest.IsChatRequest() && !outbound.IsChatChannelType(channel.Type) {
			iter.Skip(channel.ID, 0, channel.Name, "channel type not compatible with chat request")
			continue
		}

		// 设置实际模型
		internalRequest.Model = item.ModelName

		decision := protocolDecisions[relayRouteDecisionKey(channel.ID, item.ModelName)]
		candidateID := decision.RouteCandidateID
		metrics.ClearEffectivePrice()
		if canonicalModel != nil {
			if candidateID == 0 {
				if candidate, candidateErr := op.CatalogCandidateFor(
					c.Request.Context(),
					canonicalModel.ID,
					channel.ID,
					item.ModelName,
				); candidateErr == nil {
					candidateID = candidate.ID
				}
			}
			metrics.SetRouting(*canonicalModel, candidateID, inboundProtocol, decision.OutboundProtocol, string(decision.ProtocolMode))
			if effectivePrice, priceErr := op.EffectivePriceForCandidate(c.Request.Context(), candidateID, item.ModelName); priceErr == nil {
				metrics.SetEffectivePrice(effectivePrice)
			}
		}
		outboundProtocol := decision.OutboundProtocol
		if outboundProtocol == "" {
			outboundProtocol = op.ProtocolForOutboundType(channel.Type)
		}
		protocolMode := decision.ProtocolMode
		if protocolMode == "" {
			protocolMode = dbmodel.ProtocolExecutionModeTransform
			if passthrough, ok := outAdapter.(model.PassthroughCapable); ok &&
				passthrough.CanPassthrough(internalRequest.RawAPIFormat) {
				protocolMode = dbmodel.ProtocolExecutionModePassthrough
			}
		}
		protocolPolicy := decision.ProtocolPolicy.Normalize(dbmodel.ProtocolPolicyAuto)
		metrics.SetProtocolDecision(
			inboundProtocol,
			outboundProtocol,
			protocolMode,
			protocolPolicy,
			decision.AllowLossy,
			decision.Warnings,
		)
		setProtocolWarningHeader(c, decision.Warnings)

		log.Debugf("request model %s, mode: %d, forwarding to channel: %s model: %s (attempt %d/%d, sticky=%t)",
			requestModel, group.Mode, channel.Name, item.ModelName,
			iter.Index()+1, iter.Len(), iter.IsSticky())

		selectOpts := dbmodel.ChannelKeySelectOptions{
			ExcludeKeyIDs:  make(map[int]struct{}),
			PreferredKeyID: iter.StickyKeyID(),
		}
		var usedKey dbmodel.ChannelKey
		for {
			usedKey = channel.GetChannelKey(selectOpts)
			if usedKey.ChannelKey == "" {
				break
			}
			if !iter.SkipCircuitBreak(channel.ID, usedKey.ID, channel.Name) {
				break
			}
			selectOpts.ExcludeKeyIDs[usedKey.ID] = struct{}{}
			usedKey = dbmodel.ChannelKey{}
		}
		if usedKey.ChannelKey == "" {
			if len(selectOpts.ExcludeKeyIDs) == 0 {
				iter.Skip(channel.ID, 0, channel.Name, "no available key")
			}
			continue
		}

		// vision bridge：已知纯文本通道 → 换入图片已替换为描述的请求副本；
		// 替换失败（VLM 链失败/图片非法）则跳过该通道，绝不把原图透传给纯文本模型。
		// 副本仅对本通道的尝试生效，重试循环结束后恢复共享请求上下文。
		attemptRequest := internalRequest
		attemptRawBody := rawBody
		if bridgeState != nil && bridgeState.ActionFor(item.ModelName) == visionbridge.ActionBridge {
			bridged, bridgeErr := bridgeState.BridgedRequest(c.Request.Context())
			if bridgeErr != nil {
				iter.Skip(channel.ID, usedKey.ID, channel.Name, fmt.Sprintf("vision bridge failed: %v", bridgeErr))
				lastBridgeErr = bridgeErr
				lastErr = fmt.Errorf("vision bridge: %w", bridgeErr)
				continue
			}
			bridged.Model = item.ModelName
			attemptRequest = bridged
			attemptRawBody = nil // 原始 body 含图，禁用直通路径（bridged 请求必须走 transform）
		}
		req.internalRequest = attemptRequest
		req.rawBody = attemptRawBody

		// 同通道重试循环
		var result attemptResult
		for retryNum := 0; retryNum < maxSameChannelRetries; retryNum++ {
			// 重试前等待退避
			if retryNum > 0 {
				delay := computeBackoff(retryNum, result.RetryAfter)
				log.Infof("same-channel retry %d/%d for %s, waiting %v",
					retryNum, maxSameChannelRetries, channel.Name, delay)
				select {
				case <-c.Request.Context().Done():
					log.Debugf("request context canceled during retry backoff")
					metrics.TransportTermination = dbmodel.TransportTerminationClientCanceled
					metrics.SaveOutcomeWithChannelStats(c.Request.Context(), dbmodel.RequestOutcomeClientCanceled, context.Canceled, iter.Attempts(), false)
					return
				case <-time.After(delay):
				}

				// 重建 outAdapter 以重置流式状态（toolIndex, toolCalls 等）
				outAdapter = outbound.Get(channel.Type)
			}

			// 构造尝试级上下文
			liveAttemptIndex++
			attemptCtx, cancelAttempt := context.WithCancel(c.Request.Context())
			ra := &relayAttempt{
				relayRequest:         req,
				attemptCtx:           attemptCtx,
				outAdapter:           outAdapter,
				channel:              channel,
				usedKey:              usedKey,
				firstTokenTimeOutSec: group.FirstTokenTimeOut,
				protocolMode:         protocolMode,
				protocolPolicy:       protocolPolicy,
				protocolAllowLossy:   decision.AllowLossy,
				protocolWarnings:     append([]string(nil), decision.Warnings...),
				visionBridged:        attemptRequest != internalRequest,
			}

			liveLogAttemptStarted(liveID, liveAttemptIndex, channel.Name, item.ModelName, cancelAttempt)
			result = ra.attempt()
			stopped := !clearLiveAttempt(liveID, liveAttemptIndex)
			cancelAttempt()
			if stopped {
				if !result.Success && !result.Written {
					result = attemptResult{
						Success:              false,
						Err:                  errors.New("relay attempt interrupted"),
						StatusCode:           result.StatusCode,
						Outcome:              dbmodel.RequestOutcomeFailed,
						Attribution:          dbmodel.AttemptAttributionRelay,
						TransportTermination: dbmodel.TransportTerminationClientCanceled,
					}
				}
			}
			liveLogAttemptFinished(liveID, liveAttemptIndex, channel.Name, item.ModelName, result.Err)
			if result.Success || result.Written || result.Canceled || result.ResetConversation || result.FirstTokenTimeout || !isRetryableStatus(result.StatusCode) {
				break
			}
		}

		// 恢复共享请求上下文（bridge 可能为本通道换入了替换副本）
		req.internalRequest = internalRequest
		req.rawBody = rawBody

		// 同通道重试耗尽后记录熔断器失败
		if !result.Success && !result.Canceled && !result.ResetConversation &&
			result.Attribution == dbmodel.AttemptAttributionUpstream {
			failureKind := circuitFailureKind(group.RetryEnabled, result.StatusCode)
			balancer.RecordFailure(channel.ID, usedKey.ID, internalRequest.Model, failureKind)
			outlierwindow.Report(channel.ID, false, result.StatusCode, time.Now())
			if failureKind == balancer.FailureHard {
				maybeLearnManagedRoute(c.Request.Context(), channel.ID, internalRequest.Model, inboundType, result.Err)
			}
		}

		if result.Success {
			if result.Outcome == dbmodel.RequestOutcomeSuccess {
				outlierwindow.Report(channel.ID, true, result.StatusCode, time.Now())
			}

			// === HTTP Replay 状态保存 ===
			// 成功后，如果是 OpenAI Responses HTTP 请求，保存 replay 状态供后续续接
			// 注意：exact replay 请求成功后也需要保存新状态，否则只能续接一轮
			// 优先使用 metrics.InternalResponse（streaming 安全），避免二次 GetInternalResponse 消耗聚合器
			if result.Outcome == dbmodel.RequestOutcomeSuccess &&
				inboundType == inbound.InboundTypeOpenAIResponse &&
				req.internalRequest.RawAPIFormat == model.APIFormatOpenAIResponse {
				internalResponse := metrics.InternalResponse
				if internalResponse == nil {
					var err error
					internalResponse, err = inAdapter.GetInternalResponse(c.Request.Context())
					if err != nil {
						log.Debugf("failed to get internal response for replay state save: %v", err)
					}
				}
				if internalResponse != nil {
					// 如果是 exact replay 请求，基于已有状态继续累积
					var newState *wsConversationState
					if req.internalRequest.IsOpenAIExactReplayRequest() && responsesReplayState != nil {
						newState = cloneWSConversationState(responsesReplayState)
						if newState != nil {
							newState.ChannelID = channel.ID
							newState.ChannelKeyID = usedKey.ID
						}
					}
					if newState == nil {
						newState = &wsConversationState{
							RequestModel: requestModel,
							ChannelID:    channel.ID,
							ChannelKeyID: usedKey.ID,
						}
					}
					// replay 状态必须存上游实际看到的请求（bridged 时为描述副本）：
					// 存原图会让后续轮次经历史合并把图片再次送进已证实纯文本的通道。
					newState.ApplySuccessfulTurn(attemptRequest, internalResponse)
					if newState.LastResponseID != "" {
						ttl := wsConversationStateTTL(group.SessionKeepTime)
						storeResponsesReplayState(apiKeyID, group.ID, requestModel, newState, ttl)
						log.Debugf("saved HTTP replay state (apikey=%d, group=%d, model=%s, response_id=%s, channel=%d, key=%d, ttl=%v, is_replay=%t)",
							apiKeyID, group.ID, requestModel, newState.LastResponseID, channel.ID, usedKey.ID, ttl, req.internalRequest.IsOpenAIExactReplayRequest())
					}
				}
			}

			metrics.SaveOutcomeWithChannelStats(
				c.Request.Context(),
				result.Outcome,
				nil,
				iter.Attempts(),
				false,
			)
			return
		}
		if result.Canceled {
			metrics.SaveOutcomeWithChannelStats(c.Request.Context(), dbmodel.RequestOutcomeClientCanceled, result.Err, iter.Attempts(), false)
			return
		}
		if result.ResetConversation {
			metrics.SaveOutcomeWithChannelStats(c.Request.Context(), dbmodel.RequestOutcomeFailed, result.Err, iter.Attempts(), false)
			if publicErr, ok := classifyWSPublicError(result.Err, result.StatusCode); ok {
				hb.FlushOrError(c, publicErr.Status, publicErr.Message)
			} else {
				hb.FlushOrError(c, result.StatusCode, result.Err.Error())
			}
			return
		}
		if result.Written {
			metrics.SaveOutcomeWithChannelStats(c.Request.Context(), dbmodel.RequestOutcomeFailed, result.Err, iter.Attempts(), false)
			return
		}
		lastErr = result.Err
		lastResult = result
	}

	// 所有候选通道均失败
	metrics.SaveOutcomeWithChannelStats(c.Request.Context(), dbmodel.RequestOutcomeFailed, lastErr, iter.Attempts(), false)

	// 透传 429/503 状态码和 Retry-After 头，让客户端 SDK 的重试机制接管
	if isPassthroughStatus(lastResult.StatusCode) {
		if lastResult.RetryAfter > 0 {
			c.Header("Retry-After", fmt.Sprintf("%d", int(lastResult.RetryAfter.Seconds())))
		}
		hb.FlushOrError(c, lastResult.StatusCode, "channel failed")
		return
	}
	// 含图请求的视觉通道与 bridge 兜底全部失败：给出可区分的错误码。
	// 详情只入日志与 relay log（attempts 明细）——lastBridgeErr 内含 VLM 内网地址
	// 与上游原始错误体，不得回显给 API 调用方（与其余路径的 "channel failed" 约定一致）。
	if lastBridgeErr != nil {
		log.Warnf("vision bridge fallback exhausted: %v", lastBridgeErr)
		hb.FlushOrError(c, http.StatusBadGateway, "vision_fallback_exhausted")
		return
	}
	if lastResult.StatusCode > 0 {
		hb.FlushOrError(c, lastResult.StatusCode, "channel failed")
		return
	}
	hb.FlushOrError(c, http.StatusBadGateway, "channel failed")
}

func circuitFailureKind(retryEnabled bool, statusCode int) balancer.FailureKind {
	if retryEnabled && isPassthroughStatus(statusCode) {
		return balancer.FailureSoftRateLimit
	}
	return balancer.FailureHard
}

// successAttemptMsg 成功 attempt 的 Msg：bridge 副本尝试打 vision_bridged 标记，其余为空。
func (ra *relayAttempt) successAttemptMsg() string {
	if ra.visionBridged {
		return "vision_bridged"
	}
	return ""
}

// isFreeGroupItem 判定分组成员是否为已知免费（分组倍率 0）。
// 免费模型必须照常发起调用，且豁免账号余额预检——0x 调用不消耗余额。
func isFreeGroupItem(item dbmodel.GroupItem) bool {
	return item.MultiplierKnown != nil && *item.MultiplierKnown &&
		item.GroupMultiplier != nil && *item.GroupMultiplier == 0
}

// attempt 统一管理一次通道尝试的完整生命周期
func (ra *relayAttempt) attempt() attemptResult {
	span := ra.iter.StartAttempt(ra.channel.ID, ra.usedKey.ID, ra.channel.Name)
	span.SetRouteCandidateID(ra.metrics.RouteCandidateID)
	span.SetKeyRemark(ra.usedKey.Remark)

	// 转发请求
	statusCode, fwdErr := ra.forward()
	termination, evidence, terminalEvent := ra.captureCompletion(statusCode, fwdErr)

	// 更新 channel key 状态
	ra.usedKey.StatusCode = statusCode
	ra.usedKey.LastUseTimeStamp = time.Now().Unix()

	if fwdErr == nil {
		// ====== HTTP 层成功 ======
		// Passthrough handlers collect response at stream end via PassthroughConfig.CollectMetrics
		ra.collectResponse()
		span.SetUsage(ra.metrics.AttemptUsageSnapshot())
		_ = op.ChannelKeyRecordUse(ra.usedKey, ra.addObservedAttemptCost())

		// F18：协议有终态帧但流以 EOF 结束且终态未出现 = 上游截断。客户端
		// 已收到部分内容无法 failover，但必须记失败（attribution upstream）：
		// 不计渠道成功、不绑定会话保持，成功率不再被截断流虚高。
		if truncatedUpstreamStream(ra.streamResult, ra.internalRequest.RawAPIFormat) {
			err := fmt.Errorf("upstream stream ended without a protocol terminal event (truncated)")
			span.EndDetailed(
				dbmodel.AttemptFailed,
				statusCode,
				err.Error(),
				dbmodel.RequestOutcomeFailed,
				dbmodel.AttemptAttributionUpstream,
				evidence,
			)
			op.StatsChannelUpdate(ra.channel.ID, dbmodel.StatsMetrics{
				WaitTime:      span.Duration().Milliseconds(),
				RequestFailed: 1,
			})
			return attemptResult{
				Success:              false,
				Written:              ra.streamPayloadWritten.Load(),
				Err:                  err,
				StatusCode:           statusCode,
				Outcome:              dbmodel.RequestOutcomeFailed,
				Attribution:          dbmodel.AttemptAttributionUpstream,
				TransportTermination: termination,
				CompletionEvidence:   evidence,
				TerminalEvent:        terminalEvent,
			}
		}

		outcome := requestOutcomeForTerminalEvent(terminalEvent)
		if outcome == dbmodel.RequestOutcomeFailed {
			// 事件名之外的错误详情来自流内 error 事件（captureStreamErrorDetail）；
			// 只有事件名时排查无从下手，详情必须进 attempt.Msg 与 live 日志。
			err := fmt.Errorf("upstream protocol terminal %s", terminalEvent)
			if ra.streamErrorDetail != "" {
				err = fmt.Errorf("upstream protocol terminal %s: %s", terminalEvent, ra.streamErrorDetail)
			}
			span.EndDetailed(
				dbmodel.AttemptFailed,
				statusCode,
				err.Error(),
				outcome,
				dbmodel.AttemptAttributionUpstream,
				evidence,
			)
			op.StatsChannelUpdate(ra.channel.ID, dbmodel.StatsMetrics{
				WaitTime:      span.Duration().Milliseconds(),
				RequestFailed: 1,
			})
			return attemptResult{
				Success:              false,
				Written:              ra.streamPayloadWritten.Load(),
				Err:                  err,
				StatusCode:           statusCode,
				Outcome:              outcome,
				Attribution:          dbmodel.AttemptAttributionUpstream,
				TransportTermination: termination,
				CompletionEvidence:   evidence,
				TerminalEvent:        terminalEvent,
			}
		}

		// U7 反向反馈（R2 修复）：仅在 outcome 判定为成功后才计为 tools 成功。
		// 上游可用 HTTP 200 SSE 返回失败终态（response.failed / Anthropic error 块），
		// 原实现 fwdErr==nil 即计数会把这类失败误计为 tools 成功，U7 ≥2 次后把 false 重置 nil。
		if outcome.IsSuccess() && ra.hasToolsRequest() {
			op.ReportToolsSupported(ra.channel.ID, ra.internalRequest.Model)
		}

		span.EndDetailed(
			dbmodel.AttemptSuccess,
			statusCode,
			ra.successAttemptMsg(),
			outcome,
			dbmodel.AttemptAttributionNone,
			evidence,
		)

		// Channel 维度统计
		channelStats := dbmodel.StatsMetrics{WaitTime: span.Duration().Milliseconds()}
		if outcome == dbmodel.RequestOutcomeSuccess {
			channelStats.RequestSuccess = 1
			// 熔断器：只有完整成功才恢复健康。
			balancer.RecordSuccess(ra.channel.ID, ra.usedKey.ID, ra.internalRequest.Model)
			// 会话保持：只绑定完整成功的会话。
			balancer.SetSticky(ra.apiKeyID, ra.requestModel, ra.channel.ID, ra.usedKey.ID)
		}
		op.StatsChannelUpdate(ra.channel.ID, channelStats)

		return attemptResult{
			Success:              true,
			Outcome:              outcome,
			Attribution:          dbmodel.AttemptAttributionNone,
			TransportTermination: termination,
			CompletionEvidence:   evidence,
			TerminalEvent:        terminalEvent,
			StatusCode:           statusCode,
		}
	}

	// ====== 失败 ======
	// Protocol terminal evidence takes precedence over a downstream write or
	// reader error. The client may have closed immediately after receiving the
	// terminal frame; do not turn a completed/incomplete response into an
	// upstream failure or client cancellation.
	if terminalEvent != "" && requestOutcomeForTerminalEvent(terminalEvent) != dbmodel.RequestOutcomeFailed {
		written := ra.streamPayloadWritten.Load()
		if written {
			ra.collectResponse()
		}
		span.SetUsage(ra.metrics.AttemptUsageSnapshot())
		_ = op.ChannelKeyRecordUse(ra.usedKey, ra.addObservedAttemptCost())
		outcome := requestOutcomeForTerminalEvent(terminalEvent)
		span.EndDetailed(
			dbmodel.AttemptSuccess,
			statusCode,
			ra.successAttemptMsg(),
			outcome,
			dbmodel.AttemptAttributionNone,
			evidence,
		)
		channelStats := dbmodel.StatsMetrics{WaitTime: span.Duration().Milliseconds()}
		if outcome == dbmodel.RequestOutcomeSuccess {
			channelStats.RequestSuccess = 1
			balancer.RecordSuccess(ra.channel.ID, ra.usedKey.ID, ra.internalRequest.Model)
			balancer.SetSticky(ra.apiKeyID, ra.requestModel, ra.channel.ID, ra.usedKey.ID)
		}
		op.StatsChannelUpdate(ra.channel.ID, channelStats)
		return attemptResult{
			Success:              true,
			Written:              written,
			Outcome:              outcome,
			Attribution:          dbmodel.AttemptAttributionNone,
			TransportTermination: termination,
			CompletionEvidence:   evidence,
			TerminalEvent:        terminalEvent,
			StatusCode:           statusCode,
		}
	}
	if isClientCancellation(ra.requestContext(), fwdErr) {
		written := ra.streamPayloadWritten.Load()
		if written {
			ra.collectResponse()
		}
		span.SetUsage(ra.metrics.AttemptUsageSnapshot())
		_ = op.ChannelKeyRecordUse(ra.usedKey, ra.addObservedAttemptCost())
		span.EndDetailed(
			dbmodel.AttemptCanceled,
			statusCode,
			fwdErr.Error(),
			dbmodel.RequestOutcomeClientCanceled,
			dbmodel.AttemptAttributionClient,
			evidence,
		)
		return attemptResult{
			Success:              false,
			Written:              written,
			Canceled:             true,
			Err:                  fwdErr,
			StatusCode:           statusCode,
			Outcome:              dbmodel.RequestOutcomeClientCanceled,
			Attribution:          dbmodel.AttemptAttributionClient,
			TransportTermination: termination,
			CompletionEvidence:   evidence,
			TerminalEvent:        terminalEvent,
		}
	}

	attribution := dbmodel.AttemptAttributionUpstream
	if ra.protocolFailureStage != "" {
		attribution = dbmodel.AttemptAttributionRelay
		ra.metrics.SetProtocolFailureStage(ra.protocolFailureStage)
	}
	written := ra.streamPayloadWritten.Load()
	if written {
		ra.collectResponse()
	}
	span.SetUsage(ra.metrics.AttemptUsageSnapshot())
	ra.updateChannelKeyWithObservedCost()
	span.EndDetailed(
		dbmodel.AttemptFailed,
		statusCode,
		fwdErr.Error(),
		dbmodel.RequestOutcomeFailed,
		attribution,
		evidence,
	)

	// Channel 维度统计
	if attribution == dbmodel.AttemptAttributionUpstream {
		op.StatsChannelUpdate(ra.channel.ID, dbmodel.StatsMetrics{
			WaitTime:      span.Duration().Milliseconds(),
			RequestFailed: 1,
		})
	}

	// 注意：熔断器记录已移至 Handler() 的同通道重试循环外，
	// 避免重试期间过早触发熔断

	firstTokenTimeout := errors.Is(fwdErr, errFirstTokenTimeout)
	return attemptResult{
		Success:              false,
		Written:              written,
		ResetConversation:    statusCode == http.StatusConflict && needsConversationRestart(relayErrorMessage(fwdErr)),
		FirstTokenTimeout:    firstTokenTimeout,
		Err:                  fmt.Errorf("channel %s failed: %v", ra.channel.Name, fwdErr),
		StatusCode:           statusCode,
		RetryAfter:           ra.retryAfter,
		Outcome:              dbmodel.RequestOutcomeFailed,
		Attribution:          attribution,
		TransportTermination: termination,
		CompletionEvidence:   evidence,
		TerminalEvent:        terminalEvent,
		ProtocolFailureStage: ra.protocolFailureStage,
	}
}

func (ra *relayAttempt) addObservedAttemptCost() float64 {
	if ra == nil || ra.metrics == nil {
		return 0
	}
	cost := ra.metrics.Stats.InputCost + ra.metrics.Stats.OutputCost
	ra.usedKey.TotalCost += cost
	return cost
}

func (ra *relayAttempt) updateChannelKeyWithObservedCost() {
	_ = op.ChannelKeyRecordUse(ra.usedKey, ra.addObservedAttemptCost())
}

func (ra *relayAttempt) captureCompletion(statusCode int, err error) (
	dbmodel.TransportTermination,
	dbmodel.CompletionEvidence,
	string,
) {
	result := ra.streamResult
	termination := mapStreamTermination(result.Termination)
	evidence := dbmodel.CompletionEvidenceNone
	if result.TerminalEvent != "" {
		evidence = dbmodel.CompletionEvidenceProtocolTerminal
	} else if result.Termination == stream.TerminationUpstreamEOF && result.PayloadWritten {
		evidence = dbmodel.CompletionEvidenceUpstreamEOF
	} else if err == nil && statusCode >= 200 && statusCode < 300 {
		termination = dbmodel.TransportTerminationHTTPCompleted
		evidence = dbmodel.CompletionEvidenceHTTP2xx
	} else if termination == "" || termination == dbmodel.TransportTerminationUnknown {
		if isClientCancellation(ra.requestContext(), err) {
			termination = dbmodel.TransportTerminationClientCanceled
		} else {
			termination = dbmodel.TransportTerminationUpstreamError
		}
	}

	if ra.metrics != nil {
		ra.metrics.TransportTermination = termination
		ra.metrics.CompletionEvidence = evidence
		ra.metrics.TerminalEvent = result.TerminalEvent
	}
	return termination, evidence, result.TerminalEvent
}

func mapStreamTermination(value stream.Termination) dbmodel.TransportTermination {
	switch value {
	case stream.TerminationUpstreamEOF:
		return dbmodel.TransportTerminationUpstreamEOF
	case stream.TerminationProtocolTerminal:
		return dbmodel.TransportTerminationProtocolTerminal
	case stream.TerminationClientCanceled:
		return dbmodel.TransportTerminationClientCanceled
	case stream.TerminationClientDisconnectedAfterFinish:
		return dbmodel.TransportTerminationClientDisconnectedAfterFinish
	case stream.TerminationFirstTokenTimeout:
		return dbmodel.TransportTerminationFirstTokenTimeout
	case stream.TerminationUpstreamStalled:
		return dbmodel.TransportTerminationUpstreamStalled
	case stream.TerminationReadError:
		return dbmodel.TransportTerminationReadError
	case stream.TerminationWriteError:
		return dbmodel.TransportTerminationWriteError
	case stream.TerminationTransformError:
		return dbmodel.TransportTerminationTransformError
	default:
		return dbmodel.TransportTerminationUnknown
	}
}

// parseRequest 解析并验证入站请求
// 返回值中的 rawBody 为客户端原始请求字节，供同格式直通路径重用。
func parseRequest(inboundType inbound.InboundType, c *gin.Context) ([]byte, *model.InternalLLMRequest, model.Inbound, error) {
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return nil, nil, nil, err
	}

	inAdapter := inbound.Get(inboundType)
	internalRequest, err := inAdapter.TransformRequest(c.Request.Context(), body)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return nil, nil, nil, err
	}

	// Pass through the original query parameters
	internalRequest.Query = c.Request.URL.Query()

	if err := internalRequest.Validate(); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return nil, nil, nil, err
	}

	return body, internalRequest, inAdapter, nil
}

// forward 转发请求到上游服务
func (ra *relayAttempt) forward() (int, error) {
	ctx := ra.attemptContext()

	// 尝试上游 WebSocket（仅 OpenAI Response outbound 类型；必须是客户端 WS 入站且新开关显式启用）
	if ra.channel.Type == outbound.OutboundTypeOpenAIResponse &&
		ra.internalRequest.RawAPIFormat == model.APIFormatOpenAIResponse {

		shouldTryWS := false
		// Passthrough is now handled by forwardViaHTTP via PassthroughCapable interface
		if ra.internalRequest.IsOpenAIExactReplayRequest() {
			shouldTryWS = false
		} else if ra.c == nil {
			wsMode := effectiveResponsesWSMode(ra.channel)
			shouldTryWS = shouldEnableResponsesWS(ra.channel) && wsMode != responsesWSModeOff
		} else if requiresUpstreamWSContinuation(ra.internalRequest) {
			// Safety: HTTP ingress must not proactively use upstream WS for fresh requests,
			// but an explicit continuation cannot be safely failovered as ordinary HTTP.
			shouldTryWS = true
		}

		if shouldTryWS {
			statusCode, err := ra.forwardViaWS(ctx)
			if statusCode != -1 {
				return statusCode, err
			}
			if requiresUpstreamWSContinuation(ra.internalRequest) {
				balancer.DeleteSticky(ra.apiKeyID, ra.requestModel)
				return http.StatusConflict, fmt.Errorf("upstream continuation transport unavailable; please restart the conversation")
			}
			ra.metrics.SetWSRecovery(dbmodel.RelayLogWSRecoveryDowngrade)
			// statusCode == -1 means WS not available, fall through to HTTP
		}
	}

	return ra.forwardViaHTTP(ctx)
}

// forwardViaWS attempts to forward via upstream WebSocket.
// Returns statusCode=-1 if WS is not available (caller should fall through to HTTP).
func (ra *relayAttempt) forwardViaWS(ctx context.Context) (int, error) {
	if effectiveResponsesWSMode(ra.channel) == responsesWSModePassthrough &&
		!ra.internalRequest.IsOpenAIExactReplayRequest() &&
		(ra.c == nil || requiresUpstreamWSContinuation(ra.internalRequest)) {
		return ra.forwardViaWSPassthrough(ctx)
	}
	if ra.protocolPolicy == dbmodel.ProtocolPolicyPassthroughOnly {
		ra.markProtocolFailure(dbmodel.ProtocolFailureStageRequestTransform)
		return http.StatusBadRequest, fmt.Errorf("passthrough-only route cannot execute WebSocket transform")
	}
	continuation := requiresUpstreamWSContinuation(ra.internalRequest)
	preferredConnID := ""
	if continuation {
		preferredConnID, _ = getWSResponseConn(currentPreviousResponseID(ra.internalRequest))
	}
	pc, policy := TryUpstreamWSWithRoutePreference(
		ctx,
		ra.channel,
		ra.channel.GetBaseUrl(),
		ra.usedKey.ChannelKey,
		ra.usedKey.ID,
		ra.clientRequestHeaders(),
		ra.metrics.CanonicalModelID,
		ra.metrics.RouteCandidateID,
		preferredConnID,
	)
	ra.recordHeaderPolicyTrace(policy)
	if pc == nil {
		log.Debugf("upstream WS unavailable for channel %s (key=%d, continuation=%t)", ra.channel.Name, ra.usedKey.ID, continuation)
		return -1, nil // WS not available
	}

	log.Debugf("using upstream WebSocket for channel %s (key=%d)", ra.channel.Name, ra.usedKey.ID)
	log.Debugf("upstream WS selected (channel=%s, key=%d, continuation=%t, previous_response_id=%s)",
		ra.channel.Name, ra.usedKey.ID, continuation, currentPreviousResponseID(ra.internalRequest))

	// Build the Responses API request body
	responsesReq := openaiOutbound.ConvertToResponsesRequest(ra.internalRequest)
	reqBody, err := json.Marshal(responsesReq)
	if err != nil {
		ra.markProtocolFailure(dbmodel.ProtocolFailureStageRequestTransform)
		wsUpstreamPool.Put(pc)
		return -1, nil // fall through to HTTP
	}
	ra.metrics.SetTransportRequestPayload(reqBody, ra.internalRequest.Model)

	// Send response.create message
	if err := wsUpstreamPool.SendResponseCreate(ctx, pc, reqBody); err != nil {
		log.Warnf("upstream WS send failed for channel %s: %v", ra.channel.Name, err)
		log.Debugf("upstream WS send failed before stream start (channel=%s, key=%d, continuation=%t, err=%v)",
			ra.channel.Name, ra.usedKey.ID, continuation, err)
		wsUpstreamPool.RemoveConn(pc)
		if isUpstreamWSConnectionBroken(err) {
			log.Debugf("upstream WS send failure eligible for redial (channel=%s, key=%d, continuation=%t)",
				ra.channel.Name, ra.usedKey.ID, continuation)
			statusCode, redialErr, recovered := ra.retryViaFreshUpstreamWS(ctx, reqBody)
			if recovered || redialErr != nil {
				return statusCode, redialErr
			}
			if requiresUpstreamWSContinuation(ra.internalRequest) {
				balancer.DeleteSticky(ra.apiKeyID, ra.requestModel)
				return http.StatusConflict, fmt.Errorf("upstream continuation transport unavailable; please restart the conversation")
			}
		}
		if shouldRecordWSHealthFailure(ctx, err) {
			wsUpstreamPool.RecordWSFailure(ra.channel.ID)
		}
		return -1, nil // fall through to HTTP
	}

	// Read events from WS and process through the transform pipeline
	ra.setActualProtocolMode(dbmodel.ProtocolExecutionModeTransform)
	ra.metrics.UsedWS = true
	ra.metrics.SetWSExecMode(dbmodel.RelayLogWSExecModeTransform)
	if ra.metrics.WSMode == nil {
		ra.metrics.SetWSMode(defaultWSModeForRequest(ra.internalRequest))
	}
	reader := newWSUpstreamReader(pc, ra.channel.ID, ra.usedKey.ID)
	err = ra.handleWSStreamResponseV2(ctx, reader)
	if err != nil {
		reader.CloseWithError()
		log.Debugf("upstream WS stream failed (channel=%s, key=%d, continuation=%t, written=%t, status=%d, err=%v)",
			ra.channel.Name, ra.usedKey.ID, continuation, ra.getStreamWriter().Written(), reader.StatusCode(), err)
		if requiresUpstreamWSContinuation(ra.internalRequest) && !ra.streamPayloadWritten.Load() && shouldReconnectUpstreamWSBeforeReplay(err) {
			log.Debugf("upstream WS stream failure eligible for reconnect before replay (channel=%s, key=%d, previous_response_id=%s)",
				ra.channel.Name, ra.usedKey.ID, currentPreviousResponseID(ra.internalRequest))
			statusCode, redialErr, recovered := ra.retryViaFreshUpstreamWS(ctx, reqBody)
			if recovered || redialErr != nil {
				return statusCode, redialErr
			}
		}
		if requiresUpstreamWSContinuation(ra.internalRequest) && isContinuationTransportFailure(err) {
			balancer.DeleteSticky(ra.apiKeyID, ra.requestModel)
			return http.StatusConflict, fmt.Errorf("upstream continuation transport unavailable; please restart the conversation")
		}
		if shouldRecordWSHealthFailure(ra.requestContext(), err) {
			wsUpstreamPool.RecordWSFailure(ra.channel.ID)
		}
		return reader.StatusCode(), err
	}

	_ = reader.Close()
	wsUpstreamPool.RecordWSSuccess(ra.channel.ID)
	ra.recordSuccessfulWSAffinity(pc)
	return 200, nil
}

func (ra *relayAttempt) retryViaFreshUpstreamWS(ctx context.Context, reqBody []byte) (int, error, bool) {
	log.Debugf("attempting fresh upstream WS redial (channel=%s, key=%d, previous_response_id=%s)",
		ra.channel.Name, ra.usedKey.ID, currentPreviousResponseID(ra.internalRequest))
	redialed, policy := TryUpstreamWSWithRoutePreference(
		ctx,
		ra.channel,
		ra.channel.GetBaseUrl(),
		ra.usedKey.ChannelKey,
		ra.usedKey.ID,
		ra.clientRequestHeaders(),
		ra.metrics.CanonicalModelID,
		ra.metrics.RouteCandidateID,
		"",
		true,
	)
	ra.recordHeaderPolicyTrace(policy)
	if redialed == nil {
		log.Debugf("fresh upstream WS redial unavailable (channel=%s, key=%d)", ra.channel.Name, ra.usedKey.ID)
		return 0, nil, false
	}

	retryErr := wsUpstreamPool.SendResponseCreate(ctx, redialed, reqBody)
	if retryErr != nil {
		log.Warnf("upstream WS redial send failed for channel %s: %v", ra.channel.Name, retryErr)
		log.Debugf("fresh upstream WS redial send failed (channel=%s, key=%d, err=%v)", ra.channel.Name, ra.usedKey.ID, retryErr)
		wsUpstreamPool.RemoveConn(redialed)
		if shouldRecordWSHealthFailure(ctx, retryErr) {
			wsUpstreamPool.RecordWSFailure(ra.channel.ID)
		}
		if requiresUpstreamWSContinuation(ra.internalRequest) {
			balancer.DeleteSticky(ra.apiKeyID, ra.requestModel)
			return http.StatusConflict, fmt.Errorf("upstream continuation transport unavailable; please restart the conversation"), true
		}
		return -1, nil, true
	}

	ra.setActualProtocolMode(dbmodel.ProtocolExecutionModeTransform)
	ra.metrics.UsedWS = true
	ra.metrics.SetWSExecMode(dbmodel.RelayLogWSExecModeTransform)
	if ra.metrics.WSMode == nil {
		ra.metrics.SetWSMode(defaultWSModeForRequest(ra.internalRequest))
	}
	ra.metrics.SetWSRecovery(dbmodel.RelayLogWSRecoveryReconnect)
	reader := newWSUpstreamReader(redialed, ra.channel.ID, ra.usedKey.ID)
	streamErr := ra.handleWSStreamResponseV2(ctx, reader)
	if streamErr != nil {
		reader.CloseWithError()
		log.Debugf("fresh upstream WS redial stream failed (channel=%s, key=%d, status=%d, err=%v)",
			ra.channel.Name, ra.usedKey.ID, reader.StatusCode(), streamErr)
		if requiresUpstreamWSContinuation(ra.internalRequest) && isContinuationTransportFailure(streamErr) {
			balancer.DeleteSticky(ra.apiKeyID, ra.requestModel)
			return http.StatusConflict, fmt.Errorf("upstream continuation transport unavailable; please restart the conversation"), true
		}
		if shouldRecordWSHealthFailure(ra.requestContext(), streamErr) {
			wsUpstreamPool.RecordWSFailure(ra.channel.ID)
		}
		return reader.StatusCode(), streamErr, true
	}
	log.Debugf("fresh upstream WS redial succeeded (channel=%s, key=%d, previous_response_id=%s)",
		ra.channel.Name, ra.usedKey.ID, currentPreviousResponseID(ra.internalRequest))
	_ = reader.Close()
	wsUpstreamPool.RecordWSSuccess(ra.channel.ID)
	ra.recordSuccessfulWSAffinity(redialed)
	return http.StatusOK, nil, true
}

func isContinuationTransportFailure(err error) bool {
	// Check for empty stream error (both old message and new error type)
	if errors.Is(err, stream.ErrEmptyUpstreamStream) {
		return true
	}
	message := relayErrorMessage(err)
	return isUpstreamWSConnectionBroken(err) ||
		needsConversationRestart(message) ||
		strings.Contains(message, "ws stream ended before first event")
}

func (ra *relayAttempt) clientRequestHeaders() http.Header {
	if ra == nil || ra.c == nil || ra.c.Request == nil {
		return nil
	}
	return ra.c.Request.Header
}

func (ra *relayAttempt) handleWSStreamResponseV2(ctx context.Context, reader *wsUpstreamReader) error {
	defer ra.closeFirstTokenBudget()

	// Hand off early heartbeat
	ra.heartbeat.Hand()

	// Build transform function
	transform := func(ctx context.Context, data []byte) ([]byte, error) {
		return ra.transformStreamData(ctx, string(data))
	}

	// Determine first token timeout
	var firstTokenTimeout time.Duration
	if ra.firstTokenTimeOutSec > 0 && ra.firstTokenBudget == nil {
		firstTokenTimeout = time.Duration(ra.firstTokenTimeOutSec) * time.Second
	}

	// Create StreamProcessor
	processor := stream.NewStreamProcessor(stream.StreamConfig{
		Source:            stream.NewWSSource(reader),
		Transform:         transform,
		Writer:            ra.getStreamWriter(),
		Context:           ctx,
		FirstTokenTimeout: firstTokenTimeout,
		InactivityTimeout: streamInactivityTimeout(),
		HeartbeatInterval: streamHeartbeatInterval(),
		TerminalEvents:    clientSuccessTerminalEvents(ra.internalRequest.RawAPIFormat),
		MaxEventSize:      maxSSEEventSize,
		OnFirstToken: func() {
			ra.metrics.SetFirstTokenTime(time.Now())
			ra.stopFirstTokenTimer()
		},
	})

	// Run processor
	err := processor.Run()
	ra.streamResult = processor.Result()

	// Track payload written for metrics collection
	if processor.PayloadWritten() {
		ra.streamPayloadWritten.Store(true)
	}

	// Handle first token timeout specifically
	if err != nil && errors.Is(err, errFirstTokenTimeout) {
		return ra.firstTokenTimeoutError()
	}

	// Check for context cancellation with first token timeout
	if err != nil {
		if timeoutErr := ra.firstTokenTimeoutIfNeeded(ctx, err); timeoutErr != nil {
			return timeoutErr
		}
	}

	return err
}

// forwardViaHTTP forwards the request using traditional HTTP.
func (ra *relayAttempt) forwardViaHTTP(ctx context.Context) (int, error) {
	plannedPassthrough := ra.protocolMode == dbmodel.ProtocolExecutionModePassthrough
	// Check for passthrough capability using interface
	if ra.protocolMode != dbmodel.ProtocolExecutionModeTransform {
		if pt, ok := ra.outAdapter.(model.PassthroughCapable); ok &&
			len(ra.rawBody) > 0 &&
			pt.CanPassthrough(ra.internalRequest.RawAPIFormat) {
			// Additional checks for OpenAI Responses edge cases
			if ra.internalRequest.RawAPIFormat == model.APIFormatOpenAIResponse {
				if ra.c == nil || ra.internalRequest.IsOpenAIExactReplayRequest() || requiresUpstreamWSContinuation(ra.internalRequest) {
					// Fall through to standard path
				} else {
					ra.setActualProtocolMode(dbmodel.ProtocolExecutionModePassthrough)
					return ra.forwardViaHTTPPassthrough(ctx, pt)
				}
			} else {
				ra.setActualProtocolMode(dbmodel.ProtocolExecutionModePassthrough)
				return ra.forwardViaHTTPPassthrough(ctx, pt)
			}
		}
	}
	if plannedPassthrough && ra.protocolPolicy == dbmodel.ProtocolPolicyPassthroughOnly {
		ra.markProtocolFailure(dbmodel.ProtocolFailureStageRequestTransform)
		return 0, fmt.Errorf("passthrough-only route cannot execute raw passthrough")
	}
	ra.setActualProtocolMode(dbmodel.ProtocolExecutionModeTransform)

	return ra.forwardViaHTTPStandard(ctx)
}

// forwardViaHTTPPassthrough handles unified passthrough for any PassthroughCapable transformer.
func (ra *relayAttempt) forwardViaHTTPPassthrough(ctx context.Context, pt model.PassthroughCapable) (int, error) {
	ra.setActualProtocolMode(dbmodel.ProtocolExecutionModePassthrough)
	// Build request via TransformRequestRaw
	outboundRequest, err := pt.TransformRequestRaw(
		ctx,
		ra.rawBody,
		ra.internalRequest.Model,
		ra.channel.GetBaseUrl(),
		ra.usedKey.ChannelKey,
		ra.internalRequest.Query,
	)
	if err != nil {
		ra.markProtocolFailure(dbmodel.ProtocolFailureStageRequestTransform)
		log.Warnf("failed to create passthrough request: %v", err)
		return 0, fmt.Errorf("failed to create request: %w", err)
	}

	// Apply param overrides
	if err := ra.applyParamOverrideWithRawHint(outboundRequest, ra.rawBody); err != nil {
		return 0, err
	}

	// Copy headers
	ra.copyHeaders(outboundRequest)
	if ra.channel.Type == outbound.OutboundTypeOpenAIResponse {
		outboundRequest.Header.Set("Content-Type", "application/json")
	}

	// Send request
	response, err := ra.sendRequest(outboundRequest)
	if err != nil {
		return 0, fmt.Errorf("failed to send request: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	// Check status
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		ra.retryAfter = parseRetryAfter(response.Header.Get("Retry-After"))
		// 限制错误体读取上限（与 images 路径一致），避免异常上游用巨大错误体放大内存与日志
		body, _ := io.ReadAll(io.LimitReader(response.Body, 16*1024))
		statusCode := normalizeUpstreamStatusCode(response.StatusCode, string(body))
		log.Warnf("upstream error from channel %s: status=%d, body=%s", ra.channel.Name, response.StatusCode, string(body))
		// T9 失败反馈：带 tools 的真实请求遇 tools 不支持错误 → 回写 supports_tools=false（≥2 次规则在 op 内）
		// 键用 internalRequest.Model（迭代后 = item.ModelName），与 group_items 行键一致（FIX-A）
		// 传 response.StatusCode：仅 4xx 才判定（5xx 是网关故障，body 回显白名单文本不得误判）
		if ra.hasToolsRequest() {
			op.ReportToolsUnsupported(ra.channel.ID, ra.internalRequest.Model, string(body), response.StatusCode)
		}
		return statusCode, fmt.Errorf("upstream error: %d: %s", response.StatusCode, string(body))
	}

	// Get passthrough config
	cfg := pt.PassthroughConfig()

	// Branch: streaming vs non-streaming
	if ra.internalRequest.Stream != nil && *ra.internalRequest.Stream {
		if err := ra.handleStreamResponsePassthroughV2(ctx, response, cfg); err != nil {
			return 0, err
		}
		return response.StatusCode, nil
	}
	return response.StatusCode, ra.handleResponsePassthrough(ctx, response, cfg)
}

// handleResponsePassthrough handles non-streaming passthrough responses.
func (ra *relayAttempt) handleResponsePassthrough(ctx context.Context, response *http.Response, cfg model.PassthroughConfig) error {
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return fmt.Errorf("failed to read response body: %w", err)
	}
	// 直通路径也必须在写给客户端之前拒绝空壳响应，否则客户端收到 200 {} 后本次请求直接失败、不再换渠道。
	// 用原始 JSON 探针判断，兼容原生 data 数组（embeddings）与 output/content（Responses/Anthropic）等非 Chat 字段。
	if isEmptyRawNonStreamBody(body) {
		return errEmptyUpstreamResponse
	}

	contentType := response.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/json"
	}
	ra.c.Data(http.StatusOK, contentType, body)

	// Sidecar metrics / storedResponse parse：客户端已收到原始 body，只需入站保存 internalResponse
	// 供指标或 Responses replay 回退读取，不再经 inAdapter.TransformResponse 重编码一份丢弃的 JSON。
	// outbound.TransformResponse 只读不改 Header，省去 Clone。
	sidecarResp := &http.Response{
		StatusCode: response.StatusCode,
		Header:     response.Header,
		Body:       io.NopCloser(bytes.NewReader(body)),
	}
	if internalResponse, err := ra.outAdapter.TransformResponse(ctx, sidecarResp); err == nil && internalResponse != nil {
		if storer, ok := ra.inAdapter.(model.NonStreamResponseStorer); ok {
			storer.StoreNonStreamResponse(internalResponse)
		} else {
			_, _ = ra.inAdapter.TransformResponse(ctx, internalResponse)
		}
		if cfg.CollectMetrics {
			ra.collectResponse()
		}
	}

	return nil
}

// forwardViaHTTPStandard 是 forwardViaHTTP 的原路径（直通判定失败时的兜底）。
// 留作显式出口，避免 passthrough 失败时的递归。
func (ra *relayAttempt) forwardViaHTTPStandard(ctx context.Context) (int, error) {
	ra.setActualProtocolMode(dbmodel.ProtocolExecutionModeTransform)
	outboundRequest, err := ra.outAdapter.TransformRequest(
		ctx,
		ra.internalRequest,
		ra.channel.GetBaseUrl(),
		ra.usedKey.ChannelKey,
	)
	if err != nil {
		ra.markProtocolFailure(dbmodel.ProtocolFailureStageRequestTransform)
		log.Warnf("failed to create request: %v", err)
		return 0, fmt.Errorf("failed to create request: %w", err)
	}
	if err := ra.applyParamOverride(outboundRequest); err != nil {
		return 0, err
	}

	// 复制请求头
	ra.copyHeaders(outboundRequest)
	if ra.channel.Type == outbound.OutboundTypeOpenAIResponse {
		outboundRequest.Header.Set("Content-Type", "application/json")
	}

	// 发送请求
	response, err := ra.sendRequest(outboundRequest)
	if err != nil {
		return 0, fmt.Errorf("failed to send request: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	// 检查响应状态
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		ra.retryAfter = parseRetryAfter(response.Header.Get("Retry-After"))
		// 限制错误体读取上限（与 images 路径一致），避免异常上游用巨大错误体放大内存与日志
		body, err := io.ReadAll(io.LimitReader(response.Body, 16*1024))
		if err != nil {
			return response.StatusCode, fmt.Errorf("failed to read response body: %w", err)
		}
		statusCode := normalizeUpstreamStatusCode(response.StatusCode, string(body))
		log.Warnf("upstream error from channel %s: status=%d, body=%s", ra.channel.Name, response.StatusCode, string(body))
		// FIX-B：transform 标准路径同样挂 T9（此前只挂 passthrough，覆盖不对称）
		// 传 response.StatusCode：仅 4xx 才判定（5xx 是网关故障，body 回显白名单文本不得误判）
		if ra.hasToolsRequest() {
			op.ReportToolsUnsupported(ra.channel.ID, ra.internalRequest.Model, string(body), response.StatusCode)
		}
		return statusCode, fmt.Errorf("upstream error: %d: %s", response.StatusCode, string(body))
	}

	// 处理响应
	if ra.internalRequest.Stream != nil && *ra.internalRequest.Stream {
		// Use V2 StreamProcessor-based implementation
		if err := ra.handleStreamResponseV2(ctx, response); err != nil {
			return 0, err
		}
		return response.StatusCode, nil
	}
	if err := ra.handleResponse(ctx, response); err != nil {
		return 0, err
	}
	return response.StatusCode, nil
}

func defaultWSModeForRequest(req *model.InternalLLMRequest) dbmodel.RelayLogWSMode {
	if requiresUpstreamWSContinuation(req) {
		return dbmodel.RelayLogWSModeContinuation
	}
	return dbmodel.RelayLogWSModeFresh
}

func readOutboundRequestBody(req *http.Request) ([]byte, error) {
	if req == nil || req.Body == nil {
		return nil, nil
	}
	if req.GetBody != nil {
		bodyReader, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		defer func() { _ = bodyReader.Close() }()
		return io.ReadAll(bodyReader)
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	return body, nil
}

// getStreamWriter returns the appropriate stream writer for the current request.
func (ra *relayAttempt) getStreamWriter() StreamWriter {
	if ra.streamWriter != nil {
		return ra.streamWriter
	}
	return ra.c.Writer
}

// applyParamOverride merges channel-level JSON request overrides and records the final upstream payload.
func (ra *relayAttempt) applyParamOverride(outboundRequest *http.Request) error {
	return ra.applyParamOverrideWithRawHint(outboundRequest, nil)
}

func (ra *relayAttempt) applyParamOverrideWithRawHint(outboundRequest *http.Request, rawBody []byte) error {
	// 未配置参数覆盖时 ApplyParamOverride 原样不动 body：直通路径直接复用已知字节切片，
	// 避免每次请求额外 GetBody + io.ReadAll 全量复制一份兜底分词载荷（通常不会被消费）。
	if len(rawBody) > 0 && (ra.channel.ParamOverride == nil || strings.TrimSpace(*ra.channel.ParamOverride) == "") {
		ra.metrics.SetTransportRequestPayload(rawBody, ra.internalRequest.Model)
		return nil
	}
	if err := helper.ApplyParamOverride(outboundRequest, ra.channel.ParamOverride); err != nil {
		return err
	}
	if requestBody, readErr := readOutboundRequestBody(outboundRequest); readErr == nil {
		ra.metrics.SetTransportRequestPayload(requestBody, ra.internalRequest.Model)
	}
	return nil
}

// copyHeaders 复制请求头，过滤 hop-by-hop 头
func (ra *relayAttempt) copyHeaders(outboundRequest *http.Request) {
	clientHeaders := make(http.Header)
	if ra.c != nil {
		clientHeaders = ra.c.Request.Header
	}
	policy, err := op.ResolveHeaderPolicy(
		ra.requestContext(),
		ra.channel.ID,
		ra.metrics.CanonicalModelID,
		ra.metrics.RouteCandidateID,
	)
	if err != nil {
		log.Warnf("resolve header policy failed (channel=%d): %v", ra.channel.ID, err)
		policy = op.HeaderPolicyFailureFallback()
	}
	op.ApplyHeaderPolicy(outboundRequest.Header, clientHeaders, ra.channel.CustomHeader, policy)
	ra.recordHeaderPolicyTrace(policy)
	if outboundRequest.Header.Get("User-Agent") == "" {
		outboundRequest.Header.Set("User-Agent", "")
	}
}

func (ra *relayAttempt) recordHeaderPolicyTrace(policy dbmodel.ResolvedHeaderPolicy) {
	if ra == nil || ra.metrics == nil || len(policy.Trace) == 0 {
		return
	}
	if payload, err := json.Marshal(policy.Trace); err == nil {
		ra.metrics.HeaderPolicyTrace = string(payload)
	}
}

func (ra *relayAttempt) isNonStreaming() bool {
	return ra == nil || ra.internalRequest == nil || ra.internalRequest.Stream == nil || !*ra.internalRequest.Stream
}

// applyNonStreamingTimeout 为非流式请求施加整体响应超时。流式请求不能设置
// 整体超时（长生成会误杀），只依赖首 token 超时与客户端断开。
func (ra *relayAttempt) applyNonStreamingTimeout(req *http.Request) (*http.Request, context.CancelFunc) {
	if ra == nil || !ra.isNonStreaming() {
		return req, func() {}
	}
	ctx, cancel := context.WithTimeout(req.Context(), conf.ClientResponseTimeout())
	return req.WithContext(ctx), cancel
}

// sendRequest 发送 HTTP 请求
func (ra *relayAttempt) sendRequest(req *http.Request) (*http.Response, error) {
	if ra.channel.TLSFingerprint != "" {
		return ra.sendFingerprintedRequest(req)
	}

	httpClient, err := helper.ChannelHTTPClientWithContext(req.Context(), ra.channel)
	if err != nil {
		log.Warnf("failed to get http client: %v", err)
		return nil, err
	}

	req = ra.attachFirstTokenBudget(req)
	req, cancelNonStreaming := ra.applyNonStreamingTimeout(req)
	if err := ra.applyChannelCFCookie(req); err != nil {
		ra.closeFirstTokenBudget()
		cancelNonStreaming()
		return nil, err
	}

	response, err := httpClient.Do(req)
	if err != nil {
		cancelNonStreaming()
		if timeoutErr := ra.firstTokenTimeoutIfNeeded(req.Context(), err); timeoutErr != nil {
			ra.closeFirstTokenBudget()
			return nil, timeoutErr
		}
		if isClientCancellation(req.Context(), err) {
			log.Infof("request canceled before upstream response: %v", err)
		} else {
			log.Warnf("failed to send request: %v", err)
		}
		ra.closeFirstTokenBudget()
		return nil, err
	}

	var onClose func()
	if ra.firstTokenBudget != nil {
		onClose = ra.closeFirstTokenBudget
	} else {
		onClose = cancelNonStreaming
	}
	if response != nil && response.Body != nil && onClose != nil {
		response.Body = &closeWithFuncReadCloser{
			ReadCloser: response.Body,
			onClose:    onClose,
		}
	}

	return response, nil
}

// sendFingerprintedRequest 使用浏览器 TLS 指纹客户端发送请求，
// 用于绕过 Cloudflare 对默认 Go HTTP 客户端的浏览器签名封禁。
func (ra *relayAttempt) sendFingerprintedRequest(req *http.Request) (*http.Response, error) {
	fpClient, err := helper.ChannelFingerprintedClient(req.Context(), ra.channel)
	if err != nil {
		log.Warnf("failed to get fingerprinted http client: %v", err)
		return nil, err
	}

	req = ra.attachFirstTokenBudget(req)
	req, cancelNonStreaming := ra.applyNonStreamingTimeout(req)
	if err := ra.applyChannelCFCookie(req); err != nil {
		ra.closeFirstTokenBudget()
		cancelNonStreaming()
		return nil, err
	}

	flatHeaders := make(map[string]string, len(req.Header))
	for key, values := range req.Header {
		if len(values) > 0 {
			flatHeaders[key] = values[0]
		}
	}

	response, err := client.DoFingerprintedRequestContext(
		req.Context(),
		fpClient,
		req.Method,
		req.URL.String(),
		req.Body,
		flatHeaders,
	)
	if err != nil {
		cancelNonStreaming()
		if timeoutErr := ra.firstTokenTimeoutIfNeeded(req.Context(), err); timeoutErr != nil {
			ra.closeFirstTokenBudget()
			return nil, timeoutErr
		}
		if isClientCancellation(req.Context(), err) {
			log.Infof("request canceled before upstream response: %v", err)
		} else {
			log.Warnf("failed to send fingerprinted request: %v", err)
		}
		ra.closeFirstTokenBudget()
		return nil, err
	}

	var onClose func()
	if ra.firstTokenBudget != nil {
		onClose = ra.closeFirstTokenBudget
	} else {
		onClose = cancelNonStreaming
	}
	if response != nil && response.Body != nil && onClose != nil {
		response.Body = &closeWithFuncReadCloser{
			ReadCloser: response.Body,
			onClose:    onClose,
		}
	}

	return response, nil
}

// applyChannelCFCookie 将渠道配置的 Cloudflare clearance cookie 注入请求。
// Cookie 与 TLS 指纹、UA 配套使用，用于通过 CF 挑战页。
func (ra *relayAttempt) applyChannelCFCookie(req *http.Request) error {
	if ra.channel == nil || ra.channel.CFCookieEncrypted == "" {
		return nil
	}
	cookie, err := op.DecryptSecret(ra.channel.CFCookieEncrypted)
	if err != nil {
		return fmt.Errorf("decrypt channel cf cookie: %w", err)
	}
	cookie = strings.TrimSpace(cookie)
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	return nil
}

// handleStreamResponseV2 uses StreamProcessor for unified stream handling.
func (ra *relayAttempt) handleStreamResponseV2(ctx context.Context, response *http.Response) error {
	defer ra.closeFirstTokenBudget()

	// Content-Type validation
	if ct := response.Header.Get("Content-Type"); ct != "" && !strings.Contains(strings.ToLower(ct), "text/event-stream") {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 16*1024))
		return fmt.Errorf("upstream returned non-SSE content-type %q for stream request: %s", ct, string(body))
	}

	// Hand off early heartbeat
	ra.heartbeat.Hand()

	// Build transform function
	transform := func(ctx context.Context, data []byte) ([]byte, error) {
		return ra.transformStreamData(ctx, string(data))
	}

	// Determine first token timeout
	var firstTokenTimeout time.Duration
	if ra.firstTokenTimeOutSec > 0 && ra.firstTokenBudget == nil {
		firstTokenTimeout = time.Duration(ra.firstTokenTimeOutSec) * time.Second
	}

	// Create StreamProcessor
	processor := stream.NewStreamProcessor(stream.StreamConfig{
		Source:            stream.NewSSESource(response.Body, maxSSEEventSize),
		Transform:         transform,
		Writer:            ra.getStreamWriter(),
		Context:           ctx,
		FirstTokenTimeout: firstTokenTimeout,
		InactivityTimeout: streamInactivityTimeout(),
		HeartbeatInterval: streamHeartbeatInterval(),
		TerminalEvents:    clientSuccessTerminalEvents(ra.internalRequest.RawAPIFormat),
		MaxEventSize:      maxSSEEventSize,
		OnFirstToken: func() {
			ra.metrics.SetFirstTokenTime(time.Now())
			ra.stopFirstTokenTimer()
		},
	})

	// Run processor
	err := processor.Run()
	ra.streamResult = processor.Result()

	// Track payload written for metrics collection
	if processor.PayloadWritten() {
		ra.streamPayloadWritten.Store(true)
	}

	// Handle first token timeout specifically
	if err != nil && errors.Is(err, errFirstTokenTimeout) {
		_ = response.Body.Close()
		return ra.firstTokenTimeoutError()
	}

	// Check for context cancellation with first token timeout
	if err != nil {
		if timeoutErr := ra.firstTokenTimeoutIfNeeded(ctx, err); timeoutErr != nil {
			return timeoutErr
		}
	}

	return err
}

// handleStreamResponsePassthroughV2 uses StreamProcessor for unified passthrough handling.
// Works with any PassthroughCapable transformer (Anthropic, OpenAI Responses, etc.).
func (ra *relayAttempt) handleStreamResponsePassthroughV2(ctx context.Context, response *http.Response, cfg model.PassthroughConfig) error {
	defer ra.closeFirstTokenBudget()

	// Content-Type validation
	if ct := response.Header.Get("Content-Type"); ct != "" && !strings.Contains(strings.ToLower(ct), "text/event-stream") {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 16*1024))
		return fmt.Errorf("upstream returned non-SSE content-type %q for stream request: %s", ct, string(body))
	}

	// Hand off early heartbeat
	ra.heartbeat.Hand()

	// Determine first token timeout
	var firstTokenTimeout time.Duration
	if ra.firstTokenTimeOutSec > 0 && ra.firstTokenBudget == nil {
		firstTokenTimeout = time.Duration(ra.firstTokenTimeOutSec) * time.Second
	}

	// 增量旁路指标观察器：每收到一个上游块并写给客户端后顺带按 SSE 行解析喂给 adapter，
	// 不再在内存里攒整条流，结束时也无需全量回放重跑 Transformer 链。
	metricsObserver := newPassthroughMetricsObserver(ra)

	// Create StreamProcessor
	processor := stream.NewStreamProcessor(stream.StreamConfig{
		Source:            stream.NewRawSource(response.Body, 32*1024),
		Transform:         nil, // Passthrough: no transformation
		Writer:            ra.getStreamWriter(),
		Context:           ctx,
		FirstTokenTimeout: firstTokenTimeout,
		InactivityTimeout: streamInactivityTimeout(),
		HeartbeatInterval: streamHeartbeatInterval(),
		BufferRawStream:   false,
		Observe:           metricsObserver.observe,
		TerminalEvents:    cfg.TerminalEvents,
		MaxEventSize:      maxSSEEventSize,
		OnFirstToken: func() {
			ra.metrics.SetFirstTokenTime(time.Now())
			ra.stopFirstTokenTimer()
		},
	})

	// Run processor
	err := processor.Run()
	ra.streamResult = processor.Result()

	// Track payload written for metrics collection
	if processor.PayloadWritten() {
		ra.streamPayloadWritten.Store(true)
	}

	// Handle first token timeout specifically
	if err != nil && errors.Is(err, errFirstTokenTimeout) {
		_ = response.Body.Close()
		return ra.firstTokenTimeoutError()
	}

	// Check for context cancellation with first token timeout
	if err != nil {
		if timeoutErr := ra.firstTokenTimeoutIfNeeded(ctx, err); timeoutErr != nil {
			return timeoutErr
		}
	}

	// 边流边采集的 adapter 状态已就绪：此处只需刷新 EOF 尾部无空行终止的残帧，再采集响应指标。
	// collectResponse 内部有幂等 CAS，断连/正常结束/部分读错路径外层均只生效一次。
	metricsObserver.finish(context.WithoutCancel(ctx))
	if processor.PayloadWritten() && cfg.CollectMetrics {
		ra.collectResponse()
	}

	return err
}

// transformStreamData 转换流式数据
func (ra *relayAttempt) transformStreamData(ctx context.Context, data string) ([]byte, error) {
	events, ok, err := ra.decodeOutboundStreamEvents(ctx, []byte(data))
	if err != nil {
		log.Warnf("failed to transform stream events: %v", err)
		return nil, err
	}
	if ok {
		ra.captureStreamErrorDetail(events)
		return ra.encodeInboundStreamEvents(ctx, events)
	}

	internalStream, err := ra.decodeOutboundStreamResponse(ctx, []byte(data))
	if err != nil {
		log.Warnf("failed to transform stream: %v", err)
		return nil, err
	}
	if internalStream != nil && internalStream.Error != nil {
		ra.captureStreamErrorDetail([]model.StreamEvent{{Kind: model.StreamEventKindError, Error: internalStream.Error}})
	}
	return ra.encodeInboundStreamResponse(ctx, internalStream)
}

// captureStreamErrorDetail 保留流内错误事件的详情（首个非空 message 优先），
// 供终态失败分支写入 attempt.Msg——stream.Result 只记事件名，详情在此处才有。
func (ra *relayAttempt) captureStreamErrorDetail(events []model.StreamEvent) {
	for _, ev := range events {
		if ev.Kind != model.StreamEventKindError || ev.Error == nil {
			continue
		}
		if msg := strings.TrimSpace(ev.Error.Detail.Message); msg != "" {
			if ra.streamErrorDetail == "" {
				ra.streamErrorDetail = msg
			}
			// 后续错误若含状态码信息也追加，保持错误链完整
			if ev.Error.StatusCode > 0 && !strings.Contains(ra.streamErrorDetail, msg) {
				ra.streamErrorDetail = fmt.Sprintf("%s (status %d)", ra.streamErrorDetail, ev.Error.StatusCode)
			}
		}
	}
}

func (ra *relayAttempt) decodeOutboundStreamEvents(ctx context.Context, data []byte) ([]model.StreamEvent, bool, error) {
	outEventAdapter, ok := ra.outAdapter.(model.OutboundStreamEventTransformer)
	if !ok {
		return nil, false, nil
	}
	if _, ok := ra.inAdapter.(model.InboundStreamEventTransformer); !ok {
		return nil, false, nil
	}
	events, err := outEventAdapter.TransformStreamEvent(ctx, data)
	if err != nil {
		ra.markProtocolFailure(dbmodel.ProtocolFailureStageOutboundStreamTransform)
		return nil, true, err
	}
	return events, true, nil
}

func (ra *relayAttempt) encodeInboundStreamEvents(ctx context.Context, events []model.StreamEvent) ([]byte, error) {
	if len(events) == 0 {
		return nil, nil
	}
	inEventAdapter, ok := ra.inAdapter.(model.InboundStreamEventTransformer)
	if !ok {
		return nil, nil
	}
	inStream, err := inEventAdapter.TransformStreamEvents(ctx, events)
	if err != nil {
		ra.markProtocolFailure(dbmodel.ProtocolFailureStageInboundStreamTransform)
		log.Warnf("failed to transform inbound stream events: %v", err)
		return nil, err
	}
	return inStream, nil
}

func (ra *relayAttempt) decodeOutboundStreamResponse(ctx context.Context, data []byte) (*model.InternalLLMResponse, error) {
	response, err := ra.outAdapter.TransformStream(ctx, data)
	if err != nil {
		ra.markProtocolFailure(dbmodel.ProtocolFailureStageOutboundStreamTransform)
	}
	return response, err
}

func (ra *relayAttempt) encodeInboundStreamResponse(ctx context.Context, internalStream *model.InternalLLMResponse) ([]byte, error) {
	inStream, err := ra.inAdapter.TransformStream(ctx, internalStream)
	if err != nil {
		ra.markProtocolFailure(dbmodel.ProtocolFailureStageInboundStreamTransform)
		log.Warnf("failed to transform stream: %v", err)
		return nil, err
	}
	return inStream, nil
}

// handleResponse 处理非流式响应
func (ra *relayAttempt) handleResponse(ctx context.Context, response *http.Response) error {
	internalResponse, err := ra.outAdapter.TransformResponse(ctx, response)
	if err != nil {
		ra.markProtocolFailure(dbmodel.ProtocolFailureStageOutboundResponseTransform)
		log.Warnf("failed to transform response: %v", err)
		return fmt.Errorf("failed to transform outbound response: %w", err)
	}
	// 上游 200 但没有任何内容（如 {} 或不认识的结构）：算失败以便重试/换渠道（对齐上游 64cf6ea2，额外豁免 Responses RawResponsesOutputItems）。
	if isEmptyUpstreamResponsePayload(internalResponse) {
		return errEmptyUpstreamResponse
	}

	inResponse, err := ra.inAdapter.TransformResponse(ctx, internalResponse)
	if err != nil {
		ra.markProtocolFailure(dbmodel.ProtocolFailureStageInboundResponseTransform)
		log.Warnf("failed to transform response: %v", err)
		return fmt.Errorf("failed to transform inbound response: %w", err)
	}

	ra.c.Data(http.StatusOK, "application/json", inResponse)
	return nil
}

func isEmptyUpstreamResponsePayload(internalResponse *model.InternalLLMResponse) bool {
	if internalResponse == nil {
		return true
	}
	if internalResponse.Error != nil {
		return false
	}
	return len(internalResponse.Choices) == 0 &&
		len(internalResponse.EmbeddingData) == 0 &&
		len(internalResponse.RawResponsesOutputItems) == 0
}

// isEmptyRawNonStreamBody 判断非流原始响应是否为不应透传给客户端的空壳。
// 先用零分配的 json.Valid 校验语法，再直接在切片上扫描顶层键值（不经过 reflect/json.Unmarshal，
// 避免每次响应为 5 个 RawMessage 字段分配数百字节）；任何含转义键名等复杂情况回退原解析。
func isEmptyRawNonStreamBody(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return true
	}
	if !json.Valid(trimmed) {
		return false
	}
	if trimmed[0] != '{' {
		// 合法 JSON 中仅 null 反序列化进 struct 成功且字段为空；数组/标量均报错 -> 非空。
		return string(trimmed) == "null"
	}
	return isEmptyChatObjectPayload(trimmed)
}

// isEmptyChatObjectPayload 在已确认 json.Valid 的 JSON 对象上无分配扫描目标字段。
func isEmptyChatObjectPayload(obj []byte) bool {
	var nonEmptyErr, neChoices, neData, neOutput, neContent bool
	i := 1
	n := len(obj)
	for {
		for i < n && (obj[i] == ' ' || obj[i] == '\n' || obj[i] == '\r' || obj[i] == '\t') {
			i++
		}
		if i >= n || obj[i] == '}' {
			break
		}
		// obj[i] == '"'
		keyStart := i + 1
		keyEnd := keyStart
		escaped := false
		for keyEnd < n && obj[keyEnd] != '"' {
			if obj[keyEnd] == '\\' {
				escaped = true
				keyEnd += 2
				continue
			}
			keyEnd++
		}
		if escaped {
			return isEmptyRawNonStreamBodyReference(obj)
		}
		key := obj[keyStart:keyEnd]
		i = keyEnd + 1
		for i < n && (obj[i] == ' ' || obj[i] == '\n' || obj[i] == '\r' || obj[i] == '\t') {
			i++
		}
		i++ // skip ':'
		for i < n && (obj[i] == ' ' || obj[i] == '\n' || obj[i] == '\r' || obj[i] == '\t') {
			i++
		}
		valStart := i
		i = skipJSONValueFast(obj, i)
		val := bytes.TrimSpace(obj[valStart:i])

		switch string(key) {
		case "error":
			nonEmptyErr = rawPayloadFieldNonEmpty(val)
		case "choices":
			neChoices = rawPayloadFieldNonEmpty(val)
		case "data":
			neData = rawPayloadFieldNonEmpty(val)
		case "output":
			neOutput = rawPayloadFieldNonEmpty(val)
		case "content":
			neContent = rawPayloadFieldNonEmpty(val)
		default:
			// encoding/json 对字段名做 ASCII 大小写折叠兜底匹配（如 "Choices"），走参考实现保持一致。
			for _, target := range [...]string{"error", "choices", "data", "output", "content"} {
				if len(key) == len(target) && strings.EqualFold(string(key), target) {
					return isEmptyRawNonStreamBodyReference(obj)
				}
			}
		}
		for i < n && (obj[i] == ' ' || obj[i] == '\n' || obj[i] == '\r' || obj[i] == '\t') {
			i++
		}
		if i < n && obj[i] == ',' {
			i++
			continue
		}
		break
	}
	if nonEmptyErr {
		return false
	}
	return !neChoices && !neData && !neOutput && !neContent
}

// skipJSONValueFast 在合法 JSON 切片上跳过单个值，返回下一个分隔符下标。
func skipJSONValueFast(b []byte, i int) int {
	n := len(b)
	if i >= n {
		return i
	}
	if b[i] == '"' {
		i++
		for i < n {
			if b[i] == '\\' {
				i += 2
				continue
			}
			if b[i] == '"' {
				return i + 1
			}
			i++
		}
		return i
	}
	if b[i] != '{' && b[i] != '[' {
		for i < n {
			switch b[i] {
			case ',', '}', ']', ' ', '\n', '\r', '\t':
				return i
			}
			i++
		}
		return i
	}
	depth := 0
	for i < n {
		ch := b[i]
		if ch == '"' {
			i++
			for i < n {
				if b[i] == '\\' {
					i += 2
					continue
				}
				if b[i] == '"' {
					break
				}
				i++
			}
			i++
			continue
		}
		switch ch {
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
		i++
	}
	return i
}

func isEmptyRawNonStreamBodyReference(trimmed []byte) bool {
	var probe struct {
		Choices json.RawMessage `json:"choices"`
		Data    json.RawMessage `json:"data"`
		Output  json.RawMessage `json:"output"`
		Content json.RawMessage `json:"content"`
		Error   json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(trimmed, &probe); err != nil {
		return false
	}
	if rawPayloadFieldNonEmpty(probe.Error) {
		return false
	}
	return !rawPayloadFieldNonEmpty(probe.Choices) &&
		!rawPayloadFieldNonEmpty(probe.Data) &&
		!rawPayloadFieldNonEmpty(probe.Output) &&
		!rawPayloadFieldNonEmpty(probe.Content)
}

func rawPayloadFieldNonEmpty(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	switch string(trimmed) {
	case "null", "[]", "{}", `""`:
		return false
	}
	return true
}

func (ra *relayAttempt) markProtocolFailure(stage dbmodel.ProtocolFailureStage) {
	if ra == nil || stage == "" {
		return
	}
	ra.protocolFailureStage = stage
	if ra.metrics != nil {
		ra.metrics.SetProtocolFailureStage(stage)
	}
}

func (ra *relayAttempt) setActualProtocolMode(mode dbmodel.ProtocolExecutionMode) {
	if ra == nil {
		return
	}
	ra.protocolMode = mode
	if ra.metrics == nil {
		return
	}
	ra.metrics.SetProtocolDecision(
		ra.metrics.InboundProtocol,
		ra.metrics.OutboundProtocol,
		mode,
		ra.metrics.ProtocolPolicy,
		ra.metrics.ProtocolAllowLossy,
		ra.metrics.ProtocolWarnings,
	)
}

// collectResponse 收集响应信息
func (ra *relayAttempt) collectResponse() {
	if ra == nil || ra.inAdapter == nil || ra.metrics == nil {
		return
	}
	if !ra.responseCollected.CompareAndSwap(false, true) {
		return
	}
	internalResponse, err := ra.inAdapter.GetInternalResponse(ra.requestContext())
	if err != nil {
		log.Debugf("collectResponse: failed to get internal response: %v", err)
		return
	}
	if internalResponse == nil {
		log.Debugf("collectResponse: internal response is nil (stream may not be complete)")
		return
	}

	actualModel := strings.TrimSpace(internalResponse.Model)
	if actualModel == "" && ra.internalRequest != nil {
		actualModel = strings.TrimSpace(ra.internalRequest.Model)
	}
	ra.metrics.SetInternalResponse(internalResponse, actualModel)
}

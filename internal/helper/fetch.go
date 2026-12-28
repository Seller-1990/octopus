package helper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/transformer/outbound"
	outGemini "github.com/bestruirui/octopus/internal/transformer/outbound/gemini"
	"github.com/bestruirui/octopus/internal/utils/httputil"
	"github.com/dlclark/regexp2"
)

const (
	modelFetchUserAgent     = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/132.0.0.0 Safari/537.36"
	maxFetchPages           = 100
	maxFetchedModels        = 200000
	maxModelFetchErrorBytes = 16 << 10
	maxModelFetchRetries    = 2
	maxModelFetchRetryAfter = 5 * time.Second
	modelFetchPageTimeout   = 60 * time.Second
	maxModelErrorSummary    = 512
)

var (
	maxModelFetchBodyBytes = 32 << 20
	modelFetchBackoff      = func(attempt int) time.Duration {
		return time.Duration(1<<attempt) * 100 * time.Millisecond
	}
	errModelFetchBodyTooLarge = errors.New("model fetch response body exceeds limit")
)

type modelFetchLimits struct {
	pages      int
	models     int
	bodyBytes  int
	maxRetries int
	backoff    func(int) time.Duration
}

func defaultModelFetchLimits() modelFetchLimits {
	return modelFetchLimits{
		pages:      maxFetchPages,
		models:     maxFetchedModels,
		bodyBytes:  maxModelFetchBodyBytes,
		maxRetries: maxModelFetchRetries,
		backoff:    func(attempt int) time.Duration { return modelFetchBackoff(attempt) },
	}
}

type openAIModelListEnvelope struct {
	Object string              `json:"object"`
	Data   []model.OpenAIModel `json:"data"`
}

func (envelope *openAIModelListEnvelope) modelList() []string {
	models := make([]string, 0, len(envelope.Data))
	for _, item := range envelope.Data {
		models = append(models, item.ID)
	}
	return models
}

type geminiModelListEnvelope struct {
	Kind          string              `json:"kind"`
	Models        []model.GeminiModel `json:"models"`
	NextPageToken string              `json:"nextPageToken"`
}

func (envelope *geminiModelListEnvelope) modelList() []string {
	models := make([]string, 0, len(envelope.Models))
	for _, item := range envelope.Models {
		models = append(models, strings.TrimPrefix(item.Name, "models/"))
	}
	return models
}

type anthropicModelListEnvelope struct {
	Data    []model.AnthropicModel `json:"data"`
	FirstID string                 `json:"first_id"`
	HasMore bool                   `json:"has_more"`
	LastID  string                 `json:"last_id"`
}

func (envelope *anthropicModelListEnvelope) modelList() []string {
	models := make([]string, 0, len(envelope.Data))
	for _, item := range envelope.Data {
		models = append(models, item.ID)
	}
	return models
}

type modelListEnvelope interface {
	modelList() []string
}

func FetchModels(ctx context.Context, request model.Channel) ([]string, error) {
	return fetchModelsWithLimits(ctx, request, defaultModelFetchLimits())
}

func fetchModelsWithLimits(ctx context.Context, request model.Channel, limits modelFetchLimits) ([]string, error) {
	client, err := ChannelHTTPClientWithContext(ctx, &request)
	if err != nil {
		return nil, err
	}
	var fetchModel []string
	switch request.Type {
	case outbound.OutboundTypeAnthropic:
		fetchModel, err = fetchAnthropicModels(client, ctx, request, limits)
	case outbound.OutboundTypeGemini:
		fetchModel, err = fetchGeminiModels(client, ctx, request, limits)
	default:
		fetchModel, err = fetchOpenAIModels(client, ctx, request, limits)
	}
	if err != nil {
		return nil, err
	}
	if request.MatchRegex != nil && *request.MatchRegex != "" {
		matchModel := make([]string, 0)
		re, err := regexp2.Compile(*request.MatchRegex, regexp2.ECMAScript)
		if err != nil {
			return nil, err
		}
		for _, modelName := range fetchModel {
			matched, err := re.MatchString(modelName)
			if err != nil {
				return nil, err
			}
			if matched {
				matchModel = append(matchModel, modelName)
			}
		}
		return matchModel, nil
	}
	return fetchModel, nil
}

// refer: https://platform.openai.com/docs/api-reference/models/list
func fetchOpenAIModels(client *http.Client, ctx context.Context, request model.Channel, limits modelFetchLimits) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, request.GetBaseUrl()+"/models", nil)
	if err != nil {
		return nil, err
	}
	applyDefaultModelRequestHeaders(req, request)
	req.Header.Set("Authorization", "Bearer "+request.GetChannelKey().ChannelKey)

	var result openAIModelListEnvelope
	if err := fetchModelPage(client, req, limits, &result); err != nil {
		return nil, err
	}
	return appendFetchedModels(nil, result.modelList(), limits.models)
}

// refer: https://ai.google.dev/api/models
func fetchGeminiModels(client *http.Client, ctx context.Context, request model.Channel, limits modelFetchLimits) ([]string, error) {
	var allModels []string
	pageToken := ""
	seenPageTokens := map[string]bool{}

	// 与 chat 适配器的 G-H5 规则同口径：base 缺版本段时补 /v1beta 再拼 /models，
	// 否则裸主机渠道 chat 正常但 /models 404（Gemini 官方域名即裸主机）。
	// 解析失败直接上抛——与 chat 路径口径一致，后续 NewRequest 也会以同样错误失败
	versionedBase, urlErr := outGemini.AppendVersionFallback(request.GetBaseUrl())
	if urlErr != nil {
		return nil, urlErr
	}

	for {
		if len(seenPageTokens) >= limits.pages {
			return nil, fmt.Errorf("model fetch pagination limit reached: %d pages", limits.pages)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet,
			strings.TrimSuffix(versionedBase, "/")+"/models", nil)
		if err != nil {
			return nil, err
		}
		applyDefaultModelRequestHeaders(req, request)
		req.Header.Set("X-Goog-Api-Key", request.GetChannelKey().ChannelKey)
		if pageToken != "" {
			q := req.URL.Query()
			q.Add("pageToken", pageToken)
			req.URL.RawQuery = q.Encode()
		}

		var result geminiModelListEnvelope
		if err := fetchModelPage(client, req, limits, &result); err != nil {
			return nil, err
		}
		allModels, err = appendFetchedModels(allModels, result.modelList(), limits.models)
		if err != nil {
			return nil, err
		}

		if result.NextPageToken == "" {
			break
		}
		// 畸形上游可能重复返回相同的 nextPageToken，导致死循环持续请求
		if seenPageTokens[result.NextPageToken] {
			break
		}
		seenPageTokens[result.NextPageToken] = true
		pageToken = result.NextPageToken
	}
	if len(allModels) == 0 {
		return fetchOpenAIModels(client, ctx, request, limits)
	}
	return allModels, nil
}

// refer: https://platform.claude.com/docs
func fetchAnthropicModels(client *http.Client, ctx context.Context, request model.Channel, limits modelFetchLimits) ([]string, error) {
	var allModels []string
	var afterID string
	pages := 0
	for {
		if pages >= limits.pages {
			return nil, fmt.Errorf("model fetch pagination limit reached: %d pages", limits.pages)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, request.GetBaseUrl()+"/models", nil)
		if err != nil {
			return nil, err
		}
		applyDefaultModelRequestHeaders(req, request)
		req.Header.Set("X-Api-Key", request.GetChannelKey().ChannelKey)
		req.Header.Set("Anthropic-Version", "2023-06-01")
		q := req.URL.Query()
		if afterID != "" {
			q.Set("after_id", afterID)
		}
		req.URL.RawQuery = q.Encode()

		var result anthropicModelListEnvelope
		if err := fetchModelPage(client, req, limits, &result); err != nil {
			return nil, err
		}
		pages++
		allModels, err = appendFetchedModels(allModels, result.modelList(), limits.models)
		if err != nil {
			return nil, err
		}

		if !result.HasMore {
			break
		}

		// 畸形上游可能返回 has_more=true 但 last_id 为空或不变，
		// 下一轮请求将与本轮完全相同，导致死循环持续打上游
		if result.LastID == "" || result.LastID == afterID {
			break
		}
		afterID = result.LastID
	}
	if len(allModels) == 0 {
		return fetchOpenAIModels(client, ctx, request, limits)
	}
	return allModels, nil
}

func appendFetchedModels(allModels, pageModels []string, limit int) ([]string, error) {
	if len(allModels)+len(pageModels) > limit {
		return nil, fmt.Errorf("model fetch limit reached: %d models", limit)
	}
	return append(allModels, pageModels...), nil
}

func fetchModelPage(client *http.Client, req *http.Request, limits modelFetchLimits, result modelListEnvelope) error {
	if client == nil {
		return errors.New("http client is nil")
	}
	var lastErr error
	for attempt := 0; attempt <= limits.maxRetries; attempt++ {
		pageCtx, pageCancel := context.WithTimeout(req.Context(), modelFetchPageTimeout)
		pageReq := req.Clone(pageCtx)
		resp, err := client.Do(pageReq)
		var statusCode int
		var contentType, retryAfter string
		if resp != nil {
			statusCode = resp.StatusCode
			contentType = resp.Header.Get("Content-Type")
			retryAfter = resp.Header.Get("Retry-After")
		}
		if err != nil {
			pageCancel()
			lastErr = err
			if attempt == limits.maxRetries {
				return err
			}
			if !shouldRetryModelFetch(statusCode, err) {
				return err
			}
			if err := sleepModelFetchBackoff(req.Context(), limits, attempt, retryAfter); err != nil {
				return err
			}
			continue
		}
		bodyBytes, readErr := readModelFetchBody(resp, limits.bodyBytes)
		_ = resp.Body.Close()
		pageCancel()
		if readErr == nil {
			decodeErr := decodeModelJSONResponse(statusCode, contentType, bodyBytes, result, limits.bodyBytes)
			if decodeErr == nil {
				return nil
			}
			lastErr = decodeErr
			if attempt == limits.maxRetries {
				return decodeErr
			}
			if !shouldRetryModelFetch(statusCode, nil) {
				return decodeErr
			}
			if err := sleepModelFetchBackoff(req.Context(), limits, attempt, retryAfter); err != nil {
				return err
			}
			continue
		}
		lastErr = readErr
		if attempt == limits.maxRetries || !shouldRetryModelFetch(statusCode, readErr) ||
			errors.Is(readErr, errModelFetchBodyTooLarge) {
			return readErr
		}
		if err := sleepModelFetchBackoff(req.Context(), limits, attempt, retryAfter); err != nil {
			return err
		}
	}
	return lastErr
}

func readModelFetchBody(resp *http.Response, limit int) ([]byte, error) {
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return io.ReadAll(io.LimitReader(resp.Body, maxModelFetchErrorBytes))
	}
	readLimit := int64(max(limit, 0)) + 1
	limited := io.LimitReader(resp.Body, readLimit)
	var bodyBytes []byte
	if resp.ContentLength > 0 && resp.ContentLength <= int64(max(limit, 0)) {
		var buf bytes.Buffer
		buf.Grow(int(resp.ContentLength))
		if _, err := buf.ReadFrom(limited); err != nil {
			return nil, err
		}
		bodyBytes = buf.Bytes()
	} else {
		var err error
		bodyBytes, err = io.ReadAll(limited)
		if err != nil {
			return nil, err
		}
	}
	if len(bodyBytes) > limit {
		return nil, fmt.Errorf("%w (%d bytes)", errModelFetchBodyTooLarge, limit)
	}
	return bodyBytes, nil
}

func shouldRetryModelFetch(statusCode int, err error) bool {
	if statusCode == http.StatusTooManyRequests || statusCode >= 500 && statusCode <= 599 {
		return true
	}
	if err == nil || errors.Is(err, errModelFetchBodyTooLarge) {
		return false
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		if urlErr.Timeout() {
			return true
		}
		err = urlErr.Err
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) ||
		errors.Is(err, syscall.EPIPE)
}

func sleepModelFetchBackoff(ctx context.Context, limits modelFetchLimits, attempt int, retryAfter string) error {
	delay := modelFetchBackoff(attempt)
	if limits.backoff != nil {
		delay = limits.backoff(attempt)
	}
	if statusRetryAfter := httputil.ParseRetryAfter(retryAfter, time.Now(), maxModelFetchRetryAfter); statusRetryAfter > delay {
		delay = statusRetryAfter
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// applyDefaultModelRequestHeaders 为模型拉取请求设置默认头。
// 前置条件：req 非 nil（调用方须先处理 NewRequestWithContext 的错误）。
func applyDefaultModelRequestHeaders(req *http.Request, request model.Channel) {
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", modelFetchUserAgent)
	}
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json, text/plain, */*")
	}
	if req.Header.Get("Accept-Language") == "" {
		req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	}
	for _, header := range request.CustomHeader {
		if header.HeaderKey != "" {
			req.Header.Set(header.HeaderKey, header.HeaderValue)
		}
	}
}

func decodeModelJSONResponse(statusCode int, contentType string, bodyBytes []byte, result modelListEnvelope, maxBodyBytes int) error {
	if statusCode < 200 || statusCode >= 300 {
		return formatModelHTTPError(statusCode, contentType, bodyBytes)
	}
	trimmed := bytes.TrimSpace(bodyBytes)
	if len(trimmed) == 0 {
		// 200 + 空 body 不是「零个模型」的合法表达:静默解码成空列表会让同步任务撤掉全部模型与路由。
		return fmt.Errorf("decode response failed: upstream returned an empty body")
	}
	if trimmed[0] != '{' {
		// 模型列表端点的合法响应都是 JSON 对象(data/models 包裹),数组/null/标量均为畸形。
		kind := "scalar"
		switch trimmed[0] {
		case '[':
			kind = "array"
		case 'n':
			kind = "null"
		case '"':
			kind = "string"
		}
		return fmt.Errorf("decode response failed: unexpected JSON %s, want object", kind)
	}
	if len(trimmed) > maxBodyBytes {
		return fmt.Errorf("decode response failed: %w (%d bytes)", errModelFetchBodyTooLarge, maxBodyBytes)
	}
	if handled, err := tryDecodeModelListFast(trimmed, result); handled {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	if err := decoder.Decode(result); err != nil {
		if summary := extractModelHTMLResponseSummary(contentType, bodyBytes); summary != "" {
			return fmt.Errorf("decode response failed: %s", summary)
		}
		return fmt.Errorf("decode response failed: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("decode response failed: unexpected trailing data after JSON object")
	}
	// 单次反序列化后 Data/Models 切片仍为 nil 即字段缺失（或 null）；
	// 明确 "data":[] 会被 encoding/json 赋为非 nil 空切片，属合法空列表。
	// 不使用 DisallowUnknownFields，兼容上游模型对象/外层对象携带的扩展字段。
	switch envelope := result.(type) {
	case *openAIModelListEnvelope:
		if envelope.Data == nil {
			return errModelListFieldMissing
		}
	case *geminiModelListEnvelope:
		if envelope.Models == nil {
			return errModelListFieldMissing
		}
	case *anthropicModelListEnvelope:
		if envelope.Data == nil {
			return errModelListFieldMissing
		}
	}
	return nil
}

func formatModelHTTPError(statusCode int, contentType string, bodyBytes []byte) error {
	if payload, ok := parseModelErrorPayload(bodyBytes); ok {
		if message := extractModelErrorMessage(payload); message != "" {
			return fmt.Errorf("http %d: %s", statusCode, trimModelErrorSummary(message))
		}
	}
	if summary := extractModelHTMLResponseSummary(contentType, bodyBytes); summary != "" {
		return fmt.Errorf("http %d: %s", statusCode, summary)
	}
	return fmt.Errorf("http %d: %s", statusCode, trimModelErrorSummary(string(bodyBytes)))
}

func trimModelErrorSummary(message string) string {
	trimmed := strings.TrimSpace(message)
	runes := []rune(trimmed)
	if len(runes) > maxModelErrorSummary {
		return string(runes[:maxModelErrorSummary]) + "..."
	}
	return trimmed
}

func parseModelErrorPayload(bodyBytes []byte) (map[string]any, bool) {
	if len(bodyBytes) == 0 {
		return map[string]any{}, true
	}
	var payload map[string]any
	if err := json.Unmarshal(bodyBytes, &payload); err != nil {
		return nil, false
	}
	return payload, true
}

func extractModelErrorMessage(payload map[string]any) string {
	if payload == nil {
		return ""
	}
	if message, ok := payload["message"].(string); ok && strings.TrimSpace(message) != "" {
		return strings.TrimSpace(message)
	}
	if message, ok := payload["msg"].(string); ok && strings.TrimSpace(message) != "" {
		return strings.TrimSpace(message)
	}
	if errorPayload, ok := payload["error"].(map[string]any); ok {
		if message, ok := errorPayload["message"].(string); ok && strings.TrimSpace(message) != "" {
			return strings.TrimSpace(message)
		}
	}
	return ""
}

func extractModelHTMLResponseSummary(contentType string, bodyBytes []byte) string {
	body := strings.TrimSpace(string(bodyBytes))
	if body == "" {
		return ""
	}
	lowered := strings.ToLower(body)
	loweredContentType := strings.ToLower(contentType)
	if !strings.Contains(loweredContentType, "text/html") && !strings.Contains(lowered, "<html") && !strings.Contains(lowered, "<!doctype") {
		if strings.Contains(lowered, "just a moment") {
			return "Just a moment..."
		}
		return ""
	}
	if start := strings.Index(lowered, "<title>"); start >= 0 {
		start += len("<title>")
		if end := strings.Index(lowered[start:], "</title>"); end >= 0 {
			title := strings.TrimSpace(body[start : start+end])
			if pipe := strings.Index(title, "|"); pipe >= 0 {
				title = strings.TrimSpace(title[:pipe])
			}
			if title != "" {
				return title
			}
		}
	}
	if strings.Contains(lowered, "just a moment") {
		return "Just a moment..."
	}
	if strings.Contains(lowered, "cloudflare tunnel error") {
		return "Cloudflare Tunnel error"
	}
	if strings.Contains(lowered, "cloudflare") {
		return "Cloudflare challenge"
	}
	return ""
}

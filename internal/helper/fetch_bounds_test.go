package helper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/transformer/outbound"
)

func testFetchChannel(serverURL string, channelType outbound.OutboundType) model.Channel {
	return model.Channel{
		Type:     channelType,
		BaseUrls: []model.BaseUrl{{URL: serverURL}},
		Keys:     []model.ChannelKey{{Enabled: true, ChannelKey: "managed-key"}},
	}
}

func testFetchLimits() modelFetchLimits {
	limits := defaultModelFetchLimits()
	limits.backoff = func(int) time.Duration { return time.Millisecond }
	return limits
}

func setFastModelFetchBackoff(t *testing.T) {
	t.Helper()
	original := modelFetchBackoff
	modelFetchBackoff = func(int) time.Duration { return time.Millisecond }
	t.Cleanup(func() { modelFetchBackoff = original })
}

func TestFetchModelsGeminiDuplicatePageTokenTerminates(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"models":[{"name":"models/m1"}],"nextPageToken":"same"}`))
	}))
	defer server.Close()

	models, err := fetchModelsWithLimits(context.Background(),
		testFetchChannel(server.URL, outbound.OutboundTypeGemini), testFetchLimits())
	if err != nil {
		t.Fatalf("duplicate page token must terminate cleanly: %v", err)
	}
	if len(models) != 2 || models[0] != "m1" || models[1] != "m1" {
		t.Fatalf("unexpected models: %v", models)
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("expected 2 requests before duplicate token terminates, got %d", got)
	}
}

func TestFetchModelsPaginationLimitsReturnError(t *testing.T) {
	cases := []struct {
		name        string
		channelType outbound.OutboundType
		body        string
		wantPages   int
		wantLimit   string
	}{
		{
			name:        "gemini max pages",
			channelType: outbound.OutboundTypeGemini,
			body:        `{"models":[{"name":"models/m1"}],"nextPageToken":"tok-%d"}`,
			wantPages:   3,
			wantLimit:   "pagination limit reached",
		},
		{
			name:        "anthropic max pages",
			channelType: outbound.OutboundTypeAnthropic,
			body:        `{"data":[{"id":"m1"}],"has_more":true,"last_id":"id-%d"}`,
			wantPages:   3,
			wantLimit:   "pagination limit reached",
		},
		{
			name:        "gemini max models",
			channelType: outbound.OutboundTypeGemini,
			body:        `{"models":[{"name":"models/m1"},{"name":"models/m2"}],"nextPageToken":"tok-next"}`,
			wantPages:   2,
			wantLimit:   "model fetch limit reached",
		},
		{
			name:        "anthropic max models",
			channelType: outbound.OutboundTypeAnthropic,
			body:        `{"data":[{"id":"m1"},{"id":"m2"}],"has_more":true,"last_id":"id-next"}`,
			wantPages:   2,
			wantLimit:   "model fetch limit reached",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setFastModelFetchBackoff(t)
			var requests atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				_, _ = fmt.Fprintf(w, tc.body, requests.Load())
			}))
			defer server.Close()

			limits := testFetchLimits()
			if strings.Contains(tc.name, "max models") {
				limits.models = 3
				limits.pages = 10
				server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					_, _ = w.Write([]byte(tc.body))
				})
			} else {
				limits.pages = 3
			}
			_, err := fetchModelsWithLimits(context.Background(),
				testFetchChannel(server.URL, tc.channelType), limits)
			if err == nil || !strings.Contains(err.Error(), tc.wantLimit) {
				t.Fatalf("expected %q error, got %v", tc.wantLimit, err)
			}
			if got := requests.Load(); int64(tc.wantPages) != got {
				t.Fatalf("expected %d requests, got %d", tc.wantPages, got)
			}
		})
	}
}

func TestFetchModelsRejectsOversizedResponseBody(t *testing.T) {
	original := maxModelFetchBodyBytes
	maxModelFetchBodyBytes = 256
	t.Cleanup(func() { maxModelFetchBodyBytes = original })

	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"data":[{"id":"` + strings.Repeat("x", 512) + `"}]}`))
	}))
	defer server.Close()

	_, err := FetchModels(context.Background(), testFetchChannel(server.URL, outbound.OutboundTypeOpenAIChat))
	if err == nil || !errors.Is(err, errModelFetchBodyTooLarge) {
		t.Fatalf("expected body limit error, got %v", err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("oversized body must not be retried, got %d requests", got)
	}
}

func TestFetchModelsRetries429AndNot400(t *testing.T) {
	cases := []struct {
		name       string
		statusCode int
		wantReqs   int64
		wantErr    bool
	}{
		{"429 retries exhausted", http.StatusTooManyRequests, 3, true},
		{"400 no retry", http.StatusBadRequest, 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setFastModelFetchBackoff(t)
			var requests atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.WriteHeader(tc.statusCode)
				_, _ = w.Write([]byte(`{"message":"slow down"}`))
			}))
			defer server.Close()

			limits := testFetchLimits()
			models, err := fetchModelsWithLimits(context.Background(),
				testFetchChannel(server.URL, outbound.OutboundTypeOpenAIChat), limits)
			if (err != nil) != tc.wantErr {
				t.Fatalf("unexpected error state: models=%v err=%v", models, err)
			}
			if got := requests.Load(); got != tc.wantReqs {
				t.Fatalf("expected %d requests, got %d", tc.wantReqs, got)
			}
		})
	}
}

func TestFetchModels429RetrySucceeds(t *testing.T) {
	setFastModelFetchBackoff(t)
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"message":"slow down"}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
	}))
	defer server.Close()

	models, err := FetchModels(context.Background(), testFetchChannel(server.URL, outbound.OutboundTypeOpenAIChat))
	t.Logf("requests=%d modelFetchBackoff=%v", requests.Load(), modelFetchBackoff(0))
	if err != nil {
		t.Fatalf("expected 429 retry to succeed: %v", err)
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("expected 2 requests, got %d", got)
	}
	if len(models) != 1 || models[0] != "m1" {
		t.Fatalf("unexpected models after retry: %v", models)
	}
}

func TestFetchModelsRetryRespectsContextCancellation(t *testing.T) {
	limits := defaultModelFetchLimits()
	limits.backoff = func(int) time.Duration { return 10 * time.Second }
	ctx, cancel := context.WithCancel(context.Background())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		cancel()
	}))
	defer server.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	var result openAIModelListEnvelope
	start := time.Now()
	err = fetchModelPage(server.Client(), req, limits, &result)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context cancellation, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("backoff did not respect cancellation: %s", elapsed)
	}
}

func TestFetchModelsErrorSummaryIsBounded(t *testing.T) {
	longMessage := strings.Repeat("e", 10000)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": longMessage})
	}))
	defer server.Close()

	_, err := FetchModels(context.Background(), testFetchChannel(server.URL, outbound.OutboundTypeOpenAIChat))
	if err == nil || !strings.HasPrefix(err.Error(), "http 400: ") {
		t.Fatalf("expected http 400 error, got %v", err)
	}
	if len(err.Error()) > 1024 {
		t.Fatalf("error summary not truncated: %d bytes", len(err.Error()))
	}
}

func TestDecodeModelJSONResponseToleratesExtraUpstreamFields(t *testing.T) {
	body := []byte(`{"object":"list","extra_top":{"v":1},"data":[{"id":"gpt-ext","object":"model","owned_by":"x","display_name":"Ext","vendor_extra":{"tier":"pro"}}]}`)
	env := &openAIModelListEnvelope{}
	if err := decodeModelJSONResponse(http.StatusOK, "application/json", body, env, 1<<20); err != nil {
		t.Fatalf("expected extra upstream fields tolerated, got %v", err)
	}
	if got := env.modelList(); len(got) != 1 || got[0] != "gpt-ext" {
		t.Fatalf("unexpected decoded models: %v", got)
	}

	// 缺 data 字段仍拒绝，明确空数组允许。
	if err := decodeModelJSONResponse(http.StatusOK, "application/json", []byte(`{"object":"list","extra_top":1}`), &openAIModelListEnvelope{}, 1<<20); err == nil {
		t.Fatal("expected missing data field to fail")
	}
	emptyEnv := &openAIModelListEnvelope{}
	if err := decodeModelJSONResponse(http.StatusOK, "application/json", []byte(`{"object":"list","data":[]}`), emptyEnv, 1<<20); err != nil {
		t.Fatalf("expected explicit empty array to succeed, got %v", err)
	}
	if emptyEnv.Data == nil {
		t.Fatal("expected non-nil empty slice for explicit []")
	}
}

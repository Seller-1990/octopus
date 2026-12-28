package op

import (
	"context"
	"encoding/json"
	"math"
	"math/rand"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
)

func TestAPIKeyQuotaNonFiniteNeverPoisonsProperty(t *testing.T) {
	ctx := setupAPIKeyOpTestDB(t)
	key := &model.APIKey{
		Name:        "quota-prop-key",
		APIKey:      "sk-quota-prop-test",
		QuotaLimit:  1000,
		QuotaPeriod: "daily",
		Enabled:     true,
	}
	if err := APIKeyCreate(key, ctx); err != nil {
		t.Fatalf("APIKeyCreate: %v", err)
	}
	if err := APIKeyIncrementQuotaUsed(ctx, key.ID, 10); err != nil {
		t.Fatalf("initial finite increment: %v", err)
	}
	for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		err := APIKeyIncrementQuotaUsed(ctx, key.ID, bad)
		got, getErr := APIKeyGet(key.ID, ctx)
		if getErr != nil {
			t.Fatalf("APIKeyGet: %v", getErr)
		}
		if math.IsNaN(got.QuotaUsed) || math.IsInf(got.QuotaUsed, 0) {
			t.Fatalf("cache QuotaUsed poisoned to %v after cost=%v (err=%v); quota check bypassed=%v", got.QuotaUsed, bad, err, !(got.QuotaUsed >= got.QuotaLimit))
		}
		if err == nil {
			t.Fatalf("expected error for non-finite cost %v, got nil (silent swallow)", bad)
		}
	}

	// Property: mixed finite/non-finite stream preserves exact finite sum.
	rng := rand.New(rand.NewSource(777))
	pool := []float64{0, 0.5, 1, 3.25, 10, math.NaN(), math.Inf(1), math.Inf(-1)}
	expected := 10.0
	for i := 0; i < 2000; i++ {
		c := pool[rng.Intn(len(pool))]
		err := APIKeyIncrementQuotaUsed(ctx, key.ID, c)
		finitePositive := !math.IsNaN(c) && !math.IsInf(c, 0) && c > 0
		if finitePositive {
			expected += c
			if err != nil {
				t.Fatalf("finite cost %v returned unexpected error: %v", c, err)
			}
		}
		got, _ := APIKeyGet(key.ID, ctx)
		if math.IsNaN(got.QuotaUsed) || math.IsInf(got.QuotaUsed, 0) || math.Abs(got.QuotaUsed-expected) > 1e-9 {
			t.Fatalf("iter %d cost=%v: cache QuotaUsed=%v, want finite %v", i, c, got.QuotaUsed, expected)
		}
	}
	if err := APIKeyQuotaFlushDB(ctx); err != nil {
		t.Fatalf("APIKeyQuotaFlushDB after non-finite attempts: %v", err)
	}
}

func TestPriceCompareAndScoreFiniteProperty(t *testing.T) {
	specials := []float64{math.NaN(), math.Inf(1), math.Inf(-1), 1e308, -1e308, 1e-300, 0, 1, 10, -1}
	rng := rand.New(rand.NewSource(31337))
	for iter := 0; iter < 5000; iter++ {
		n := 1 + rng.Intn(6)
		vals := make([]float64, n)
		for i := range vals {
			vals[i] = specials[rng.Intn(len(specials))]
			if rng.Intn(4) == 0 {
				vals[i] = rng.Float64() * 100
			}
		}
		sum := buildPriceCompareSummary(make([]SiteModelPriceCompareRow, n), vals)
		if _, err := json.Marshal(sum); err != nil {
			t.Fatalf("summary json.Marshal failed: %v (vals=%v)", err, vals)
		}
		for _, p := range []*float64{sum.MinOutputUSD, sum.MedianOutputUSD, sum.MaxOutputUSD, sum.SpreadRatio} {
			if p != nil && (math.IsNaN(*p) || math.IsInf(*p, 0)) {
				t.Fatalf("summary pointer field non-finite: %v (vals=%v)", *p, vals)
			}
		}
	}

	// routeCandidateScore must never emit NaN score (sort comparator breaks on NaN).
	for _, price := range []float64{math.NaN(), math.Inf(1), 1e308} {
		for _, strategy := range []model.RoutingStrategy{model.RoutingStrategyLowestCost, model.RoutingStrategyReliability, model.RoutingStrategy("balanced")} {
			ep := model.EffectivePrice{
				Source:            model.PriceQuoteSourceManualOverride,
				Unit:              model.PriceUnitPerMillionTokens,
				Input:             price,
				Output:            price,
				ExchangeRateToUSD: 10,
				Convertible:       true,
			}
			cand := model.RouteCandidate{ID: 1, Status: model.RouteCandidateActive}
			score, ok := routeCandidateScore(context.Background(), strategy, cand, routeCandidatePerformance{SuccessCount: 10, SuccessDurationMS: 1000}, 10, &ep)
			if ok && (math.IsNaN(score) || math.IsInf(score, 0)) {
				t.Fatalf("routeCandidateScore non-finite score %v for strategy %s price %v", score, strategy, price)
			}
		}
	}
}

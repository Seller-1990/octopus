package relay

import (
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
)

func TestAttemptUsageSnapshotAndPriceZ2Guardrail(t *testing.T) {
	known := false
	for _, src := range []model.PriceQuoteSource{model.PriceQuoteSourceUnknown, "global", ""} {
		ep := &model.EffectivePrice{
			QuoteID:              42,
			Source:               src,
			Unit:                 model.PriceUnitPerMillionTokens,
			Currency:             "USD",
			Input:                1.5,
			Output:               2.5,
			GroupMultiplier:      0.8,
			GroupMultiplierKnown: known,
			ExchangeRateToUSD:    1.0,
			Convertible:          true,
			MatchReason:          "unit-test",
		}
		m := newImagesRelayMetrics(7, "img-model")
		m.StartTime = time.Now().Add(-50 * time.Millisecond)
		m.FirstToken = m.StartTime.Add(10 * time.Millisecond)
		m.ActualModel = "img-model-actual"
		m.EffectivePrice = ep
		m.PriceOriginalCost = 0.12
		m.Stats.InputToken = 100
		m.Stats.OutputToken = 20
		m.Stats.InputCost = 0.1
		m.Stats.OutputCost = 0.02

		snap := m.AttemptUsageSnapshot()
		if snap == nil {
			t.Fatal("expected non-nil AttemptUsageSnapshot")
		}
		if snap.PriceQuoteID != 42 || snap.PriceSource != src || snap.PriceInput != 1.5 || snap.PriceMultiplier != 0.8 {
			t.Fatalf("snapshot price fields mismatch for source=%q: %+v", src, snap)
		}
		if !snap.FTUTKnown || snap.FTUTMS != 10 {
			t.Fatalf("snapshot FTUT mismatch: %+v", snap)
		}
		rl := &model.RelayLog{}
		applyPriceToRelayLog(rl, ep, m.PriceOriginalCost)
		if rl.PriceGroupMultiplier == nil || *rl.PriceGroupMultiplier != 0.8 {
			t.Fatalf("relayLog PriceGroupMultiplier mismatch for source=%q", src)
		}
		if src == model.PriceQuoteSourceUnknown {
			if rl.PriceGroupMultiplierKnown != nil {
				t.Fatalf("Z2 guard: PriceGroupMultiplierKnown must be nil for unknown source, got %v", *rl.PriceGroupMultiplierKnown)
			}
		} else if rl.PriceGroupMultiplierKnown == nil || *rl.PriceGroupMultiplierKnown != known {
			t.Fatalf("PriceGroupMultiplierKnown must mirror effective price for known source=%q, got %+v", src, rl.PriceGroupMultiplierKnown)
		}
	}
}

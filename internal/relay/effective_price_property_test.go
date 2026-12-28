package relay

import (
	"math"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
)

func TestEffectivePriceCostsNeverReturnsNonFinite(t *testing.T) {
	vals := []float64{0, 1, 1e-6, 1e6, 1e300, 1e308, math.NaN(), math.Inf(1), math.Inf(-1), -5}
	units := []model.PriceUnit{model.PriceUnitPerMillionTokens, model.PriceUnitPerRequest}
	for _, u := range units {
		for _, in := range vals {
			for _, out := range vals {
				for _, rate := range vals {
					for _, conv := range []bool{true, false} {
						ep := &model.EffectivePrice{
							Source:            model.PriceQuoteSourceManualOverride,
							Unit:              u,
							Input:             in,
							Output:            out,
							CacheRead:         in,
							CacheWrite:        in,
							PerRequest:        in,
							ExchangeRateToUSD: rate,
							Convertible:       conv,
						}
						ir, or, iu, ou := effectivePriceCosts(ep, 1000, 10, 20, 500)
						for _, v := range []float64{ir, or, iu, ou} {
							if math.IsNaN(v) || math.IsInf(v, 0) {
								t.Fatalf("non-finite cost output ir=%v or=%v iu=%v ou=%v (unit=%s input=%v output=%v rate=%v)", ir, or, iu, ou, u, in, out, rate)
							}
						}
					}
				}
			}
		}
	}
}

package httputil

import (
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParseRetryAfterPropertyBoundsAndOverflow(t *testing.T) {
	const maxDelay = 15 * time.Minute
	maxSecs := int64(maxDelay / time.Second)
	rng := rand.New(rand.NewSource(20261228))

	check := func(h string) {
		d := ParseRetryAfter(h, time.Unix(1700000000, 0), maxDelay)
		if d < 0 || d > maxDelay {
			t.Fatalf("ParseRetryAfter(%q) = %v out of bounds [0, %v]", h, d, maxDelay)
		}
		trimmed := strings.TrimSpace(h)
		if secs, err := strconv.ParseInt(trimmed, 10, 64); err == nil && secs >= 0 {
			if secs == 0 && d != 0 {
				t.Fatalf("ParseRetryAfter(%q) = %v, want 0", h, d)
			}
			if secs > maxSecs && d != maxDelay {
				t.Fatalf("overflow clamp failed: ParseRetryAfter(%q) = %v, want max %v", h, d, maxDelay)
			}
		}
	}

	edges := []string{
		"9223372036854775807", "9223372036854775806", "106751991167300",
		"9223372036854775806", "9223372036", "-1", "0", "1", "900", "901",
	}
	for _, e := range edges {
		check(e)
	}
	for i := 0; i < 20000; i++ {
		n := 1 + rng.Intn(30)
		var sb strings.Builder
		if rng.Intn(5) == 0 {
			sb.WriteByte('-')
		}
		if rng.Intn(4) == 0 {
			sb.WriteByte(' ')
		}
		for j := 0; j < n; j++ {
			sb.WriteByte(byte('0' + rng.Intn(10)))
		}
		check(sb.String())
	}

	// Monotonicity for non-negative integer seconds.
	prevStr := "0"
	prevD := time.Duration(0)
	for i := 1; i <= 20000; i++ {
		secs := int64(900) + int64(rng.Intn(1<<62))
		curStr := fmt.Sprintf("%d", secs)
		curD := ParseRetryAfter(curStr, time.Unix(0, 0), maxDelay)
		if prevD > curD {
			t.Fatalf("non-monotonic Retry-After: %s -> %v > %s -> %v", prevStr, prevD, curStr, curD)
		}
		prevStr, prevD = curStr, curD
	}
}

func FuzzParseRetryAfterBounds(f *testing.F) {
	for _, s := range []string{"9223372036854775807", "901", "0", "Wed, 21 Oct 2015 07:28:00 GMT"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, h string) {
		const maxDelay = 15 * time.Minute
		d := ParseRetryAfter(h, time.Unix(1700000000, 0), maxDelay)
		if d < 0 || d > maxDelay {
			t.Fatalf("out of bounds: %v for %q", d, h)
		}
	})
}

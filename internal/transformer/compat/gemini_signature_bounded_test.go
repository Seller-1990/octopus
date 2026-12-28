package compat

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestGeminiThoughtSignatureCacheBoundedCapacity(t *testing.T) {
	geminiThoughtSignatureCache.Clear()
	t.Cleanup(geminiThoughtSignatureCache.Clear)

	const hardMax = 100000

	// Sanity: recent entries restore by exact tool name and by empty-name fallback.
	SaveGeminiThoughtSignature("call-sanity", "lookup", "sig-sanity")
	if got := RestoreGeminiThoughtSignature("call-sanity", "lookup"); got != "sig-sanity" {
		t.Fatalf("sanity restore by tool name = %q, want %q", got, "sig-sanity")
	}
	if got := RestoreGeminiThoughtSignature("call-sanity", ""); got != "sig-sanity" {
		t.Fatalf("sanity restore by fallback key = %q, want %q", got, "sig-sanity")
	}

	// Save far more distinct external toolCallIDs than the cache budget.
	// Each Save writes two keys (with toolName and with "").
	for i := 0; i < hardMax*2; i++ {
		id := fmt.Sprintf("call-flood-%d", i)
		SaveGeminiThoughtSignature(id, "fn", fmt.Sprintf("sig-%d", i))
	}

	size := geminiThoughtSignatureCache.Len()
	if size > hardMax {
		t.Fatalf("geminiThoughtSignatureCache size = %d exceeds hard bound %d after flooding unique external IDs", size, hardMax)
	}
	if size < hardMax/2 {
		t.Fatalf("cache under-populated (%d entries) — eviction should not discard far more than necessary", size)
	}

	// Most recently written tool calls must still be recoverable.
	for i := hardMax*2 - 200; i < hardMax*2; i++ {
		id := fmt.Sprintf("call-flood-%d", i)
		want := fmt.Sprintf("sig-%d", i)
		if got := RestoreGeminiThoughtSignature(id, "fn"); got != want {
			t.Fatalf("recent signature %s not restored: got %q want %q", id, got, want)
		}
	}

	// Expired entries are still rejected and removed on read.
	expKey := geminiThoughtSignatureKey("call-expired-probe", "")
	geminiThoughtSignatureCache.Set(expKey, geminiThoughtSignatureEntry{
		signature: "stale",
		expiresAt: time.Now().Add(-time.Second),
	})
	if got := RestoreGeminiThoughtSignature("call-expired-probe", ""); got != "" {
		t.Fatalf("expired signature should return empty string, got %q", got)
	}
	if _, exists := geminiThoughtSignatureCache.Get(expKey); exists {
		t.Fatal("expired fallback entry should be deleted on restore")
	}
}

func TestGeminiThoughtSignatureCacheWhitespaceAndTrimProperty(t *testing.T) {
	geminiThoughtSignatureCache.Clear()
	t.Cleanup(geminiThoughtSignatureCache.Clear)

	// Property: padded IDs/names/signatures trim identically, and interleaving new saves
	// never pushes cache above bound or breaks recent lookups.
	for i := 0; i < 60000; i++ {
		rawID := "  call-p-" + strings.Repeat("x", i%5) + fmt.Sprintf("%d  ", i)
		trimID := strings.TrimSpace(rawID)
		SaveGeminiThoughtSignature(rawID, "  lookup  ", fmt.Sprintf("  s%d  ", i))
		if i%10 == 0 {
			if got := RestoreGeminiThoughtSignature(trimID, "lookup"); got != fmt.Sprintf("s%d", i) {
				t.Fatalf("trimmed restore mismatch at i=%d: got %q", i, got)
			}
		}
		if i%5000 == 0 {
			if size := geminiThoughtSignatureCache.Len(); size > 100000 {
				t.Fatalf("cache Len() = %d exceeded bound 100000 at step %d", size, i)
			}
		}
	}
}

package modelvendor

import (
	"strings"
	"sync"
	"time"
)

const (
	detectCacheTTL     = 10 * time.Minute
	detectCacheMaxSize = 4096
)

type detectCacheEntry struct {
	vendor    string
	expiresAt time.Time
}

var (
	detectCacheMu    sync.RWMutex
	detectCache      = make(map[string]detectCacheEntry)
	detectCacheOrder = make([]string, 0, detectCacheMaxSize)
)

// resetDetectCache 仅用于测试重置缓存。
func resetDetectCache() {
	detectCacheMu.Lock()
	defer detectCacheMu.Unlock()
	detectCache = make(map[string]detectCacheEntry)
	detectCacheOrder = detectCacheOrder[:0]
}

func detectCacheGet(key string) (string, bool) {
	now := time.Now()
	detectCacheMu.RLock()
	entry, ok := detectCache[key]
	detectCacheMu.RUnlock()
	if ok && now.Before(entry.expiresAt) {
		return entry.vendor, true
	}
	return "", false
}

func detectCacheSet(key, vendor string) {
	now := time.Now()
	expiresAt := now.Add(detectCacheTTL)
	detectCacheMu.Lock()
	defer detectCacheMu.Unlock()
	if _, exists := detectCache[key]; !exists {
		detectCacheOrder = append(detectCacheOrder, key)
	}
	detectCache[key] = detectCacheEntry{vendor: vendor, expiresAt: expiresAt}
	for len(detectCacheOrder) > 0 {
		oldest := detectCacheOrder[0]
		entry, ok := detectCache[oldest]
		if ok && entry.expiresAt.After(now) {
			break
		}
		detectCacheOrder = detectCacheOrder[1:]
		delete(detectCache, oldest)
	}
	for len(detectCacheOrder) > detectCacheMaxSize {
		oldest := detectCacheOrder[0]
		detectCacheOrder = detectCacheOrder[1:]
		delete(detectCache, oldest)
	}
}

// Detect 推断模型名所属的厂商 ID，无法判定时返回空串。
func Detect(name string) string {
	normalized := strings.ToLower(strings.TrimSpace(name))
	if normalized == "" {
		return ""
	}
	if vendor, ok := detectCacheGet(normalized); ok {
		return vendor
	}
	vendor := detectVendor(normalized)
	detectCacheSet(normalized, vendor)
	return vendor
}

func detectVendor(normalized string) string {

	segments := strings.Split(normalized, "/")
	base := strings.TrimSpace(segments[len(segments)-1])
	for _, segment := range segments[:len(segments)-1] {
		if vendor, ok := prefixAliases[strings.TrimSpace(segment)]; ok {
			return vendor
		}
	}

	if vendor := matchNamePattern(base); vendor != "" {
		return vendor
	}

	if vendor, ok := lookupIndex(normalized); ok {
		return vendor
	}
	if vendor, ok := lookupIndex(base); ok {
		return vendor
	}
	return ""
}

func matchNamePattern(name string) string {
	if name == "" {
		return ""
	}
	for _, pattern := range namePatterns {
		for _, token := range pattern.tokens {
			if matchToken(name, token) {
				return pattern.vendor
			}
		}
	}
	return ""
}

// matchToken 判断模型名是否以该 token 开头。短 token 额外要求后续字符不是字母，
// 否则 "yi" 之类的两字母前缀会误伤大量无关模型。
func matchToken(name, token string) bool {
	if !strings.HasPrefix(name, token) {
		return false
	}
	rest := name[len(token):]
	if rest == "" || len(token) > shortTokenMaxLen {
		return true
	}
	next := rest[0]
	return next < 'a' || next > 'z'
}

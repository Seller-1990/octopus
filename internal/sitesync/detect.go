package sitesync

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/model"
)

var urlPlatformHints = []struct {
	pattern          string
	platform         model.SitePlatform
	defaultRouteType model.SiteModelRouteType
}{
	{"api.openai.com", model.SitePlatformAPI, model.SiteModelRouteTypeOpenAIChat},
	{"api.anthropic.com", model.SitePlatformAPI, model.SiteModelRouteTypeAnthropic},
	{"anthropic.com/v1", model.SitePlatformAPI, model.SiteModelRouteTypeAnthropic},
	{"generativelanguage.googleapis.com", model.SitePlatformAPI, model.SiteModelRouteTypeGemini},
	{"googleapis.com/v1beta/openai", model.SitePlatformAPI, model.SiteModelRouteTypeGemini},
}

var titlePlatformHints = []struct {
	keyword  string
	platform model.SitePlatform
}{
	{"anyrouter", model.SitePlatformAnyRouter},
	{"done hub", model.SitePlatformDoneHub},
	{"donehub", model.SitePlatformDoneHub},
	{"one hub", model.SitePlatformOneHub},
	{"onehub", model.SitePlatformOneHub},
	{"sub2api", model.SitePlatformSub2API},
	{"new api", model.SitePlatformNewAPI},
	{"newapi", model.SitePlatformNewAPI},
	{"one api", model.SitePlatformOneAPI},
	{"oneapi", model.SitePlatformOneAPI},
}

func DetectPlatform(ctx context.Context, rawURL string) (model.SitePlatform, model.SiteModelRouteType, error) {
	platform, routeType, _, err := DetectPlatformInfo(ctx, rawURL)
	return platform, routeType, err
}

// DetectPlatformInfo behaves like DetectPlatform and also returns the resolved site
// root URL (with trailing /v1, /api/v1 or /models API suffixes stripped when verified).
func DetectPlatformInfo(ctx context.Context, rawURL string) (model.SitePlatform, model.SiteModelRouteType, string, error) {
	normalizedURL := strings.TrimRight(strings.TrimSpace(rawURL), "/")
	if normalizedURL == "" {
		return "", "", "", fmt.Errorf("url is empty")
	}
	loweredURL := strings.ToLower(normalizedURL)

	for _, hint := range urlPlatformHints {
		if strings.Contains(loweredURL, hint.pattern) {
			return hint.platform, hint.defaultRouteType, normalizedURL, nil
		}
	}

	candidates := detectBaseURLCandidates(normalizedURL)
	for _, base := range candidates {
		platform, err := detectByPageTitle(ctx, base)
		if err == nil && platform != "" {
			return platform, "", base, nil
		}
	}

	// Sub2API does not mount New API's /api/status and custom-branded deployments may
	// rewrite <title>. Probe its JWT middleware 401 envelope before generic status fallback.
	for _, base := range candidates {
		if detectBySub2APIEndpoint(ctx, base) {
			return model.SitePlatformSub2API, "", base, nil
		}
	}

	for _, base := range candidates {
		platform, err := detectByStatusEndpoint(ctx, base)
		if err == nil && platform != "" {
			return platform, "", base, nil
		}
	}

	return "", "", "", fmt.Errorf("could not detect platform for %s", normalizedURL)
}

func detectBaseURLCandidates(normalizedURL string) []string {
	root := normalizedURL
	for i := 0; i < 4; i++ {
		lower := strings.ToLower(root)
		matched := false
		for _, suffix := range []string{"/api/v1", "/v1", "/models", "/v1beta"} {
			if strings.HasSuffix(lower, suffix) {
				candidate := strings.TrimRight(root[:len(root)-len(suffix)], "/")
				if candidate != "" {
					root = candidate
					matched = true
					break
				}
			}
		}
		if !matched {
			break
		}
	}
	if root != normalizedURL {
		return []string{root, normalizedURL}
	}
	return []string{normalizedURL}
}

func detectBySub2APIEndpoint(ctx context.Context, baseURL string) bool {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()

	client := &http.Client{Timeout: 6 * time.Second}
	for _, path := range []string{"/api/v1/auth/me", "/v1/models"} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+path, nil)
		if err != nil {
			return false
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; Octopus/1.0)")
		req.Header.Set("Accept", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			if resp != nil {
				_ = resp.Body.Close()
			}
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		_ = resp.Body.Close()
		if readErr != nil || resp.StatusCode != http.StatusUnauthorized {
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil || payload == nil {
			continue
		}
		if isSub2APIUnauthorizedEnvelope(payload) {
			return true
		}
	}
	return false
}

func isSub2APIUnauthorizedEnvelope(payload map[string]any) bool {
	if _, hasNestedError := payload["error"].(map[string]any); hasNestedError {
		return false
	}
	codeStr, isStrCode := payload["code"].(string)
	msg, _ := payload["message"].(string)
	lowerMsg := strings.ToLower(strings.TrimSpace(msg))
	if isStrCode {
		switch strings.ToUpper(strings.TrimSpace(codeStr)) {
		case "UNAUTHORIZED", "INVALID_AUTH_HEADER", "EMPTY_TOKEN", "API_KEY_REQUIRED":
			return true
		}
	}
	return strings.Contains(lowerMsg, "authorization header is required") ||
		(isStrCode && strings.Contains(lowerMsg, "api key is required"))
}

func detectByPageTitle(ctx context.Context, baseURL string) (model.SitePlatform, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; Octopus/1.0)")
	req.Header.Set("Accept", "text/html, */*")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		if resp != nil {
			_ = resp.Body.Close()
		}
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return "", err
	}

	return matchTitlePlatform(string(body)), nil
}

func detectByStatusEndpoint(ctx context.Context, baseURL string) (model.SitePlatform, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	statusURL := strings.TrimRight(baseURL, "/") + "/api/status"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, statusURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		if resp != nil {
			_ = resp.Body.Close()
		}
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusOK {
		body, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		if err == nil {
			lowered := strings.ToLower(string(body))
			for _, hint := range titlePlatformHints {
				if strings.Contains(lowered, hint.keyword) {
					return hint.platform, nil
				}
			}
			// If /api/status returns valid JSON, it's likely a management platform
			if strings.Contains(lowered, "\"success\"") || strings.Contains(lowered, "\"data\"") {
				return model.SitePlatformNewAPI, nil
			}
		}
	}

	return "", nil
}

func matchTitlePlatform(html string) model.SitePlatform {
	lowered := strings.ToLower(html)

	titleStart := strings.Index(lowered, "<title")
	if titleStart < 0 {
		return ""
	}
	titleContentStart := strings.Index(lowered[titleStart:], ">")
	if titleContentStart < 0 {
		return ""
	}
	titleEnd := strings.Index(lowered[titleStart+titleContentStart:], "</title>")
	if titleEnd < 0 {
		return ""
	}
	title := lowered[titleStart+titleContentStart+1 : titleStart+titleContentStart+titleEnd]

	for _, hint := range titlePlatformHints {
		if strings.Contains(title, hint.keyword) {
			return hint.platform
		}
	}

	// Also check full body for script/meta hints
	for _, hint := range titlePlatformHints {
		if strings.Contains(lowered, hint.keyword) {
			return hint.platform
		}
	}

	return ""
}

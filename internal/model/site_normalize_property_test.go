package model

import (
	"strings"
	"testing"
)

func TestSiteNormalizeBaseURLIdempotent(t *testing.T) {
	chains := []string{
		"https://s2.example.com",
		"https://s2.example.com/v1",
		"https://s2.example.com/api/v1",
		"https://s2.example.com/deploy/sub/v1",
		"https://s2.example.com/v1/v1/v1/v1",
		"https://s2.example.com/v1/v1/v1/v1/v1",         // 5 层：曾受 for i<4 上限影响不幂等
		"https://s2.example.com/api/v1/models/v1/v1/v1", // 7 层混合后缀
		"HTTPS://S2.Example.COM///v1/v1/v1/v1/v1/v1/",
	}
	platforms := []SitePlatform{SitePlatformSub2API, SitePlatformAPI, "openai"}
	for _, plat := range platforms {
		for _, u := range chains {
			s := &Site{Platform: plat, BaseURL: u}
			s.Normalize()
			onceURL, oncePlat := s.BaseURL, s.Platform
			s.Normalize()
			if s.BaseURL != onceURL || s.Platform != oncePlat {
				t.Errorf("Normalize not idempotent for platform=%q input=%q: once=(%q,%q) twice=(%q,%q)",
					plat, u, onceURL, oncePlat, s.BaseURL, s.Platform)
			}
		}
	}
	for _, ext := range []string{"https://x/y /", "0 /", "https://x/y / / ", "  https://x/y  "} {
		e := ext
		s := &Site{BaseURL: "https://a", ExternalCheckinURL: &e}
		s.Normalize()
		once := *s.ExternalCheckinURL
		s.Normalize()
		if s.ExternalCheckinURL == nil || *s.ExternalCheckinURL != once {
			t.Errorf("ExternalCheckinURL Normalize not idempotent: input=%q once=%q twice=%+v", ext, once, s.ExternalCheckinURL)
		}
	}
}

func FuzzSiteNormalizeBaseURLIdempotent(f *testing.F) {
	seeds := []struct {
		raw string
		p   uint8
	}{
		{"https://s2.example.com", 0},
		{"https://s2.example.com/v1/v1/v1/v1/v1/v1/v1", 0}, // 7 层后缀种子（基线运行时红灯）
		{"https://s2.example.com/api/v1/models/v1/models/api/v1", 0},
		{"a://.000000.000000000/v1/model /v1", 0}, // fuzz 发现的内嵌空格反例种子
		{"0 /", 0}, // fuzz 发现：TrimSpace 后再 TrimRight("/") 暴露空格的顺序缺陷种子
		{"https://s2.example.com/sub2api/v1/", 0},
		{"not-a-url/v1/v1/v1/v1/v1", 0},
		{"https://user:pw@example.com:8443/deploy/%zz/v1/v1/v1/v1/v1?x=1#frag", 0},
		{"http://localhost:8080/\x00控制/v1/v1/v1/v1/v1", 0},
		{"", 1},
		{"https://legacy.example.com/openai/v1/v1/v1/v1/v1", 2},
	}
	for _, s := range seeds {
		f.Add(s.raw, s.p)
	}
	f.Fuzz(func(t *testing.T, raw string, code uint8) {
		plat := SitePlatformSub2API
		switch code % 3 {
		case 1:
			plat = SitePlatformAPI
		case 2:
			plat = "openai"
		}
		ext := raw
		s := &Site{Platform: plat, BaseURL: raw, ExternalCheckinURL: &ext}
		s.Normalize()
		onceURL, oncePlat := s.BaseURL, s.Platform
		onceHasExt := s.ExternalCheckinURL != nil
		onceExt := ""
		if onceHasExt {
			onceExt = *s.ExternalCheckinURL
		}
		s.Normalize()
		if s.BaseURL != onceURL {
			t.Fatalf("BaseURL Normalize not idempotent: once=%q twice=%q (input=%q)", onceURL, s.BaseURL, raw)
		}
		if s.Platform != oncePlat {
			t.Fatalf("Platform Normalize not idempotent: once=%q twice=%q", oncePlat, s.Platform)
		}
		if (s.ExternalCheckinURL != nil) != onceHasExt || (onceHasExt && s.ExternalCheckinURL != nil && *s.ExternalCheckinURL != onceExt) {
			t.Fatalf("ExternalCheckinURL Normalize not idempotent: once=%q twice=%+v (input=%q)", onceExt, s.ExternalCheckinURL, raw)
		}
	})
}

func FuzzSub2APIBaseURLIdempotentDirect(f *testing.F) {
	f.Add("https://s2.example.com" + strings.Repeat("/v1", 6))
	f.Add("https://s2.example.com/deploy/api/v1")
	f.Add("https://s2.example.com/api/v1/v1/v1/v1/v1")
	f.Add("a://.000000.000000000/v1/model /v1")
	f.Add("0 /")
	f.Add("https://x/y /v1 / /")
	f.Fuzz(func(t *testing.T, raw string) {
		once := normalizeSub2APIBaseURL(strings.TrimRight(strings.TrimSpace(raw), "/"))
		twice := normalizeSub2APIBaseURL(once)
		if once != twice {
			t.Fatalf("normalizeSub2APIBaseURL not idempotent: once=%q twice=%q (input=%q)", once, twice, raw)
		}
	})
}

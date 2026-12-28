package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestDetectSitePlatformReturnsNormalizedBaseURL(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><title>Sub2API - AI API Gateway</title></head><body></body></html>`))
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":404,"message":"Not Found"}`))
		}
	}))
	defer upstream.Close()

	body, _ := json.Marshal(map[string]any{"url": upstream.URL + "/v1"})
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/site/detect", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")

	detectSitePlatform(c)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Code int `json:"code"`
		Data struct {
			Platform string `json:"platform"`
			BaseURL  string `json:"base_url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if envelope.Data.Platform != "sub2api" {
		t.Fatalf("expected platform sub2api, got %q", envelope.Data.Platform)
	}
	if envelope.Data.BaseURL != upstream.URL {
		t.Fatalf("expected normalized base_url %q, got %q", upstream.URL, envelope.Data.BaseURL)
	}
}

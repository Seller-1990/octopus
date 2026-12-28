package handlers

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/gin-gonic/gin"
)

func TestValidateDBExportOptions(t *testing.T) {
	tests := []struct {
		name         string
		format       string
		includeLogs  bool
		includeStats bool
		wantErr      bool
	}{
		{name: "plain JSON", format: "json"},
		{name: "plain ZIP", format: "zip"},
		{name: "ZIP with logs", format: "zip", includeLogs: true},
		{name: "ZIP with stats", format: "zip", includeStats: true},
		{name: "JSON with logs", format: "json", includeLogs: true, wantErr: true},
		{name: "JSON with stats", format: "json", includeStats: true, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateDBExportOptions(tt.format, tt.includeLogs, tt.includeStats)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateDBExportOptions(%q, %t, %t) error = %v, wantErr %t", tt.format, tt.includeLogs, tt.includeStats, err, tt.wantErr)
			}
		})
	}
}

func TestExportDBDefaultsToZipAndKeepsExplicitJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)
	if dbpkg.GetDB() != nil {
		_ = dbpkg.Close()
	}
	if err := dbpkg.InitDB("sqlite", t.TempDir()+"/export-default.db", false); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = dbpkg.Close() })

	t.Run("omitted format returns zip even with stats", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/setting/export?include_stats=true", nil)
		exportDB(c)
		if rec.Code != http.StatusOK {
			t.Fatalf("default export status = %d, want 200, body=%s", rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/zip" {
			t.Fatalf("Content-Type = %q, want application/zip", ct)
		}
		if !bytes.HasPrefix(rec.Body.Bytes(), []byte("PK")) {
			t.Fatalf("response body is not a zip archive (len=%d)", rec.Body.Len())
		}
	})

	t.Run("explicit plain json remains available", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/setting/export?format=json&include_stats=false", nil)
		exportDB(c)
		if rec.Code != http.StatusOK {
			t.Fatalf("explicit json export status = %d, want 200, body=%s", rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
			t.Fatalf("Content-Type = %q, want application/json", ct)
		}
	})
}

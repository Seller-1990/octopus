package migrate

import (
	"strings"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestMigrateCatalogLowerIndexesUsesExpressionIndexes(t *testing.T) {
	conn, err := gorm.Open(sqlite.Open("file::memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := conn.AutoMigrate(
		&model.Group{},
		&model.GroupItem{},
		&model.RouteCandidate{},
		&model.SiteModelPriceQuote{},
	); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}
	if err := migrateCatalogLowerIndexes(conn); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	if err := migrateCatalogLowerIndexes(conn); err != nil {
		t.Fatalf("migration not idempotent: %v", err)
	}

	cases := []struct {
		name  string
		index string
		sql   string
		args  []any
		table string
	}{
		{
			name:  "groups lower name",
			table: "groups",
			index: "idx_groups_name_lower",
			sql:   "SELECT * FROM groups WHERE LOWER(name) = ?",
			args:  []any{"gpt-4"},
		},
		{
			name:  "group_items lower model name",
			table: "group_items",
			index: "idx_group_items_model_lower",
			sql:   "SELECT * FROM group_items WHERE LOWER(model_name) = ?",
			args:  []any{"gpt-4"},
		},
		{
			name:  "route_candidates lower upstream name",
			table: "route_candidates",
			index: "idx_route_candidates_upstream_lower",
			sql:   "SELECT * FROM route_candidates WHERE LOWER(upstream_model_name) = ?",
			args:  []any{"gpt-4"},
		},
		{
			name:  "route_candidates canonical plus lower upstream",
			table: "route_candidates",
			index: "idx_route_candidates_upstream_lower",
			sql:   "SELECT * FROM route_candidates WHERE canonical_model_id = ? AND LOWER(upstream_model_name) = ?",
			args:  []any{1, "gpt-4"},
		},
		{
			name:  "price quotes lower model name",
			table: "site_model_price_quotes",
			index: "idx_site_model_price_quotes_model_lower",
			sql:   "SELECT * FROM site_model_price_quotes WHERE LOWER(model_name) = ?",
			args:  []any{"gpt-4"},
		},
		{
			name:  "price quotes lower model name IN",
			table: "site_model_price_quotes",
			index: "idx_site_model_price_quotes_model_lower",
			sql:   "SELECT * FROM site_model_price_quotes WHERE LOWER(model_name) IN (?, ?)",
			args:  []any{"gpt-4", "claude-3"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var plans []struct {
				Detail string `gorm:"column:detail"`
			}
			if err := conn.Raw("EXPLAIN QUERY PLAN "+tc.sql, tc.args...).Scan(&plans).Error; err != nil {
				t.Fatalf("explain: %v", err)
			}
			want := "USING INDEX " + tc.index
			found := false
			for _, plan := range plans {
				t.Logf("EXPLAIN QUERY PLAN %s => %s", tc.sql, plan.Detail)
				if strings.Contains(plan.Detail, "SEARCH "+tc.table) &&
					strings.Contains(plan.Detail, want) &&
					!strings.Contains(plan.Detail, "SCAN ") {
					found = true
				}
			}
			if !found {
				t.Fatalf("expected %q in plans %+v", want, plans)
			}
		})
	}
}

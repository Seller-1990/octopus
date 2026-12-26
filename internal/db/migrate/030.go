package migrate

import (
	"fmt"

	"gorm.io/gorm"
)

// PR-07b：热路径 LOWER(model_name) / LOWER(upstream_model_name) / LOWER(name) 表达式索引。
//
// catalog 同步、provision 与价格关联均按归一化小写名查找，而列值保留渠道原始拼写；
// 普通列索引无法服务 LOWER(col) 谓词，导致每次探测都全表 SCAN。
// 索引表达式与查询谓词精确一致，SQLite/PostgreSQL 可直接命中。
// 以纯 LOWER(col) 作为前导列，可同时覆盖带前导等值列的查询（SQLite 会再用
// 临时 B 树或额外过滤，但仍从表达式索引 SEARCH 起步）。
var catalogLowerIndexes = []struct {
	table string
	name  string
	expr  string
}{
	{"groups", "idx_groups_name_lower", "LOWER(name)"},
	{"group_items", "idx_group_items_model_lower", "LOWER(model_name)"},
	{"route_candidates", "idx_route_candidates_upstream_lower", "LOWER(upstream_model_name)"},
	{"site_model_price_quotes", "idx_site_model_price_quotes_model_lower", "LOWER(model_name)"},
}

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 2026122601, // 必须 > 2026092501（029.go）
		Up:      migrateCatalogLowerIndexes,
	})
}

func migrateCatalogLowerIndexes(conn *gorm.DB) error {
	if conn == nil {
		return fmt.Errorf("db is nil")
	}
	if conn.Name() != "sqlite" && conn.Name() != "postgres" {
		return nil
	}
	for _, index := range catalogLowerIndexes {
		if !conn.Migrator().HasTable(index.table) {
			continue
		}
		stmt := "CREATE INDEX IF NOT EXISTS " + index.name +
			" ON " + index.table + "(" + index.expr + ")"
		if err := conn.Exec(stmt).Error; err != nil {
			return fmt.Errorf("create %s: %w", index.name, err)
		}
	}
	return nil
}

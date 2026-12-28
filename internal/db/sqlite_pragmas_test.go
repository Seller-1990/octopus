package db

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestInitSQLiteMemoryPragmasOnAllPooledConnections(t *testing.T) {
	g, err := initSQLite(filepath.Join(t.TempDir(), "pragma.db"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("initSQLite: %v", err)
	}
	sqlDB, err := g.DB()
	if err != nil {
		t.Fatalf("g.DB: %v", err)
	}
	defer func() { _ = sqlDB.Close() }()
	sqlDB.SetMaxOpenConns(4)
	sqlDB.SetMaxIdleConns(4)

	if err := g.Exec("CREATE TABLE pragma_probe (id INTEGER PRIMARY KEY, v TEXT)").Error; err != nil {
		t.Fatalf("create probe table: %v", err)
	}
	for i := 0; i < 500; i++ {
		if err := g.Exec("INSERT INTO pragma_probe (id, v) VALUES (?, ?)", i, fmt.Sprintf("val-%d", i)).Error; err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
	}

	// Pin 4 concurrent physical connections via sql.Conn (no write tx to avoid _txlock=immediate lock).
	ctx := context.Background()
	cList := []*sql.Conn{}
	for i := 0; i < 4; i++ {
		c, err := sqlDB.Conn(ctx)
		if err != nil {
			t.Fatalf("sqlDB.Conn %d: %v", i, err)
		}
		cList = append(cList, c)
	}
	defer func() {
		for _, c := range cList {
			_ = c.Close()
		}
	}()

	for i, c := range cList {
		var cacheSize, mmapSize, tempStore int64
		var journalMode string
		if err := c.QueryRowContext(ctx, "PRAGMA cache_size").Scan(&cacheSize); err != nil {
			t.Fatalf("conn %d cache_size: %v", i, err)
		}
		if err := c.QueryRowContext(ctx, "PRAGMA mmap_size").Scan(&mmapSize); err != nil {
			t.Fatalf("conn %d mmap_size: %v", i, err)
		}
		if err := c.QueryRowContext(ctx, "PRAGMA temp_store").Scan(&tempStore); err != nil {
			t.Fatalf("conn %d temp_store: %v", i, err)
		}
		if err := c.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
			t.Fatalf("conn %d journal_mode: %v", i, err)
		}
		if cacheSize != -4096 {
			t.Errorf("conn %d PRAGMA cache_size = %d, want -4096 (4 MiB per connection)", i, cacheSize)
		}
		if mmapSize != 268435456 {
			t.Errorf("conn %d PRAGMA mmap_size = %d, want 268435456 (256 MiB preserved; smaller mmap degraded wide scans)", i, mmapSize)
		}
		if tempStore != 2 {
			t.Errorf("conn %d PRAGMA temp_store = %d, want 2 (MEMORY)", i, tempStore)
		}
		if journalMode != "wal" {
			t.Errorf("conn %d PRAGMA journal_mode = %s, want wal", i, journalMode)
		}
	}
}

func BenchmarkSQLitePragmaWorkload(b *testing.B) {
	g, err := initSQLite(b.TempDir()+"/bench.db", &gorm.Config{Logger: logger.Discard})
	if err != nil {
		b.Fatal(err)
	}
	sqlDB, err := g.DB()
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = sqlDB.Close() }()
	sqlDB.SetMaxOpenConns(4)

	g.Exec("CREATE TABLE bench_items (id INTEGER PRIMARY KEY, grp INTEGER, name TEXT, payload TEXT)")
	g.Exec("CREATE INDEX idx_bench_grp ON bench_items(grp)")
	g.Exec("BEGIN")
	for i := 1; i <= 50000; i++ {
		g.Exec("INSERT INTO bench_items (id, grp, name, payload) VALUES (?, ?, ?, ?)", i, i%2000, fmt.Sprintf("model-%d", i%5000), "payload-data")
	}
	g.Exec("COMMIT")

	b.Run("point_lookup", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			var grp int
			if err := g.Raw("SELECT grp FROM bench_items WHERE id = ?", (i*7919)%50000+1).Scan(&grp).Error; err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("indexed_range", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			var ids []int
			if err := g.Raw("SELECT id FROM bench_items WHERE grp = ? ORDER BY id LIMIT 25", i%2000).Scan(&ids).Error; err != nil {
				b.Fatal(err)
			}
		}
	})
}

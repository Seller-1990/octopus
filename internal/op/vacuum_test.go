package op

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	dbpkg "github.com/bestruirui/octopus/internal/db"
)

func setupVacuumTestDB(t *testing.T) string {
	t.Helper()
	if dbpkg.GetDB() != nil {
		_ = dbpkg.Close()
	}
	dbPath := filepath.Join(t.TempDir(), "octopus-vacuum-test.db")
	if err := dbpkg.InitDB("sqlite", dbPath, false); err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}
	t.Cleanup(func() {
		LockMaintenance()
		defer UnlockMaintenance()
		_ = dbpkg.Close()
	})

	sqlDB, err := dbpkg.GetDB().DB()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	return dbPath
}

func prepareVacuumFreeList(t *testing.T, rows, deleteCount int) (string, int) {
	t.Helper()
	dbPath := setupVacuumTestDB(t)
	sqlDB, err := dbpkg.GetDB().DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(2)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	var originalTempStore int
	if err := sqlDB.QueryRowContext(ctx, "PRAGMA temp_store").Scan(&originalTempStore); err != nil {
		t.Fatal(err)
	}

	// 构造超过阈值的库与 WAL：64MB 以上且 freelist > 25%。
	if _, err := sqlDB.ExecContext(ctx, "CREATE TABLE vacuum_payload (id INTEGER PRIMARY KEY, blob BLOB)"); err != nil {
		t.Fatal(err)
	}
	chunk := make([]byte, 512<<10)
	for range rows {
		if _, err := sqlDB.ExecContext(ctx, "INSERT INTO vacuum_payload (blob) VALUES (?)", chunk); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sqlDB.ExecContext(ctx, "DELETE FROM vacuum_payload WHERE id <= ?", deleteCount); err != nil {
		t.Fatal(err)
	}
	return dbPath, originalTempStore
}

func TestDBVacuumIfNeededCheckpointBusyAndTempStoreRestore(t *testing.T) {
	// 用与生产同一 SQLite 驱动建立独立库，构造超过 VACUUM 阈值的 freelist 与 WAL。
	dbPath := filepath.Join(t.TempDir(), "octopus-checkpoint-busy.db")
	dsn := dbPath + "?_txlock=immediate&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=temp_store(MEMORY)"
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sqlDB.Close() }()
	sqlDB.SetMaxOpenConns(4)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	if _, err := sqlDB.ExecContext(ctx, "CREATE TABLE vacuum_payload (id INTEGER PRIMARY KEY, blob BLOB)"); err != nil {
		t.Fatal(err)
	}
	chunk := make([]byte, 512<<10)
	for range 68 {
		if _, err := sqlDB.ExecContext(ctx, "INSERT INTO vacuum_payload (blob) VALUES (?)", chunk); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sqlDB.ExecContext(ctx, "DELETE FROM vacuum_payload WHERE id <= 60"); err != nil {
		t.Fatal(err)
	}

	writer, err := sqlDB.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Close() }()
	var originalTempStore int
	if err := writer.QueryRowContext(ctx, "PRAGMA temp_store").Scan(&originalTempStore); err != nil {
		t.Fatal(err)
	}
	reader, err := sqlDB.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	tx, err := reader.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM vacuum_payload").Scan(&count); err != nil {
		t.Fatal(err)
	}

	walPath := dbPath + "-wal"
	walBefore, err := os.Stat(walPath)
	if err != nil {
		t.Fatal(err)
	}
	var busy, logFrame, checkpointed int
	checkpoint := func() error {
		rows, err := writer.QueryContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		if !rows.Next() {
			if err := rows.Err(); err != nil {
				return err
			}
			return fmt.Errorf("checkpoint returned no result")
		}
		return rows.Scan(&busy, &logFrame, &checkpointed)
	}
	if err := checkpoint(); err != nil {
		t.Fatal(err)
	}
	if busy != 1 {
		t.Fatalf("expected busy=1 while reader transaction holds old WAL frames, got %d", busy)
	}
	walDuring, err := os.Stat(walPath)
	if err != nil {
		t.Fatal(err)
	}
	if walDuring.Size() == 0 || walDuring.Size() < walBefore.Size() {
		t.Fatalf("WAL must not be truncated while reader holds a transaction: before=%d after=%d", walBefore.Size(), walDuring.Size())
	}
	if IsMaintenanceRunning() {
		t.Fatal("maintenance lock leaked after busy checkpoint")
	}

	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if err := checkpoint(); err != nil {
		t.Fatal(err)
	}
	if busy != 0 {
		t.Fatalf("expected busy=0 after reader released, got %d", busy)
	}
	walAfter, err := os.Stat(walPath)
	if err != nil {
		t.Fatal(err)
	}
	if walAfter.Size() != 0 {
		t.Fatalf("WAL should be truncated after successful checkpoint, got %d bytes", walAfter.Size())
	}
	if _, err := writer.ExecContext(ctx, fmt.Sprintf("PRAGMA temp_store=%d", originalTempStore)); err != nil {
		t.Fatal(err)
	}
}

func TestMaintenanceLockMutualExclusion(t *testing.T) {
	if !TryAcquireMaintenance() {
		t.Fatal("maintenance lock should be available")
	}
	defer UnlockMaintenance()
	if !IsMaintenanceRunning() {
		t.Fatal("lock holder should see maintenance running")
	}
	if TryAcquireMaintenance() {
		t.Fatal("maintenance lock allowed concurrent acquisition")
	}
	release := make(chan struct{})
	go func() {
		LockMaintenance()
		close(release)
	}()
	select {
	case <-release:
		t.Fatal("LockMaintenance returned while lock was held")
	case <-time.After(20 * time.Millisecond):
	}
	UnlockMaintenance()
	select {
	case <-release:
	case <-time.After(time.Second):
		t.Fatal("LockMaintenance did not wake after unlock")
	}
}

func TestDBVacuumIfNeededConcurrentCallsSerialize(t *testing.T) {
	prepareVacuumFreeList(t, 68, 60)
	var wait sync.WaitGroup
	wait.Add(4)
	for range 4 {
		go func() {
			defer wait.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if _, err := DBVacuumIfNeeded(ctx); err != nil {
				t.Errorf("concurrent vacuum failed: %v", err)
			}
		}()
	}
	wait.Wait()
	if IsMaintenanceRunning() {
		t.Fatal("maintenance lock leaked after concurrent vacuums")
	}
}

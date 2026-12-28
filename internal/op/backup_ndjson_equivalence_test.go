package op

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

func TestBackupNDJSONPagedExportBehaviorGuardrail(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	resetRelayLogStateForTest()

	// Insert logs with non-contiguous explicit IDs spanning > dbExportLogBatchSize rows so paging + cursor progression is tested.
	db := dbpkg.GetDB().WithContext(ctx)
	if err := db.Exec("DELETE FROM relay_logs").Error; err != nil {
		t.Fatal(err)
	}
	const totalLogs = dbExportLogBatchSize + 57
	rows := make([]model.RelayLog, totalLogs)
	for i := 0; i < totalLogs; i++ {
		// non-contiguous IDs (step 3) to catch off-by-one cursor truncation
		rows[i] = model.RelayLog{ID: int64(5000000 + i*3), Time: int64(1700000000 + i), RequestModelName: fmt.Sprintf("m-%d", i), Success: i%2 == 0}
	}
	for off := 0; off < len(rows); off += 500 {
		end := off + 500
		if end > len(rows) {
			end = len(rows)
		}
		if err := db.Create(rows[off:end]).Error; err != nil {
			t.Fatal(err)
		}
	}

	// UsageRequestFact keyed by relay_log_id with gaps
	reqFacts := make([]model.UsageRequestFact, 0, totalLogs)
	for i := 0; i < totalLogs; i++ {
		reqFacts = append(reqFacts, model.UsageRequestFact{RelayLogID: int64(5000000 + i*3), Time: int64(1700000000 + i), Outcome: model.RequestOutcomeSuccess})
	}
	if err := db.Exec("DELETE FROM usage_request_facts").Error; err != nil {
		t.Fatal(err)
	}
	for off := 0; off < len(reqFacts); off += 500 {
		end := off + 500
		if end > len(reqFacts) {
			end = len(reqFacts)
		}
		if err := db.Create(reqFacts[off:end]).Error; err != nil {
			t.Fatal(err)
		}
	}

	runExport := func(fn func(context.Context, *backupZipExportGuard, *zip.Writer) error) ([]string, error) {
		t.Helper()
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		guard := newBackupZipExportGuard(&buf)
		err := fn(context.Background(), guard, zw)
		if cerr := zw.Close(); cerr != nil && err == nil {
			return nil, cerr
		}
		if err != nil {
			return nil, err
		}
		zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
		if err != nil {
			return nil, err
		}
		if len(zr.File) != 1 {
			return nil, fmt.Errorf("expected 1 zip entry, got %d", len(zr.File))
		}
		return stringsSplitLines(t, readZipFile(t, zr, zr.File[0].Name)), nil
	}

	// 1) relay_logs.ndjson multi-page exact rows
	lines, err := runExport(func(c context.Context, g *backupZipExportGuard, zw *zip.Writer) error {
		return writeZipRelayLogsNDJSON(c, g, zw, db)
	})
	if err != nil {
		t.Fatalf("writeZipRelayLogsNDJSON failed: %v", err)
	}
	if len(lines) != totalLogs {
		t.Fatalf("relay_logs lines = %d, want %d (paging dropped rows)", len(lines), totalLogs)
	}
	firstIDStr := "5000000"
	lastIDStr := fmt.Sprint(int64(5000000 + (totalLogs-1)*3))
	if !containsSubstring(lines[0], firstIDStr) {
		t.Fatalf("first exported relay log line %s does not contain expected first ID %s", lines[0], firstIDStr)
	}
	if !containsSubstring(lines[len(lines)-1], lastIDStr) {
		t.Fatalf("last exported relay log line %s does not contain expected last ID %s", lines[len(lines)-1], lastIDStr)
	}

	// 2) usage_request_facts with sparse relay_log_id cursor
	lines2, err := runExport(func(c context.Context, g *backupZipExportGuard, zw *zip.Writer) error {
		return writeZipUsageRequestFactsNDJSON(c, g, zw, db)
	})
	if err != nil {
		t.Fatalf("writeZipUsageRequestFactsNDJSON failed: %v", err)
	}
	if len(lines2) != totalLogs {
		t.Fatalf("usage_request_facts lines = %d, want %d (sparse cursor dropped rows)", len(lines2), totalLogs)
	}

	// 3) canceled ctx returns context.Canceled and writes nothing
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	guard := newBackupZipExportGuard(&buf)
	errCancel := writeZipUsageRequestFactsNDJSON(cctx, guard, zw, db)
	_ = zw.Close()
	if !errors.Is(errCancel, context.Canceled) {
		t.Fatalf("expected context.Canceled on canceled export, got %v", errCancel)
	}
}

func stringsSplitLines(t *testing.T, s string) []string {
	t.Helper()
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

func containsSubstring(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}

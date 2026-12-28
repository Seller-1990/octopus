package op

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestNormalizeModelIdentityMatchesSQLiteLowerProperty(t *testing.T) {
	gdb, err := gorm.Open(sqlite.Open("file:c1prop?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := gdb.Exec("CREATE TABLE c1_items (id INTEGER PRIMARY KEY, name TEXT)").Error; err != nil {
		t.Fatalf("create table: %v", err)
	}

	alphabet := []rune("abcXYZ019-_./ÄÖÜäöüİıΣσςΩωß東京")
	rng := rand.New(rand.NewSource(12345))
	makeStr := func() string {
		n := 1 + rng.Intn(20)
		runes := make([]rune, n)
		for i := range runes {
			runes[i] = alphabet[rng.Intn(len(alphabet))]
		}
		return string(runes)
	}

	explicit := []string{"Ä", "GPT-4o/İ", "Σ", "Ω-Model", "MODEL-X", "claude-3-5-sonnet"}
	for _, s := range explicit {
		s = strings.TrimSpace(s)
		var sqlLow string
		if err := gdb.Raw("SELECT LOWER(?)", s).Scan(&sqlLow).Error; err != nil {
			t.Fatalf("SELECT LOWER: %v", err)
		}
		if got := NormalizeModelIdentity(s); got != sqlLow {
			t.Fatalf("identity mismatch for %q: Go=%q SQLite LOWER=%q", s, got, sqlLow)
		}
	}

	gdb.Exec("DELETE FROM c1_items")
	for i := 0; i < 3000; i++ {
		s := strings.TrimSpace(makeStr())
		if s == "" {
			continue
		}
		var sqlLow string
		if err := gdb.Raw("SELECT LOWER(?)", s).Scan(&sqlLow).Error; err != nil {
			t.Fatalf("SELECT LOWER(?): %v", err)
		}
		if got := NormalizeModelIdentity(s); got != sqlLow {
			t.Fatalf("identity mismatch for %q: Go=%q SQLite LOWER=%q", s, got, sqlLow)
		}
		if err := gdb.Exec("INSERT INTO c1_items (name) VALUES (?)", s).Error; err != nil {
			t.Fatalf("insert: %v", err)
		}
		var sqlCnt, goCnt int64
		if err := gdb.Raw("SELECT COUNT(*) FROM c1_items WHERE LOWER(name) = LOWER(?)", s).Scan(&sqlCnt).Error; err != nil {
			t.Fatalf("query sqlCnt: %v", err)
		}
		if err := gdb.Raw("SELECT COUNT(*) FROM c1_items WHERE LOWER(name) = ?", NormalizeModelIdentity(s)).Scan(&goCnt).Error; err != nil {
			t.Fatalf("query goCnt: %v", err)
		}
		if goCnt != sqlCnt || goCnt == 0 {
			t.Fatalf("predicate mismatch for %q: Go param matched %d rows, SQL LOWER matched %d rows", fmt.Sprint(s), goCnt, sqlCnt)
		}
	}
}

func FuzzNormalizeModelIdentitySQLiteLower(f *testing.F) {
	for _, s := range []string{"Ä", "GPT-4o/İ", "gpt-4o", "Σ-1"} {
		f.Add(s)
	}
	gdb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		f.Fatalf("open: %v", err)
	}
	f.Fuzz(func(t *testing.T, s string) {
		// NormalizeModelIdentity trims outer whitespace; SQL LOWER does not trim.
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			return
		}
		var sqlLow string
		if err := gdb.Raw("SELECT LOWER(?)", trimmed).Scan(&sqlLow).Error; err != nil {
			t.Fatalf("lower: %v", err)
		}
		if got := NormalizeModelIdentity(trimmed); got != sqlLow {
			t.Fatalf("NormalizeModelIdentity(%q)=%q != SQLite LOWER=%q", trimmed, got, sqlLow)
		}
	})
}

package repo

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"gorm.io/gorm"

	gsqlite "github.com/glebarez/sqlite"
)

// Package K: pruned rows must not leave the SQLite file at its
// high-water mark forever. These tests pin the space accounting
// and both reclaim paths (incremental for new databases, full
// VACUUM for legacy auto_vacuum=NONE ones).

func growAndFreeScratch(t *testing.T, r *Repository, rows int) {
	t.Helper()
	if err := r.db.Exec("CREATE TABLE IF NOT EXISTS k_scratch (id INTEGER PRIMARY KEY, blob TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	blob := strings.Repeat("x", 512)
	for i := 0; i < rows; i++ {
		if err := r.db.Exec("INSERT INTO k_scratch (blob) VALUES (?)", blob).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := r.db.Exec("DELETE FROM k_scratch").Error; err != nil {
		t.Fatal(err)
	}
}

func TestSQLiteReclaimIncremental(t *testing.T) {
	r, err := Open(filepath.Join(t.TempDir(), "k-inc.db"))
	if err != nil {
		t.Fatal(err)
	}
	stats, err := r.SQLiteSpaceStats()
	if err != nil {
		t.Fatal(err)
	}
	if !stats.IsSQLite {
		t.Fatal("stats.IsSQLite = false for a sqlite repository")
	}
	if stats.AutoVacuum != 2 {
		t.Fatalf("new database auto_vacuum = %d, want 2 (INCREMENTAL from the DSN pragma)", stats.AutoVacuum)
	}

	growAndFreeScratch(t, r, 800)
	stats, err = r.SQLiteSpaceStats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.FreelistCount == 0 {
		t.Fatal("freelist = 0 after delete-all; scratch growth did not free pages")
	}
	if err := r.IncrementalVacuumSQLite(stats.FreelistCount); err != nil {
		t.Fatal(err)
	}
	after, err := r.SQLiteSpaceStats()
	if err != nil {
		t.Fatal(err)
	}
	if after.FreelistCount != 0 {
		t.Fatalf("freelist = %d after incremental_vacuum, want 0", after.FreelistCount)
	}
	if after.PageCount >= stats.PageCount {
		t.Fatalf("page_count %d -> %d, want shrink", stats.PageCount, after.PageCount)
	}
	if got := r.DataDirectory(); got == "" {
		t.Fatal("DataDirectory empty for sqlite repository")
	}
}

func TestSQLiteReclaimVacuumLegacyNoneMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k-legacy.db")
	// A legacy database: created without the auto_vacuum pragma,
	// so its mode is NONE and incremental_vacuum cannot help it.
	gdb, err := gorm.Open(gsqlite.Open("file:"+path+"?_pragma=journal_mode(WAL)"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	r := &Repository{db: gdb, dbPath: path}

	stats, err := r.SQLiteSpaceStats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.AutoVacuum != 0 {
		t.Fatalf("legacy database auto_vacuum = %d, want 0 (NONE)", stats.AutoVacuum)
	}
	growAndFreeScratch(t, r, 800)
	stats, err = r.SQLiteSpaceStats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.FreelistCount == 0 {
		t.Fatal("freelist = 0 after delete-all on legacy database")
	}
	if err := r.VacuumSQLite(context.Background()); err != nil {
		t.Fatal(err)
	}
	after, err := r.SQLiteSpaceStats()
	if err != nil {
		t.Fatal(err)
	}
	if after.FreelistCount != 0 {
		t.Fatalf("freelist = %d after VACUUM, want 0", after.FreelistCount)
	}
	// The full VACUUM also migrates the legacy file to
	// INCREMENTAL, so later prunes take the cheap path.
	if after.AutoVacuum != 2 {
		t.Fatalf("auto_vacuum = %d after VACUUM, want 2 (migrated to INCREMENTAL)", after.AutoVacuum)
	}
}

func TestSQLiteReclaimLegacyNoneMigratedOnOpen(t *testing.T) {
	// AUD-06 (2.1.35 audit): a legacy auto_vacuum=NONE database must be
	// migrated to INCREMENTAL when the panel starts, not only when it is
	// freshly created — otherwise it has no reclaim path at all (the gated
	// full VACUUM is itself the only migration path and it requires a
	// configured maintenance window).
	path := filepath.Join(t.TempDir(), "k-legacy-open.db")
	gdb, err := gorm.Open(gsqlite.Open("file:"+path+"?_pragma=journal_mode(WAL)"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	legacy := &Repository{db: gdb, dbPath: path}
	stats, err := legacy.SQLiteSpaceStats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.AutoVacuum != 0 {
		t.Fatalf("legacy database auto_vacuum = %d, want 0 (NONE)", stats.AutoVacuum)
	}
	growAndFreeScratch(t, legacy, 800)
	stats, err = legacy.SQLiteSpaceStats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.FreelistCount == 0 {
		t.Fatal("freelist = 0 after delete-all on legacy database")
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	// Reopen through the panel entry point: the startup migration must
	// convert the file to INCREMENTAL and reclaim the freelist.
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	after, err := r.SQLiteSpaceStats()
	if err != nil {
		t.Fatal(err)
	}
	if after.AutoVacuum != 2 {
		t.Fatalf("auto_vacuum = %d after reopen, want 2 (migrated to INCREMENTAL on startup)", after.AutoVacuum)
	}
	if after.FreelistCount != 0 {
		t.Fatalf("freelist = %d after reopen, want 0 (migration VACUUM reclaims it)", after.FreelistCount)
	}
}

func TestSQLiteStartupVacuumSpaceGate(t *testing.T) {
	// NEW-1 (2.1.35 re-audit): the startup migration must reuse the
	// VACUUM space gate — a database too big for a temporary copy must
	// fail closed instead of starting an unbudgeted rewrite.
	if err := checkSQLiteVacuumSpaceForPath(""); err != nil {
		t.Fatalf("empty path must skip the check: %v", err)
	}
	if err := checkSQLiteVacuumSpaceForPath(":memory:"); err != nil {
		t.Fatalf(":memory: must skip the check: %v", err)
	}
	dir := t.TempDir()
	small := filepath.Join(dir, "small.db")
	if err := os.WriteFile(small, make([]byte, 1024), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkSQLiteVacuumSpaceForPath(small); err != nil {
		t.Fatalf("small file must pass the space check: %v", err)
	}
	// A sparse file reports a huge logical size without consuming disk,
	// so the 2x-copy requirement cannot be met on any real filesystem.
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		t.Fatal(err)
	}
	avail := int64(st.Bavail) * int64(st.Bsize)
	huge := filepath.Join(dir, "huge.db")
	f, err := os.Create(huge)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(avail*3 + 1); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := checkSQLiteVacuumSpaceForPath(huge); err == nil {
		t.Fatal("oversized database must fail the space check")
	}
}

func TestSQLiteStartupVacuumBudgetGatesMigration(t *testing.T) {
	// NEW-1: the startup migration VACUUM must run under the 30 s
	// context budget — a (near-)expired timeout must prevent the
	// migration entirely, proving the rewrite no longer uses the old
	// bare db.Exec. The default path must still migrate (AUD-06).
	path := filepath.Join(t.TempDir(), "k-legacy-budget.db")
	gdb, err := gorm.Open(gsqlite.Open("file:"+path+"?_pragma=journal_mode(WAL)"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	legacy := &Repository{db: gdb, dbPath: path}
	stats, err := legacy.SQLiteSpaceStats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.AutoVacuum != 0 {
		t.Fatalf("legacy database auto_vacuum = %d, want 0 (NONE)", stats.AutoVacuum)
	}
	growAndFreeScratch(t, legacy, 800)
	stats, err = legacy.SQLiteSpaceStats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.FreelistCount == 0 {
		t.Fatal("freelist = 0 after delete-all on legacy database")
	}
	ensureSQLiteIncrementalVacuumWithTimeout(gdb, path, time.Nanosecond)
	after, err := legacy.SQLiteSpaceStats()
	if err != nil {
		t.Fatal(err)
	}
	if after.AutoVacuum != 0 || after.FreelistCount != stats.FreelistCount {
		t.Fatalf("expired budget still migrated: mode=%d freelist=%d (was %d)", after.AutoVacuum, after.FreelistCount, stats.FreelistCount)
	}
	ensureSQLiteIncrementalVacuum(gdb, path)
	after, err = legacy.SQLiteSpaceStats()
	if err != nil {
		t.Fatal(err)
	}
	if after.AutoVacuum != 2 {
		t.Fatalf("auto_vacuum = %d after migration, want 2", after.AutoVacuum)
	}
	if after.FreelistCount != 0 {
		t.Fatalf("freelist = %d after migration, want 0", after.FreelistCount)
	}
}

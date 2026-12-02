package dbtest

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func lockPath(dir, name string) string {
	return filepath.Join(dir, name+".embedded-postgres.lock")
}

func makeDataDir(t *testing.T, dir, name string, withLock bool, modTime time.Time) {
	t.Helper()

	p := filepath.Join(dir, name)
	if err := os.Mkdir(p, 0o700); err != nil {
		t.Fatalf("err mkdir %s: %v", p, err)
	}
	if err := os.WriteFile(filepath.Join(p, "PG_VERSION"), []byte("16\n"), 0o600); err != nil {
		t.Fatalf("err write file in %s: %v", p, err)
	}
	if err := os.Chtimes(p, modTime, modTime); err != nil {
		t.Fatalf("err chtimes %s: %v", p, err)
	}
	if !withLock {
		return
	}
	lp := lockPath(dir, name)
	if err := os.WriteFile(lp, nil, 0o600); err != nil {
		t.Fatalf("err write lock %s: %v", lp, err)
	}
	if err := os.Chtimes(lp, modTime, modTime); err != nil {
		t.Fatalf("err chtimes %s: %v", lp, err)
	}
}

func holdLock(t *testing.T, path string) {
	t.Helper()

	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("err open lock %s: %v", path, err)
	}
	t.Cleanup(func() { f.Close() })
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("err flock %s: %v", path, err)
	}
}

func assertExists(t *testing.T, path string) {
	t.Helper()

	if _, err := os.Stat(path); err != nil {
		t.Errorf("want %s to exist: %v", path, err)
	}
}

func assertGone(t *testing.T, path string) {
	t.Helper()

	_, err := os.Stat(path)
	if os.IsNotExist(err) {
		return
	}
	t.Errorf("want %s removed, stat err: %v", path, err)
}

func TestSweepRemovesStale(t *testing.T) {
	dir := t.TempDir()
	makeDataDir(t, dir, "kharo-pg-1", true, time.Now().Add(-2*time.Hour))

	if err := sweepStale(dir, time.Minute); err != nil {
		t.Fatalf("err sweep: %v", err)
	}

	assertGone(t, filepath.Join(dir, "kharo-pg-1"))
	assertGone(t, lockPath(dir, "kharo-pg-1"))
}

// A server mid-start may not have created its lock file yet.
func TestSweepKeepsStaleWithoutLockFile(t *testing.T) {
	dir := t.TempDir()
	makeDataDir(t, dir, "kharo-pg-2", false, time.Now().Add(-2*time.Hour))

	if err := sweepStale(dir, time.Minute); err != nil {
		t.Fatalf("err sweep: %v", err)
	}

	assertExists(t, filepath.Join(dir, "kharo-pg-2"))
	assertGone(t, lockPath(dir, "kharo-pg-2"))
}

func TestSweepKeepsLocked(t *testing.T) {
	dir := t.TempDir()
	makeDataDir(t, dir, "kharo-pg-3", true, time.Now().Add(-2*time.Hour))
	holdLock(t, lockPath(dir, "kharo-pg-3"))

	if err := sweepStale(dir, time.Minute); err != nil {
		t.Fatalf("err sweep: %v", err)
	}

	assertExists(t, filepath.Join(dir, "kharo-pg-3"))
	assertExists(t, filepath.Join(dir, "kharo-pg-3", "PG_VERSION"))
	assertExists(t, lockPath(dir, "kharo-pg-3"))
}

func TestSweepKeepsFresh(t *testing.T) {
	dir := t.TempDir()
	makeDataDir(t, dir, "kharo-pg-4", true, time.Now())

	if err := sweepStale(dir, time.Minute); err != nil {
		t.Fatalf("err sweep: %v", err)
	}

	assertExists(t, filepath.Join(dir, "kharo-pg-4"))
	assertExists(t, lockPath(dir, "kharo-pg-4"))
}

func TestSweepKeepsOtherNames(t *testing.T) {
	dir := t.TempDir()
	makeDataDir(t, dir, "other-dir", true, time.Now().Add(-2*time.Hour))

	if err := sweepStale(dir, time.Minute); err != nil {
		t.Fatalf("err sweep: %v", err)
	}

	assertExists(t, filepath.Join(dir, "other-dir"))
	assertExists(t, lockPath(dir, "other-dir"))
}

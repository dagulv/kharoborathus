package dbtest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Removes data dirs left by killed test binaries. A held flock or a missing
// lock file means a live or starting server.
func sweepStale(dir string, minAge time.Duration) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("err read dir %s: %w", dir, err)
	}

	var first error
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "kharo-pg-") {
			continue
		}

		if err := sweepOne(filepath.Join(dir, e.Name()), minAge); err != nil && first == nil {
			first = err
		}
	}

	return first
}

func sweepOne(path string, minAge time.Duration) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("err stat %s: %w", path, err)
	}
	if time.Since(info.ModTime()) < minAge {
		return nil
	}

	lockPath := path + ".embedded-postgres.lock"
	f, err := os.OpenFile(lockPath, os.O_RDWR, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("err open lock %s: %w", lockPath, err)
	}
	// Hold the lock until removal is done so a starting server cannot claim it midway.
	defer f.Close()

	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("err flock %s: %w", lockPath, err)
	}

	if err := os.RemoveAll(path); err != nil {
		return fmt.Errorf("err remove %s: %w", path, err)
	}

	if err := os.Remove(lockPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("err remove lock %s: %w", lockPath, err)
	}

	return nil
}

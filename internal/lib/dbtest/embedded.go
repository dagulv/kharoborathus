package dbtest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	ep "github.com/fergusstrange/embedded-postgres/v2"
)

// Same pinned source as infra/db/Dockerfile.
const dictURL = "https://raw.githubusercontent.com/LibreOffice/dictionaries/44f958e5773b8701b64af9aaba0c728d2418542b/sv_SE/dictionaries/"

var dictFiles = []struct{ remote, local, sum string }{
	{"sv_SE.aff", "sv_se.affix", "b721c9d44bee912feb182b601a1bc2ae3e7dffef660f4130cf2751867488a9dd"},
	{"sv_SE.dic", "sv_se.dict", "384a2126eff333f5f6f9790ae892554546f53948d2988c600397cb5ad6ce66e8"},
}

var (
	embeddedOnce sync.Once
	embeddedURL  string
	embeddedErr  error
)

// No Stop: the library's supervisor ends postgres when the test binary exits.
func embeddedConn() (string, error) {
	embeddedOnce.Do(func() {
		embeddedURL, embeddedErr = startEmbedded(context.Background())
	})

	return embeddedURL, embeddedErr
}

func startEmbedded(ctx context.Context) (string, error) {
	// Best effort: leftover dirs only cost disk, so they must not block tests.
	_ = sweepStale(os.TempDir(), time.Minute)

	dataDir, err := os.MkdirTemp("", "kharo-pg-")
	if err != nil {
		return "", fmt.Errorf("err create data dir: %w", err)
	}

	provider := ep.ProviderFunc(func(ctx context.Context, r ep.BinaryRequest) (*ep.Installation, error) {
		inst, err := ep.DownloadProvider{}.Acquire(ctx, r)
		if err != nil {
			return nil, fmt.Errorf("err acquire postgres: %w", err)
		}

		// The cache only checks its .complete marker, so adding files to the installation is safe.
		if err := installDict(ctx, filepath.Join(inst.Dir, "share", "tsearch_data")); err != nil {
			if inst.Release != nil {
				inst.Release()
			}
			return nil, err
		}

		return inst, nil
	})

	db := ep.NewDatabase(ep.DefaultConfig().
		Version(ep.V18).
		Port(0).
		Provider(provider).
		Storage(ep.Storage{DataDir: dataDir}).
		StartParameters(map[string]string{
			"fsync":              "off",
			"synchronous_commit": "off",
			"full_page_writes":   "off",
		}))

	if err := db.StartContext(ctx); err != nil {
		return "", fmt.Errorf("err start postgres: %w", err)
	}

	return db.ConnectionURL(), nil
}

func installDict(ctx context.Context, dir string) error {
	for _, f := range dictFiles {
		dst := filepath.Join(dir, f.local)
		if _, err := os.Stat(dst); err == nil {
			continue
		}

		b, err := cachedDict(ctx, f.remote, f.sum)
		if err != nil {
			return err
		}

		if err := writeAtomic(dst, b); err != nil {
			return fmt.Errorf("err install %s: %w", f.local, err)
		}
	}

	return nil
}

func cachedDict(ctx context.Context, name, sum string) ([]byte, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, fmt.Errorf("err get cache dir: %w", err)
	}

	path := filepath.Join(cache, "kharoborathus", "dict", name)

	if b, err := os.ReadFile(path); err == nil && sha256Hex(b) == sum {
		return b, nil
	}

	b, err := download(ctx, dictURL+name)
	if err != nil {
		return nil, err
	}

	if got := sha256Hex(b); got != sum {
		return nil, fmt.Errorf("err verify %s: sha256 %s, want %s", name, got, sum)
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("err create dict cache: %w", err)
	}

	if err := writeAtomic(path, b); err != nil {
		return nil, fmt.Errorf("err cache %s: %w", name, err)
	}

	return b, nil
}

func download(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("err build request: %w", err)
	}

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("err download %s: %w", url, err)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("err download %s: status %d", url, res.StatusCode)
	}

	b, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, fmt.Errorf("err read %s: %w", url, err)
	}

	return b, nil
}

// Parallel package test binaries share these paths, so readers must never see a partial file.
func writeAtomic(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-")
	if err != nil {
		return fmt.Errorf("err create temp: %w", err)
	}
	defer os.Remove(tmp.Name())

	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return fmt.Errorf("err write temp: %w", err)
	}

	if err := tmp.Close(); err != nil {
		return fmt.Errorf("err close temp: %w", err)
	}

	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return fmt.Errorf("err chmod temp: %w", err)
	}

	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("err rename temp: %w", err)
	}

	return nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

package researchstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"
)

// TestLiveStore checks the real bucket. Run by hand:
// TEST_RESEARCH_S3=1 go test -v -run TestLiveStore ./internal/adapter/researchstore
func TestLiveStore(t *testing.T) {
	if os.Getenv("TEST_RESEARCH_S3") != "1" {
		t.Skip("set TEST_RESEARCH_S3=1 to check the real storage")
	}
	cfg, err := liveConfig(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("objects stay behind under prefix %s", cfg.Prefix)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if err = checkLiveStore(ctx, cfg); err != nil {
		t.Fatal(err)
	}
}

func liveConfig(getenv func(string) string) (Config, error) {
	var missing []string
	get := func(name string) string {
		v := getenv("RESEARCH_S3_" + name)
		if v == "" {
			missing = append(missing, "RESEARCH_S3_"+name)
		}
		return v
	}
	// Never RESEARCH_S3_PREFIX: check objects must not mix with real ones.
	c := Config{Backend: "s3", Prefix: "check/" + uuid.NewString(), Endpoint: get("ENDPOINT"), Region: get("REGION"), Bucket: get("BUCKET"), Access: get("ACCESS_KEY"), Secret: get("SECRET_KEY")}
	if missing != nil {
		return Config{}, fmt.Errorf("missing %s", strings.Join(missing, ", "))
	}
	return c, nil
}

func checkLiveStore(ctx context.Context, c Config) error {
	err := liveChecks(ctx, c)
	if err == nil {
		return nil
	}
	// SDK errors can quote the request URL, so settings are replaced by name.
	host, hostname := c.Endpoint, c.Endpoint
	if u, e := url.Parse(c.Endpoint); e == nil && u.Host != "" {
		host, hostname = u.Host, u.Hostname()
	}
	return errors.New(strings.NewReplacer(
		c.Endpoint, "RESEARCH_S3_ENDPOINT",
		host, "RESEARCH_S3_ENDPOINT",
		hostname, "RESEARCH_S3_ENDPOINT",
		c.Access, "RESEARCH_S3_ACCESS_KEY",
		c.Secret, "RESEARCH_S3_SECRET_KEY",
		c.Bucket, "RESEARCH_S3_BUCKET",
		c.Region, "RESEARCH_S3_REGION",
	).Replace(err.Error()))
}

func liveChecks(ctx context.Context, c Config) error {
	st, err := New(c)
	if err != nil {
		return fmt.Errorf("err new store: %w", err)
	}
	defer st.Close()
	if err = st.Ready(ctx); err != nil {
		return fmt.Errorf("err ready on empty prefix: %w", err)
	}

	random := make([]byte, 1<<19)
	rand.Read(random)
	body := []byte(`{"random":"` + hex.EncodeToString(random) + `"}`)
	id := uuid.NewString()
	k := Key(id, "draft", Hash(body))
	if err = st.Put(ctx, k, body); err != nil {
		return fmt.Errorf("err put: %w", err)
	}
	if err = readsBack(ctx, st, k, body); err != nil {
		return fmt.Errorf("err open after put: %w", err)
	}
	if err = st.Put(ctx, k, body); err != nil {
		return fmt.Errorf("err second put of same object: %w", err)
	}
	if _, err = st.Open(ctx, Key(id, "draft", Hash([]byte("missing")))); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("open of missing key: want os.ErrNotExist, got %v", err)
	}

	second, err := New(c)
	if err != nil {
		return fmt.Errorf("err new second store: %w", err)
	}
	defer second.Close()
	if err = readsBack(ctx, second, k, body); err != nil {
		return fmt.Errorf("err open with second store: %w", err)
	}

	_, err = st.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &st.bucket, Key: aws.String(st.prefix + k)})
	if err == nil {
		return errors.New("storage policy is too wide: delete succeeded, the storage user must not be allowed to delete")
	}
	var status interface{ HTTPStatusCode() int }
	if !errors.As(err, &status) || status.HTTPStatusCode() != http.StatusForbidden {
		return fmt.Errorf("delete was not refused with status 403: %w", err)
	}
	if err = readsBack(ctx, st, k, body); err != nil {
		return fmt.Errorf("err open after refused delete: %w", err)
	}
	return nil
}

func readsBack(ctx context.Context, st *Store, k string, want []byte) error {
	got, err := st.Open(ctx, k)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("read %d bytes that differ from the %d written", len(got), len(want))
	}
	return nil
}

// liveFixture answers DELETE with deleteStatus, removing the object if drop.
func liveFixture(t *testing.T, deleteStatus int, drop bool) (*httptest.Server, map[string]string) {
	var mu sync.Mutex
	data := map[string][]byte{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if !strings.HasPrefix(r.URL.Path, "/fixture-bucket/check/") || r.Header.Get("Authorization") == "" {
			t.Error("wrong scope")
		}
		switch r.Method {
		case http.MethodPut:
			data[r.URL.Path], _ = io.ReadAll(r.Body)
		case http.MethodDelete:
			if drop {
				delete(data, r.URL.Path)
			}
			w.WriteHeader(deleteStatus)
		default:
			b, ok := data[r.URL.Path]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Write(b)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, map[string]string{
		"RESEARCH_S3_ENDPOINT":   srv.URL,
		"RESEARCH_S3_REGION":     "fixture-region",
		"RESEARCH_S3_BUCKET":     "fixture-bucket",
		"RESEARCH_S3_ACCESS_KEY": "fixture-access",
		"RESEARCH_S3_SECRET_KEY": "fixture-secret",
		"RESEARCH_S3_PREFIX":     "live",
	}
}

func TestLiveChecks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		drop   bool
		want   string
	}{
		{"delete refused", http.StatusForbidden, false, ""},
		{"delete allowed", http.StatusNoContent, true, "storage policy is too wide"},
		{"delete fails otherwise", http.StatusMethodNotAllowed, false, "not refused with status 403"},
		{"refused delete removes object", http.StatusForbidden, true, "open after refused delete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, env := liveFixture(t, tc.status, tc.drop)
			cfg, err := liveConfig(func(name string) string { return env[name] })
			if err != nil {
				t.Fatal(err)
			}
			cfg.HTTPClient = srv.Client()
			err = checkLiveStore(t.Context(), cfg)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error with %q, got %v", tc.want, err)
			}
		})
	}
}

func TestLiveErrorHidesSettings(t *testing.T) {
	srv, env := liveFixture(t, http.StatusForbidden, false)
	cfg, err := liveConfig(func(name string) string { return env[name] })
	if err != nil {
		t.Fatal(err)
	}
	cfg.HTTPClient = srv.Client()
	srv.Close()
	err = checkLiveStore(t.Context(), cfg)
	if err == nil || !strings.Contains(err.Error(), "RESEARCH_S3_ENDPOINT") {
		t.Fatalf("want transport error naming the endpoint setting, got %v", err)
	}
	u, e := url.Parse(srv.URL)
	if e != nil {
		t.Fatal(e)
	}
	for _, value := range []string{u.Host, u.Hostname(), "fixture-region", "fixture-bucket", "fixture-access", "fixture-secret"} {
		if strings.Contains(err.Error(), value) {
			// The error is not printed: it holds the value.
			t.Fatal("error shows a setting value")
		}
	}
}

func TestLiveConfig(t *testing.T) {
	full := map[string]string{
		"RESEARCH_S3_ENDPOINT":   "https://fixture.invalid",
		"RESEARCH_S3_REGION":     "fixture-region",
		"RESEARCH_S3_BUCKET":     "fixture-bucket",
		"RESEARCH_S3_ACCESS_KEY": "fixture-access",
		"RESEARCH_S3_SECRET_KEY": "fixture-secret",
		"RESEARCH_S3_PREFIX":     "live",
	}
	for _, name := range []string{"ENDPOINT", "REGION", "BUCKET", "ACCESS_KEY", "SECRET_KEY"} {
		name = "RESEARCH_S3_" + name
		_, err := liveConfig(func(n string) string {
			if n == name {
				return ""
			}
			return full[n]
		})
		if err == nil || err.Error() != "missing "+name {
			t.Errorf("want only %s reported missing, got %v", name, err)
		}
	}
	_, err := liveConfig(func(string) string { return "" })
	if err == nil || err.Error() != "missing RESEARCH_S3_ENDPOINT, RESEARCH_S3_REGION, RESEARCH_S3_BUCKET, RESEARCH_S3_ACCESS_KEY, RESEARCH_S3_SECRET_KEY" {
		t.Errorf("want every setting reported missing, got %v", err)
	}

	get := func(n string) string { return full[n] }
	first, err := liveConfig(get)
	if err != nil {
		t.Fatal(err)
	}
	next, err := liveConfig(get)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(first.Prefix, "check/") || first.Prefix == next.Prefix {
		t.Errorf("want a new check/ prefix each run, got %q and %q", first.Prefix, next.Prefix)
	}
}

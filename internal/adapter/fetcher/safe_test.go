package fetcher

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/dagulv/kharoborathus/internal/core/port"
	"github.com/dagulv/kharoborathus/internal/lib/safehttp"
)

func TestAdaptersRefusePrivate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("private address fetched")
	}))
	defer srv.Close()

	if _, err := NewRSS(nil).Fetch(context.Background(), slog.New(slog.DiscardHandler), srv.URL); !errors.Is(err, safehttp.ErrPrivateAddress) {
		t.Errorf("rss: %v", err)
	}

	// A refused detection counts as no archive. The handler fails the test if it is reached.
	if err := NewRSS(nil).Backfill(context.Background(), slog.New(slog.DiscardHandler), srv.URL, port.Archive{}); !errors.Is(err, port.ErrNoArchive) {
		t.Errorf("rss backfill: %v", err)
	}

	if _, err := NewPage(nil, nil, nil).Fetch(context.Background(), slog.New(slog.DiscardHandler), srv.URL); !errors.Is(err, safehttp.ErrPrivateAddress) {
		t.Errorf("page: %v", err)
	}
}

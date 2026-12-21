package port

import (
	"context"
	"errors"
	"log/slog"

	"github.com/dagulv/kharoborathus/internal/core/domain"
)

// A source adapter. It sends one post per item found. The pipeline claims and fetches each one.
// l takes the third-party request logs.
type Fetcher interface {
	Fetch(ctx context.Context, l *slog.Logger, url string) (<-chan domain.RawPost, error)
}

var ErrNoArchive = errors.New("no archive")

// Archive resumes at the first page whose articles have not been stored.
// Save returns only after all URLs on the page and the next cursor are durable.
type Archive struct {
	Page    int
	NextURL string
	Save    func(posts []domain.RawPost, nextPage int, nextURL string) error
}

// A Fetcher that can also read a source's history. ErrNoArchive when it finds none.
type Backfiller interface {
	Fetcher
	Backfill(ctx context.Context, l *slog.Logger, url string, archive Archive) error
}

type Prober interface {
	Probe(ctx context.Context, url string) (domain.Listing, error)
}

// PageFetcher fetches one html page through the host's pacer. finalURL is the url after redirects.
type PageFetcher interface {
	Page(ctx context.Context, l *slog.Logger, url string) (page []byte, finalURL string, err error)
}

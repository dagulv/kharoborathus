package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	adapter "github.com/dagulv/kharoborathus/internal/adapter/robot"
	"github.com/dagulv/kharoborathus/internal/core/service/source"
	"github.com/dagulv/kharoborathus/internal/lib/config"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/dagulv/kharoborathus/internal/lib/logs"
	"github.com/jackc/pgx/v5"
)

// Explicit, bounded and resumable. Stop on provider errors without rejecting the article.
func review(ctx context.Context) error {
	if len(os.Args) != 5 {
		return errors.New("usage: review <published-through RFC3339> <batch-size> <extra-daily-jev-calls>")
	}
	before, err := time.Parse(time.RFC3339, os.Args[2])
	if err != nil || before.After(time.Now()) {
		return errors.New("invalid publication cutoff")
	}
	n, err := strconv.Atoi(os.Args[3])
	if err != nil || n < 1 {
		return errors.New("invalid batch size")
	}
	extra, err := strconv.Atoi(os.Args[4])
	if err != nil || extra < 0 || extra > 10000000 {
		return errors.New("invalid daily allowance")
	}
	env, err := config.Load(true)
	if err != nil {
		return err
	}
	db, err := database.NewDatabase(ctx, env.PostgresConn)
	if err != nil {
		return err
	}
	defer db.Close()
	l := slog.Default()
	stats := postgres.NewStatsStore(db)
	classifier, err := adapter.NewJev(env, l, stats.ReviewTransport(extra))
	if err != nil {
		return err
	}
	sources := postgres.NewSourceStore(db)
	posts := postgres.NewPostStore(db)
	s := source.Service{SourceStore: &sources, Classifier: classifier, Calls: slog.New(logs.NewHandler(db, l))}
	day := time.Now().UTC().YearDay()
	ok, err := db.Exclusive(ctx, "editorial-review", func() (bool, error) {
		for i := 0; i < n; i++ {
			if time.Now().UTC().YearDay() != day {
				return false, errors.New("UTC day changed")
			}
			err := s.ReviewPublished(ctx, l, &posts, os.Args[2])
			if err == pgx.ErrNoRows {
				fmt.Println("review complete", i)
				return true, nil
			}
			if err != nil {
				return false, fmt.Errorf("after %d reviews: %w", i, err)
			}
			if (i+1)%25 == 0 {
				fmt.Println("reviewed", i+1)
			}
		}
		return true, nil
	})
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("review already running")
	}
	return nil
}

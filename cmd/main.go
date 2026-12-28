package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/extract/html"
	"github.com/dagulv/kharoborathus/internal/adapter/fetcher"
	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	adapter "github.com/dagulv/kharoborathus/internal/adapter/robot"
	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/port"
	"github.com/dagulv/kharoborathus/internal/core/service/admin"
	"github.com/dagulv/kharoborathus/internal/core/service/auth"
	"github.com/dagulv/kharoborathus/internal/core/service/casework"
	"github.com/dagulv/kharoborathus/internal/core/service/categories"
	"github.com/dagulv/kharoborathus/internal/core/service/changes"
	"github.com/dagulv/kharoborathus/internal/core/service/edges"
	"github.com/dagulv/kharoborathus/internal/core/service/enrich"
	"github.com/dagulv/kharoborathus/internal/core/service/entities"
	"github.com/dagulv/kharoborathus/internal/core/service/events"
	"github.com/dagulv/kharoborathus/internal/core/service/posts"
	"github.com/dagulv/kharoborathus/internal/core/service/source"
	"github.com/dagulv/kharoborathus/internal/lib/config"
	"github.com/dagulv/kharoborathus/internal/lib/cors"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/dagulv/kharoborathus/internal/lib/logs"
	"github.com/dagulv/kharoborathus/internal/lib/pace"
	"github.com/dagulv/kharoborathus/internal/lib/password"
	"github.com/dagulv/kharoborathus/internal/lib/schedule"
	"github.com/dagulv/kharoborathus/internal/migrations"
	"golang.org/x/sync/errgroup"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	run := app
	if len(os.Args) > 1 && os.Args[1] == "review" {
		run = review
	}
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		run = migrate
	}

	if len(os.Args) > 1 && os.Args[1] == "user" {
		run = addUser
	}

	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}

func migrate(ctx context.Context) error {
	env, err := config.Load(true)
	if err != nil {
		return fmt.Errorf("err load config: %w", err)
	}

	l := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	return migrations.Migrate(ctx, env.PostgresConn, l.WithGroup("migrate"))
}

func addUser(ctx context.Context) error {
	if len(os.Args) != 4 || os.Args[2] != "add" || strings.TrimSpace(os.Args[3]) == "" {
		fmt.Fprintln(os.Stderr, "usage: kharoborathus user add <email>")
		os.Exit(1)
	}

	email := strings.TrimSpace(os.Args[3])

	env, err := config.Load(true)
	if err != nil {
		return fmt.Errorf("err load config: %w", err)
	}

	db, err := database.NewDatabase(ctx, env.PostgresConn)
	if err != nil {
		return fmt.Errorf("err open database: %w", err)
	}
	defer db.Close()

	// Login has no rate limit, so the password is generated rather than chosen.
	b := make([]byte, 24)
	rand.Read(b)

	pw := base64.RawURLEncoding.EncodeToString(b)

	hash, err := password.Hash(pw)
	if err != nil {
		return fmt.Errorf("err hash password: %w", err)
	}

	users := postgres.NewUserStore(db)
	if err := users.CreateUser(ctx, email, hash); err != nil {
		return err
	}

	fmt.Printf("Added %s, password: %s\n", email, pw)

	return nil
}

// Returns a nil interface when paid search is off, as searcher may hold a typed nil.
func searcherFor(se discovery.Searcher, err error, enabled bool, l *slog.Logger) discovery.Searcher {
	if err != nil {
		l.Warn("paid search off", "reason", err.Error())
		return nil
	}

	if !enabled {
		l.Info("paid search off", "reason", "zero budget")
		return nil
	}

	return se
}

func app(ctx context.Context) (err error) {
	env, err := config.Load(true)
	if err != nil {
		return
	}

	db, err := database.NewDatabase(ctx, env.PostgresConn)
	if err != nil {
		return
	}

	l := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	// Third-party requests, one row each in the logs table.
	calls := slog.New(logs.NewHandler(db, l.WithGroup("logs")))

	domainStore := postgres.NewStore(db)
	sourceStore := postgres.NewSourceStore(db)
	rawPostStore := postgres.NewRawPostStore(db)
	postStore := postgres.NewPostStore(db)
	tagStore := postgres.NewTagStore(db)
	categoryStore := postgres.NewCategoryStore(db)
	changeStore := postgres.NewChangeStore(db)
	entityStore := postgres.NewEntityStore(db)
	edgeStore := postgres.NewEdgeStore(db)
	eventStore := postgres.NewEventStore(db)
	sessionStore := postgres.NewSessionStore(db)
	userStore := postgres.NewUserStore(db)
	statsStore := postgres.NewStatsStore(db)
	logStore := postgres.NewLogStore(db)
	discoveryStore := discovery.NewStore(db)
	discoveredStore := postgres.NewDiscoveredStore(db)

	duplicates, err := rawPostStore.BackfillDuplicates(ctx)
	if err != nil {
		return fmt.Errorf("err backfill duplicates: %w", err)
	}

	l.Info("backfilled duplicates", "set", duplicates)

	memberships, err := eventStore.Backfill(ctx)
	if err != nil {
		return fmt.Errorf("err backfill events: %w", err)
	}

	l.Info("backfilled events", "memberships", memberships)

	recorded, err := changeStore.Reconcile(ctx)
	if err != nil {
		return fmt.Errorf("err reconcile changes: %w", err)
	}

	l.Info("reconciled changes", "recorded", recorded)

	llm, err := adapter.NewDeepSeek(env, l.WithGroup("deepseek"), statsStore.Transport("deepseek"))
	if err != nil {
		return fmt.Errorf("err create llm: %w", err)
	}

	// One pacer for every adapter and the extractor, so two sources on one host still wait for each other.
	pacer := pace.New(source.DomainPace)

	// Domains whose links or pages rule was just saved, so their page sources backfill.
	ruled := make(chan string, source.RuledQueue)

	extractor := html.New(llm, &domainStore, pacer, ruled, l.WithGroup("extract"))

	classifier, err := adapter.NewJev(env, l.WithGroup("jev"), statsStore.Transport("jev"))
	if err != nil {
		l.Warn("quality check off, every post that is not a duplicate is accepted", "err", err)
		classifier = nil
	}

	fetchers := map[string]port.Fetcher{
		"rss":  fetcher.NewRSS(pacer),
		"page": fetcher.NewPage(&domainStore, extractor, pacer),
	}

	resultFilter := discovery.NewResultFilter(classifier)
	searcher, searchErr := discovery.NewBrave(env, statsStore.Transport("brave"))
	syncs := make(chan domain.Source, source.SyncQueue)
	pages := fetcher.NewPages(pacer)

	sourceService := source.NewService(&sourceStore, &domainStore, &rawPostStore, extractor, classifier, pages, schedule.Always, syncs, calls)
	sourceService.HistoryLLM = llm

	discovered := source.Discovered{
		Service: &sourceService,
		Store:   &discoveredStore,
	}

	enrichService := enrich.Service{
		GraphExtraction: os.Getenv("GRAPH_EXTRACTION") == "true",
		DB:              db,
		RawPosts:        &rawPostStore,
		Posts:           &postStore,
		Tags:            &tagStore,
		Categories:      &categoryStore,
		Entities:        &entityStore,
		LLM:             llm,
		Classifier:      classifier,
		Calls:           calls,
	}

	mux := http.NewServeMux()
	posts.Routes(mux, &postStore, l.WithGroup("posts"))
	changes.Routes(mux, &changeStore, l.WithGroup("changes"))
	categories.Routes(mux, &categoryStore, l.WithGroup("categories"))
	entities.Routes(mux, &entityStore, l.WithGroup("entities"))
	edges.Routes(mux, &edgeStore, l.WithGroup("edges"))
	events.Routes(mux, &eventStore, l.WithGroup("events"))

	// The port is public, so every admin route but login sits behind the session cookie.
	protected := http.NewServeMux()
	source.Routes(protected, &sourceStore, syncs, fetcher.NewProber(l.WithGroup("probe"), calls), l.WithGroup("source"))
	traceStore := postgres.NewTraceStore(db)
	cases := &casework.Service{Now: time.Now, Store: postgres.CaseStore{DB: db}}
	if os.Getenv("CASE_RESEARCH_LIVE") == "true" && searchErr == nil && classifier != nil {
		// Keep case payloads out of both provider and HTTP diagnostics.
		privateClassifier, err := adapter.NewJev(env, slog.New(slog.DiscardHandler), statsStore.Transport("jev"))
		if err != nil {
			return err
		}
		cases.Live = discovery.CaseSearch{Store: &discoveryStore, Now: time.Now, Brave: searcher, Classifier: privateClassifier}
	}
	approvals, approvalErr := discovery.Approvals(os.Getenv("RESEARCH_QUERIES"))
	if approvalErr != nil {
		l.Error("research query approvals disabled", "err", approvalErr)
	}
	issuers, err := admin.Issuers(os.Getenv("RESEARCH_ISSUERS"))
	if err != nil {
		return err
	}
	importRegistry(ctx, &entityStore, os.Getenv("RESEARCH_REGISTRY_FILE"), l)
	admin.Routes(protected, sourceService.Resync, admin.Stores{Reviewers: strings.Fields(os.Getenv("RESEARCH_REVIEWER_IDS")), Issuers: issuers, Discovery: &discoveryStore, Approvals: approvals, Cases: cases, Stats: &statsStore, Sources: &sourceStore, Posts: &postStore, Tags: &tagStore, Logs: &logStore, Traces: &traceStore, Categories: &categoryStore, Entities: &entityStore, Edges: &edgeStore}, l.WithGroup("admin"))

	adminMux := http.NewServeMux()
	auth.Routes(adminMux, protected, &userStore, &sessionStore, l.WithGroup("auth"))
	adminMux.Handle("/admin/", auth.RequireSession(&sessionStore, l.WithGroup("auth"), protected))
	mux.Handle("/admin/", cors.Allow(env.AdminOrigins, auth.RequireJSON(adminMux)))

	// No WriteTimeout: /admin/listing probes a site for up to a minute before it answers.
	server := &http.Server{
		Addr:              env.HttpHost,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	g, ctx := errgroup.WithContext(ctx)

	g.Go(func() error {
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("err serve %s: %w", server.Addr, err)
		}

		return nil
	})

	g.Go(func() error {
		<-ctx.Done()

		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()

		if err := server.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("err shutdown %s: %w", server.Addr, err)
		}

		return nil
	})

	g.Go(func() error {
		return schedule.Always.Poll(ctx, l.WithGroup("casework"), func(c context.Context) (bool, error) {
			ok, e := cases.Next(c)
			if e != nil {
				return false, errors.New("case research step failed")
			}
			return ok, nil
		})
	})
	g.Go(func() error {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			if err := cases.Store.ExpireCaseCache(ctx, time.Now()); err != nil && ctx.Err() == nil {
				l.Warn("case cache cleanup failed")
			}
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
			}
		}
	})
	g.Go(func() error { logs.Prune(ctx, db, l.WithGroup("prune")); return nil })
	g.Go(func() error {
		return supervise(ctx, &statsStore, l, func(ctx context.Context) error {
			g, ctx := errgroup.WithContext(ctx)
			g.Go(func() error {
				return source.Run(ctx, &sourceService, fetchers, l.WithGroup("sourced"), calls)
			})

			g.Go(func() error {
				source.BackfillRuled(ctx, &sourceStore, ruled, sourceStore.QueueBackfill, l.WithGroup("ruled"))
				return nil
			})

			g.Go(func() error {
				log := l.WithGroup("post_discovery")
				return schedule.Always.Poll(ctx, log, func(ctx context.Context) (bool, error) {
					return discoveryStore.DiscoverNext(ctx, log, calls, eventStore.Join)
				})
			})

			g.Go(func() error {
				return enrichService.Run(ctx, l.WithGroup("enrich"))
			})

			g.Go(func() error {
				// Without the quality check every discovered page would be accepted.
				if classifier == nil {
					l.Warn("discovered ingest off", "reason", "no classifier")
					return nil
				}

				return discovered.Run(ctx, l.WithGroup("discovered"))
			})

			g.Go(func() error {
				// Jev filters the results, and ingest could not fetch the kept ones anyway.
				if classifier == nil {
					l.Warn("search discovery off", "reason", "no classifier")
					return nil
				}

				enabled, err := statsStore.Enabled(ctx, "brave")
				if err != nil {
					return err
				}
				log := l.WithGroup("search")
				return discovery.RunSearch(ctx, &discoveryStore, searcherFor(searcher, searchErr, enabled, log), pages, resultFilter, log, calls)
			})

			return g.Wait()
		})
	})
	if err = g.Wait(); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}

	return nil
}

// researchd runs on the private research worker. The operator CLI never runs a model.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/harness"
	api "github.com/dagulv/kharoborathus/internal/adapter/researchhttp"
	"github.com/dagulv/kharoborathus/internal/adapter/researchstore"
	"github.com/dagulv/kharoborathus/internal/adapter/researchtools"
	"github.com/dagulv/kharoborathus/internal/market"
	rs "github.com/dagulv/kharoborathus/internal/researchserver"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
func run() error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	env := os.Getenv
	addr := env("RESEARCH_LISTEN")
	if addr == "" {
		addr = "127.0.0.1:8790"
	}
	host, _, e := net.SplitHostPort(addr)
	if e != nil || !net.ParseIP(host).IsLoopback() || len(env("RESEARCH_TOKEN")) < 32 {
		return errors.New("loopback and a dedicated research token required")
	}
	data, e := os.ReadFile(env("RESEARCH_PROFILES"))
	if e != nil {
		return e
	}
	var profiles []rs.Profile
	if json.Unmarshal(data, &profiles) != nil {
		return rs.Invalid
	}
	s := &rs.Server{Poll: 5 * time.Second, Deadline: 30 * time.Minute, Discover: env("KHARO_DISCOVERY") == "true", Cases: env("KHARO_LOCAL_CASES") == "true"}
	if s.Profiles, e = rs.Profiles(profiles); e != nil {
		return e
	}
	if value := env("RESEARCH_POLL_DEADLINE"); value != "" {
		if s.Deadline, e = time.ParseDuration(value); e != nil || s.Deadline < time.Second {
			return rs.Invalid
		}
	}
	prod := env("RESEARCH_ENV") == "production"
	if prod && env("RESEARCH_STORAGE") != "s3" {
		return errors.New("production requires S3")
	}
	store, e := researchstore.New(researchstore.Config{Backend: env("RESEARCH_STORAGE"), Root: env("RESEARCH_STORAGE_ROOT"), Endpoint: env("RESEARCH_S3_ENDPOINT"), Region: env("RESEARCH_S3_REGION"), Bucket: env("RESEARCH_S3_BUCKET"), Prefix: env("RESEARCH_S3_PREFIX"), Access: env("RESEARCH_S3_ACCESS_KEY"), Secret: env("RESEARCH_S3_SECRET_KEY")})
	if e != nil {
		return e
	}
	defer store.Close()
	s.Store = store
	if store.Ready(ctx) != nil {
		return errors.New("object store unavailable")
	}
	tools := &researchtools.Client{Path: env("KHARO_MCP"), Session: env("KHARO_ADMIN_SESSION"), Duck: env("KHARO_DUCKDB"), API: env("KHARO_API"), Cases: s.Cases, Discovery: s.Discover}
	if _, e = os.Stat(tools.Duck); e != nil {
		return e
	}
	if _, e = exec.LookPath("duckdb"); e != nil {
		return e
	}
	if e = tools.Connect(ctx); e != nil {
		return errors.New("worker MCP unavailable")
	}
	defer tools.Close()
	s.Tools = tools
	if env("RESEARCH_DRAFT") == "true" {
		path := env("RESEARCH_DSH")
		s.Limit, e = strconv.Atoi(env("RESEARCH_DAILY_LIMIT"))
		if !prod || e != nil || s.Limit <= 0 || !filepath.IsAbs(path) || env("DEEPSEEK_API_KEY") == "" {
			return errors.New("drafts require configured production worker and launch limit")
		}
		if _, e = exec.LookPath(path); e != nil {
			return e
		}
		s.Runner = harness.Runner{API: tools.API, MCP: tools.Path, DSH: path, Key: env("DEEPSEEK_API_KEY")}
	}
	db, e := market.Open(ctx, env("MARKET_DATABASE_URL"))
	if e != nil {
		return errors.New("Market database unavailable")
	}
	defer db.Close()
	s.Queue = market.Sessions{DB: db}
	handler := api.API{Server: s, Token: env("RESEARCH_TOKEN"), Previous: env("RESEARCH_PREVIOUS_TOKEN")}
	httpd := http.Server{Addr: addr, Handler: handler.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 90 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16384}
	l, e := net.Listen("tcp", addr)
	if e != nil {
		return e
	}
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()
	go func() {
		<-ctx.Done()
		shutdown, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		httpd.Shutdown(shutdown)
	}()
	e = httpd.Serve(l)
	cancel()
	<-done
	if errors.Is(e, http.ErrServerClosed) {
		return nil
	}
	return e
}

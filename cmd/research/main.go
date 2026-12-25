package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"os"
	"os/exec"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/coreapi"
	"github.com/dagulv/kharoborathus/internal/adapter/harness"
	"github.com/dagulv/kharoborathus/internal/core/service/research"
	"github.com/dagulv/kharoborathus/internal/market"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
func run() error {
	queries := flag.Bool("queries", false, "read a query array or a queries/history JSON object from stdin and print a draft")
	entity := flag.String("entity", "", "canonical entity key to investigate")
	dailyLimit := flag.Int("daily-limit", 0, "maximum launches across this database per UTC day")
	flag.Parse()
	if (*entity == "") != *queries || *dailyLimit <= 0 {
		return errors.New("supply either -entity or -queries and a positive -daily-limit")
	}
	var prompt []byte
	if *queries {
		var err error
		prompt, err = research.QueryPrompt(os.Stdin)
		if err != nil {
			return err
		}
	}
	r := harness.Runner{API: os.Getenv("KHARO_API"), Key: os.Getenv("DEEPSEEK_API_KEY")}
	if _, err := coreapi.New(r.API); err != nil {
		return err
	}
	if r.Key == "" {
		return errors.New("set DEEPSEEK_API_KEY")
	}
	var err error
	if r.DSH, err = exec.LookPath("dsh"); err != nil {
		return err
	}
	if r.MCP, err = exec.LookPath("kharo-mcp"); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	db, err := market.Open(ctx, os.Getenv("MARKET_DATABASE_URL"))
	if err != nil {
		return err
	}
	defer db.Close()
	if *queries {
		if err = market.ReserveLaunch(ctx, db, *dailyLimit); err != nil {
			return err
		}
		draft, err := r.Run(ctx, prompt)
		if err != nil {
			return err
		}
		if len(draft) == 0 {
			return errors.New("empty draft")
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]string{"unverifiedDraft": string(draft)})
	}
	j, err := market.Claim(ctx, db, *entity, *dailyLimit)
	if errors.Is(err, market.ErrIdle) {
		log.Print(err)
		return nil
	}
	if err != nil {
		return err
	}
	f, err := research.Investigate(ctx, r, j.Evidence)
	if err != nil {
		return err
	}
	if err = market.Complete(ctx, db, j, f); err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(f)
}

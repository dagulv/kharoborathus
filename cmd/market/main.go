package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"os"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/coreapi"
	"github.com/dagulv/kharoborathus/internal/market"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
func run() error {
	reaction := flag.Bool("reaction", false, "read one benchmark quote window from stdin")
	entity := flag.String("entity", "", "list the latest 50 market events for this key instead of syncing")
	pages := flag.Int("pages", 1, "maximum change feed pages per invocation")
	flag.Parse()
	if *pages < 1 {
		return errors.New("pages must be positive")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	db, err := market.Open(ctx, os.Getenv("MARKET_DATABASE_URL"))
	if err != nil {
		return err
	}
	defer db.Close()
	if *reaction {
		return market.ImportReaction(ctx, db, os.Stdin)
	}
	if *entity != "" {
		rows, err := db.Query(ctx, `SELECT jsonb_build_object('revision',revision,'event',evidence,'reaction',reaction,'finding',finding,'completedAt',completed_at,'attempts',attempts)
 FROM market_events WHERE entity=$1 ORDER BY revision DESC LIMIT 50`, *entity)
		if err != nil {
			return err
		}
		defer rows.Close()
		enc := json.NewEncoder(os.Stdout)
		for rows.Next() {
			var data json.RawMessage
			if err = rows.Scan(&data); err != nil {
				return err
			}
			if err = enc.Encode(data); err != nil {
				return err
			}
		}
		return rows.Err()
	}
	api, err := coreapi.New(os.Getenv("KHARO_API"))
	if err != nil {
		return err
	}
	for range *pages {
		n, err := market.Sync(ctx, db, api)
		if err != nil {
			return err
		}
		log.Printf("read %d changes", n)
		if n == 0 {
			break
		}
	}
	return nil
}

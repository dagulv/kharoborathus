package mcp

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type instrument struct {
	Search string `json:"search" jsonschema:"Issuer name or ticker or ISIN or instrument number"`
}
type series struct {
	Instrument int64  `json:"instrument"`
	Through    string `json:"through,omitempty" jsonschema:"Inclusive YYYY-MM-DD date. Excludes undated rows."`
	Limit      int    `json:"limit,omitempty"`
	Offset     int    `json:"offset,omitempty"`
}
type reports struct {
	Series  series `json:"series"`
	Kind    string `json:"kind" jsonschema:"Quarter or Year or R12"`
	Undated bool   `json:"undated,omitempty" jsonschema:"Only rows without a report date"`
}

func marketTools(s *mcp.Server, path string) {
	add(s, "find_instrument", "Resolve a local DuckDB instrument. Confirm ticker and ISIN before using ins_id.", false, func(ctx context.Context, in instrument) (json.RawMessage, error) {
		term := strings.TrimSpace(in.Search)
		if term == "" || len(term) > 120 {
			return nil, invalid
		}
		// Only hex digits enter the SQL literal.
		return duck(ctx, path, fmt.Sprintf(`WITH term AS (SELECT lower(decode(from_hex('%s'))) AS needle)
 SELECT ins_id,name,ticker,isin,sector_id,branch_id,market_id,price_currency,report_currency,source,observed_at
 FROM current_instruments,term WHERE contains(lower(name),needle) OR lower(ticker)=needle OR lower(isin)=needle OR ins_id::varchar=needle
 ORDER BY (lower(ticker)=needle OR lower(isin)=needle OR ins_id::varchar=needle) DESC,ins_id LIMIT 10`, hex.EncodeToString([]byte(term))))
	})
	add(s, "get_fundamentals", "Local reports by provider report date. One row per period, up to 20. Do not combine undated with through. Check currency, units, net sales and observed_at against filings.", false, func(ctx context.Context, in reports) (json.RawMessage, error) {
		switch in.Kind {
		case "Quarter", "Year", "R12":
		default:
			return nil, invalid
		}
		where := "kind='" + in.Kind + "' AND "
		if in.Undated {
			where += "reported_on IS NULL AND "
		}
		return in.Series.read(ctx, path, `SELECT ins_id,source,observed_at,kind,fiscal_year,period,period_end,reported_on,currency,
 revenues,operating_income,eps,free_cash_flow,net_debt,payload FROM reports WHERE `+where,
			" QUALIFY row_number() OVER (PARTITION BY ins_id,kind,fiscal_year,period ORDER BY observed_at DESC,source)=1",
			"reported_on", "fiscal_year DESC,period DESC", 20)
	})
	add(s, "get_prices", "Local daily OHLC and volume, newest first. Up to 100 rows.", false, func(ctx context.Context, in series) (json.RawMessage, error) {
		return in.read(ctx, path, "SELECT ins_id,source,observed_at,day,open,high,low,close,volume FROM prices WHERE ", "", "day", "source", 100)
	})
	add(s, "get_insiders", "Local trades by verification date, up to 50. Empty coverage is inconclusive.", false, func(ctx context.Context, in series) (json.RawMessage, error) {
		return in.read(ctx, path, "SELECT ins_id,source,observed_at,transaction_date,verification_date,transaction_type,shares,price,amount,currency FROM insiders WHERE ", "", "verification_date", "source,ordinal", 50)
	})
}

func (in series) read(ctx context.Context, path, selectSQL, qualify, date, tie string, maxRows int) (json.RawMessage, error) {
	if in.Instrument <= 0 || in.Limit < 0 || in.Limit > maxRows || in.Offset < 0 || in.Offset > 10000 {
		return nil, invalid
	}
	if in.Limit == 0 {
		in.Limit = 10
	}
	sql := selectSQL + fmt.Sprintf("ins_id=%d", in.Instrument)
	if in.Through != "" {
		d, err := time.Parse(time.DateOnly, in.Through)
		if err != nil {
			return nil, invalid
		}
		sql += " AND " + date + " <= DATE '" + d.Format(time.DateOnly) + "'"
	}
	return duck(ctx, path, sql+qualify+fmt.Sprintf(" ORDER BY %s DESC NULLS LAST,%s LIMIT %d OFFSET %d", date, tie, in.Limit, in.Offset))
}

func duck(ctx context.Context, path, sql string) (json.RawMessage, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("expected absolute DuckDB path")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "duckdb", "-readonly", "-safe", "-init", os.DevNull, "-list", "-noheader", path, "SELECT coalesce(to_json(list(rowdata)), '[]') FROM ("+sql+") rowdata")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, errors.New("cannot start DuckDB CLI")
	}
	b, err := io.ReadAll(io.LimitReader(out, (128<<10)+1))
	if err != nil || len(b) > 128<<10 {
		cancel()
	}
	if e := cmd.Wait(); e != nil || err != nil || len(b) > 128<<10 {
		return nil, errors.New("DuckDB read failed or exceeded output limit")
	}
	if !json.Valid(b) {
		return nil, errors.New("invalid DuckDB output")
	}
	return b, nil
}

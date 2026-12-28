package researchserver

import (
	"encoding/json"
	"fmt"
	"time"
)

const reportRows = 20

type pagedSeries struct {
	op, date     string
	limit, years int
}

var paged = []pagedSeries{
	{"get_prices", "day", 100, 5},
	{"get_insiders", "verification_date", 50, 1},
}

func (w *work) series() error {
	if e := w.entity(); e != nil {
		return e
	}
	if w.x.Series == 0 {
		if e := w.reports(); e != nil {
			return e
		}
		w.x.Series++
		return nil
	}
	s := paged[w.x.Series-1]
	done, e := w.page(s)
	if e != nil {
		return e
	}
	if !done {
		w.x.Offset += s.limit
		return nil
	}
	w.x.Offset = 0
	w.x.Series++
	if w.x.Series <= len(paged) {
		return nil
	}
	w.j.Phase = "draft"
	if w.r.LocalCase {
		w.j.Phase = "case"
	}
	return nil
}

func (w *work) reports() error {
	for _, kind := range []string{"Quarter", "Year", "R12"} {
		q := args{"instrument": w.p.Instrument, "through": w.through(), "limit": reportRows}
		var rows []json.RawMessage
		if e := w.call("get_fundamentals", kind, args{"series": q, "kind": kind}, &rows); e != nil {
			return e
		}
		if len(rows) == 0 {
			w.gap(kind + "_missing")
		}
		if len(rows) == reportRows {
			q["offset"], q["limit"] = reportRows, 1
			var older []json.RawMessage
			if e := w.call("get_fundamentals", "", args{"series": q, "kind": kind}, &older); e != nil {
				return e
			}
			if len(older) > 0 {
				w.gap(kind + "_older_rows_omitted")
			}
		}
		// No through: it excludes every undated row.
		var undated []json.RawMessage
		all := args{"instrument": w.p.Instrument, "limit": reportRows}
		if e := w.call("get_fundamentals", "", args{"series": all, "kind": kind, "undated": true}, &undated); e != nil {
			return e
		}
		if len(undated) > 0 {
			w.gap(fmt.Sprintf("undated_reports_%s_%d", kind, len(undated)))
		}
	}
	return nil
}

// page returns true at the end of the series.
func (w *work) page(s pagedSeries) (bool, error) {
	end, e := time.Parse(time.DateOnly, w.through())
	if e != nil {
		return false, fmt.Errorf("err parse cutoff: %w", e)
	}
	bound := end.AddDate(-s.years, 0, 0).Format(time.DateOnly)
	var rows []json.RawMessage
	q := args{"instrument": w.p.Instrument, "through": w.through(), "limit": s.limit, "offset": w.x.Offset}
	if e = w.call(s.op, "", q, &rows); e != nil {
		return false, e
	}
	kept := 0
	for _, b := range rows {
		var r map[string]any
		if e = json.Unmarshal(b, &r); e != nil {
			return false, fmt.Errorf("err decode %s row: %w", s.op, e)
		}
		if d, _ := r[s.date].(string); d <= bound {
			break
		}
		kept++
	}
	if kept == 0 {
		if w.x.Offset == 0 {
			w.gap(s.op + "_missing")
		}
		return true, nil
	}
	b, e := json.Marshal(rows[:kept])
	if e != nil {
		return false, fmt.Errorf("err encode %s page: %w", s.op, e)
	}
	w.x.Evidence[fmt.Sprintf("%s-%04d", s.op, w.x.Offset/s.limit)] = b
	return kept < s.limit, nil
}

func (w *work) rows(prefix string) []json.RawMessage {
	var all []json.RawMessage
	for i := 0; ; i++ {
		var page []json.RawMessage
		if json.Unmarshal(w.x.Evidence[fmt.Sprintf("%s-%04d", prefix, i)], &page) != nil {
			return all
		}
		all = append(all, page...)
	}
}

package researchserver

import (
	"encoding/json"
	"fmt"
	"time"
	_ "time/tzdata" // Deploy images may lack a zone database.
)

var stockholm = func() *time.Location {
	l, e := time.LoadLocation("Europe/Stockholm")
	if e != nil {
		panic(e)
	}
	return l
}()

func day(t time.Time) string { return t.In(stockholm).Format(time.DateOnly) }

func (w *work) through() string {
	if w.r.Cutoff != "" {
		return w.r.Cutoff
	}
	return day(w.j.Created)
}

func (w *work) included(t time.Time) bool { return !t.IsZero() && day(t) <= w.through() }

func (w *work) past() bool { return w.through() < day(w.j.Created) }

// dated keeps, unchanged, the items whose time field is within the cutoff.
func (w *work) dated(list json.RawMessage, field string) (kept []json.RawMessage, late, undated bool, e error) {
	var items []json.RawMessage
	if e = json.Unmarshal(list, &items); e != nil {
		return nil, false, false, fmt.Errorf("err decode %s list: %w", field, e)
	}
	// Saved as [], never null.
	kept = []json.RawMessage{}
	for _, b := range items {
		var item map[string]any
		if e = json.Unmarshal(b, &item); e != nil {
			return nil, false, false, fmt.Errorf("err decode %s item: %w", field, e)
		}
		s, _ := item[field].(string)
		at, err := time.Parse(time.RFC3339, s)
		switch {
		case err != nil || at.IsZero():
			undated = true
		case !w.included(at):
			late = true
		default:
			kept = append(kept, b)
		}
	}
	return kept, late, undated, nil
}

func (w *work) search(kind, field string) error {
	op := "search_" + kind
	var list json.RawMessage
	if e := w.call(op, "", args{"entity": w.p.Company}, &list); e != nil {
		return e
	}
	kept, late, undated, e := w.dated(list, field)
	if e != nil {
		return e
	}
	if late {
		w.gap(kind + "_after_cutoff")
	}
	if undated {
		w.gap(kind + "_undated")
	}
	if w.x.Evidence[op], e = json.Marshal(kept); e != nil {
		return fmt.Errorf("err encode %s: %w", op, e)
	}
	return nil
}

// sources filters the evidence list at o[key] and returns how many are left.
func (w *work) sources(o map[string]json.RawMessage, key string) (int, error) {
	kept, _, _, e := w.dated(o[key], "at")
	if e != nil {
		return 0, e
	}
	if o[key], e = json.Marshal(kept); e != nil {
		return 0, fmt.Errorf("err encode %s: %w", key, e)
	}
	return len(kept), nil
}

// edge saves a relation only if it has a source by the cutoff.
func (w *work) edge(id string) error {
	key, list := "edge-"+id, "evidence"
	var b json.RawMessage
	if e := w.call("get_edge", "", args{"id": id}, &b); e != nil {
		key, list = "private-"+id, "history"
		if e = w.call("get_private_edge", "", args{"id": id}, &b); e != nil {
			w.gap("edge_unavailable")
			return nil
		}
	}
	var o, current map[string]json.RawMessage
	if e := json.Unmarshal(b, &o); e != nil {
		return fmt.Errorf("err decode %s: %w", key, e)
	}
	n, e := w.sources(o, list)
	if e != nil {
		return e
	}
	// Only a private edge nests its live relation.
	if o["current"] != nil {
		if e = json.Unmarshal(o["current"], &current); e != nil {
			return fmt.Errorf("err decode %s current: %w", key, e)
		}
	}
	if current != nil {
		m, e := w.sources(current, "evidence")
		if e != nil {
			return e
		}
		n += m
		if o["current"], e = json.Marshal(current); e != nil {
			return fmt.Errorf("err encode %s current: %w", key, e)
		}
	}
	if n == 0 {
		w.gap("relation_after_cutoff")
		return nil
	}
	if w.x.Evidence[key], e = json.Marshal(o); e != nil {
		return fmt.Errorf("err encode %s: %w", key, e)
	}
	return nil
}

package casework

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dagulv/kharoborathus/internal/core/domain"
)

var ErrInput = errors.New("invalid case request")
var keyPattern = regexp.MustCompile(`^[\pL\pN_-]{1,128}$`)

func Parse(data []byte, now time.Time) (domain.CaseRequest, error) {
	r := domain.CaseRequest{MaxHops: 1, Mode: "local"}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if len(data) > 16384 || !utf8.Valid(data) || !json.Valid(data) || d.Decode(&r) != nil {
		return r, ErrInput
	}
	// Reject duplicate keys (including alternative casing) before a later
	// value can silently change authorization or spend.
	check := json.NewDecoder(bytes.NewReader(data))
	if !strictValue(check, 0) {
		return r, ErrInput
	}
	clean := func(v *string, n int) bool {
		*v = strings.TrimSpace(*v)
		return *v != "" && !strings.ContainsRune(*v, 0) && utf8.RuneCountInString(*v) <= n
	}
	for _, v := range []*string{&r.Company, &r.Debate, &r.Driver, &r.Countercase, &r.Falsifier} {
		if !clean(v, 500) {
			return r, ErrInput
		}
	}
	if !keyPattern.MatchString(r.Company) || len(r.Claims) > 4 || len(r.Thresholds) > 8 {
		return r, ErrInput
	}
	for i := range r.Claims {
		if !clean(&r.Claims[i], 500) {
			return r, ErrInput
		}
	}
	day := func(s string) bool { _, e := time.Parse(time.DateOnly, s); return e == nil && s[:4] != "0000" }
	for i, v := range r.Thresholds {
		if (v.Kind != "confirm" && v.Kind != "sell") || !day(v.Date) || !clean(&r.Thresholds[i].Test, 500) {
			return r, ErrInput
		}
	}
	seen := map[string]bool{}
	slots := map[string]int{"annual": 3, "quarterly": 8}
	for i, v := range r.Periods {
		if seen[v.Kind+v.End] {
			return r, ErrInput
		}
		seen[v.Kind+v.End] = true
		slots[v.Kind]--
		if slots[v.Kind] < 0 || !day(v.End) || !clean(&r.Periods[i].Label, 32) {
			return r, ErrInput
		}
	}

	if r.Mode == "live" {
		if r.KnownAt != "" || r.ValidAt != "" || r.MaxQueries < 1 || r.MaxQueries > 5 {
			return r, ErrInput
		}
	} else if r.Mode != "local" || r.MaxQueries != 0 {
		return r, ErrInput
	}

	if r.MaxHops < 1 || r.MaxHops > 2 {
		return r, ErrInput
	}
	if r.Languages == nil {
		r.Languages = []string{"en", "sv"}
	}
	slices.Sort(r.Languages)
	if len(r.Languages) == 0 || len(r.Languages) > 2 || len(slices.Compact(slices.Clone(r.Languages))) != len(r.Languages) {
		return r, ErrInput
	}
	for _, l := range r.Languages {
		if l != "en" && l != "sv" {
			return r, ErrInput
		}
	}
	if r.KnownAt != "" {
		k, e := time.Parse(time.RFC3339Nano, r.KnownAt)
		if e != nil || k.After(now) || k.Year() < 1 {
			return r, ErrInput
		}
		now = k.UTC().Truncate(time.Microsecond)
		r.KnownAt = now.Format(time.RFC3339Nano)
	}
	if r.ValidAt != "" && (!day(r.ValidAt) || r.ValidAt > now.UTC().Format(time.DateOnly)) {
		return r, ErrInput
	}
	return r, nil
}

func strictValue(d *json.Decoder, depth int) bool {
	if depth > 4 {
		return false
	}
	v, err := d.Token()
	if err != nil || v == nil {
		return false
	}
	delim, ok := v.(json.Delim)
	if !ok {
		return true
	}
	keys := map[string]bool{}
	for d.More() {
		if delim == '{' {
			key, e := d.Token()
			if e != nil {
				return false
			}
			k := strings.ToLower(key.(string))
			if keys[k] {
				return false
			}
			keys[k] = true
		}
		if !strictValue(d, depth+1) {
			return false
		}
	}
	_, err = d.Token()
	return err == nil
}

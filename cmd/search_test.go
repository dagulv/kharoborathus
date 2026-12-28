package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/lib/config"
)

func TestSearcherFor(t *testing.T) {
	brave, err := discovery.NewBrave(&config.Environment{BraveAPIKey: "test-key"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	noSearcher, noKey := discovery.NewBrave(&config.Environment{}, nil)
	if noKey == nil {
		t.Fatal("searcher without a key")
	}

	for _, c := range []struct {
		name    string
		se      discovery.Searcher
		err     error
		enabled bool
		// Empty means search is on and nothing is logged as off.
		reason string
	}{
		{name: "paid search on", se: brave, enabled: true},
		{name: "zero budget", se: brave, reason: "zero budget"},
		{name: "no searcher", se: noSearcher, err: noKey, enabled: true, reason: noKey.Error()},
		{name: "error wins over a searcher", se: brave, err: noKey, enabled: true, reason: noKey.Error()},
		{name: "no searcher and zero budget", se: noSearcher, err: noKey, reason: noKey.Error()},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer

			got := searcherFor(c.se, c.err, c.enabled, slog.New(slog.NewJSONHandler(&out, nil)))

			// A typed nil pointer would not compare equal to nil.
			if c.reason == "" && got != c.se {
				t.Errorf("searcher %v, want %v", got, c.se)
			}
			if c.reason != "" && got != nil {
				t.Errorf("searcher %v, want a nil interface", got)
			}

			off, reasoned := 0, false
			for line := range strings.Lines(out.String()) {
				var r map[string]any
				if err := json.Unmarshal([]byte(line), &r); err != nil {
					t.Fatal(err)
				}
				if r["msg"] != "paid search off" {
					continue
				}
				off++
				for _, v := range r {
					if v == c.reason {
						reasoned = true
					}
				}
			}

			if c.reason == "" && off != 0 {
				t.Errorf("logged as off: %s", out.String())
			}
			if c.reason != "" && (off != 1 || !reasoned) {
				t.Errorf("want one \"paid search off\" with reason %q: %s", c.reason, out.String())
			}
		})
	}
}

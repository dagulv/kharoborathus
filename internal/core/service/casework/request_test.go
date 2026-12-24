package casework

import (
	"bytes"
	"os"
	"reflect"
	"testing"
	"time"
)

func north(t *testing.T) []byte {
	t.Helper()
	b, e := os.ReadFile("testdata/north.json")
	if e != nil {
		t.Fatal(e)
	}
	return bytes.TrimSpace(b)
}
func TestPlan(t *testing.T) {
	b := north(t)
	now := time.Now()
	r, e := Parse(b, now)
	if e != nil || r.Mode != "local" || len(r.Languages) != 2 {
		t.Fatal(r, e)
	}
	q := Questions(r)
	if len(q) < 15 || !reflect.DeepEqual(q, Questions(r)) {
		t.Fatal(q)
	}
	sections := map[string]bool{}
	for _, v := range q {
		sections[v.Section] = true
	}
	if len(sections) != 9 {
		t.Fatal(sections)
	}
	for _, tail := range []string{`"unknown":1`, "\"mode\":\"live\"", "\"maxQueries\":3", "\"languages\":[\"de\"]", "\"validAt\":\"2999-01-01\"", "\"mode\":\"live\",\"maxQueries\":1,\"validAt\":\"2020-01-01\""} {
		if _, e := Parse([]byte(string(b[:len(b)-1])+","+tail+"}"), now); e == nil {
			t.Error(tail)
		}
	}
}
func TestStrictBounds(t *testing.T) {
	b := north(t)
	for _, tail := range []string{`"maxHops":0`, `"periods":[{"kind":"annual","label":"A","end":"2025-01-01"},{"kind":"annual","label":"B","end":"2025-01-01"}]`, `"mode":"live","mode":"local"`} {
		if _, e := Parse([]byte(string(b[:len(b)-1])+","+tail+"}"), time.Now()); e == nil {
			t.Error(tail)
		}
	}
}

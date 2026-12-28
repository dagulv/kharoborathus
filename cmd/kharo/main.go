package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"

	api "github.com/dagulv/kharoborathus/internal/adapter/researchhttp"
	rs "github.com/dagulv/kharoborathus/internal/researchserver"
	"github.com/google/uuid"
)

func main() {
	if len(os.Args) < 3 || os.Args[1] != "research" {
		log.Fatal("kharo research COMPANY [--key KEY] [--discover] [--case] [--draft] [--cutoff YYYY-MM-DD] or kharo research status|cancel|resume|result|artifact ID")
	}
	c := api.Client{Base: os.Getenv("RESEARCH_URL"), Token: os.Getenv("RESEARCH_TOKEN")}
	op := os.Args[2]
	var t api.Target
	var r rs.Request
	switch op {
	case "status", "result", "resume", "cancel", "artifact":
		if len(os.Args) < 4 {
			log.Fatal("missing session id")
		}
		t.ID = os.Args[3]
		flag.IntVar(&t.Cursor, "cursor", 0, "page cursor")
		flag.StringVar(&t.Artifact, "artifact", "", "artifact id")
		flag.CommandLine.Parse(os.Args[4:])
	default:
		r.Company = op
		op = "submit"
		flag.StringVar(&r.Key, "key", "", "request key")
		flag.BoolVar(&r.Discover, "discover", false, "allow paid discovery")
		flag.BoolVar(&r.Draft, "draft", false, "allow paid server draft")
		flag.BoolVar(&r.LocalCase, "case", false, "local case")
		flag.StringVar(&r.Cutoff, "cutoff", "", "inclusive YYYY-MM-DD")
		flag.CommandLine.Parse(os.Args[3:])
		if r.Key == "" {
			r.Key = uuid.NewString()
			dir, e := os.UserConfigDir()
			if e != nil {
				log.Fatal(e)
			}
			dir = filepath.Join(dir, "kharo")
			if e = os.MkdirAll(dir, 0700); e != nil {
				log.Fatal(e)
			}
			if e = os.WriteFile(filepath.Join(dir, r.Key), []byte(r.Key), 0600); e != nil {
				log.Fatal(e)
			}
		}
		cutoff := ""
		if r.Cutoff != "" {
			cutoff = " --cutoff " + r.Cutoff
		}
		fmt.Fprintf(os.Stderr, "key=%s discovery=%t case=%t draft=%t%s\n", r.Key, r.Discover, r.LocalCase, r.Draft, cutoff)
	}
	if flag.NArg() != 0 {
		log.Fatal("unexpected arguments")
	}
	b, e := c.Call(context.Background(), op, t, &r)
	if e != nil {
		log.Fatal(e)
	}
	fmt.Print(string(b))
	if missingDraft(b) {
		fmt.Fprintln(os.Stderr, "draft missing: evidence only, use a new --key for another draft")
	}
}

// missingDraft reads a status response, or a result response with the status under session.
func missingDraft(b []byte) bool {
	var r struct {
		rs.Summary
		Session rs.Summary `json:"session"`
	}
	if json.Unmarshal(b, &r) != nil {
		return false
	}
	return slices.Contains(r.Gaps, "draft_unavailable") || slices.Contains(r.Session.Gaps, "draft_unavailable")
}

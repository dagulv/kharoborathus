package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"

	api "github.com/dagulv/kharoborathus/internal/adapter/researchhttp"
	rs "github.com/dagulv/kharoborathus/internal/researchserver"
	"github.com/google/uuid"
)

func main() {
	if len(os.Args) < 3 || os.Args[1] != "research" {
		log.Fatal("kharo research COMPANY [--key KEY] [--discover] [--case] [--draft] or kharo research status|cancel|resume|result|artifact ID")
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
		fmt.Fprintf(os.Stderr, "key=%s discovery=%t case=%t draft=%t\n", r.Key, r.Discover, r.LocalCase, r.Draft)
	}
	if flag.NArg() != 0 {
		log.Fatal("unexpected arguments")
	}
	b, e := c.Call(context.Background(), op, t, &r)
	if e != nil {
		log.Fatal(e)
	}
	fmt.Print(string(b))
}

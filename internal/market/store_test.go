package market

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dagulv/kharoborathus/internal/adapter/coreapi"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
)

const eventID = "00000000-0000-4000-8000-000000000001"

func TestProjection(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, dbtest.Empty(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/changes" {
			switch r.URL.Query().Get("after") {
			case "0":
				fmt.Fprintf(w, `{"changes":[{"id":"1","kind":"event","data":{"id":"%s"}},{"id":"2","kind":"event_post","data":{"eventId":"%s"}}],"cursor":"2"}`, eventID, eventID)
			case "3":
				fmt.Fprint(w, `{"changes":[{"id":"4","kind":"post","data":{"id":"p"}}],"cursor":"4"}`)
			case "2", "4":
				var n int
				fmt.Sscan(r.URL.Query().Get("after"), &n)
				n++
				fmt.Fprintf(w, `{"changes":[{"id":"%d","kind":"event","data":{"id":"%s"}}],"cursor":"%d"}`, n, eventID, n)
			default:
				http.Error(w, "bad cursor", 400)
			}
			return
		}
		if r.URL.Path != "/events/"+eventID {
			http.NotFound(w, r)
			return
		}
		var pos int
		if err := db.QueryRow(r.Context(), "SELECT pos FROM market_cursor").Scan(&pos); err != nil {
			t.Error(err)
		}
		if pos == 4 {
			http.NotFound(w, r)
			return
		}
		title := "original"
		if pos == 3 {
			title = "revised"
		}
		fmt.Fprintf(w, `{"id":"%s","entity":"cars","entityId":"00000000-0000-4000-8000-000000000002","startedAt":"2026-01-02T10:00:00Z","action":"earnings","posts":[{"id":"p","title":"%s"}]}`, eventID, title)
	}))
	defer srv.Close()
	api, _ := coreapi.New(srv.URL)
	syncPage := func() {
		t.Helper()
		if _, err := Sync(ctx, db, api); err != nil {
			t.Fatal(err)
		}
	}
	syncPage()
	const quotes = `{"eventId":"00000000-0000-4000-8000-000000000001","entityId":"00000000-0000-4000-8000-000000000002","instrument":"ABC","benchmark":"INDEX","source":"fixture","before":"2026-01-01T10:00:00Z","after":"2026-01-03T10:00:00Z","stockStart":100,"stockEnd":105,"indexStart":200,"indexEnd":204}`
	if err := ImportReaction(ctx, db, strings.NewReader(strings.Replace(quotes, "000002", "000003", 1))); err == nil {
		t.Fatal("wrong entity accepted")
	}
	if err := ImportReaction(ctx, db, strings.NewReader(quotes)); err != nil {
		t.Fatal(err)
	}
	old, err := Claim(ctx, db, "cars", 1)
	if err != nil || old.Revision != 2 || old.Evidence.Reaction == nil || math.Abs(old.Evidence.Reaction.AbnormalReturn-.03) > 1e-10 {
		t.Fatal(old, err)
	}
	syncPage()
	if _, err = Claim(ctx, db, "cars", 2); !errors.Is(err, ErrIdle) {
		t.Fatal(err)
	}
	syncPage()
	if err = Complete(ctx, db, old, map[string]string{"summary": "stale"}); err == nil {
		t.Fatal("stale claim accepted")
	}
	if _, err = Claim(ctx, db, "cars", 1); !errors.Is(err, ErrIdle) {
		t.Fatal("limit ignored", err)
	}
	j, err := Claim(ctx, db, "cars", 2)
	if err != nil || j.Evidence.Posts[0].Title != "revised" {
		t.Fatal(j, err)
	}
	if err = Complete(ctx, db, j, json.RawMessage(`{"summary":"ok"}`)); err != nil {
		t.Fatal(err)
	}
	if err = Complete(ctx, db, j, struct{}{}); err == nil {
		t.Fatal("replayed completion")
	}
	syncPage()
	var count int
	if err = db.QueryRow(ctx, "SELECT count(*) FROM market_events").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
	if _, err = Sync(ctx, db, api); err == nil {
		t.Fatal("failed page accepted")
	}
}

func TestStandaloneAllowance(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, dbtest.Empty(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = ReserveLaunch(ctx, db, 1); err != nil {
		t.Fatal(err)
	}
	if err = ReserveLaunch(ctx, db, 1); !errors.Is(err, ErrIdle) {
		t.Fatal(err)
	}
}

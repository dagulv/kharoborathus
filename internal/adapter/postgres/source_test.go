package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/jackc/pgx/v5"
)

func TestListAdminSources(t *testing.T) {
	db := dbtest.New(t)
	ctx := context.Background()

	domainID, live := seedSource(t, db, "https://a.example", "https://a.example/feed")
	_, deleted := seedSource(t, db, "https://a.example", "https://a.example/old")

	if _, err := db.Exec(ctx, `UPDATE sources SET deleted_at = now() WHERE id = $1`, deleted); err != nil {
		t.Fatal(err)
	}

	seedPost(t, db, live, domainID, "https://a.example/1", "en", "One", nil, "1 day", "0")
	seedPost(t, db, live, domainID, "https://a.example/2", "en", "Two", nil, "3 days", "0")

	s := NewSourceStore(db)

	got, err := s.ListAdminSources(ctx, false)
	if err != nil {
		t.Fatal(err)
	}

	if len(got) != 1 || got[0].ID != live || got[0].DomainURL != "https://a.example" || got[0].PostCount != 2 || got[0].LastPostedAt == nil || got[0].DeletedAt != nil {
		t.Fatalf("got %+v", got)
	}

	all, err := s.ListAdminSources(ctx, true)
	if err != nil || len(all) != 2 {
		t.Fatalf("with deleted: %d, %v", len(all), err)
	}

	// Newest first.
	if all[0].ID != deleted || all[0].DeletedAt == nil || all[1].PostCount != 2 {
		t.Errorf("with deleted: %+v", all)
	}
}

func TestCreateSource(t *testing.T) {
	db := dbtest.New(t)
	ctx := context.Background()
	s := NewSourceStore(db)

	in := domain.NewSource{URL: "https://www.Example.com/news", Adapter: "rss", ListingURL: "https://example.com/feed", Rate: 15, Lang: "sv"}

	id, err := s.CreateSource(ctx, in)
	if err != nil {
		t.Fatal(err)
	}

	var base, adapter, lang string
	var enabled bool
	var rate int
	if err := db.QueryRow(ctx, `
		SELECT d.base_url, s.adapter, s.enabled, s.rate, s.lang FROM sources s JOIN domains d ON d.id = s.domain_id WHERE s.id = $1
		`, id).Scan(&base, &adapter, &enabled, &rate, &lang); err != nil {
		t.Fatal(err)
	}

	if base != "https://example.com" || adapter != "rss" || !enabled || rate != 15 || lang != "sv" {
		t.Errorf("got %s %s %v %d %s", base, adapter, enabled, rate, lang)
	}

	if _, err := s.CreateSource(ctx, in); !errors.Is(err, domain.ErrSourceExists) {
		t.Errorf("duplicate: %v", err)
	}

	if _, err := db.Exec(ctx, `UPDATE sources SET deleted_at = now(), enabled = false WHERE url = $1`, in.ListingURL); err != nil {
		t.Fatal(err)
	}

	if again, err := s.CreateSource(ctx, in); err != nil || again == id {
		t.Errorf("after delete: %s, %v", again, err)
	}
}

func TestReviewSource(t *testing.T) {
	db := dbtest.New(t)
	ctx := context.Background()
	s := NewSourceStore(db)

	_, keep := seedSource(t, db, "https://a.example", "https://a.example/feed")
	_, disable := seedSource(t, db, "https://a.example", "https://a.example/other")
	_, approve := seedSource(t, db, "https://a.example", "https://a.example/proposed")

	if _, err := db.Exec(ctx, `UPDATE sources SET enabled = true, status = 'flagged'`); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(ctx, `UPDATE sources SET enabled = false, status = 'proposed' WHERE id = $1`, approve); err != nil {
		t.Fatal(err)
	}

	if was, err := s.ReviewSource(ctx, keep, true); err != nil || was != domain.StatusFlagged {
		t.Fatalf("keep: %s, %v", was, err)
	}

	if was, err := s.ReviewSource(ctx, disable, false); err != nil || was != domain.StatusFlagged {
		t.Fatalf("disable: %s, %v", was, err)
	}

	if was, err := s.ReviewSource(ctx, approve, true); err != nil || was != domain.StatusProposed {
		t.Fatalf("approve: %s, %v", was, err)
	}

	for id, want := range map[string]struct {
		status  string
		enabled bool
	}{keep: {"active", true}, disable: {"flagged", false}, approve: {"active", true}} {
		var status string
		var enabled bool
		if err := db.QueryRow(ctx, `SELECT status, enabled FROM sources WHERE id = $1`, id).Scan(&status, &enabled); err != nil {
			t.Fatal(err)
		}

		if status != want.status || enabled != want.enabled {
			t.Errorf("%s: %s %v", id, status, enabled)
		}
	}

	for _, id := range []string{"00000000-0000-0000-0000-000000000000", "nope"} {
		if _, err := s.ReviewSource(ctx, id, true); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%s: %v", id, err)
		}
	}
}

func TestCreateSourceRecords(t *testing.T) {
	db := dbtest.New(t)
	ctx := context.Background()
	s := NewSourceStore(db)

	in := domain.NewSource{URL: "https://www.Example.com/news", Adapter: "rss", ListingURL: "https://example.com/feed", Rate: 15, Lang: "sv"}

	id, err := s.CreateSource(ctx, in)
	if err != nil {
		t.Fatal(err)
	}

	c := one(t, changesOf(t, db, domain.ChangeSource, id), "created source")

	if c.Op != domain.OpCreated {
		t.Errorf("op = %q, want %s", c.Op, domain.OpCreated)
	}

	data := dataOf(t, c)

	if data["id"] != id || data["url"] != in.ListingURL || data["domainUrl"] != "https://example.com" {
		t.Errorf("data id, url, domainUrl = %v, %v, %v, want %s, %s, https://example.com", data["id"], data["url"], data["domainUrl"], id, in.ListingURL)
	}

	if data["domainId"] == nil || data["domainId"] == "" || data["createdAt"] == nil {
		t.Errorf("data domainId, createdAt = %v, %v, want both set", data["domainId"], data["createdAt"])
	}

	if data["enabled"] != true || data["status"] != "active" || data["trusted"] != true || data["origin"] != "manual" {
		t.Errorf("data enabled, status, trusted, origin = %v, %v, %v, %v, want true, active, true, manual", data["enabled"], data["status"], data["trusted"], data["origin"])
	}

	if _, err := s.CreateSource(ctx, in); !errors.Is(err, domain.ErrSourceExists) {
		t.Fatalf("duplicate: %v", err)
	}

	if n := countChanges(t, db, domain.ChangeSource); n != 1 {
		t.Errorf("source changes = %d, want 1, a refused duplicate records nothing", n)
	}
}

func TestCreateProposedRecords(t *testing.T) {
	db := dbtest.New(t)
	ctx := context.Background()
	s := NewSourceStore(db)

	domainID, from := seedSource(t, db, "https://a.example", "https://a.example/feed")
	postID := seedPost(t, db, from, domainID, "https://a.example/1", "en", "One", nil, "1 day", "0")

	id, err := s.CreateProposed(ctx, domainID, "https://a.example/found", postID)
	if err != nil {
		t.Fatal(err)
	}

	c := one(t, changesOf(t, db, domain.ChangeSource, id), "proposed source")

	if c.Op != domain.OpCreated {
		t.Errorf("op = %q, want %s", c.Op, domain.OpCreated)
	}

	data := dataOf(t, c)

	if data["id"] != id || data["url"] != "https://a.example/found" || data["domainId"] != domainID || data["domainUrl"] != "https://a.example" {
		t.Errorf("data id, url, domainId, domainUrl = %v, %v, %v, %v", data["id"], data["url"], data["domainId"], data["domainUrl"])
	}

	if data["enabled"] != true || data["status"] != domain.StatusProposed || data["trusted"] != false || data["origin"] != "discovered" {
		t.Errorf("data enabled, status, trusted, origin = %v, %v, %v, %v, want true, proposed, false, discovered", data["enabled"], data["status"], data["trusted"], data["origin"])
	}

	if n := countChanges(t, db, domain.ChangeSource); n != 1 {
		t.Errorf("source changes = %d, want 1", n)
	}
}

func TestReviewSourceRecords(t *testing.T) {
	db := dbtest.New(t)
	ctx := context.Background()
	s := NewSourceStore(db)

	domainID, flaggedOff := seedSource(t, db, "https://a.example", "https://a.example/feed")
	_, flaggedOn := seedSource(t, db, "https://a.example", "https://a.example/other")

	// Flagged sources keep running until reviewed, so they are enabled.
	if _, err := db.Exec(ctx, `UPDATE sources SET enabled = true, status = 'flagged'`); err != nil {
		t.Fatal(err)
	}

	postID := seedPost(t, db, flaggedOff, domainID, "https://a.example/1", "en", "One", nil, "1 day", "0")

	// Proposed sources come from CreateProposed, which leaves them enabled.
	proposed, err := s.CreateProposed(ctx, domainID, "https://a.example/found", postID)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.ReviewSource(ctx, flaggedOff, false); err != nil {
		t.Fatal(err)
	}

	off := one(t, changesOf(t, db, domain.ChangeSource, flaggedOff), "disabled source")

	if off.Op != domain.OpUpdated {
		t.Errorf("disable op = %q, want %s", off.Op, domain.OpUpdated)
	}

	data := dataOf(t, off)

	if data["id"] != flaggedOff || data["enabled"] != false || data["status"] != "flagged" || data["trusted"] != false || data["origin"] != "manual" {
		t.Errorf("disabled data id, enabled, status, trusted, origin = %v, %v, %v, %v, %v, want %s, false, flagged, false, manual", data["id"], data["enabled"], data["status"], data["trusted"], data["origin"], flaggedOff)
	}

	if _, err := s.ReviewSource(ctx, flaggedOn, true); err != nil {
		t.Fatal(err)
	}

	on := one(t, changesOf(t, db, domain.ChangeSource, flaggedOn), "kept source")

	if on.Op != domain.OpUpdated {
		t.Errorf("keep op = %q, want %s", on.Op, domain.OpUpdated)
	}

	data = dataOf(t, on)

	if data["enabled"] != true || data["status"] != "active" || data["trusted"] != true || data["origin"] != "manual" {
		t.Errorf("kept data enabled, status, trusted, origin = %v, %v, %v, %v, want true, active, true, manual", data["enabled"], data["status"], data["trusted"], data["origin"])
	}

	if _, err := s.ReviewSource(ctx, proposed, true); err != nil {
		t.Fatal(err)
	}

	changes := changesOf(t, db, domain.ChangeSource, proposed)
	if len(changes) != 2 || changes[0].Op != domain.OpCreated || changes[1].Op != domain.OpUpdated {
		t.Fatalf("proposed source changes = %+v, want created then updated", changes)
	}

	if data := dataOf(t, changes[0]); data["trusted"] != false {
		t.Errorf("created trusted = %v, want false", data["trusted"])
	}

	data = dataOf(t, changes[1])

	if data["enabled"] != true || data["status"] != "active" || data["trusted"] != true || data["origin"] != "discovered" {
		t.Errorf("approved data enabled, status, trusted, origin = %v, %v, %v, %v, want true, active, true, discovered", data["enabled"], data["status"], data["trusted"], data["origin"])
	}

	before := countChanges(t, db, domain.ChangeSource)

	for _, id := range []string{"00000000-0000-0000-0000-000000000000", "nope"} {
		if _, err := s.ReviewSource(ctx, id, true); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("%s: %v", id, err)
		}
	}

	if n := countChanges(t, db, domain.ChangeSource); n != before {
		t.Errorf("source changes = %d, want %d, a missing source records nothing", n, before)
	}
}

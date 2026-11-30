package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/jackc/pgx/v5"
)

func tagDB(t *testing.T) (*database.Database, TagStore) {
	db := dbtest.New(t)

	for _, q := range []string{
		`INSERT INTO tags (key) VALUES ('acquisition'), ('contract')`,
		`INSERT INTO tags (key, enabled) VALUES ('layoffs', false)`,
		`INSERT INTO tags (key, status) VALUES ('new_factory', 'proposed')`,
		`INSERT INTO tags (key, status, enabled) VALUES ('ipo', 'proposed', false)`,
		`INSERT INTO tag_terms (key, lang, term) VALUES ('acquisition', 'sv', 'förvärv'), ('acquisition', 'sv', 'uppköp'), ('acquisition', 'en', 'acquisition')`,
		`INSERT INTO tag_aliases (alias, key) VALUES ('takeover', 'acquisition')`,
	} {
		if _, err := db.Exec(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}

	return db, NewTagStore(db)
}

func TestTagKeys(t *testing.T) {
	_, s := tagDB(t)

	keys, err := s.TagKeys(context.Background())
	if want := []string{"acquisition", "contract", "layoffs", "ipo", "new_factory"}; err != nil || !slices.Equal(keys, want) {
		t.Errorf("got %v, %v", keys, err)
	}
}

func TestClassifiableTags(t *testing.T) {
	db, s := tagDB(t)
	ctx := context.Background()

	for _, q := range []string{
		`INSERT INTO categories (key) VALUES ('deals')`,
		`INSERT INTO categories (key, enabled) VALUES ('macro', false)`,
		`INSERT INTO category_tags (category, tag) VALUES ('deals', 'acquisition'), ('macro', 'acquisition')`,
		`INSERT INTO tags (key, status, created_at) VALUES ('old_factory', 'proposed', now() - interval '40 days'), ('old_carried', 'proposed', now() - interval '40 days')`,
		`INSERT INTO domains (base_url) VALUES ('https://a.example')`,
		`INSERT INTO sources (domain_id, adapter, url) SELECT id, 'rss', 'https://a.example/feed' FROM domains`,
		`INSERT INTO posts (source_id, url, lang, domain_id, title, short_content, content, tags)
		SELECT s.id, 'https://a.example/1', 'sv', s.domain_id, 't', 's', 'c', '{old_carried}' FROM sources s`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	tags, err := s.ClassifiableTags(ctx, "sv")
	if err != nil {
		t.Fatal(err)
	}

	got := make(map[string]domain.Tag, len(tags))
	keys := make([]string, 0, len(tags))

	for _, tag := range tags {
		got[tag.Key] = tag
		keys = append(keys, tag.Key)
	}

	if want := []string{"acquisition", "contract", "new_factory", "old_carried"}; !slices.Equal(keys, want) {
		t.Fatalf("keys %v, want %v", keys, want)
	}

	acq := got["acquisition"]
	if acq.Status != domain.StatusActive || acq.Type != "quality" || !slices.Equal(acq.Terms, []string{"förvärv", "uppköp"}) || !slices.Equal(acq.Categories, []string{"deals"}) {
		t.Errorf("acquisition %+v", acq)
	}

	if c := got["contract"]; len(c.Terms) != 0 || c.Categories == nil || len(c.Categories) != 0 {
		t.Errorf("contract %+v", c)
	}

	if got["new_factory"].Status != domain.StatusProposed || got["old_carried"].Status != domain.StatusProposed {
		t.Errorf("proposed statuses %+v %+v", got["new_factory"], got["old_carried"])
	}
}

func TestSaveProposals(t *testing.T) {
	db, s := tagDB(t)
	ctx := context.Background()

	save := func(lang string, ps ...Proposal) []string {
		var keys []string

		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) (err error) {
			keys, err = s.SaveProposals(ctx, tx, lang, ps)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		return keys
	}

	keys := save("sv",
		Proposal{Key: "share_buyback", Term: "återköp"},
		Proposal{Key: "new_factory", Term: "ny fabrik"},
		Proposal{Key: "acquisition", Term: "köp"},
		Proposal{Key: "takeover", Term: "övertagande"},
		Proposal{Key: "share_buyback", Term: "återköp"},
		Proposal{Key: "ipo", Term: "börsnotering"},
	)

	if want := []string{"share_buyback", "new_factory"}; !slices.Equal(keys, want) {
		t.Errorf("keys %v", keys)
	}

	count := func(q string, args ...any) (n int) {
		if err := db.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	if n := count(`SELECT count(*) FROM tags WHERE key = 'share_buyback' AND status = 'proposed'`); n != 1 {
		t.Errorf("proposed tag rows %d", n)
	}

	if n := count(`SELECT count(*) FROM tag_terms WHERE (key, lang, term) IN (('share_buyback', 'sv', 'återköp'), ('new_factory', 'sv', 'ny fabrik'))`); n != 2 {
		t.Errorf("proposed terms %d", n)
	}

	if n := count(`SELECT count(*) FROM tag_terms WHERE key = 'acquisition'`); n != 3 {
		t.Errorf("active tag terms %d", n)
	}

	if n := count(`SELECT count(*) FROM tags WHERE key = 'takeover'`); n != 0 {
		t.Errorf("alias became a tag")
	}

	if keys := save("", Proposal{Key: "dividend", Term: "utdelning"}); !slices.Equal(keys, []string{"dividend"}) || count(`SELECT count(*) FROM tag_terms WHERE key = 'dividend'`) != 0 {
		t.Errorf("empty lang: keys %v", keys)
	}
}

func TestSaveProposalsConcurrent(t *testing.T) {
	db, s := tagDB(t)
	ctx := context.Background()

	txA, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer txA.Rollback(ctx)

	if _, err := s.SaveProposals(ctx, txA, "sv", []Proposal{{Key: "dividend", Term: "utdelning"}}); err != nil {
		t.Fatal(err)
	}

	type result struct {
		keys []string
		err  error
	}

	done := make(chan result)

	go func() {
		var r result
		r.err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) (err error) {
			r.keys, err = s.SaveProposals(ctx, tx, "sv", []Proposal{{Key: "dividend", Term: "utdelning"}})
			return err
		})
		done <- r
	}()

	time.Sleep(200 * time.Millisecond)

	if err := txA.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	if r := <-done; r.err != nil || !slices.Equal(r.keys, []string{"dividend"}) {
		t.Errorf("b: keys %v, %v", r.keys, r.err)
	}
}

func TestSaveProposalCategories(t *testing.T) {
	db, s := tagDB(t)
	ctx := context.Background()

	for _, q := range []string{
		`INSERT INTO categories (key) VALUES ('energy'), ('automotive')`,
		`INSERT INTO categories (key, enabled) VALUES ('macro', false)`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	save := func(p Proposal) {
		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			_, err := s.SaveProposals(ctx, tx, "sv", []Proposal{p})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	cats := func(tag string) []string {
		rows, err := db.Query(ctx, `SELECT category FROM category_tags WHERE tag = $1 ORDER BY category`, tag)
		if err != nil {
			t.Fatal(err)
		}

		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}

		return got
	}

	save(Proposal{Key: "solid_state_battery", Categories: []string{"energy", "automotive", "macro", "nope"}})

	if got := cats("solid_state_battery"); !slices.Equal(got, []string{"automotive", "energy"}) {
		t.Errorf("created: %v", got)
	}

	save(Proposal{Key: "solid_state_battery", Categories: []string{"macro"}})

	if got := cats("solid_state_battery"); !slices.Equal(got, []string{"automotive", "energy"}) {
		t.Errorf("second save: %v", got)
	}

	if _, err := db.Exec(ctx, `DELETE FROM category_tags WHERE tag = 'solid_state_battery'`); err != nil {
		t.Fatal(err)
	}

	save(Proposal{Key: "solid_state_battery", Categories: []string{"energy"}})

	if got := cats("solid_state_battery"); len(got) != 0 {
		t.Errorf("cleared: %v", got)
	}

	save(Proposal{Key: "new_factory", Categories: []string{"energy"}})
	save(Proposal{Key: "takeover", Categories: []string{"energy"}})

	if got := append(cats("new_factory"), cats("acquisition")...); len(got) != 0 {
		t.Errorf("existing tags: %v", got)
	}
}

func TestPromoteTags(t *testing.T) {
	db, s := tagDB(t)
	ctx := context.Background()

	n := 0

	post := func(tag string, site int, enabled bool, ageDays int) {
		t.Helper()

		n++

		if _, err := db.Exec(ctx, `
			WITH d AS (
				INSERT INTO domains (base_url) VALUES ($1) ON CONFLICT (base_url) DO UPDATE SET base_url = EXCLUDED.base_url RETURNING id
			), s AS (
				INSERT INTO sources (domain_id, adapter, url, enabled) SELECT id, 'rss', $1 || '/feed', $3 FROM d RETURNING id, domain_id
			)
			INSERT INTO posts (source_id, url, lang, domain_id, title, short_content, content, tags, created_at)
			SELECT id, $2, 'sv', domain_id, 't', 's', 'c', ARRAY[$4]::text[], now() - make_interval(days => $5) FROM s
			`, fmt.Sprintf("https://d%d.example", site), fmt.Sprintf("https://d%d.example/%d", site, n), enabled, tag, ageDays); err != nil {
			t.Fatal(err)
		}
	}

	for _, key := range []string{"promote_ok", "two_domains", "four_posts", "disabled_source", "old_post"} {
		if _, err := db.Exec(ctx, `INSERT INTO tags (key, status) VALUES ($1, 'proposed')`, key); err != nil {
			t.Fatal(err)
		}
	}

	for i := range 5 {
		post("promote_ok", i%3, true, 0)
		post("two_domains", i%2, true, 0)
		post("acquisition", i%3, true, 0)
		post("unknown", i%3, true, 0)
	}

	for i := range 4 {
		post("four_posts", i%3, true, 0)
		post("disabled_source", i%3, true, 0)
		post("old_post", i%3, true, 0)
	}

	post("disabled_source", 2, false, 0)
	post("old_post", 2, true, 31)

	var promoted []string

	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) (err error) {
		promoted, err = s.PromoteTags(ctx, tx, []string{"two_domains", "promote_ok", "four_posts", "disabled_source", "old_post", "acquisition", "unknown", "promote_ok"})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if want := []string{"promote_ok"}; !slices.Equal(promoted, want) {
		t.Errorf("promoted %v, want %v", promoted, want)
	}

	rows, err := db.Query(ctx, `SELECT key FROM tags WHERE status = 'proposed' ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}

	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}

	if want := []string{"disabled_source", "four_posts", "ipo", "new_factory", "old_post", "two_domains"}; !slices.Equal(left, want) {
		t.Errorf("still proposed %v, want %v", left, want)
	}
}

func countChanges(t *testing.T, db *database.Database, kind string) int {
	t.Helper()

	var n int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM changes WHERE kind = $1 AND pos IS NOT NULL`, kind).Scan(&n); err != nil {
		t.Fatalf("err count %s changes: %v", kind, err)
	}

	return n
}

func TestSaveProposalsRecords(t *testing.T) {
	db, s := tagDB(t)
	ctx := context.Background()

	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		_, err := s.SaveProposals(ctx, tx, "sv", []Proposal{
			{Key: "share_buyback", Term: "återköp"},
			{Key: "share_buyback", Term: "återköp"},
			{Key: "new_factory", Term: "ny fabrik"},
			{Key: "acquisition", Term: "köp"},
			{Key: "takeover", Term: "övertagande"},
			{Key: "ipo", Term: "börsnotering"},
		})

		return err
	}); err != nil {
		t.Fatal(err)
	}

	c := one(t, changesOf(t, db, domain.ChangeTag, "share_buyback"), "new tag")

	if c.Op != domain.OpCreated {
		t.Errorf("op = %q, want %s", c.Op, domain.OpCreated)
	}

	data := dataOf(t, c)

	if data["key"] != "share_buyback" || data["status"] != domain.StatusProposed {
		t.Errorf("data key, status = %v, %v, want share_buyback, proposed", data["key"], data["status"])
	}

	if n := countChanges(t, db, domain.ChangeTag); n != 1 {
		t.Errorf("tag changes = %d, want 1, existing keys and aliases record nothing", n)
	}
}

func TestPromoteTagsRecords(t *testing.T) {
	db, s := tagDB(t)
	ctx := context.Background()

	for _, key := range []string{"promote_ok", "stays_proposed"} {
		if _, err := db.Exec(ctx, `INSERT INTO tags (key, status) VALUES ($1, 'proposed')`, key); err != nil {
			t.Fatal(err)
		}
	}

	for i := range 5 {
		site := fmt.Sprintf("https://p%d.example", i%3)
		domainID, sourceID := seedSource(t, db, site, fmt.Sprintf("%s/feed%d", site, i))

		if _, err := db.Exec(ctx, `UPDATE sources SET enabled = true, status = 'active' WHERE id = $1`, sourceID); err != nil {
			t.Fatal(err)
		}

		seedPost(t, db, sourceID, domainID, fmt.Sprintf("%s/%d", site, i), "sv", "t", []string{"promote_ok"}, "0", "0")
	}

	domainID, sourceID := seedSource(t, db, "https://q.example", "https://q.example/feed")
	seedPost(t, db, sourceID, domainID, "https://q.example/1", "sv", "t", []string{"stays_proposed"}, "0", "0")

	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		_, err := s.PromoteTags(ctx, tx, []string{"promote_ok", "stays_proposed", "acquisition"})

		return err
	}); err != nil {
		t.Fatal(err)
	}

	c := one(t, changesOf(t, db, domain.ChangeTag, "promote_ok"), "promoted tag")

	if c.Op != domain.OpUpdated {
		t.Errorf("op = %q, want %s", c.Op, domain.OpUpdated)
	}

	if status := dataOf(t, c)["status"]; status != domain.StatusActive {
		t.Errorf("data status = %v, want active", status)
	}

	if n := countChanges(t, db, domain.ChangeTag); n != 1 {
		t.Errorf("tag changes = %d, want 1, tags that stay proposed or are active record nothing", n)
	}
}

func TestSetTagEnabledRecords(t *testing.T) {
	db, s := tagDB(t)
	ctx := context.Background()

	set := func(key string, enabled bool) {
		t.Helper()

		if err := s.SetTagEnabled(ctx, key, enabled); err != nil {
			t.Fatal(err)
		}
	}

	set("acquisition", false)

	c := one(t, changesOf(t, db, domain.ChangeTag, "acquisition"), "disabled tag")

	if c.Op != domain.OpUpdated {
		t.Errorf("op = %q, want %s", c.Op, domain.OpUpdated)
	}

	if enabled := dataOf(t, c)["enabled"]; enabled != false {
		t.Errorf("data enabled = %v, want false", enabled)
	}

	set("acquisition", false)
	set("contract", true)
	set("missing", true)

	if n := countChanges(t, db, domain.ChangeTag); n != 1 {
		t.Errorf("tag changes = %d, want 1, an unchanged value or unknown key records nothing", n)
	}

	set("acquisition", true)

	changes := changesOf(t, db, domain.ChangeTag, "acquisition")

	if len(changes) != 2 {
		t.Fatalf("acquisition changes = %d, want 2: %+v", len(changes), changes)
	}

	if enabled := dataOf(t, changes[1])["enabled"]; enabled != true {
		t.Errorf("data enabled = %v, want true", enabled)
	}
}

func TestMergeTagRecords(t *testing.T) {
	db := dbtest.New(t)
	ctx := context.Background()

	if _, err := db.Exec(ctx, `
		INSERT INTO tags (key) VALUES ('from'), ('to');
		INSERT INTO tag_aliases (alias, key) VALUES ('older', 'from');
		`); err != nil {
		t.Fatal(err)
	}

	domainID, sourceID := seedSource(t, db, "https://a.example", "https://a.example/feed")
	postID := seedPost(t, db, sourceID, domainID, "https://a.example/1", "en", "One", []string{"from"}, "0", "0")

	s := NewTagStore(db)

	if err := s.MergeTag(ctx, "from", "from"); !errors.Is(err, domain.ErrMergeSelf) {
		t.Fatalf("self: %v", err)
	}

	if n := countChanges(t, db, domain.ChangeTag); n != 0 {
		t.Fatalf("tag changes after a refused merge = %d, want 0", n)
	}

	if err := s.MergeTag(ctx, "from", "to"); err != nil {
		t.Fatal(err)
	}

	removed := one(t, changesOf(t, db, domain.ChangeTag, "from"), "merged away tag")

	if removed.Op != domain.OpRemoved {
		t.Errorf("from op = %q, want %s", removed.Op, domain.OpRemoved)
	}

	removedData := dataOf(t, removed)

	if removedData["key"] != "from" || removedData["mergedInto"] != "to" {
		t.Errorf("from data key, mergedInto = %v, %v, want from, to", removedData["key"], removedData["mergedInto"])
	}

	if aliases := sortedStrings(t, removedData["aliases"]); !slices.Equal(aliases, []string{"older"}) {
		t.Errorf("from aliases = %v, want [older], its last state before the merge moved them", aliases)
	}

	updated := one(t, changesOf(t, db, domain.ChangeTag, "to"), "merge target")

	if updated.Op != domain.OpUpdated {
		t.Errorf("to op = %q, want %s", updated.Op, domain.OpUpdated)
	}

	if aliases := sortedStrings(t, dataOf(t, updated)["aliases"]); !slices.Equal(aliases, []string{"from", "older"}) {
		t.Errorf("to aliases = %v, want [from older]", aliases)
	}

	if posOf(t, removed) >= posOf(t, updated) {
		t.Errorf("removed pos %s, updated pos %s, want removed first", removed.ID, updated.ID)
	}

	if n := countChanges(t, db, domain.ChangePost); n != 0 {
		t.Errorf("post changes = %d, want 0, merging rewrites posts.tags without recording %s", n, postID)
	}

	if n := countChanges(t, db, domain.ChangeTag); n != 2 {
		t.Errorf("tag changes = %d, want 2", n)
	}
}

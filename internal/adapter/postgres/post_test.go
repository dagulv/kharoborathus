package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
	"github.com/dagulv/kharoborathus/internal/lib/query"
	"github.com/jackc/pgx/v5"
)

func TestSavePost(t *testing.T) {
	db, _, base := rawPostDB(t)
	ctx := context.Background()
	s := NewPostStore(db)
	p := domain.Post{SourceID: base.SourceID, DomainID: base.DomainID, URL: "https://a.example/1", Lang: "sv", Title: "t", ShortContent: "s", Content: "c", Tags: []string{"acquisition"}}
	revision := int64(1)

	save := func(p domain.Post, revision int64) (out domain.Post, saved bool) {
		t.Helper()

		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) (err error) {
			out, saved, err = s.SavePost(ctx, tx, p, revision)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		return out, saved
	}

	first, saved := save(p, revision)
	if !saved {
		t.Fatal("first save not saved")
	}

	if _, saved := save(p, revision); saved {
		t.Error("second save of the same content saved")
	}

	resynced := int64(2)
	p.Title, p.Tags = "t2", []string{"buyback"}

	second, saved := save(p, resynced)
	if !saved || second.ID != first.ID || !second.CreatedAt.Equal(first.CreatedAt) {
		t.Errorf("resave saved %v, id %s want %s, created %v want %v", saved, second.ID, first.ID, second.CreatedAt, first.CreatedAt)
	}

	var title string
	var tags []string

	if err := db.QueryRow(ctx, `SELECT title, tags FROM posts WHERE id = $1`, first.ID).Scan(&title, &tags); err != nil || title != "t2" || !slices.Equal(tags, p.Tags) {
		t.Errorf("title %q, tags %v, %v", title, tags, err)
	}
}

func TestSavePostRecords(t *testing.T) {
	db, _, base := rawPostDB(t)
	ctx := context.Background()
	s := NewPostStore(db)
	p := domain.Post{SourceID: base.SourceID, DomainID: base.DomainID, URL: "https://a.example/1", Lang: "sv", Title: "t", ShortContent: "s", Content: "c", Tags: []string{"acquisition"}}
	revision := int64(1)

	save := func(p domain.Post, revision int64) domain.Post {
		t.Helper()

		var out domain.Post

		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) (err error) {
			out, _, err = s.SavePost(ctx, tx, p, revision)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		return out
	}

	first := save(p, revision)

	changes := changesOf(t, db, domain.ChangePost, first.ID)
	if len(changes) != 1 || changes[0].Op != domain.OpCreated {
		t.Fatalf("after insert: %+v, want one %s", changes, domain.OpCreated)
	}

	save(p, revision)

	if got := changesOf(t, db, domain.ChangePost, first.ID); len(got) != 1 {
		t.Errorf("current post recorded a change: %+v", got)
	}

	p.Title = "t2"

	second := save(p, 2)
	if second.ID != first.ID {
		t.Fatalf("overwrite id %s want %s", second.ID, first.ID)
	}

	changes = changesOf(t, db, domain.ChangePost, first.ID)
	if len(changes) != 2 || changes[1].Op != domain.OpUpdated {
		t.Fatalf("after overwrite: %+v, want created then %s", changes, domain.OpUpdated)
	}
}

func TestSavePostRecordsWaitingDuplicates(t *testing.T) {
	db, raws, base := rawPostDB(t)
	ctx := context.Background()
	s := NewPostStore(db)

	o := create(t, raws, base, "https://a.example/o", 1)
	o.Status = domain.StatusAccepted
	if _, err := raws.FinishQuality(ctx, o); err != nil {
		t.Fatal(err)
	}
	d := create(t, raws, base, "https://a.example/d", 1)
	d.Status = domain.StatusDuplicate

	if _, err := raws.FinishQuality(ctx, d); err != nil {
		t.Fatal(err)
	}

	p := domain.Post{SourceID: base.SourceID, DomainID: base.DomainID, URL: o.URL, Lang: "sv", Title: "t", ShortContent: "s", Content: "c"}

	save := func(revision int64) domain.Post {
		t.Helper()

		var out domain.Post

		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) (err error) {
			out, _, err = s.SavePost(ctx, tx, p, revision)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		return out
	}

	post := save(1)

	c := one(t, changesOf(t, db, domain.ChangeDuplicate, d.ID), "after insert")
	if c.Op != domain.OpCreated || dataOf(t, c)["postId"] != post.ID {
		t.Errorf("op %s, postId %v, want %s %s", c.Op, dataOf(t, c)["postId"], domain.OpCreated, post.ID)
	}

	save(2)

	one(t, changesOf(t, db, domain.ChangeDuplicate, d.ID), "after overwrite")
}

// Enrich saves o's post while o's duplicate is marked, so each transaction misses the other's write
// unless one waits for the other.
func TestSavePostRecordsConcurrentDuplicate(t *testing.T) {
	db, raws, base := rawPostDB(t)
	ctx := context.Background()
	s := NewPostStore(db)

	o := create(t, raws, base, "https://a.example/o", 1)
	o.Status = domain.StatusAccepted
	if _, err := raws.FinishQuality(ctx, o); err != nil {
		t.Fatal(err)
	}
	d := create(t, raws, base, "https://a.example/d", 1)
	d.Status = domain.StatusDuplicate

	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)

	post, _, err := s.SavePost(ctx, tx, domain.Post{SourceID: base.SourceID, DomainID: base.DomainID, URL: o.URL, Lang: "sv", Title: "t", ShortContent: "s", Content: "c"}, 1)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { _, err := raws.FinishQuality(ctx, d); done <- err }()

	waiting := func() bool {
		var n int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n); err != nil {
			t.Fatal(err)
		}

		return n > 0
	}

	// FinishQuality either waits on the open save or, unserialized, finishes first.
	var saveErr error
	finished := false
	deadline := time.Now().Add(5 * time.Second)

	for !finished && !waiting() {
		if time.Now().After(deadline) {
			t.Fatal("FinishQuality neither finished nor waited")
		}

		select {
		case saveErr = <-done:
			finished = true
		case <-time.After(10 * time.Millisecond):
		}
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	if !finished {
		saveErr = <-done
	}

	if saveErr != nil {
		t.Fatal(saveErr)
	}

	c := one(t, changesOf(t, db, domain.ChangeDuplicate, d.ID), "duplicate")
	if c.Op != domain.OpCreated || dataOf(t, c)["postId"] != post.ID {
		t.Errorf("op %s, postId %v, want %s %s", c.Op, dataOf(t, c)["postId"], domain.OpCreated, post.ID)
	}
}

func TestTrusted(t *testing.T) {
	db, _, base := rawPostDB(t)
	ctx := context.Background()
	s := NewPostStore(db)

	cases := []struct {
		enabled bool
		status  string
		want    bool
	}{
		{true, domain.StatusActive, true},
		{false, domain.StatusActive, false},
		{true, domain.StatusProposed, false},
	}

	for _, c := range cases {
		if _, err := db.Exec(ctx, `UPDATE sources SET enabled = $2, status = $3 WHERE id = $1`, base.SourceID, c.enabled, c.status); err != nil {
			t.Fatal(err)
		}

		if got, err := s.Trusted(ctx, base.SourceID); err != nil || got != c.want {
			t.Errorf("%v %s: got %v, %v", c.enabled, c.status, got, err)
		}
	}
}

func postsDB(t *testing.T) (*database.Database, PostStore, domain.Post, domain.Post) {
	db, _, base := rawPostDB(t)
	ctx := context.Background()

	for _, q := range []string{
		`INSERT INTO tags (key) VALUES ('acquisition')`,
		`INSERT INTO tags (key, status) VALUES ('new_factory', 'proposed')`,
		`INSERT INTO tag_terms (key, lang, term) VALUES ('acquisition', 'sv', 'förvärv')`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	s := NewPostStore(db)

	insert := func(url, title string, tags []string, age string) domain.Post {
		p := domain.Post{SourceID: base.SourceID, DomainID: base.DomainID, URL: url, Lang: "sv", Title: title, ShortContent: "s", Content: "c", Tags: tags}

		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) (err error) {
			p, _, err = s.SavePost(ctx, tx, p, 1)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		if _, err := db.Exec(ctx, `UPDATE posts SET created_at = now() - $2::interval WHERE id = $1`, p.ID, age); err != nil {
			t.Fatal(err)
		}

		return p
	}

	volvo := insert("https://a.example/volvo", "Volvo köper Northvolt", []string{"acquisition", "new_factory"}, "2 hours")
	ericsson := insert("https://a.example/ericsson", "Ericsson rapporterar", nil, "1 hour")

	return db, s, volvo, ericsson
}

func listIDs(t *testing.T, s PostStore, f domain.PostFilter) (ids []string, posts []domain.Post) {
	t.Helper()

	for p, err := range s.ListPosts(context.Background(), f) {
		if err != nil {
			t.Fatal(err)
		}

		ids = append(ids, p.ID)
		posts = append(posts, p)
	}

	return ids, posts
}

func TestListPosts(t *testing.T) {
	_, s, volvo, ericsson := postsDB(t)

	ids, posts := listIDs(t, s, domain.PostFilter{})
	if !slices.Equal(ids, []string{ericsson.ID, volvo.ID}) {
		t.Fatalf("ids %v", ids)
	}

	if !slices.Equal(posts[1].Tags, []string{"acquisition"}) || posts[1].Title != volvo.Title || posts[1].Content != "" {
		t.Errorf("volvo %+v", posts[1])
	}

	cases := map[string]struct {
		filter domain.PostFilter
		want   []string
	}{
		"active tag":   {domain.PostFilter{Tags: []string{"acquisition"}}, []string{volvo.ID}},
		"proposed tag": {domain.PostFilter{Tags: []string{"new_factory"}}, nil},
		"title search": {domain.PostFilter{Filter: query.Filter{Search: "Northvolt"}}, []string{volvo.ID}},
		"term search":  {domain.PostFilter{Filter: query.Filter{Search: "förvärv"}}, []string{volvo.ID}},
		"limit":        {domain.PostFilter{Filter: query.Filter{Limit: "1"}}, []string{ericsson.ID}},
		"offset":       {domain.PostFilter{Filter: query.Filter{Limit: "1", Offset: "1"}}, []string{volvo.ID}},
		"oldest first": {domain.PostFilter{Filter: query.Filter{OrderBy: "createdAt", Order: "asc"}}, []string{volvo.ID, ericsson.ID}},
	}

	for name, c := range cases {
		if ids, _ := listIDs(t, s, c.filter); !slices.Equal(ids, c.want) {
			t.Errorf("%s: got %v", name, ids)
		}
	}
}

func addPost(t *testing.T, db *database.Database, like domain.Post, url string, tags []string, age string) string {
	t.Helper()

	var id string
	if err := db.QueryRow(context.Background(), `
		INSERT INTO posts (source_id, url, lang, domain_id, title, short_content, content, tags, created_at)
		VALUES ($1, $2, 'sv', $3, $2, 's', 'c', $4, now() - $5::interval)
		RETURNING id
		`, like.SourceID, url, like.DomainID, tags, age).Scan(&id); err != nil {
		t.Fatal(err)
	}

	return id
}

func execAll(t *testing.T, db *database.Database, qs ...string) {
	t.Helper()

	for _, q := range qs {
		if _, err := db.Exec(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
}

func TestListPostsCategory(t *testing.T) {
	db, s, volvo, ericsson := postsDB(t)

	execAll(t, db,
		`INSERT INTO tags (key) VALUES ('dividend'), ('layoffs')`,
		`INSERT INTO categories (key) VALUES ('finance'), ('macro'), ('factory')`,
		`INSERT INTO categories (key, enabled) VALUES ('off', false)`,
		`INSERT INTO category_tags (category, tag) VALUES
			('finance', 'acquisition'), ('finance', 'dividend'), ('macro', 'dividend'), ('macro', 'layoffs'),
			('factory', 'new_factory'), ('off', 'acquisition')`,
	)

	payout := addPost(t, db, volvo, "https://a.example/payout", []string{"dividend"}, "30 minutes")
	cuts := addPost(t, db, volvo, "https://a.example/cuts", []string{"layoffs"}, "10 minutes")

	cases := map[string]struct {
		categories []string
		want       []string
	}{
		"one category":      {[]string{"finance"}, []string{payout, volvo.ID}},
		"other category":    {[]string{"macro"}, []string{cuts, payout}},
		"both categories":   {[]string{"finance", "macro"}, []string{payout}},
		"disabled category": {[]string{"off"}, nil},
		"unknown category":  {[]string{"nope"}, nil},
		"proposed tag only": {[]string{"factory"}, nil},
		"no category":       {nil, []string{cuts, payout, ericsson.ID, volvo.ID}},
	}

	for name, c := range cases {
		if ids, _ := listIDs(t, s, domain.PostFilter{Categories: c.categories}); !slices.Equal(ids, c.want) {
			t.Errorf("%s: got %v, want %v", name, ids, c.want)
		}
	}
}

func TestListPostsCategoryWithTagAndAfter(t *testing.T) {
	db, s, volvo, ericsson := postsDB(t)

	execAll(t, db,
		`INSERT INTO tags (key) VALUES ('dividend')`,
		`INSERT INTO tags (key, enabled) VALUES ('layoffs', false)`,
		`INSERT INTO categories (key) VALUES ('income'), ('dead')`,
		`INSERT INTO category_tags (category, tag) VALUES ('income', 'dividend'), ('dead', 'layoffs')`,
	)

	addPost(t, db, volvo, "https://a.example/newest", []string{"acquisition", "dividend"}, "30 minutes")
	addPost(t, db, volvo, "https://a.example/dividend-only", []string{"dividend"}, "10 minutes")
	oldest := addPost(t, db, volvo, "https://a.example/oldest", []string{"acquisition", "dividend"}, "3 hours")
	addPost(t, db, volvo, "https://a.example/layoffs", []string{"layoffs"}, "20 minutes")

	f := domain.PostFilter{Categories: []string{"income"}, Tags: []string{"acquisition"}, After: ericsson.ID}
	if ids, _ := listIDs(t, s, f); !slices.Equal(ids, []string{oldest}) {
		t.Errorf("combined: got %v, want %v", ids, []string{oldest})
	}

	if ids, _ := listIDs(t, s, domain.PostFilter{Categories: []string{"dead"}}); len(ids) != 0 {
		t.Errorf("category with only a disabled tag: got %v", ids)
	}
}

func TestListPostsEntity(t *testing.T) {
	db, s, volvo, ericsson := postsDB(t)

	execAll(t, db,
		`INSERT INTO entities (key, name, kind, status) VALUES ('volvo_cars', 'Volvo Cars', 'company', 'active'), ('northvolt', 'Northvolt', 'company', 'active')`,
		`INSERT INTO entities (key, name, kind) VALUES ('new_factory', 'New factory', 'concept')`,
		`INSERT INTO entities (key, name, kind, status, enabled) VALUES ('off', 'Off', 'company', 'active', false)`,
		fmt.Sprintf(`INSERT INTO post_entities (post_id, entity) VALUES
			('%[1]s', 'volvo_cars'), ('%[1]s', 'northvolt'), ('%[1]s', 'new_factory'), ('%[1]s', 'off'), ('%[2]s', 'volvo_cars')`, volvo.ID, ericsson.ID),
	)

	cases := map[string]struct {
		entities []string
		want     []string
	}{
		"one entity":      {[]string{"volvo_cars"}, []string{ericsson.ID, volvo.ID}},
		"other entity":    {[]string{"northvolt"}, []string{volvo.ID}},
		"both entities":   {[]string{"volvo_cars", "northvolt"}, []string{volvo.ID}},
		"proposed entity": {[]string{"new_factory"}, nil},
		"disabled entity": {[]string{"off"}, nil},
		"unknown entity":  {[]string{"nope"}, nil},
		"one unknown":     {[]string{"volvo_cars", "nope"}, nil},
		"no entity":       {nil, []string{ericsson.ID, volvo.ID}},
	}

	for name, c := range cases {
		if ids, _ := listIDs(t, s, domain.PostFilter{Entities: c.entities}); !slices.Equal(ids, c.want) {
			t.Errorf("%s: got %v, want %v", name, ids, c.want)
		}
	}

	_, posts := listIDs(t, s, domain.PostFilter{Filter: query.Filter{OrderBy: "createdAt", Order: "asc"}})
	if !slices.Equal(posts[0].Entities, []string{"northvolt", "volvo_cars"}) {
		t.Errorf("volvo entities %v", posts[0].Entities)
	}

	if posts[1].Entities == nil || len(posts[1].Entities) != 1 {
		t.Errorf("ericsson entities %v", posts[1].Entities)
	}

	execAll(t, db, `DELETE FROM post_entities WHERE post_id = '`+ericsson.ID+`'`)

	if got, err := s.GetPost(context.Background(), ericsson.ID); err != nil || got.Entities == nil || len(got.Entities) != 0 {
		t.Errorf("no entities: %v, %v", got.Entities, err)
	}

	if got, err := s.GetPost(context.Background(), volvo.ID); err != nil || !slices.Equal(got.Entities, []string{"northvolt", "volvo_cars"}) {
		t.Errorf("get: %v, %v", got.Entities, err)
	}
}

func TestListPostsMinRelevance(t *testing.T) {
	db, s, volvo, _ := postsDB(t)

	execAll(t, db, `INSERT INTO entities (key, name, kind, status) VALUES ('volvo_cars', 'Volvo Cars', 'company', 'active')`)

	high := addPost(t, db, volvo, "https://a.example/high", []string{}, "30 minutes")
	legacy := addPost(t, db, volvo, "https://a.example/legacy", []string{}, "20 minutes")
	low := addPost(t, db, volvo, "https://a.example/low", []string{}, "10 minutes")

	execAll(t, db,
		fmt.Sprintf(`INSERT INTO post_entities (post_id, entity, relevance) VALUES
			('%s', 'volvo_cars', 90), ('%s', 'volvo_cars', NULL), ('%s', 'volvo_cars', 20)`, high, legacy, low),
	)

	cases := map[string]struct {
		minRelevance int
		want         []string
	}{
		"default threshold": {domain.RelevantThreshold, []string{legacy, high}},
		"zero lists all":    {0, []string{low, legacy, high}},
		"above all scores":  {95, []string{legacy}},
		"at a score":        {90, []string{legacy, high}},
		"just above score":  {91, []string{legacy}},
	}

	for name, c := range cases {
		f := domain.PostFilter{Entities: []string{"volvo_cars"}, MinRelevance: c.minRelevance}
		if ids, _ := listIDs(t, s, f); !slices.Equal(ids, c.want) {
			t.Errorf("%s: got %v, want %v", name, ids, c.want)
		}
	}
}

func TestPostEntitiesRelevantOnly(t *testing.T) {
	db, s, volvo, ericsson := postsDB(t)

	execAll(t, db,
		`INSERT INTO entities (key, name, kind, status) VALUES ('volvo_cars', 'Volvo Cars', 'company', 'active'), ('northvolt', 'Northvolt', 'company', 'active'), ('legacy_co', 'Legacy', 'company', 'active')`,
		fmt.Sprintf(`INSERT INTO post_entities (post_id, entity, relevance) VALUES
			('%[1]s', 'volvo_cars', 90), ('%[1]s', 'northvolt', 20), ('%[1]s', 'legacy_co', NULL), ('%[2]s', 'northvolt', 20)`, volvo.ID, ericsson.ID),
	)

	want := []string{"legacy_co", "volvo_cars"}

	got, err := s.GetPost(context.Background(), volvo.ID)
	if err != nil || !slices.Equal(got.Entities, want) {
		t.Errorf("get: %v, %v", got.Entities, err)
	}

	if got, err := s.GetPost(context.Background(), ericsson.ID); err != nil || got.Entities == nil || len(got.Entities) != 0 {
		t.Errorf("get with only irrelevant links: %v, %v", got.Entities, err)
	}

	_, posts := listIDs(t, s, domain.PostFilter{MinRelevance: domain.RelevantThreshold, Filter: query.Filter{OrderBy: "createdAt", Order: "asc"}})
	if len(posts) != 2 {
		t.Fatalf("posts %d", len(posts))
	}

	if !slices.Equal(posts[0].Entities, want) {
		t.Errorf("list volvo entities %v", posts[0].Entities)
	}

	if posts[1].Entities == nil || len(posts[1].Entities) != 0 {
		t.Errorf("list ericsson entities %v", posts[1].Entities)
	}
}

func TestGetPost(t *testing.T) {
	_, s, volvo, _ := postsDB(t)
	ctx := context.Background()

	got, err := s.GetPost(ctx, volvo.ID)
	if err != nil || got.ID != volvo.ID || got.Content != "c" || !slices.Equal(got.Tags, []string{"acquisition"}) {
		t.Errorf("got %+v, %v", got, err)
	}

	for _, id := range []string{"00000000-0000-0000-0000-000000000000", "not-a-uuid"} {
		if _, err := s.GetPost(ctx, id); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%s: err %v", id, err)
		}
	}
}

func TestListPostsFeedOrder(t *testing.T) {
	db, s, volvo, ericsson := postsDB(t)
	ctx := context.Background()

	// Published long ago but stored last, like a backfilled article.
	if _, err := db.Exec(ctx, `UPDATE posts SET posted_at = now() - interval '30 days' WHERE id = $1`, ericsson.ID); err != nil {
		t.Fatal(err)
	}

	ids, posts := listIDs(t, s, domain.PostFilter{})
	if !slices.Equal(ids, []string{volvo.ID, ericsson.ID}) {
		t.Errorf("ids %v", ids)
	}

	if posts[0].DomainURL != "https://a.example" {
		t.Errorf("domain url %q", posts[0].DomainURL)
	}
}

func TestListPostsAfter(t *testing.T) {
	_, s, volvo, ericsson := postsDB(t)

	if ids, _ := listIDs(t, s, domain.PostFilter{After: ericsson.ID}); !slices.Equal(ids, []string{volvo.ID}) {
		t.Errorf("after ericsson: %v", ids)
	}

	if ids, _ := listIDs(t, s, domain.PostFilter{After: volvo.ID}); len(ids) != 0 {
		t.Errorf("after the last: %v", ids)
	}
}

func TestListPostsAfterInvalid(t *testing.T) {
	_, s, volvo, _ := postsDB(t)

	cases := map[string]domain.PostFilter{
		"unknown id": {After: "00000000-0000-0000-0000-000000000000"},
		"not a uuid": {After: "nope"},
		"with order": {After: volvo.ID, Filter: query.Filter{OrderBy: "title"}},
	}

	for name, f := range cases {
		for _, err := range s.ListPosts(context.Background(), f) {
			if !errors.Is(err, domain.ErrInvalidFilter) {
				t.Errorf("%s: err %v", name, err)
			}
		}
	}
}

func TestListPostsTagFilterUsesIndex(t *testing.T) {
	db, _, _, _ := postsDB(t)
	ctx := context.Background()

	if _, err := db.Exec(ctx, `SET enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}

	var rows []string
	r, err := db.Query(ctx, `EXPLAIN `+listPostsQuery+` WHERE `+tagFilter(1)+` ORDER BY `+feedOrder+` LIMIT 30`, []string{"acquisition"})
	if err != nil {
		t.Fatal(err)
	}
	for r.Next() {
		var line string
		if err := r.Scan(&line); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, line)
	}

	if !slices.ContainsFunc(rows, func(l string) bool { return strings.Contains(l, "posts_tags_idx") }) {
		t.Errorf("plan does not use posts_tags_idx:\n%s", strings.Join(rows, "\n"))
	}
}

func TestListPostsCategoryFilterUsesIndex(t *testing.T) {
	db, _, _, _ := postsDB(t)
	ctx := context.Background()

	if _, err := db.Exec(ctx, `SET enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}

	var rows []string
	r, err := db.Query(ctx, `EXPLAIN `+listPostsQuery+` WHERE `+categoryFilter(1)+` ORDER BY `+feedOrder+` LIMIT 30`, "deals")
	if err != nil {
		t.Fatal(err)
	}
	for r.Next() {
		var line string
		if err := r.Scan(&line); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, line)
	}

	if !slices.ContainsFunc(rows, func(l string) bool { return strings.Contains(l, "posts_tags_idx") }) {
		t.Errorf("plan does not use posts_tags_idx:\n%s", strings.Join(rows, "\n"))
	}
}

func TestFeedOrderUsesIndex(t *testing.T) {
	db, _, _, _ := postsDB(t)
	ctx := context.Background()

	if _, err := db.Exec(ctx, `SET enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}

	r, err := db.Query(ctx, `EXPLAIN `+listPostsQuery+` WHERE true ORDER BY `+feedOrder+` LIMIT 30`)
	if err != nil {
		t.Fatal(err)
	}

	var rows []string
	for r.Next() {
		var line string
		if err := r.Scan(&line); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, line)
	}

	if !slices.ContainsFunc(rows, func(l string) bool { return strings.Contains(l, "posts_feed_idx") }) {
		t.Errorf("plan does not use posts_feed_idx:\n%s", strings.Join(rows, "\n"))
	}
}

func TestListAdminPosts(t *testing.T) {
	db := dbtest.New(t)
	ctx := context.Background()

	domainA, sourceA := seedSource(t, db, "https://a.example", "https://a.example/feed")
	domainB, sourceB := seedSource(t, db, "https://b.example", "https://b.example/feed")

	newest := seedPost(t, db, sourceA, domainA, "https://a.example/1", "en", "Volvo buys back shares", []string{"buyback", "proposed-x"}, "1 hour", "1 minute")
	seedPost(t, db, sourceA, domainA, "https://a.example/2", "sv", "Kvartalsrapport", []string{"report"}, "2 hours", "2 minutes")
	oldest := seedPost(t, db, sourceB, domainB, "https://b.example/1", "en", "Weather today", nil, "3 hours", "3 minutes")

	if _, err := db.Exec(ctx, `
		INSERT INTO tags (key, status) VALUES ('buyback', 'active'), ('proposed-x', 'proposed');
		INSERT INTO categories (key, enabled) VALUES ('finance', false), ('empty', true);
		INSERT INTO category_tags (category, tag) VALUES ('finance', 'proposed-x');
		INSERT INTO entities (key, name, kind) VALUES ('volvo_cars', 'Volvo Cars', 'company'), ('unlinked', 'Unlinked', 'company');
		`); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(ctx, `INSERT INTO post_entities (post_id, entity) VALUES ($1, 'volvo_cars')`, newest); err != nil {
		t.Fatal(err)
	}

	s := NewPostStore(db)

	all, err := s.ListAdminPosts(ctx, domain.AdminPostFilter{Page: 1})
	if err != nil || all.Total != 3 || len(all.Posts) != 3 || all.Page != 1 || all.PageSize != 50 {
		t.Fatalf("all: %+v, %v", all, err)
	}

	first, last := all.Posts[0], all.Posts[2]

	if first.PostID == nil || *first.PostID != newest || last.PostID == nil || *last.PostID != oldest || first.Content != "" || first.DomainURL != "https://a.example" {
		t.Errorf("order or fields: %+v", all.Posts)
	}

	if first.Status != "published" || first.Title != "Volvo buys back shares" || len(first.Tags) != 2 || first.ShortContent != "summary" {
		t.Errorf("published fields: %+v", first)
	}

	cases := map[string]struct {
		filter domain.AdminPostFilter
		want   int
	}{
		"source":           {domain.AdminPostFilter{SourceID: sourceB, Page: 1}, 1},
		"active tag":       {domain.AdminPostFilter{Tag: "buyback", Page: 1}, 1},
		"proposed tag":     {domain.AdminPostFilter{Tag: "proposed-x", Page: 1}, 1},
		"search":           {domain.AdminPostFilter{Search: "shares", Page: 1}, 1},
		"source+search":    {domain.AdminPostFilter{SourceID: sourceB, Search: "shares", Page: 1}, 0},
		"category":         {domain.AdminPostFilter{Category: "finance", Page: 1}, 1},
		"empty category":   {domain.AdminPostFilter{Category: "empty", Page: 1}, 0},
		"unknown category": {domain.AdminPostFilter{Category: "nope", Page: 1}, 0},
		"entity":           {domain.AdminPostFilter{Entity: "volvo_cars", Page: 1}, 1},
		"unlinked entity":  {domain.AdminPostFilter{Entity: "unlinked", Page: 1}, 0},
		"unknown entity":   {domain.AdminPostFilter{Entity: "nope", Page: 1}, 0},
		"published":        {domain.AdminPostFilter{Status: "published", Page: 1}, 3},
		"rejected":         {domain.AdminPostFilter{Status: "rejected", Page: 1}, 0},
	}

	for name, c := range cases {
		got, err := s.ListAdminPosts(ctx, c.filter)
		if err != nil || got.Total != c.want || len(got.Posts) != c.want {
			t.Errorf("%s: %d/%d, %v", name, len(got.Posts), got.Total, err)
		}
	}

	page2, err := s.ListAdminPosts(ctx, domain.AdminPostFilter{Page: 2})
	if err != nil || page2.Posts == nil || page2.Total != 3 || len(page2.Posts) != 0 {
		t.Errorf("page 2: %+v, %v", page2, err)
	}
}

func TestListAdminPostsRaw(t *testing.T) {
	db := dbtest.New(t)
	ctx := context.Background()

	domainID, sourceID := seedSource(t, db, "https://a.example", "https://a.example/feed")

	seedPost(t, db, sourceID, domainID, "https://a.example/published", "en", "Published post", []string{"buyback"}, "1 hour", "4 minutes")
	rejected := seedRawPost(t, db, sourceID, domainID, "https://a.example/rejected", "rejected", `{"title": "Design with Claude", "content": "body", "authors": ["A"]}`, "3 minutes")
	missing := seedRawPost(t, db, sourceID, domainID, "https://a.example/missing", "missing", "", "2 minutes")
	failed := seedRawPost(t, db, "", domainID, "https://a.example/failed", "failed", "", "1 minute")

	s := NewPostStore(db)

	all, err := s.ListAdminPosts(ctx, domain.AdminPostFilter{Page: 1})
	if err != nil || all.Total != 4 || len(all.Posts) != 4 {
		t.Fatalf("all: %+v, %v", all, err)
	}

	ids := []string{all.Posts[0].ID, all.Posts[1].ID, all.Posts[2].ID}
	if !slices.Equal(ids, []string{failed, missing, rejected}) || all.Posts[3].Status != "published" {
		t.Errorf("order %v, last %+v", ids, all.Posts[3])
	}

	if f := all.Posts[0]; f.Status != "failed" || f.SourceID != nil || f.Title != "" || f.URL != "https://a.example/failed" || f.PostID != nil {
		t.Errorf("failed row %+v", f)
	}

	if r := all.Posts[2]; r.Title != "Design with Claude" || !slices.Equal(r.Authors, []string{"A"}) || len(r.Tags) != 0 {
		t.Errorf("rejected row %+v", r)
	}

	cases := map[string]struct {
		filter domain.AdminPostFilter
		want   int
	}{
		"rejected":     {domain.AdminPostFilter{Status: "rejected", Page: 1}, 1},
		"missing":      {domain.AdminPostFilter{Status: "missing", Page: 1}, 1},
		"raw title":    {domain.AdminPostFilter{Search: "Claude", Page: 1}, 1},
		"url":          {domain.AdminPostFilter{Search: "a.example/fail", Page: 1}, 1},
		"tag":          {domain.AdminPostFilter{Tag: "buyback", Page: 1}, 1},
		"source":       {domain.AdminPostFilter{SourceID: sourceID, Page: 1}, 3},
		"tag+rejected": {domain.AdminPostFilter{Tag: "buyback", Status: "rejected", Page: 1}, 0},
	}

	for name, c := range cases {
		got, err := s.ListAdminPosts(ctx, c.filter)
		if err != nil || got.Total != c.want || len(got.Posts) != c.want {
			t.Errorf("%s: %d/%d, %v", name, len(got.Posts), got.Total, err)
		}
	}
}

func TestListAdminPostsOddSearch(t *testing.T) {
	db := dbtest.New(t)
	s := NewPostStore(db)

	for _, q := range []string{`"`, "-", "!!!", `"unclosed phrase`, "a & | ! b"} {
		if _, err := s.ListAdminPosts(context.Background(), domain.AdminPostFilter{Search: q, Page: 1}); err != nil {
			t.Errorf("%q: %v", q, err)
		}
	}
}

func TestGetAdminPost(t *testing.T) {
	db := dbtest.New(t)
	ctx := context.Background()

	domainID, sourceID := seedSource(t, db, "https://a.example", "https://a.example/feed")
	postID := seedPost(t, db, sourceID, domainID, "https://a.example/1", "en", "One", []string{"proposed-x"}, "0", "0")
	rejected := seedRawPost(t, db, sourceID, domainID, "https://a.example/rejected", "rejected", `{"title": "Two", "content": "raw body"}`, "0")
	orphan := seedRawPost(t, db, "", domainID, "https://a.example/orphan", "failed", "", "0")

	s := NewPostStore(db)

	list, err := s.ListAdminPosts(ctx, domain.AdminPostFilter{Status: "published", Page: 1})
	if err != nil || len(list.Posts) != 1 {
		t.Fatalf("list %+v, %v", list, err)
	}

	p, err := s.GetAdminPost(ctx, list.Posts[0].ID)
	if err != nil || p.SourceURL != "https://a.example/feed" || p.Content != "body" || len(p.Tags) != 1 || *p.PostID != postID || p.Status != "published" {
		t.Errorf("published %+v, %v", p, err)
	}

	if _, err := db.Exec(ctx, `UPDATE raw_posts SET status = 'pending' WHERE id = $1`, list.Posts[0].ID); err != nil {
		t.Fatal(err)
	}

	// A published post being resynced shows as in the pipeline.
	if p, err := s.GetAdminPost(ctx, list.Posts[0].ID); err != nil || p.Status != "pending" || p.PostID == nil {
		t.Errorf("resyncing %+v, %v", p, err)
	}

	if p, err := s.GetAdminPost(ctx, rejected); err != nil || p.Content != "raw body" || p.Title != "Two" || p.Status != "rejected" {
		t.Errorf("rejected %+v, %v", p, err)
	}

	if p, err := s.GetAdminPost(ctx, orphan); err != nil || p.SourceURL != "" || p.SourceID != nil {
		t.Errorf("orphan %+v, %v", p, err)
	}

	for _, bad := range []string{"00000000-0000-0000-0000-000000000000", "x"} {
		if _, err := s.GetAdminPost(ctx, bad); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestSavePostFetchedAt(t *testing.T) {
	db, _, base := rawPostDB(t)
	ctx := context.Background()
	s := NewPostStore(db)
	t1 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(48 * time.Hour)
	p := domain.Post{SourceID: base.SourceID, DomainID: base.DomainID, URL: "https://a.example/fetched", Lang: "sv", Title: "t", ShortContent: "s", Content: "c", FetchedAt: t1}

	save := func(p domain.Post, revision int64) {
		t.Helper()

		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) (err error) {
			p, _, err = s.SavePost(ctx, tx, p, revision)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	check := func(label string) {
		t.Helper()

		var id string
		if err := db.QueryRow(ctx, `SELECT id FROM posts WHERE url = $1`, p.URL).Scan(&id); err != nil {
			t.Fatal(err)
		}

		got, err := s.GetPost(ctx, id)
		if err != nil || !got.FetchedAt.Equal(t1) {
			t.Errorf("%s: get fetchedAt %v want %v, %v", label, got.FetchedAt, t1, err)
		}

		_, posts := listIDs(t, s, domain.PostFilter{})
		if len(posts) != 1 || !posts[0].FetchedAt.Equal(t1) {
			t.Errorf("%s: list %+v want fetchedAt %v", label, posts, t1)
		}
	}

	save(p, 1)
	check("insert")

	p.Title, p.FetchedAt = "t2", t2
	save(p, 2)

	var title string
	if err := db.QueryRow(ctx, `SELECT title FROM posts WHERE url = $1`, p.URL).Scan(&title); err != nil || title != "t2" {
		t.Fatalf("overwrite title %q, %v", title, err)
	}

	check("overwrite")
}

func TestPostSource(t *testing.T) {
	db, s, volvo, _ := postsDB(t)
	ctx := context.Background()
	ss := NewSourceStore(db)

	execAll(t, db, `UPDATE sources SET enabled = true, status = 'active' WHERE id = '`+volvo.SourceID+`'`)

	proposedID, err := ss.CreateProposed(ctx, volvo.DomainID, "https://a.example/proposed", volvo.ID)
	if err != nil {
		t.Fatal(err)
	}

	var disabledID string
	if err := db.QueryRow(ctx, `
		INSERT INTO sources (domain_id, adapter, url, enabled, status) VALUES ($1, 'rss', 'https://a.example/disabled', false, 'active')
		RETURNING id
		`, volvo.DomainID).Scan(&disabledID); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		id   string
		want domain.PostSource
	}{
		{"enabled active manual", volvo.ID, domain.PostSource{Trusted: true, Status: domain.StatusActive, Origin: domain.OriginManual}},
		{"enabled proposed discovered", addPost(t, db, domain.Post{SourceID: proposedID, DomainID: volvo.DomainID}, "https://a.example/p", []string{}, "1 hour"), domain.PostSource{Trusted: false, Status: domain.StatusProposed, Origin: domain.OriginDiscovered}},
		{"disabled active manual", addPost(t, db, domain.Post{SourceID: disabledID, DomainID: volvo.DomainID}, "https://a.example/d", []string{}, "1 hour"), domain.PostSource{Trusted: false, Status: domain.StatusActive, Origin: domain.OriginManual}},
	}

	byID := map[string]domain.PostSource{}

	_, listed := listIDs(t, s, domain.PostFilter{})
	for _, p := range listed {
		byID[p.ID] = p.Source
	}

	for _, c := range cases {
		got, err := s.GetPost(ctx, c.id)
		if err != nil || got.Source != c.want {
			t.Errorf("%s: GetPost source %+v, %v, want %+v", c.name, got.Source, err, c.want)
		}

		if byID[c.id] != c.want {
			t.Errorf("%s: ListPosts source %+v, want %+v", c.name, byID[c.id], c.want)
		}
	}
}

// Events by name: acq and layoffs are public, hidden has a disabled action, off a disabled entity.
func eventsDB(t *testing.T) (db *database.Database, s PostStore, volvo, ericsson domain.Post, ids map[string]string) {
	db, s, volvo, ericsson = postsDB(t)
	ids = map[string]string{}

	execAll(t, db,
		`INSERT INTO entities (key, name, kind, status) VALUES ('volvo_cars', 'Volvo Cars', 'company', 'active')`,
		`INSERT INTO entities (key, name, kind, status, enabled) VALUES ('off', 'Off', 'company', 'active', false)`,
		`INSERT INTO tags (key) VALUES ('layoffs')`,
		`INSERT INTO tags (key, enabled) VALUES ('hidden_action', false)`,
	)

	events := []struct{ name, entity, action, started string }{
		{"acq", "volvo_cars", "acquisition", "2 days"},
		{"layoffs", "volvo_cars", "layoffs", "1 day"},
		{"hidden", "volvo_cars", "hidden_action", "1 day"},
		{"off", "off", "acquisition", "1 day"},
	}

	for _, e := range events {
		var id string
		if err := db.QueryRow(context.Background(),
			`INSERT INTO events (entity, action, started_at) VALUES ($1, $2, now() - $3::interval) RETURNING id`,
			e.entity, e.action, e.started).Scan(&id); err != nil {
			t.Fatal(err)
		}

		ids[e.name] = id
	}

	return
}

func addToEvents(t *testing.T, db *database.Database, postID string, eventIDs ...string) {
	t.Helper()

	for _, id := range eventIDs {
		execAll(t, db, fmt.Sprintf(`INSERT INTO event_posts (event_id, post_id) VALUES ('%s', '%s')`, id, postID))
	}
}

func TestPostEvents(t *testing.T) {
	db, s, volvo, ericsson, ids := eventsDB(t)
	addToEvents(t, db, volvo.ID, ids["layoffs"], ids["acq"], ids["hidden"], ids["off"])

	want := []string{ids["acq"], ids["layoffs"]}

	_, posts := listIDs(t, s, domain.PostFilter{Filter: query.Filter{OrderBy: "createdAt", Order: "asc"}})
	if !slices.Equal(posts[0].Events, want) {
		t.Errorf("list events %v, want %v", posts[0].Events, want)
	}

	if posts[1].Events == nil || len(posts[1].Events) != 0 {
		t.Errorf("ericsson events %v", posts[1].Events)
	}

	if got, err := s.GetPost(context.Background(), volvo.ID); err != nil || !slices.Equal(got.Events, want) {
		t.Errorf("get events %v, %v", got.Events, err)
	}

	if got, err := s.GetPost(context.Background(), ericsson.ID); err != nil || got.Events == nil || len(got.Events) != 0 {
		t.Errorf("get empty events %v, %v", got.Events, err)
	}
}

func TestPostDuplicateCount(t *testing.T) {
	db, s, volvo, ericsson := postsDB(t)
	raw := NewRawPostStore(db)
	base := domain.RawPost{SourceID: volvo.SourceID, Lang: "sv", Content: "c"}

	original := create(t, raw, base, volvo.URL, 1)
	for i, url := range []string{"https://b.example/1", "https://b.example/2"} {
		d := create(t, raw, base, url, int64(10+i))
		execAll(t, db, fmt.Sprintf(`UPDATE raw_posts SET duplicate_of = '%s' WHERE id = '%s'`, original.ID, d.ID))
	}

	_, posts := listIDs(t, s, domain.PostFilter{Filter: query.Filter{OrderBy: "createdAt", Order: "asc"}})
	if posts[0].DuplicateCount != 2 || posts[1].DuplicateCount != 0 {
		t.Errorf("list counts %d, %d", posts[0].DuplicateCount, posts[1].DuplicateCount)
	}

	if got, err := s.GetPost(context.Background(), volvo.ID); err != nil || got.DuplicateCount != 2 {
		t.Errorf("get count %d, %v", got.DuplicateCount, err)
	}

	if got, err := s.GetPost(context.Background(), ericsson.ID); err != nil || got.DuplicateCount != 0 || got.Events == nil {
		t.Errorf("none: %d, %v, %v", got.DuplicateCount, got.Events, err)
	}
}

func TestListPostsByEvent(t *testing.T) {
	db, s, volvo, ericsson, ids := eventsDB(t)
	addToEvents(t, db, volvo.ID, ids["acq"], ids["hidden"], ids["off"])
	addToEvents(t, db, ericsson.ID, ids["layoffs"])

	cases := map[string]struct {
		event string
		want  []string
	}{
		"acq":     {ids["acq"], []string{volvo.ID}},
		"layoffs": {ids["layoffs"], []string{ericsson.ID}},
		"hidden":  {ids["hidden"], nil},
		"off":     {ids["off"], nil},
		"unknown": {"00000000-0000-0000-0000-000000000000", nil},
		"none":    {"", []string{ericsson.ID, volvo.ID}},
		"urn":     {"urn:uuid:" + ids["acq"], []string{volvo.ID}},
	}

	for name, c := range cases {
		if got, _ := listIDs(t, s, domain.PostFilter{Event: c.event}); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}

	for _, err := range s.ListPosts(context.Background(), domain.PostFilter{Event: "abc"}) {
		if !errors.Is(err, domain.ErrInvalidFilter) {
			t.Errorf("malformed: err %v", err)
		}
	}
}

func TestPublishedReview(t *testing.T) {
	ctx := t.Context()
	db := dbtest.New(t)
	d, s := seedSource(t, db, "https://a.example", "https://a.example/feed")
	store := NewPostStore(db)
	for _, draft := range []bool{false, true} {
		url := fmt.Sprintf("https://a.example/%t", draft)
		id := seedPost(t, db, s, d, url, "sv", "Published", nil, "0", "0")
		if !draft {
			if _, err := db.Exec(ctx, "UPDATE posts SET raw_revision=1 WHERE id=$1", id); err != nil {
				t.Fatal(err)
			}
		} else if _, err := db.Exec(ctx, "UPDATE raw_posts SET status='extracted' WHERE url=$1", url); err != nil {
			t.Fatal(err)
		}
		p, err := store.NextReview(ctx, 4, "2100-01-01T00:00:00Z")
		if err != nil || p.Title != "Published" || p.Content != "body" {
			t.Fatal(p, err)
		}
		out := map[string]any{"version": 4, "path": ""}
		if err = store.SaveReview(ctx, p, 4, out, true); err != nil {
			t.Fatal(err)
		}
		if err = store.SaveReview(ctx, p, 4, out, true); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal("double review", err)
		}
		if _, err = store.NextReview(ctx, 4, "2100-01-01T00:00:00Z"); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal("requeued", err)
		}
		if _, err = store.GetPost(ctx, id); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal("visible", err)
		}
		var status string
		if err = db.QueryRow(ctx, "SELECT status FROM raw_posts WHERE id=$1", p.ID).Scan(&status); err != nil || draft && status != "extracted" || !draft && status != "rejected" {
			t.Fatal(status, err)
		}
	}
	for p, err := range store.ListPosts(ctx, domain.PostFilter{}) {
		t.Fatal("rejected article in feed", p, err)
	}
}

func TestReviewRestoresCorrectedArticle(t *testing.T) {
	ctx := t.Context()
	db := dbtest.New(t)
	d, s := seedSource(t, db, "https://a.example", "https://a.example/feed")
	store := NewPostStore(db)
	id := seedPost(t, db, s, d, "https://a.example/essay", "sv", "Old", nil, "0", "0")
	if _, err := db.Exec(ctx, `UPDATE posts SET raw_revision=1,editorial_review='{"version":4,"path":""}';
 UPDATE raw_posts SET revision=2,status='extracted',content='{"title":"Essay","content":"Full text"}'`); err != nil {
		t.Fatal(err)
	}
	p, err := store.NextReview(ctx, 5, "2100-01-01T00:00:00Z")
	if err != nil || p.Revision != 2 || p.Content != "Full text" || p.Title != "Essay" {
		t.Fatal(p, err)
	}
	out := map[string]any{"version": 5, "path": "analysis", "scores": map[string]float64{"article": .98}}
	if err = store.SaveReview(ctx, p, 5, out, false); err != nil {
		t.Fatal(err)
	}
	if got, err := store.ReviewScores(ctx, p, 5); err != nil || got["article"] != .98 {
		t.Fatal(got, err)
	}
	changed := p
	changed.Content = "different"
	if got, err := store.ReviewScores(ctx, changed, 5); err != nil || got != nil {
		t.Fatal(got, err)
	}
	if got, err := store.ReviewScores(ctx, p, 4); err != nil || got != nil {
		t.Fatal(got, err)
	}
	restored, err := store.GetPost(ctx, id)
	if err != nil || restored.Content != p.Content || restored.Title != p.Title {
		t.Fatal(restored, err)
	}
	var status string
	if err = db.QueryRow(ctx, "SELECT status FROM raw_posts WHERE id=$1", p.ID).Scan(&status); err != nil || status != "published" {
		t.Fatal(status, err)
	}
	if _, err = store.NextReview(ctx, 5, "2100-01-01T00:00:00Z"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("requeued", err)
	}
}

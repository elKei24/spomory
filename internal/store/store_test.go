package store

import (
	"context"
	"testing"
	"time"
)

func openTest(t *testing.T) (*Store, context.Context, string) {
	t.Helper()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	ctx := context.Background()
	u, err := s.UpsertUser(ctx, "spotify-u1", "U1", "r", "a", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return s, ctx, u.ID
}

func TestEpisodeProgress(t *testing.T) {
	s, ctx, uid := openTest(t)
	for _, a := range []Album{
		{ID: "ep1", Name: "ASOT 1", Artists: "Armin", TotalTracks: 10},
		{ID: "ep2", Name: "ASOT 2", Artists: "Armin", TotalTracks: 10},
	} {
		if err := s.UpsertAlbum(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	play := func(album string, track int, at time.Time) Play {
		return Play{UserID: uid, PlayedAt: at, TrackID: album + "-" + string(rune('a'+track)), TrackName: "T", Artists: "A",
			AlbumID: album, DiscNumber: 1, TrackNumber: track, DurationMS: 1000}
	}
	plays := []Play{
		// ep1 fully played
		play("ep1", 8, base), play("ep1", 9, base.Add(time.Minute)), play("ep1", 10, base.Add(2*time.Minute)),
		// ep2: skipped ahead to 7, then went back to 3 -> last=3, furthest=7
		play("ep2", 7, base.Add(time.Hour)), play("ep2", 3, base.Add(2*time.Hour)),
	}
	n, err := s.InsertPlays(ctx, plays)
	if err != nil || n != 5 {
		t.Fatalf("InsertPlays: n=%d err=%v", n, err)
	}
	// Re-inserting is a no-op.
	if n, _ := s.InsertPlays(ctx, plays); n != 0 {
		t.Fatalf("duplicate insert added %d rows", n)
	}
	showID, err := s.CreateShow(ctx, Show{UserID: uid, Name: "ASOT", TitlePattern: `ASOT (\d+)`})
	if err != nil {
		t.Fatal(err)
	}
	eps := []Episode{{ShowID: showID, AlbumID: "ep1", EpisodeNumber: 1}, {ShowID: showID, AlbumID: "ep2", EpisodeNumber: 2}}
	if err := s.ReplaceEpisodes(ctx, uid, eps); err != nil {
		t.Fatal(err)
	}
	prog, err := s.ListEpisodeProgress(ctx, uid, showID)
	if err != nil {
		t.Fatal(err)
	}
	if len(prog) != 2 {
		t.Fatalf("got %d episodes, want 2", len(prog))
	}
	e2, e1 := prog[0], prog[1]
	if e2.EpisodeNumber != 2 || e1.EpisodeNumber != 1 {
		t.Fatalf("order wrong: %d, %d", e2.EpisodeNumber, e1.EpisodeNumber)
	}
	if e2.LastTrack != 3 || e2.FurthestTrack != 7 || e2.Done() || e2.PlayCount != 2 {
		t.Errorf("ep2: last=%d furthest=%d done=%v plays=%d", e2.LastTrack, e2.FurthestTrack, e2.Done(), e2.PlayCount)
	}
	if e1.LastTrack != 10 || !e1.Done() {
		t.Errorf("ep1: last=%d done=%v", e1.LastTrack, e1.Done())
	}
	if !e2.LastPlayedAt.Equal(base.Add(2 * time.Hour)) {
		t.Errorf("ep2 last played %v", e2.LastPlayedAt)
	}

	// Manual done survives a rebuild.
	if err := s.SetManualDone(ctx, uid, showID, "ep2", true); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceEpisodes(ctx, uid, eps); err != nil {
		t.Fatal(err)
	}
	prog, _ = s.ListEpisodeProgress(ctx, uid, showID)
	if !prog[0].ManualDone || !prog[0].Done() {
		t.Errorf("manual done lost on rebuild")
	}

	// A discovered, never played episode is listed as unheard.
	if err := s.UpsertAlbum(ctx, Album{ID: "ep3", Name: "ASOT 3", Artists: "Armin", ArtistIDs: "armin", TotalTracks: 10, ReleaseDate: "2026-12-24"}); err != nil {
		t.Fatal(err)
	}
	eps = append(eps, Episode{ShowID: showID, AlbumID: "ep3", EpisodeNumber: 3})
	if err := s.ReplaceEpisodes(ctx, uid, eps); err != nil {
		t.Fatal(err)
	}
	prog, _ = s.ListEpisodeProgress(ctx, uid, showID)
	if len(prog) != 3 || prog[0].EpisodeNumber != 3 || !prog[0].Unheard() || prog[0].Done() || prog[0].ReleaseDate != "2026-12-24" {
		t.Errorf("unheard episode: %+v", prog[0])
	}
	ids, without, err := s.ShowArtistIDs(ctx, uid, showID)
	if err != nil || len(ids) != 1 || ids[0] != "armin" || len(without) != 2 {
		t.Errorf("ShowArtistIDs = %v %v %v", ids, without, err)
	}
	// The empty artist_ids of a later upsert do not erase stored ones.
	if err := s.UpsertAlbum(ctx, Album{ID: "ep3", Name: "ASOT 3", Artists: "Armin", TotalTracks: 10}); err != nil {
		t.Fatal(err)
	}
	ids, _, _ = s.ShowArtistIDs(ctx, uid, showID)
	if len(ids) != 1 {
		t.Errorf("artist ids lost on upsert: %v", ids)
	}

	// Unassigned listing excludes matched albums.
	if err := s.UpsertAlbum(ctx, Album{ID: "pop", Name: "Pop", Artists: "P", TotalTracks: 12}); err != nil {
		t.Fatal(err)
	}
	s.InsertPlays(ctx, []Play{play("pop", 1, base.Add(3*time.Hour))})
	un, err := s.ListPlayedAlbums(ctx, uid, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(un) != 1 || un[0].ID != "pop" {
		t.Errorf("unassigned = %+v", un)
	}
}

func TestMigrationDropsRawJSON(t *testing.T) {
	path := t.TempDir() + "/old.db"
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate the old schema: a raw_json column with data in it.
	if _, err := s.db.Exec(`ALTER TABLE plays ADD COLUMN raw_json TEXT NOT NULL DEFAULT ''`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	u, _ := s.UpsertUser(ctx, "u", "U", "r", "a", time.Now())
	if _, err := s.db.Exec(`INSERT INTO plays (user_id, played_at, track_id, track_name, artists, album_id, disc_number, track_number, duration_ms, raw_json) VALUES (?, 1, 't', 'T', 'A', 'al', 1, 1, 1, '{"big":"blob"}')`, u.ID); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('plays') WHERE name = 'raw_json'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Error("raw_json column still present after migration")
	}
	if c, _ := s.CountPlays(ctx, u.ID); c != 1 {
		t.Errorf("plays lost in migration: %d", c)
	}
}

// Ids of deleted rows are never handed out again: users have random UUIDs,
// the integer ids are AUTOINCREMENT. A session cookie that outlives its
// account must not fit the next one.
func TestIDsNotReused(t *testing.T) {
	s, ctx, uid := openTest(t)
	showID, err := s.CreateShow(ctx, Show{UserID: uid, Name: "A", TitlePattern: `A (\d+)`})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteShow(ctx, uid, showID); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.CreateShow(ctx, Show{UserID: uid, Name: "B", TitlePattern: `B (\d+)`}); again == showID {
		t.Errorf("show id %d reused after delete", showID)
	}
	if err := s.DeleteUser(ctx, uid); err != nil {
		t.Fatal(err)
	}
	next, err := s.UpsertUser(ctx, "spotify-u2", "U2", "r", "a", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if next.ID == uid || len(next.ID) != 36 {
		t.Errorf("user id %q after deleting %q", next.ID, uid)
	}
	if _, err := s.GetUser(ctx, uid); err != ErrNotFound {
		t.Errorf("deleted user still found: %v", err)
	}
}

func TestPing(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Ping(context.Background()); err != nil {
		t.Fatalf("Ping on open store: %v", err)
	}
	st.Close()
	if err := st.Ping(context.Background()); err == nil {
		t.Fatal("Ping on closed store succeeded")
	}
}

func TestCleanup(t *testing.T) {
	s, ctx, uid := openTest(t)
	const day = 24 * time.Hour
	const keep = 90 * day
	now := time.Now()
	for _, id := range []string{"show", "other", "unheard", "orphan"} {
		if err := s.UpsertAlbum(ctx, Album{ID: id, Name: id}); err != nil {
			t.Fatal(err)
		}
	}
	showID, err := s.CreateShow(ctx, Show{UserID: uid, Name: "S", TitlePattern: `S (\d+)`})
	if err != nil {
		t.Fatal(err)
	}
	assign := func(albums ...string) {
		t.Helper()
		var eps []Episode
		for i, a := range albums {
			eps = append(eps, Episode{ShowID: showID, AlbumID: a, EpisodeNumber: i + 1})
		}
		if err := s.ReplaceEpisodes(ctx, uid, eps); err != nil {
			t.Fatal(err)
		}
	}
	assign("show", "unheard")
	if _, err := s.InsertPlays(ctx, []Play{
		{UserID: uid, AlbumID: "show", TrackID: "a", PlayedAt: now.Add(-400 * day)},
		{UserID: uid, AlbumID: "other", TrackID: "b", PlayedAt: now.Add(-400 * day)},
		{UserID: uid, AlbumID: "other", TrackID: "c", PlayedAt: now.Add(80 * day)},
	}); err != nil {
		t.Fatal(err)
	}
	check := func(step string, at time.Time, wantPlays, wantAlbums int64) {
		t.Helper()
		plays, albums, err := s.Cleanup(ctx, at, keep)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if plays != wantPlays || albums != wantAlbums {
			t.Errorf("%s: deleted %d plays, %d albums; want %d, %d", step, plays, albums, wantPlays, wantAlbums)
		}
	}
	check("fresh albums and first sighting are spared", now, 0, 0)
	check("album without play or episode", now.Add(2*day), 0, 1)
	check("just before the end", now.Add(89*day), 0, 0)
	check("old unassigned play only", now.Add(91*day), 1, 0)

	// A rule that stops matching for a while must not cost the history.
	assign("unheard")
	check("show play newly unassigned", now.Add(92*day), 0, 0)
	assign("show", "unheard")
	check("rule fixed", now.Add(93*day), 0, 0)
	assign("unheard")
	check("unassigned again, period restarts", now.Add(100*day), 0, 0)
	check("still within the new period", now.Add(185*day), 1, 1) // the recent play of "other" is due
	check("period over", now.Add(191*day), 1, 1)

	// Without the user nothing refers to the last album.
	if err := s.DeleteUser(ctx, uid); err != nil {
		t.Fatal(err)
	}
	check("after disconnect", now.Add(192*day), 0, 1)
}

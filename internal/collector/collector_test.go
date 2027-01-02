package collector

import (
	"bytes"
	"context"
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/elKei24/spomory/internal/app"
	"github.com/elKei24/spomory/internal/secrets"
	"github.com/elKei24/spomory/internal/spotify"
	"github.com/elKei24/spomory/internal/spotifytest"
	"github.com/elKei24/spomory/internal/store"
)

func setup(t *testing.T) (*spotifytest.Fake, *app.App, *Collector, string) {
	t.Helper()
	fake := spotifytest.New()
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _ := secrets.New(bytes.Repeat([]byte{1}, 32))
	sp := spotify.New("cid", "", "http://x/cb")
	sp.AccountsURL, sp.APIURL = srv.URL, srv.URL+"/v1"
	a := app.New(st, sp, box, slog.New(slog.NewTextHandler(bytes.NewBuffer(nil), nil)))
	u, err := a.ConnectUser(context.Background(), spotify.User{ID: "fakeuser", DisplayName: "F"},
		spotify.Token{AccessToken: "access-0", RefreshToken: "refresh-0", Expiry: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	return fake, a, New(a, time.Hour, 3*time.Minute, 15*time.Minute), u.ID
}

func TestPollStoresPlaysAndProgress(t *testing.T) {
	fake, a, c, uid := setup(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	fake.AddAlbum(spotifytest.Album{ID: "asot1", Name: "ASOT 1", Artists: []string{"Armin van Buuren"}, TotalTracks: 30})
	fake.Listen("asot1", 1, 6, now.Add(-time.Hour))
	if _, err := a.Store.CreateShow(ctx, store.Show{UserID: uid, Name: "ASOT", TitlePattern: `^ASOT\s*(?P<episode>\d+)`}); err != nil {
		t.Fatal(err)
	}

	if err := c.PollUser(ctx, uid); err != nil {
		t.Fatal(err)
	}
	if st := c.Status(uid); st.NewPlays != 6 || st.LastError != "" {
		t.Fatalf("status after first poll: %+v", st)
	}
	ov, err := a.Overview(ctx, uid)
	if err != nil {
		t.Fatal(err)
	}
	if len(ov) != 1 || ov[0].Current == nil {
		t.Fatalf("overview: %+v", ov)
	}
	cur := ov[0].Current
	if cur.EpisodeNumber != 1 || cur.LastTrack != 6 || cur.TotalTracks != 30 || cur.Done() {
		t.Errorf("current: ep=%d track=%d total=%d done=%v", cur.EpisodeNumber, cur.LastTrack, cur.TotalTracks, cur.Done())
	}

	// Second poll with nothing new: no duplicates, cursor honoured.
	if err := c.PollUser(ctx, uid); err != nil {
		t.Fatal(err)
	}
	if n, _ := a.Store.CountPlays(ctx, uid); n != 6 {
		t.Errorf("plays after idle poll = %d", n)
	}
	if st := c.Status(uid); st.NewPlays != 0 {
		t.Errorf("NewPlays after idle poll = %d", st.NewPlays)
	}

	// Listen further: only the new plays arrive.
	fake.Listen("asot1", 7, 9, now.Add(-10*time.Minute))
	if err := c.PollUser(ctx, uid); err != nil {
		t.Fatal(err)
	}
	if st := c.Status(uid); st.NewPlays != 3 {
		t.Errorf("NewPlays = %d, want 3", st.NewPlays)
	}
	ov, _ = a.Overview(ctx, uid)
	if ov[0].Current.LastTrack != 9 {
		t.Errorf("last track = %d, want 9", ov[0].Current.LastTrack)
	}
	gaps, _ := a.Store.ListGaps(ctx, uid, 10)
	if len(gaps) != 0 {
		t.Errorf("unexpected gaps: %+v", gaps)
	}
}

func TestPollDetectsGapAndRateLimit(t *testing.T) {
	fake, a, c, uid := setup(t)
	ctx := context.Background()
	now := time.Now()
	fake.AddAlbum(spotifytest.Album{ID: "x", Name: "X", Artists: []string{"Y"}, TotalTracks: 100})
	fake.Listen("x", 1, 10, now.Add(-10*time.Hour))
	if err := c.PollUser(ctx, uid); err != nil {
		t.Fatal(err)
	}
	// 60 more plays: Spotify's window only shows the newest 50 -> gap.
	fake.Listen("x", 11, 70, now.Add(-time.Hour))
	if err := c.PollUser(ctx, uid); err != nil {
		t.Fatal(err)
	}
	gaps, _ := a.Store.ListGaps(ctx, uid, 10)
	if len(gaps) != 1 {
		t.Fatalf("gaps = %+v, want 1", gaps)
	}
	if n, _ := a.Store.CountPlays(ctx, uid); n != 60 {
		t.Errorf("plays = %d, want 60", n)
	}

	fake.FailWith = 429
	err := c.PollUser(ctx, uid)
	if err == nil {
		t.Fatal("expected error")
	}
	st := c.Status(uid)
	if st.PausedUntil.Before(now.Add(5*time.Second)) || st.LastError == "" {
		t.Errorf("status after 429: %+v", st)
	}
	fake.FailWith = 0
	// Paused: poll is skipped without error.
	if err := c.PollUser(ctx, uid); err != nil {
		t.Errorf("paused poll returned %v", err)
	}
}

func TestTokenRefresh(t *testing.T) {
	fake, a, _, uid := setup(t)
	ctx := context.Background()
	// Expire the token.
	u, _ := a.Store.GetUser(ctx, uid)
	if err := a.Store.UpdateTokens(ctx, uid, u.RefreshTokenEnc, u.AccessTokenEnc, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	tok, err := a.AccessToken(ctx, uid)
	if err != nil {
		t.Fatal(err)
	}
	if tok != "access-1" || fake.Refreshes != 1 {
		t.Errorf("token=%q refreshes=%d", tok, fake.Refreshes)
	}
	// Rotated refresh token persisted.
	u, _ = a.Store.GetUser(ctx, uid)
	r, _ := a.Secrets.Decrypt(u.RefreshTokenEnc)
	if r != "refresh-1" {
		t.Errorf("refresh token not rotated: %q", r)
	}
}

func TestDiscoverFindsUnheardEpisodes(t *testing.T) {
	fake, a, c, uid := setup(t)
	ctx := context.Background()
	fake.Demo(time.Now())
	if _, err := a.Store.CreateShow(ctx, store.Show{UserID: uid, Name: "ASOT", TitlePattern: `^ASOT\s*(?P<episode>\d+)`, ArtistFilter: "Armin"}); err != nil {
		t.Fatal(err)
	}
	if err := c.PollUser(ctx, uid); err != nil { // polls and, first time, discovers
		t.Fatal(err)
	}
	st := c.Status(uid)
	if st.LastDiscoveryError != "" || st.NewEpisodes != 2 {
		t.Fatalf("discovery status: %+v", st)
	}
	ov, err := a.Overview(ctx, uid)
	if err != nil {
		t.Fatal(err)
	}
	s := ov[0]
	if len(s.Unheard) != 2 || s.Unheard[0].EpisodeNumber != 1252 || s.Unheard[1].EpisodeNumber != 1251 {
		t.Fatalf("unheard: %+v", s.Unheard)
	}
	if s.Unheard[0].ReleaseDate != "2026-12-24" || s.Unheard[0].TotalTracks != 29 || !s.Unheard[0].Unheard() {
		t.Errorf("unheard[0]: %+v", s.Unheard[0])
	}
	if s.Current == nil || s.Current.EpisodeNumber != 1250 {
		t.Errorf("current should still be the last heard episode, got %+v", s.Current)
	}
	if s.Done != 1 || s.InProgress != 2 {
		t.Errorf("counts done=%d inprogress=%d", s.Done, s.InProgress)
	}
	// The single by the same artist is not an episode and must not be cached.
	known, _ := a.Store.KnownAlbums(ctx, []string{"armin-single", "asot1251"})
	if known["armin-single"] || !known["asot1251"] {
		t.Errorf("known albums: %+v", known)
	}
	// A second discovery finds nothing new and does not duplicate.
	access, _ := a.AccessToken(ctx, uid)
	c.Discover(ctx, uid, access)
	if st := c.Status(uid); st.NewEpisodes != 0 || st.LastDiscoveryError != "" {
		t.Errorf("second discovery: %+v", st)
	}
	// Skipping an unheard episode takes it out of the new list.
	if err := a.Store.SetManualDone(ctx, uid, s.Show.ID, "asot1252", true); err != nil {
		t.Fatal(err)
	}
	ov, _ = a.Overview(ctx, uid)
	if len(ov[0].Unheard) != 1 || ov[0].Done != 2 {
		t.Errorf("after skip: unheard=%d done=%d", len(ov[0].Unheard), ov[0].Done)
	}
}

func TestRunCleansUpOncePerDay(t *testing.T) {
	_, a, c, uid := setup(t)
	ctx := context.Background()
	if _, err := a.Store.InsertPlays(ctx, []store.Play{{UserID: uid, AlbumID: "old", TrackID: "t", PlayedAt: time.Now().Add(-2 * app.UnassignedRetention)}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.Store.Cleanup(ctx, time.Now().Add(-app.UnassignedRetention-time.Hour), app.UnassignedRetention); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		n, err := a.Store.CountPlays(ctx, uid)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	c.lastCleanup = time.Now()
	c.pollUsers(ctx, true)
	if n := count(); n != 1 {
		t.Fatalf("plays right after a cleanup = %d, want 1", n)
	}
	c.lastCleanup = time.Now().Add(-cleanupInterval)
	c.pollUsers(ctx, true)
	if n := count(); n != 0 {
		t.Errorf("plays after the daily cleanup = %d, want 0", n)
	}
}

func TestPollsMoreOftenWhileListeningToAShow(t *testing.T) {
	fake, a, c, uid := setup(t) // Interval is one hour
	ctx := context.Background()
	fake.AddAlbum(spotifytest.Album{ID: "x", Name: "X 1", Artists: []string{"Y"}, TotalTracks: 100})
	fake.AddAlbum(spotifytest.Album{ID: "other", Name: "Other", Artists: []string{"Y"}, TotalTracks: 100})
	if _, err := a.Store.CreateShow(ctx, store.Show{UserID: uid, Name: "X", TitlePattern: `^X (?P<episode>\d+)`}); err != nil {
		t.Fatal(err)
	}
	lastPoll := func(ago time.Duration) {
		c.setStatus(uid, func(s *Status) { s.LastPoll = time.Now().Add(-ago) })
	}
	expect := func(what string, want bool) {
		t.Helper()
		if got := c.due(ctx, uid); got != want {
			t.Errorf("%s: due = %v, want %v", what, got, want)
		}
	}
	expect("never polled", true)

	fake.Listen("x", 1, 1, time.Now().Add(-2*c.ListeningTimeout))
	if err := c.PollUser(ctx, uid); err != nil {
		t.Fatal(err)
	}
	lastPoll(c.Active)
	expect("idle, short after a poll", false)
	lastPoll(c.Interval)
	expect("idle, after the normal interval", true)

	fake.Listen("other", 1, 1, time.Now().Add(-6*time.Minute))
	c.pollUsers(ctx, false)
	if st := c.Status(uid); st.NewPlays != 1 {
		t.Fatalf("NewPlays = %d, want 1", st.NewPlays)
	}
	lastPoll(c.Active)
	expect("listening to something else, after the active interval", false)
	lastPoll(c.Interval)
	expect("listening to something else, after the normal interval", true)

	fake.Listen("x", 2, 2, time.Now().Add(-4*time.Minute))
	c.pollUsers(ctx, false) // due, picks up the new play
	if st := c.Status(uid); st.NewPlays != 1 {
		t.Fatalf("NewPlays = %d, want 1", st.NewPlays)
	}
	expect("listening to a show, right after a poll", false)
	lastPoll(c.Active)
	expect("listening to a show, after the active interval", true)

	// Switching to something else ends it, however recent the show's play is.
	fake.Listen("other", 2, 2, time.Now().Add(-2*time.Minute))
	c.pollUsers(ctx, false)
	lastPoll(c.Active)
	expect("switched from a show to something else", false)

	fake.Listen("x", 3, 3, time.Now())
	lastPoll(time.Minute)
	c.pollUsers(ctx, false) // not due
	if n, _ := a.Store.CountPlays(ctx, uid); n != 4 {
		t.Errorf("plays = %d, want 4: polled a user who was not due", n)
	}

	recent := time.Now().Add(-20 * time.Minute)
	if c.Listening(recent) {
		t.Error("a play 20 minutes ago should not count as listening with a timeout of 15m")
	}
	c.ListeningTimeout = 30 * time.Minute
	if !c.Listening(recent) {
		t.Error("a play 20 minutes ago should count as listening with a timeout of 30m")
	}
	c.Interval = time.Minute
	if got := c.ActiveInterval(); got != time.Minute {
		t.Errorf("ActiveInterval = %v, must not exceed Interval", got)
	}
}

// ASOT 1310 is also released as a year mix without the spoken intro. Spotify
// reports the songs of the latter when the former is played.
func TestPlaysCountForTheAlbumTheyWerePlayedFrom(t *testing.T) {
	fake, a, c, uid := setup(t)
	ctx := context.Background()
	armin := []string{"Armin van Buuren"}
	fake.AddAlbum(spotifytest.Album{ID: "asot1310", Name: "ASOT 1310 (Year Mix 2026)", Artists: armin, TotalTracks: 5, Tracks: []spotifytest.Track{
		{Name: "A State of Trance (ASOT 1310) - Intro", Artists: armin, Seconds: 43},
		{Name: "It started with a feeling (Mixed)", Artists: armin, Seconds: 168},
		{Name: "Like A Child (Mixed)", Artists: armin, Seconds: 87},
		{Name: "Twice (Mixed)", Artists: armin, Seconds: 87},
		{Name: "Outro", Artists: armin, Seconds: 79},
	}})
	fake.AddAlbum(spotifytest.Album{ID: "mix", Name: "Year Mix 2026", Artists: armin, TotalTracks: 5, Tracks: []spotifytest.Track{
		{Name: "It started with a feeling. (Mixed)", Artists: armin, Seconds: 168},
		{Name: "Like A Child (Mixed)", Artists: armin, Seconds: 87},
		{Name: "Twice (Mixed)", Artists: armin, Seconds: 87},
		{Name: "Another Outro", Artists: armin, Seconds: 79},
		{Name: "Bonus", Artists: []string{"Someone Else"}, Seconds: 300},
	}})
	if _, err := a.Store.CreateShow(ctx, store.Show{UserID: uid, Name: "ASOT", TitlePattern: `^ASOT\s*(?P<episode>\d+)`}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	// A play stored by an earlier version, and no newer one to report.
	if _, err := a.Store.InsertPlays(ctx, []store.Play{{UserID: uid, PlayedAt: now.Add(-time.Hour), TrackID: "mix-t01", TrackName: "It started with a feeling. (Mixed)",
		Artists: "Armin van Buuren", AlbumID: "mix", DiscNumber: 1, TrackNumber: 1, DurationMS: 168000, ContextURI: "spotify:album:asot1310"}}); err != nil {
		t.Fatal(err)
	}
	expect := func(track, plays int) {
		t.Helper()
		if err := c.PollUser(ctx, uid); err != nil {
			t.Fatal(err)
		}
		ov, err := a.Overview(ctx, uid)
		if err != nil {
			t.Fatal(err)
		}
		cur := ov[0].Current
		if cur == nil || cur.AlbumID != "asot1310" || cur.LastTrack != track || cur.PlayCount != plays {
			t.Fatalf("current = %+v, want track %d after %d plays", cur, track, plays)
		}
		if cur.FurthestTrack != track {
			t.Errorf("furthest track = %d, want %d", cur.FurthestTrack, track)
		}
	}
	expect(2, 1)

	play := func(track int, ago time.Duration, from string) {
		fake.History = append(fake.History, spotifytest.Play{AlbumID: "mix", Track: track, PlayedAt: now.Add(-ago), ContextAlbumID: from})
	}
	play(2, 30*time.Minute, "asot1310")
	play(3, 25*time.Minute, "asot1310")
	expect(4, 3) // "Twice" is as long as the song before, the title decides
	play(4, 20*time.Minute, "asot1310")
	expect(5, 4) // other title, same artist and length

	// Not on that album, on an unknown album, or really played from the mix.
	play(5, 15*time.Minute, "asot1310")
	play(1, 10*time.Minute, "gone")
	play(1, 5*time.Minute, "")
	expect(5, 4)
	if open, err := a.Store.ListMisattributedPlays(ctx, uid); err != nil || len(open) != 0 {
		t.Errorf("plays left to attribute: %+v, %v", open, err)
	}
	if n, _ := a.Store.CountPlays(ctx, uid); n != 7 {
		t.Errorf("plays = %d, want 7", n)
	}
}

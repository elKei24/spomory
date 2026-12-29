// Package collector polls Spotify's recently-played list for every user and
// stores the plays before they scroll out of Spotify's 50-track window.
package collector

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/elKei24/spomory/internal/app"
	"github.com/elKei24/spomory/internal/spotify"
	"github.com/elKei24/spomory/internal/store"
)

// Status describes the last poll of one user.
type Status struct {
	LastPoll    time.Time
	LastSuccess time.Time
	LastError   string
	NewPlays    int
	PausedUntil time.Time
}

// Collector runs the polling loop.
type Collector struct {
	App      *app.App
	Interval time.Duration

	mu     sync.Mutex
	status map[int64]*Status
	wake   chan struct{}
}

// New creates a collector.
func New(a *app.App, interval time.Duration) *Collector {
	return &Collector{App: a, Interval: interval, status: map[int64]*Status{}, wake: make(chan struct{}, 1)}
}

// Run polls all users every Interval until ctx is cancelled. A call to
// PollNow triggers an immediate round.
func (c *Collector) Run(ctx context.Context) {
	t := time.NewTicker(c.Interval)
	defer t.Stop()
	c.pollAll(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.pollAll(ctx)
		case <-c.wake:
			c.pollAll(ctx)
		}
	}
}

// PollNow asks the running loop to poll as soon as possible.
func (c *Collector) PollNow() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Status returns the last known status for a user.
func (c *Collector) Status(userID int64) Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s := c.status[userID]; s != nil {
		return *s
	}
	return Status{}
}

func (c *Collector) setStatus(userID int64, f func(*Status)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.status[userID]
	if s == nil {
		s = &Status{}
		c.status[userID] = s
	}
	f(s)
}

func (c *Collector) pollAll(ctx context.Context) {
	users, err := c.App.Store.ListUsers(ctx)
	if err != nil {
		c.App.Log.Error("listing users", "err", err)
		return
	}
	for _, u := range users {
		if ctx.Err() != nil {
			return
		}
		if err := c.PollUser(ctx, u.ID); err != nil {
			c.App.Log.Warn("poll failed", "user", u.SpotifyUserID, "err", err)
		}
	}
}

// PollUser fetches new plays for one user, fills the album cache and
// re-derives the episodes.
func (c *Collector) PollUser(ctx context.Context, userID int64) error {
	if until := c.Status(userID).PausedUntil; time.Now().Before(until) {
		return nil
	}
	c.setStatus(userID, func(s *Status) { s.LastPoll = time.Now() })
	n, err := c.pollUser(ctx, userID)
	c.setStatus(userID, func(s *Status) {
		if err != nil {
			s.LastError = err.Error()
			var ae *spotify.APIError
			if errors.As(err, &ae) && ae.Status == 429 {
				wait := ae.RetryAfter
				if wait <= 0 {
					wait = 5 * time.Minute
				}
				s.PausedUntil = time.Now().Add(wait)
			}
			return
		}
		s.LastError = ""
		s.LastSuccess = time.Now()
		s.NewPlays = n
	})
	return err
}

func (c *Collector) pollUser(ctx context.Context, userID int64) (int, error) {
	u, err := c.App.Store.GetUser(ctx, userID)
	if err != nil {
		return 0, err
	}
	access, err := c.App.AccessToken(ctx, userID)
	if err != nil {
		return 0, err
	}
	rp, err := c.App.Spotify.RecentlyPlayed(ctx, access, u.HistoryCursor)
	if err != nil {
		return 0, err
	}
	if len(rp.Items) == 0 {
		return 0, nil
	}
	plays := make([]store.Play, 0, len(rp.Items))
	var newest, oldest time.Time
	for _, it := range rp.Items {
		if it.Track.ID == "" || it.Track.Album.ID == "" {
			continue // local files and the like
		}
		p := store.Play{
			UserID:      userID,
			PlayedAt:    it.PlayedAt,
			TrackID:     it.Track.ID,
			TrackName:   it.Track.Name,
			Artists:     it.Track.ArtistNames(),
			AlbumID:     it.Track.Album.ID,
			DiscNumber:  it.Track.DiscNumber,
			TrackNumber: it.Track.TrackNumber,
			DurationMS:  it.Track.DurationMS,
			RawJSON:     string(it.Raw),
		}
		if it.Context != nil {
			p.ContextURI = it.Context.URI
		}
		plays = append(plays, p)
		if newest.IsZero() || it.PlayedAt.After(newest) {
			newest = it.PlayedAt
		}
		if oldest.IsZero() || it.PlayedAt.Before(oldest) {
			oldest = it.PlayedAt
		}
	}
	n, err := c.App.Store.InsertPlays(ctx, plays)
	if err != nil {
		return 0, err
	}
	// The history item carries a simplified album object that has everything
	// we need (name, artists, total_tracks, cover), so no extra request.
	seen := map[string]bool{}
	for _, it := range rp.Items {
		a := it.Track.Album
		if a.ID == "" || seen[a.ID] {
			continue
		}
		seen[a.ID] = true
		if err := c.App.Store.UpsertAlbum(ctx, toStoreAlbum(a)); err != nil {
			return n, err
		}
	}
	// A full window with a cursor set means plays between the cursor and the
	// oldest returned item may have scrolled out before we looked.
	if len(rp.Items) >= 50 && u.HistoryCursor > 0 {
		if err := c.App.Store.InsertGap(ctx, userID, time.UnixMilli(u.HistoryCursor), oldest); err != nil {
			return n, err
		}
		c.App.Log.Warn("possible history gap", "user", u.SpotifyUserID, "from", time.UnixMilli(u.HistoryCursor), "to", oldest)
	}
	cursor := rp.CursorAfter
	if cursor == 0 || newest.UnixMilli() > cursor {
		cursor = newest.UnixMilli()
	}
	if err := c.App.Store.UpdateCursor(ctx, userID, cursor); err != nil {
		return n, err
	}
	if err := c.fillAlbums(ctx, access); err != nil {
		return n, err
	}
	return n, c.App.RebuildEpisodes(ctx, userID)
}

// fillAlbums fetches metadata for albums referenced by plays but still not
// cached (should not happen after the upsert above; kept as a safety net).
func (c *Collector) fillAlbums(ctx context.Context, access string) error {
	ids, err := c.App.Store.MissingAlbums(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		a, err := c.App.Spotify.Album(ctx, access, id)
		if err != nil {
			return err
		}
		if err := c.App.Store.UpsertAlbum(ctx, toStoreAlbum(a)); err != nil {
			return err
		}
	}
	return nil
}

func toStoreAlbum(a spotify.Album) store.Album {
	return store.Album{
		ID:          a.ID,
		Name:        a.Name,
		Artists:     a.ArtistNames(),
		TotalTracks: a.TotalTracks,
		ReleaseDate: a.ReleaseDate,
		ImageURL:    a.Cover(),
		SpotifyURL:  a.ExternalURLs["spotify"],
	}
}

// Package collector polls Spotify's recently-played list for every user and
// stores the plays before they scroll out of Spotify's 50-track window.
package collector

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/elKei24/spomory/internal/app"
	"github.com/elKei24/spomory/internal/spotify"
	"github.com/elKei24/spomory/internal/store"
)

// Status describes the last poll of one user.
type Status struct {
	LastPoll           time.Time
	LastSuccess        time.Time
	LastError          string
	NewPlays           int
	PausedUntil        time.Time
	LastDiscovery      time.Time
	LastDiscoveryError string
	NewEpisodes        int
}

// tick is how often Run checks which users are due for a poll.
const tick = time.Minute

// DiscoveryInterval is how often new episodes are looked up per user.
const DiscoveryInterval = 6 * time.Hour

// cleanupInterval is how often data that is no longer needed is deleted.
const cleanupInterval = 24 * time.Hour

// discoveryPages caps how far back the artist's releases are paged per run.
const discoveryPages = 5

// Collector runs the polling loop.
type Collector struct {
	App *app.App
	// Interval is how often every user is polled, Active how often a user who
	// is listening to one of their shows is. Active has no effect unless it is
	// shorter.
	Interval time.Duration
	Active   time.Duration
	// ListeningTimeout is how long after the newest play a user still counts
	// as listening.
	ListeningTimeout time.Duration

	mu     sync.Mutex
	status map[string]*Status
	wake   chan struct{}

	lastCleanup time.Time // only used by the Run goroutine
}

// New creates a collector.
func New(a *app.App, interval, active, listeningTimeout time.Duration) *Collector {
	return &Collector{App: a, Interval: interval, Active: active, ListeningTimeout: listeningTimeout, status: map[string]*Status{}, wake: make(chan struct{}, 1)}
}

// ActiveInterval is how often users are polled while they are listening to one
// of their shows.
func (c *Collector) ActiveInterval() time.Duration {
	return min(c.Interval, c.Active)
}

// Listening reports whether a user whose newest play happened at lastPlay is
// presumably still listening: the play is within the ListeningTimeout.
// Spotify reports a track only once it has been played, so the newest play is
// always some minutes old while music runs.
func (c *Collector) Listening(lastPlay time.Time) bool {
	return !lastPlay.IsZero() && time.Since(lastPlay) < c.ListeningTimeout
}

// Run polls every user each Interval, or each ActiveInterval while the user
// is listening to one of their shows, until ctx is cancelled. A call to
// PollNow triggers an immediate round for all users.
func (c *Collector) Run(ctx context.Context) {
	t := time.NewTicker(tick)
	defer t.Stop()
	c.pollUsers(ctx, true)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.pollUsers(ctx, false)
		case <-c.wake:
			c.pollUsers(ctx, true)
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
func (c *Collector) Status(userID string) Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s := c.status[userID]; s != nil {
		return *s
	}
	return Status{}
}

func (c *Collector) setStatus(userID string, f func(*Status)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.status[userID]
	if s == nil {
		s = &Status{}
		c.status[userID] = s
	}
	f(s)
}

// due reports whether the user's next poll should happen on this tick. It
// rounds to the nearest tick, so that small delays do not skip one.
func (c *Collector) due(ctx context.Context, userID string) bool {
	interval := c.Interval
	lastPlay, ofShow, err := c.App.Store.LastPlay(ctx, userID)
	if err != nil {
		c.App.Log.Error("reading last play", "user", userID, "err", err)
	} else if ofShow && c.Listening(lastPlay) {
		interval = c.ActiveInterval()
	}
	return time.Since(c.Status(userID).LastPoll) >= interval-tick/2
}

// pollUsers polls the users that are due, or all of them, and runs the daily
// cleanup.
func (c *Collector) pollUsers(ctx context.Context, all bool) {
	users, err := c.App.Store.ListUsers(ctx)
	if err != nil {
		c.App.Log.Error("listing users", "err", err)
		return
	}
	for _, u := range users {
		if ctx.Err() != nil {
			return
		}
		if !all && !c.due(ctx, u.ID) {
			continue
		}
		if err := c.PollUser(ctx, u.ID); err != nil {
			c.App.Log.Warn("poll failed", "user", u.SpotifyUserID, "err", err)
		}
	}
	if time.Since(c.lastCleanup) >= cleanupInterval {
		if err := c.App.Cleanup(ctx); err != nil {
			c.App.Log.Error("cleanup failed", "err", err)
			return
		}
		c.lastCleanup = time.Now()
	}
}

// PollUser fetches new plays for one user, fills the album cache and
// re-derives the episodes.
func (c *Collector) PollUser(ctx context.Context, userID string) error {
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
	if err != nil {
		return err
	}
	if time.Since(c.Status(userID).LastDiscovery) >= DiscoveryInterval {
		if access, err := c.App.AccessToken(ctx, userID); err == nil {
			c.Discover(ctx, userID, access)
		}
	}
	return nil
}

func (c *Collector) pollUser(ctx context.Context, userID string) (int, error) {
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
		return 0, c.updateEpisodes(ctx, userID, access)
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
	return n, c.updateEpisodes(ctx, userID, access)
}

// updateEpisodes brings everything derived from the stored plays up to date.
// It also runs without new plays, to make up for an earlier failure.
func (c *Collector) updateEpisodes(ctx context.Context, userID, access string) error {
	if err := c.App.AttributePlays(ctx, userID, access); err != nil {
		return err
	}
	if err := c.fillAlbums(ctx, access); err != nil {
		return err
	}
	return c.App.RebuildEpisodes(ctx, userID)
}

// Discover looks up new episodes of the user's shows on Spotify: for every
// show it pages through the newest albums of the artists of its known
// episodes, keeps the ones the show's rule matches and stops as soon as a
// page holds only known episodes. Errors are reported in the status, not
// returned, so a failing discovery never blocks history collection.
func (c *Collector) Discover(ctx context.Context, userID string, access string) {
	found, err := c.discover(ctx, userID, access)
	c.setStatus(userID, func(s *Status) {
		s.LastDiscovery = time.Now()
		s.NewEpisodes = found
		s.LastDiscoveryError = ""
		if err != nil {
			s.LastDiscoveryError = err.Error()
		}
	})
	if err != nil {
		c.App.Log.Warn("episode discovery failed", "user", userID, "err", err)
	}
}

func (c *Collector) discover(ctx context.Context, userID string, access string) (int, error) {
	rules, err := c.App.Rules(ctx, userID)
	if err != nil {
		return 0, err
	}
	found := 0
	for _, rule := range rules {
		artistIDs, without, err := c.App.Store.ShowArtistIDs(ctx, userID, rule.Show.ID)
		if err != nil {
			return found, err
		}
		// Albums cached before artist ids were stored: fetch one to learn them.
		if len(artistIDs) == 0 && len(without) > 0 {
			a, err := c.App.Spotify.Album(ctx, access, without[0])
			if err != nil {
				return found, err
			}
			if err := c.App.Store.UpsertAlbum(ctx, toStoreAlbum(a)); err != nil {
				return found, err
			}
			artistIDs = strings.Split(a.ArtistIDs(), ",")
		}
		if len(artistIDs) > 2 {
			artistIDs = artistIDs[:2]
		}
		for _, artistID := range artistIDs {
			if artistID == "" {
				continue
			}
			for page := 0; page < discoveryPages; page++ {
				offset := page * spotify.ArtistAlbumsPageSize
				albums, total, err := c.App.Spotify.ArtistAlbums(ctx, access, artistID, offset)
				if err != nil {
					return found, err
				}
				var matching []string
				for _, al := range albums {
					if _, _, ok := rule.Match(store.Album{Name: al.Name, Artists: al.ArtistNames()}); ok {
						matching = append(matching, al.ID)
					}
				}
				known, err := c.App.Store.KnownAlbums(ctx, matching)
				if err != nil {
					return found, err
				}
				newOnPage := 0
				for _, al := range albums {
					if _, _, ok := rule.Match(store.Album{Name: al.Name, Artists: al.ArtistNames()}); !ok || known[al.ID] {
						continue
					}
					if err := c.App.Store.UpsertAlbum(ctx, toStoreAlbum(al)); err != nil {
						return found, err
					}
					newOnPage++
				}
				found += newOnPage
				if (len(matching) > 0 && newOnPage == 0) || offset+len(albums) >= total || len(albums) == 0 {
					break
				}
			}
		}
	}
	if found > 0 {
		if err := c.App.RebuildEpisodes(ctx, userID); err != nil {
			return found, err
		}
	}
	return found, nil
}

// fillAlbums fetches metadata for albums referenced by plays but still not
// cached, such as those that AttributePlays moved plays to.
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
		ArtistIDs:   a.ArtistIDs(),
		TotalTracks: a.TotalTracks,
		ReleaseDate: a.ReleaseDate,
		ImageURL:    a.Cover(),
		SpotifyURL:  a.ExternalURLs["spotify"],
	}
}

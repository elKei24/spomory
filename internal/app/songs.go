package app

import (
	"context"
	"sync"
	"time"

	"github.com/elKei24/spomory/internal/originals"
	"github.com/elKei24/spomory/internal/spotify"
	"github.com/elKei24/spomory/internal/store"
)

// trackCache keeps the track lists of recently opened episodes in memory, so
// that looking for several originals does not load the same list every time.
type trackCache struct {
	mu      sync.Mutex
	entries map[string]cachedTracks
}

type cachedTracks struct {
	tracks  []spotify.Track
	expires time.Time
}

const (
	trackCacheTTL  = time.Hour
	trackCacheSize = 50
)

func (c *trackCache) get(albumID string) ([]spotify.Track, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[albumID]
	return e.tracks, ok && time.Now().Before(e.expires)
}

func (c *trackCache) put(albumID string, tracks []spotify.Track) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil || len(c.entries) >= trackCacheSize {
		c.entries = map[string]cachedTracks{}
	}
	c.entries[albumID] = cachedTracks{tracks, time.Now().Add(trackCacheTTL)}
}

// Songs returns the tracks of an episode in order.
func (a *App) Songs(ctx context.Context, userID string, ep store.EpisodeProgress) ([]originals.Song, error) {
	tracks, ok := a.tracks.get(ep.AlbumID)
	if !ok {
		access, err := a.AccessToken(ctx, userID)
		if err != nil {
			return nil, err
		}
		if tracks, err = a.Spotify.AlbumTracks(ctx, access, ep.AlbumID); err != nil {
			return nil, err
		}
		a.tracks.put(ep.AlbumID, tracks)
	}
	songs := make([]originals.Song, 0, len(tracks))
	for _, t := range tracks {
		songs = append(songs, originals.Describe(t, ep.AlbumName, ep.ReleaseDate))
	}
	return songs, nil
}

// Original is what was found for a song, and which of it is already saved.
type Original struct {
	originals.Result
	Saved map[string]bool // by track id
	// NeedsReconnect is set if the user connected before Spomory asked for
	// access to the library.
	NeedsReconnect bool
}

type userSearch struct {
	c      *spotify.Client
	access string
}

func (s userSearch) SearchTracks(ctx context.Context, q string, offset int) ([]spotify.Track, error) {
	return s.c.SearchTracks(ctx, s.access, q, offset)
}

// FindOriginal looks for the regular release of a song.
func (a *App) FindOriginal(ctx context.Context, userID string, song originals.Song) (Original, error) {
	access, err := a.AccessToken(ctx, userID)
	if err != nil {
		return Original{}, err
	}
	res, err := originals.Find(ctx, userSearch{a.Spotify, access}, song)
	if err != nil {
		return Original{}, err
	}
	out := Original{Result: res, Saved: map[string]bool{}}
	if len(res.Matches) == 0 {
		return out, nil
	}
	ids := make([]string, 0, len(res.Matches))
	for _, m := range res.Matches {
		ids = append(ids, m.Track.ID)
	}
	saved, err := a.Spotify.SavedTracks(ctx, access, ids)
	if err != nil {
		// The matches are useful without knowing which are saved.
		out.NeedsReconnect = spotify.MissingScope(err)
		a.Log.Warn("checking saved tracks failed", "err", err)
		return out, nil
	}
	for i, id := range ids {
		out.Saved[id] = saved[i]
	}
	return out, nil
}

// SaveTrack adds a track to the user's Liked Songs.
func (a *App) SaveTrack(ctx context.Context, userID, trackID string) error {
	access, err := a.AccessToken(ctx, userID)
	if err != nil {
		return err
	}
	return a.Spotify.SaveTrack(ctx, access, trackID)
}

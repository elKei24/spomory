package app

import (
	"context"
	"errors"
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

// albumTracks returns the tracks of an album, from memory if possible.
func (a *App) albumTracks(ctx context.Context, access, albumID string) ([]spotify.Track, error) {
	if tracks, ok := a.tracks.get(albumID); ok {
		return tracks, nil
	}
	tracks, err := a.Spotify.AlbumTracks(ctx, access, albumID)
	if err != nil {
		return nil, err
	}
	a.tracks.put(albumID, tracks)
	return tracks, nil
}

// Songs returns the tracks of an episode in order.
func (a *App) Songs(ctx context.Context, userID string, ep store.EpisodeProgress) ([]originals.Song, error) {
	access, err := a.AccessToken(ctx, userID)
	if err != nil {
		return nil, err
	}
	tracks, err := a.albumTracks(ctx, access, ep.AlbumID)
	if err != nil {
		return nil, err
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
	// Versions are other versions of the song in the user's Liked Songs.
	Versions []spotify.Track
	Library  LibraryState
	// NeedsReconnect is set if the user connected before Spomory asked for
	// access to the library.
	NeedsReconnect bool
}

// LibraryState says whether Versions could be determined.
type LibraryState int

const (
	LibraryRead LibraryState = iota
	LibraryLoading
	LibraryFailed
)

// libraryWait is how long looking for an original waits for the library.
const libraryWait = 10 * time.Second

type userSearch struct {
	c      *spotify.Client
	access string
}

func (s userSearch) SearchTracks(ctx context.Context, q string, offset int) ([]spotify.Track, error) {
	return s.c.SearchTracks(ctx, s.access, q, offset)
}

// FindOriginal looks for the regular release of a song, and for versions of it
// that the user has saved already.
func (a *App) FindOriginal(ctx context.Context, userID string, song originals.Song) (Original, error) {
	access, err := a.AccessToken(ctx, userID)
	if err != nil {
		return Original{}, err
	}
	type liked struct {
		tracks []spotify.Track
		err    error
	}
	library := make(chan liked, 1)
	if !song.Unknown {
		go func() {
			ctx, cancel := context.WithTimeout(ctx, libraryWait)
			defer cancel()
			tracks, err := a.likedSongs(ctx, userID)
			library <- liked{tracks, err}
		}()
	}
	res, err := originals.Find(ctx, userSearch{a.Spotify, access}, song)
	if err != nil {
		return Original{}, err
	}
	out := Original{Result: res, Saved: map[string]bool{}}
	if song.Unknown {
		return out, nil
	}
	a.checkSaved(ctx, access, &out)
	switch l := <-library; {
	case l.err == nil:
		out.Versions = originals.SavedVersions(res, l.tracks)
	case errors.Is(l.err, ErrLibraryLoading):
		out.Library = LibraryLoading
	default:
		out.Library = LibraryFailed
		out.NeedsReconnect = out.NeedsReconnect || spotify.MissingScope(l.err)
		a.Log.Warn("reading the liked songs failed", "err", l.err)
	}
	return out, nil
}

// checkSaved fills in which matches are saved. They are useful without that,
// so a failure is only logged.
func (a *App) checkSaved(ctx context.Context, access string, out *Original) {
	if len(out.Matches) == 0 {
		return
	}
	ids := make([]string, 0, len(out.Matches))
	for _, m := range out.Matches {
		ids = append(ids, m.Track.ID)
	}
	saved, err := a.Spotify.SavedTracks(ctx, access, ids)
	if err != nil {
		out.NeedsReconnect = spotify.MissingScope(err)
		a.Log.Warn("checking saved tracks failed", "err", err)
		return
	}
	for i, id := range ids {
		out.Saved[id] = saved[i]
	}
}

// SaveTrack adds a track to the user's Liked Songs.
func (a *App) SaveTrack(ctx context.Context, userID, trackID string) error {
	access, err := a.AccessToken(ctx, userID)
	if err != nil {
		return err
	}
	return a.Spotify.SaveTrack(ctx, access, trackID)
}

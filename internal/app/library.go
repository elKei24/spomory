package app

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/elKei24/spomory/internal/spotify"
)

// ErrLibraryLoading is returned while the user's library takes longer to load
// than the caller waits. Loading goes on, so a later call succeeds.
var ErrLibraryLoading = errors.New("the library is still being loaded")

const (
	// libraryTTL is how long an unused library is kept in memory.
	libraryTTL = time.Hour
	// libraryTimeout limits loading a library, 50 songs per request.
	libraryTimeout = 3 * time.Minute
	// libraryParallel is how many pages are requested at the same time.
	libraryParallel = 4
)

// libraryCache keeps the Liked Songs of users in memory. Spotify cannot search
// in them, so finding a song means reading them all.
type libraryCache struct {
	mu    sync.Mutex
	users map[string]*library
}

type library struct {
	tracks  []spotify.Track
	loading *libraryLoad
	expire  *time.Timer
}

type libraryLoad struct {
	done   chan struct{}
	tracks []spotify.Track
	err    error
}

// forget drops the library of a user.
func (c *libraryCache) forget(userID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drop(userID, c.users[userID])
}

// drop removes l unless another library has taken its place.
func (c *libraryCache) drop(userID string, l *library) {
	if l == nil || c.users[userID] != l {
		return
	}
	if l.expire != nil {
		l.expire.Stop()
	}
	delete(c.users, userID)
}

// likedSongs returns the user's Liked Songs as they are now. Loading them does
// not stop when ctx ends; then the error is ErrLibraryLoading.
func (a *App) likedSongs(ctx context.Context, userID string) ([]spotify.Track, error) {
	c := &a.library
	c.mu.Lock()
	l := c.users[userID]
	if l == nil {
		if c.users == nil {
			c.users = map[string]*library{}
		}
		l = &library{}
		c.users[userID] = l
	}
	load := l.loading
	if load == nil {
		load = &libraryLoad{done: make(chan struct{})}
		l.loading = load
		go a.loadLibrary(context.WithoutCancel(ctx), userID, l, load, l.tracks)
	}
	c.mu.Unlock()
	select {
	case <-load.done:
		return load.tracks, load.err
	case <-ctx.Done():
		return nil, ErrLibraryLoading
	}
}

func (a *App) loadLibrary(ctx context.Context, userID string, l *library, load *libraryLoad, known []spotify.Track) {
	ctx, cancel := context.WithTimeout(ctx, libraryTimeout)
	defer cancel()
	access, err := a.AccessToken(ctx, userID)
	if err == nil {
		load.tracks, err = readLibrary(ctx, a.Spotify, access, known)
	}
	load.err = err

	c := &a.library
	c.mu.Lock()
	defer c.mu.Unlock()
	l.loading = nil
	if err != nil {
		if l.tracks == nil {
			c.drop(userID, l)
		}
	} else if c.users[userID] == l { // not disconnected meanwhile
		l.tracks = load.tracks
		if l.expire != nil {
			l.expire.Stop()
		}
		l.expire = time.AfterFunc(libraryTTL, func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.drop(userID, l)
		})
	}
	close(load.done)
}

// readLibrary returns all Liked Songs. If the first page and the total show
// that only a few songs were added to the known ones, that is all it reads.
func readLibrary(ctx context.Context, sp *spotify.Client, access string, known []spotify.Track) ([]spotify.Track, error) {
	first, total, err := sp.LikedSongs(ctx, access, 0)
	if err != nil {
		return nil, err
	}
	if known != nil {
		ids := make(map[string]bool, len(known))
		for _, t := range known {
			ids[t.ID] = true
		}
		var all []spotify.Track
		for _, t := range first {
			if !ids[t.ID] {
				all = append(all, slim(t))
			}
		}
		// The count is off if a song was removed. Unless the page reaches back to
		// the known songs, more may have been added, which could hide that.
		if len(all) < len(first) && len(all)+len(known) == total {
			return append(all, known...), nil
		}
	}

	all := make([]spotify.Track, total)
	put := func(offset int, page []spotify.Track) {
		for i, t := range page {
			if offset+i < total {
				all[offset+i] = slim(t)
			}
		}
	}
	put(0, first)
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	slots := make(chan struct{}, libraryParallel)
	for offset := spotify.LikedSongsPageSize; offset < total; offset += spotify.LikedSongsPageSize {
		slots <- struct{}{}
		if ctx.Err() != nil {
			break
		}
		wg.Go(func() {
			defer func() { <-slots }()
			page, _, err := sp.LikedSongs(ctx, access, offset)
			if err != nil {
				cancel(err) // the first error counts
				return
			}
			put(offset, page)
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	return all, nil
}

// slim drops what Spomory does not show, as thousands of tracks are kept.
func slim(t spotify.Track) spotify.Track {
	al := spotify.Album{ID: t.Album.ID, Name: t.Album.Name, ReleaseDate: t.Album.ReleaseDate}
	if cover := t.Album.Cover(); cover != "" {
		al.Images = []spotify.Image{{URL: cover}}
	}
	return spotify.Track{ID: t.ID, Name: t.Name, DurationMS: t.DurationMS, Artists: t.Artists, Album: al}
}

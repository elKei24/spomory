package app

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"unicode"

	"github.com/elKei24/spomory/internal/spotify"
	"github.com/elKei24/spomory/internal/store"
)

// AttributePlays moves plays to the album they were started from. A recording
// can be on several albums, e.g. a year mix that is also an episode, and
// Spotify may then report the track of another album than the one played.
func (a *App) AttributePlays(ctx context.Context, userID, access string) error {
	plays, err := a.Store.ListMisattributedPlays(ctx, userID)
	if err != nil {
		return err
	}
	for _, p := range plays {
		albumID := p.ContextAlbumID()
		tracks, err := a.albumTracks(ctx, access, albumID)
		if err != nil && !spotify.IsStatus(err, http.StatusNotFound) {
			return err
		}
		to := p
		if t, ok := counterpart(p, tracks); ok {
			to.AlbumID, to.TrackID, to.TrackName, to.Artists = albumID, t.ID, t.Name, t.ArtistNames()
			to.DiscNumber, to.TrackNumber, to.DurationMS = t.DiscNumber, t.TrackNumber, t.DurationMS
		} else {
			a.Log.Warn("played track not found on the album it was played from", "track", p.TrackID, "album", albumID)
		}
		if err := a.Store.AttributePlay(ctx, to); err != nil {
			return err
		}
	}
	return nil
}

// counterpartToleranceMS is how much the lengths of the same recording on two
// albums may differ.
const counterpartToleranceMS = 1000

// counterpart finds the recording of a play among the tracks of another album.
// Track ids and numbers differ between albums, and titles may do so slightly.
func counterpart(p store.Play, tracks []spotify.Track) (spotify.Track, bool) {
	var best spotify.Track
	found, bestSame, bestDiff := false, false, 0
	title, artists := plainTitle(p.TrackName), strings.Split(p.Artists, ", ")
	for _, t := range tracks {
		if t.ID == p.TrackID {
			return t, true
		}
		diff := max(t.DurationMS-p.DurationMS, p.DurationMS-t.DurationMS)
		same := plainTitle(t.Name) == title
		if diff > counterpartToleranceMS || !same && !slices.ContainsFunc(t.Artists, func(ar spotify.Artist) bool { return slices.Contains(artists, ar.Name) }) {
			continue
		}
		if !found || same && !bestSame || same == bestSame && diff < bestDiff {
			best, found, bestSame, bestDiff = t, true, same, diff
		}
	}
	return best, found
}

// plainTitle reduces a title to its letters and digits.
func plainTitle(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

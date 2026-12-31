package originals

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/elKei24/spomory/internal/spotify"
)

type liveSearch struct {
	c      *spotify.Client
	access string
}

func (l liveSearch) SearchTracks(ctx context.Context, q string, offset int) ([]spotify.Track, error) {
	time.Sleep(100 * time.Millisecond) // be gentle with the quota
	return l.c.SearchTracks(ctx, l.access, q, offset)
}

// withMarket adds the market that Spotify takes from the account for user
// tokens but needs to be told for app tokens.
type withMarket string

func (m withMarket) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	q := r.URL.Query()
	q.Set("market", string(m))
	r.URL.RawQuery = q.Encode()
	return http.DefaultTransport.RoundTrip(r)
}

// TestLive prints what Find makes of real episodes, to be read by a person.
// It needs an access token (a client-credentials one will do) and album ids:
//
//	SPOTIFY_LIVE_TOKEN=... SPOTIFY_LIVE_ALBUMS=id,id go test -v -run TestLive ./internal/originals
func TestLive(t *testing.T) {
	access, albums := os.Getenv("SPOTIFY_LIVE_TOKEN"), os.Getenv("SPOTIFY_LIVE_ALBUMS")
	if access == "" || albums == "" {
		t.Skip("SPOTIFY_LIVE_TOKEN and SPOTIFY_LIVE_ALBUMS not set")
	}
	c := spotify.New("", "", "")
	c.HTTP.Transport = withMarket("DE")
	for _, id := range strings.Split(albums, ",") {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			album, err := c.Album(ctx, access, id)
			if err != nil {
				t.Fatal(err)
			}
			tracks, err := c.AlbumTracks(ctx, access, id)
			if err != nil {
				t.Fatal(err)
			}
			var b strings.Builder
			spoken := 0
			for _, tr := range tracks {
				song := Describe(tr, album.Name, album.ReleaseDate)
				if song.Spoken {
					spoken++
					continue
				}
				b.WriteString("\n" + tr.ArtistNames() + " | " + tr.Name + "\n")
				if song.Unknown {
					b.WriteString("    unknown\n")
					continue
				}
				res, err := Find(ctx, liveSearch{c, access}, song)
				if err != nil {
					t.Fatal(err)
				}
				if len(res.Matches) == 0 {
					b.WriteString("    NO MATCH\n")
				}
				for _, m := range res.Matches {
					b.WriteString("    " + [...]string{"same ", "part ", "other", "guess"}[m.Kind] + " " + m.Track.ArtistNames() + " | " + m.Track.Name +
						" | " + m.Track.Album.Name + " " + m.Track.Album.ReleaseDate + "\n")
				}
			}
			t.Logf("%s: %d tracks, %d spoken\n%s", album.Name, len(tracks), spoken, b.String())
		})
	}
}

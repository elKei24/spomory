package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/elKei24/spomory/internal/secrets"
	"github.com/elKei24/spomory/internal/spotify"
	"github.com/elKei24/spomory/internal/store"
)

// A slow library must not be lost when the caller stops waiting, and must not
// be kept if the user disconnects meanwhile.
func TestLibraryOutlivesTheCaller(t *testing.T) {
	for _, disconnect := range []bool{false, true} {
		ctx := context.Background()
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-release
			json.NewEncoder(w).Encode(map[string]any{"total": 1, "items": []any{map[string]any{"track": map[string]any{"id": "x"}}}})
		}))
		defer srv.Close()
		st, err := store.Open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		box, err := secrets.New(bytes.Repeat([]byte{2}, 32))
		if err != nil {
			t.Fatal(err)
		}
		sp := spotify.New("id", "secret", "http://localhost/cb")
		sp.APIURL = srv.URL
		a := New(st, sp, box, slog.New(slog.DiscardHandler))
		u, err := a.ConnectUser(ctx, spotify.User{ID: "u"}, spotify.Token{AccessToken: "a", RefreshToken: "r", Expiry: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}

		short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		if _, err := a.likedSongs(short, u.ID); !errors.Is(err, ErrLibraryLoading) {
			t.Fatalf("err = %v, want ErrLibraryLoading", err)
		}
		load := a.library.users[u.ID].loading
		if disconnect {
			if err := a.DeleteUser(ctx, u.ID); err != nil {
				t.Fatal(err)
			}
		}
		close(release)
		<-load.done
		if load.err != nil || len(load.tracks) != 1 {
			t.Errorf("loaded %v, err %v", load.tracks, load.err)
		}
		if l := a.library.users[u.ID]; (l == nil) != disconnect || l != nil && len(l.tracks) != 1 {
			t.Errorf("disconnect %v: kept %+v", disconnect, l)
		}
	}
}

package app

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/elKei24/spomory/internal/store"
)

func TestUnheardStartsAtFirstHeardEpisode(t *testing.T) {
	type heard struct{ episode, hour int }
	tests := []struct {
		name       string
		plays      []heard
		skipped    []int
		want       []int
		inProgress int
	}{
		{"older episodes are not new", []heard{{3, 0}}, nil, []int{5, 4}, 1},
		{"gaps after the first heard episode are new", []heard{{2, 0}, {4, 1}}, nil, []int{5, 3}, 2},
		{"playing an old episode later does not move the start", []heard{{4, 0}, {1, 1}}, nil, []int{5}, 2},
		{"replaying the first heard episode does not move the start", []heard{{3, 0}, {1, 1}, {3, 2}}, nil, []int{5, 4}, 2},
		{"skipped episodes are not new", []heard{{3, 0}}, []int{5}, []int{4}, 1},
		{"without plays everything is new", nil, nil, []int{5, 4, 3, 2, 1}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			st, err := store.Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			u, err := st.UpsertUser(ctx, "u", "U", "r", "a", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			sh := store.Show{UserID: u.ID, Name: "ASOT", TitlePattern: `^ASOT (\d+)`}
			if sh.ID, err = st.CreateShow(ctx, sh); err != nil {
				t.Fatal(err)
			}
			albumID := func(n int) string { return fmt.Sprintf("ep%d", n) }
			var eps []store.Episode
			for n := 1; n <= 5; n++ {
				if err := st.UpsertAlbum(ctx, store.Album{ID: albumID(n), Name: fmt.Sprintf("ASOT %d", n), TotalTracks: 10}); err != nil {
					t.Fatal(err)
				}
				eps = append(eps, store.Episode{ShowID: sh.ID, AlbumID: albumID(n), EpisodeNumber: n, ManualDone: slices.Contains(tt.skipped, n)})
			}
			if err := st.ReplaceEpisodes(ctx, u.ID, eps); err != nil {
				t.Fatal(err)
			}
			base := time.UnixMilli(1_700_000_000_000)
			for _, h := range tt.plays {
				p := store.Play{UserID: u.ID, AlbumID: albumID(h.episode), TrackID: "t", DiscNumber: 1, TrackNumber: 1, PlayedAt: base.Add(time.Duration(h.hour) * time.Hour)}
				if _, err := st.InsertPlays(ctx, []store.Play{p}); err != nil {
					t.Fatal(err)
				}
			}

			s, err := (&App{Store: st}).ShowDetail(ctx, u.ID, sh)
			if err != nil {
				t.Fatal(err)
			}
			var got []int
			for _, e := range s.Unheard {
				got = append(got, e.EpisodeNumber)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("unheard = %v, want %v", got, tt.want)
			}
			if s.InProgress != tt.inProgress || s.Done != len(tt.skipped) || len(s.Episodes) != 5 {
				t.Errorf("in progress = %d, done = %d, episodes = %d, want %d, %d, 5", s.InProgress, s.Done, len(s.Episodes), tt.inProgress, len(tt.skipped))
			}
		})
	}
}

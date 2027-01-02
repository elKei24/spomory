package app

import (
	"testing"

	"github.com/elKei24/spomory/internal/store"
)

func TestNextReplacesFinishedEpisode(t *testing.T) {
	heard := func(n, track int) *store.EpisodeProgress {
		return &store.EpisodeProgress{EpisodeNumber: n, TotalTracks: 10, FurthestDisc: 1, FurthestTrack: track, PlayCount: 1}
	}
	tests := []struct {
		name      string
		current   *store.EpisodeProgress
		unheard   []int
		want      int // 0 for none
		wantOther int
	}{
		{"finished with newer episodes", heard(3, 10), []int{5, 4}, 5, 1},
		{"finished with only older episodes", heard(3, 10), []int{2}, 0, 1},
		{"finished without new episodes", heard(3, 10), nil, 0, 0},
		{"in progress", heard(3, 5), []int{5, 4}, 0, 2},
		{"nothing heard", nil, []int{5, 4}, 0, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := ShowSummary{Current: tt.current}
			for _, n := range tt.unheard {
				s.Unheard = append(s.Unheard, store.EpisodeProgress{EpisodeNumber: n})
			}
			got := 0
			if e := s.Next(); e != nil {
				got = e.EpisodeNumber
			}
			if got != tt.want || len(s.OtherUnheard()) != tt.wantOther {
				t.Errorf("next = %d, others = %d, want %d, %d", got, len(s.OtherUnheard()), tt.want, tt.wantOther)
			}
		})
	}
}

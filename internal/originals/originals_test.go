package originals

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/elKei24/spomory/internal/spotify"
)

// The names in these tests are real ones from ASOT, ABGT and FSOE episodes.

const (
	asot = "ASOT 1308 - A State of Trance Episode 1308 (Incl. A State of Trance 25 Years - 2014 Highlights)"
	abgt = "Group Therapy 707 (DJ Mix)"
	fsoe = "FSOE 994 - Future Sound Of Egypt Episode 994"
)

func track(name, artists, album, released string) spotify.Track {
	t := spotify.Track{ID: name + "/" + album + "/" + released, Name: name, DurationMS: 200_000,
		Album: spotify.Album{Name: album, ReleaseDate: released}}
	for _, a := range strings.Split(artists, ", ") {
		t.Artists = append(t.Artists, spotify.Artist{Name: a, ID: "id-" + a})
	}
	return t
}

func TestDescribe(t *testing.T) {
	for _, tc := range []struct {
		name, artists, album string
		seconds              int
		title, version       string
		spoken, unknown      bool
	}{
		{"Maye (ASOT 1308)", "Frankyeffe", asot, 189, "Maye", "", false, false},
		{"Play With The Voice (ASOT 1308) [Trending Track]", "Armin van Buuren", asot, 206, "Play With The Voice", "", false, false},
		{"Everlasting (ASOT 1306) [Tune Of The Week] - W&W Out-A-Space Remix", "Armin van Buuren, W&W", "ASOT 1306", 281, "Everlasting", "W&W Out-A-Space Remix", false, false},
		{"Always You (A State of Trance 2026 ELEVATION Anthem) [Mixed]", "Armin van Buuren", "ASOT 1301", 236, "Always You", "", false, false},
		{"Eightfold (ABGT707) - Mixed", "Kloset", abgt, 200, "Eightfold", "", false, false},
		{"Friendly Fire (ABGT707) - Ezequiel Arias Remix (Mixed)", "Anjunadeep, Ezequiel Arias", abgt, 200, "Friendly Fire", "Ezequiel Arias Remix", false, false},
		{"Don’t Give It Up (Push The Button) [ABGT707] - Mixed", "Hausman", abgt, 200, "Don’t Give It Up", "", false, false},
		{"Without You (FSOE994) - Allen Watts Remix", "Ronski Speed, Allen Watts", fsoe, 200, "Without You", "Allen Watts Remix", false, false},
		{"Zanarkand", "Shogun", asot, 180, "Zanarkand", "", false, false},
		{"A State of Trance (ASOT 1308) - Track Recap, Pt. 1", "Armin van Buuren", asot, 34, "A State of Trance", "", true, false},
		{"FSOE994 Intro (FSOE994)", "Aly & Fila", fsoe, 64, "FSOE994 Intro", "", true, false},
		// A real song that happens to be named like the show is not spoken.
		{"A State of Trance (ASOT 1308)", "Armin van Buuren", asot, 230, "A State of Trance", "", false, false},
		{"A State of Trance ID #001 (ASOT 1308) [Tune Of The Week]", "ID", asot, 219, "A State of Trance ID #001", "", false, true},
	} {
		tr := track(tc.name, tc.artists, tc.album, "")
		tr.DurationMS = tc.seconds * 1000
		s := Describe(tr, tc.album, "")
		if s.Title != tc.title || s.Version != tc.version || s.Spoken != tc.spoken || s.Unknown != tc.unknown {
			t.Errorf("Describe(%q) = title %q version %q spoken %v unknown %v", tc.name, s.Title, s.Version, s.Spoken, s.Unknown)
		}
	}
}

func TestSimilar(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"Wouldn’t Change A Thing", "Wouldn't Change a Thing", true},
		{"Til All Are One", "Till All Are One", true},
		{"Skybird", "Sky Bird", true},
		{"Soit Oubliée", "Soit Oubliee", true},
		{"Reckless 69", "Reckless 68", false},
		{"1998", "1999", false},
		{"Lost", "Last", false},
		{"Above", "Above The Clouds", false},
	} {
		if got := similar(normalize(tc.a), normalize(tc.b)); got != tc.want {
			t.Errorf("similar(%q, %q) = %v", tc.a, tc.b, got)
		}
	}
}

// catalogue answers every query with the same tracks and counts the queries.
type catalogue struct {
	tracks  []spotify.Track
	queries []string
	err     error
}

func (c *catalogue) SearchTracks(_ context.Context, q string, offset int) ([]spotify.Track, error) {
	c.queries = append(c.queries, q)
	if offset > 0 || c.err != nil {
		return nil, c.err
	}
	return c.tracks, nil
}

func TestFind(t *testing.T) {
	const armin = "Armin van Buuren, SACHA"
	everlasting := []spotify.Track{
		track("Everlasting (ASOT 1297) - W&W Out-A-Space Remix", armin+", W&W", "ASOT 1297 - A State of Trance Episode 1297", "2026-10-01"),
		track("Everlasting (Mixed) - Rising Star Remix", armin+", Rising Star", "A State of Trance Year Mix 2026 (Mixed by Armin van Buuren)", "2026-12-11"),
		track("Everlasting - Rising Star Remix", armin+", Rising Star", "Everlasting", "2026-07-31"),
		track("Everlasting - Extended Mix", armin, "Everlasting", "2026-07-31"),
		track("Everlasting - W&W Out-A-Space Extended Remix", armin+", W&W", "Everlasting (W&W Out-A-Space Remix)", "2026-12-04"),
		track("Everlasting - W&W Out-A-Space Remix", armin+", W&W", "Everlasting (W&W Out-A-Space Remix)", "2026-12-04"),
		track("Everlasting", armin, "Everlasting", "2026-07-31"),
		track("Everlasting", armin, "Best of 2026", "2026-12-30"),
		track("Everlasting", "Somebody Else", "Everlasting", "2026-07-31"),
	}
	for _, tc := range []struct {
		what   string
		song   Song
		tracks []spotify.Track
		kind   Kind
		want   []string // "name @ album"
	}{
		{"original and extended mix, one release each",
			Describe(track("Everlasting (ASOT 1290)", armin, "ASOT 1290", "2026-08-13"), "ASOT 1290", "2026-08-13"), everlasting, Same,
			[]string{"Everlasting @ Everlasting", "Everlasting - Extended Mix @ Everlasting"}},
		{"the remix that was played",
			Describe(track("Everlasting (ASOT 1308) - W&W Out-A-Space Remix", armin+", W&W", asot, "2026-12-17"), asot, "2026-12-17"), everlasting, Same,
			[]string{"Everlasting - W&W Out-A-Space Remix @ Everlasting (W&W Out-A-Space Remix)", "Everlasting - W&W Out-A-Space Extended Remix @ Everlasting (W&W Out-A-Space Remix)"}},
		{"an unnamed remix falls back to the song",
			Describe(track("Everlasting (ASOT 1308) - ID Remix", armin+", ID", asot, "2026-12-17"), asot, "2026-12-17"), everlasting, OtherVersion,
			[]string{"Everlasting @ Everlasting", "Everlasting - Extended Mix @ Everlasting", "Everlasting - Rising Star Remix @ Everlasting"}},
		{"only played in shows so far",
			Describe(track("Til All Are One (ASOT 1308)", "Pascal M, Scott Mac", asot, "2026-12-17"), asot, "2026-12-17"), []spotify.Track{
				track("Till All Are One (ASOT 1300)", "Pascal M, Scott Mac", "ASOT 1300 - A State of Trance Episode 1300", "2026-10-22"),
				track("Till All Are One (Mixed)", "Pascal M, Scott Mac", "UNFILTERED 009", "2026-10-29"),
				track("The Remedy", "Pascal M, Scott Mac", "The Remedy", "2026-05-29"),
			}, Same, nil},
		{"tags of other shows, also on albums without the number",
			Describe(track("Beyond The Afterglow (ASOT 1300)", "Steve Brian", "ASOT 1300", "2026-10-22"), "ASOT 1300", "2026-10-22"), []spotify.Track{
				track("Beyond The Afterglow (Interplay 636)", "Steve Brian", "Interplay Radio Episode 636", "2026-12-03"),
				track("Beyond The Afterglow (ASOT 1296)", "Steve Brian", "UNFILTERED 008", "2026-09-24"),
				track("Beyond The Afterglow", "Steve Brian", "Beyond The Afterglow", "2026-10-30"),
			}, Same, []string{"Beyond The Afterglow @ Beyond The Afterglow"}},
		{"only some of the artists agree",
			Describe(track("Always (FSOE994)", "Doppenberg, Alexandra Kessler", fsoe, "2026-12-23"), fsoe, "2026-12-23"), []spotify.Track{
				track("Always (Estaremos Aqui)", "Doppenberg, Vaco", "Always (Estaremos Aqui)", "2026-09-07"),
			}, Same, []string{"Always (Estaremos Aqui) @ Always (Estaremos Aqui)"}},
		{"parts of a mashup",
			Describe(track("If You Only Knew x Bonaire (ASOT 1308)", "BLR, Amber Revival", asot, "2026-12-17"), asot, "2026-12-17"), []spotify.Track{
				track("Bonaire", "BLR", "Bonaire", "2025-01-01"),
				track("If You Only Knew", "Amber Revival", "If You Only Knew", "2024-01-01"),
			}, Part, []string{"If You Only Knew @ If You Only Knew", "Bonaire @ Bonaire"}},
		{"credited to a label: same title, released around the episode",
			Describe(track("Imagination (ABGT707) - Mixed", "Anjunadeep", abgt, "2026-12-12"), abgt, "2026-12-12"), []spotify.Track{
				track("Imagination", "Noctiv", "Night", "2026-11-13"),
				track("Imagination", "Dosem", "Passion 02", "2026-12-04"),
				track("Imagination", "Samm", "Imagination", "2025-11-28"),
				track("Imaginations", "Jnana Flow", "Imaginations", "2026-12-10"),
			}, OtherArtist, []string{"Imagination @ Passion 02", "Imagination @ Night"}},
		{"same title by a stranger is no match",
			Describe(track("You Needed Me (Record Of The Week) [ABGT708] - Mixed", "Oliver Smith", "Group Therapy 708 (DJ Mix)", "2026-12-19"), "Group Therapy 708 (DJ Mix)", "2026-12-19"), []spotify.Track{
				track("You Needed Me", "Carol Ann Whitley", "You Needed Me", "2026-12-08"),
			}, Same, nil},
	} {
		t.Run(tc.what, func(t *testing.T) {
			res, err := Find(t.Context(), &catalogue{tracks: tc.tracks}, tc.song)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, m := range res.Matches {
				got = append(got, m.Track.Name+" @ "+m.Track.Album.Name)
				if m.Kind != tc.kind {
					t.Errorf("%s: kind %v, want %v", m.Track.Name, m.Kind, tc.kind)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestFindSavesRequests(t *testing.T) {
	unknown := Describe(track("A State of Trance ID #001 (ASOT 1308)", "ID", asot, ""), asot, "")
	c := &catalogue{}
	if res, err := Find(t.Context(), c, unknown); err != nil || len(res.Matches) != 0 || len(c.queries) != 0 {
		t.Errorf("unknown song: %v %v, searched %q", res.Matches, err, c.queries)
	}
	song := Describe(track("Maye (ASOT 1308)", "Frankyeffe", asot, ""), asot, "")
	c = &catalogue{tracks: []spotify.Track{track("Maye", "Frankyeffe", "Maye", "2027-01-08")}}
	if _, err := Find(t.Context(), c, song); err != nil || !slices.Equal(c.queries, []string{`track:"Maye" artist:"Frankyeffe"`}) {
		t.Errorf("found at once, but searched %q (%v)", c.queries, err)
	}
	c = &catalogue{err: errors.New("quota")}
	if _, err := Find(t.Context(), c, song); err == nil || len(c.queries) != 1 {
		t.Errorf("after an error: err %v, searched %q", err, c.queries)
	}
}

func TestQueriesFitSpotifysLimit(t *testing.T) {
	song := Describe(track(strings.Repeat("Ü", 300), "A", "X 1", ""), "X 1", "")
	for _, q := range queries(song) {
		if n := len([]rune(q.text)); n > 250 {
			t.Errorf("query of %d characters", n)
		}
	}
}

func TestSavedVersions(t *testing.T) {
	library := []spotify.Track{
		{}, // no longer available
		track("Everlasting", "Armin van Buuren", "Everlasting", "2026-01-01"),
		track("Everlasting - Extended Mix", "Armin van Buuren", "Everlasting", "2026-01-01"),
		track("Everlasting (ASOT 1300) - W&W Out-A-Space Remix", "Armin van Buuren, W&W", "ASOT 1300", "2026-01-01"),
		track("Everlasting - Acoustic", "Armin van Buuren feat. Someone", "Piano", "2026-01-01"),
		track("Everlasting", "Somebody Else", "Other Song", "2020-01-01"),
		track("Everlasting Love", "Armin van Buuren", "Love", "2020-01-01"),
		track("Glorious", "Kloset", "Glorious", "2026-12-01"),
		track("Shivers", "Armin van Buuren", "Shivers", "2005-01-01"),
	}
	for _, tc := range []struct {
		name, artists string
		matches       []Match
		want          []int
	}{
		{"Everlasting (ASOT 1308) - W&W Out-A-Space Remix", "Armin van Buuren, W&W", nil, []int{1, 2, 3, 4}},
		// What is shown as a match is not listed twice.
		{"Everlasting (ASOT 1308)", "Armin van Buuren", []Match{{Track: library[1]}}, []int{2, 3, 4}},
		// A remix that is not released yet.
		{"Everlasting (ASOT 1308) - ID Remix", "Armin van Buuren, ID", nil, []int{1, 2, 3, 4}},
		{"Shivers vs. Something New (ASOT 1308)", "Armin van Buuren", nil, []int{8}},
		{"A State of Trance ID #001 (ASOT 1308)", "ID", nil, nil},
		// Only the label is named: the artist comes from the match.
		{"Glorious (ASOT 1308)", "Anjunadeep", nil, nil},
		{"Glorious (ASOT 1308)", "Anjunadeep", []Match{{track("Glorious", "Kloset", "Single", "2026-12-01"), OtherArtist}}, []int{7}},
	} {
		song := Describe(track(tc.name, tc.artists, asot, ""), asot, "2026-12-10")
		var want, got []string
		for _, i := range tc.want {
			want = append(want, library[i].ID)
		}
		for _, v := range SavedVersions(Result{Song: song, Matches: tc.matches}, library) {
			got = append(got, v.ID)
		}
		if !slices.Equal(got, want) {
			t.Errorf("SavedVersions(%q by %s) = %q, want %q", tc.name, tc.artists, got, want)
		}
	}
}

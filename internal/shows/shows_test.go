package shows

import (
	"testing"

	"github.com/elKei24/spomory/internal/store"
)

func TestCompileAndMatch(t *testing.T) {
	cases := []struct {
		pattern, artist, title, albumArtists string
		wantEp                               int
		wantPart                             string
		wantOK                               bool
	}{
		{`^ASOT\s*(?P<episode>\d+)`, "", "ASOT 1250 - A State Of Trance Episode 1250", "Armin van Buuren", 1250, "", true},
		{`^asot\s*(?P<episode>\d+)`, "", "ASOT1250", "Armin van Buuren", 1250, "", true},
		{`^ASOT\s*(?P<episode>\d+)`, "Armin", "ASOT 1250", "Someone Else", 0, "", false},
		{`^Group Therapy\s*(\d+)`, "", "Group Therapy 611", "Above & Beyond", 611, "", true},
		{`FSOE\s*(?P<episode>\d+)(?:\s*Pt\.?\s*(?P<part>\d+))?`, "", "FSOE 900 Pt. 2", "Aly & Fila", 900, "2", true},
		{`^ASOT\s*(?P<episode>\d+)`, "", "A State of Trance Year Mix 2025", "Armin van Buuren", 0, "", false},
	}
	for _, c := range cases {
		r, err := Compile(store.Show{TitlePattern: c.pattern, ArtistFilter: c.artist})
		if err != nil {
			t.Fatalf("compile %q: %v", c.pattern, err)
		}
		ep, part, ok := r.Match(store.Album{Name: c.title, Artists: c.albumArtists})
		if ok != c.wantOK || ep != c.wantEp || part != c.wantPart {
			t.Errorf("%q on %q: got (%d,%q,%v) want (%d,%q,%v)", c.pattern, c.title, ep, part, ok, c.wantEp, c.wantPart, c.wantOK)
		}
	}
}

func TestCompileErrors(t *testing.T) {
	for _, p := range []string{"", "ASOT", `(\d+)(\d+)`, `[`} {
		if _, err := Compile(store.Show{TitlePattern: p}); err == nil {
			t.Errorf("pattern %q should not compile", p)
		}
	}
}

func TestSuggestPattern(t *testing.T) {
	cases := map[string]string{
		"ASOT 1250 - A State Of Trance Episode 1250": `^ASOT\s*(?P<episode>\d+)`,
		"Group Therapy 611":                          `^Group\s+Therapy\s*(?P<episode>\d+)`,
		"1001 Nights":                                `^(?P<episode>\d+)`,
		"No numbers here":                            "",
	}
	for title, want := range cases {
		got := SuggestPattern(title)
		if got != want {
			t.Errorf("SuggestPattern(%q) = %q, want %q", title, got, want)
			continue
		}
		if want == "" {
			continue
		}
		r, err := Compile(store.Show{TitlePattern: got})
		if err != nil {
			t.Errorf("suggested pattern %q does not compile: %v", got, err)
			continue
		}
		if _, _, ok := r.Match(store.Album{Name: title}); !ok {
			t.Errorf("suggested pattern %q does not match its own title %q", got, title)
		}
	}
}

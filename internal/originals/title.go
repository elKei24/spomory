package originals

import (
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// title is a track name taken apart. Spotify writes the same song as
//
//	Everlasting (ASOT 1306) [Tune Of The Week] - W&W Out-A-Space Remix
//	Everlasting - W&W Out-A-Space Extended Remix
type title struct {
	core     string          // the song's name without tags, subtitles and version, as written
	key      string          // core, normalised for comparison
	version  map[string]bool // words that name the version ("w", "out", "space"), empty for the original
	label    string          // the version as written, "" if none
	extended bool
	mixed    bool   // carries a tag of a show or DJ mix
	showCode string // letters of the show tag, normalised ("asot")
}

var (
	groupRe = regexp.MustCompile(`\([^()]*\)|\[[^\[\]]*\]`)
	// The tag of a show: a few words and a number, "ASOT 1242", "ABGT611", "Interplay 636".
	showTagRe = regexp.MustCompile(`^(\D*\pL)\D*?(\d{2,4})$`)
	// A tag that needs no confirmation: "ASOT 1242", but not "Summer 24".
	showCodeRe = regexp.MustCompile(`^\p{Lu}{3,}\s?\d{2,4}$`)
	mixedRe    = regexp.MustCompile(`(?i)^mixed$`)
	versionRe  = regexp.MustCompile(`(?i)\b(re-?mix|mix|edit|version|re-?work|bootleg|mash-?up|dub|vip|re-?make|re-?master(ed)?|re-?fix|flip|instrumental|acoustic|live|unplugged|acapella|a cappella)\b`)
	masterRe   = regexp.MustCompile(`(?i)\bre-?master(ed)?\b`)
	featEnd    = regexp.MustCompile(`(?i)\s(feat|ft|featuring)\.?\s.*$`)
	digitsRe   = regexp.MustCompile(`\d+`)
)

// Words that say what kind of release it is, not whose version.
var genericVersion = map[string]bool{
	"mix": true, "remix": true, "edit": true, "version": true, "original": true, "extended": true,
	"radio": true, "club": true, "single": true, "album": true, "full": true, "length": true, "the": true, "s": true,
}

// parseTitle takes a track name apart. albumName decides whether a group
// such as "(Interplay 636)" is the tag of a show: then the album has the same
// number. showCode is the tag of the show being searched for, if known.
func parseTitle(name, albumName, showCode string) title {
	t := title{version: map[string]bool{}}
	albumNumbers := map[string]bool{}
	for _, n := range digitsRe.FindAllString(albumName, -1) {
		albumNumbers[n] = true
	}
	var labels []string
	rest := groupRe.ReplaceAllStringFunc(name, func(g string) string {
		in := strings.TrimSpace(g[1 : len(g)-1])
		switch m := showTagRe.FindStringSubmatch(in); {
		case mixedRe.MatchString(in):
			t.mixed = true
		case versionRe.MatchString(in):
			labels = append(labels, in)
		case m != nil && (showCodeRe.MatchString(in) || albumNumbers[m[2]] || showCode != "" && normalize(m[1]) == showCode):
			t.mixed, t.showCode = true, normalize(m[1])
		}
		return " "
	})
	if i := strings.LastIndex(rest, " - "); i > 0 && versionRe.MatchString(rest[i:]) {
		labels = append(labels, strings.TrimSpace(rest[i+3:]))
		rest = rest[:i]
	} else if t.mixed && i > 0 {
		// "A State of Trance (ASOT 1308) - Coming Up, Pt. 1"
		rest = rest[:i]
	}
	rest = featEnd.ReplaceAllString(rest, "")
	t.core = strings.Join(strings.Fields(rest), " ")
	if normalize(t.core) == "" {
		t.core = strings.TrimSpace(name)
	}
	t.key = normalize(t.core)
	for _, l := range labels {
		if masterRe.MatchString(l) {
			continue // a remaster is the same recording
		}
		for _, w := range strings.Fields(normalize(l)) {
			if w == "extended" {
				t.extended = true
			}
			if !genericVersion[w] {
				t.version[w] = true
			}
		}
	}
	if len(t.version) > 0 {
		t.label = strings.Join(labels, ", ")
	}
	return t
}

// normalize folds case, accents and punctuation, so that "Wouldn’t" equals
// "Wouldn't" and "Ødds" equals "Odds".
func normalize(s string) string {
	var b strings.Builder
	for _, r := range norm.NFKD.String(strings.ToLower(s)) {
		switch {
		case unicode.Is(unicode.Mn, r), r == '\'', r == '’', r == '`':
		case r == 'ø':
			b.WriteRune('o')
		case r == 'ł':
			b.WriteRune('l')
		case r == 'ß':
			b.WriteString("ss")
		case r == 'æ':
			b.WriteString("ae")
		case r == '&':
			b.WriteString(" and ")
		case unicode.IsLetter(r), unicode.IsDigit(r):
			b.WriteRune(r)
		default:
			b.WriteRune(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// similar reports whether two normalised titles are the same apart from a
// typo ("Til All Are One", "Till All Are One"). Numbers must agree.
func similar(a, b string) bool {
	if a == b {
		return a != ""
	}
	if strings.Join(digitsRe.FindAllString(a, -1), " ") != strings.Join(digitsRe.FindAllString(b, -1), " ") {
		return false
	}
	ra, rb := []rune(strings.ReplaceAll(a, " ", "")), []rune(strings.ReplaceAll(b, " ", ""))
	n := max(len(ra), len(rb))
	return n > 0 && float64(levenshtein(ra, rb)) <= 0.15*float64(n)
}

func levenshtein(a, b []rune) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range a {
		diag := row[0]
		row[0] = i + 1
		for j := range b {
			cost := diag
			if a[i] != b[j] {
				cost++
			}
			diag = row[j+1]
			row[j+1] = min(cost, row[j]+1, row[j+1]+1)
		}
	}
	return row[len(b)]
}

// sameVersion reports whether two versions are the same or one names the
// other more precisely ("EDX's Russian Winter Remix", "EDX's Extended Russian
// Winter Vocal Remix").
func sameVersion(a, b map[string]bool) bool {
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	common := 0
	for w := range a {
		if b[w] {
			common++
		}
	}
	return common*3 >= 2*max(len(a), len(b))
}

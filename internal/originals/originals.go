// Package originals finds the regular release of a song that was played in a
// radio show. Shows publish their episodes as albums of mixed tracks, cut and
// blended into each other; the song itself is a separate release with a
// similar name and at least one of the same artists.
package originals

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/elKei24/spomory/internal/spotify"
)

// MaxMatches is how many candidates Find returns at most.
const MaxMatches = 3

// spokenMax is the length up to which a track named like the show counts as
// spoken. ASOT cuts its interviews and recaps into pieces of 30 to 60 seconds.
const spokenMax = 90 * time.Second

// Song describes a track of an episode.
type Song struct {
	Track   spotify.Track
	Title   string // without the show's tags
	Version string // e.g. "W&W Out-A-Space Remix", "" for the original
	Spoken  bool   // intro, interview, announcement
	Unknown bool   // the show does not say what it is ("ID"), usually unreleased

	title title
	aired string // the episode's release date
}

// Describe interprets a track of an episode, given the episode album's name
// and release date.
func Describe(t spotify.Track, album, released string) Song {
	p := parseTitle(t.Name, album, "")
	s := Song{Track: t, Title: p.core, Version: p.label, title: p, aired: released}
	s.Unknown = unknown(t, p)
	s.Spoken = !s.Unknown && time.Duration(t.DurationMS)*time.Millisecond <= spokenMax && namedLikeShow(p.key, album)
	return s
}

var unknownTitle = regexp.MustCompile(`(^| )id( \d+)?$`)

func unknown(t spotify.Track, p title) bool {
	if p.key == "id" {
		return true
	}
	for _, a := range t.Artists {
		if !isID(a.Name) {
			return false
		}
	}
	return len(t.Artists) > 0 || unknownTitle.MatchString(p.key)
}

// ABGT credits some songs to Above & Beyond's labels instead of the artist.
var labelArtist = regexp.MustCompile(`^anjuna(deep|beats|chill)\b`)

// ByLabel reports whether the show credits only a record label.
func (s Song) ByLabel() bool {
	for _, a := range s.Track.Artists {
		if !labelArtist.MatchString(normalize(a.Name)) {
			return false
		}
	}
	return len(s.Track.Artists) > 0
}

// releasedNear reports whether a release date is within two months before or
// one month after the episode's.
func (s Song) releasedNear(date string) bool {
	aired, err1 := time.Parse(time.DateOnly, s.aired)
	d, err2 := time.Parse(time.DateOnly, date)
	return err1 == nil && err2 == nil && d.After(aired.AddDate(0, -2, 0)) && d.Before(aired.AddDate(0, 1, 0))
}

func isID(artist string) bool { return normalize(artist) == "id" }

var (
	segment     = regexp.MustCompile(` (intro|outro)$`)
	letterDigit = regexp.MustCompile(`(\pL)(\d)`)
)

// namedLikeShow reports whether a normalised title only names the show:
// "A State of Trance", "FSOE994 Intro".
func namedLikeShow(key, album string) bool {
	split := func(s string) string { return " " + letterDigit.ReplaceAllString(s, "$1 $2") + " " }
	key = segment.ReplaceAllString(key, "")
	return key != "" && strings.Contains(split(normalize(album)), split(key))
}

// Kind says how a match relates to the song in the show.
type Kind int

const (
	// Same is the song in the version the show played.
	Same Kind = iota
	// Part is one of the songs of a mashup.
	Part
	// OtherVersion is the song in another version, e.g. without the remix.
	OtherVersion
	// OtherArtist is a song of the same title by someone else, released around
	// the time of the episode. Only offered if the show credits a label.
	OtherArtist
)

// Match is a candidate for the original.
type Match struct {
	Track spotify.Track
	Kind  Kind
}

// Result is what Find found. Matches is empty if there is no original.
type Result struct {
	Song    Song
	Matches []Match
}

// Exact reports whether the version played in the show was found.
func (r Result) Exact() bool { return len(r.Matches) > 0 && r.Matches[0].Kind == Same }

// UnknownVersion reports whether the show played a remix it did not name.
func (r Result) UnknownVersion() bool { return r.Song.title.version["id"] }

// Searcher looks up tracks in Spotify's catalogue, 10 per page.
type Searcher interface {
	SearchTracks(ctx context.Context, query string, offset int) ([]spotify.Track, error)
}

// Find looks for the original of a song. It searches a few times at most and
// stops as soon as the version played in the show turns up.
func Find(ctx context.Context, s Searcher, song Song) (Result, error) {
	res := Result{Song: song}
	if song.Unknown {
		return res, nil
	}
	var found []spotify.Track
	for _, q := range queries(song) {
		tracks, err := s.SearchTracks(ctx, q.text, q.offset)
		if err != nil {
			return res, err
		}
		found = append(found, tracks...)
		if res.Matches = rank(song, found); res.Exact() {
			break
		}
	}
	return res, nil
}

// SavedVersions returns the tracks of a library that are the song in any
// version, or part of it if it is a mashup. Copies from shows and DJ mixes
// count too. The matches themselves are left out.
func SavedVersions(r Result, library []spotify.Track) []spotify.Track {
	if r.Song.Unknown {
		return nil
	}
	skip := map[string]bool{"": true}
	artists := r.Song.Track.Artists
	for _, m := range r.Matches {
		skip[m.Track.ID] = true
		if m.Kind == OtherArtist {
			// The show names only the label, the match the possible artist.
			artists = append(artists[:len(artists):len(artists)], m.Track.Artists...)
		}
	}
	var out []spotify.Track
	for _, t := range library {
		if skip[t.ID] || commonArtists(artists, t.Artists) == 0 {
			continue
		}
		key := parseTitle(t.Name, t.Album.Name, r.Song.title.showCode).key
		if similar(key, r.Song.title.key) || isPart(r.Song.Title, key) {
			skip[t.ID] = true
			out = append(out, t)
		}
	}
	return out
}

type query struct {
	text   string
	offset int
}

func queries(song Song) []query {
	artist := ""
	for _, a := range song.Track.Artists {
		if !isID(a.Name) {
			artist = a.Name
			break
		}
	}
	quote := func(s string) string { return `"` + strings.ReplaceAll(s, `"`, "") + `"` }
	exact := `track:` + quote(song.Title) + ` artist:` + quote(artist)
	version := song.Version
	if song.title.version["id"] {
		version = ""
	}
	loose := strings.Join(strings.Fields(song.Title+" "+version+" "+artist), " ")
	// Popular songs were played in many episodes, which can fill the first page.
	qs := []query{{exact, 0}, {loose, 0}, {exact, 10}}
	if version != "" || song.ByLabel() {
		qs = []query{{loose, 0}, {exact, 0}, {exact, 10}}
	}
	if parts := mashupParts(song.Title); len(parts) > 1 {
		qs = qs[:2]
		for _, p := range parts {
			qs = append(qs, query{p + " " + artistNames(song.Track.Artists), 0})
		}
	}
	for i := range qs {
		// Spotify accepts at most 250 characters.
		if r := []rune(qs[i].text); len(r) > 250 {
			qs[i].text = string(r[:250])
		}
	}
	return qs
}

func artistNames(as []spotify.Artist) string {
	names := make([]string, 0, len(as))
	for _, a := range as {
		names = append(names, a.Name)
	}
	return strings.Join(names, " ")
}

var mashupRe = regexp.MustCompile(`(?i)\s+(?:x|vs\.?)\s+`)

func mashupParts(title string) []string {
	parts := mashupRe.Split(title, 3)
	if len(parts) < 2 {
		return nil
	}
	return parts
}

type candidate struct {
	Match
	title    title
	exact    bool    // same spelling of the title
	artists  float64 // share of the song's artists it has
	mixAlbum bool    // from a DJ mix or an episode
	various  bool    // from a compilation
}

var mixAlbumRe = regexp.MustCompile(`(?i)\bmixed by\b|\bdj mix\b|\bepisode \d+|\b(year|celebration) ?mix\b`)

// rank picks the best matches: the played version if it was found, otherwise
// the parts of a mashup or other versions of the song.
func rank(song Song, tracks []spotify.Track) []Match {
	var cs []candidate
	seen := map[string]bool{song.Track.ID: true}
	for _, t := range tracks {
		if seen[t.ID] {
			continue
		}
		seen[t.ID] = true
		if c, ok := assess(song, t); ok {
			cs = append(cs, c)
		}
	}
	sort.SliceStable(cs, func(i, j int) bool {
		a, b := cs[i], cs[j]
		switch {
		case a.Kind != b.Kind:
			return a.Kind < b.Kind
		case a.exact != b.exact:
			return a.exact
		// For another version of a remix, the one without any remix first.
		case a.Kind == OtherVersion && (len(a.title.version) == 0) != (len(b.title.version) == 0):
			return len(a.title.version) == 0
		// New songs are played right around their release.
		case a.Kind == OtherArtist && a.Track.Album.ReleaseDate != b.Track.Album.ReleaseDate:
			return a.Track.Album.ReleaseDate > b.Track.Album.ReleaseDate
		case a.mixAlbum != b.mixAlbum:
			return b.mixAlbum
		case a.artists != b.artists:
			return a.artists > b.artists
		case a.title.extended != b.title.extended:
			return b.title.extended
		case a.various != b.various:
			return b.various
		}
		return a.Track.Album.ReleaseDate < b.Track.Album.ReleaseDate
	})
	var out []Match
	releases := map[string]bool{}
	for _, c := range cs {
		// The same recording appears on the single, the album and compilations.
		key := releaseKey(c)
		if releases[key] || c.Kind != cs[0].Kind {
			continue
		}
		releases[key] = true
		if out = append(out, c.Match); len(out) == MaxMatches {
			break
		}
	}
	return out
}

func releaseKey(c candidate) string {
	words := make([]string, 0, len(c.title.version))
	for w := range c.title.version {
		words = append(words, w)
	}
	sort.Strings(words)
	key := c.title.key + "|" + strings.Join(words, " ")
	if c.Kind == OtherArtist && len(c.Track.Artists) > 0 {
		key += "|" + normalize(c.Track.Artists[0].Name)
	}
	if c.title.extended {
		key += "|extended"
	}
	return key
}

func assess(song Song, t spotify.Track) (candidate, bool) {
	p := parseTitle(t.Name, t.Album.Name, song.title.showCode)
	c := candidate{Match: Match{Track: t}, title: p}
	c.artists = commonArtists(song.Track.Artists, t.Artists)
	guess := c.artists == 0 && song.ByLabel() && song.releasedNear(t.Album.ReleaseDate)
	if p.mixed || c.artists == 0 && !guess {
		return c, false
	}
	c.exact = p.key == song.title.key
	c.mixAlbum = mixAlbumRe.MatchString(t.Album.Name)
	c.various = t.Album.AlbumType == "compilation"
	switch {
	case guess && !(c.exact && sameVersion(p.version, song.title.version)):
		return c, false
	case guess:
		c.Kind = OtherArtist
	case similar(p.key, song.title.key) && sameVersion(p.version, song.title.version):
		c.Kind = Same
	case similar(p.key, song.title.key):
		c.Kind = OtherVersion
	case len(p.version) == 0 && isPart(song.Title, p.key):
		c.Kind = Part
	default:
		return c, false
	}
	return c, true
}

func isPart(songTitle, key string) bool {
	for _, part := range mashupParts(songTitle) {
		if similar(normalize(part), key) {
			return true
		}
	}
	return false
}

// commonArtists returns the share of a's artists that b has too. Artist ids
// are not enough: a duo can be one artist here and two there.
func commonArtists(a, b []spotify.Artist) float64 {
	ids, names := map[string]bool{}, map[string]bool{}
	for _, x := range b {
		if x.ID != "" {
			ids[x.ID] = true
		}
		for _, n := range artistKeys(x.Name) {
			names[n] = true
		}
	}
	common, total := 0, 0
	for _, x := range a {
		if isID(x.Name) {
			continue
		}
		total++
		match := ids[x.ID]
		for _, n := range artistKeys(x.Name) {
			match = match || names[n]
		}
		if match {
			common++
		}
	}
	if total == 0 {
		return 0
	}
	return float64(common) / float64(total)
}

var artistSep = regexp.MustCompile(` (?:and|pres|presents|feat|ft|vs|x) `)

// artistKeys returns the normalised name and, for "A & B" or "A pres. B", the
// names in it.
func artistKeys(name string) []string {
	n := normalize(name)
	keys := []string{n}
	if parts := artistSep.Split(n, -1); len(parts) > 1 {
		keys = append(keys, parts...)
	}
	return keys
}

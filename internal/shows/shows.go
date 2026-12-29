// Package shows matches albums against user-defined show rules.
package shows

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/elKei24/spomory/internal/store"
)

// Rule is a compiled show rule.
type Rule struct {
	Show store.Show
	re   *regexp.Regexp
	epIx int
	ptIx int
}

// Compile validates and compiles a show's pattern. The pattern must be
// case-insensitive-matchable and contain a named group "episode" (or, as a
// shorthand, exactly one unnamed capturing group).
func Compile(sh store.Show) (Rule, error) {
	pat := strings.TrimSpace(sh.TitlePattern)
	if pat == "" {
		return Rule{}, errors.New("pattern is empty")
	}
	re, err := regexp.Compile("(?i)" + pat)
	if err != nil {
		return Rule{}, fmt.Errorf("invalid pattern: %w", err)
	}
	r := Rule{Show: sh, re: re, epIx: -1, ptIx: -1}
	for i, name := range re.SubexpNames() {
		switch name {
		case "episode":
			r.epIx = i
		case "part":
			r.ptIx = i
		}
	}
	if r.epIx < 0 {
		if re.NumSubexp() == 1 {
			r.epIx = 1
		} else {
			return Rule{}, errors.New("pattern needs a named group (?P<episode>\\d+) or exactly one capturing group")
		}
	}
	return r, nil
}

// Match tests an album against the rule.
func (r Rule) Match(a store.Album) (episode int, part string, ok bool) {
	if f := strings.TrimSpace(r.Show.ArtistFilter); f != "" &&
		!strings.Contains(strings.ToLower(a.Artists), strings.ToLower(f)) {
		return 0, "", false
	}
	m := r.re.FindStringSubmatch(a.Name)
	if m == nil {
		return 0, "", false
	}
	n, err := strconv.Atoi(strings.TrimSpace(m[r.epIx]))
	if err != nil {
		return 0, "", false
	}
	if r.ptIx >= 0 {
		part = strings.TrimSpace(m[r.ptIx])
	}
	return n, part, true
}

// Assign matches albums against rules and returns the episode rows. When an
// album matches several shows, the first rule in order wins.
func Assign(userID string, rules []Rule, albums []store.Album) []store.Episode {
	var out []store.Episode
	for _, a := range albums {
		for _, r := range rules {
			if n, part, ok := r.Match(a); ok {
				out = append(out, store.Episode{ShowID: r.Show.ID, AlbumID: a.ID, UserID: userID, EpisodeNumber: n, Part: part})
				break
			}
		}
	}
	return out
}

// SuggestPattern derives a rule pattern from an example album title such as
// "ASOT 1250" or "Group Therapy 611 (DJ Mix)": the text before the first
// number becomes the literal prefix. Returns "" if no number is found.
func SuggestPattern(title string) string {
	loc := regexp.MustCompile(`\d+`).FindStringIndex(title)
	if loc == nil {
		return ""
	}
	prefix := strings.TrimSpace(title[:loc[0]])
	if prefix == "" {
		return `^(?P<episode>\d+)`
	}
	// Collapse whitespace in the prefix and allow flexible spacing after it.
	prefix = regexp.MustCompile(`\s+`).ReplaceAllString(regexp.QuoteMeta(prefix), `\s+`)
	return `^` + prefix + `\s*(?P<episode>\d+)`
}

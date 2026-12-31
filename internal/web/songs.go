package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/elKei24/spomory/internal/app"
	"github.com/elKei24/spomory/internal/originals"
	"github.com/elKei24/spomory/internal/spotify"
	"github.com/elKei24/spomory/internal/store"
)

// episode loads the show and episode named in the path. It answers the
// request itself and returns false if there is no such episode.
func (s *Server) episode(w http.ResponseWriter, r *http.Request, u *store.User) (store.Show, store.EpisodeProgress, bool) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	sh, err := s.App.Store.GetShow(r.Context(), u.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return sh, store.EpisodeProgress{}, false
	}
	var eps []store.EpisodeProgress
	if err == nil {
		eps, err = s.App.Store.ListEpisodeProgress(r.Context(), u.ID, id)
	}
	if err != nil {
		s.fail(w, err)
		return sh, store.EpisodeProgress{}, false
	}
	for _, e := range eps {
		if e.AlbumID == r.PathValue("album") {
			return sh, e, true
		}
	}
	http.NotFound(w, r)
	return sh, store.EpisodeProgress{}, false
}

// songsURL links to the songs of an episode, at the resume point if there is one.
func songsURL(ep store.EpisodeProgress) string {
	u := "/shows/" + strconv.FormatInt(ep.ShowID, 10) + "/episodes/" + url.PathEscape(ep.AlbumID)
	if !ep.Unheard() && !ep.Done() {
		u += "#last"
	}
	return u
}

type disc struct {
	Number int
	Songs  []songRow
}

type songRow struct {
	Episode store.EpisodeProgress
	Song    originals.Song
	Played  bool // up to the resume point, which counts as played
	Last    bool // the last song that is Played
}

// playedSongs marks the songs up to the last played track. If that track is a
// spoken segment, which the page folds away, the song before it is the last.
func playedSongs(ep store.EpisodeProgress, songs []originals.Song) []songRow {
	rows := make([]songRow, 0, len(songs))
	last := -1
	for i, song := range songs {
		t := song.Track
		played := !ep.Unheard() && (t.DiscNumber < ep.LastDisc || t.DiscNumber == ep.LastDisc && t.TrackNumber <= ep.LastTrack)
		rows = append(rows, songRow{Episode: ep, Song: song, Played: played})
		if played && !song.Spoken {
			last = i
		}
	}
	if last >= 0 {
		rows[last].Last = true
	}
	return rows
}

// episodePage lists the songs of an episode.
func (s *Server) episodePage(w http.ResponseWriter, r *http.Request, u *store.User) {
	sh, ep, ok := s.episode(w, r, u)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	data := map[string]any{"Show": sh, "Episode": ep}
	songs, err := s.App.Songs(ctx, u.ID, ep)
	if err != nil {
		s.Log.Warn("loading songs failed", "album", ep.AlbumID, "err", err)
		data["Error"] = spotifyProblem(err)
	}
	var discs []disc
	var spoken []songRow
	count, started := 0, false
	for _, row := range playedSongs(ep, songs) {
		if row.Song.Spoken {
			spoken = append(spoken, row)
			continue
		}
		started = started || row.Last
		if n := row.Song.Track.DiscNumber; len(discs) == 0 || discs[len(discs)-1].Number != n {
			discs = append(discs, disc{Number: n})
		}
		d := &discs[len(discs)-1]
		d.Songs = append(d.Songs, row)
		count++
	}
	data["Discs"], data["Spoken"], data["Count"], data["Started"] = discs, spoken, count, started
	s.render(w, r, "episode.html", sh.Name+" "+strconv.Itoa(ep.EpisodeNumber), u, data)
}

// original answers with an HTML fragment that app.js puts below the song.
func (s *Server) original(w http.ResponseWriter, r *http.Request, u *store.User) {
	_, ep, ok := s.episode(w, r, u)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	data := struct {
		app.Original
		Back      string
		SearchURL string
		Error     string
	}{Back: "/shows/" + r.PathValue("id") + "/episodes/" + ep.AlbumID}
	songs, err := s.App.Songs(ctx, u.ID, ep)
	if err == nil {
		var song *originals.Song
		for i := range songs {
			if songs[i].Track.ID == r.PathValue("track") {
				song = &songs[i]
			}
		}
		if song == nil {
			http.NotFound(w, r)
			return
		}
		data.Back += "#t-" + song.Track.ID
		artist := ""
		if len(song.Track.Artists) > 0 {
			artist = song.Track.Artists[0].Name
		}
		data.SearchURL = spotify.SearchURL(artist + " " + song.Title)
		data.Original, err = s.App.FindOriginal(ctx, u.ID, *song)
	}
	status := http.StatusOK
	if err != nil {
		s.Log.Warn("looking for an original failed", "track", r.PathValue("track"), "err", err)
		data.Error, status = spotifyProblem(err), http.StatusBadGateway
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := s.tmpl["episode.html"].ExecuteTemplate(w, "original", data); err != nil {
		s.Log.Error("render", "template", "original", "err", err)
	}
}

var trackIDRe = regexp.MustCompile(`^[0-9A-Za-z-]{1,64}$`)

// save adds a track to the user's Liked Songs.
func (s *Server) save(w http.ResponseWriter, r *http.Request, u *store.User) {
	id := r.PathValue("track")
	if !trackIDRe.MatchString(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad track id"})
		return
	}
	err := s.App.SaveTrack(r.Context(), u.ID, id)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]string{"status": "saved"})
	case spotify.MissingScope(err):
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Spomory may not change your library yet. Reconnect Spotify to allow it."})
	default:
		s.Log.Warn("saving a track failed", "track", id, "err", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": spotifyProblem(err)})
	}
}

// spotifyProblem words an error of a Spotify call for the page.
func spotifyProblem(err error) string {
	var ae *spotify.APIError
	if !errors.As(err, &ae) {
		return "Spotify could not be reached. Try again in a moment."
	}
	switch {
	case ae.Status == http.StatusTooManyRequests && ae.RetryAfter > 0:
		return "Spotify's request limit is reached. Try again in " + duration(ae.RetryAfter) + "."
	case ae.Status == http.StatusTooManyRequests:
		return "Spotify's request limit is reached. Try again later."
	}
	return "Spotify answered with an error (HTTP " + strconv.Itoa(ae.Status) + "). Try again in a moment."
}

// trackLength formats a length as Spotify does, e.g. "3:09".
func trackLength(ms int) string {
	sec := (ms + 500) / 1000
	s := strconv.Itoa(sec % 60)
	return strconv.Itoa(sec/60) + ":" + strings.Repeat("0", 2-len(s)) + s
}

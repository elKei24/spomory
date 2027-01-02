// Package spotifytest is an in-memory fake of the parts of Spotify that
// Spomory talks to. It serves both the tests and cmd/fakespotify.
package spotifytest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Track is a fake track with a name of its own.
type Track struct {
	Name    string
	Artists []string
	Seconds int // default 240
}

// Album is a fake album. Tracks beyond the given ones are generated.
type Album struct {
	Tracks      []Track
	Type        string // album, single or compilation
	ID          string
	Name        string
	Artists     []string
	TotalTracks int
	ReleaseDate string
	ImageURL    string
}

// Play is one history entry.
type Play struct {
	AlbumID  string
	Track    int // 1-based track number
	PlayedAt time.Time
	// ContextAlbumID is the album it was played from, default AlbumID.
	ContextAlbumID string
}

// Device is a fake Spotify Connect device.
type Device struct {
	ID, Name, Type string
	Active         bool
}

// PlayCommand records a PUT /me/player/play.
type PlayCommand struct {
	DeviceID   string
	ContextURI string
	OffsetURI  string
}

// Fake holds the state and implements http.Handler for both the accounts
// service (/authorize, /api/token) and the API (/v1/...).
type Fake struct {
	mu        sync.Mutex
	Albums    map[string]Album
	History   []Play
	Devices   []Device
	Plays     []PlayCommand
	Refreshes int
	// RequireDevice makes PUT /me/player/play fail with 404 unless device_id is set.
	RequireDevice bool
	// FailWith, if non-zero, makes every API call fail with this status.
	FailWith int
	// Saved holds the ids of the tracks in the user's library.
	Saved map[string]bool
	// NoLibraryScope makes the library calls fail as for a user who connected
	// before Spomory asked for access to the library.
	NoLibraryScope bool
	// LibraryReads counts the requests for pages of Liked Songs.
	LibraryReads int
	// Searches records the queries of GET /search.
	Searches []string
	UserID   string
	Name     string
	Product  string
}

// New creates an empty fake.
func New() *Fake {
	return &Fake{Albums: map[string]Album{}, Saved: map[string]bool{}, UserID: "fakeuser", Name: "Fake User", Product: "premium", RequireDevice: true}
}

// AddAlbum registers an album.
func (f *Fake) AddAlbum(a Album) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Albums[a.ID] = a
}

// Listen appends plays of tracks from..to of an album, one every 4 minutes,
// ending at `end`.
func (f *Fake) Listen(albumID string, from, to int, end time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := to - from + 1
	for i := 0; i < n; i++ {
		f.History = append(f.History, Play{AlbumID: albumID, Track: from + i, PlayedAt: end.Add(-time.Duration(n-1-i) * 4 * time.Minute)})
	}
}

func (f *Fake) trackID(albumID string, n int) string { return fmt.Sprintf("%s-t%02d", albumID, n) }

// ArtistID derives a stable fake artist id from the name.
func ArtistID(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return "artist-" + b.String()
}

func (f *Fake) albumJSON(a Album) map[string]any {
	artists := make([]map[string]any, 0, len(a.Artists))
	for _, n := range a.Artists {
		artists = append(artists, map[string]any{"id": ArtistID(n), "name": n})
	}
	images := []map[string]any{}
	if a.ImageURL != "" {
		images = append(images, map[string]any{"url": a.ImageURL, "width": 300, "height": 300})
	}
	return map[string]any{
		"id": a.ID, "name": a.Name, "album_type": a.Type, "uri": "spotify:album:" + a.ID, "artists": artists, "images": images,
		"total_tracks": a.TotalTracks, "release_date": a.ReleaseDate,
		"external_urls": map[string]string{"spotify": "https://open.spotify.com/album/" + a.ID},
	}
}

func (f *Fake) trackJSON(a Album, n int) map[string]any {
	if n <= len(a.Tracks) {
		t := a.Tracks[n-1]
		artists := []map[string]any{}
		for _, name := range t.Artists {
			artists = append(artists, map[string]any{"id": ArtistID(name), "name": name})
		}
		if t.Seconds == 0 {
			t.Seconds = 240
		}
		return map[string]any{
			"id": f.trackID(a.ID, n), "name": t.Name, "uri": "spotify:track:" + f.trackID(a.ID, n),
			"duration_ms": t.Seconds * 1000, "disc_number": 1, "track_number": n, "artists": artists, "album": f.albumJSON(a),
		}
	}
	return map[string]any{
		"id": f.trackID(a.ID, n), "name": fmt.Sprintf("Track %d of %s", n, a.Name), "uri": "spotify:track:" + f.trackID(a.ID, n),
		"duration_ms": 240000, "disc_number": 1, "track_number": n,
		"artists": []map[string]any{{"id": "x", "name": fmt.Sprintf("Artist %d", n)}},
		"album":   f.albumJSON(a),
	}
}

// ServeHTTP implements both hosts; the test points AccountsURL and APIURL at
// the same server, with APIURL ending in /v1.
func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := r.URL.Path
	switch {
	case path == "/authorize":
		q := r.URL.Query()
		u, _ := url.Parse(q.Get("redirect_uri"))
		uq := u.Query()
		uq.Set("code", "fake-code")
		uq.Set("state", q.Get("state"))
		u.RawQuery = uq.Encode()
		http.Redirect(w, r, u.String(), http.StatusFound)
	case path == "/api/token":
		r.ParseForm()
		if r.Form.Get("grant_type") == "refresh_token" {
			f.Refreshes++
		}
		writeJSON(w, 200, map[string]any{"access_token": "access-" + strconv.Itoa(f.Refreshes), "refresh_token": "refresh-" + strconv.Itoa(f.Refreshes), "expires_in": 3600, "token_type": "Bearer"})
	case !strings.HasPrefix(path, "/v1/"):
		http.NotFound(w, r)
	case f.FailWith != 0:
		w.Header().Set("Retry-After", "7")
		writeJSON(w, f.FailWith, map[string]any{"error": map[string]any{"status": f.FailWith, "message": "fake failure"}})
	case !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer access-"):
		writeJSON(w, 401, map[string]any{"error": map[string]any{"status": 401, "message": "invalid token"}})
	case path == "/v1/me":
		writeJSON(w, 200, map[string]any{"id": f.UserID, "display_name": f.Name, "product": f.Product})
	case path == "/v1/me/player/recently-played":
		f.recentlyPlayed(w, r)
	case strings.HasPrefix(path, "/v1/albums/") && strings.HasSuffix(path, "/tracks"):
		a, ok := f.Albums[strings.TrimSuffix(strings.TrimPrefix(path, "/v1/albums/"), "/tracks")]
		if !ok {
			writeJSON(w, 404, map[string]any{"error": map[string]any{"status": 404, "message": "album not found"}})
			return
		}
		all := []map[string]any{}
		for n := 1; n <= a.TotalTracks; n++ {
			t := f.trackJSON(a, n)
			delete(t, "album")
			all = append(all, t)
		}
		writeJSON(w, 200, page(r, all, 50))
	case path == "/v1/search":
		f.search(w, r)
	case path == "/v1/me/tracks":
		f.likedSongs(w, r)
	case strings.HasPrefix(path, "/v1/me/library"):
		f.library(w, r)
	case strings.HasPrefix(path, "/v1/albums/"):
		a, ok := f.Albums[strings.TrimPrefix(path, "/v1/albums/")]
		if !ok {
			writeJSON(w, 404, map[string]any{"error": map[string]any{"status": 404, "message": "album not found"}})
			return
		}
		writeJSON(w, 200, f.albumJSON(a))
	case strings.HasPrefix(path, "/v1/artists/") && strings.HasSuffix(path, "/albums"):
		artistID := strings.TrimSuffix(strings.TrimPrefix(path, "/v1/artists/"), "/albums")
		var all []Album
		for _, a := range f.Albums {
			for _, n := range a.Artists {
				if ArtistID(n) == artistID {
					all = append(all, a)
					break
				}
			}
		}
		sort.Slice(all, func(i, j int) bool { return all[i].ReleaseDate > all[j].ReleaseDate })
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 || limit > 10 {
			limit = 10
		}
		items := []map[string]any{}
		for i := offset; i < len(all) && i < offset+limit; i++ {
			items = append(items, f.albumJSON(all[i]))
		}
		writeJSON(w, 200, map[string]any{"items": items, "total": len(all), "limit": limit, "offset": offset})
	case path == "/v1/me/player/devices":
		devs := []map[string]any{}
		for _, d := range f.Devices {
			devs = append(devs, map[string]any{"id": d.ID, "name": d.Name, "type": d.Type, "is_active": d.Active})
		}
		writeJSON(w, 200, map[string]any{"devices": devs})
	case path == "/v1/me/player/play" && r.Method == http.MethodPut:
		var body struct {
			ContextURI string `json:"context_uri"`
			Offset     struct {
				URI string `json:"uri"`
			} `json:"offset"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		dev := r.URL.Query().Get("device_id")
		if f.RequireDevice && dev == "" {
			writeJSON(w, 404, map[string]any{"error": map[string]any{"status": 404, "message": "Player command failed: No active device found", "reason": "NO_ACTIVE_DEVICE"}})
			return
		}
		f.Plays = append(f.Plays, PlayCommand{DeviceID: dev, ContextURI: body.ContextURI, OffsetURI: body.Offset.URI})
		w.WriteHeader(204)
	default:
		http.NotFound(w, r)
	}
}

// page cuts out what offset and limit ask for.
func page(r *http.Request, all []map[string]any, maxLimit int) map[string]any {
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > maxLimit {
		limit = maxLimit
	}
	from := min(offset, len(all))
	return map[string]any{"items": all[from:min(from+limit, len(all))], "total": len(all), "limit": limit, "offset": offset}
}

var fieldFilter = strings.NewReplacer("track:", " ", "artist:", " ", `"`, " ")

// search finds the tracks that contain every word of the query in their name,
// artists or album. Only tracks with a name of their own can be found.
func (f *Fake) search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	f.Searches = append(f.Searches, q)
	words := strings.Fields(strings.ToLower(fieldFilter.Replace(q)))
	ids := make([]string, 0, len(f.Albums))
	for id := range f.Albums {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	all := []map[string]any{}
	for _, id := range ids {
		a := f.Albums[id]
	tracks:
		for i, t := range a.Tracks {
			text := strings.ToLower(t.Name + " " + strings.Join(t.Artists, " ") + " " + a.Name)
			for _, word := range words {
				if !strings.Contains(text, word) {
					continue tracks
				}
			}
			all = append(all, f.trackJSON(a, i+1))
		}
	}
	writeJSON(w, 200, map[string]any{"tracks": page(r, all, 10)})
}

func (f *Fake) library(w http.ResponseWriter, r *http.Request) {
	if f.NoLibraryScope {
		writeJSON(w, 403, map[string]any{"error": map[string]any{"status": 403, "message": "Insufficient client scope"}})
		return
	}
	contains := []bool{}
	for _, uri := range strings.Split(r.URL.Query().Get("uris"), ",") {
		id := strings.TrimPrefix(uri, "spotify:track:")
		contains = append(contains, f.Saved[id])
		if r.Method == http.MethodPut {
			f.Saved[id] = true
		}
	}
	if r.Method == http.MethodPut {
		w.WriteHeader(200)
		return
	}
	writeJSON(w, 200, contains)
}

// likedSongs lists the saved tracks, ordered by id as Saved has no order.
func (f *Fake) likedSongs(w http.ResponseWriter, r *http.Request) {
	f.LibraryReads++
	if f.NoLibraryScope {
		writeJSON(w, 403, map[string]any{"error": map[string]any{"status": 403, "message": "Insufficient client scope"}})
		return
	}
	ids := make([]string, 0, len(f.Saved))
	for id := range f.Saved {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	all := []map[string]any{}
	for _, id := range ids {
		i := strings.LastIndex(id, "-t")
		n, _ := strconv.Atoi(id[i+2:])
		all = append(all, map[string]any{"added_at": "2026-01-01T00:00:00Z", "track": f.trackJSON(f.Albums[id[:i]], n)})
	}
	writeJSON(w, 200, page(r, all, 50))
}

func (f *Fake) recentlyPlayed(w http.ResponseWriter, r *http.Request) {
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 50 {
		limit = 50
	}
	// Spotify's window: the 50 most recent plays overall, then the after filter.
	hist := append([]Play(nil), f.History...)
	sort.Slice(hist, func(i, j int) bool { return hist[i].PlayedAt.After(hist[j].PlayedAt) })
	if len(hist) > 50 {
		hist = hist[:50]
	}
	items := []map[string]any{}
	var newest int64
	for _, p := range hist {
		ms := p.PlayedAt.UnixMilli()
		if after > 0 && ms <= after {
			continue
		}
		if len(items) >= limit {
			break
		}
		a := f.Albums[p.AlbumID]
		from := p.ContextAlbumID
		if from == "" {
			from = a.ID
		}
		items = append(items, map[string]any{
			"track":     f.trackJSON(a, p.Track),
			"played_at": p.PlayedAt.UTC().Format(time.RFC3339Nano),
			"context":   map[string]any{"type": "album", "uri": "spotify:album:" + from},
		})
		if ms > newest {
			newest = ms
		}
	}
	resp := map[string]any{"items": items, "next": nil, "cursors": nil}
	if newest > 0 {
		resp["cursors"] = map[string]any{"after": strconv.FormatInt(newest, 10)}
	}
	writeJSON(w, 200, resp)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// Demo fills the fake with a plausible listening history for development.
func (f *Fake) Demo(now time.Time) {
	f.AddAlbum(Album{ID: "asot1248", Name: "ASOT 1248 - A State Of Trance Episode 1248", Artists: []string{"Armin van Buuren"}, TotalTracks: 30, ReleaseDate: "2026-11-26"})
	f.AddAlbum(Album{ID: "asot1249", Name: "ASOT 1249 - A State Of Trance Episode 1249", Artists: []string{"Armin van Buuren"}, TotalTracks: 31, ReleaseDate: "2026-12-03"})
	f.AddAlbum(Album{ID: "asot1250", Name: "ASOT 1250 - A State Of Trance Episode 1250", Artists: []string{"Armin van Buuren"}, TotalTracks: 32, ReleaseDate: "2026-12-10", Tracks: []Track{
		{Name: "A State Of Trance (ASOT 1250) - Intro", Artists: []string{"Armin van Buuren"}, Seconds: 38},
		{Name: "Morning Tide (ASOT 1250)", Artists: []string{"Fake Farius"}, Seconds: 218},
		{Name: "Glass Harbour (ASOT 1250) [Tune Of The Week] - Nightform Remix", Artists: []string{"Lena Demo", "Nightform"}, Seconds: 209},
		{Name: "A State Of Trance ID #001 (ASOT 1250)", Artists: []string{"ID"}, Seconds: 219},
		{Name: "Not Out Yet (ASOT 1250) [Future Favorite]", Artists: []string{"Lena Demo"}, Seconds: 187},
		{Name: "Glass Harbour (ASOT 1250) - ID Remix", Artists: []string{"Lena Demo", "ID"}, Seconds: 186},
	}})
	f.AddAlbum(Album{ID: "tide", Name: "Morning Tide", Type: "single", Artists: []string{"Fake Farius"}, TotalTracks: 2, ReleaseDate: "2026-11-20", Tracks: []Track{
		{Name: "Morning Tide", Artists: []string{"Fake Farius"}, Seconds: 201}, {Name: "Morning Tide - Extended Mix", Artists: []string{"Fake Farius"}, Seconds: 389}}})
	f.AddAlbum(Album{ID: "tidermx", Name: "Morning Tide (Remixes)", Type: "single", Artists: []string{"Fake Farius"}, TotalTracks: 1, ReleaseDate: "2026-12-11", Tracks: []Track{
		{Name: "Morning Tide - Sunset Remix", Artists: []string{"Fake Farius", "Sunset"}, Seconds: 214}}})
	f.AddAlbum(Album{ID: "glass", Name: "Glass Harbour", Type: "single", Artists: []string{"Lena Demo"}, TotalTracks: 1, ReleaseDate: "2025-06-06", Tracks: []Track{
		{Name: "Glass Harbour", Artists: []string{"Lena Demo"}, Seconds: 195}}})
	f.AddAlbum(Album{ID: "glassrmx", Name: "Glass Harbour (Nightform Remix)", Type: "single", Artists: []string{"Lena Demo", "Nightform"}, TotalTracks: 1, ReleaseDate: "2026-12-04", Tracks: []Track{
		{Name: "Glass Harbour - Nightform Remix", Artists: []string{"Lena Demo", "Nightform"}, Seconds: 169}}})
	f.AddAlbum(Album{ID: "abgt611", Name: "Group Therapy 611", Artists: []string{"Above & Beyond"}, TotalTracks: 34, ReleaseDate: "2026-12-05"})
	f.AddAlbum(Album{ID: "fsoe900", Name: "FSOE 900", Artists: []string{"Aly & Fila"}, TotalTracks: 28, ReleaseDate: "2026-12-08"})
	f.AddAlbum(Album{ID: "pop1", Name: "Some Pop Album", Artists: []string{"Pop Star"}, TotalTracks: 12, ReleaseDate: "2025-01-01"})
	// Released but never played: found by discovery.
	f.AddAlbum(Album{ID: "asot1251", Name: "ASOT 1251 - A State Of Trance Episode 1251", Artists: []string{"Armin van Buuren"}, TotalTracks: 33, ReleaseDate: "2026-12-17"})
	f.AddAlbum(Album{ID: "asot1252", Name: "ASOT 1252 - A State Of Trance Episode 1252", Artists: []string{"Armin van Buuren"}, TotalTracks: 29, ReleaseDate: "2026-12-24"})
	f.AddAlbum(Album{ID: "fsoe901", Name: "FSOE 901", Artists: []string{"Aly & Fila"}, TotalTracks: 27, ReleaseDate: "2026-12-15"})
	f.AddAlbum(Album{ID: "armin-single", Name: "Some Single", Artists: []string{"Armin van Buuren"}, TotalTracks: 1, ReleaseDate: "2026-12-20"})
	f.Listen("asot1248", 1, 30, now.Add(-9*24*time.Hour))
	f.Listen("abgt611", 1, 20, now.Add(-5*24*time.Hour))
	f.Listen("asot1249", 1, 12, now.Add(-3*24*time.Hour))
	f.Listen("fsoe900", 1, 3, now.Add(-30*time.Hour))
	f.Listen("asot1250", 1, 6, now.Add(-2*time.Hour))
	f.Listen("pop1", 1, 5, now.Add(-20*time.Minute))
	f.Devices = []Device{{ID: "dev-phone", Name: "Pixel", Type: "Smartphone"}, {ID: "dev-pc", Name: "Desktop", Type: "Computer"}}
}

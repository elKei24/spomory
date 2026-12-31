package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/elKei24/spomory/internal/spotifytest"
)

// asotClient signs in and creates the ASOT show, which gets the id 1.
func asotClient(t *testing.T) (*spotifytest.Fake, string, *http.Client) {
	t.Helper()
	fake, srv := newTestServer(t)
	client := newClient()
	login(t, client, srv)
	resp, err := client.PostForm(srv.URL+"/shows", url.Values{"name": {"ASOT"}, "title_pattern": {`^ASOT\s*(?P<episode>\d+)`}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return fake, srv.URL, client
}

const episode = "/shows/1/episodes/asot1250"

func mustContain(t *testing.T, what, body string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("%s lacks %q:\n%s", what, want, body)
		}
	}
}

func TestEpisodePageListsSongs(t *testing.T) {
	_, base, client := asotClient(t)
	mustContain(t, "show page", get(t, client, base+"/shows/1", 200), `href="`+episode+`#last">Songs</a>`)
	mustContain(t, "overview", get(t, client, base+"/", 200), `href="`+episode+`#last"`)

	body := get(t, client, base+episode, 200)
	mustContain(t, "episode page", body, "31 songs", ">Morning Tide</a>", "Fake Farius · 3:38", "Nightform Remix · 3:29",
		"Intros and announcements (1)", `data-original="`+episode+`/tracks/asot1250-t02/original"`, "Last played")
	if strings.Contains(body, "Tune Of The Week") {
		t.Error("episode page shows the show's tags")
	}
	get(t, client, base+"/shows/1/episodes/pop1", 404)
	get(t, client, base+"/shows/9/episodes/asot1250", 404)
	get(t, client, base+episode+"/tracks/nope/original", 404)
}

// Albums lead to their songs; Spotify is one button further.
func TestAlbumsLinkToTheirSongs(t *testing.T) {
	_, base, client := asotClient(t)
	for _, page := range []string{"/", "/shows/1"} {
		body := get(t, client, base+page, 200)
		mustContain(t, page, body, `<a class="art" href="`+episode+`#last"`)
		if strings.Contains(body, `class="art" href="https://open.spotify.com`) {
			t.Errorf("%s: a cover opens Spotify", page)
		}
	}
	// Finished and unheard episodes open at the top.
	mustContain(t, "show page", get(t, client, base+"/shows/1", 200),
		`<a class="art" href="/shows/1/episodes/asot1248"`, `<a class="art" href="/shows/1/episodes/asot1252"`)
	mustContain(t, "episode page", get(t, client, base+episode, 200),
		`href="https://open.spotify.com/album/asot1250?highlight=spotify%3Atrack%3Aasot1250-t06" class="spotify"`,
		`data-play data-album="asot1250" data-track="asot1250-t06"`)
	mustContain(t, "unheard episode page", get(t, client, base+"/shows/1/episodes/asot1252", 200),
		`href="https://open.spotify.com/album/asot1252" class="spotify"`)
}

func TestSongsUpToTheLastPlayedAreMarked(t *testing.T) {
	fake, base, client := asotClient(t)
	// row returns the list item of a track.
	row := func(body, id string) string {
		_, rest, _ := strings.Cut(body, `id="t-`+id+`"`)
		before, _, _ := strings.Cut(rest, "</li>")
		start := strings.LastIndex(body[:len(body)-len(rest)], "<li")
		return body[start:len(body)-len(rest)] + before
	}
	const played, marker = `class="song played"`, `id="last"`

	body := get(t, client, base+episode, 200)
	mustContain(t, "song before the last played", row(body, "asot1250-t02"), played)
	mustContain(t, "last played song", row(body, "asot1250-t06"), marker)
	if strings.Contains(row(body, "asot1250-t07"), played) || strings.Count(body, marker) != 1 {
		t.Errorf("wrong songs marked:\n%s", body)
	}

	// Stopping at a spoken segment puts the marker on the song before it.
	a := fake.Albums["asot1249"]
	for range 11 {
		a.Tracks = append(a.Tracks, spotifytest.Track{Name: "Song (ASOT 1249)", Artists: []string{"A"}})
	}
	a.Tracks = append(a.Tracks, spotifytest.Track{Name: "A State Of Trance (ASOT 1249) - Shout Outs", Artists: []string{"Armin van Buuren"}, Seconds: 32})
	fake.AddAlbum(a)
	body = get(t, client, base+"/shows/1/episodes/asot1249", 200)
	mustContain(t, "song before the spoken segment", row(body, "asot1249-t11"), marker)
	if strings.Count(body, marker) != 1 {
		t.Error("more than one marker")
	}

	body = get(t, client, base+"/shows/1/episodes/asot1252", 200)
	if strings.Contains(body, played) || strings.Contains(body, "#last") || strings.Contains(body, marker) {
		t.Error("unheard episode has played songs")
	}
}

func TestLongEpisodeIsLoadedCompletely(t *testing.T) {
	fake, base, client := asotClient(t)
	a := fake.Albums["asot1249"]
	a.TotalTracks = 191
	fake.AddAlbum(a)
	mustContain(t, "episode page", get(t, client, base+"/shows/1/episodes/asot1249", 200), "191 songs", `id="t-asot1249-t191"`)
}

func TestFindOriginalAndSave(t *testing.T) {
	fake, base, client := asotClient(t)
	original := func(n string) string {
		return get(t, client, base+episode+"/tracks/asot1250-t"+n+"/original", 200)
	}

	body := original("02")
	mustContain(t, "matches", body, `data-save="tide-t01"`, `data-save="tide-t02"`, "Morning Tide - Extended Mix", `href="https://open.spotify.com/album/tide?highlight=spotify%3Atrack%3Atide-t01" class="spotify"`)
	// The Spotify app starts playing track links, but not album links.
	for _, b := range []string{body, get(t, client, base+episode, 200)} {
		if strings.Contains(b, "open.spotify.com/track/") {
			t.Errorf("links to a track, which starts playing:\n%s", b)
		}
	}
	if strings.Contains(body, "<html") || strings.Contains(body, `class="warn"`) || strings.Contains(body, "asot1250-t02\"") {
		t.Errorf("unexpected content:\n%s", body)
	}
	if body := original("03"); !strings.Contains(body, "glassrmx-t01") || strings.Contains(body, "glass-t01") {
		t.Errorf("remix: only the remix should match:\n%s", body)
	}
	mustContain(t, "unnamed remix", original("06"), "does not name the remixer", "glass-t01")
	mustContain(t, "unreleased song", original("05"), "No original found", "https://open.spotify.com/search/Lena%20Demo%20Not%20Out%20Yet")
	searches := len(fake.Searches)
	mustContain(t, "unknown song", original("04"), "does not name this song")
	if len(fake.Searches) != searches {
		t.Error("searched for an unknown song")
	}

	post := func(path, origin string) int {
		req, _ := http.NewRequest("POST", base+path, nil)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := post("/library/tide-t02", "https://evil.example"); code != 403 || len(fake.Saved) != 0 {
		t.Errorf("cross-site save: %d, saved %v", code, fake.Saved)
	}
	if code := post("/library/a,spotify:track:b", ""); code != 400 || len(fake.Saved) != 0 {
		t.Errorf("save of a list: %d, saved %v", code, fake.Saved)
	}
	if code := post("/library/tide-t02", ""); code != 200 || !fake.Saved["tide-t02"] || len(fake.Saved) != 1 {
		t.Errorf("save: %d, saved %v", code, fake.Saved)
	}
	body = original("02")
	if !strings.Contains(body, "disabled>Saved<") || strings.Contains(body, `data-save="tide-t02"`) {
		t.Errorf("saved track not marked:\n%s", body)
	}
}

// Who connected before the library permission existed can still search and is
// led through the sign-in back to the song.
func TestSaveNeedsReconnect(t *testing.T) {
	fake, base, client := asotClient(t)
	fake.NoLibraryScope = true
	body := get(t, client, base+episode+"/tracks/asot1250-t02/original", 200)
	link := "/auth/login?back=" + url.QueryEscape(episode+"#t-asot1250-t02")
	mustContain(t, "matches", strings.ToLower(body), "morning tide - extended mix", strings.ToLower(link))
	if strings.Contains(body, "data-save") {
		t.Error("offers to save without permission")
	}
	resp, err := client.Post(base+"/library/tide-t01", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Errorf("save without permission: %d", resp.StatusCode)
	}

	for back, want := range map[string]string{episode: episode, "//evil.example/": "/"} {
		resp, err = client.Get(base + "/auth/login?back=" + url.QueryEscape(back))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.Request.URL.Path != want || !strings.HasPrefix(resp.Request.URL.String(), base) {
			t.Errorf("sign-in with back=%s ended at %s", back, resp.Request.URL)
		}
	}
}

func TestSongsWhenSpotifyFails(t *testing.T) {
	fake, base, client := asotClient(t)
	fake.FailWith = 429
	mustContain(t, "episode page", get(t, client, base+episode, 200), "could not be loaded", "Try again in 7s")
	fake.FailWith = 0
	get(t, client, base+episode, 200)
	fake.FailWith = 500
	mustContain(t, "fragment", get(t, client, base+episode+"/tracks/asot1250-t02/original", 502), "HTTP 500")
	get(t, newClient(), base+episode+"/tracks/asot1250-t02/original", 401)
}

func TestSavedVersionsAreShown(t *testing.T) {
	fake, base, client := asotClient(t)
	original := func(n string) string {
		return get(t, client, base+episode+"/tracks/asot1250-t"+n+"/original", 200)
	}
	const heading = "Already in your Liked Songs"
	if body := original("02"); strings.Contains(body, heading) || strings.Contains(body, `class="warn"`) {
		t.Errorf("nothing is saved:\n%s", body)
	}

	// A library of several pages.
	fake.AddAlbum(spotifytest.Album{ID: "big", Name: "Big", TotalTracks: 230})
	for i := 1; i <= 230; i++ {
		fake.Saved[fmt.Sprintf("big-t%02d", i)] = true
	}
	fake.Saved["tidermx-t01"] = true
	fake.Saved["tide-t01"] = true
	fake.LibraryReads = 0
	body := original("02")
	saved, found, ok := strings.Cut(body, "Found on Spotify")
	mustContain(t, "saved versions", saved, heading, "Morning Tide - Sunset Remix", `href="https://open.spotify.com/album/tidermx?highlight=spotify%3Atrack%3Atidermx-t01"`)
	mustContain(t, "matches", found, "disabled>Saved<", `data-save="tide-t02"`)
	if !ok || strings.Contains(saved, "tide-t01") || fake.LibraryReads != 5 {
		t.Errorf("%d reads:\n%s", fake.LibraryReads, body)
	}

	// From now on one request does, until something was removed.
	original("02")
	fake.Saved["aaa-t01"] = true // new, sorts first
	original("02")
	if fake.LibraryReads != 7 {
		t.Errorf("%d reads, want 7", fake.LibraryReads)
	}
	delete(fake.Saved, "tidermx-t01")
	if body := original("02"); strings.Contains(body, heading) {
		t.Errorf("removed version still shown:\n%s", body)
	}

	// More than a page of new songs can hide a removed one from the total.
	fake.Saved["tidermx-t01"] = true
	mustContain(t, "saved again", original("02"), heading)
	delete(fake.Saved, "tidermx-t01")
	fake.AddAlbum(spotifytest.Album{ID: "aab", Name: "New", TotalTracks: 51})
	for i := 1; i <= 51; i++ {
		fake.Saved[fmt.Sprintf("aab-t%02d", i)] = true
	}
	delete(fake.Saved, "aaa-t01") // would otherwise be a known song on the first page
	fake.Saved["aab-t52"] = true
	if body := original("02"); strings.Contains(body, heading) {
		t.Errorf("version removed among many additions still shown:\n%s", body)
	}

	// Also without a match, e.g. for the show's own copy of an unreleased song.
	fake.Saved["asot1250-t05"] = true
	body = original("05")
	mustContain(t, "song in the show's version", body, heading, "Not Out Yet (ASOT 1250) [Future Favorite]")
	// An unnamed song needs no look into the library.
	reads := fake.LibraryReads
	original("04")
	if fake.LibraryReads != reads {
		t.Error("read the library for an unknown song")
	}
}

package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/elKei24/spomory/internal/app"
	"github.com/elKei24/spomory/internal/collector"
	"github.com/elKei24/spomory/internal/secrets"
	"github.com/elKei24/spomory/internal/spotify"
	"github.com/elKei24/spomory/internal/spotifytest"
	"github.com/elKei24/spomory/internal/store"
)

// newTestServer wires a fake Spotify, an in-memory store and the web server.
func newTestServer(t *testing.T) (*spotifytest.Fake, *httptest.Server) {
	t.Helper()
	fake := spotifytest.New()
	fake.Demo(time.Now())
	fakeSrv := httptest.NewServer(fake)
	t.Cleanup(fakeSrv.Close)

	st, _ := store.Open(":memory:")
	t.Cleanup(func() { st.Close() })
	box, _ := secrets.New(bytes.Repeat([]byte{2}, 32))
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	sp := spotify.New("cid", "", "")
	sp.AccountsURL, sp.APIURL = fakeSrv.URL, fakeSrv.URL+"/v1"
	a := app.New(st, sp, box, log)
	col := collector.New(a, time.Hour, 3*time.Minute, 15*time.Minute)
	// BaseURL is only known after the test server starts; build then wire.
	srv := httptest.NewUnstartedServer(nil)
	srv.Start()
	t.Cleanup(srv.Close)
	sp.RedirectURL = srv.URL + "/auth/callback"
	web, err := New(a, col, srv.URL, log)
	if err != nil {
		t.Fatal(err)
	}
	web.Version = "v1.2.3"
	srv.Config.Handler = web.Handler()
	return fake, srv
}

func newClient() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar}
}

// login runs the OAuth round trip through the fake for the client.
func login(t *testing.T, client *http.Client, srv *httptest.Server) {
	t.Helper()
	resp, err := client.Get(srv.URL + "/auth/login")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("login: %d at %s", resp.StatusCode, resp.Request.URL)
	}
}

func TestFullFlow(t *testing.T) {
	fake, srv := newTestServer(t)
	client := newClient()

	// Landing page.
	body := get(t, client, srv.URL+"/", 200)
	if !strings.Contains(body, "Connect Spotify") {
		t.Fatal("landing page missing connect button")
	}
	// Spotify's Developer Terms require both before a user connects.
	for _, want := range []string{`id="privacy"`, `id="terms"`, "third-party beneficiary"} {
		if !strings.Contains(body, want) {
			t.Errorf("landing page missing %q", want)
		}
	}

	// Login round-trips through the fake and lands on /unassigned.
	resp, err := client.Get(srv.URL + "/auth/login")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(resp.Request.URL.Path, "/unassigned") {
		t.Fatalf("after login: %d %s", resp.StatusCode, resp.Request.URL)
	}
	if !strings.Contains(string(b), "ASOT 1250") || !strings.Contains(string(b), "Looks like episodes") {
		t.Fatalf("unassigned page lacks demo albums:\n%s", b)
	}

	// Create a show from the suggested pattern.
	form := "name=A+State+of+Trance&title_pattern=" + "%5EASOT%5Cs*%28%3FP%3Cepisode%3E%5Cd%2B%29" + "&artist_filter=Armin"
	resp, err = client.Post(srv.URL+"/shows", "application/x-www-form-urlencoded", strings.NewReader(form))
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(resp.Request.URL.Path, "/shows/") {
		t.Fatalf("create show landed on %s: %s", resp.Request.URL, b)
	}
	page := string(b)
	for _, want := range []string{"Episode 1250", "track 6 of 32", "Episode 1249", "Finished", "Episode 1252", "Not started", "released 24 Dec 2026", "released 10 Dec 2026"} {
		if !strings.Contains(page, want) {
			t.Errorf("show page missing %q", want)
		}
	}

	// Overview shows the current episode with a resume link.
	body = get(t, client, srv.URL+"/", 200)
	if !strings.Contains(body, "https://open.spotify.com/album/asot1250?highlight=spotify%3Atrack%3Aasot1250-t06") {
		t.Errorf("overview lacks resume link:\n%s", body)
	}
	if !strings.Contains(body, `class="badge">New</span>`) || !strings.Contains(body, `href="/shows/1/episodes/asot1252"`) || !strings.Contains(body, "Episode 1252") {
		t.Errorf("overview lacks new episode:\n%s", body)
	}

	// JSON API.
	var ov struct {
		Shows []struct {
			Name    string `json:"name"`
			Current struct {
				Episode int `json:"episode"`
				Track   int `json:"track"`
			} `json:"current"`
			Unheard []struct {
				Episode     int    `json:"episode"`
				ReleaseDate string `json:"release_date"`
			} `json:"unheard"`
		} `json:"shows"`
	}
	json.Unmarshal([]byte(get(t, client, srv.URL+"/api/overview", 200)), &ov)
	if len(ov.Shows) != 1 || ov.Shows[0].Current.Episode != 1250 || ov.Shows[0].Current.Track != 6 {
		t.Errorf("api overview: %+v", ov)
	}
	if len(ov.Shows[0].Unheard) != 2 || ov.Shows[0].Unheard[0].Episode != 1252 || ov.Shows[0].Unheard[0].ReleaseDate != "2026-12-24" {
		t.Errorf("api unheard: %+v", ov.Shows[0].Unheard)
	}

	// Play now: no active device -> 409 with devices, then with a device -> 200.
	resp, _ = client.Post(srv.URL+"/play/asot1250", "application/json", strings.NewReader(`{"track_id":"asot1250-t06"}`))
	if resp.StatusCode != 409 {
		t.Fatalf("play without device: %d", resp.StatusCode)
	}
	var dv struct {
		Devices []spotify.Device `json:"devices"`
	}
	json.NewDecoder(resp.Body).Decode(&dv)
	resp.Body.Close()
	if len(dv.Devices) != 2 {
		t.Fatalf("devices: %+v", dv)
	}
	resp, _ = client.Post(srv.URL+"/play/asot1250", "application/json", strings.NewReader(`{"track_id":"asot1250-t06","device_id":"dev-pc"}`))
	resp.Body.Close()
	if resp.StatusCode != 200 || len(fake.Plays) != 1 || fake.Plays[0].OffsetURI != "spotify:track:asot1250-t06" || fake.Plays[0].ContextURI != "spotify:album:asot1250" {
		t.Errorf("play: status=%d cmds=%+v", resp.StatusCode, fake.Plays)
	}

	// Cross-site POST is rejected.
	req, _ := http.NewRequest("POST", srv.URL+"/poll", nil)
	req.Header.Set("Origin", "https://evil.example")
	resp, _ = client.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Errorf("cross-site POST: %d", resp.StatusCode)
	}

	// Settings renders.
	body = get(t, client, srv.URL+"/settings", 200)
	for _, want := range []string{"checked every 1h, and every 3min while you are listening to one of your shows", "repeated every 6h<"} {
		if !strings.Contains(body, want) {
			t.Errorf("settings page lacks %q:\n%s", want, body)
		}
	}
	if !strings.Contains(body, "Matches 3 albums") {
		t.Errorf("settings page lacks match count:\n%s", body)
	}
	// The version is in the footer of the settings page only.
	if _, footer, _ := strings.Cut(body, "<footer>"); !strings.Contains(footer, "Spomory v1.2.3") {
		t.Errorf("settings page footer lacks the version:\n%s", footer)
	}
	if strings.Contains(get(t, client, srv.URL+"/", 200), "v1.2.3") {
		t.Error("start page shows the version")
	}
}

func TestShowPageListsOlderEpisodesWithoutNewBadge(t *testing.T) {
	fake, srv := newTestServer(t)
	fake.AddAlbum(spotifytest.Album{ID: "asot1240", Name: "ASOT 1240", Artists: []string{"Armin van Buuren"}, TotalTracks: 30, ReleaseDate: "2026-10-01"})
	client := newClient()
	login(t, client, srv)
	resp, err := client.PostForm(srv.URL+"/shows", url.Values{"name": {"ASOT"}, "title_pattern": {`^ASOT\s*(?P<episode>\d+)`}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	rows := map[string]string{}
	for _, row := range strings.Split(string(b), "<article")[1:] {
		for _, ep := range []string{"1240", "1250", "1252"} {
			if strings.Contains(row, "<h3>Episode "+ep) {
				rows[ep] = row
			}
		}
	}
	const badge, skip, markDone = `class="badge">New<`, ">Skip<", ">Mark done<"
	if r := rows["1240"]; !strings.Contains(r, "Not started") || strings.Contains(r, badge) || strings.Contains(r, skip) || strings.Contains(r, markDone) {
		t.Errorf("older episode row:\n%s", r)
	}
	if r := rows["1252"]; !strings.Contains(r, badge) || !strings.Contains(r, skip) {
		t.Errorf("new episode row:\n%s", r)
	}
	if r := rows["1250"]; !strings.Contains(r, markDone) {
		t.Errorf("started episode row:\n%s", r)
	}
	if !strings.Contains(string(b), "2 new") {
		t.Errorf("show page counts older episodes as new:\n%s", b)
	}
}

func TestOverviewReplacesFinishedEpisodeWithNewOne(t *testing.T) {
	_, srv := newTestServer(t)
	client := newClient()
	login(t, client, srv)
	post := func(path string, form url.Values) {
		t.Helper()
		resp, err := client.PostForm(srv.URL+path, form)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("POST %s: %d", path, resp.StatusCode)
		}
	}
	post("/shows", url.Values{"name": {"ASOT"}, "title_pattern": {`^ASOT\s*(?P<episode>\d+)`}})
	for _, id := range []string{"asot1249", "asot1250"} { // 1248 is finished already
		post("/shows/1/episodes/"+id+"/done", url.Values{"done": {"1"}})
	}

	body := get(t, client, srv.URL+"/", 200)
	if strings.Contains(body, "asot1250") || strings.Contains(body, "· finished<") {
		t.Errorf("overview still shows the finished episode:\n%s", body)
	}
	for _, want := range []string{`Episode <strong>1252</strong> <span class="badge">New</span>`, `data-album="asot1252"`, `href="/shows/1/episodes/asot1251"`} {
		if !strings.Contains(body, want) {
			t.Errorf("overview lacks %q:\n%s", want, body)
		}
	}
	if n := strings.Count(body, `class="badge">New<`); n != 2 {
		t.Errorf("%d new badges, want 2:\n%s", n, body)
	}

	// Without a newer episode the finished one stays.
	for _, id := range []string{"asot1251", "asot1252"} {
		post("/shows/1/episodes/"+id+"/done", url.Values{"done": {"1"}})
	}
	if body = get(t, client, srv.URL+"/", 200); !strings.Contains(body, "Episode <strong>1250</strong> · finished") {
		t.Errorf("overview lacks the finished episode:\n%s", body)
	}
}

func get(t *testing.T, c *http.Client, url string, want int) string {
	t.Helper()
	resp, err := c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != want {
		t.Fatalf("GET %s: %d\n%s", url, resp.StatusCode, b)
	}
	return string(b)
}

// A session cookie of a disconnected account must not sign in the account
// that connects afterwards. With integer rowids SQLite would hand the next
// account the deleted id; user ids are random UUIDs for this reason.
func TestStaleSessionAfterDisconnect(t *testing.T) {
	fake, srv := newTestServer(t)
	alice := newClient()
	login(t, alice, srv)
	u, _ := url.Parse(srv.URL)
	var stale *http.Cookie
	for _, c := range alice.Jar.Cookies(u) {
		if c.Name == sessionCookie {
			stale = c
		}
	}
	if stale == nil {
		t.Fatal("no session cookie after login")
	}

	resp, err := alice.PostForm(srv.URL+"/auth/disconnect", url.Values{"confirm": {"yes"}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), "Disconnected and all data deleted.") {
		t.Fatalf("disconnect did not land on the landing page with a flash:\n%s", b)
	}

	fake.UserID, fake.Name = "bob", "Bob"
	bob := newClient()
	login(t, bob, srv)
	if !strings.Contains(get(t, bob, srv.URL+"/settings", 200), "Connected as <strong>Bob</strong>") {
		t.Fatal("bob is not signed in")
	}

	// Alice's old cookie, replayed: must not be Bob's session.
	replay := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequest("GET", srv.URL+"/settings", nil)
	req.AddCookie(stale)
	resp, err = replay.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Errorf("stale cookie: got %d %s, want redirect to /", resp.StatusCode, resp.Header.Get("Location"))
	}
}

// Flash messages travel in a cookie, so a crafted link cannot put text into
// the page, and the message shows once.
func TestFlashNotFromQuery(t *testing.T) {
	_, srv := newTestServer(t)
	client := newClient()
	if body := get(t, client, srv.URL+"/?flash=Your+account+is+locked", 200); strings.Contains(body, "account is locked") {
		t.Error("query parameter rendered as flash")
	}
	login(t, client, srv)
	resp, err := client.PostForm(srv.URL+"/shows", url.Values{"name": {""}, "back": {"/settings"}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.Request.URL.Path != "/settings" || resp.Request.URL.RawQuery != "" || !strings.Contains(string(b), "A show needs a name.") {
		t.Errorf("flash after redirect: url=%s body has message=%v", resp.Request.URL, strings.Contains(string(b), "A show needs a name."))
	}
	if strings.Contains(get(t, client, srv.URL+"/settings", 200), "A show needs a name.") {
		t.Error("flash shown twice")
	}
}

func TestBackTo(t *testing.T) {
	cases := map[string]string{
		"/settings":                  "/settings",
		"/shows/3?x=1#show-3":        "/shows/3?x=1#show-3",
		"":                           "/def",
		"settings":                   "/def",
		"//evil.example":             "/def",
		"/\\evil.example":            "/def",
		"/\\/evil.example":           "/def",
		"https://evil.example/":      "/def",
		"javascript:alert(1)":        "/def",
		"/settings\r\nSet-Cookie: x": "/def",
	}
	for in, want := range cases {
		r := httptest.NewRequest("POST", "/", strings.NewReader(url.Values{"back": {in}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if got := backTo(r, "/def"); got != want {
			t.Errorf("backTo(%q) = %q, want %q", in, got, want)
		}
	}
}

// Unexpected errors do not reach the browser in detail.
func TestFailHidesDetails(t *testing.T) {
	s := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	rec := httptest.NewRecorder()
	s.fail(rec, errors.New("sql: open /data/spomory.db: permission denied"))
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "spomory.db") {
		t.Errorf("fail: %d %q", rec.Code, rec.Body.String())
	}
}

func TestPlayingNow(t *testing.T) {
	fake, srv := newTestServer(t)
	now := time.Now()
	fake.AddAlbum(spotifytest.Album{ID: "before", Name: "Before", Artists: []string{"A"}, TotalTracks: 10})
	fake.AddAlbum(spotifytest.Album{ID: "current", Name: "Mix 7", Artists: []string{"A"}, TotalTracks: 30})
	fake.Listen("before", 1, 1, now.Add(-8*time.Minute))
	fake.Listen("current", 1, 1, now.Add(-4*time.Minute))
	client := newClient()
	login(t, client, srv)

	body := get(t, client, srv.URL+"/unassigned", 200)
	if strings.Count(body, "playing now") != 1 || !strings.Contains(body, "1 plays · playing now") || !strings.Contains(body, "last heard 8 minutes ago") {
		t.Errorf("only the newest album should be playing now:\n%s", body)
	}
	resp, err := client.PostForm(srv.URL+"/shows", url.Values{"name": {"Mix"}, "title_pattern": {`^Mix (?P<episode>\d+)`}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	for _, page := range []string{srv.URL + "/", resp.Request.URL.String()} {
		if body := get(t, client, page, 200); !strings.Contains(body, "playing now") || strings.Contains(body, "4 minutes ago") {
			t.Errorf("%s does not say playing now:\n%s", page, body)
		}
	}
}

func TestHeard(t *testing.T) {
	s := &Server{Collector: collector.New(nil, time.Hour, 3*time.Minute, 15*time.Minute)}
	now := time.Now()
	recent, old := now.Add(-4*time.Minute), now.Add(-20*time.Minute)
	for _, tc := range []struct {
		lastPlay, t time.Time
		want        string
	}{
		{recent, recent, "playing now"},
		{now, recent, "last heard 4 minutes ago"},
		{old, old, "last heard 20 minutes ago"},
	} {
		if got := s.heard(tc.lastPlay, tc.t); got != tc.want {
			t.Errorf("heard(%v, %v) = %q, want %q", tc.lastPlay, tc.t, got, tc.want)
		}
	}
}

func TestDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0:                       "0s",
		90 * time.Second:        "1min 30s",
		15 * time.Minute:        "15min",
		90 * time.Minute:        "1h 30min",
		6 * time.Hour:           "6h",
		time.Hour + time.Second: "1h 1s",
	} {
		if got := duration(d); got != want {
			t.Errorf("duration(%v) = %q, want %q", d, got, want)
		}
	}
}

// Open pages reload as often as users listening to a show are polled; the landing page
// has nothing to refresh.
func TestReloadInterval(t *testing.T) {
	_, srv := newTestServer(t)
	client := newClient()
	if body := get(t, client, srv.URL+"/", 200); strings.Contains(body, "data-reload-seconds") {
		t.Error("landing page reloads itself")
	}
	login(t, client, srv)
	if body := get(t, client, srv.URL+"/", 200); !strings.Contains(body, `data-reload-seconds="180"`) {
		t.Error("signed-in page does not reload every ActiveInterval")
	}
}

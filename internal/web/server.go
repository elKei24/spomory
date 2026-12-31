// Package web serves Spomory's HTML pages and small JSON API.
package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/elKei24/spomory/internal/app"
	"github.com/elKei24/spomory/internal/collector"
	"github.com/elKei24/spomory/internal/originals"
	"github.com/elKei24/spomory/internal/shows"
	"github.com/elKei24/spomory/internal/spotify"
	"github.com/elKei24/spomory/internal/store"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static/*
var staticFS embed.FS

const (
	sessionCookie = "spomory_session"
	oauthCookie   = "spomory_oauth"
	flashCookie   = "spomory_flash"
	sessionTTL    = 90 * 24 * time.Hour
)

// Server holds the HTTP handlers.
type Server struct {
	App       *app.App
	Collector *collector.Collector
	BaseURL   string
	Log       *slog.Logger
	// Version is the running build, shown in the footer of the settings page.
	Version string
	tmpl    map[string]*template.Template
	mux     *http.ServeMux
	secure  bool
}

// New builds the server and parses the templates.
func New(a *app.App, c *collector.Collector, baseURL string, log *slog.Logger) (*Server, error) {
	s := &Server{App: a, Collector: c, BaseURL: strings.TrimRight(baseURL, "/"), Log: log, tmpl: map[string]*template.Template{}}
	s.secure = strings.HasPrefix(s.BaseURL, "https://")
	pages, err := fs.Glob(templateFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	for _, p := range pages {
		name := strings.TrimPrefix(p, "templates/")
		if name == "layout.html" {
			continue
		}
		t, err := template.New("layout.html").Funcs(s.funcs()).ParseFS(templateFS, "templates/layout.html", p)
		if err != nil {
			return nil, fmt.Errorf("parsing %s: %w", p, err)
		}
		s.tmpl[name] = t
	}
	s.routes()
	return s, nil
}

// Handler returns the root handler.
func (s *Server) Handler() http.Handler { return s.harden(s.mux) }

// maxBodyBytes caps request bodies. Forms and the play request are tiny.
const maxBodyBytes = 1 << 20

// harden sets the response headers every answer gets and bounds request
// bodies. The policy allows scripts and styles from this origin only, so
// the templates carry no inline handlers; cover images are loaded from
// Spotify's CDN, hence img-src https:.
func (s *Server) harden(h http.Handler) http.Handler {
	csp := "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' https:; " +
		"connect-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("Content-Security-Policy", csp)
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("X-Frame-Options", "DENY")
		hd.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		hd.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		// Pages show personal listening history; static files override this.
		hd.Set("Cache-Control", "no-store")
		// No Strict-Transport-Security: Spomory never terminates TLS, and
		// transport policy for a hostname belongs to the reverse proxy that
		// does.
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		}
		h.ServeHTTP(w, r)
	})
}

func (s *Server) routes() {
	m := http.NewServeMux()
	static, _ := fs.Sub(staticFS, "static")
	m.Handle("GET /static/", http.StripPrefix("/static/", cacheControl(http.FileServerFS(static))))
	m.HandleFunc("GET /manifest.webmanifest", s.manifest)
	m.HandleFunc("GET /healthz", s.healthz)

	m.HandleFunc("GET /{$}", s.index)
	m.HandleFunc("GET /auth/login", s.authLogin)
	m.HandleFunc("GET /auth/callback", s.authCallback)
	m.HandleFunc("POST /auth/logout", s.csrf(s.authLogout))
	m.HandleFunc("POST /auth/disconnect", s.csrf(s.withUser(s.authDisconnect)))

	m.HandleFunc("GET /shows/{id}", s.withUser(s.showPage))
	m.HandleFunc("POST /shows", s.csrf(s.withUser(s.showCreate)))
	m.HandleFunc("POST /shows/{id}", s.csrf(s.withUser(s.showUpdate)))
	m.HandleFunc("POST /shows/{id}/delete", s.csrf(s.withUser(s.showDelete)))
	m.HandleFunc("POST /shows/{id}/episodes/{album}/done", s.csrf(s.withUser(s.episodeDone)))
	m.HandleFunc("GET /shows/{id}/episodes/{album}", s.withUser(s.episodePage))
	m.HandleFunc("GET /shows/{id}/episodes/{album}/tracks/{track}/original", s.withUser(s.original))
	m.HandleFunc("POST /library/{track}", s.csrf(s.withUser(s.save)))
	m.HandleFunc("GET /unassigned", s.withUser(s.unassigned))
	m.HandleFunc("GET /settings", s.withUser(s.settings))
	m.HandleFunc("POST /poll", s.csrf(s.withUser(s.pollNow)))
	m.HandleFunc("POST /discover", s.csrf(s.withUser(s.discoverNow)))
	m.HandleFunc("POST /play/{album}", s.csrf(s.withUser(s.play)))
	m.HandleFunc("GET /api/overview", s.withUser(s.apiOverview))
	s.mux = m
}

// healthz answers 200 "ok" while the database responds and 503 otherwise.
// It is unauthenticated and reveals nothing, so monitors and the container
// health check can probe it. It deliberately ignores the collector: a
// revoked Spotify token or a rate-limit pause is a per-user condition that
// a restart would not fix; the settings page shows that status instead.
func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if s.App != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if err := s.App.Store.Ping(ctx); err != nil {
			s.Log.Error("health check failed", "err", err)
			http.Error(w, "unhealthy", http.StatusServiceUnavailable)
			return
		}
	}
	w.Write([]byte("ok"))
}

// asset returns the URL of a static file with a hash of its content, so that
// browsers fetch a changed file at once instead of after max-age.
func asset(name string) (string, error) {
	b, err := staticFS.ReadFile("static/" + name)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("/static/%s?v=%.6x", name, sha256.Sum256(b)), nil
}

func cacheControl(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400")
		h.ServeHTTP(w, r)
	})
}

// --- template plumbing -----------------------------------------------------

type pageData struct {
	Title   string
	User    *store.User
	Flash   string
	Path    string
	Data    any
	Version string
	// LastPlay is the time of the user's newest play of anything.
	LastPlay time.Time
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, name, title string, user *store.User, data any) {
	t, ok := s.tmpl[name]
	if !ok {
		http.Error(w, "template missing: "+name, 500)
		return
	}
	pd := pageData{Title: title, User: user, Path: r.URL.Path, Data: data, Version: s.Version, Flash: s.takeFlash(w, r)}
	if user != nil {
		var err error
		if pd.LastPlay, err = s.App.Store.LastPlay(r.Context(), user.ID); err != nil {
			s.Log.Error("reading last play", "err", err)
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := t.ExecuteTemplate(w, "layout.html", pd); err != nil {
		s.Log.Error("render", "template", name, "err", err)
	}
}

func (s *Server) funcs() template.FuncMap {
	return template.FuncMap{
		"asset":     asset,
		"timeago":   timeAgo,
		"heard":     s.heard,
		"duration":  duration,
		"resumeURL": spotify.AlbumURL,
		"trackURL":  spotify.TrackURL,
		"length":    trackLength,
		"position":  position,
		"percent": func(p store.EpisodeProgress) int {
			if p.TotalTracks == 0 || p.LastDisc != 1 {
				return 0
			}
			return p.LastTrack * 100 / p.TotalTracks
		},
		"epLabel": func(p store.EpisodeProgress) string {
			if p.Part != "" {
				return fmt.Sprintf("%d (%s)", p.EpisodeNumber, p.Part)
			}
			return strconv.Itoa(p.EpisodeNumber)
		},
		"suggestPattern": shows.SuggestPattern,
		"firstArtist": func(s string) string {
			if i := strings.Index(s, ","); i > 0 {
				return s[:i]
			}
			return s
		},
		"date":        func(t time.Time) string { return t.Local().Format("2006-01-02 15:04") },
		"now":         time.Now,
		"releaseDate": releaseDate,
		"take": func(n int, eps []store.EpisodeProgress) []store.EpisodeProgress {
			if len(eps) > n {
				return eps[:n]
			}
			return eps
		},
		"sub": func(a, b int) int { return a - b },
		"playBtn": func(albumID, trackID string) map[string]string {
			return map[string]string{"AlbumID": albumID, "TrackID": trackID}
		},
		"songRow": func(ep store.EpisodeProgress, song originals.Song) map[string]any {
			return map[string]any{"Episode": ep, "Song": song, "Last": song.Track.ID == ep.LastTrackID}
		},
		"albumList": func(lastPlay time.Time, albums []store.PlayedAlbum) map[string]any {
			return map[string]any{"LastPlay": lastPlay, "Albums": albums}
		},
		"initials": func(name string) string {
			var b []rune
			for _, w := range strings.Fields(name) {
				if r := []rune(w)[0]; unicode.IsLetter(r) || unicode.IsDigit(r) {
					b = append(b, unicode.ToUpper(r))
				}
				if len(b) == 3 {
					break
				}
			}
			return string(b)
		},
	}
}

func position(p store.EpisodeProgress) string {
	if p.LastDisc > 1 {
		return fmt.Sprintf("disc %d, track %d", p.LastDisc, p.LastTrack)
	}
	if p.TotalTracks > 0 {
		return fmt.Sprintf("track %d of %d", p.LastTrack, p.TotalTracks)
	}
	return fmt.Sprintf("track %d", p.LastTrack)
}

// releaseDate formats Spotify's release_date, which comes with day, month
// or year precision.
func releaseDate(s string) string {
	for _, f := range []struct{ in, out string }{{"2006-01-02", "2 Jan 2006"}, {"2006-01", "Jan 2006"}, {"2006", "2006"}} {
		if t, err := time.Parse(f.in, s); err == nil {
			return t.Format(f.out)
		}
	}
	return s
}

func timeAgo(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return plural(int(d.Minutes()), "minute") + " ago"
	case d < 48*time.Hour:
		return plural(int(d.Hours()), "hour") + " ago"
	case d < 60*24*time.Hour:
		return plural(int(d.Hours()/24), "day") + " ago"
	default:
		return t.Local().Format("2 Jan 2006")
	}
}

// heard says when an album was last heard. lastPlay is the user's newest play
// of anything: only the album it belongs to can still be playing.
func (s *Server) heard(lastPlay, t time.Time) string {
	if !t.Before(lastPlay) && s.Collector.Listening(t) {
		return "playing now"
	}
	return "last heard " + timeAgo(t)
}

// duration formats an interval without zero units, e.g. "15min" or "1h 30min".
func duration(d time.Duration) string {
	d = d.Round(time.Second)
	var parts []string
	for _, u := range []struct {
		size time.Duration
		name string
	}{{time.Hour, "h"}, {time.Minute, "min"}, {time.Second, "s"}} {
		if n := d / u.size; n > 0 {
			parts = append(parts, fmt.Sprintf("%d%s", n, u.name))
			d -= n * u.size
		}
	}
	if len(parts) == 0 {
		return "0s"
	}
	return strings.Join(parts, " ")
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

// --- auth / session --------------------------------------------------------

type userKey struct{}

func (s *Server) currentUser(r *http.Request) *store.User {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil
	}
	v, err := s.App.Secrets.Verify(c.Value, time.Now())
	if err != nil {
		return nil
	}
	// The id is a random UUID, so a session of a disconnected account can
	// never name whoever connects next (see store.User).
	u, err := s.App.Store.GetUser(r.Context(), v)
	if err != nil {
		return nil
	}
	return &u
}

func (s *Server) withUser(h func(http.ResponseWriter, *http.Request, *store.User)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := s.currentUser(r)
		if u == nil {
			if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/play/") ||
				strings.HasPrefix(r.URL.Path, "/library/") || strings.HasSuffix(r.URL.Path, "/original") {
				http.Error(w, `{"error":"not signed in"}`, http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		h(w, r, u)
	}
}

// csrf rejects cross-site POSTs using the Fetch metadata and Origin headers.
func (s *Server) csrf(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
			http.Error(w, "cross-site request rejected", http.StatusForbidden)
			return
		}
		if o := r.Header.Get("Origin"); o != "" && !strings.EqualFold(o, s.BaseURL) {
			if ou, err := url.Parse(o); err != nil || !strings.EqualFold(ou.Host, r.Host) {
				http.Error(w, "cross-site request rejected", http.StatusForbidden)
				return
			}
		}
		h(w, r)
	}
}

func (s *Server) setCookie(w http.ResponseWriter, name, value string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/", HttpOnly: true, Secure: s.secure,
		SameSite: http.SameSiteLaxMode, MaxAge: int(ttl.Seconds()),
	})
}

func (s *Server) clearCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteLaxMode, MaxAge: -1})
}

func (s *Server) authLogin(w http.ResponseWriter, r *http.Request) {
	verifier, challenge, err := spotify.PKCE()
	if err != nil {
		s.fail(w, err)
		return
	}
	buf := make([]byte, 16)
	rand.Read(buf)
	state := base64.RawURLEncoding.EncodeToString(buf)
	s.setCookie(w, oauthCookie, s.App.Secrets.Sign(state+"|"+verifier+"|"+backTo(r, "/"), time.Now().Add(10*time.Minute)), 10*time.Minute)
	http.Redirect(w, r, s.App.Spotify.AuthURL(state, challenge), http.StatusFound)
}

func (s *Server) authCallback(w http.ResponseWriter, r *http.Request) {
	if e := r.URL.Query().Get("error"); e != "" {
		s.render(w, r, "error.html", "Sign-in failed", nil, "Spotify reported: "+e)
		return
	}
	c, err := r.Cookie(oauthCookie)
	if err != nil {
		s.render(w, r, "error.html", "Sign-in failed", nil, "Sign-in session expired, please try again.")
		return
	}
	s.clearCookie(w, oauthCookie)
	v, err := s.App.Secrets.Verify(c.Value, time.Now())
	if err != nil {
		s.render(w, r, "error.html", "Sign-in failed", nil, "Sign-in session invalid, please try again.")
		return
	}
	state, rest, _ := strings.Cut(v, "|")
	verifier, back, _ := strings.Cut(rest, "|")
	if r.URL.Query().Get("state") != state {
		s.render(w, r, "error.html", "Sign-in failed", nil, "State mismatch, please try again.")
		return
	}
	ctx := r.Context()
	tok, err := s.App.Spotify.Exchange(ctx, r.URL.Query().Get("code"), verifier)
	if err != nil {
		s.fail(w, fmt.Errorf("exchanging code: %w", err))
		return
	}
	profile, err := s.App.Spotify.Me(ctx, tok.AccessToken)
	if err != nil {
		s.fail(w, fmt.Errorf("loading profile: %w", err))
		return
	}
	u, err := s.App.ConnectUser(ctx, profile, tok)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.setCookie(w, sessionCookie, s.App.Secrets.Sign(u.ID, time.Now().Add(sessionTTL)), sessionTTL)

	// Import the current history right away so the first page has content.
	pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := s.Collector.PollUser(pctx, u.ID); err != nil {
		s.Log.Warn("initial poll failed", "err", err)
	}
	shs, _ := s.App.Store.ListShows(ctx, u.ID)
	if len(shs) == 0 {
		s.redirectFlash(w, r, "/unassigned", "Connected. Pick the albums that are your shows.")
		return
	}
	if back == "" { // a sign-in that started before an update
		back = "/"
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (s *Server) authLogout(w http.ResponseWriter, r *http.Request) {
	s.clearCookie(w, sessionCookie)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) authDisconnect(w http.ResponseWriter, r *http.Request, u *store.User) {
	if r.FormValue("confirm") != "yes" {
		http.Redirect(w, r, "/settings", http.StatusSeeOther)
		return
	}
	if err := s.App.Store.DeleteUser(r.Context(), u.ID); err != nil {
		s.fail(w, err)
		return
	}
	s.clearCookie(w, sessionCookie)
	s.redirectFlash(w, r, "/", "Disconnected and all data deleted.")
}

// --- pages -----------------------------------------------------------------

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		s.render(w, r, "landing.html", "Spomory", nil, nil)
		return
	}
	ov, err := s.App.Overview(r.Context(), u.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	gaps, _ := s.App.Store.ListGaps(r.Context(), u.ID, 1)
	var recentGap *store.Gap
	if len(gaps) > 0 && time.Since(gaps[0].NoticedAt) < 24*time.Hour {
		recentGap = &gaps[0]
	}
	s.render(w, r, "index.html", "Spomory", u, map[string]any{
		"Shows":  ov,
		"Status": s.Collector.Status(u.ID),
		"Gap":    recentGap,
	})
}

func (s *Server) showPage(w http.ResponseWriter, r *http.Request, u *store.User) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	sh, err := s.App.Store.GetShow(r.Context(), u.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		s.fail(w, err)
		return
	}
	d, err := s.App.ShowDetail(r.Context(), u.ID, sh)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, r, "show.html", sh.Name, u, d)
}

func (s *Server) showCreate(w http.ResponseWriter, r *http.Request, u *store.User) {
	sh := store.Show{
		UserID:       u.ID,
		Name:         strings.TrimSpace(r.FormValue("name")),
		TitlePattern: strings.TrimSpace(r.FormValue("title_pattern")),
		ArtistFilter: strings.TrimSpace(r.FormValue("artist_filter")),
	}
	if sh.Name == "" {
		s.redirectFlash(w, r, backTo(r, "/unassigned"), "A show needs a name.")
		return
	}
	if _, err := shows.Compile(sh); err != nil {
		s.redirectFlash(w, r, backTo(r, "/unassigned"), err.Error())
		return
	}
	id, err := s.App.Store.CreateShow(r.Context(), sh)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.rulesChanged(r.Context(), u.ID); err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, "/shows/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

func (s *Server) showUpdate(w http.ResponseWriter, r *http.Request, u *store.User) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	sh, err := s.App.Store.GetShow(r.Context(), u.ID, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	sh.Name = strings.TrimSpace(r.FormValue("name"))
	sh.TitlePattern = strings.TrimSpace(r.FormValue("title_pattern"))
	sh.ArtistFilter = strings.TrimSpace(r.FormValue("artist_filter"))
	sh.SortOrder, _ = strconv.Atoi(r.FormValue("sort_order"))
	if sh.Name == "" {
		s.redirectFlash(w, r, "/settings", "A show needs a name.")
		return
	}
	if _, err := shows.Compile(sh); err != nil {
		s.redirectFlash(w, r, "/settings", err.Error())
		return
	}
	if err := s.App.Store.UpdateShow(r.Context(), sh); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.rulesChanged(r.Context(), u.ID); err != nil {
		s.fail(w, err)
		return
	}
	s.redirectFlash(w, r, "/settings", "Saved.")
}

// rulesChanged re-derives the episodes and looks for new episodes of the
// (possibly new) shows right away, instead of at the next scheduled discovery.
func (s *Server) rulesChanged(ctx context.Context, userID string) error {
	if err := s.App.RebuildEpisodes(ctx, userID); err != nil {
		return err
	}
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if access, err := s.App.AccessToken(dctx, userID); err == nil {
		s.Collector.Discover(dctx, userID, access)
	}
	return nil
}

func (s *Server) showDelete(w http.ResponseWriter, r *http.Request, u *store.User) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.App.Store.DeleteShow(r.Context(), u.ID, id); err != nil {
		s.fail(w, err)
		return
	}
	s.redirectFlash(w, r, "/settings", "Show removed. Its listening history is kept.")
}

func (s *Server) episodeDone(w http.ResponseWriter, r *http.Request, u *store.User) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	done := r.FormValue("done") == "1"
	if err := s.App.Store.SetManualDone(r.Context(), u.ID, id, r.PathValue("album"), done); err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, backTo(r, "/shows/"+strconv.FormatInt(id, 10)), http.StatusSeeOther)
}

func (s *Server) unassigned(w http.ResponseWriter, r *http.Request, u *store.User) {
	albums, err := s.App.Store.ListPlayedAlbums(r.Context(), u.ID, true)
	if err != nil {
		s.fail(w, err)
		return
	}
	// Albums that look like episodes first: many tracks and a number in the name.
	var likely, other []store.PlayedAlbum
	for _, a := range albums {
		if a.TotalTracks >= 15 && shows.SuggestPattern(a.Name) != "" {
			likely = append(likely, a)
		} else {
			other = append(other, a)
		}
	}
	s.render(w, r, "unassigned.html", "Unassigned albums", u, map[string]any{"Likely": likely, "Other": other})
}

type showSetting struct {
	Show    store.Show
	Matches int
	Error   string
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request, u *store.User) {
	ctx := r.Context()
	shs, err := s.App.Store.ListShows(ctx, u.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	albums, err := s.App.Store.ListPlayedAlbums(ctx, u.ID, false)
	if err != nil {
		s.fail(w, err)
		return
	}
	var rows []showSetting
	for _, sh := range shs {
		row := showSetting{Show: sh}
		rule, err := shows.Compile(sh)
		if err != nil {
			row.Error = err.Error()
		} else {
			for _, a := range albums {
				if _, _, ok := rule.Match(a.Album); ok {
					row.Matches++
				}
			}
		}
		rows = append(rows, row)
	}
	plays, _ := s.App.Store.CountPlays(ctx, u.ID)
	gaps, _ := s.App.Store.ListGaps(ctx, u.ID, 10)
	s.render(w, r, "settings.html", "Settings", u, map[string]any{
		"Shows":             rows,
		"Status":            s.Collector.Status(u.ID),
		"Plays":             plays,
		"Albums":            len(albums),
		"Gaps":              gaps,
		"Interval":          s.Collector.Interval,
		"ActiveInterval":    s.Collector.ActiveInterval(),
		"DiscoveryInterval": collector.DiscoveryInterval,
		"Redirect":          s.BaseURL + "/auth/callback",
	})
}

func (s *Server) pollNow(w http.ResponseWriter, r *http.Request, u *store.User) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := s.Collector.PollUser(ctx, u.ID); err != nil {
		s.redirectFlash(w, r, backTo(r, "/settings"), "Poll failed: "+err.Error())
		return
	}
	st := s.Collector.Status(u.ID)
	s.redirectFlash(w, r, backTo(r, "/settings"), fmt.Sprintf("Polled Spotify: %d new plays.", st.NewPlays))
}

func (s *Server) discoverNow(w http.ResponseWriter, r *http.Request, u *store.User) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	access, err := s.App.AccessToken(ctx, u.ID)
	if err != nil {
		s.redirectFlash(w, r, backTo(r, "/settings"), "Spotify sign-in failed: "+err.Error())
		return
	}
	s.Collector.Discover(ctx, u.ID, access)
	st := s.Collector.Status(u.ID)
	if st.LastDiscoveryError != "" {
		s.redirectFlash(w, r, backTo(r, "/settings"), "Looking for new episodes failed: "+st.LastDiscoveryError)
		return
	}
	s.redirectFlash(w, r, backTo(r, "/settings"), fmt.Sprintf("Looked for new episodes: %d found.", st.NewEpisodes))
}

// play starts the album at the given track on the active device. Without an
// active device it answers 409 with the list of devices to choose from.
func (s *Server) play(w http.ResponseWriter, r *http.Request, u *store.User) {
	var req struct {
		TrackID  string `json:"track_id"`
		DeviceID string `json:"device_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "bad request"})
		return
	}
	albumID := r.PathValue("album")
	ctx := r.Context()
	access, err := s.App.AccessToken(ctx, u.ID)
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	trackURI := ""
	if req.TrackID != "" {
		trackURI = "spotify:track:" + req.TrackID
	}
	err = s.App.Spotify.Play(ctx, access, req.DeviceID, "spotify:album:"+albumID, trackURI)
	if err == nil {
		writeJSON(w, 200, map[string]string{"status": "playing"})
		return
	}
	var ae *spotify.APIError
	if errors.As(err, &ae) && ae.Status == 404 {
		devs, derr := s.App.Spotify.Devices(ctx, access)
		if derr != nil {
			writeJSON(w, 502, map[string]string{"error": derr.Error()})
			return
		}
		writeJSON(w, 409, map[string]any{"error": "no active device", "devices": devs})
		return
	}
	if errors.As(err, &ae) && ae.Status == 403 {
		writeJSON(w, 403, map[string]string{"error": "Spotify refused: " + ae.Message + " (Play now needs Spotify Premium)"})
		return
	}
	writeJSON(w, 502, map[string]string{"error": err.Error()})
}

func (s *Server) apiOverview(w http.ResponseWriter, r *http.Request, u *store.User) {
	ov, err := s.App.Overview(r.Context(), u.ID)
	if err != nil {
		s.Log.Error("request failed", "err", err)
		writeJSON(w, 500, map[string]string{"error": "internal error"})
		return
	}
	type ep struct {
		Album        string    `json:"album_id"`
		Episode      int       `json:"episode"`
		Part         string    `json:"part,omitempty"`
		Title        string    `json:"title"`
		Track        int       `json:"track"`
		Disc         int       `json:"disc"`
		TotalTracks  int       `json:"total_tracks"`
		TrackName    string    `json:"track_name"`
		TrackArtists string    `json:"track_artists"`
		LastHeard    time.Time `json:"last_heard"`
		Done         bool      `json:"done"`
		ReleaseDate  string    `json:"release_date"`
		ResumeURL    string    `json:"resume_url"`
	}
	type unheard struct {
		Album       string `json:"album_id"`
		Episode     int    `json:"episode"`
		Part        string `json:"part,omitempty"`
		Title       string `json:"title"`
		TotalTracks int    `json:"total_tracks"`
		ReleaseDate string `json:"release_date"`
		URL         string `json:"url"`
	}
	type show struct {
		ID         int64     `json:"id"`
		Name       string    `json:"name"`
		Current    *ep       `json:"current"`
		Unheard    []unheard `json:"unheard"`
		Done       int       `json:"done"`
		InProgress int       `json:"in_progress"`
	}
	out := make([]show, 0, len(ov))
	for _, sm := range ov {
		sh := show{ID: sm.Show.ID, Name: sm.Show.Name, Done: sm.Done, InProgress: sm.InProgress, Unheard: []unheard{}}
		if c := sm.Current; c != nil {
			sh.Current = &ep{Album: c.AlbumID, Episode: c.EpisodeNumber, Part: c.Part, Title: c.AlbumName, Track: c.LastTrack, Disc: c.LastDisc,
				TotalTracks: c.TotalTracks, TrackName: c.LastTrackName, TrackArtists: c.LastArtists, LastHeard: c.LastPlayedAt, Done: c.Done(),
				ReleaseDate: c.ReleaseDate, ResumeURL: spotify.AlbumURL(c.AlbumID, c.LastTrackID)}
		}
		for _, u := range sm.Unheard {
			sh.Unheard = append(sh.Unheard, unheard{Album: u.AlbumID, Episode: u.EpisodeNumber, Part: u.Part, Title: u.AlbumName,
				TotalTracks: u.TotalTracks, ReleaseDate: u.ReleaseDate, URL: spotify.AlbumURL(u.AlbumID, "")})
		}
		out = append(out, sh)
	}
	writeJSON(w, 200, map[string]any{"shows": out})
}

func (s *Server) manifest(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/manifest+json")
	json.NewEncoder(w).Encode(map[string]any{
		"name": "Spomory", "short_name": "Spomory", "start_url": "/", "display": "standalone",
		"background_color": "#0d1017", "theme_color": "#0d1017",
		"icons": []map[string]string{{"src": "/static/icon.svg", "sizes": "any", "type": "image/svg+xml"}},
	})
}

// --- helpers ---------------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// fail answers an unexpected error. The details go to the log only: they
// can name files, SQL or upstream internals that the browser has no use for.
func (s *Server) fail(w http.ResponseWriter, err error) {
	s.Log.Error("request failed", "err", err)
	http.Error(w, "Something went wrong. The server log has the details.", http.StatusInternalServerError)
}

// redirectFlash redirects to a local path and hands the next page a message
// through a short-lived cookie. A query parameter would let anyone craft a
// link that shows their own text inside Spomory's pages.
func (s *Server) redirectFlash(w http.ResponseWriter, r *http.Request, to, msg string) {
	s.setCookie(w, flashCookie, base64.RawURLEncoding.EncodeToString([]byte(msg)), time.Minute)
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// takeFlash returns the pending flash message, if any, and clears it.
func (s *Server) takeFlash(w http.ResponseWriter, r *http.Request) string {
	c, err := r.Cookie(flashCookie)
	if err != nil {
		return ""
	}
	s.clearCookie(w, flashCookie)
	msg, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return ""
	}
	return string(msg)
}

// backTo returns the form's "back" field if it is a path on this site, else
// def. Anything with a scheme, a host, a backslash (which browsers read as a
// slash, so "/\evil.example" means "//evil.example") or a control character
// is refused.
func backTo(r *http.Request, def string) string {
	b := r.FormValue("back")
	if !strings.HasPrefix(b, "/") || strings.HasPrefix(b, "//") || strings.ContainsAny(b, "\\\r\n") {
		return def
	}
	u, err := url.Parse(b)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return def
	}
	return b
}

// Package spotify is a minimal client for the parts of the Spotify Web API
// and Accounts service that Spomory uses.
package spotify

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Scopes needed by Spomory.
var Scopes = []string{
	"user-read-recently-played",
	"user-read-playback-state",
	"user-modify-playback-state",
	"user-library-read",
	"user-library-modify",
}

// Client talks to Spotify. The zero value is not usable; use New.
type Client struct {
	ClientID     string
	ClientSecret string
	RedirectURL  string
	// AccountsURL and APIURL can be overridden for tests.
	AccountsURL string
	APIURL      string
	HTTP        *http.Client
}

// New returns a client with production endpoints.
func New(clientID, clientSecret, redirectURL string) *Client {
	return &Client{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		RedirectURL:  redirectURL,
		AccountsURL:  "https://accounts.spotify.com",
		APIURL:       "https://api.spotify.com/v1",
		HTTP:         &http.Client{Timeout: 20 * time.Second},
	}
}

// Token is an OAuth token pair.
type Token struct {
	AccessToken  string
	RefreshToken string
	Expiry       time.Time
}

// APIError is a non-2xx answer from Spotify.
type APIError struct {
	Status     int
	Reason     string // e.g. NO_ACTIVE_DEVICE, QUOTA_EXCEEDED
	Message    string
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	s := fmt.Sprintf("spotify: HTTP %d", e.Status)
	if e.Reason != "" {
		s += " " + e.Reason
	}
	if e.Message != "" {
		s += ": " + e.Message
	}
	return s
}

// IsStatus reports whether err is an APIError with the given status.
func IsStatus(err error, status int) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == status
}

// PKCE returns a fresh code verifier and its S256 challenge.
func PKCE() (verifier, challenge string, err error) {
	buf := make([]byte, 48)
	if _, err := rand.Read(buf); err != nil {
		return "", "", err
	}
	verifier = base64.RawURLEncoding.EncodeToString(buf)
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:]), nil
}

// AuthURL builds the authorization redirect.
func (c *Client) AuthURL(state, challenge string) string {
	q := url.Values{
		"client_id":             {c.ClientID},
		"response_type":         {"code"},
		"redirect_uri":          {c.RedirectURL},
		"scope":                 {strings.Join(Scopes, " ")},
		"state":                 {state},
		"code_challenge_method": {"S256"},
		"code_challenge":        {challenge},
	}
	return c.AccountsURL + "/authorize?" + q.Encode()
}

// Exchange swaps an authorization code for tokens.
func (c *Client) Exchange(ctx context.Context, code, verifier string) (Token, error) {
	return c.tokenRequest(ctx, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {c.RedirectURL},
		"code_verifier": {verifier},
	}, "")
}

// Refresh obtains a new access token. Spotify rotates refresh tokens for
// PKCE clients; if the response carries none, the old one is kept.
func (c *Client) Refresh(ctx context.Context, refreshToken string) (Token, error) {
	return c.tokenRequest(ctx, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	}, refreshToken)
}

func (c *Client) tokenRequest(ctx context.Context, form url.Values, oldRefresh string) (Token, error) {
	if c.ClientSecret == "" {
		form.Set("client_id", c.ClientID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.AccountsURL+"/api/token", strings.NewReader(form.Encode()))
	if err != nil {
		return Token{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if c.ClientSecret != "" {
		req.SetBasicAuth(c.ClientID, c.ClientSecret)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return Token{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
			Desc  string `json:"error_description"`
		}
		_ = json.Unmarshal(body, &e)
		return Token{}, &APIError{Status: resp.StatusCode, Reason: e.Error, Message: e.Desc}
	}
	var tr struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tr); err != nil {
		return Token{}, fmt.Errorf("spotify: decoding token response: %w", err)
	}
	t := Token{
		AccessToken:  tr.AccessToken,
		RefreshToken: tr.RefreshToken,
		Expiry:       time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second),
	}
	if t.RefreshToken == "" {
		t.RefreshToken = oldRefresh
	}
	if t.AccessToken == "" {
		return Token{}, errors.New("spotify: token response without access_token")
	}
	return t, nil
}

// --- API types -------------------------------------------------------------

// User is the current user's profile.
type User struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Product     string `json:"product"`
}

// Image is an album cover.
type Image struct {
	URL    string `json:"url"`
	Height int    `json:"height"`
	Width  int    `json:"width"`
}

// Artist is a simplified artist.
type Artist struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Album is a (simplified or full) album object.
type Album struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	AlbumType    string            `json:"album_type"` // album, single or compilation
	URI          string            `json:"uri"`
	Artists      []Artist          `json:"artists"`
	Images       []Image           `json:"images"`
	TotalTracks  int               `json:"total_tracks"`
	ReleaseDate  string            `json:"release_date"`
	ExternalURLs map[string]string `json:"external_urls"`
}

// ArtistNames joins the artist names.
func (a Album) ArtistNames() string { return artistNames(a.Artists) }

// ArtistIDs joins the artist ids with commas.
func (a Album) ArtistIDs() string {
	ids := make([]string, 0, len(a.Artists))
	for _, ar := range a.Artists {
		if ar.ID != "" {
			ids = append(ids, ar.ID)
		}
	}
	return strings.Join(ids, ",")
}

// Cover returns the URL of the smallest image that is at least 300px wide,
// or the first image if none is.
func (a Album) Cover() string {
	if len(a.Images) == 0 {
		return ""
	}
	best := a.Images[0]
	for _, im := range a.Images {
		if im.Width >= 300 && (best.Width < 300 || im.Width < best.Width) {
			best = im
		}
	}
	return best.URL
}

// Track is a track object.
type Track struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	URI         string   `json:"uri"`
	DurationMS  int      `json:"duration_ms"`
	DiscNumber  int      `json:"disc_number"`
	TrackNumber int      `json:"track_number"`
	Artists     []Artist `json:"artists"`
	Album       Album    `json:"album"`
}

// ArtistNames joins the artist names.
func (t Track) ArtistNames() string { return artistNames(t.Artists) }

func artistNames(as []Artist) string {
	names := make([]string, 0, len(as))
	for _, a := range as {
		names = append(names, a.Name)
	}
	return strings.Join(names, ", ")
}

// Context is what a track was played from.
type Context struct {
	Type string `json:"type"`
	URI  string `json:"uri"`
}

// PlayHistoryItem is one entry of the recently-played list.
type PlayHistoryItem struct {
	Track    Track     `json:"track"`
	PlayedAt time.Time `json:"played_at"`
	Context  *Context  `json:"context"`
}

// RecentlyPlayed is the recently-played response.
type RecentlyPlayed struct {
	Items       []PlayHistoryItem
	CursorAfter int64 // ms timestamp usable as `after`, 0 if absent
}

// Device is a Spotify Connect device.
type Device struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	IsActive bool   `json:"is_active"`
}

// --- API calls -------------------------------------------------------------

// Me returns the current user's profile.
func (c *Client) Me(ctx context.Context, access string) (User, error) {
	var u User
	err := c.get(ctx, access, "/me", nil, &u)
	return u, err
}

// RecentlyPlayed fetches up to 50 history items played after the given
// ms timestamp (0 = no filter).
func (c *Client) RecentlyPlayed(ctx context.Context, access string, after int64) (RecentlyPlayed, error) {
	q := url.Values{"limit": {"50"}}
	if after > 0 {
		q.Set("after", strconv.FormatInt(after, 10))
	}
	var raw struct {
		Items   []PlayHistoryItem `json:"items"`
		Cursors *struct {
			After string `json:"after"`
		} `json:"cursors"`
	}
	if err := c.get(ctx, access, "/me/player/recently-played", q, &raw); err != nil {
		return RecentlyPlayed{}, err
	}
	out := RecentlyPlayed{Items: raw.Items}
	if raw.Cursors != nil && raw.Cursors.After != "" {
		out.CursorAfter, _ = strconv.ParseInt(raw.Cursors.After, 10, 64)
	}
	return out, nil
}

// Album fetches one album.
func (c *Client) Album(ctx context.Context, access, id string) (Album, error) {
	var a Album
	err := c.get(ctx, access, "/albums/"+url.PathEscape(id), nil, &a)
	return a, err
}

// ArtistAlbumsPageSize is the largest page the artist-albums endpoint allows.
const ArtistAlbumsPageSize = 10

// ArtistAlbums returns one page of an artist's albums and compilations
// (singles and appearances excluded) plus the total count. Spotify returns
// newest releases first.
func (c *Client) ArtistAlbums(ctx context.Context, access, artistID string, offset int) ([]Album, int, error) {
	q := url.Values{
		"include_groups": {"album,compilation"},
		"limit":          {strconv.Itoa(ArtistAlbumsPageSize)},
		"offset":         {strconv.Itoa(offset)},
	}
	var out struct {
		Items []Album `json:"items"`
		Total int     `json:"total"`
	}
	err := c.get(ctx, access, "/artists/"+url.PathEscape(artistID)+"/albums", q, &out)
	return out.Items, out.Total, err
}

// AlbumTracks returns all tracks of an album, 50 per request. The tracks come
// without their album.
func (c *Client) AlbumTracks(ctx context.Context, access, albumID string) ([]Track, error) {
	var all []Track
	for {
		q := url.Values{"limit": {"50"}, "offset": {strconv.Itoa(len(all))}}
		var out struct {
			Items []Track `json:"items"`
			Total int     `json:"total"`
		}
		if err := c.get(ctx, access, "/albums/"+url.PathEscape(albumID)+"/tracks", q, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Items...)
		if len(out.Items) == 0 || len(all) >= out.Total {
			return all, nil
		}
	}
}

// SearchTracks returns one page of up to 10 tracks (Spotify's maximum) that
// match a query.
func (c *Client) SearchTracks(ctx context.Context, access, query string, offset int) ([]Track, error) {
	q := url.Values{"q": {query}, "type": {"track"}, "limit": {"10"}, "offset": {strconv.Itoa(offset)}}
	var out struct {
		Tracks struct {
			Items []Track `json:"items"`
		} `json:"tracks"`
	}
	err := c.get(ctx, access, "/search", q, &out)
	return out.Tracks.Items, err
}

// SaveTrack adds a track to the user's Liked Songs.
func (c *Client) SaveTrack(ctx context.Context, access, trackID string) error {
	return c.do(ctx, access, http.MethodPut, "/me/library", url.Values{"uris": {"spotify:track:" + trackID}}, nil, nil)
}

// LikedSongsPageSize is the largest page of Liked Songs that Spotify allows.
const LikedSongsPageSize = 50

// LikedSongs returns one page of the user's Liked Songs plus the total count.
// Spotify returns the ones added last first, in practice.
func (c *Client) LikedSongs(ctx context.Context, access string, offset int) ([]Track, int, error) {
	q := url.Values{"limit": {strconv.Itoa(LikedSongsPageSize)}, "offset": {strconv.Itoa(offset)}}
	var out struct {
		Items []struct {
			Track Track `json:"track"`
		} `json:"items"`
		Total int `json:"total"`
	}
	err := c.get(ctx, access, "/me/tracks", q, &out)
	tracks := make([]Track, 0, len(out.Items))
	for _, it := range out.Items {
		tracks = append(tracks, it.Track)
	}
	return tracks, out.Total, err
}

// SavedTracks reports for each track whether it is in the user's Liked Songs.
func (c *Client) SavedTracks(ctx context.Context, access string, trackIDs []string) ([]bool, error) {
	uris := make([]string, len(trackIDs))
	for i, id := range trackIDs {
		uris[i] = "spotify:track:" + id
	}
	var out []bool
	if err := c.get(ctx, access, "/me/library/contains", url.Values{"uris": {strings.Join(uris, ",")}}, &out); err != nil {
		return nil, err
	}
	if len(out) != len(trackIDs) {
		return nil, fmt.Errorf("spotify: asked for %d saved tracks, got %d", len(trackIDs), len(out))
	}
	return out, nil
}

// MissingScope reports whether Spotify refused a call because the user has
// not granted a permission that Spomory asks for only since a later version.
func MissingScope(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusForbidden && strings.Contains(strings.ToLower(ae.Message), "scope")
}

// Devices lists the user's available devices.
func (c *Client) Devices(ctx context.Context, access string) ([]Device, error) {
	var out struct {
		Devices []Device `json:"devices"`
	}
	err := c.get(ctx, access, "/me/player/devices", nil, &out)
	return out.Devices, err
}

// Play starts the given context at the given track on the device (empty =
// active device). Spotify answers 404 NO_ACTIVE_DEVICE if none is active.
func (c *Client) Play(ctx context.Context, access, deviceID, contextURI, trackURI string) error {
	body := map[string]any{"context_uri": contextURI}
	if trackURI != "" {
		body["offset"] = map[string]string{"uri": trackURI}
	}
	q := url.Values{}
	if deviceID != "" {
		q.Set("device_id", deviceID)
	}
	return c.do(ctx, access, http.MethodPut, "/me/player/play", q, body, nil)
}

func (c *Client) get(ctx context.Context, access, path string, q url.Values, out any) error {
	return c.do(ctx, access, http.MethodGet, path, q, nil, out)
}

func (c *Client) do(ctx context.Context, access, method, path string, q url.Values, body, out any) error {
	u := c.APIURL + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+access)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode/100 != 2 {
		ae := &APIError{Status: resp.StatusCode}
		var e struct {
			Error struct {
				Message string `json:"message"`
				Reason  string `json:"reason"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil {
			ae.Message, ae.Reason = e.Error.Message, e.Error.Reason
		}
		if ra := resp.Header.Get("Retry-After"); ra != "" {
			if secs, err := strconv.Atoi(ra); err == nil {
				ae.RetryAfter = time.Duration(secs) * time.Second
			}
		}
		return ae
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("spotify: decoding %s: %w", path, err)
		}
	}
	return nil
}

// AlbumURL returns an open.spotify.com link that opens the album with the
// given track highlighted, so that one tap continues the album from there.
// Do not link to /track/ instead: the Spotify app starts playing such links.
func AlbumURL(albumID, trackID string) string {
	u := "https://open.spotify.com/album/" + url.PathEscape(albumID)
	if trackID != "" {
		u += "?highlight=" + url.QueryEscape("spotify:track:"+trackID)
	}
	return u
}

// SearchURL returns an open.spotify.com link that searches for the text.
func SearchURL(text string) string {
	return "https://open.spotify.com/search/" + url.PathEscape(text)
}

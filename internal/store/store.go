// Package store persists Spomory's data in SQLite.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

// Store wraps the database.
type Store struct {
	db *sql.DB
}

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

// Open opens (and migrates) the database file at path. Use ":memory:" for tests.
func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	if path == ":memory:" {
		dsn = "file::memory:?_pragma=foreign_keys(1)"
	} else {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, err
		}
		dsn += "&_pragma=journal_mode(WAL)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One connection: SQLite serialises writers anyway and this keeps the
	// in-memory database shared between calls.
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Ping runs a trivial query to check that the database answers. It backs
// the health check, so it must stay cheap.
func (s *Store) Ping(ctx context.Context) error {
	var one int
	if err := s.db.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
		return fmt.Errorf("pinging database: %w", err)
	}
	return nil
}

// Integer ids are AUTOINCREMENT so that a deleted row's id is never handed
// out again; without it SQLite reuses the largest freed rowid.
const schema = `
CREATE TABLE IF NOT EXISTS users (
  id                TEXT    PRIMARY KEY,
  spotify_user_id   TEXT    NOT NULL UNIQUE,
  display_name      TEXT    NOT NULL DEFAULT '',
  refresh_token_enc TEXT    NOT NULL,
  access_token_enc  TEXT    NOT NULL,
  access_expires_at INTEGER NOT NULL,
  history_cursor    INTEGER NOT NULL DEFAULT 0,
  created_at        INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS plays (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id      TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  played_at    INTEGER NOT NULL,
  track_id     TEXT    NOT NULL,
  track_name   TEXT    NOT NULL,
  artists      TEXT    NOT NULL,
  album_id     TEXT    NOT NULL,
  disc_number  INTEGER NOT NULL,
  track_number INTEGER NOT NULL,
  duration_ms  INTEGER NOT NULL,
  context_uri  TEXT    NOT NULL DEFAULT '',
  UNIQUE(user_id, played_at, track_id)
);
CREATE INDEX IF NOT EXISTS plays_user_album ON plays(user_id, album_id, played_at);
CREATE TABLE IF NOT EXISTS albums (
  id           TEXT    PRIMARY KEY,
  name         TEXT    NOT NULL,
  artists      TEXT    NOT NULL,
  total_tracks INTEGER NOT NULL,
  release_date TEXT    NOT NULL DEFAULT '',
  image_url    TEXT    NOT NULL DEFAULT '',
  spotify_url  TEXT    NOT NULL DEFAULT '',
  fetched_at   INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS shows (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id       TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name          TEXT    NOT NULL,
  title_pattern TEXT    NOT NULL,
  artist_filter TEXT    NOT NULL DEFAULT '',
  sort_order    INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS episodes (
  show_id        INTEGER NOT NULL REFERENCES shows(id) ON DELETE CASCADE,
  album_id       TEXT    NOT NULL REFERENCES albums(id),
  user_id        TEXT    NOT NULL,
  episode_number INTEGER NOT NULL,
  part           TEXT    NOT NULL DEFAULT '',
  manual_done    INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (show_id, album_id)
);
CREATE TABLE IF NOT EXISTS gaps (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id    TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  from_ts    INTEGER NOT NULL,
  to_ts      INTEGER NOT NULL,
  noticed_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS unassigned (
  user_id  TEXT    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  album_id TEXT    NOT NULL,
  since    INTEGER NOT NULL,
  PRIMARY KEY (user_id, album_id)
);
`

func (s *Store) migrate() error {
	if _, err := s.db.Exec(schema); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("albums", "artist_ids", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("plays", "attributed", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	// Early versions kept Spotify's full JSON of every play; only the fields
	// needed for resuming are stored now.
	return s.dropColumnIfPresent("plays", "raw_json")
}

func (s *Store) dropColumnIfPresent(table, column string) error {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	_, err := s.db.Exec(`ALTER TABLE ` + table + ` DROP COLUMN ` + column)
	return err
}

func (s *Store) addColumnIfMissing(table, column, def string) error {
	rows, err := s.db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = s.db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + def)
	return err
}

// --- users -----------------------------------------------------------------

// User is a connected Spotify account. Tokens are stored encrypted. The id
// is a random UUID: SQLite would reuse the integer rowid of a deleted user,
// and a session cookie that survived its account must never name the next.
type User struct {
	ID              string
	SpotifyUserID   string
	DisplayName     string
	RefreshTokenEnc string
	AccessTokenEnc  string
	AccessExpiresAt time.Time
	HistoryCursor   int64 // ms timestamp of newest stored play, 0 = none
	CreatedAt       time.Time
}

// UpsertUser creates or updates the user identified by spotifyUserID and
// returns the stored row.
func (s *Store) UpsertUser(ctx context.Context, spotifyUserID, displayName, refreshEnc, accessEnc string, expires time.Time) (User, error) {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO users (id, spotify_user_id, display_name, refresh_token_enc, access_token_enc, access_expires_at, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(spotify_user_id) DO UPDATE SET
  display_name = excluded.display_name,
  refresh_token_enc = excluded.refresh_token_enc,
  access_token_enc = excluded.access_token_enc,
  access_expires_at = excluded.access_expires_at`,
		uuid.NewString(), spotifyUserID, displayName, refreshEnc, accessEnc, expires.UnixMilli(), time.Now().UnixMilli())
	if err != nil {
		return User{}, err
	}
	return s.userWhere(ctx, "spotify_user_id = ?", spotifyUserID)
}

// GetUser returns a user by id.
func (s *Store) GetUser(ctx context.Context, id string) (User, error) {
	return s.userWhere(ctx, "id = ?", id)
}

// ListUsers returns all users.
func (s *Store) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userCols+` FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

const userCols = `id, spotify_user_id, display_name, refresh_token_enc, access_token_enc, access_expires_at, history_cursor, created_at`

type scanner interface{ Scan(dest ...any) error }

func scanUser(r scanner) (User, error) {
	var u User
	var exp, created int64
	err := r.Scan(&u.ID, &u.SpotifyUserID, &u.DisplayName, &u.RefreshTokenEnc, &u.AccessTokenEnc, &exp, &u.HistoryCursor, &created)
	u.AccessExpiresAt = time.UnixMilli(exp)
	u.CreatedAt = time.UnixMilli(created)
	return u, err
}

func (s *Store) userWhere(ctx context.Context, where string, arg any) (User, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE `+where, arg))
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

// UpdateTokens stores freshly refreshed tokens.
func (s *Store) UpdateTokens(ctx context.Context, userID string, refreshEnc, accessEnc string, expires time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET refresh_token_enc = ?, access_token_enc = ?, access_expires_at = ? WHERE id = ?`,
		refreshEnc, accessEnc, expires.UnixMilli(), userID)
	return err
}

// UpdateCursor stores the recently-played `after` cursor.
func (s *Store) UpdateCursor(ctx context.Context, userID string, cursor int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET history_cursor = ? WHERE id = ?`, cursor, userID)
	return err
}

// DeleteUser removes a user and everything that belongs to them.
func (s *Store) DeleteUser(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, userID)
	return err
}

// --- plays -----------------------------------------------------------------

// Play is one recently-played entry.
type Play struct {
	ID          int64 // set by the store
	UserID      string
	PlayedAt    time.Time
	TrackID     string
	TrackName   string
	Artists     string
	AlbumID     string
	DiscNumber  int
	TrackNumber int
	DurationMS  int
	ContextURI  string
}

// InsertPlays stores plays, ignoring ones already known. It returns the
// number of new rows.
func (s *Store) InsertPlays(ctx context.Context, plays []Play) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `
INSERT OR IGNORE INTO plays (user_id, played_at, track_id, track_name, artists, album_id, disc_number, track_number, duration_ms, context_uri)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	n := 0
	for _, p := range plays {
		res, err := stmt.ExecContext(ctx, p.UserID, p.PlayedAt.UnixMilli(), p.TrackID, p.TrackName, p.Artists, p.AlbumID,
			p.DiscNumber, p.TrackNumber, p.DurationMS, p.ContextURI)
		if err != nil {
			return 0, err
		}
		if a, _ := res.RowsAffected(); a > 0 {
			n++
		}
	}
	return n, tx.Commit()
}

const albumURIPrefix = "spotify:album:"

// ContextAlbumID returns the id of the album the track was played from, or ""
// if it was played from something else or that is unknown.
func (p Play) ContextAlbumID() string {
	id, ok := strings.CutPrefix(p.ContextURI, albumURIPrefix)
	if !ok {
		return ""
	}
	return id
}

// ListMisattributedPlays returns the user's plays that were started from
// another album than they are stored for, unless AttributePlay has dealt with
// them already.
func (s *Store) ListMisattributedPlays(ctx context.Context, userID string) ([]Play, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, user_id, played_at, track_id, track_name, artists, album_id, disc_number, track_number, duration_ms, context_uri
FROM plays WHERE user_id = ? AND attributed = 0 AND context_uri LIKE ? || '_%' AND context_uri <> ? || album_id
ORDER BY played_at`, userID, albumURIPrefix, albumURIPrefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Play
	for rows.Next() {
		var p Play
		var at int64
		if err := rows.Scan(&p.ID, &p.UserID, &at, &p.TrackID, &p.TrackName, &p.Artists, &p.AlbumID,
			&p.DiscNumber, &p.TrackNumber, &p.DurationMS, &p.ContextURI); err != nil {
			return nil, err
		}
		p.PlayedAt = time.UnixMilli(at)
		out = append(out, p)
	}
	return out, rows.Err()
}

// AttributePlay stores the track and album that a play was found to belong to,
// which may be the ones it had, and keeps it from being looked at again. If
// the same play exists with that track already, it is replaced.
func (s *Store) AttributePlay(ctx context.Context, p Play) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE OR REPLACE plays SET track_id = ?, track_name = ?, artists = ?, album_id = ?, disc_number = ?, track_number = ?,
  duration_ms = ?, attributed = 1 WHERE id = ?`,
		p.TrackID, p.TrackName, p.Artists, p.AlbumID, p.DiscNumber, p.TrackNumber, p.DurationMS, p.ID)
	return err
}

// CountPlays returns the number of stored plays for a user.
func (s *Store) CountPlays(ctx context.Context, userID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM plays WHERE user_id = ?`, userID).Scan(&n)
	return n, err
}

// LastPlay returns when the user's newest stored play happened and whether it
// was of an episode of one of their shows. The time is zero if there is none.
func (s *Store) LastPlay(ctx context.Context, userID string) (at time.Time, ofShow bool, err error) {
	var ms int64
	err = s.db.QueryRowContext(ctx, `
SELECT p.played_at, EXISTS (SELECT 1 FROM episodes e WHERE e.user_id = p.user_id AND e.album_id = p.album_id)
FROM plays p WHERE p.user_id = ? ORDER BY p.played_at DESC LIMIT 1`, userID).Scan(&ms, &ofShow)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return time.UnixMilli(ms), ofShow, nil
}

// --- albums ----------------------------------------------------------------

// Album is cached album metadata.
type Album struct {
	ID          string
	Name        string
	Artists     string
	ArtistIDs   string // comma-separated Spotify artist ids
	TotalTracks int
	ReleaseDate string
	ImageURL    string
	SpotifyURL  string
	FetchedAt   time.Time
}

// UpsertAlbum stores album metadata.
func (s *Store) UpsertAlbum(ctx context.Context, a Album) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO albums (id, name, artists, artist_ids, total_tracks, release_date, image_url, spotify_url, fetched_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET name = excluded.name, artists = excluded.artists,
  artist_ids = CASE WHEN excluded.artist_ids = '' THEN albums.artist_ids ELSE excluded.artist_ids END,
  total_tracks = excluded.total_tracks, release_date = excluded.release_date, image_url = excluded.image_url,
  spotify_url = excluded.spotify_url, fetched_at = excluded.fetched_at`,
		a.ID, a.Name, a.Artists, a.ArtistIDs, a.TotalTracks, a.ReleaseDate, a.ImageURL, a.SpotifyURL, time.Now().UnixMilli())
	return err
}

// MissingAlbums returns album ids referenced by plays but absent from albums.
func (s *Store) MissingAlbums(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT p.album_id FROM plays p LEFT JOIN albums a ON a.id = p.album_id WHERE a.id IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ListAlbums returns every cached album.
func (s *Store) ListAlbums(ctx context.Context) ([]Album, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, artists, artist_ids, total_tracks, release_date, image_url, spotify_url, fetched_at FROM albums`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Album
	for rows.Next() {
		var a Album
		var fetched int64
		if err := rows.Scan(&a.ID, &a.Name, &a.Artists, &a.ArtistIDs, &a.TotalTracks, &a.ReleaseDate, &a.ImageURL, &a.SpotifyURL, &fetched); err != nil {
			return nil, err
		}
		a.FetchedAt = time.UnixMilli(fetched)
		out = append(out, a)
	}
	return out, rows.Err()
}

// KnownAlbums reports which of the given ids are cached.
func (s *Store) KnownAlbums(ctx context.Context, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, id := range ids {
		var one int
		err := s.db.QueryRowContext(ctx, `SELECT 1 FROM albums WHERE id = ?`, id).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, nil
}

// ShowArtistIDs returns the Spotify artist ids of the albums matched to a
// show, most frequent first, and the ids of matched albums whose artist ids
// are still unknown.
func (s *Store) ShowArtistIDs(ctx context.Context, userID string, showID int64) (artistIDs []string, albumsWithout []string, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT a.id, a.artist_ids FROM episodes e JOIN albums a ON a.id = e.album_id WHERE e.user_id = ? AND e.show_id = ?`, userID, showID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var albumID, ids string
		if err := rows.Scan(&albumID, &ids); err != nil {
			return nil, nil, err
		}
		if ids == "" {
			albumsWithout = append(albumsWithout, albumID)
			continue
		}
		for _, id := range splitIDs(ids) {
			counts[id]++
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	for id := range counts {
		artistIDs = append(artistIDs, id)
	}
	sort.Slice(artistIDs, func(i, j int) bool {
		if counts[artistIDs[i]] != counts[artistIDs[j]] {
			return counts[artistIDs[i]] > counts[artistIDs[j]]
		}
		return artistIDs[i] < artistIDs[j]
	})
	return artistIDs, albumsWithout, nil
}

func splitIDs(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// PlayedAlbum is an album with the user's play statistics.
type PlayedAlbum struct {
	Album
	PlayCount    int
	LastPlayedAt time.Time
}

// ListPlayedAlbums returns every album the user has played, newest first.
// If unassignedOnly is set, albums already matched to a show are omitted.
func (s *Store) ListPlayedAlbums(ctx context.Context, userID string, unassignedOnly bool) ([]PlayedAlbum, error) {
	q := `
SELECT a.id, a.name, a.artists, a.artist_ids, a.total_tracks, a.release_date, a.image_url, a.spotify_url, a.fetched_at,
       COUNT(p.id), MAX(p.played_at)
FROM plays p JOIN albums a ON a.id = p.album_id
WHERE p.user_id = ?`
	if unassignedOnly {
		q += ` AND a.id NOT IN (SELECT album_id FROM episodes WHERE user_id = ?)`
	}
	q += ` GROUP BY a.id ORDER BY MAX(p.played_at) DESC`
	args := []any{userID}
	if unassignedOnly {
		args = append(args, userID)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PlayedAlbum
	for rows.Next() {
		var a PlayedAlbum
		var fetched, last int64
		if err := rows.Scan(&a.ID, &a.Name, &a.Artists, &a.ArtistIDs, &a.TotalTracks, &a.ReleaseDate, &a.ImageURL, &a.SpotifyURL, &fetched, &a.PlayCount, &last); err != nil {
			return nil, err
		}
		a.FetchedAt = time.UnixMilli(fetched)
		a.LastPlayedAt = time.UnixMilli(last)
		out = append(out, a)
	}
	return out, rows.Err()
}

// --- shows -----------------------------------------------------------------

// Show is a user-defined rule for recognising a radio show's episodes.
type Show struct {
	ID           int64
	UserID       string
	Name         string
	TitlePattern string // regexp with named group (?P<episode>\d+), optional (?P<part>...)
	ArtistFilter string // substring that must appear in the album artists; empty = any
	SortOrder    int
}

// CreateShow inserts a show.
func (s *Store) CreateShow(ctx context.Context, sh Show) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO shows (user_id, name, title_pattern, artist_filter, sort_order) VALUES (?, ?, ?, ?, ?)`,
		sh.UserID, sh.Name, sh.TitlePattern, sh.ArtistFilter, sh.SortOrder)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// UpdateShow updates name, pattern and filter of a show owned by the user.
func (s *Store) UpdateShow(ctx context.Context, sh Show) error {
	res, err := s.db.ExecContext(ctx, `UPDATE shows SET name = ?, title_pattern = ?, artist_filter = ?, sort_order = ? WHERE id = ? AND user_id = ?`,
		sh.Name, sh.TitlePattern, sh.ArtistFilter, sh.SortOrder, sh.ID, sh.UserID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteShow removes a show owned by the user.
func (s *Store) DeleteShow(ctx context.Context, userID string, showID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM shows WHERE id = ? AND user_id = ?`, showID, userID)
	return err
}

// GetShow returns one show owned by the user.
func (s *Store) GetShow(ctx context.Context, userID string, showID int64) (Show, error) {
	var sh Show
	err := s.db.QueryRowContext(ctx, `SELECT id, user_id, name, title_pattern, artist_filter, sort_order FROM shows WHERE id = ? AND user_id = ?`, showID, userID).
		Scan(&sh.ID, &sh.UserID, &sh.Name, &sh.TitlePattern, &sh.ArtistFilter, &sh.SortOrder)
	if errors.Is(err, sql.ErrNoRows) {
		return Show{}, ErrNotFound
	}
	return sh, err
}

// ListShows returns the user's shows in display order.
func (s *Store) ListShows(ctx context.Context, userID string) ([]Show, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, user_id, name, title_pattern, artist_filter, sort_order FROM shows WHERE user_id = ? ORDER BY sort_order, name`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Show
	for rows.Next() {
		var sh Show
		if err := rows.Scan(&sh.ID, &sh.UserID, &sh.Name, &sh.TitlePattern, &sh.ArtistFilter, &sh.SortOrder); err != nil {
			return nil, err
		}
		out = append(out, sh)
	}
	return out, rows.Err()
}

// --- episodes --------------------------------------------------------------

// Episode links an album to a show.
type Episode struct {
	ShowID        int64
	AlbumID       string
	UserID        string
	EpisodeNumber int
	Part          string
	ManualDone    bool
}

// ReplaceEpisodes replaces all episode rows of the user with the given ones,
// preserving the manual_done flag of rows that persist.
func (s *Store) ReplaceEpisodes(ctx context.Context, userID string, eps []Episode) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	done := map[[2]any]bool{}
	rows, err := tx.QueryContext(ctx, `SELECT show_id, album_id FROM episodes WHERE user_id = ? AND manual_done = 1`, userID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var sid int64
		var aid string
		if err := rows.Scan(&sid, &aid); err != nil {
			rows.Close()
			return err
		}
		done[[2]any{sid, aid}] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM episodes WHERE user_id = ?`, userID); err != nil {
		return err
	}
	for _, e := range eps {
		md := e.ManualDone || done[[2]any{e.ShowID, e.AlbumID}]
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO episodes (show_id, album_id, user_id, episode_number, part, manual_done) VALUES (?, ?, ?, ?, ?, ?)`,
			e.ShowID, e.AlbumID, userID, e.EpisodeNumber, e.Part, md); err != nil {
			return fmt.Errorf("inserting episode %s: %w", e.AlbumID, err)
		}
	}
	return tx.Commit()
}

// SetManualDone toggles the manual done flag of an episode.
func (s *Store) SetManualDone(ctx context.Context, userID string, showID int64, albumID string, done bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE episodes SET manual_done = ? WHERE user_id = ? AND show_id = ? AND album_id = ?`, done, userID, showID, albumID)
	return err
}

// EpisodeProgress is the derived listening state of one episode. An episode
// discovered from Spotify but never played has PlayCount 0 and zero Last*
// and FirstPlayedAt fields.
type EpisodeProgress struct {
	ShowID        int64
	AlbumID       string
	EpisodeNumber int
	Part          string
	AlbumName     string
	AlbumArtists  string
	ImageURL      string
	TotalTracks   int
	ReleaseDate   string

	LastTrackID   string
	LastTrackName string
	LastArtists   string
	LastDisc      int
	LastTrack     int
	LastPlayedAt  time.Time
	FirstPlayedAt time.Time
	FurthestDisc  int
	FurthestTrack int
	PlayCount     int
	ManualDone    bool
}

// Unheard reports whether no play of the episode is recorded.
func (e EpisodeProgress) Unheard() bool { return e.PlayCount == 0 }

// Done reports whether the episode counts as finished: marked manually, or
// the last track of a single-disc album has been played.
func (e EpisodeProgress) Done() bool {
	if e.ManualDone {
		return true
	}
	return e.FurthestDisc == 1 && e.TotalTracks > 0 && e.FurthestTrack >= e.TotalTracks
}

// ListEpisodeProgress returns the progress of every episode of a show,
// newest episode first.
func (s *Store) ListEpisodeProgress(ctx context.Context, userID string, showID int64) ([]EpisodeProgress, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT e.show_id, e.album_id, e.episode_number, e.part, e.manual_done,
       a.name, a.artists, a.image_url, a.total_tracks, a.release_date,
       lp.track_id, lp.track_name, lp.artists, lp.disc_number, lp.track_number, lp.played_at,
       f.disc_number, f.track_number, f.n, f.first_played_at
FROM episodes e
JOIN albums a ON a.id = e.album_id
LEFT JOIN plays lp ON lp.id = (SELECT id FROM plays WHERE user_id = e.user_id AND album_id = e.album_id ORDER BY played_at DESC, id DESC LIMIT 1)
LEFT JOIN (SELECT album_id, disc_number, track_number, n, first_played_at FROM (
        SELECT album_id, disc_number, track_number, COUNT(*) OVER (PARTITION BY album_id) AS n,
               MIN(played_at) OVER (PARTITION BY album_id) AS first_played_at,
               ROW_NUMBER() OVER (PARTITION BY album_id ORDER BY disc_number DESC, track_number DESC) AS rn
        FROM plays WHERE user_id = ?) WHERE rn = 1) f ON f.album_id = e.album_id
WHERE e.user_id = ? AND e.show_id = ?
ORDER BY e.episode_number DESC, e.part`, userID, userID, showID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EpisodeProgress
	for rows.Next() {
		var p EpisodeProgress
		var trackID, trackName, artists sql.NullString
		var lastDisc, lastTrack, played, fDisc, fTrack, n, firstPlayed sql.NullInt64
		if err := rows.Scan(&p.ShowID, &p.AlbumID, &p.EpisodeNumber, &p.Part, &p.ManualDone,
			&p.AlbumName, &p.AlbumArtists, &p.ImageURL, &p.TotalTracks, &p.ReleaseDate,
			&trackID, &trackName, &artists, &lastDisc, &lastTrack, &played,
			&fDisc, &fTrack, &n, &firstPlayed); err != nil {
			return nil, err
		}
		if played.Valid { // heard at least once
			p.LastTrackID, p.LastTrackName, p.LastArtists = trackID.String, trackName.String, artists.String
			p.LastDisc, p.LastTrack = int(lastDisc.Int64), int(lastTrack.Int64)
			p.LastPlayedAt = time.UnixMilli(played.Int64)
			p.FirstPlayedAt = time.UnixMilli(firstPlayed.Int64)
			p.FurthestDisc, p.FurthestTrack, p.PlayCount = int(fDisc.Int64), int(fTrack.Int64), int(n.Int64)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// --- retention -------------------------------------------------------------

// albumGrace protects albums that were just cached but not yet matched to a
// show, e.g. by a discovery that is still running.
const albumGrace = 24 * time.Hour

// Cleanup deletes plays older than keep whose album has matched no show of
// the user for at least keep, and albums that no play or episode refers to.
// The time without a show is tracked per album in the unassigned table, so
// that a mistake in a show rule does not delete an old history at once.
func (s *Store) Cleanup(ctx context.Context, now time.Time, keep time.Duration) (plays, albums int64, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	exec := func(q string, args ...any) (int64, error) {
		res, err := tx.ExecContext(ctx, q, args...)
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	}
	cutoff := now.Add(-keep).UnixMilli()
	if _, err := exec(`
DELETE FROM unassigned WHERE EXISTS (SELECT 1 FROM episodes e WHERE e.user_id = unassigned.user_id AND e.album_id = unassigned.album_id)
  OR NOT EXISTS (SELECT 1 FROM plays p WHERE p.user_id = unassigned.user_id AND p.album_id = unassigned.album_id)`); err != nil {
		return 0, 0, fmt.Errorf("updating unassigned albums: %w", err)
	}
	if _, err := exec(`
INSERT OR IGNORE INTO unassigned (user_id, album_id, since)
SELECT DISTINCT p.user_id, p.album_id, ? FROM plays p
WHERE NOT EXISTS (SELECT 1 FROM episodes e WHERE e.user_id = p.user_id AND e.album_id = p.album_id)`, now.UnixMilli()); err != nil {
		return 0, 0, fmt.Errorf("recording unassigned albums: %w", err)
	}
	plays, err = exec(`
DELETE FROM plays WHERE played_at < ?
  AND EXISTS (SELECT 1 FROM unassigned u WHERE u.user_id = plays.user_id AND u.album_id = plays.album_id AND u.since <= ?)`, cutoff, cutoff)
	if err != nil {
		return 0, 0, fmt.Errorf("deleting old plays: %w", err)
	}
	albums, err = exec(`
DELETE FROM albums WHERE fetched_at < ?
  AND id NOT IN (SELECT album_id FROM plays) AND id NOT IN (SELECT album_id FROM episodes)`, now.Add(-albumGrace).UnixMilli())
	if err != nil {
		return 0, 0, fmt.Errorf("deleting unused albums: %w", err)
	}
	return plays, albums, tx.Commit()
}

// --- gaps ------------------------------------------------------------------

// Gap is a period in which history may have been lost.
type Gap struct {
	ID        int64
	From, To  time.Time
	NoticedAt time.Time
}

// InsertGap records a suspected gap.
func (s *Store) InsertGap(ctx context.Context, userID string, from, to time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO gaps (user_id, from_ts, to_ts, noticed_at) VALUES (?, ?, ?, ?)`,
		userID, from.UnixMilli(), to.UnixMilli(), time.Now().UnixMilli())
	return err
}

// ListGaps returns the user's most recent gaps.
func (s *Store) ListGaps(ctx context.Context, userID string, limit int) ([]Gap, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, from_ts, to_ts, noticed_at FROM gaps WHERE user_id = ? ORDER BY noticed_at DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Gap
	for rows.Next() {
		var g Gap
		var f, t, n int64
		if err := rows.Scan(&g.ID, &f, &t, &n); err != nil {
			return nil, err
		}
		g.From, g.To, g.NoticedAt = time.UnixMilli(f), time.UnixMilli(t), time.UnixMilli(n)
		out = append(out, g)
	}
	return out, rows.Err()
}

// Package app ties store, Spotify client and secrets together and offers
// the operations that both the collector and the web layer need.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/elKei24/spomory/internal/secrets"
	"github.com/elKei24/spomory/internal/shows"
	"github.com/elKei24/spomory/internal/spotify"
	"github.com/elKei24/spomory/internal/store"
)

// App is the shared application core.
type App struct {
	Store   *store.Store
	Spotify *spotify.Client
	Secrets *secrets.Box
	Log     *slog.Logger

	mu    sync.Mutex
	locks map[string]*sync.Mutex

	// episodesMu keeps Cleanup from deleting an album that RebuildEpisodes
	// has read and is about to match to a show.
	episodesMu sync.Mutex

	tracks  trackCache
	library libraryCache
}

// New creates an App.
func New(st *store.Store, sp *spotify.Client, box *secrets.Box, log *slog.Logger) *App {
	return &App{Store: st, Spotify: sp, Secrets: box, Log: log, locks: map[string]*sync.Mutex{}}
}

func (a *App) userLock(id string) *sync.Mutex {
	a.mu.Lock()
	defer a.mu.Unlock()
	l, ok := a.locks[id]
	if !ok {
		l = &sync.Mutex{}
		a.locks[id] = l
	}
	return l
}

// ConnectUser stores a freshly authorised account and returns it.
func (a *App) ConnectUser(ctx context.Context, profile spotify.User, tok spotify.Token) (store.User, error) {
	refEnc, err := a.Secrets.Encrypt(tok.RefreshToken)
	if err != nil {
		return store.User{}, err
	}
	accEnc, err := a.Secrets.Encrypt(tok.AccessToken)
	if err != nil {
		return store.User{}, err
	}
	name := profile.DisplayName
	if name == "" {
		name = profile.ID
	}
	return a.Store.UpsertUser(ctx, profile.ID, name, refEnc, accEnc, tok.Expiry)
}

// AccessToken returns a valid access token for the user, refreshing and
// persisting it when it is about to expire.
func (a *App) AccessToken(ctx context.Context, userID string) (string, error) {
	l := a.userLock(userID)
	l.Lock()
	defer l.Unlock()

	u, err := a.Store.GetUser(ctx, userID)
	if err != nil {
		return "", err
	}
	if time.Until(u.AccessExpiresAt) > time.Minute {
		return a.Secrets.Decrypt(u.AccessTokenEnc)
	}
	refresh, err := a.Secrets.Decrypt(u.RefreshTokenEnc)
	if err != nil {
		return "", fmt.Errorf("decrypting refresh token: %w", err)
	}
	tok, err := a.Spotify.Refresh(ctx, refresh)
	if err != nil {
		return "", fmt.Errorf("refreshing token: %w", err)
	}
	refEnc, err := a.Secrets.Encrypt(tok.RefreshToken)
	if err != nil {
		return "", err
	}
	accEnc, err := a.Secrets.Encrypt(tok.AccessToken)
	if err != nil {
		return "", err
	}
	if err := a.Store.UpdateTokens(ctx, userID, refEnc, accEnc, tok.Expiry); err != nil {
		return "", err
	}
	return tok.AccessToken, nil
}

// DeleteUser removes a user and everything Spomory knows about them.
func (a *App) DeleteUser(ctx context.Context, userID string) error {
	a.library.forget(userID)
	return a.Store.DeleteUser(ctx, userID)
}

// Rules compiles the user's shows. Invalid rules are skipped and logged.
func (a *App) Rules(ctx context.Context, userID string) ([]shows.Rule, error) {
	shs, err := a.Store.ListShows(ctx, userID)
	if err != nil {
		return nil, err
	}
	var rules []shows.Rule
	for _, sh := range shs {
		r, err := shows.Compile(sh)
		if err != nil {
			a.Log.Warn("skipping invalid show rule", "show", sh.Name, "err", err)
			continue
		}
		rules = append(rules, r)
	}
	return rules, nil
}

// RebuildEpisodes re-matches every cached album (played or discovered)
// against the user's rules.
func (a *App) RebuildEpisodes(ctx context.Context, userID string) error {
	a.episodesMu.Lock()
	defer a.episodesMu.Unlock()
	rules, err := a.Rules(ctx, userID)
	if err != nil {
		return err
	}
	albums, err := a.Store.ListAlbums(ctx)
	if err != nil {
		return err
	}
	return a.Store.ReplaceEpisodes(ctx, userID, shows.Assign(userID, rules, albums))
}

// UnassignedRetention is how long plays that match no show are kept. The
// privacy notice, the unassigned page and the README state this period.
const UnassignedRetention = 90 * 24 * time.Hour

// Cleanup deletes the plays and albums that are no longer needed.
func (a *App) Cleanup(ctx context.Context) error {
	a.episodesMu.Lock()
	defer a.episodesMu.Unlock()
	plays, albums, err := a.Store.Cleanup(ctx, time.Now(), UnassignedRetention)
	if err != nil {
		return err
	}
	if plays > 0 || albums > 0 {
		a.Log.Info("deleted old data", "plays", plays, "albums", albums)
	}
	return nil
}

// ShowSummary is one show's state for the overview.
type ShowSummary struct {
	Show       store.Show
	Current    *store.EpisodeProgress  // episode to continue, nil if nothing heard yet
	Unheard    []store.EpisodeProgress // new episodes (see IsNew), newest first
	Done       int
	InProgress int
	Episodes   []store.EpisodeProgress

	firstHeard int // number of the episode heard first, 0 if nothing heard yet
}

// IsNew reports whether an episode is offered as new: never played, not
// skipped, and not older than the episode the user started the show with.
func (s ShowSummary) IsNew(e store.EpisodeProgress) bool {
	return e.Unheard() && !e.ManualDone && e.EpisodeNumber >= s.firstHeard
}

// Next returns the newest new episode if the current one is finished and older
// than it, nil otherwise. The overview shows it in place of the current one.
func (s ShowSummary) Next() *store.EpisodeProgress {
	if s.Current == nil || !s.Current.Done() || len(s.Unheard) == 0 || s.Unheard[0].EpisodeNumber <= s.Current.EpisodeNumber {
		return nil
	}
	return &s.Unheard[0]
}

// OtherUnheard returns the new episodes without the one from Next.
func (s ShowSummary) OtherUnheard() []store.EpisodeProgress {
	if s.Next() != nil {
		return s.Unheard[1:]
	}
	return s.Unheard
}

// firstHeardEpisode goes by play time rather than by lowest number, so that
// playing an old episode later does not turn everything after it new.
func firstHeardEpisode(eps []store.EpisodeProgress) int {
	var first *store.EpisodeProgress
	for i := range eps {
		e := &eps[i]
		if !e.Unheard() && (first == nil || e.FirstPlayedAt.Before(first.FirstPlayedAt)) {
			first = e
		}
	}
	if first == nil {
		return 0
	}
	return first.EpisodeNumber
}

// Overview returns all shows of a user with their current episode.
func (a *App) Overview(ctx context.Context, userID string) ([]ShowSummary, error) {
	shs, err := a.Store.ListShows(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]ShowSummary, 0, len(shs))
	for _, sh := range shs {
		s, err := a.ShowDetail(ctx, userID, sh)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// ShowDetail computes a show's summary including all its episodes.
func (a *App) ShowDetail(ctx context.Context, userID string, sh store.Show) (ShowSummary, error) {
	eps, err := a.Store.ListEpisodeProgress(ctx, userID, sh.ID)
	if err != nil {
		return ShowSummary{}, err
	}
	s := ShowSummary{Show: sh, Episodes: eps, firstHeard: firstHeardEpisode(eps)}
	// Current = the most recently heard episode that is not done; if all are
	// done, the most recently heard one. Unheard episodes are listed apart.
	var byRecency []*store.EpisodeProgress
	for i := range eps {
		e := &eps[i]
		switch {
		case e.Unheard() && !e.ManualDone:
			if s.IsNew(*e) {
				s.Unheard = append(s.Unheard, *e)
			}
			continue
		case e.Done():
			s.Done++
		default:
			s.InProgress++
		}
		if !e.Unheard() {
			byRecency = append(byRecency, e)
		}
	}
	sort.SliceStable(byRecency, func(i, j int) bool { return byRecency[i].LastPlayedAt.After(byRecency[j].LastPlayedAt) })
	for _, e := range byRecency {
		if !e.Done() {
			s.Current = e
			break
		}
	}
	if s.Current == nil && len(byRecency) > 0 {
		s.Current = byRecency[0]
	}
	return s, nil
}

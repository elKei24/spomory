// Command spomory runs the Spotify memory service: collector + web UI.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/elKei24/spomory/internal/app"
	"github.com/elKei24/spomory/internal/collector"
	"github.com/elKei24/spomory/internal/config"
	"github.com/elKei24/spomory/internal/secrets"
	"github.com/elKei24/spomory/internal/spotify"
	"github.com/elKei24/spomory/internal/store"
	"github.com/elKei24/spomory/internal/web"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	for _, w := range cfg.Warnings() {
		log.Warn(w)
	}
	box, err := secrets.New(cfg.EncryptionKey)
	if err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(cfg.DataDir, "spomory.db"))
	if err != nil {
		return err
	}
	defer st.Close()

	sp := spotify.New(cfg.SpotifyClientID, cfg.SpotifyClientSecret, cfg.BaseURL+"/auth/callback")
	if cfg.SpotifyAccountsURL != "" {
		sp.AccountsURL = cfg.SpotifyAccountsURL
	}
	if cfg.SpotifyAPIURL != "" {
		sp.APIURL = cfg.SpotifyAPIURL
	}
	a := app.New(st, sp, box, log)
	col := collector.New(a, cfg.PollInterval)
	srv, err := web.New(a, col, cfg.BaseURL, log)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go col.Run(ctx)

	// The timeouts bound slow or stalled clients; handlers that talk to
	// Spotify (sign-in import, discovery) can take tens of seconds, so the
	// write timeout is generous.
	hs := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
	errc := make(chan error, 1)
	go func() { errc <- hs.ListenAndServe() }()
	log.Info("spomory listening", "addr", cfg.ListenAddr, "base_url", cfg.BaseURL, "poll_interval", cfg.PollInterval)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := hs.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

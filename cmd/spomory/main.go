// Command spomory runs the Spotify memory service: collector + web UI.
//
// With -healthcheck it instead probes a running instance's /healthz and
// exits 0 if it answers 200. The container image has no shell or curl, so
// Docker's HEALTHCHECK runs the binary itself in this mode.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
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

// version is the release tag, set at build time with
// -ldflags="-X main.version=v1.2.3" (see the Dockerfile).
var version = "dev"

func main() {
	check := flag.Bool("healthcheck", false, "probe the instance listening on LISTEN_ADDR and exit 0 if it is healthy")
	flag.Parse()
	if *check {
		if err := healthcheck(os.Getenv("LISTEN_ADDR")); err != nil {
			fmt.Fprintln(os.Stderr, "unhealthy:", err)
			os.Exit(1)
		}
		fmt.Println("ok")
		return
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

// healthcheck requests /healthz from the instance bound to listenAddr and
// fails unless it answers 200 within a few seconds.
func healthcheck(listenAddr string) error {
	url, err := healthURL(listenAddr)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", url, resp.Status)
	}
	return nil
}

// healthURL turns a listen address such as ":8080" or "0.0.0.0:8080" into
// the loopback URL of its /healthz endpoint. An empty address means the
// default port.
func healthURL(listenAddr string) (string, error) {
	if listenAddr == "" {
		listenAddr = ":8080"
	}
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return "", fmt.Errorf("LISTEN_ADDR %q: %w", listenAddr, err)
	}
	switch ip := net.ParseIP(host); {
	case host == "" || (ip != nil && ip.IsUnspecified()):
		// Bound to every interface: loopback reaches it. "::" also accepts
		// IPv4 on dual-stack hosts, which is what Go's listener binds.
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz", nil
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
	col := collector.New(a, cfg.PollInterval, cfg.ActivePollInterval, cfg.ListeningTimeout)
	srv, err := web.New(a, col, cfg.BaseURL, log)
	if err != nil {
		return err
	}
	srv.Version = version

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
	log.Info("Spomory listening", "version", version, "addr", cfg.ListenAddr, "base_url", cfg.BaseURL, "poll_interval", cfg.PollInterval, "active_poll_interval", cfg.ActivePollInterval, "listening_timeout", cfg.ListeningTimeout)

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

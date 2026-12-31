// Package config loads Spomory's configuration from the environment.
package config

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"time"
)

// Config holds everything Spomory needs at runtime.
type Config struct {
	// SpotifyClientID is the Development Mode client ID from the Spotify dashboard.
	SpotifyClientID string
	// SpotifyClientSecret is optional: with PKCE the public client flow works
	// without it. If set, token requests authenticate with HTTP Basic auth.
	SpotifyClientSecret string
	// BaseURL is the externally visible URL of this instance, without trailing
	// slash, e.g. https://spomory.example.net or http://127.0.0.1:8080. The
	// Spotify redirect URI is BaseURL + "/auth/callback".
	BaseURL string
	// ListenAddr is the address the HTTP server binds to.
	ListenAddr string
	// DataDir holds the SQLite database.
	DataDir string
	// EncryptionKey (32 bytes) encrypts Spotify tokens at rest and signs cookies.
	EncryptionKey []byte
	// PollInterval is how often the recently-played history is fetched per user.
	PollInterval time.Duration
	// ActivePollInterval replaces PollInterval for users who are listening
	// to one of their shows, if it is shorter.
	ActivePollInterval time.Duration
	// ListeningTimeout is how long after their newest play users still count
	// as listening.
	ListeningTimeout time.Duration
	// SpotifyAccountsURL and SpotifyAPIURL override Spotify's endpoints, for
	// development against a fake server (see cmd/fakespotify). Empty = real.
	SpotifyAccountsURL string
	SpotifyAPIURL      string
}

// Load reads the configuration from environment variables.
func Load() (Config, error) {
	c := Config{
		SpotifyClientID:     os.Getenv("SPOTIFY_CLIENT_ID"),
		SpotifyClientSecret: os.Getenv("SPOTIFY_CLIENT_SECRET"),
		BaseURL:             strings.TrimRight(os.Getenv("BASE_URL"), "/"),
		ListenAddr:          envOr("LISTEN_ADDR", ":8080"),
		DataDir:             envOr("DATA_DIR", "./data"),
		PollInterval:        15 * time.Minute,
		ActivePollInterval:  3 * time.Minute,
		ListeningTimeout:    15 * time.Minute,
		SpotifyAccountsURL:  os.Getenv("SPOTIFY_ACCOUNTS_URL"),
		SpotifyAPIURL:       os.Getenv("SPOTIFY_API_URL"),
	}
	var errs []error
	if c.SpotifyClientID == "" {
		errs = append(errs, errors.New("SPOTIFY_CLIENT_ID is required"))
	}
	if c.BaseURL == "" {
		errs = append(errs, errors.New("BASE_URL is required (e.g. http://127.0.0.1:8080)"))
	} else if !strings.HasPrefix(c.BaseURL, "http://") && !strings.HasPrefix(c.BaseURL, "https://") {
		errs = append(errs, errors.New("BASE_URL must start with http:// or https://"))
	}
	keyHex := os.Getenv("ENCRYPTION_KEY")
	if keyHex == "" {
		errs = append(errs, errors.New("ENCRYPTION_KEY is required: 64 hex characters, e.g. from `openssl rand -hex 32`"))
	} else {
		key, err := hex.DecodeString(strings.TrimSpace(keyHex))
		if err != nil || len(key) != 32 {
			errs = append(errs, errors.New("ENCRYPTION_KEY must be exactly 64 hex characters (32 bytes)"))
		}
		c.EncryptionKey = key
	}
	for name, dst := range map[string]*time.Duration{
		"POLL_INTERVAL":        &c.PollInterval,
		"ACTIVE_POLL_INTERVAL": &c.ActivePollInterval,
		"LISTENING_TIMEOUT":    &c.ListeningTimeout,
	} {
		if v := os.Getenv(name); v != "" {
			d, err := time.ParseDuration(v)
			if err != nil || d < time.Minute {
				errs = append(errs, fmt.Errorf("%s must be a duration of at least 1m, got %q", name, v))
			} else {
				*dst = d
			}
		}
	}
	return c, errors.Join(errs...)
}

// Warnings lists settings that work but weaken security, for the log at
// start-up.
func (c Config) Warnings() []string {
	var out []string
	if u, err := url.Parse(c.BaseURL); err == nil && u.Scheme == "http" {
		h := u.Hostname()
		if ip := net.ParseIP(h); h != "localhost" && (ip == nil || !ip.IsLoopback()) {
			out = append(out, "BASE_URL uses plain HTTP on a non-loopback host: the session cookie travels unencrypted and is not marked Secure; serve Spomory over HTTPS")
		}
	}
	if c.SpotifyAccountsURL != "" || c.SpotifyAPIURL != "" {
		out = append(out, "SPOTIFY_ACCOUNTS_URL/SPOTIFY_API_URL are set: Spotify tokens are sent to these endpoints instead of Spotify (development only)")
	}
	return out
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

package config

import (
	"strings"
	"testing"
	"time"
)

func TestWarnings(t *testing.T) {
	cases := []struct {
		cfg  Config
		want []string // substrings, one per expected warning
	}{
		{Config{BaseURL: "https://spomory.example"}, nil},
		{Config{BaseURL: "http://127.0.0.1:8080"}, nil},
		{Config{BaseURL: "http://localhost:8080"}, nil},
		{Config{BaseURL: "http://[::1]:8080"}, nil},
		{Config{BaseURL: "http://192.168.1.10:8080"}, []string{"plain HTTP"}},
		{Config{BaseURL: "http://nas.local"}, []string{"plain HTTP"}},
		{Config{BaseURL: "https://spomory.example", SpotifyAPIURL: "http://127.0.0.1:9090/v1"}, []string{"SPOTIFY_ACCOUNTS_URL/SPOTIFY_API_URL"}},
		{Config{BaseURL: "http://nas.local", SpotifyAccountsURL: "http://127.0.0.1:9090"}, []string{"plain HTTP", "SPOTIFY_ACCOUNTS_URL"}},
	}
	for _, tc := range cases {
		got := tc.cfg.Warnings()
		if len(got) != len(tc.want) {
			t.Errorf("%+v: got %d warnings %q, want %d", tc.cfg, len(got), got, len(tc.want))
			continue
		}
		for i := range got {
			if !strings.Contains(got[i], tc.want[i]) {
				t.Errorf("%+v: warning %q lacks %q", tc.cfg, got[i], tc.want[i])
			}
		}
	}
}

func TestDurations(t *testing.T) {
	t.Setenv("SPOTIFY_CLIENT_ID", "cid")
	t.Setenv("BASE_URL", "http://127.0.0.1:8080")
	t.Setenv("ENCRYPTION_KEY", strings.Repeat("ab", 32))
	for _, tc := range []struct {
		name string
		def  time.Duration
		get  func(Config) time.Duration
	}{
		{"POLL_INTERVAL", 15 * time.Minute, func(c Config) time.Duration { return c.PollInterval }},
		{"ACTIVE_POLL_INTERVAL", 3 * time.Minute, func(c Config) time.Duration { return c.ActivePollInterval }},
		{"LISTENING_TIMEOUT", 15 * time.Minute, func(c Config) time.Duration { return c.ListeningTimeout }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for v, want := range map[string]time.Duration{"": tc.def, "90s": 90 * time.Second, "1h": time.Hour} {
				t.Setenv(tc.name, v)
				if c, err := Load(); err != nil || tc.get(c) != want {
					t.Errorf("%q: got %v, err %v, want %v", v, tc.get(c), err, want)
				}
			}
			for _, v := range []string{"10s", "often"} {
				t.Setenv(tc.name, v)
				if _, err := Load(); err == nil || !strings.HasPrefix(err.Error(), tc.name+" must") {
					t.Errorf("%q: err = %v", v, err)
				}
			}
		})
	}
}

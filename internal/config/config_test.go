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

func TestPollIntervals(t *testing.T) {
	t.Setenv("SPOTIFY_CLIENT_ID", "cid")
	t.Setenv("BASE_URL", "http://127.0.0.1:8080")
	t.Setenv("ENCRYPTION_KEY", strings.Repeat("ab", 32))
	for _, tc := range []struct {
		poll, active         string
		wantPoll, wantActive time.Duration
		wantErr              string // empty = valid
	}{
		{"", "", 15 * time.Minute, 3 * time.Minute, ""},
		{"30m", "90s", 30 * time.Minute, 90 * time.Second, ""},
		{"10s", "", 0, 0, "POLL_INTERVAL must"},
		{"", "10s", 0, 0, "ACTIVE_POLL_INTERVAL must"},
		{"", "often", 0, 0, "ACTIVE_POLL_INTERVAL must"},
	} {
		t.Setenv("POLL_INTERVAL", tc.poll)
		t.Setenv("ACTIVE_POLL_INTERVAL", tc.active)
		c, err := Load()
		if tc.wantErr != "" {
			if err == nil || !strings.HasPrefix(err.Error(), tc.wantErr) {
				t.Errorf("%q/%q: err = %v, want %q", tc.poll, tc.active, err, tc.wantErr)
			}
			continue
		}
		if err != nil || c.PollInterval != tc.wantPoll || c.ActivePollInterval != tc.wantActive {
			t.Errorf("%q/%q: got %v/%v, err %v", tc.poll, tc.active, c.PollInterval, c.ActivePollInterval, err)
		}
	}
}

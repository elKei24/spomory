package config

import (
	"strings"
	"testing"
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

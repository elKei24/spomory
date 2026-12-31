// Command fakespotify serves a fake Spotify for developing Spomory without a
// real account. Run Spomory with:
//
//	SPOTIFY_ACCOUNTS_URL=http://127.0.0.1:9090 SPOTIFY_API_URL=http://127.0.0.1:9090/v1
package main

import (
	"flag"
	"log"
	"net/http"
	"time"

	"github.com/elKei24/spomory/internal/spotifytest"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:9090", "listen address")
	flag.Parse()
	f := spotifytest.New()
	f.Demo(time.Now())
	f.Saved["tidermx-t01"] = true
	log.Printf("fake spotify listening on %s", *addr)
	log.Fatal(http.ListenAndServe(*addr, f))
}

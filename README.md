# Spomory

A memory for the radio shows you follow on Spotify: Spomory remembers how far
you got in each episode (ASOT, FSOE, ABGT, …) and lets you continue exactly
there.

Demo instance: [spomory.elkei.de](https://spomory.elkei.de)

Spomory is an independent project and is not affiliated with, endorsed or
sponsored by Spotify AB. Spotify is a trademark of Spotify AB.

Spotify only exposes your last 50 played tracks and has no "resume" position
for albums. Spomory connects to your Spotify account, polls that history every
15 minutes (every 3 while you are listening to a show) into its own database, matches the
albums against the shows you define, and shows per show: which episode, which
track, when, with a
**Open Spotify** link and a **Play now** button. It also lists new,
unheard episodes with their release dates. If you like a song in a show, Spomory
finds the original, unmixed release and saves it to your library.

See [docs/DESIGN.md](docs/DESIGN.md) for the design.

## Screenshots

Demo listening history; album names, track names and cover art are provided by
Spotify.

![Overview: one card per show with the current episode, the last played track and new episodes](docs/screenshots/overview.webp)

| All episodes of a show | Finding the original of a song |
| --- | --- |
| ![Episode list of a show with progress and new episodes](docs/screenshots/show.webp) | ![Song list with the original releases found for one song](docs/screenshots/original.webp) |

<img src="docs/screenshots/mobile.webp" width="300" alt="The overview on a phone">

## Requirements

- A Spotify **Premium** account (Spotify requires it for Development Mode apps
  and for remote playback).
- Somewhere to run one small container around the clock: NAS, Raspberry Pi,
  VPS. It needs to be reachable from your phone under an **HTTPS** URL, or you
  use it only locally under `http://127.0.0.1:8080`. Spotify accepts no other
  plain-HTTP redirect URIs.

## Setup

1. **Create the Spotify app** at <https://developer.spotify.com/dashboard>:
   - Redirect URI: `<BASE_URL>/auth/callback`, e.g.
     `https://spomory.example.net/auth/callback` or
     `http://127.0.0.1:8080/auth/callback`.
   - API: *Web API*.
   - Under *User Management* add the Spotify account(s) that will use Spomory
     (Development Mode allows up to five).
   - Note the *Client ID*. The client secret is optional (Spomory uses PKCE).
2. **Configure**: copy `.env.example` to `.env`, fill in `SPOTIFY_CLIENT_ID`,
   `BASE_URL` and `ENCRYPTION_KEY` (`openssl rand -hex 32`). The key encrypts
   your Spotify tokens at rest; losing it means reconnecting Spotify.
3. **Run** with the prebuilt image (`ghcr.io/elkei24/spomory`, built for
   amd64 and arm64 by the GitHub Action on every push to `main`):

   ```sh
   docker compose up -d
   ```

   The compose file binds the port to `127.0.0.1` only and runs the container
   read-only without capabilities; a reverse proxy on the same host
   terminates HTTPS. See the comments in `compose.yaml` to change that.

   or build the image yourself with `docker compose up -d --build` after
   switching `compose.yaml` from `image` to `build`, or without Docker:

   ```sh
   go build -o spomory ./cmd/spomory
   set -a; . ./.env; set +a
   ./spomory
   ```

4. Open `BASE_URL`, click **Connect Spotify**, approve. Spomory imports your
   current history and sends you to **Unassigned**, where every album you
   played is listed. Click **Create show from this** on an episode of each of
   your shows; the suggested title pattern is derived from the album name and
   can be adjusted. From then on every past and future episode is tracked.

Add it to your phone's home screen: the page is an installable web app.

## Configuration

| Variable | Default | Meaning |
|---|---|---|
| `SPOTIFY_CLIENT_ID` | required | From the Spotify dashboard. |
| `SPOTIFY_CLIENT_SECRET` | empty | Optional; PKCE works without it. |
| `BASE_URL` | required | Public URL of this instance, no trailing slash. |
| `ENCRYPTION_KEY` | required | 64 hex chars; encrypts tokens, signs cookies. |
| `LISTEN_ADDR` | `:8080` | Bind address. |
| `DATA_DIR` | `./data` (`/data` in Docker) | Holds `spomory.db`. |
| `POLL_INTERVAL` | `15m` | How often Spotify's history is fetched. 50 tracks is roughly three hours of listening, so anything up to `1h` is safe. |
| `ACTIVE_POLL_INTERVAL` | `3m` | How often the history is fetched while you are listening to one of your shows. No effect unless shorter than `POLL_INTERVAL`. |
| `LISTENING_TIMEOUT` | `15m` | You count as listening until your newest play is this old. Keep it longer than your longest tracks. |

## Monitoring

`GET /healthz` answers `200 ok` while the database responds and
`503 unhealthy` otherwise. It needs no sign-in and reveals nothing, so point
an uptime monitor at `<BASE_URL>/healthz`. The container image declares a
`HEALTHCHECK` that probes it (`spomory -healthcheck`, since the image has no
shell or curl); `docker ps` shows the result. Plain Docker does not restart
an unhealthy container by itself; use an orchestrator or a watcher such as
[autoheal](https://github.com/willfarrell/docker-autoheal) for that. The
check covers the process and its database only: a Spotify connection that
stopped working is shown on the **Settings** page instead, since a restart
would not fix it.

## How it works

- Every poll calls Spotify's recently-played endpoint with a cursor and stores
  the new plays. If a poll returns a full window of 50, plays may have been
  missed; this is recorded and shown as a possible gap.
- You count as listening while your newest play is more recent than
  `LISTENING_TIMEOUT`. Spomory then shows that album as **playing now** and, if
  it is an episode of one of your shows, polls every `ACTIVE_POLL_INTERVAL`.
- An open page reloads itself every `ACTIVE_POLL_INTERVAL`, and right away when
  you come back to it after a minute or more. It waits while you are typing or have something
  opened on it, such as the originals of a song.
- A **show** is a regular expression on the album title with a group
  `(?P<episode>\d+)`, optionally restricted to an artist. Rules can be edited
  at any time; episodes are re-derived from the stored history.
- Once a day, Spomory deletes plays that are older than 90 days and whose album
  has matched none of your shows for 90 days. It also deletes cached albums that
  no play or show uses. Plays of your shows are kept until you disconnect.
- Per episode, the **last played track** is the resume point and the furthest
  track decides whether the episode is finished (or you mark it done).
- Every six hours, and whenever a show rule changes, Spomory asks Spotify for
  the newest albums of each show's artist and lists the episodes you have not
  played yet as **New**, with their release dates. Skip one and it disappears
  from that list. Episodes older than the first one you heard are not new; the
  show's page still lists them.
- Clicking an album, or **Songs**, lists the songs of the episode and marks the
  last played one; the songs before it are greyed out, whether or not each was
  played. Intros and announcements are folded away below. **Find original**
  searches Spotify for the regular release of a song and shows the best one to
  three matches, or a warning if there is none: shows often play songs before
  their release or as an unnamed "ID". Versions of the song that
  you already have in your Liked Songs, such as another remix, are listed above
  the matches, so you can decide whether you want one more. **Save** adds a
  match to your Liked Songs. If you connected before this feature existed,
  Spomory asks you to reconnect Spotify once to allow that.
- **Open Spotify** opens the album in the Spotify app with that track
  highlighted. **Play now** starts the album at that track on your
  active Spotify device through the Web API, or lets you pick a device.

## Privacy

Everything stays in a SQLite database on the server you run; Spomory talks to
no one but Spotify. Stored per connected account: Spotify user id and display
name, the OAuth tokens (encrypted at rest), the plays Spotify reported while
connected (time, track, artists, album, track number), cached album metadata
(name, artists, release date, track count, cover image URL), your show rules
and done/skipped marks. Your Liked Songs are not stored; Spomory reads them
when you look for an original and keeps them in memory for up to an hour after
you last looked. One signed session cookie keeps you signed in. Cover images
are loaded by the browser from Spotify's servers. **Disconnect &
delete data** in the settings removes everything about you immediately; the
same notice is shown on the sign-in page. The sign-in page also shows the
terms of use that Spotify requires; connecting an account accepts them.

## Releases

Every push to `main` runs the checks and semantic-release. Commit messages
follow Conventional Commits and decide the version: `feat:` releases a minor
version, `fix:`, `perf:`, `refactor:`, `build:`, `style:` and `revert:` a patch
version, `feat!:` or a `BREAKING CHANGE:` paragraph a major version; `docs:`,
`test:`, `ci:` and `chore:` do not release. A release creates the tag and the
GitHub release and publishes the image to GitHub Container Registry as
`ghcr.io/elkei24/spomory:X.Y.Z`, `:X.Y`, `:X` and `:latest`, for amd64 and
arm64. Pull requests run the same checks and build the image without pushing.
`govulncheck` scans the module and the toolchain against the Go vulnerability
database on every pull request, every push to `main` and once a week.

Dependencies (Go modules, the Go toolchain, action digests, release tooling)
are kept current by a self-hosted Renovate run on Monday mornings; non-major
updates are merged automatically once CI passes.

## Licence

[MIT](LICENSE). The Spotify icon in `internal/web/static/` is Spotify's, used
under its [design guidelines](https://developer.spotify.com/documentation/design)
to attribute Spotify content.

## Development

Commit messages must follow Conventional Commits (see Releases). The release
workflow rejects a push to `main` whose commits do not, and a local hook
catches it earlier:

```sh
git config core.hooksPath .githooks
```

```sh
go test ./...

# Print which originals are found for real episodes (album ids), to read through.
# Any access token works, also one from the client credentials flow:
SPOTIFY_LIVE_TOKEN=... SPOTIFY_LIVE_ALBUMS=4Tbtk5dKNBonA4YAq0L2FT \
go test -v -run TestLive ./internal/originals

# Run against a fake Spotify with demo data instead of a real account:
go run ./cmd/fakespotify &
SPOTIFY_CLIENT_ID=dev BASE_URL=http://127.0.0.1:8080 LISTEN_ADDR=127.0.0.1:8080 \
ENCRYPTION_KEY=$(openssl rand -hex 32) DATA_DIR=/tmp/spomory-dev \
SPOTIFY_ACCOUNTS_URL=http://127.0.0.1:9090 SPOTIFY_API_URL=http://127.0.0.1:9090/v1 \
go run ./cmd/spomory

# Retake the screenshots in docs/screenshots after changing the UI. Uses the
# real Spotify catalogue with a made-up account and history; needs the id and
# secret of a Spotify app:
npm install --no-save playwright && npx playwright install chromium
SPOTIFY_CLIENT_ID=... SPOTIFY_CLIENT_SECRET=... node scripts/screenshots.mjs
```

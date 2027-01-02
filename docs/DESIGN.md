# Spomory — design

**Spomory** is a memory for the radio shows you follow on Spotify: it
remembers how far you got in each episode (ASOT, FSOE, ABGT, …) and gives you
a one-click way to continue exactly there. It is an independent project, not
affiliated with Spotify AB.

Status: implemented, including new-episode discovery (see README for setup).

## 1. Problem

Shows like *A State of Trance* are published on Spotify as albums whose title
carries the show abbreviation and the episode number (e.g. `ASOT 1250`). Each
episode is 2+ hours and 30–70 tracks long, so it is rarely finished in one
sitting. Spotify has no per-album "resume" position: once you play something
else, the only trace of where you were is buried in the recently-played list,
and that list only holds the last 50 tracks.

Spomory should:

1. Connect to your Spotify account once.
2. Keep its own, long-term listening history for the shows you care about.
3. Answer, per show: *which episode are you on, which track, when did you
   last listen* — e.g. "ASOT 1250 · track 6 of 32 · 2 days ago".
4. Offer a link / button that continues playback right there.
5. Find the original release of a song heard in an episode and save it.

## 2. What Spotify gives us (and does not)

Everything below is from the official Web API docs, checked December 2026.

| Need | Endpoint | Scope | Notes |
|---|---|---|---|
| Listening history | `GET /me/player/recently-played` | `user-read-recently-played` | **Hard ceiling of 50 items.** `after`/`before` cursors only filter inside that window; they do not page further back. Each item has `track` (with `album`, `disc_number`, `track_number`, `duration_ms`), `played_at`, and `context` (`album`/`playlist`/… URI, or `null`). Podcast episodes are not included. |
| Position inside the current track | `GET /me/player` | `user-read-playback-state` | Would give `progress_ms`, but only while a device is active and only by polling every minute. **Not used**: track granularity is enough. |
| Album metadata (title, artists, `total_tracks`, cover) | `GET /albums/{id}` | — | `GET /albums` (several at once) was removed in Feb 2026, so fetch one at a time and cache. |
| Continue playback | `PUT /me/player/play` | `user-modify-playback-state` | Body: `context_uri` (album), `offset: {uri: track}` or `{position: n}`, `position_ms`. Needs **Premium** and an **active device**; otherwise (observed, not documented) a `404 NO_ACTIVE_DEVICE`. |
| List devices | `GET /me/player/devices` | `user-read-playback-state` | For a device picker when nothing is active. |
| New-episode discovery | `GET /artists/{id}/albums` | — | Still available; `limit` max is 10, `include_groups=album,compilation` leaves out singles. Newest first in practice. |
| Songs of an episode | `GET /albums/{id}/tracks` | — | 50 per page. |
| Versions already saved | `GET /me/tracks` | `user-library-read` | 50 per page, no search, newest first in practice. |
| Find an original | `GET /search?type=track` | — | `limit` max is 10. |
| Save a song | `PUT /me/library`, `GET /me/library/contains` | `user-library-modify`, `user-library-read` | Replaced writing and checking through `/me/tracks` in Feb 2026. Users who connected earlier get `403 Insufficient client scope` until they reconnect. |

Platform constraints that shape the design:

- **Development Mode** (what a personal app gets): Premium account required,
  at most **5 authorized users** per client ID, request quota is shared per
  developer account and not published; `429` with `reason: QUOTA_EXCEEDED`
  means stop, not retry.
- **History is lossy**: anything that scrolls out of the 50-track window
  before we fetch it is gone forever. Spomory therefore has to **poll
  continuously from a server**, not only when you open the UI.
- `context` can be `null` (some clients, Smart Shuffle, etc.). The track's own
  `album` field is the fallback for identifying the episode.
- The recently-played list contains tracks that were played (roughly) 30 s or
  more; the current track shows up only after that. `played_at` is treated as
  an opaque ordering key, not as start or end time.
- Redirect URIs must be HTTPS, except the `http://127.0.0.1:<port>` loopback
  for local development (`localhost` is not accepted).

## 3. Core concepts

```
Show      a recurring radio show you follow            (ASOT, FSOE, ABGT)
Episode   one Spotify album that belongs to a Show,    (ASOT 1250 → album 3f…)
          with a parsed episode number
Play      one entry from recently-played, kept while its
          album matches a show, otherwise 90 days
Progress  derived, per Episode: last track, furthest track, done?, last_heard
```

### Show matching

Shows are user-defined rules, because album naming differs per show and may
change over time:

```yaml
shows:
  - id: asot
    name: A State of Trance
    title_pattern: '^ASOT\s*(?<episode>\d+)'      # regex with named group
    artists: ['Armin van Buuren']                 # optional, any-of
  - id: abgt
    name: Group Therapy
    title_pattern: '^Group Therapy\s*(?<episode>\d+)'
  - id: fsoe
    name: Future Sound of Egypt
    title_pattern: '\bFSOE\s*(?<episode>\d+)'
```

The UI also lists **unassigned albums** from your history that look like
episodes (≥ 15 tracks, a number in the title) so a rule can be created from a
real example in one click. Matching runs against the cached album title and
artists, never against Spotify live, so rules can be edited and re-applied to
the whole stored history at any time.

### Progress derivation

For each (show, episode), from the stored plays of that album:

- **last_track** — the most recently played track of this episode
  (by `played_at`). This is the resume point: if you skipped back to track 6,
  that is where you are; if you skipped forward to 20, that is where you are.
- **furthest_track** — max `(disc_number, track_number)` ever played. Shown
  as secondary info and used for completion.
- **done** — `furthest_track` is the album's last track, or the user marked
  it done manually.
- **last_heard** — `played_at` of `last_track`.

The show overview picks, per show, the most recently heard episode that is
not done. Everything else is in the episode list below it (done / in
progress / seen but barely started).

Progress is a pure function of the raw `plays` table, so it can always be
recomputed when rules or heuristics change.

### New episodes

Episodes that Spotify has published but you have not played are found by
**discovery**: for each show, the artist ids of its already matched albums
(most frequent first, at most two) are paged through the artist-albums
endpoint, newest first, 10 per request and at most 5 pages. Albums the show's
rule matches are cached; paging stops as soon as a page holds matching albums
that are all known. Discovery runs after a poll every 6 hours, right after a
show rule is created or edited, and on demand from the settings page. An
episode with no plays is shown as **New** with its release date and track
count; it can be skipped (manual done), which hides it from the new list.
Episodes with a lower number than the episode heard first (by `played_at`) are
not new: they appear only on the show page, as "Not started". If a show has no
plays, all its episodes are new.

### Originals

An episode's tracks are cut and blended, but each song usually has a release
of its own. Names follow patterns that `internal/originals` takes apart:

```
Everlasting (ASOT 1306) [Tune Of The Week] - W&W Out-A-Space Remix   in the show
Everlasting - W&W Out-A-Space Remix                                  the original
Everlasting - W&W Out-A-Space Extended Remix                         also fine
```

- A candidate needs the same title (small typos allowed) and at least one of
  the same artists. Copies with a show tag or "(Mixed)" are dropped.
- If the played version is found, only it is offered (regular and extended).
  Otherwise the songs of a mashup or other versions are, with a warning.
- Songs by "ID" are not named by the show, so there is no search.
- ABGT credits some songs to the label (Anjunadeep). Then songs of the same
  title released around the episode are offered as a guess.
- Up to three searches per song (five for mashups), fewer once the played
  version turns up. Nothing is stored; an episode's track list is kept in
  memory for an hour.
- Versions the user already saved are listed with the matches: any track in
  Liked Songs with a similar title and a common artist, remixes and copies from
  shows included. Spotify cannot search in a library, so the first lookup reads
  all of it (one request per 50 songs, four at a time) and keeps it in memory
  until an hour after the last lookup. Later lookups read the first page and
  start over if the total does not fit or the whole page is new. A lookup waits up to 10 seconds
  and otherwise says that the check is still running.
- Tracks of up to 90 seconds that are named like the show are spoken segments.

## 4. Architecture

```
            ┌──────────────────────────── Spomory (one process) ─────────────────────────┐
Spotify ◄───┤ Collector (scheduler)      Store (SQLite)        Web (UI + JSON API)       │
 Web API    │  • every 15 min:            • users/tokens        • /            overview    │
            │    recently-played after=…  • plays               • /shows/:id   episodes    │
            │  • on new album id:         • albums (cache)      • /resume/:ep  deep link   │
            │    GET /albums/{id}         • shows (rules)       • /play/:ep    API play    │
            │                             • gaps                • /settings    rules, auth │
            └───────────────────────────────────────────────────────────────────────────────┘
```

**Collector.** One job per connected user. Every ~15 minutes it calls
recently-played with `limit=50&after=<cursor>`; the cursor is the `cursors.after`
value from the previous successful call (first run: no cursor, take all 50).
Items are upserted into `plays` with a unique key `(user, played_at, track_id)`.
If the call returns 50 items *and* the oldest one is not the one directly
after our cursor, we may have missed plays: a `gap` row is recorded and shown
in the UI ("history may be incomplete between 14:10 and 16:40"). Every album
id not yet in `albums` triggers one `GET /albums/{id}` (cached while a
play or an episode refers to it). Why 15 minutes: 50 tracks of 3–5 min is
2.5–4 hours of listening, so even 60 minutes would be safe; 15 minutes gives
headroom for short tracks and keeps the UI reasonably fresh at ~100 requests
per day.

**While listening.** A user whose newest play is more recent than
`LISTENING_TIMEOUT` (15 minutes) is presumably still listening. If that play
belongs to an episode of one of their shows, they are polled every
`ACTIVE_POLL_INTERVAL` (3 minutes, 20 requests per hour of listening) instead,
so the resume point follows closely. Once the newest play is older or of
something else, which has no resume point to follow, polling returns to the
normal interval. The UI uses the same window: the album of the
newest play is labelled "playing now" instead of "last heard 4 minutes ago".
This is a guess from the history, not the player state, so the label can
outlast the music by up to `LISTENING_TIMEOUT`. The timeout is a setting of its
own because it depends on the length of tracks, not on how often we poll.

**Token handling.** Authorization Code flow with PKCE. Refresh tokens rotate
on every refresh, so the new one is persisted immediately. Tokens are
encrypted at rest with a server-side key from the environment.

**Rate limiting.** Respect `Retry-After` on `429`. On `QUOTA_EXCEEDED` pause
the collector for the given time and surface a warning; never tight-loop.

**Resume (two flavours).**

1. *Link* — `https://open.spotify.com/album/{albumId}?highlight=spotify:track:{trackId}`.
   Opens the album in the Spotify app or web player with that track
   highlighted; one tap on it continues the episode in order. The `highlight`
   parameter is what Spotify's own UI emits but it is undocumented, so it must
   be verified on desktop, iOS and Android during implementation. Fallback:
   plain album link (`spotify:album:{albumId}`). A plain track link is *not*
   suitable: the app starts playing it, and outside the album context. Songs
   and found originals are linked the same way.
2. *Play now* — `PUT /me/player/play` with
   `{context_uri: "spotify:album:…", offset: {uri: "spotify:track:…"}}`.
   Zero-click resume on whichever device is active. If no device is active,
   show the device list from `GET /me/player/devices` and pass `device_id`.
   Requires Premium (already required by Development Mode).

**Web UI.** Server-rendered HTML from Go's `html/template`, static assets
embedded with `go:embed`; no SPA, no Node toolchain, no build step. Styling
with a classless CSS file (Pico CSS) plus a few custom rules for the show
cards, light and dark mode for free. Client-side JS is limited to
**Play now** (one `fetch` to `/play/:ep`, show the device picker on `404`),
**Find original** and **Save**, and small page behaviours. Mobile-first: the typical use is opening it on the phone right before
continuing an episode, so large tap targets, cover art, a web manifest and
icon so it can be installed to the home screen as a PWA, and Spotify deep
links that open the Spotify app directly. Pages:

- `/` — one card per show: episode, "track 6 of 32", track title, time since
  last heard, cover art, **Open Spotify** (link) and **Play now** (API) buttons.
- `/shows/:id/episodes/:album` — the songs of an episode, each with **Find
  original**, which loads the matches into the page, and **Save** per match.
- `/shows/:id` — all known episodes with status; manual "mark done" / "reset".
- `/settings` — Spotify connect/disconnect, show rules editor (plain form,
  server-side preview of which albums the rule matches), collector status
  (last poll, gaps, quota warnings), app version in the footer.
- `/unassigned` — albums that match no rule, with "create show from this".

JSON equivalents under `/api/...` so a widget or CLI can use the same data,
and so a richer SPA could be added later without backend changes.

## 5. Data model (SQLite)

```sql
users     (id, spotify_user_id UNIQUE, display_name, refresh_token_enc,
           access_token_enc, access_expires_at, history_cursor, created_at)

plays     (id, user_id, played_at, track_id, track_name, artists,
           album_id, disc_number, track_number, duration_ms,
           context_uri, attributed,
           UNIQUE(user_id, played_at, track_id))

albums    (id, name, artists, total_tracks, release_date,
           image_url, spotify_url, fetched_at)

shows     (id, user_id, name, title_pattern, artist_filter, sort_order)

episodes  (album_id, show_id, episode_number, manual_done, PRIMARY KEY(album_id, show_id))
          -- derived cache, rebuilt when rules change

gaps      (id, user_id, from_ts, to_ts, noticed_at)

unassigned (user_id, album_id, since, PRIMARY KEY(user_id, album_id))
          -- played albums without a show, for the retention below
```

Progress is computed by a query over `plays` joined to `episodes`, memoised in
the application layer; it is not stored.

**Retention.** Spotify's Developer Terms forbid storing its content
indefinitely, so a daily cleanup deletes what no show needs: plays older than
90 days whose album has matched no show for 90 days, and albums without plays
and episodes. The second 90 days count from the first cleanup that sees the
album without a show. A mistake in a rule or a deleted show can therefore be
corrected before its history is lost.

## 6. Tech stack

- **Go** (1.23+), single static binary, single process: `net/http` with the
  standard mux, `html/template` for the pages, `modernc.org/sqlite` (pure Go,
  no cgo) for storage, a goroutine with a `time.Ticker` that polls the users
  that are due as the scheduler.
- **Frontend**: server-rendered templates + Pico CSS + a few lines of vanilla
  JS, all embedded in the binary; installable as a PWA. See "Web UI" above.
- Why Go: the service is a tiny always-on poller plus a few HTML pages. A
  static binary in a ~15 MB `scratch`/distroless image with low memory use
  suits a NAS, Raspberry Pi or small VPS; the standard library covers HTTP,
  templating and scheduling; cross-compiling for arm64 is trivial.
  Rust would fit as well but costs more iteration time for no benefit here.
- Config via environment: `SPOTIFY_CLIENT_ID`, `SPOTIFY_CLIENT_SECRET`
  (optional with PKCE), `BASE_URL`, `ENCRYPTION_KEY`, `DATA_DIR`.
- Shipped as a Docker image; data is one SQLite file under `DATA_DIR`.
- Spotify client and storage sit behind small interfaces so the logic can be
  tested with fakes and the storage swapped later if ever needed.

## 7. Setup flow (first run)

1. Create an app at developer.spotify.com (Development Mode): add your
   Spotify account under *User Management*, set the redirect URI to
   `${BASE_URL}/auth/callback`.
2. Start Spomory, open it, click **Connect Spotify**, approve the scopes
   `user-read-recently-played user-read-playback-state user-modify-playback-state
   user-library-read user-library-modify`.
3. Spomory immediately imports the current 50 recently-played tracks and
   starts polling.
4. Visit `/unassigned`, turn the ASOT/FSOE/ABGT albums it finds into show
   rules. From now on every episode is tracked.

## 8. Edge cases

- **Same track in several episodes** (re-plays, year mixes): plays are keyed
  by album id. Spotify may report the same recording on another album than the
  one played: songs played from ASOT 1310 come back as those of "A State of
  Trance Year Mix 2026", with other track ids and numbers. If `context` is an
  album other than `track.album`, the play is therefore moved to the track of
  the context album with the same title or a common artist and the same length
  (± 1 s). Without an album context, `track.album` counts.
- **Episode split across several albums** (ABGT 400 was one 71-track album,
  specials come as "Pt. 1 / Pt. 2"): the rule's named groups can include an
  optional `part`; the UI shows parts as sub-rows of one episode.
- **Re-listening a finished episode**: progress becomes "in progress" again
  unless the episode is manually marked done; a "sticky done" toggle avoids
  flip-flopping.
- **Private session** in the Spotify client: plays are not reported by the
  API; nothing we can do except say so in the docs.
- **Missed window** (listened to >50 tracks between polls, server was down):
  gap recorded and displayed; progress may understate reality.
- **Multiple users**: the model is per-user from day one, bounded by the
  5-user Development Mode cap.

## 9. Phases

| Phase | Deliverable |
|---|---|
| 0 | Spotify app, OAuth + token storage, collector writing `plays`, album cache. Verify the `highlight` deep link on all platforms. |
| 1 | Show rules, progress derivation, overview + show pages, **Continue** link. This is the MVP that solves the stated problem. |
| 2 | **Play now** via Web API with device picker; mark done / reset. |
| 3 | New-episode detection via artist albums, release dates in the UI and the JSON API. Done. |
| 4 | Optional: notifications when a new episode appears. Open. |

## 10. Decisions

| Topic | Decision |
|---|---|
| Hosting | Self-hosted, Docker image, SQLite file in a volume. |
| Language | Go, standard library first. |
| Frontend | Server-rendered `html/template` + Pico CSS + minimal vanilla JS, PWA-installable; no SPA. |
| Resume point | Last played track of the episode. |
| In-track position | Out of scope; Spotify's history does not provide it. Resume at track start. |

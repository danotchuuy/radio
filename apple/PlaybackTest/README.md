# Native playback test (`RadioPlaybackTest`)

A throwaway SwiftUI app for iOS 17+ and macOS 14+. It answers one question before a real app is
built: can AVPlayer play the site's encrypted HLS when every playlist, key and segment request
needs the playback token? It is not the app.

**Verdict: go.** It works with an `AVAssetResourceLoaderDelegate` for the playlist and the key,
and a small Worker change for segments: a separate segment token in the segment URL's query. The
details are under [Findings](#findings).

## Build and run

You need Xcode 27, `xcodegen` and `xcbeautify`. Simulator and local Mac builds only: there is no
signing team. The bundle ID prefix `com.example.radio` is a placeholder; the owner chooses the
real one before any device build.

```sh
cd apple/PlaybackTest
xcodegen generate            # makes RadioPlaybackTest.xcodeproj (never committed)
xcodebuild -project RadioPlaybackTest.xcodeproj -scheme RadioPlaybackTest-iOS \
  -destination 'platform=iOS Simulator,name=iPhone 18 Pro' -derivedDataPath build test | xcbeautify
xcodebuild -project RadioPlaybackTest.xcodeproj -scheme RadioPlaybackTest-macOS \
  -destination 'platform=macOS' -derivedDataPath build build | xcbeautify
```

**Settings** (in the app, or as launch arguments such as `-trackID <uuid>`):

- **Site:** `baseURL`, `sessionToken` and `trackID`. The app calls `POST /api/play/{id}` with
  `Authorization: Bearer <sessionToken>` and `X-Requested-With: radio`. Bearer sessions come with
  the backend's native sign-in work.
- **Segment mode:** `segmentMode` is one of `redirectQuery` (the default and the recommendation),
  `query`, `redirect` or `loader`. See [Findings](#findings).
- **Direct mode, for the local test:** `direct` with `directPlaylist`, `directToken` (the play
  token) and `directSegmentToken` (a separate value, `S` by default) skips the site.
  - `directTTL N` makes both tokens expire after N seconds, and `directRenewEvery M` replaces
    both the way a heartbeat would.
  - `forwardBuffer S` sets `preferredForwardBufferDuration`.
- **Scripted runs:** `autoplay YES`, `seekAfter`/`seekTo` and `stopAfter`.

**The local test stream** stands in for the Worker:

```sh
sh tools/make_test_stream.sh ~/src/radio-playback-test/stream 180   # like internal/media/transcode.go
python3 tools/hls_test_server.py ~/src/radio-playback-test/stream --port 8765 --token X --segment-token S [--burst 8 --speed 2]
```

The server's rules are the Worker's:

- The playlist and the key need `Authorization: Bearer X` (the play token), and ignore `st`.
- Segments take the bearer play token, or `?st=S` (the segment token) when there is no header.
- A segment token sent as a bearer is refused (403), and so is a play token in `st` (403).
- A token may be `X.<unix expiry>` or `S.<unix expiry>`, so expiry can be tested.
- `--burst`/`--speed` apply the Worker's segment token bucket (`edge/src/ratelimit.ts`).
- Each request is logged with how it was authorised.

**What the app does:**

- **Playlist and key:** the playlist URL moves to a custom scheme (`rhlss://`, or `rhls://` for
  http). `HLSResourceLoader` then fetches the playlist(s) and the key with
  `Authorization: Bearer <play token>` and rewrites the playlist (`PlaylistRewriter`).
- **Segments** carry the grant's `segmentToken` in `?st=`, never the play token.
- **Heartbeats** go every `heartbeatSeconds`, only while `timeControlStatus == .playing`.
  - A renewal from a heartbeat (`token` and `segmentToken`) replaces both together
    (`PlayToken`). An out-of-order older renewal is ignored. A renewal without a segment token
    drops the old one rather than keep a token that would expire first.
  - A heartbeat answering 401/403/404/409 stops playback. 409 means the session already ended, so
    no `end` is sent.
- **Stop and skip** (including the lock screen's "next") call `end`. Replaying starts a new
  session.
- **Errors:** 401/402/403/404/409/429 from the site and the Worker map to messages
  (`APIError.advice`). The loader retries a 429 after `Retry-After`.
- **Background and lock screen:** background audio (`UIBackgroundModes: audio`,
  `AVAudioSession .playback`), `MPNowPlayingInfoCenter` with title, artist, artwork, duration and
  position, and `MPRemoteCommandCenter` play/pause/toggle/scrub/next.
- **Tests:** `RadioPlaybackTestTests` (18 tests, run on iOS and macOS) covers the playlist
  rewriting, the segment index, renewing both tokens and decoding the grant and heartbeats.

## Findings

Tested on 2026-12-24 on the Mac: Xcode 27.3 (27C47), the iOS 27.3 simulator (iPhone 18 Pro,
CoreMedia user agent `AppleCoreMedia/1.0.0.24C64`), with a 180-second AES-128 MPEG-TS stream
(31 six-second segments) made like the site's.

### A. Can the loader serve the segments itself? No.

**`loader` mode** (segment URIs on the custom scheme, bytes served by the delegate): the loader
answered the playlist, the key and `seg_00000.ts`, then the item failed:

```
item failed: CoreMediaErrorDomain -12881
AVPlayer error log: CoreMediaErrorDomain -12881 custom url not redirect uri=rhls://127.0.0.1:8765/hls/test/seg_00000.ts
```

HLS media segments must be fetched by AVFoundation over http(s). A custom-scheme segment is
accepted only as a redirect.

**`redirect` mode** (the loader answers each segment with a 302 to the real URL, and sets
`Authorization` on `loadingRequest.redirect`): the redirect is followed, but the header is
dropped:

```
server:  DENY 401 /hls/test/seg_00000.ts: no token (Authorization='')
app:     CoreMediaErrorDomain -16840 HTTP 401: Unauthorized  uri=http://127.0.0.1:8765/hls/test/seg_00000.ts
```

So segments need their authorisation in the URL.

The runs below (B and C) were made before the separate segment token existed, with the play token
in `st`. The `redirectQuery` run was repeated afterwards with the segment token and the Worker's
rules in the test server, with the same result: 30-second tokens renewed together every 10 s, a
seek from 50 s to 150 s, 0 refused requests, all 20 segments `via st segment`, the key
`via bearer play`, and played to the end.

### B. Segments on https with a query token, the key through the loader with the bearer token: yes.

**`query` mode:** the media playlist is rewritten with `seg_NNNNN.ts?st=<token>`.

- The key came through the loader (`key fetched (16 bytes) with the bearer token`).
- The server logged the playlist and the key `via bearer` and all 31 segments `via query`.
- It played normally.

**Token expiry.** AVPlayer loads a VOD media playlist once, so the segment token in it must
outlive the track, or playback must recover:

- **Expired, no renewal:** the next segment got a 401. AVPlayer then *reloaded the media
  playlist through the loader*, about 9 times over 30 s, and failed with "failed to play to end".
- **With renewal** (token life 30 s, renewed every 10 s): at expiry, a segment got a 401, then a
  playlist reload through the loader picked up the current token, and playback carried on.
  - It cost a stall: the position moved 4 s in 10 s around the reload, even with a 12 s buffer.
  - On the real site that would be one 401 and a likely stall every token lifetime (20 min).

**`redirectQuery` mode (recommended):** segment URIs stay on the custom scheme. The loader
answers each one with a redirect to `https://…/seg_NNNNN.ts?st=<token current right now>`.

- With a 30-second token renewed every 10 s, a 12 s buffer and a seek from 50 s to 150 s:
  - No request was refused (0 DENY, 20 segments OK).
  - The seek finished at once (`seek finished at 150 s`).
  - It `played to the end`.
- Loader requests for the whole run: `key=1 playlist=1 segment=20`. Each segment costs one
  trivial delegate call, with no network round trip of its own.
- Renewed tokens reach every later segment, so the segment token can live as long as the play
  token (20 minutes). No long-lived token is needed.

### C. Seeking, long playback, background: yes, with notes.

- **Seeking** is exact and immediate in `redirectQuery` and `query` modes. The key is fetched
  once per item and reused after seeks.
- **Background audio:** with the app sent to the background (Settings opened) at 12 s, playback
  and segment fetching through the loader carried on (position 41 s, buffer growing). The lock
  screen and Control Center UI was not inspected: the simulator has no scriptable lock. Check it
  on the test site run below, or on a device.
- **Buffering against the Worker's segment limit:**
  - Left alone, AVPlayer buffered the whole 3-minute track in about 10 s (31 segments). The
    Worker allows a burst of 30 segments (`RATE_BURST`), then 2× real time, so longer tracks will
    hit 429s.
  - With the same bucket at burst 8, AVPlayer *ignored `Retry-After`*. It stopped fetching until
    its buffer was nearly empty (about 48 s later), reloaded the playlist through the loader, and
    went on, with no stall in this run.
  - The real app should set `preferredForwardBufferDuration` (30–60 s) so it stays inside the
    limit and never relies on that back-off.

## The Worker change

Implemented on the backend branch, slightly differently from what this test first suggested.
A play JWT in a URL could be read from CDN logs and then used as a bearer for the key, so
segments get their own token:

- **The grant:** `PlayGrant` carries `segmentToken`. A heartbeat that renews returns
  `{token?, segmentToken?, expiresAt?}`.
- **The token:** the same claims and expiry as the play token, plus `scp: "seg"`.
- **The Worker:**
  - It accepts `?st=<segmentToken>` only on `seg_NNNNN.ts`, verified like the bearer (signature,
    `iss`, `exp`, `trk` equals the path track). The rate limit stays keyed by `sid`.
  - It refuses a segment token as a bearer (403), refuses a play token in `st` (403), and ignores
    `st` on the playlist and the key.
- **The key** stays bearer-only with the play token. It is the real protection, since segments
  are useless without it.
- The web player is unchanged.

A segment token found in a log can fetch encrypted segments of one track for at most 20 minutes,
and nothing else.

## Still to check on the test site

This needs the owner's test account (an artist playing their own track) and a session token.

- [ ] A track longer than one token lifetime: `TOKEN_TTL`, 20 min by default, renewed from 5 min
      before expiry. A track over 25 min, or a test site with a shorter `TOKEN_TTL`.
- [ ] The key fetch carries the bearer token (Worker logs, or a 401 when it is removed).
- [ ] A renewal arrives from a heartbeat mid-track with both `token` and `segmentToken` (the
      app's "Token renewals" counter goes up, and the log does not say "no segment token"), and
      later segment URLs carry the new segment token.
- [ ] The full track plays to the end in `redirectQuery` mode, with no 401 in the Worker logs.
- [ ] Locking the screen does not stop playback. Lock screen controls and artwork work (device or
      simulator UI).
- [ ] Seeking forward and back works, including across a token renewal.
- [ ] `end` is called on stop and skip. The session's listening time on the server matches what
      was played (heartbeats only while playing).
- [ ] With `preferredForwardBufferDuration` around 60 s, no segment 429s on a long track.

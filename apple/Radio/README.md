# The iPhone and Mac app

One SwiftUI code base with two targets: `Radio-iOS` (iPhone and iPad, iOS 17+) and `Radio-macOS`
(macOS 14+). The bundle ID is `com.danotchuuy.radio`. It is a "reader" app: people sign in and listen,
and memberships are never sold or linked to in the app. Artist tools stay on the website.

The site's name is never in the code. The app shows `Site.name` from `GET /api/site`, and the name
under the icon is the `RADIO_DISPLAY_NAME` build setting.

## Setting up

```
brew install xcodegen
cd apple/Radio
cp Config/Local.xcconfig.example Config/Local.xcconfig   # the server address; not committed
xcodegen generate
open Radio.xcodeproj
```

`Config/Local.xcconfig` sets `RADIO_BASE_URL` (in xcconfig files `//` starts a comment, so write
`https:/$()/radio.example.com`), and `DEVELOPMENT_TEAM` for device builds. Debug builds can also
switch the server under Account → Server.

The server needs `APP_AUTH_CALLBACK_SCHEME=com.danotchuuy.radio` for app sign-in, and
`APPLE_BUNDLE_IDS=com.danotchuuy.radio` plus the `APPLE_*` key settings for native Sign in with
Apple (see `docs/configuration.md`). The App ID needs the Sign in with Apple capability.

## Building and testing from the command line

```
xcodebuild -project Radio.xcodeproj -scheme Radio-iOS \
  -destination 'platform=iOS Simulator,name=iPhone 18 Pro' CODE_SIGNING_ALLOWED=NO test | xcbeautify
xcodebuild -project Radio.xcodeproj -scheme Radio-macOS CODE_SIGNING_ALLOWED=NO test | xcbeautify
```

Screens can be opened directly, which helps with screenshots: `-deepLink <url>` at launch (debug
builds), or the links below with `xcrun simctl openurl` (the simulator asks for confirmation first).

## How it works

| Folder | Holds |
| --- | --- |
| `Sources/Core` | Settings, the keychain, the API types and `APIClient` |
| `Sources/Auth` | `SessionModel` (every sign-in path), PKCE, the sign-in and sign-up sheets |
| `Sources/Player` | `PlayerModel`, the queue, the HLS resource loader, Now Playing, the player screens |
| `Sources/Browse` | Browse, search, artist and release screens |
| `Sources/Account` | Account, membership status, signing out, deleting the account |

- **Session:** the session token from `AppSession` stays in the keychain (this device only, readable
  after first unlock so playback can go on while the phone is locked). It is sent as
  `Authorization: Bearer`. A 401 on a bearer request signs the app out.
- **Sign-in:** an emailed 6-digit code; native Sign in with Apple (a new account confirms its
  address in `SignupConfirmView` with the `X-Signup-Ticket`); and Google, Discord and Twitch in
  `ASWebAuthenticationSession` with PKCE, exchanged with `POST /api/auth/app/exchange`. The site's
  `signInMethods` decides which ones are shown. See `docs/api.md`, "Native apps".
- **Playback:** `POST /api/play/{id}` per track. The playlist moves to a custom scheme so
  `HLSResourceLoader` can fetch it and the key with the play token. Segments are redirected to their
  https address with the segment token in `?st=`. Heartbeats go every `heartbeatSeconds`, only while
  audio plays, and renewed tokens replace the old ones. Skipping, stopping or finishing a track
  ends its session. `preferredForwardBufferDuration` is 45 s, so AVPlayer stays within the Worker's
  segment pace. Signed out, tracks play their public 30-second preview. The reasons for this design
  are measured in `../PlaybackTest/README.md`.
- **Links:** `com.danotchuuy.radio://artist/<slug>`, `://release/<id>` (`?play=1` starts it),
  `://signin`, `://player`. `://auth/callback` belongs to the sign-in sheet.

## Not yet

Favorites and playlists, synced lyrics, lock-screen testing on a device, an app icon, and a run
against the real site (it needs the settings above and a deployed Worker).

# edge

Cloudflare Worker in front of the media bucket (R2). It verifies the playback
token on every playlist, key and segment request and streams the object from
R2; it never calls the site, so a track keeps playing through a site outage.

| Path | Access |
| --- | --- |
| `GET /hls/{trackId}/index.m3u8`, `/key` | `Authorization: Bearer <token>`; `Cache-Control: private, no-store` |
| `GET /hls/{trackId}/seg_NNNNN.ts` | `Authorization: Bearer <token>`, or a segment token in `?st=`; rate limited per play session |
| `GET /previews/{trackId}.mp3` | public, cached for a day |
| `GET /art/{uuid}.{jpg,png,webp}` | public, cached for a year (immutable) |

Everything else is 404, including `originals/` (the private masters).

Token: compact JWS, `alg: EdDSA` (Ed25519), claims `iss`, `sub`, `sid`, `trk`,
`exp`, `iat`, signed by `internal/media`. The Worker checks the signature,
`iss` against `TOKEN_ISSUER`, `exp`, and that `trk` is the track in the path.

Segment tokens: AVPlayer cannot add a header to segment requests, so the native apps put a
segment token in each segment's URL, `?st=<segmentToken>` (from the play grant, renewed with the
play token). It is signed the same way with the extra claim `scp: "seg"`. The Worker takes it from
the URL for segments only, refuses it as a bearer token, and refuses a play token in the URL, so a
segment token that ends up in a log cannot fetch the playlist or the key, and without the key the
segments are useless. It counts against the same session's rate limit.

CORS is limited to `SITE_ORIGIN` (hls.js sends an `Authorization` header, so
every request is preflighted).

Segments are rate limited per play session (`sid`): see `src/ratelimit.ts`
for the rule and for what it does not guarantee.

## Configuration

`wrangler.toml` holds placeholders only. Per deployment set the R2 bucket name
and the variables `TOKEN_PUBLIC_KEY` (print it with `radio -token-public-key`),
`TOKEN_ISSUER` (the application's `PUBLIC_BASE_URL`) and `SITE_ORIGIN`. None
of these is a secret. With no public key configured the Worker refuses every
protected request.

## Tests

```
npm install
npm test          # vitest inside the Workers runtime, with a local R2 bucket
npm run typecheck
```

`test/token-vector.json` is a **test-only** keypair and a token signed by the
Go code. `go test ./internal/media -run TestTokenVector` fails if the Go
signer stops producing it, and `test/token.test.ts` fails if the Worker stops
accepting it. Regenerate with `-update-vector`.

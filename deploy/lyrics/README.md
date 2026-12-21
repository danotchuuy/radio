# Lyrics service

Automatic lyric sync runs whisper.cpp on each track an artist asks about. By default the worker
does it itself. To put that work on a faster machine, run the lyrics service there and point
the worker at it.

```
worker ──(16 kHz mono WAV + lyrics prompt, bearer token)──> lyrics service ──> whisper-cli
       <──────────────── words heard, with start times ─────────────────────
```

The worker keeps everything else: the database, the bucket, the job queue, and matching the
words to lines. It converts the track with ffmpeg and sends only the speech file (about 7.5 MiB
for 4 minutes). The service needs no database, bucket or site settings, only its model and a
shared token. One service can serve both sites; only the active site sends work.

## Images

Same repository as the application. `make push-lyrics` builds and pushes the lyrics image
(after `make push`, with the same `VERSION`):

| Tag | Notes |
| --- | --- |
| `<version>-lyrics`, `lyrics` | whisper.cpp with every x86-64 CPU variant, the best picked at start: AVX-512 on Zen 4 and recent Xeons, AVX2 on older CPUs. About 77 MB |
| `<version>`, `latest` | The main image also runs it: `-mode=lyrics` (AVX2 build only; listens on `LISTEN_ADDR`, `:8080` in that image) |

Use a lyrics image of the same version as the worker: the request format may change between
versions.

On the build host (Ryzen 9 7945HX, 4 threads, `small` model) the lyrics image heard a
28-second test track in 11 s, against 13 s for the AVX2 build in the main image. Speed grows
with cores up to about the thread count you give it.

## Settings

On the lyrics service:

| Variable | Default | Purpose |
| --- | --- | --- |
| `LYRICS_SYNC_MODEL` | required | The model file, such as `/models/ggml-small.bin` |
| `LYRICS_SYNC_TOKEN` | required | Shared secret, at least 16 characters: `openssl rand -hex 32` |
| `LISTEN_ADDR` | `:8090` | Address to listen on |
| `LYRICS_SYNC_THREADS` | `4` | CPU threads; about the machine's physical cores |
| `LYRICS_SYNC_LANGUAGE` | `auto` | Language code, or `auto` |
| `LYRICS_SYNC_DTW` | from the file name | Only for a renamed model (see docs/configuration.md) |

On the worker **and** the web process (identical at both sites):

| Variable | Purpose |
| --- | --- |
| `LYRICS_SYNC_URL` | The service's address, such as `http://lyrics-node:8090`. Takes the place of `LYRICS_SYNC_MODEL` |
| `LYRICS_SYNC_TOKEN` | The same token (a secret) |

The worker checks the service's `/healthz` when it starts and logs a warning if it is not
ready. If the service is down when a job runs, the job is tried once more, then the artist is
told to try again later.

## Models

`small` (466 MiB, needs about 1 GiB while it runs) is the suggested default. A faster machine
can afford `ggml-medium.bin` (1.5 GiB) or `ggml-large-v3-turbo.bin` (1.6 GiB), which hear sung
words better but take several times longer on a CPU. Their DTW presets (`medium`,
`large.v3.turbo`) are worked out from those file names. Models come from
`https://huggingface.co/ggerganov/whisper.cpp/resolve/main/<file>`.

## Running it

`docker-compose.yml` here is a stand-alone stack for the machine that runs the service.
`k8s.example.yaml` is a Deployment and Service for a chosen cluster node; it is not part of
`deploy/ranch`.

The service has no TLS of its own. Keep it on a private network or the site-to-site link, or
put it behind a TLS proxy and use an `https://` address. It accepts work only with the token,
and runs one recognition at a time; others wait their turn.

## GPU

Not built yet. whisper.cpp supports NVIDIA GPUs (CUDA) and others (Vulkan); a GPU image would
be another `Dockerfile` target with the same service, needing no change to the worker.

## Tested

On the build host with a synthetic track (spoken lines over a backing track): the lyrics image
alone (health, token check, recognition), and the whole path from the main image's ffmpeg over
the network to the service and back through the matching, where lines came out within 0.15 s.
Not tested with real singing or on the sites' own machines.

# Lyrics service

Automatic lyric sync runs whisper.cpp on each track an artist asks about. By default the worker
does it itself. To put that work on a faster machine, run the lyrics service there and point
the worker at it: in a container (below), or natively on an Apple-silicon Mac, where whisper
uses the GPU ([macos/](macos/README.md)).

```
worker ──(44.1 kHz stereo FLAC + lyrics prompt, bearer token)──> lyrics service
                                                                   ├─> separator (optional: vocals only)
                                                                   │     container: demucs.cpp
                                                                   │     Mac: sherpa-onnx + Spleeter
                                                                   └─> whisper-cli (Metal on a Mac)
       <──────── words heard, with start times, and whether the vocals were separated ─────────
```

The worker keeps everything else: the database, the bucket, the job queue, and matching the
words to lines. It converts the track with ffmpeg and sends it as 44.1 kHz stereo FLAC (about
25 MB for 4 minutes): separation needs the full rate and both channels. The service needs no
database, bucket or site settings, only its models and a shared token. One service can serve
both sites; only the active site sends work.

### Request format

`POST /v2/hear` takes the whole track (FLAC or WAV, up to 320 MB) and answers
`{"units": [...], "separation"?, "separationError"?, "gated"?}`. `POST /v1/hear`, the 16 kHz
speech file of earlier versions, still works (without separation) so an older worker keeps
working while the service is upgraded first. A worker of this version calling an older service
gets a clear error ("the lyrics service is older than this worker"): upgrade the service first,
or both together. `/healthz` also reports `"separation": "off" | "on" | "unavailable"`, and,
once the start-up warm-up has run, `"backend"`: what whisper computes on (`"MTL0 (Apple M6)"`
for a Mac's GPU, `"cpu"`).

## Images

Same repository as the application. `make push-lyrics` builds and pushes the lyrics image
(after `make push`, with the same `VERSION`):

| Tag | Notes |
| --- | --- |
| `<version>-lyrics`, `lyrics` | whisper.cpp with every x86-64 CPU variant, the best picked at start: AVX-512 on Zen 4 and recent Xeons, AVX2 on older CPUs. Also ffmpeg and demucs.cpp (AVX2). No models |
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
| `LYRICS_SYNC_ALLOW_FROM` | empty (any) | Networks allowed to send work, such as the worker's subnet `10.20.0.0/16`; others get 403. The machine itself always may |
| `LYRICS_SYNC_SEPARATION_MODEL` | empty (off) | The separation model; set, it separates the vocals first. See [Vocal separation](#vocal-separation) before turning it on |
| `LYRICS_SYNC_SEPARATOR` | empty (demucs.cpp) | Another separation program (contract in docs/configuration.md); the Mac uses `bin/separate` |
| `LYRICS_SYNC_SEPARATION_THREADS` | `LYRICS_SYNC_THREADS` | CPU threads for separation |
| `LYRICS_SYNC_SEPARATION_TIMEOUT` | `15m` | Past this, the full mix is heard instead |

On the worker **and** the web process (identical at both sites):

| Variable | Purpose |
| --- | --- |
| `LYRICS_SYNC_URL` | The service's address, such as `http://lyrics-node:8090`. Takes the place of `LYRICS_SYNC_MODEL` |
| `LYRICS_SYNC_TOKEN` | The same token (a secret) |

The worker checks the service's `/healthz` when it starts and logs a warning if it is not
ready. If the service is down when a job runs, the job is tried once more, then the artist is
told to try again later.

## Models

`small` (466 MiB, needs about 1 GiB while it runs) is the suggested default on a CPU. A faster
machine can afford `ggml-medium.bin` (1.5 GiB) or `ggml-large-v3-turbo.bin` (1.6 GiB), which
hear sung words better but take several times longer on a CPU. On a Mac's GPU `small` is
also the default: on a dense 3:39 song it placed more lines than `large-v3-turbo`, which fell
into repeating one line and heard little ([macos/](macos/README.md#measured-on-the-mac)). Their DTW presets (`medium`,
`large.v3.turbo`) are worked out from those file names. Models come from
`https://huggingface.co/ggerganov/whisper.cpp/resolve/main/<file>`.

## Running it

`docker-compose.yml` here is a stand-alone stack for the machine that runs the service.
`k8s.example.yaml` is a Deployment and Service for a chosen cluster node; it is not part of
`deploy/ranch`.

The service has no TLS of its own. Keep it on a private network or the site-to-site link, or
put it behind a TLS proxy and use an `https://` address. It accepts work only with the token,
and only from `LYRICS_SYNC_ALLOW_FROM` when that is set, and runs one recognition at a time;
others wait their turn. At start it hears a second of silence first (a few seconds; requests
wait for it), so the first artist after a restart does not pay for a cold start.

## Vocal separation

Off by default. With `LYRICS_SYNC_SEPARATION_MODEL` set, the service separates the vocals and
whisper hears them alone; words heard where the vocals are silent are dropped. If separation
fails or times out, the full mix is heard, the answer says so (`"separation": "full_mix"` and
why), and the worker records it on the request.

| Where | Separator | Code licence | Model licence |
| --- | --- | --- | --- |
| Mac ([macos/](macos/README.md)) | sherpa-onnx v2.0.4 `sherpa-onnx-offline-source-separation` | Apache-2.0 | Spleeter 2-stems: MIT according to its authors' paper (below) |
| Container images | demucs.cpp, commit `4edae49` | MIT | Demucs: **not cleared** for commercial use |

**Spleeter** (Mac). Checked 2026-12-23:

- The JOSS paper by Deezer's authors (Hennequin et al. 2020, doi:10.21105/joss.02154): "Spleeter
  … source code and pre-trained models are available on github and distributed under a MIT
  license", and "The models were trained on Deezer's internal datasets … it was not trained,
  validated or optimized in any way with musdb18 data". MIT allows commercial use.
- The repository (github.com/deezer/spleeter) says "The code of Spleeter is MIT-licensed"; it
  says nothing separate about the models, which are assets of its releases (v1.4.0
  `2stems.tar.gz`). Requests to confirm the models' licence (deezer/spleeter#898, #957, #959)
  have no answer from Deezer, which also sells a commercial "Spleeter Pro".
- The files the Mac uses are sherpa-onnx's ONNX conversion
  (github.com/k2-fsa/sherpa-onnx/releases/tag/source-separation-models, sha256 `e26401d9…`).
  sherpa-onnx (Apache-2.0) states no separate licence for the conversion.
- So Spleeter is the best-documented option found, but the grant is in a paper, not a licence
  file. The site's owner decides whether that is enough before turning it on.

**Demucs** (container images). The models demucs.cpp runs are converted Demucs weights, and
those are **not licensed for commercial use**:

- The Demucs README (github.com/adefossez/demucs#license, checked 2026-12-23): "Demucs code is
  released under the MIT license … The license of the weights is not clear: MusDB contains some
  data that were only usable for research purpose. … The 6 source variant of htdemucs was
  trained only on Meta internal dataset, which likely means CC-NC-BY license is applicable".
- Earlier, in facebookresearch/demucs issues #267, #327 and #508, the author called the weights
  research-only ("The model weights are not covered by the MIT license, and are provided only
  for scientific purposes").
- htdemucs was trained on MUSDB18-HQ, which is "provided for educational purposes only and the
  material contained in them should not be used for any commercial purpose"
  (zenodo.org/records/3338373).
- The `license: mit` tag on the converted files (huggingface.co/datasets/Retrobear/demucs.cpp)
  was added by whoever converted them; it cannot grant what the authors did not.

**Others checked and not used:**
- UVR / MDX-Net models (Voc_FT, Kim Vocal 2 and others; sherpa-onnx runs them too): no licence
  stated upstream. UVR's own catalogue lists `license: null`, and its LICENSE says "Models are
  not part of UVR: each model belongs to its authors". "MIT" tags on re-uploads cannot grant
  more than that.
- Core ML ports (a Mel-Band RoFormer marked MIT on Hugging Face, an SCNet Core ML port): their
  training data and the grant could not be verified.
- Python Demucs on PyTorch's Apple GPU (MPS) works but brings about 600 MB of PyTorch, needs
  exactly PyTorch 2.8.0 and torchaudio 2.8.0, and has the Demucs weight problem.

**Do not turn on demucs.cpp on a site that takes money.**

Models are not in the repository or the image. The Mac installer downloads Spleeter (above)
and checks its checksum. demucs.cpp models come from
`https://huggingface.co/datasets/Retrobear/demucs.cpp/resolve/main/<file>`
(`ggml-model-htdemucs-4s-f16.bin`, 84 MB), or are converted from the original checkpoints with
demucs.cpp's `scripts/convert-pth-to-ggml.py` (needs Python and PyTorch once).

## GPU

On an Apple-silicon Mac, the service runs natively with Homebrew's whisper.cpp, which uses Metal:
[macos/](macos/README.md). Containers on a Mac cannot reach the GPU.

No NVIDIA or Linux GPU image is built yet. whisper.cpp supports CUDA and Vulkan; such an image
would be another `Dockerfile` target with the same service, needing no change to the worker:
the worker sends the whole track and needs only the service's address and token, whatever the
service computes on.

## Tested

On the build host with a synthetic track (spoken lines over a backing track): the lyrics image
alone (health, token check, recognition), and the whole path from the main image's ffmpeg over
the network to the service and back through the matching, where lines came out within 0.15 s.
Not tested with real singing or on the sites' own machines.

The Mac build, on the build host (Linux, Ryzen 9 7945HX, 6 threads), since no Mac was reachable:
the darwin/arm64 binary cross-compiles and is signed ad hoc; the real service with the Mac's
`separate` script and sherpa-onnx's Linux build of the same version separated a 26-second song in
1.2 s and heard the vocals (a 3:55 track: 8.8 s, 1.9 GB peak memory for separation); requests
from outside `LYRICS_SYNC_ALLOW_FROM` got 403; `install.sh` ran end to end with stand-ins for
the macOS tools.

On the Mac itself (Apple M6, 16 GB, macOS 27.3.1, Homebrew whisper.cpp 1.9.6): `install.sh`,
`install.sh test` and `uninstall.sh`; whisper on Metal from SSH; the service started by hand,
warm-up and `/healthz` reporting `MTL0 (Apple M6)`; 403 for a caller outside the allowed
network; and Starship Phonk from the worker's client to the service. Results:
[macos/](macos/README.md#measured-on-the-mac). Not tested: launchd (it needs sudo) and the
other two songs.

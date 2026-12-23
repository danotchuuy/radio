# Lyrics service on an Apple-silicon Mac

The lyrics service (`radio -mode=lyrics`) runs natively on a Mac, with whisper.cpp on the GPU
(Metal) and, optionally, vocal separation before recognition. No Docker: containers on a Mac
cannot reach the GPU. It is written for a headless Mac mini at a site, managed over SSH, serving the worker
at the same site.

```
worker node (container) ──TCP 8090, FLAC + token──> Mac: ~/radio-lyrics/bin/radio -mode=lyrics
                                                     ├─> bin/separate ─> sherpa-onnx + Spleeter (optional)
                                                     └─> /opt/homebrew/bin/whisper-cli (Metal)
```

## What you need

- An Apple-silicon Mac with macOS, Homebrew at `/opt/homebrew`, and from it
  `brew install ffmpeg whisper-cpp` (Homebrew now calls the formula `whisper.cpp`; the old name
  still works). Xcode is not needed, and nothing is compiled on the Mac.
- An administrator account to run the service as. sudo is needed twice, once each: to install
  the launchd job, and to remove it. Everything else runs without it.
- FileVault off, or the service cannot start until someone unlocks the disk after a restart.
  Sleep prevented and restart after power loss turned on.
- The network: the worker must reach **TCP port 8090 on the Mac's LAN address** (from the
  worker node's subnet to the Mac). Give the Mac a fixed address (a DHCP reservation)
  and use that address in `LYRICS_SYNC_URL`. A container on the worker node may not resolve a LAN
  host name. The service has no TLS: it answers only the networks in `--allow-from` (and the
  Mac itself), and only requests with the token.

## Disk space

Everything goes in `~/radio-lyrics`:

| Part | Size |
| --- | --- |
| `bin/radio` | 20 MB |
| whisper model `ggml-small.bin` | 488 MB (`--model large-v3-turbo`: 1.6 GB) |
| with `--with-separation`: sherpa-onnx (two files) | 30 MB |
| with `--with-separation`: Spleeter 2-stems | 79 MB |
| logs | at most about 40 MB (two files of 20 MB) |

So about 0.6 GB with separation (1.7 GB with `large-v3-turbo`), plus Homebrew's ffmpeg and
whisper-cpp.

## Install

1. On a machine with the repository, build the bundle and copy it to the Mac:

   ```
   make lyrics-macos
   scp bin/radio-lyrics-macos-<version>.tar.gz <the Mac>:
   ```

2. On the Mac, over SSH:

   ```
   tar xzf radio-lyrics-macos-<version>.tar.gz
   cd radio-lyrics-macos
   ./install.sh --allow-from <worker subnet, such as 10.20.0.0/16>
   ```

   It checks Homebrew's programs and that `whisper-cli` has the options the service needs. It
   copies the programs, downloads the model (and with `--with-separation`, sherpa-onnx and
   Spleeter), checks each download's SHA-256, and writes the settings to
   `~/radio-lyrics/lyrics.env`, with a new token, mode 600. Add `--with-separation` to install
   vocal separation too; on the one song measured it made results worse (below), so it is
   not the default.

3. Run the two sudo commands it prints, once. sudo asks for the password:

   ```
   sudo install -m 644 -o root -g wheel ~/radio-lyrics/local.radio-lyrics.plist /Library/LaunchDaemons/local.radio-lyrics.plist
   sudo launchctl bootstrap system /Library/LaunchDaemons/local.radio-lyrics.plist
   ```

   This is a launchd **daemon**. It starts at boot with nobody logged in, runs as your account
   (not root), is restarted if it stops, and writes to `~/radio-lyrics/logs/lyrics.log`.

4. On the worker (and the web process) at the site, set the two values `install.sh` printed,
   and restart them:

   ```
   LYRICS_SYNC_URL=http://<the Mac's LAN address>:8090
   LYRICS_SYNC_TOKEN=<the token in ~/radio-lyrics/lyrics.env>
   ```

   Remove `LYRICS_SYNC_MODEL` from the worker; with `LYRICS_SYNC_URL` set it is not used. The
   worker and the Mac must run the same version: the worker sends the whole track to `/v2/hear`,
   which older services do not have.

## Check it

```
~/radio-lyrics/install.sh test     # from this SSH session: does whisper use Metal, how fast is separation
~/radio-lyrics/install.sh status   # is launchd running it, /healthz, the end of the log
```

`/healthz` says what the running service computes on. That is the answer to whether Metal
works from launchd:

```
curl -s http://127.0.0.1:8090/healthz
{"backend":"MTL0 (Apple M6)","busy":false,"ok":true,"separation":"on"}
```

`"backend":"cpu"` means whisper found no GPU. The log has the same, in the line
`lyrics: whisper warmed up`.

**Test after a restart with nobody logged in.** That is how the Mac runs at a site, and it is
not yet verified that Metal works for a daemon then:

```
sudo shutdown -r now
# wait two minutes, SSH in again
~/radio-lyrics/install.sh status
```

If `backend` is `MTL0 …`, Metal works from the daemon and nothing else is needed. If it is
`cpu`, use the fallback below.

## Fallback: a user agent with automatic login

Use this only if the daemon reports `"backend":"cpu"` after a restart with nobody logged in.
A launchd **agent** runs inside a logged-in user's session, which has full access to the GPU.

1. Turn on automatic login for this account, in System Settings › Users & Groups › Automatically
   log in as. Or over SSH: `sudo sysadminctl -autologin set -userName <you> -password -` (it asks
   for the password). Automatic login needs FileVault off.
2. Remove the daemon, once:
   `sudo launchctl bootout system/local.radio-lyrics && sudo rm /Library/LaunchDaemons/local.radio-lyrics.plist`
3. Restart the Mac so the account logs in. Then, from its bundle: `./install.sh --agent`. This
   needs no sudo; the agent goes in `~/Library/LaunchAgents`.

Trade-offs:
- Anyone at the Mac's keyboard and screen gets a logged-in desktop.
- The service starts only after the login, a few seconds later than a daemon.
- Logging out over Screen Sharing stops it until the next login.
- A full desktop session uses some memory.

## Update

Build a new bundle, copy it over and run its `install.sh` with no options:

```
tar xzf radio-lyrics-macos-<new version>.tar.gz && cd radio-lyrics-macos && ./install.sh
```

It replaces the programs and keeps `lyrics.env`, the token and the models. It then restarts
the service by stopping it; launchd starts it again. No sudo, unless the launchd definition
itself changed, in which case it prints the commands. Update the worker to the same version.
A recognition in progress finishes before the service stops (up to 2 minutes).

Settings: edit `~/radio-lyrics/lyrics.env`, then `~/radio-lyrics/install.sh restart`. They are
described in docs/configuration.md.

| Setting | Set by install.sh to |
| --- | --- |
| `LISTEN_ADDR` | `:8090` (`--port`) |
| `LYRICS_SYNC_ALLOW_FROM` | `--allow-from` |
| `LYRICS_SYNC_MODEL` | `~/radio-lyrics/models/ggml-small.bin` (`--model`) |
| `LYRICS_SYNC_THREADS` | the Mac's performance cores |
| `LYRICS_SYNC_SEPARATION_MODEL`, `LYRICS_SYNC_SEPARATOR` | Spleeter and `bin/separate` (`--with-separation`). Remove both lines to turn separation off |
| `LYRICS_SYNC_SEPARATION_PROVIDER` | `cpu`; `coreml` uses ONNX Runtime's Core ML provider. Compare both with `install.sh test` first |

## Uninstall

```
~/radio-lyrics/uninstall.sh               # prints the two sudo commands if the daemon is installed
sudo launchctl bootout system/local.radio-lyrics
sudo rm /Library/LaunchDaemons/local.radio-lyrics.plist
~/radio-lyrics/uninstall.sh               # removes ~/radio-lyrics (--keep-models keeps the models)
```

Homebrew's ffmpeg and whisper-cpp are left installed.

## Troubleshooting

| Symptom | Look at |
| --- | --- |
| `install.sh status` says not running | `~/radio-lyrics/logs/launchd.log` (launchd could not start `bin/run`) and `sudo launchctl print system/local.radio-lyrics` (the `last exit code`). Exit 78 means `lyrics.env` is missing. |
| The worker logs "the lyrics service is not ready" or times out | From the worker node: `curl http://<Mac>:8090/healthz`. No answer: a firewall between the subnets, the wrong address, or the macOS firewall (below). `403 forbidden`: the worker's address is not in `LYRICS_SYNC_ALLOW_FROM`. |
| `401` | The worker's `LYRICS_SYNC_TOKEN` differs from the Mac's `lyrics.env`. |
| `404` / "older than this worker" | The Mac runs an older version: update it. |
| macOS firewall on (System Settings › Network › Firewall) | Incoming connections to `bin/radio` must be allowed: `sudo /usr/libexec/ApplicationFirewall/socketfilterfw --add ~/radio-lyrics/bin/radio --unblockapp ~/radio-lyrics/bin/radio`. Each build is signed ad hoc, so repeat this after an update, or leave the firewall off and rely on the network and `LYRICS_SYNC_ALLOW_FROM`. |
| `"backend":"cpu"` | See the fallback above. `install.sh test` shows whether Metal works from SSH at all. |
| `"separation":"unavailable"` | `separationError` says why: usually a missing model or `sherpa-onnx` folder. Run `install.sh --with-separation` again. Syncs still work on the full mix. |
| Requests record `full_mix` | Separation failed or took longer than `LYRICS_SYNC_SEPARATION_TIMEOUT`. The log line `vocal separation failed` has the reason. |
| `whisper-cli has no --no-flash-attn option` | `brew upgrade whisper-cpp` (1.8 or later is needed). |
| Slow first sync after a restart | The service warms up at start (a few seconds; the log says `whisper warmed up`). Requests arriving earlier wait for it. |

## Decisions

- **whisper comes from Homebrew**, not from a build shipped here. Homebrew's whisper.cpp
  (1.9.6, bottled for Apple silicon) uses Metal, as the owner's test showed, and nothing needs
  compiling on a Mac without Xcode. The service runs it with `-nfa`, because flash attention, on
  by default, switches DTW off. `install.sh` refuses a `whisper-cli` without the options the
  service uses. The cost: a `brew upgrade` changes whisper under the service. The warm-up at
  start, `/healthz` and `install.sh test` show quickly if that breaks anything.
- **Separation, when installed, is sherpa-onnx with Spleeter 2-stems**, not Python Demucs:
  - sherpa-onnx's prebuilt arm64 program is signed and needs no Python. Only two of its files
    are kept, 30 MB, against about 600 MB for PyTorch.
  - Spleeter's authors publish its models under MIT and trained them on Deezer's own data. The
    Demucs weights are research-only. See deploy/lyrics/README.md#vocal-separation, including
    why the Spleeter grant still needs the owner's judgement.
  - It is fast on the M6: 3.5 s for a 3:39 song on the CPU. Core ML was no faster in
    `install.sh test`, so the CPU is the default.
  - But it is **not on by default**: on the song measured, Spleeter's vocals were heard worse
    than the full mix (below). Demucs' vocals did nearly as well as the full mix, so
    separation itself is not useless; Spleeter's quality is the limit.
- **Model: `small`**, not `large-v3-turbo`. On the song measured, `large-v3-turbo` with the
  lyrics prompt fell into repeating one line ("No more waiting time") and heard little, on the
  full mix and on Spleeter's vocals. `small` on the full mix placed the most lines, in 7.4 s.
  `-mc 0` (no conditioning on earlier text) rescued `large-v3-turbo` partly but made `small`
  worse, so it is not used.
- **Warm-up at start**: yes. It costs about a second on the M6, and it tells `/healthz` whether
  Metal is used.

## Measured on the Mac

Apple M6, 16 GB, macOS 27.3.1, Homebrew whisper.cpp 1.9.6 on Metal, 4 threads, 2026-12-23.
One song, Starship Phonk (3:39), with the lyrics from its own tags (61 lyric lines; the test
on the site counted 57, so its lyrics differed a little). Counted as the features doc does:
lines placed with confidence, marked Check, not placed. Each run goes through the worker's
matching. The first row went from the worker's client over the network to the service. The
others ran the same steps in one process.

| Audio heard | Model | Time | Confident | Check | Not placed |
| --- | --- | --- | --- | --- | --- |
| Spleeter vocals, via the service | large-v3-turbo | 18.0 s | 5 | 1 | 55 |
| Full mix | **small** | **7.4 s** | **50** | **6** | **5** |
| Full mix, CPU only (`-ng`) | small | 47.4 s | 49 | 8 | 4 |
| Full mix | large-v3-turbo | 7.3 s | 0 | 6 | 55 |
| Full mix, `-mc 0` | large-v3-turbo | 8.5 s | 34 | 5 | 22 |
| Spleeter vocals | small | 18.9 s | 25 | 24 | 12 |
| Spleeter vocals, `-mc 0` | large-v3-turbo | 13.9 s | 30 | 17 | 14 |
| Demucs vocals (the owner's earlier stem) | large-v3-turbo | 11.6 s | 45 | 10 | 6 |
| Demucs vocals | small | 12.1 s | 36 | 20 | 5 |

Repeated runs gave the same counts. Peak memory: whisper `small` 1.0 GB, `large-v3-turbo`
2.1 GB, Spleeter 1.9 GB. The earlier result on the test instance (small, full mix, CPU: 14
confident, 29 Check, 14 not placed) is not explained by CPU against GPU (row 3); the lyrics
used there may differ. Not measured: "Bah Humbug, Baby" and "I Finally Broke the Internet"
(not on the Mac), and launchd.

## Not tested

- launchd: the daemon, and whether Metal works for it after a restart with nobody logged in.
  Both need sudo. Use the steps in "Check it" above.
- The other two test songs.

Tested on the Mac:
- `install.sh` (first install and update), `install.sh test` and `uninstall.sh`;
- whisper on Metal from SSH;
- the service started by hand, with its warm-up and `/healthz` reporting `MTL0 (Apple M6)`;
- 403 for a caller outside the allowed network;
- Starship Phonk from the worker's client to the service (above).

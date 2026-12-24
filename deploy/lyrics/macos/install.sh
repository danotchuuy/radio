#!/bin/sh
# Installs or updates the lyrics service (radio -mode=lyrics) on an
# Apple-silicon Mac, so that whisper runs on the GPU (Metal). Run it over SSH
# as the account the service will run as, from the unpacked bundle that
# `make lyrics-macos` builds. It needs no sudo: where launchd needs root it
# prints the commands for the owner to run once. See README.md next to it.
#
#   ./install.sh --allow-from 10.20.0.0/16 [options]   install, or update
#   ./install.sh status      is it running, what does /healthz say, the log
#   ./install.sh test        is Metal used, how fast is separation (from SSH)
#   ./install.sh restart     restart the service (after editing lyrics.env)
#
# Options (install):
#   --allow-from LIST    networks allowed to send work, comma-separated, such
#                        as the worker's subnet (required the first time)
#   --port N             port to listen on (default 8090)
#   --model NAME         whisper model: small (default), large-v3-turbo,
#                        large-v3-turbo-q5_0 or large-v3-turbo-q8_0
#   --with-separation    also install vocal separation (sherpa-onnx and
#                        Spleeter, about 110 MB) and turn it on
#   --agent              install as a user agent instead of a daemon (only
#                        if Metal does not work from the daemon; needs
#                        automatic login, see README.md)
set -eu

LABEL=local.radio-lyrics
DIR="$HOME/radio-lyrics"
SRC=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
BREW=/opt/homebrew/bin
DAEMON_PLIST=/Library/LaunchDaemons/$LABEL.plist
AGENT_PLIST="$HOME/Library/LaunchAgents/$LABEL.plist"
PATH="$BREW:/usr/bin:/bin:/usr/sbin:/sbin"
export PATH

# Pinned downloads, with their published SHA-256.
WHISPER_MODELS=https://huggingface.co/ggerganov/whisper.cpp/resolve/main
SHERPA_VERSION=2.0.4
SHERPA_URL=https://github.com/k2-fsa/sherpa-onnx/releases/download/v$SHERPA_VERSION/sherpa-onnx-v$SHERPA_VERSION-osx-arm64-shared-no-tts.tar.bz2
SHERPA_SHA=3cc8adbcccd438e6246c830ad27dff1bae7606fe83353a0af513b4c920dda824
SPLEETER_URL=https://github.com/k2-fsa/sherpa-onnx/releases/download/source-separation-models/sherpa-onnx-spleeter-2stems.tar.bz2
SPLEETER_SHA=e26401d9c1801f43c0229731d78d32c2e80085e3aceedeb25f29d2de5fa68ca2

model_sha() {
	case "$1" in
	large-v3-turbo) echo 1fc70f774d38eb169993ac391eea357ef47c88757ef72ee5943879b7e8e2bc69 ;;
	large-v3-turbo-q5_0) echo 394221709cd5ad1f40c46e6031ca61bce88931e6e088c188294c6d5a55ffa7e2 ;;
	large-v3-turbo-q8_0) echo 317eb69c11673c9de1e1f0d459b253999804ec71ac4c23c17ecf5fbe24e259a1 ;;
	small) echo 1be3a9b2063867b937e64e2ec7483364a79917e157fa98c5d94b5c1fffea987b ;;
	*) return 1 ;;
	esac
}

say() { printf '%s\n' "$*"; }
fail() {
	printf 'install.sh: %s\n' "$*" >&2
	exit 1
}

# env_get KEY: the value of KEY in lyrics.env, or nothing.
env_get() {
	[ -f "$DIR/lyrics.env" ] || return 0
	sed -n "s/^$1=//p" "$DIR/lyrics.env" | tail -n 1 | sed "s/^'\(.*\)'\$/\1/"
}

# env_set KEY VALUE: set KEY in lyrics.env, keeping every other line.
env_set() {
	tmp="$DIR/lyrics.env.tmp"
	grep -v "^$1=" "$DIR/lyrics.env" >"$tmp" || true
	printf "%s='%s'\n" "$1" "$2" >>"$tmp"
	chmod 600 "$tmp"
	mv -f "$tmp" "$DIR/lyrics.env"
}

# fetch URL SHA256 FILE: download unless FILE is there with that checksum.
fetch() {
	if [ -f "$3" ] && [ "$(shasum -a 256 "$3" | cut -d' ' -f1)" = "$2" ]; then
		return 0
	fi
	say "downloading $(basename "$1")"
	curl -fL --retry 3 --progress-bar -o "$3.part" "$1"
	got=$(shasum -a 256 "$3.part" | cut -d' ' -f1)
	if [ "$got" != "$2" ]; then
		rm -f "$3.part"
		fail "$(basename "$1") has checksum $got, expected $2"
	fi
	mv -f "$3.part" "$3"
}

service_pid() { pgrep -U "$(id -u)" -f "$DIR/bin/radio -mode=lyrics" 2>/dev/null | head -n 1; }

port() { p=$(env_get LISTEN_ADDR); p=${p##*:}; echo "${p:-8090}"; }

health() { curl -s --max-time 5 "http://127.0.0.1:$(port)/healthz" || true; }

# restart: stop the running service; launchd starts it again (KeepAlive).
# A recognition in progress is allowed to finish first.
restart() {
	pid=$(service_pid)
	if [ -z "$pid" ]; then
		say "the service is not running; launchd starts it once it is loaded (see above)"
		return 0
	fi
	kill -TERM "$pid"
	say "stopping the service (pid $pid); launchd starts it again"
	i=0
	while kill -0 "$pid" 2>/dev/null && [ $i -lt 150 ]; do
		sleep 1
		i=$((i + 1))
	done
	i=0
	while [ -z "$(service_pid)" ] && [ $i -lt 30 ]; do
		sleep 1
		i=$((i + 1))
	done
	if [ -n "$(service_pid)" ]; then say "started again (pid $(service_pid))"; else say "it has not started again yet: ./install.sh status"; fi
}

status() {
	pid=$(service_pid)
	if [ -n "$pid" ]; then say "running, pid $pid"; else say "not running"; fi
	if [ -f "$DAEMON_PLIST" ]; then say "launchd: daemon $DAEMON_PLIST"; fi
	if [ -f "$AGENT_PLIST" ]; then say "launchd: user agent $AGENT_PLIST"; fi
	say "health: $(health)"
	say "log ($DIR/logs/lyrics.log):"
	tail -n 15 "$DIR/logs/lyrics.log" 2>/dev/null || true
	if [ -s "$DIR/logs/launchd.log" ]; then
		say "launchd's own log ($DIR/logs/launchd.log):"
		tail -n 5 "$DIR/logs/launchd.log"
	fi
}

# test: what whisper computes on and how long separation takes, run from
# this SSH session (the service reports the same from launchd in /healthz).
selftest() {
	[ -f "$DIR/lyrics.env" ] || fail "not installed yet"
	t=$(mktemp -d "$DIR/tmp/test.XXXXXX")
	trap 'rm -rf "$t"' EXIT
	model=$(env_get LYRICS_SYNC_MODEL)
	ffmpeg -v error -f lavfi -i anullsrc=r=16000:cl=mono -t 1 -c:a pcm_s16le "$t/silence.wav"
	start=$(date +%s)
	whisper-cli -m "$model" -f "$t/silence.wav" -nfa -of "$t/out" >"$t/whisper.log" 2>&1 || {
		tail -n 5 "$t/whisper.log"
		fail "whisper-cli failed"
	}
	# (macOS sed has no \| alternation; grep -E does.)
	backend=$(grep -oE 'whisper_backend_init_gpu: (using [^ ]+ backend|no GPU found)' "$t/whisper.log" | head -n 1 | sed 's/^whisper_backend_init_gpu: //')
	device=$(sed -n 's/.*ggml_metal_init: picking default device: //p' "$t/whisper.log" | head -n 1)
	if [ -n "$device" ]; then backend="$backend ($device)"; fi
	say "whisper: ${backend:-the log does not say} ($(($(date +%s) - start)) s including loading the model)"
	if [ -n "$(env_get LYRICS_SYNC_SEPARATION_MODEL)" ]; then
		ffmpeg -v error -f lavfi -i "sine=f=220:d=60" -f lavfi -i "sine=f=330:d=60" -filter_complex amerge=inputs=2 \
			-ar 44100 -c:a pcm_s16le "$t/music.wav"
		for provider in cpu coreml; do
			start=$(date +%s)
			if (cd "$t" && LYRICS_SYNC_SEPARATION_PROVIDER=$provider RADIO_SEPARATION_THREADS=$(env_get LYRICS_SYNC_THREADS) \
				"$DIR/bin/separate" "$(env_get LYRICS_SYNC_SEPARATION_MODEL)" "$t/music.wav" "$t/vocals.wav"); then
				say "separation, $provider: $(($(date +%s) - start)) s for 60 s of audio"
			else
				say "separation, $provider: failed (above)"
			fi
		done
	fi
	say "health: $(health)"
}

ALLOW_FROM=
PORT=
MODEL=
WITH_SEPARATION=
AGENT=
case "${1:-}" in
status)
	status
	exit 0
	;;
test)
	selftest
	exit 0
	;;
restart)
	restart
	exit 0
	;;
-h | --help)
	sed -n '2,25p' "$0"
	exit 0
	;;
esac
while [ $# -gt 0 ]; do
	case "$1" in
	--allow-from)
		ALLOW_FROM=${2:?--allow-from needs a list}
		shift
		;;
	--port)
		PORT=${2:?--port needs a number}
		shift
		;;
	--model)
		MODEL=${2:?--model needs a name}
		shift
		;;
	--with-separation) WITH_SEPARATION=1 ;;
	--agent) AGENT=1 ;;
	*) fail "unknown option $1 (./install.sh --help)" ;;
	esac
	shift
done

# 1. This Mac and Homebrew's programs.
[ "$(uname -s)" = Darwin ] && [ "$(uname -m)" = arm64 ] || fail "this is for an Apple-silicon Mac"
[ "$(id -u)" -ne 0 ] || fail "run this as the account the service runs as, not as root"
[ -x "$SRC/bin/radio" ] || fail "run this from the bundle that 'make lyrics-macos' builds (bin/radio is missing)"
for p in ffmpeg whisper-cli; do
	[ -x "$BREW/$p" ] || fail "$BREW/$p is missing: brew install ffmpeg whisper-cpp"
done
help=$(whisper-cli --help 2>&1 || true)
for flag in --no-flash-attn --output-json-full --dtw --prompt; do
	case "$help" in
	*"$flag"*) ;;
	*) fail "Homebrew's whisper-cli has no $flag option; the service needs whisper.cpp 1.8 or later (brew upgrade whisper-cpp)" ;;
	esac
done

mkdir -p "$DIR/bin" "$DIR/models" "$DIR/logs" "$DIR/tmp"
chmod 700 "$DIR"
FIRST=
[ -f "$DIR/lyrics.env" ] || FIRST=1
if [ -n "$FIRST" ] && [ -z "$ALLOW_FROM" ]; then
	fail "--allow-from is required the first time: the worker's network, such as 10.20.0.0/16"
fi

# 2. The programs. Replaced by renaming, so a running copy is not changed
# under it.
for f in radio run separate; do
	cp "$SRC/bin/$f" "$DIR/bin/.$f.new"
	chmod 755 "$DIR/bin/.$f.new"
	mv -f "$DIR/bin/.$f.new" "$DIR/bin/$f"
done
if [ "$SRC" != "$DIR" ]; then
	cp "$SRC/install.sh" "$SRC/uninstall.sh" "$DIR/"
	if [ -f "$SRC/VERSION" ]; then cp "$SRC/VERSION" "$DIR/VERSION"; fi
fi

# 3. The whisper model.
if [ -z "$MODEL" ]; then
	current=$(env_get LYRICS_SYNC_MODEL)
	MODEL=$(basename "${current:-ggml-small.bin}" .bin)
	MODEL=${MODEL#ggml-}
fi
sha=$(model_sha "$MODEL") || fail "unknown model $MODEL (small, large-v3-turbo, large-v3-turbo-q5_0 or large-v3-turbo-q8_0)"
fetch "$WHISPER_MODELS/ggml-$MODEL.bin" "$sha" "$DIR/models/ggml-$MODEL.bin"

# 4. Vocal separation: only sherpa-onnx's separation program and the ONNX
# Runtime library it loads are kept (about 30 MB of the 104 MB download).
if [ -n "$WITH_SEPARATION" ]; then
	fetch "$SHERPA_URL" "$SHERPA_SHA" "$DIR/tmp/sherpa-onnx.tar.bz2"
	top=sherpa-onnx-v$SHERPA_VERSION-osx-arm64-shared-no-tts
	rm -rf "$DIR/tmp/sherpa" && mkdir -p "$DIR/tmp/sherpa"
	tar -xjf "$DIR/tmp/sherpa-onnx.tar.bz2" -C "$DIR/tmp/sherpa" \
		"$top/bin/sherpa-onnx-offline-source-separation" "$top/lib/libonnxruntime.dylib"
	rm -rf "$DIR/sherpa-onnx"
	mv "$DIR/tmp/sherpa/$top" "$DIR/sherpa-onnx"
	rm -rf "$DIR/tmp/sherpa" "$DIR/tmp/sherpa-onnx.tar.bz2"
	fetch "$SPLEETER_URL" "$SPLEETER_SHA" "$DIR/tmp/spleeter.tar.bz2"
	rm -rf "$DIR/models/spleeter-2stems"
	mkdir -p "$DIR/models/spleeter-2stems"
	tar -xjf "$DIR/tmp/spleeter.tar.bz2" -C "$DIR/models/spleeter-2stems" --strip-components 1
	rm -f "$DIR/tmp/spleeter.tar.bz2"
fi

# 5. Settings. Written once; later runs change only what their options say.
if [ -n "$FIRST" ]; then
	umask 077
	cat >"$DIR/lyrics.env" <<EOF
# Settings of the lyrics service (docs/configuration.md). After a change:
#   ~/radio-lyrics/install.sh restart
LISTEN_ADDR=':8090'
LYRICS_SYNC_TOKEN='$(openssl rand -hex 32)'
LYRICS_SYNC_MODEL='$DIR/models/ggml-$MODEL.bin'
LYRICS_SYNC_THREADS='$(sysctl -n hw.perflevel0.physicalcpu 2>/dev/null || echo 4)'
WHISPER_PATH='$BREW/whisper-cli'
FFMPEG_PATH='$BREW/ffmpeg'
EOF
	umask 022
fi
[ -n "$ALLOW_FROM" ] && env_set LYRICS_SYNC_ALLOW_FROM "$ALLOW_FROM"
[ -n "$PORT" ] && env_set LISTEN_ADDR ":$PORT"
env_set LYRICS_SYNC_MODEL "$DIR/models/ggml-$MODEL.bin"
if [ -n "$WITH_SEPARATION" ]; then
	env_set LYRICS_SYNC_SEPARATION_MODEL "$DIR/models/spleeter-2stems"
	env_set LYRICS_SYNC_SEPARATOR "$DIR/bin/separate"
	[ -n "$(env_get LYRICS_SYNC_SEPARATION_PROVIDER)" ] || env_set LYRICS_SYNC_SEPARATION_PROVIDER cpu
fi

# 6. The launchd job. A daemon starts at boot with nobody logged in; it runs
# as this account (UserName), never as root.
plist="$DIR/$LABEL.plist"
{
	cat <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>$LABEL</string>
EOF
	if [ -z "$AGENT" ]; then
		cat <<EOF
	<key>UserName</key>
	<string>$(id -un)</string>
	<key>GroupName</key>
	<string>$(id -gn)</string>
EOF
	fi
	cat <<EOF
	<key>ProgramArguments</key>
	<array>
		<string>$DIR/bin/run</string>
	</array>
	<key>WorkingDirectory</key>
	<string>$DIR</string>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>ThrottleInterval</key>
	<integer>10</integer>
	<key>ProcessType</key>
	<string>Standard</string>
	<key>StandardOutPath</key>
	<string>$DIR/logs/launchd.log</string>
	<key>StandardErrorPath</key>
	<string>$DIR/logs/launchd.log</string>
</dict>
</plist>
EOF
} >"$plist"
plutil -lint -s "$plist" || fail "the launchd definition $plist is not valid"
touch "$DIR/logs/launchd.log" "$DIR/logs/lyrics.log"

say ""
say "Installed in $DIR ($(du -sh "$DIR" | cut -f1)), version $(cut -d' ' -f1 "$DIR/VERSION" 2>/dev/null || echo unknown)."

if [ -n "$AGENT" ]; then
	mkdir -p "$HOME/Library/LaunchAgents"
	if [ -f "$AGENT_PLIST" ] && cmp -s "$plist" "$AGENT_PLIST"; then
		restart
	else
		launchctl bootout "gui/$(id -u)/$LABEL" 2>/dev/null || true
		cp "$plist" "$AGENT_PLIST"
		launchctl bootstrap "gui/$(id -u)" "$AGENT_PLIST" ||
			fail "could not load the user agent: is this account logged in at the Mac (automatic login)? See README.md"
		say "loaded the user agent $AGENT_PLIST"
	fi
elif [ -f "$DAEMON_PLIST" ] && cmp -s "$plist" "$DAEMON_PLIST"; then
	restart
else
	if [ -f "$DAEMON_PLIST" ]; then
		say ""
		say "The launchd definition changed. Run these once (sudo asks for your password):"
		say ""
		say "  sudo launchctl bootout system/$LABEL"
	else
		say ""
		say "To start the service now and at every boot, run these once (sudo asks for your password):"
		say ""
	fi
	say "  sudo install -m 644 -o root -g wheel $plist $DAEMON_PLIST"
	say "  sudo launchctl bootstrap system $DAEMON_PLIST"
	say ""
	say "Updates after that need no sudo: run the new bundle's install.sh."
fi

if [ -n "$FIRST" ]; then
	# The address of the interface the default route uses (en0 is not always it).
	ifc=$(route -n get default 2>/dev/null | sed -n 's/.*interface: //p')
	ip=$(ipconfig getifaddr "${ifc:-en0}" 2>/dev/null || true)
	ip=${ip:-"<this Mac's LAN address>"}
	say ""
	say "Set these on the worker and the web process, then restart them:"
	say ""
	say "  LYRICS_SYNC_URL=http://$ip:$(port)"
	say "  LYRICS_SYNC_TOKEN=$(env_get LYRICS_SYNC_TOKEN)"
	say ""
	say "The worker must reach TCP port $(port) on $ip. The token is also in $DIR/lyrics.env."
fi
say ""
say "Check it: ./install.sh test (Metal and separation from this session), then ./install.sh status once launchd runs it."

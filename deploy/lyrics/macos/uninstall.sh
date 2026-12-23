#!/bin/sh
# Removes the lyrics service from this Mac. Run it as the account that
# installed it, over SSH. Taking the launchd job away needs sudo; this script
# prints those two commands for the owner, then removes everything else.
#
#   ./uninstall.sh               stop, then remove ~/radio-lyrics (models too)
#   ./uninstall.sh --keep-models keep ~/radio-lyrics/models for a reinstall
set -eu

LABEL=local.radio-lyrics
DIR="$HOME/radio-lyrics"
DAEMON=/Library/LaunchDaemons/$LABEL.plist
AGENT="$HOME/Library/LaunchAgents/$LABEL.plist"
KEEP_MODELS=

for a in "$@"; do
	case "$a" in
	--keep-models) KEEP_MODELS=1 ;;
	-h | --help)
		sed -n '2,8p' "$0"
		exit 0
		;;
	*)
		echo "unknown option: $a" >&2
		exit 2
		;;
	esac
done

# The user agent (the fallback set-up) needs no sudo.
if [ -f "$AGENT" ]; then
	launchctl bootout "gui/$(id -u)/$LABEL" 2>/dev/null || true
	rm -f "$AGENT"
	echo "removed the user agent $AGENT"
fi

if [ -f "$DAEMON" ]; then
	cat <<EOF

The launchd daemon is still installed. Run these two commands once (sudo asks
for your password), then run this script again to remove the files:

  sudo launchctl bootout system/$LABEL
  sudo rm $DAEMON

EOF
	exit 1
fi

if [ -d "$DIR" ]; then
	if [ -n "$KEEP_MODELS" ] && [ -d "$DIR/models" ]; then
		find "$DIR" -mindepth 1 -maxdepth 1 ! -name models -exec rm -rf {} +
		echo "removed $DIR except $DIR/models"
	else
		rm -rf "$DIR"
		echo "removed $DIR"
	fi
fi
echo "The lyrics service is uninstalled. Homebrew's ffmpeg and whisper-cpp were left in place (brew uninstall them if nothing else uses them)."

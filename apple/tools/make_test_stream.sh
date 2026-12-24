#!/bin/sh
# Makes an AES-128 encrypted HLS test stream the way internal/media/transcode.go does:
# MPEG-TS segments seg_NNNNN.ts with AAC-LC audio, 6-second segments, the key at the
# relative URI "key", a VOD playlist index.m3u8. The audio is a tone that changes pitch every
# 10 seconds, so a seek can be heard and checked.
#   make_test_stream.sh OUTDIR [SECONDS]
set -eu
out=$1
secs=${2:-180}
mkdir -p "$out"
openssl rand 16 > "$out/key"
printf 'key\n%s\n' "$out/key" > "$out/keyinfo"
ffmpeg -hide_banner -nostdin -loglevel error -y \
  -f lavfi -i "aevalsrc='0.3*sin(2*PI*(220+40*floor(t/10))*t)':s=44100:d=$secs" \
  -c:a aac -b:a 160k -ar 44100 -ac 2 \
  -f hls -hls_time 6 -hls_playlist_type vod -hls_list_size 0 -hls_segment_type mpegts \
  -hls_key_info_file "$out/keyinfo" \
  -hls_segment_filename "$out/seg_%05d.ts" "$out/index.m3u8"
rm "$out/keyinfo"
echo "made $(ls "$out" | grep -c '^seg_') segments in $out"

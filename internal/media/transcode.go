package media

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Output of one conversion, all inside the output directory.
const (
	playlistName   = "index.m3u8"
	keyName        = "key" // also the key URI written into the playlist
	segmentPattern = "seg_%05d.ts"
	previewName    = "preview.mp3"

	// Standard quality only (design: 128 to 192 kbps).
	hlsAudioBitrate     = "160k"
	previewAudioBitrate = "128k"
	hlsSegmentSeconds   = 6
	previewSeconds      = 30
	sampleRate          = "44100"
)

// Transcoder turns an uploaded master into the streaming files.
type Transcoder interface {
	// Transcode reads src and writes into outDir: index.m3u8, AES-128
	// encrypted seg_NNNNN.ts segments and preview.mp3. key is the 16-byte
	// segment key. It returns the track's duration.
	Transcode(ctx context.Context, src, outDir string, key []byte) (time.Duration, error)
}

// errUnusableSource marks a failure caused by the uploaded file itself, which
// retrying cannot fix.
var errUnusableSource = errors.New("media: the uploaded file could not be converted")

// ffmpegArgs builds the single ffmpeg invocation that produces both outputs.
//
// HLS output: MPEG-TS segments with AAC-LC audio. MPEG-TS rather than fMP4
// because ffmpeg's hls muxer only applies AES-128 whole-segment encryption to
// MPEG-TS segments, and hls.js decrypts and plays those in every browser with
// Media Source Extensions. The playlist refers to the key by the relative URI
// "key", so it resolves next to the playlist behind the edge Worker.
//
// keyInfoPath is ffmpeg's key info file: the key URI, then the path of the
// key file. With no IV line ffmpeg encrypts every segment with an all-zero IV
// and says so in the playlist's single EXT-X-KEY line, which is fine here: the
// key is random per track and each segment's plaintext differs.
func ffmpegArgs(src, outDir, keyInfoPath string) []string {
	return []string{
		"-hide_banner", "-nostdin", "-loglevel", "error", "-y",
		"-i", src,

		// Output 1: encrypted HLS.
		"-map", "0:a:0", "-vn", "-sn", "-dn",
		"-map_metadata", "-1",
		"-c:a", "aac", "-b:a", hlsAudioBitrate, "-ar", sampleRate, "-ac", "2",
		"-f", "hls",
		"-hls_time", strconv.Itoa(hlsSegmentSeconds),
		"-hls_playlist_type", "vod",
		"-hls_list_size", "0",
		"-hls_segment_type", "mpegts",
		"-hls_key_info_file", keyInfoPath,
		"-hls_segment_filename", filepath.Join(outDir, segmentPattern),
		filepath.Join(outDir, playlistName),

		// Output 2: the public 30-second preview, faded out over the last second.
		"-map", "0:a:0", "-vn", "-sn", "-dn",
		"-map_metadata", "-1",
		"-t", strconv.Itoa(previewSeconds),
		"-af", fmt.Sprintf("afade=t=out:st=%d:d=1", previewSeconds-1),
		"-c:a", "libmp3lame", "-b:a", previewAudioBitrate, "-ar", sampleRate, "-ac", "2",
		"-f", "mp3",
		filepath.Join(outDir, previewName),
	}
}

// keyInfoFile is the content of ffmpeg's -hls_key_info_file.
func keyInfoFile(keyPath string) string {
	return keyName + "\n" + keyPath + "\n"
}

// playlistDuration sums the #EXTINF durations of a media playlist. ffmpeg
// writes the real length of every segment, so this is the track's duration
// without needing ffprobe.
func playlistDuration(playlist []byte) (time.Duration, error) {
	var total float64
	var segments int
	sc := bufio.NewScanner(bytes.NewReader(playlist))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		rest, ok := strings.CutPrefix(line, "#EXTINF:")
		if !ok {
			continue
		}
		num, _, _ := strings.Cut(rest, ",")
		secs, err := strconv.ParseFloat(strings.TrimSpace(num), 64)
		if err != nil || secs < 0 {
			return 0, fmt.Errorf("media: bad EXTINF line %q", line)
		}
		total += secs
		segments++
	}
	if err := sc.Err(); err != nil {
		return 0, err
	}
	if segments == 0 || total <= 0 {
		return 0, errors.New("media: playlist has no segments")
	}
	return time.Duration(total * float64(time.Second)), nil
}

// ffmpegTranscoder runs the ffmpeg binary at Path.
type ffmpegTranscoder struct {
	Path string
}

func (f ffmpegTranscoder) Transcode(ctx context.Context, src, outDir string, key []byte) (time.Duration, error) {
	if len(key) != 16 {
		return 0, errors.New("media: the segment key must be 16 bytes")
	}
	// The key and key info files sit beside the outputs; only the playlist,
	// segments and preview are uploaded from here (the key is uploaded from
	// memory), and the whole directory is removed by the caller.
	keyPath := filepath.Join(outDir, "enc.key")
	keyInfoPath := filepath.Join(outDir, "enc.keyinfo")
	if err := os.WriteFile(keyPath, key, 0o600); err != nil {
		return 0, err
	}
	if err := os.WriteFile(keyInfoPath, []byte(keyInfoFile(keyPath)), 0o600); err != nil {
		return 0, err
	}

	cmd := exec.CommandContext(ctx, f.Path, ffmpegArgs(src, outDir, keyInfoPath)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			// ffmpeg ran and rejected the input: the upload is the problem.
			return 0, fmt.Errorf("%w: %s", errUnusableSource, lastLines(stderr.String(), 3))
		}
		// ffmpeg could not be started at all: a deployment problem, retry later.
		return 0, fmt.Errorf("media: run ffmpeg: %w", err)
	}

	playlist, err := os.ReadFile(filepath.Join(outDir, playlistName))
	if err != nil {
		return 0, fmt.Errorf("%w: no playlist was written", errUnusableSource)
	}
	if !bytes.Contains(playlist, []byte(`METHOD=AES-128,URI="`+keyName+`"`)) {
		// Never publish a playlist that is not encrypted with our key URI.
		return 0, errors.New("media: ffmpeg wrote a playlist without the expected AES-128 key line")
	}
	d, err := playlistDuration(playlist)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", errUnusableSource, err)
	}
	return d, nil
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}

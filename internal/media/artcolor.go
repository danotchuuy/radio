package media

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"io"
	"math"

	// Decoders for the accepted artwork formats (see imageTypes).
	_ "image/jpeg"
	_ "image/png"

	_ "golang.org/x/image/webp"
)

// Cover art colour: one representative colour per piece of artwork, stored
// next to its key so pages can be tinted by the cover.
//
// The rule: sample a grid of artColorGrid x artColorGrid pixels, drop
// transparent ones, and put every remaining pixel that is not near-white,
// near-black or near-grey into a bucket by hue, saturation and lightness.
// Each pixel adds its saturation to its bucket's weight (so a bucket weighs
// pixel count x saturation), and the heaviest bucket wins; the colour is the
// mean of that bucket's pixels. A cover with too few colourful pixels to
// matter is essentially greyscale, and gets the mean of all its pixels
// instead. Everything is a fixed sequence of float operations over a fixed
// sample, so the same image always gives the same colour.

const (
	artColorGrid = 64
	// Refuse to decode images larger than this on either side, or with more
	// pixels in all, before allocating anything: a small file can declare
	// a huge image (a decompression bomb).
	maxArtSide   = 8000
	maxArtPixels = 8000 * 8000

	// Bucket counts: 10-degree hues, and four bands each of saturation and
	// lightness.
	hueBuckets   = 36
	satBuckets   = 4
	lightBuckets = 4

	// A pixel is left out of the vibrant buckets when it is this dark, this
	// light, or this unsaturated.
	minLight  = 0.10
	maxLight  = 0.92
	minSat    = 0.20
	minChroma = 0.10 // max-min of the channels, 0..1: tells real colour from tinted grey

	// The share of opaque samples that must be vibrant for the cover to count
	// as coloured.
	minVibrantShare = 0.01
)

var errArtTooLarge = errors.New("media: artwork dimensions are too large")

// artworkColor returns a representative colour of an image (JPEG, PNG or
// WebP) as lowercase "#rrggbb". It reads at most maxImageBytes.
func artworkColor(r io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxImageBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxImageBytes {
		return "", errors.New("media: artwork is larger than the image limit")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return "", fmt.Errorf("media: artwork header: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return "", errors.New("media: artwork has no pixels")
	}
	if cfg.Width > maxArtSide || cfg.Height > maxArtSide || int64(cfg.Width)*int64(cfg.Height) > maxArtPixels {
		return "", errArtTooLarge
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return "", fmt.Errorf("media: artwork: %w", err)
	}
	return dominantColor(img)
}

type colorBucket struct {
	weight  float64 // sum of saturation
	r, g, b float64 // sums of the channels, 0..255
	count   int
}

func dominantColor(img image.Image) (string, error) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return "", errors.New("media: artwork has no pixels")
	}

	var buckets [hueBuckets * satBuckets * lightBuckets]colorBucket
	var sumR, sumG, sumB float64
	opaque, vibrant := 0, 0

	for gy := 0; gy < artColorGrid; gy++ {
		// The centre of each grid cell; a small image repeats pixels.
		y := b.Min.Y + (2*gy+1)*h/(2*artColorGrid)
		for gx := 0; gx < artColorGrid; gx++ {
			x := b.Min.X + (2*gx+1)*w/(2*artColorGrid)
			r16, g16, b16, a16 := img.At(x, y).RGBA()
			if a16 < 0x8000 {
				continue // mostly transparent
			}
			// Undo alpha premultiplication so a half-transparent pixel keeps its colour.
			r := float64(r16) * 255 / float64(a16)
			g := float64(g16) * 255 / float64(a16)
			bl := float64(b16) * 255 / float64(a16)
			opaque++
			sumR, sumG, sumB = sumR+r, sumG+g, sumB+bl

			hue, sat, light, chroma := hsl(r/255, g/255, bl/255)
			if light < minLight || light > maxLight || sat < minSat || chroma < minChroma {
				continue
			}
			vibrant++
			hi := min(int(hue/360*hueBuckets), hueBuckets-1)
			si := min(int((sat-minSat)/(1-minSat)*satBuckets), satBuckets-1)
			li := min(int((light-minLight)/(maxLight-minLight)*lightBuckets), lightBuckets-1)
			k := &buckets[(hi*satBuckets+si)*lightBuckets+li]
			k.weight += sat
			k.r, k.g, k.b = k.r+r, k.g+g, k.b+bl
			k.count++
		}
	}
	if opaque == 0 {
		return "", errors.New("media: artwork is transparent")
	}
	if float64(vibrant) < minVibrantShare*float64(opaque) {
		n := float64(opaque)
		return hexColor(sumR/n, sumG/n, sumB/n), nil
	}
	best := -1
	for i := range buckets {
		// Strictly greater: ties go to the lowest bucket, deterministically.
		if buckets[i].count > 0 && (best < 0 || buckets[i].weight > buckets[best].weight) {
			best = i
		}
	}
	k := buckets[best]
	n := float64(k.count)
	return hexColor(k.r/n, k.g/n, k.b/n), nil
}

// hsl converts channels in 0..1 to hue in degrees [0, 360), saturation and
// lightness in 0..1, and also returns the chroma (max-min).
func hsl(r, g, b float64) (h, s, l, c float64) {
	mx := math.Max(r, math.Max(g, b))
	mn := math.Min(r, math.Min(g, b))
	l = (mx + mn) / 2
	c = mx - mn
	if c == 0 {
		return 0, 0, l, 0
	}
	s = c / (1 - math.Abs(2*l-1))
	switch mx {
	case r:
		h = math.Mod((g-b)/c, 6)
	case g:
		h = (b-r)/c + 2
	default:
		h = (r-g)/c + 4
	}
	h *= 60
	if h < 0 {
		h += 360
	}
	if h >= 360 {
		h = 0
	}
	return h, s, l, c
}

func hexColor(r, g, b float64) string {
	ch := func(v float64) int { return int(math.Max(0, math.Min(255, math.Round(v)))) }
	return fmt.Sprintf("#%02x%02x%02x", ch(r), ch(g), ch(b))
}

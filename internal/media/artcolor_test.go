package media

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"regexp"
	"strconv"
	"testing"
)

var hexColorRE = regexp.MustCompile(`^#[0-9a-f]{6}$`)

func solidImage(w, h int, c color.Color) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	return img
}

func encodePNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func encodeJPEG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func rgbOf(t *testing.T, hex string) (r, g, b int) {
	t.Helper()
	if !hexColorRE.MatchString(hex) {
		t.Fatalf("%q is not #rrggbb", hex)
	}
	v, _ := strconv.ParseUint(hex[1:], 16, 32)
	return int(v >> 16 & 0xff), int(v >> 8 & 0xff), int(v & 0xff)
}

func near(a, b, tol int) bool { return a-b <= tol && b-a <= tol }

func TestArtworkColorSolidRed(t *testing.T) {
	got, err := artworkColor(bytes.NewReader(encodePNG(t, solidImage(40, 40, color.RGBA{220, 30, 40, 255}))))
	if err != nil {
		t.Fatal(err)
	}
	if got != "#dc1e28" {
		t.Errorf("solid red = %s", got)
	}
}

func TestArtworkColorPicksVibrantOverWhite(t *testing.T) {
	// Mostly white, with a blue block in one corner: the blue wins.
	img := solidImage(200, 200, color.RGBA{250, 250, 250, 255})
	for y := 0; y < 50; y++ {
		for x := 0; x < 50; x++ {
			img.Set(x, y, color.RGBA{30, 60, 200, 255})
		}
	}
	got, err := artworkColor(bytes.NewReader(encodePNG(t, img)))
	if err != nil {
		t.Fatal(err)
	}
	if got != "#1e3cc8" {
		t.Errorf("white with a blue block = %s", got)
	}
}

func TestArtworkColorPrefersSaturated(t *testing.T) {
	// Two thirds muted olive, a third vivid orange: count x saturation favours the orange.
	img := solidImage(90, 90, color.RGBA{150, 140, 60, 255})
	for y := 0; y < 30; y++ {
		for x := 0; x < 90; x++ {
			img.Set(x, y, color.RGBA{250, 120, 10, 255})
		}
	}
	got, err := artworkColor(bytes.NewReader(encodePNG(t, img)))
	if err != nil {
		t.Fatal(err)
	}
	if got != "#fa780a" {
		t.Errorf("orange and olive = %s", got)
	}
}

func TestArtworkColorGreyscaleIsAverage(t *testing.T) {
	img := image.NewGray(image.Rect(0, 0, 256, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 256; x++ {
			img.SetGray(x, y, color.Gray{uint8(x)})
		}
	}
	got, err := artworkColor(bytes.NewReader(encodePNG(t, img)))
	if err != nil {
		t.Fatal(err)
	}
	r, g, b := rgbOf(t, got)
	if r != g || g != b || !near(r, 128, 3) {
		t.Errorf("greyscale gradient = %s, want a mid grey", got)
	}
}

func TestArtworkColorDeterministic(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 300, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 300; x++ {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), uint8(x ^ y), 255})
		}
	}
	data := encodePNG(t, img)
	first, err := artworkColor(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if again, _ := artworkColor(bytes.NewReader(data)); again != first {
			t.Fatalf("%s then %s", first, again)
		}
	}
}

func TestArtworkColorFormats(t *testing.T) {
	green := solidImage(32, 32, color.RGBA{40, 180, 60, 255})
	webp, err := os.ReadFile("testdata/artwork.webp") // from golang.org/x/image's test images
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"png":  encodePNG(t, green),
		"jpeg": encodeJPEG(t, green),
		"webp": webp,
	} {
		got, err := artworkColor(bytes.NewReader(data))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		r, g, b := rgbOf(t, got)
		switch name {
		case "webp":
			// Blue, purple and pink: not green, and not grey.
			if g >= r && g >= b || near(r, g, 10) && near(g, b, 10) {
				t.Errorf("webp = %s", got)
			}
		default:
			if !near(r, 40, 6) || !near(g, 180, 6) || !near(b, 60, 6) {
				t.Errorf("%s = %s", name, got)
			}
		}
	}
}

func TestArtworkColorRefuses(t *testing.T) {
	if _, err := artworkColor(bytes.NewReader([]byte("not an image"))); err == nil {
		t.Error("garbage decoded")
	}
	if _, err := artworkColor(bytes.NewReader(pngBytes)); err == nil {
		t.Error("a PNG signature with no image decoded")
	}
	// Fully transparent: nothing to take a colour from.
	if _, err := artworkColor(bytes.NewReader(encodePNG(t, image.NewNRGBA(image.Rect(0, 0, 8, 8))))); err == nil {
		t.Error("a transparent image has a colour")
	}
	// A header declaring a huge image is refused before decoding.
	huge := encodePNG(t, image.NewGray(image.Rect(0, 0, 9000, 1)))
	if _, err := artworkColor(bytes.NewReader(huge)); !errors.Is(err, errArtTooLarge) {
		t.Errorf("9000 pixels wide: %v", err)
	}
	// More than the image limit is not read.
	big := append(encodePNG(t, solidImage(4, 4, color.White)), make([]byte, maxImageBytes)...)
	if _, err := artworkColor(bytes.NewReader(big)); err == nil {
		t.Error("an image over the size limit was accepted")
	}
}

package accounts

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/danotchuuy/radio/internal/web"
)

// The web app manifest lets browsers install the site as an app, with its
// name, colour and icons. Browsers ask for icons of 192 and 512 pixels; a
// site that supplies none in its brand directory gets plain generated ones so
// it can still be installed.
//
// Brand files used, by exact name: icon-192.png, icon-512.png,
// icon-maskable.png (512 px with the logo inside the middle 80%) and
// apple-touch-icon.png (180 px). An icon.svg is offered too, for any size.

type manifestIcon struct {
	Src     string `json:"src"`
	Sizes   string `json:"sizes"`
	Type    string `json:"type"`
	Purpose string `json:"purpose,omitempty"`
}

type manifestJSON struct {
	ID              string         `json:"id"`
	Name            string         `json:"name"`
	ShortName       string         `json:"short_name"`
	Description     string         `json:"description,omitempty"`
	StartURL        string         `json:"start_url"`
	Scope           string         `json:"scope"`
	Display         string         `json:"display"`
	ThemeColor      string         `json:"theme_color"`
	BackgroundColor string         `json:"background_color"`
	Icons           []manifestIcon `json:"icons"`
}

// The generated icon sizes and the routes that serve them.
var generatedIcons = map[int]string{192: "/app-icon-192.png", 512: "/app-icon-512.png", 180: "/apple-touch-icon.png"}

func (m *Module) getManifest(w http.ResponseWriter, r *http.Request) error {
	c := m.d.Cfg
	name := c.SiteName
	out := manifestJSON{
		ID:              "/",
		Name:            name,
		ShortName:       shortName(name),
		Description:     c.SiteTagline,
		StartURL:        "/",
		Scope:           "/",
		Display:         "standalone",
		ThemeColor:      accentOr(c.BrandAccentColor),
		BackgroundColor: "#ffffff",
	}
	for _, size := range []int{192, 512} {
		file := "icon-" + strconv.Itoa(size) + ".png"
		src := generatedIcons[size]
		if m.hasBrandFile(file) {
			src = brandRoute + file
		}
		px := strconv.Itoa(size)
		out.Icons = append(out.Icons, manifestIcon{Src: src, Sizes: px + "x" + px, Type: "image/png"})
	}
	if m.hasBrandFile("icon-maskable.png") {
		out.Icons = append(out.Icons, manifestIcon{Src: brandRoute + "icon-maskable.png", Sizes: "512x512", Type: "image/png", Purpose: "maskable"})
	} else {
		// The generated icon keeps its mark well inside the safe zone.
		out.Icons = append(out.Icons, manifestIcon{Src: generatedIcons[512], Sizes: "512x512", Type: "image/png", Purpose: "maskable"})
	}
	if m.hasBrandFile("icon.svg") {
		out.Icons = append(out.Icons, manifestIcon{Src: brandRoute + "icon.svg", Sizes: "any", Type: "image/svg+xml"})
	}
	w.Header().Set("Content-Type", "application/manifest+json")
	w.Header().Set("Cache-Control", "no-cache")
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}

// getAppIcon serves a brand PNG of the size asked for when there is one,
// else a generated icon in the accent colour.
func (m *Module) getAppIcon(size int, brandFile string) web.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		if m.hasBrandFile(brandFile) {
			http.Redirect(w, r, brandRoute+brandFile, http.StatusFound)
			return nil
		}
		b, err := m.icons.get(size, accentOr(m.d.Cfg.BrandAccentColor))
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_, _ = w.Write(b)
		return nil
	}
}

func (m *Module) hasBrandFile(name string) bool {
	if m.d.Cfg.BrandAssetsDir == "" || !brandFileRE.MatchString(name) {
		return false
	}
	root, err := os.OpenRoot(m.d.Cfg.BrandAssetsDir)
	if err != nil {
		return false
	}
	defer root.Close()
	st, err := root.Stat(name)
	return err == nil && st.Mode().IsRegular()
}

// shortName is what a phone shows under the icon: the name when short, else
// its first word, else its first 12 characters.
func shortName(name string) string {
	if utf8.RuneCountInString(name) <= 12 {
		return name
	}
	if first, _, ok := strings.Cut(name, " "); ok && utf8.RuneCountInString(first) <= 12 {
		return first
	}
	return string([]rune(name)[:12])
}

func accentOr(hex string) string {
	if _, ok := parseHexColor(hex); ok {
		return hex
	}
	return "#3b6fd4"
}

func parseHexColor(s string) (color.NRGBA, bool) {
	s = strings.TrimPrefix(s, "#")
	if len(s) == 3 {
		s = string([]byte{s[0], s[0], s[1], s[1], s[2], s[2]})
	}
	if len(s) != 6 {
		return color.NRGBA{}, false
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return color.NRGBA{}, false
	}
	return color.NRGBA{R: uint8(v >> 16), G: uint8(v >> 8), B: uint8(v), A: 255}, true
}

// iconCache keeps the generated icons, which depend only on size and colour.
type iconCache struct {
	mu   sync.Mutex
	pngs map[string][]byte
}

func (c *iconCache) get(size int, accent string) ([]byte, error) {
	key := strconv.Itoa(size) + accent
	c.mu.Lock()
	defer c.mu.Unlock()
	if b, ok := c.pngs[key]; ok {
		return b, nil
	}
	b, err := drawIcon(size, accent)
	if err != nil {
		return nil, err
	}
	if c.pngs == nil {
		c.pngs = map[string][]byte{}
	}
	c.pngs[key] = b
	return b, nil
}

// drawIcon draws a full-bleed square of the accent colour with a white
// record in the middle: no text, so no font and no site name in the image.
// The record (a ring and a centre dot) sits inside the middle 60%, so masks
// that crop to a circle keep it.
func drawIcon(size int, accent string) ([]byte, error) {
	bg, _ := parseHexColor(accent)
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	white := color.NRGBA{255, 255, 255, 255}
	c := float64(size) / 2
	outer, label, hole := float64(size)*0.30, float64(size)*0.11, float64(size)*0.035
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			// Coverage by 4x4 supersampling gives smooth edges.
			in := 0
			for sy := 0; sy < 4; sy++ {
				for sx := 0; sx < 4; sx++ {
					dx := float64(x) + (float64(sx)+0.5)/4 - c
					dy := float64(y) + (float64(sy)+0.5)/4 - c
					d := dx*dx + dy*dy
					if (d <= outer*outer && d > label*label) || d <= hole*hole {
						in++
					}
				}
			}
			a := float64(in) / 16
			img.SetNRGBA(x, y, mix(bg, white, a))
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func mix(a, b color.NRGBA, t float64) color.NRGBA {
	f := func(x, y uint8) uint8 { return uint8(float64(x)*(1-t) + float64(y)*t + 0.5) }
	return color.NRGBA{f(a.R, b.R), f(a.G, b.G), f(a.B, b.B), 255}
}

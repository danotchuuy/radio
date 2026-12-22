package accounts

import (
	"errors"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/danotchuuy/radio/internal/web"
)

type siteJSON struct {
	Name                 string   `json:"name"`
	Tagline              string   `json:"tagline"`
	BaseURL              string   `json:"baseUrl"`
	SupportEmail         string   `json:"supportEmail"`
	CopyrightEmail       string   `json:"copyrightEmail"`
	LegalEntityName      string   `json:"legalEntityName"`
	AccentColor          string   `json:"accentColor"`
	LogoURL              string   `json:"logoUrl"`
	IconURL              string   `json:"iconUrl"`
	MediaBaseURL         string   `json:"mediaBaseUrl"`
	TermsVersion         string   `json:"termsVersion"`
	SignInMethods        []string `json:"signInMethods"`
	LyricsAutoSync       bool     `json:"lyricsAutoSync"`
	Patreon              bool     `json:"patreon"` // accounts may link Patreon for patron access
	MinimumAge           int      `json:"minimumAge"`
	MembershipPriceCents *int64   `json:"membershipPriceCents"`
	Currency             string   `json:"currency"`
}

const brandRoute = "/api/site/brand/"

// Brand files are found by base name: logo.*, icon.* (and whatever else the
// directory holds, such as the link-preview image, is served by exact name).
var brandExts = []string{".svg", ".png", ".webp", ".jpg", ".jpeg", ".ico"}

// brandFileRE allows a single plain file name: no separators, no leading dot.
var brandFileRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

func (m *Module) getSite(w http.ResponseWriter, r *http.Request) error {
	c := m.d.Cfg
	out := siteJSON{
		Name:            c.SiteName,
		Tagline:         c.SiteTagline,
		BaseURL:         c.PublicBaseURL,
		SupportEmail:    c.SupportEmail,
		CopyrightEmail:  c.CopyrightEmail,
		LegalEntityName: c.LegalEntityName,
		AccentColor:     c.BrandAccentColor,
		LogoURL:         m.brandURL("logo"),
		IconURL:         m.brandURL("icon"),
		MediaBaseURL:    c.MediaBaseURL,
		TermsVersion:    c.TermsVersion,
		SignInMethods:   c.SignInMethods(),
		Patreon:         c.PatreonEnabled(),
		LyricsAutoSync:  c.LyricsAutoSyncEnabled(),
		MinimumAge:      MinimumAge,
	}
	if m.priceLookup != nil {
		if cents, currency, ok := m.priceLookup(r.Context()); ok {
			out.MembershipPriceCents = &cents
			out.Currency = currency
		}
	}
	w.Header().Set("Cache-Control", "no-cache")
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}

// brandURL returns the route of the first file named base.<ext> in the brand
// directory, or "" when there is none.
func (m *Module) brandURL(base string) string {
	dir := m.d.Cfg.BrandAssetsDir
	if dir == "" {
		return ""
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, ext := range brandExts {
		for _, e := range entries {
			if e.Name() == base+ext && brandFileRE.MatchString(e.Name()) {
				return brandRoute + e.Name()
			}
		}
	}
	return ""
}

func (m *Module) getBrandFile(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("file")
	dir := m.d.Cfg.BrandAssetsDir
	if dir == "" || !brandFileRE.MatchString(name) || strings.Contains(name, "..") {
		return web.ErrNotFound
	}
	// os.Root refuses any path (including through symlinks) that leaves dir.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return web.ErrNotFound
	}
	defer root.Close()
	f, err := root.Open(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
			return web.ErrNotFound
		}
		return web.ErrNotFound
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return web.ErrNotFound
	}
	ctype := mime.TypeByExtension(strings.ToLower(path.Ext(name)))
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	h.Set("Cache-Control", "public, max-age=300")
	http.ServeContent(w, r, name, st.ModTime(), f)
	return nil
}

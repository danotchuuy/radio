package main

import (
	"io/fs"
	"net/http"
	"path"
	"strings"

	webui "github.com/danotchuuy/radio/web"
)

// newSPA serves the embedded front end. Files that exist are served as they
// are; every other path gets the application shell so client-side routes work
// on reload. Signed-out visitors to "/" get the separate landing page. Public
// artist, release and track pages carry link-preview tags from share.
func newSPA(share sharer, siteName, baseURL string) (http.Handler, error) {
	dist, err := webui.Dist()
	if err != nil {
		return nil, err
	}
	files := http.FileServerFS(dist)

	exists := func(name string) bool {
		f, err := fs.Stat(dist, name)
		return err == nil && !f.IsDir()
	}
	serve := func(w http.ResponseWriter, r *http.Request, name string) {
		if !exists(name) {
			http.Error(w, "The front end has not been built. Run: cd web && npm run build", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFileFS(w, r, dist, name)
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		switch {
		case p == "" || p == ".":
			// The landing page is for visitors; anyone with a session cookie goes to the app.
			if _, err := r.Cookie("radio_session"); err != nil && exists("landing.html") {
				serve(w, r, "landing.html")
				return
			}
			serve(w, r, "index.html")
		case p == "welcome":
			serve(w, r, "landing.html")
		case exists(p):
			if strings.HasPrefix(p, "assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			files.ServeHTTP(w, r)
		case strings.HasPrefix(p, "assets/") || path.Ext(p) != "":
			http.NotFound(w, r) // a missing file is a 404, not the app shell
		default:
			if exists("index.html") && serveShared(w, r, dist, share, siteName, baseURL) {
				return
			}
			serve(w, r, "index.html")
		}
	}), nil
}

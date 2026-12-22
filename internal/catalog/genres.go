package catalog

import (
	"net/http"
	"sort"

	"github.com/danotchuuy/radio/internal/web"
)

// Genre is one entry of the fixed genre list artists choose from. A fixed
// list keeps browsing tidy: no misspellings or near-duplicates to merge.
type Genre struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Genres is the list, in the order pages show it. Ids are stored on releases:
// renaming is free, but removing or changing an id needs a migration.
var Genres = []Genre{
	{"ambient", "Ambient"},
	{"blues", "Blues"},
	{"chiptune", "Chiptune and game music"},
	{"classical", "Classical"},
	{"country", "Country"},
	{"electronic", "Electronic"},
	{"experimental", "Experimental"},
	{"folk", "Folk"},
	{"hip-hop", "Hip-hop"},
	{"indie", "Indie"},
	{"jazz", "Jazz"},
	{"latin", "Latin"},
	{"lo-fi", "Lo-fi"},
	{"metal", "Metal"},
	{"pop", "Pop"},
	{"punk", "Punk"},
	{"r-and-b", "R&B and soul"},
	{"reggae", "Reggae"},
	{"rock", "Rock"},
	{"singer-songwriter", "Singer-songwriter"},
	{"soundtrack", "Soundtrack"},
	{"world", "World"},
}

const maxGenres = 3

var genreIndex = func() map[string]int {
	m := map[string]int{}
	for i, g := range Genres {
		m[g.ID] = i
	}
	return m
}()

// cleanGenres checks a release's genres: at most three known ids, each once,
// kept in the order given.
func cleanGenres(in []string) ([]string, error) {
	out, seen := []string{}, map[string]bool{}
	for _, g := range in {
		if _, ok := genreIndex[g]; !ok {
			return nil, invalid("Choose genres from the list.")
		}
		if !seen[g] {
			seen[g] = true
			out = append(out, g)
		}
	}
	if len(out) > maxGenres {
		return nil, invalid("Choose at most three genres.")
	}
	return out, nil
}

type genreCount struct {
	Genre
	Releases int `json:"releases"`
}

// GET /api/genres
func (m *Module) listGenres(w http.ResponseWriter, r *http.Request) error {
	rows, err := m.q.GenreCounts(r.Context())
	if err != nil {
		return err
	}
	counts := map[string]int{}
	for _, row := range rows {
		counts[row.Genre] = int(row.Releases)
	}
	out := make([]genreCount, len(Genres))
	for i, g := range Genres {
		out[i] = genreCount{Genre: g, Releases: counts[g.ID]}
	}
	web.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}

// artistGenres is the genres of an artist's releases, most used first, ties
// in list order.
func artistGenres(releases []Release) []string {
	n := map[string]int{}
	for _, r := range releases {
		for _, g := range r.Genres {
			n[g]++
		}
	}
	out := make([]string, 0, len(n))
	for g := range n {
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool {
		if n[out[i]] != n[out[j]] {
			return n[out[i]] > n[out[j]]
		}
		return genreIndex[out[i]] < genreIndex[out[j]]
	})
	return out
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// GenreName returns a genre's display name, and whether the id is a genre.
func GenreName(id string) (string, bool) {
	i, ok := genreIndex[id]
	if !ok {
		return "", false
	}
	return Genres[i].Name, true
}

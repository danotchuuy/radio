package catalog

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/danotchuuy/radio/internal/links"
	"github.com/danotchuuy/radio/internal/web"
)

// The JSON shapes of docs/api.md. They are exported so that other packages
// returning tracks (moderation) produce exactly the same shape.

type ArtistCard struct {
	ID       uuid.UUID `json:"id"`
	Slug     string    `json:"slug"`
	Name     string    `json:"name"`
	ImageURL *string   `json:"imageUrl"`
}

type ArtistPage struct {
	ArtistCard
	// The colour of the artist's photo, when it has one and it is known.
	ImageColor *string   `json:"imageColor,omitempty"`
	Bio        string    `json:"bio"`
	Links      []Link    `json:"links"`
	Releases   []Release `json:"releases"`
	Tracks     []Track   `json:"tracks"` // live tracks that are in no release
	// Genres of the artist's releases, most used first.
	Genres []string `json:"genres"`
	// Scheduled releases, soonest first.
	Upcoming []Upcoming `json:"upcoming"`
}

// Link is a profile link; Platform comes from its address (internal/links).
type Link struct {
	Label    string `json:"label"`
	URL      string `json:"url"`
	Platform string `json:"platform"`
}

// profileLinks reads the stored links of an artist and names their platforms.
func profileLinks(stored []byte) []Link {
	var in []struct{ Label, URL string }
	out := []Link{}
	if json.Unmarshal(stored, &in) == nil {
		for _, l := range in {
			out = append(out, Link{Label: l.Label, URL: l.URL, Platform: links.Of(l.URL)})
		}
	}
	return out
}

type Release struct {
	ID         uuid.UUID  `json:"id"`
	Artist     ArtistCard `json:"artist"`
	Title      string     `json:"title"`
	Kind       string     `json:"kind"`
	ArtworkURL *string    `json:"artworkUrl"`
	// A representative colour of the artwork, "#rrggbb"; nil when there is
	// no artwork or it has not been worked out yet.
	ArtworkColor *string `json:"artworkColor,omitempty"`
	ReleaseDate  *string `json:"releaseDate"` // YYYY-MM-DD
	Tracks       []Track `json:"tracks"`
	// Twitch subscriber access: 0 members only, 1-3 the lowest tier, nil
	// the artist's default.
	TwitchTier *int16 `json:"twitchTier"`
	// Patron access: 0 members only, else the lowest pledge in cents; nil
	// the artist's rule.
	PatreonMinCents *int32 `json:"patreonMinCents"`
	// Up to three ids from GET /api/genres.
	Genres []string `json:"genres"`
	// When a scheduled release goes public; nil when it is out or not
	// scheduled. Only its artist sees a release before then.
	PublishAt *time.Time `json:"publishAt"`
	// The release's UPC or EAN barcode number, 12 or 13 digits.
	UPC *string `json:"upc,omitempty"`
}

// Upcoming is a scheduled release as the public sees it on the artist's
// page: no tracks until it is out.
type Upcoming struct {
	ID         uuid.UUID `json:"id"`
	Title      string    `json:"title"`
	Kind       string    `json:"kind"`
	ArtworkURL *string   `json:"artworkUrl"`
	// See Release.ArtworkColor.
	ArtworkColor *string   `json:"artworkColor,omitempty"`
	PublishAt    time.Time `json:"publishAt"`
}

type Credit struct {
	Role string `json:"role"`
	Name string `json:"name"`
}

type Track struct {
	ID         uuid.UUID  `json:"id"`
	Artist     ArtistCard `json:"artist"`
	ReleaseID  *uuid.UUID `json:"releaseId"`
	Title      string     `json:"title"`
	Position   int32      `json:"position"`
	DurationMs int32      `json:"durationMs"`
	Credits    []Credit   `json:"credits"`
	Status     string     `json:"status"`
	PreviewURL *string    `json:"previewUrl"`
	// The track's own artwork if it has one, else its release's.
	ArtworkURL *string `json:"artworkUrl"`
	// The colour of the artwork ArtworkURL shows (see Release.ArtworkColor).
	ArtworkColor *string `json:"artworkColor,omitempty"`
	// Whether ArtworkURL is the track's own.
	OwnArtwork bool `json:"ownArtwork"`
	// Whether GET /api/tracks/{id}/lyrics has lyrics for it.
	HasLyrics bool `json:"hasLyrics"`
	// The recording's ISRC, 12 characters without dashes.
	ISRC *string `json:"isrc,omitempty"`
}

// List is the envelope of every list route.
type List[T any] struct {
	Items []T    `json:"items"`
	Next  string `json:"next"`
}

const StatusLive = "live"

// URLs builds public media URLs. It only formats strings: the edge Worker at
// Base serves /art/{key} and /previews/{trackId}.mp3 without a token.
type URLs struct{ Base string }

// Art returns the URL of a stored "art/<name>" key, or nil when there is none.
func (u URLs) Art(key *string) *string {
	if key == nil || *key == "" {
		return nil
	}
	s := u.Base + "/art/" + strings.TrimPrefix(*key, "art/")
	return &s
}

// ArtColor returns the stored colour of the artwork at key, or nil when there
// is no artwork (so a colour never shows without its artwork URL).
func ArtColor(key, color *string) *string {
	if key == nil || *key == "" {
		return nil
	}
	return color
}

// Preview returns the preview clip URL of a live track that has one.
func (u URLs) Preview(trackID uuid.UUID, status string, previewKey *string) *string {
	if status != StatusLive || previewKey == nil || *previewKey == "" {
		return nil
	}
	s := u.Base + "/previews/" + trackID.String() + ".mp3"
	return &s
}

func (u URLs) Artist(id uuid.UUID, slug, name string, imageKey *string) ArtistCard {
	return ArtistCard{ID: id, Slug: slug, Name: name, ImageURL: u.Art(imageKey)}
}

// TrackFields are the columns a Track is built from.
type TrackFields struct {
	ID              uuid.UUID
	ReleaseID       *uuid.UUID
	Title           string
	Position        int32
	DurationMs      int32
	Credits         []byte // jsonb
	Status          string
	PreviewKey      *string
	ArtworkKey      *string // the release's artwork
	TrackArtworkKey *string // the track's own, which takes precedence
	// The colours of those two artworks.
	ArtworkColor      *string
	TrackArtworkColor *string
	HasLyrics         bool
	ISRC              *string
}

func (u URLs) Track(f TrackFields, artist ArtistCard) Track {
	credits := []Credit{}
	if len(f.Credits) > 0 {
		if err := json.Unmarshal(f.Credits, &credits); err != nil || credits == nil {
			credits = []Credit{}
		}
	}
	t := Track{
		ID: f.ID, Artist: artist, ReleaseID: f.ReleaseID, Title: f.Title, Position: f.Position,
		DurationMs: f.DurationMs, Credits: credits, Status: f.Status,
		PreviewURL:   u.Preview(f.ID, f.Status, f.PreviewKey),
		ArtworkURL:   u.Art(f.ArtworkKey),
		ArtworkColor: ArtColor(f.ArtworkKey, f.ArtworkColor),
		HasLyrics:    f.HasLyrics,
		ISRC:         f.ISRC,
	}
	if f.TrackArtworkKey != nil {
		t.ArtworkURL, t.OwnArtwork = u.Art(f.TrackArtworkKey), true
		t.ArtworkColor = ArtColor(f.TrackArtworkKey, f.TrackArtworkColor)
	}
	return t
}

// Pagination: keyset on (sort key, id). The cursor is opaque to clients.

const (
	DefaultLimit = 20
	MaxLimit     = 100
)

type Cursor struct {
	Key string
	ID  uuid.UUID
}

var errBadPage = web.Err(http.StatusBadRequest, "bad_request", "The cursor or limit is not valid.")

func EncodeCursor(key string, id uuid.UUID) string {
	b, _ := json.Marshal([]string{key, id.String()})
	return base64.RawURLEncoding.EncodeToString(b)
}

// TimeCursor encodes a (timestamp, id) position.
func TimeCursor(t time.Time, id uuid.UUID) string {
	return EncodeCursor(strconv.FormatInt(t.UnixMicro(), 10), id)
}

// Time reads the key of a cursor made by TimeCursor.
func (c Cursor) Time() (time.Time, error) {
	n, err := strconv.ParseInt(c.Key, 10, 64)
	if err != nil {
		return time.Time{}, errBadPage
	}
	return time.UnixMicro(n).UTC(), nil
}

// ParsePage reads ?cursor=&limit=. The cursor is nil on the first page.
func ParsePage(r *http.Request) (limit int, cur *Cursor, err error) {
	q := r.URL.Query()
	limit = DefaultLimit
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return 0, nil, errBadPage
		}
		limit = min(n, MaxLimit)
	}
	if s := q.Get("cursor"); s != "" {
		b, err := base64.RawURLEncoding.DecodeString(s)
		if err != nil {
			return 0, nil, errBadPage
		}
		var parts []string
		if err := json.Unmarshal(b, &parts); err != nil || len(parts) != 2 {
			return 0, nil, errBadPage
		}
		id, err := uuid.Parse(parts[1])
		if err != nil {
			return 0, nil, errBadPage
		}
		cur = &Cursor{Key: parts[0], ID: id}
	}
	return limit, cur, nil
}

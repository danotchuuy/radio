package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/danotchuuy/radio/internal/catalog/store"
	"github.com/danotchuuy/radio/internal/web"
)

// Routes for the signed-in artist. Every query is scoped to the caller's
// artist id, so another artist's row behaves as if it did not exist (404).

const (
	maxTitleLen   = 200
	maxCredits    = 50
	maxCreditLen  = 200
	maxPosition   = 10000
	dateLayout    = "2006-01-02"
	fkViolation   = "23503"
	errRateStatus = http.StatusTooManyRequests
)

// opt is a JSON field that tells "absent" from "null" from a value.
type opt[T any] struct {
	Set   bool
	Null  bool
	Value T
}

func (o *opt[T]) UnmarshalJSON(b []byte) error {
	o.Set = true
	if string(b) == "null" {
		o.Null = true
		return nil
	}
	return json.Unmarshal(b, &o.Value)
}

// twitchTier checks a release's Twitch rule: absent or null is the artist's
// default, 0 members only, 1-3 the lowest tier.
func twitchTier(o opt[int16]) (*int16, error) {
	if !o.Set || o.Null {
		return nil, nil
	}
	if o.Value < 0 || o.Value > 3 {
		return nil, invalid("The Twitch tier must be 0 (members only), 1, 2 or 3.")
	}
	v := o.Value
	return &v, nil
}

// patreonMinCents checks a release's Patreon rule: absent or null is the
// artist's, 0 members only, else the lowest pledge in cents.
func patreonMinCents(o opt[int32]) (*int32, error) {
	if !o.Set || o.Null {
		return nil, nil
	}
	if o.Value < 0 || o.Value > 1_000_000 {
		return nil, invalid("The Patreon amount must be 0 (members only) or a pledge of up to 1000000 cents.")
	}
	v := o.Value
	return &v, nil
}

func cleanTitle(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || utf8.RuneCountInString(s) > maxTitleLen {
		return "", invalid("A title of 1 to 200 characters is required.")
	}
	return s, nil
}

func checkKind(k string) error {
	switch k {
	case "album", "ep", "single":
		return nil
	}
	return invalid("kind must be album, ep or single.")
}

func parseDate(s string) (pgtype.Date, error) {
	t, err := time.Parse(dateLayout, s)
	if err != nil {
		return pgtype.Date{}, invalid("releaseDate must be YYYY-MM-DD.")
	}
	return pgtype.Date{Time: t, Valid: true}, nil
}

func checkPosition(p int32) error {
	if p < 1 || p > maxPosition {
		return invalid("position must be between 1 and 10000.")
	}
	return nil
}

// cleanCredits validates credits and returns them as jsonb.
func cleanCredits(cs []Credit) ([]byte, error) {
	if len(cs) > maxCredits {
		return nil, invalid("Too many credits.")
	}
	out := make([]Credit, 0, len(cs))
	for _, c := range cs {
		c.Role, c.Name = strings.TrimSpace(c.Role), strings.TrimSpace(c.Name)
		if c.Role == "" || c.Name == "" ||
			utf8.RuneCountInString(c.Role) > maxCreditLen || utf8.RuneCountInString(c.Name) > maxCreditLen {
			return nil, invalid("Each credit needs a role and a name.")
		}
		out = append(out, c)
	}
	return json.Marshal(out)
}

// Releases --------------------------------------------------------------------

func (m *Module) ownReleases(w http.ResponseWriter, r *http.Request) error {
	me := web.IdentityFrom(r.Context()).ArtistID
	return m.writeReleaseList(w, r, releaseFilter{artistID: &me})
}

func (m *Module) createRelease(w http.ResponseWriter, r *http.Request) error {
	me := web.IdentityFrom(r.Context()).ArtistID
	var in struct {
		Title       string      `json:"title"`
		Kind        string      `json:"kind"`
		ReleaseDate opt[string] `json:"releaseDate"`
		TwitchTier  opt[int16]  `json:"twitchTier"`
		PatreonMin  opt[int32]  `json:"patreonMinCents"`
		Genres      []string    `json:"genres"`
		PublishAt   opt[string] `json:"publishAt"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	title, err := cleanTitle(in.Title)
	if err != nil {
		return err
	}
	if err := checkKind(in.Kind); err != nil {
		return err
	}
	genres, err := cleanGenres(in.Genres)
	if err != nil {
		return err
	}
	p := store.InsertReleaseParams{ArtistID: me, Title: title, Kind: in.Kind, Genres: genres}
	if in.PublishAt.Set && !in.PublishAt.Null {
		if p.PublishAt, err = parsePublishAt(in.PublishAt.Value); err != nil {
			return err
		}
	}
	if p.TwitchTier, err = twitchTier(in.TwitchTier); err != nil {
		return err
	}
	if p.PatreonMinCents, err = patreonMinCents(in.PatreonMin); err != nil {
		return err
	}
	if in.ReleaseDate.Set && !in.ReleaseDate.Null {
		if p.ReleaseDate, err = parseDate(in.ReleaseDate.Value); err != nil {
			return err
		}
	}
	id, err := m.q.InsertRelease(r.Context(), p)
	if err != nil {
		return err
	}
	rel, err := m.oneRelease(r.Context(), id, &me, false)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, rel)
	return nil
}

func (m *Module) updateRelease(w http.ResponseWriter, r *http.Request) error {
	me := web.IdentityFrom(r.Context()).ArtistID
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var in struct {
		Title       *string     `json:"title"`
		Kind        *string     `json:"kind"`
		ReleaseDate opt[string] `json:"releaseDate"`
		TwitchTier  opt[int16]  `json:"twitchTier"`
		PatreonMin  opt[int32]  `json:"patreonMinCents"`
		Genres      *[]string   `json:"genres"`
		PublishAt   opt[string] `json:"publishAt"`
		UPC         opt[string] `json:"upc"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	p := store.UpdateReleaseParams{ID: id, ArtistID: me, Kind: in.Kind, SetTwitchTier: in.TwitchTier.Set,
		SetPatreonMinCents: in.PatreonMin.Set, SetUpc: in.UPC.Set}
	if in.UPC.Set && !in.UPC.Null && strip(in.UPC.Value) != "" {
		u, err := cleanUPC(in.UPC.Value)
		if err != nil {
			return err
		}
		p.Upc = &u
	}
	if in.Genres != nil {
		if p.Genres, err = cleanGenres(*in.Genres); err != nil {
			return err
		}
	}
	if in.PublishAt.Set {
		// null publishes now. A future time may not hide a release that
		// listeners can already hear.
		p.SetPublishAt = true
		if !in.PublishAt.Null {
			if p.PublishAt, err = parsePublishAt(in.PublishAt.Value); err != nil {
				return err
			}
			out, err := m.q.ReleasePublicNow(r.Context(), store.ReleasePublicNowParams{ID: id, ArtistID: me})
			if errors.Is(err, pgx.ErrNoRows) {
				return web.ErrNotFound
			}
			if err != nil {
				return err
			}
			if out {
				return conflict("This release is already out, so it can't be scheduled.")
			}
		}
	}
	if p.TwitchTier, err = twitchTier(in.TwitchTier); err != nil {
		return err
	}
	if p.PatreonMinCents, err = patreonMinCents(in.PatreonMin); err != nil {
		return err
	}
	if in.Title != nil {
		t, err := cleanTitle(*in.Title)
		if err != nil {
			return err
		}
		p.Title = &t
	}
	if in.Kind != nil {
		if err := checkKind(*in.Kind); err != nil {
			return err
		}
	}
	if in.ReleaseDate.Set {
		p.SetReleaseDate = true
		if !in.ReleaseDate.Null {
			if p.ReleaseDate, err = parseDate(in.ReleaseDate.Value); err != nil {
				return err
			}
		}
	}
	n, err := m.q.UpdateRelease(r.Context(), p)
	if err != nil {
		return err
	}
	if n == 0 {
		return web.ErrNotFound
	}
	rel, err := m.oneRelease(r.Context(), id, &me, false)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, rel)
	return nil
}

// removeTrack is "delete" for one locked track. A draft that was never
// uploaded is really deleted when nothing refers to it; anything else is
// withdrawn (deleted_at), so play sessions, allocations and takedown records
// keep their track.
func removeTrack(ctx context.Context, tx pgx.Tx, id uuid.UUID, status string, originalKey *string) error {
	if status == "pending_upload" && originalKey == nil {
		sp, err := tx.Begin(ctx) // savepoint: a refused DELETE must not abort tx
		if err != nil {
			return err
		}
		err = store.New(sp).DeleteTrack(ctx, id)
		var pgErr *pgconn.PgError
		switch {
		case err == nil:
			return sp.Commit(ctx)
		case errors.As(err, &pgErr) && pgErr.Code == fkViolation:
			if err := sp.Rollback(ctx); err != nil {
				return err
			}
		default:
			return err
		}
	}
	return store.New(tx).WithdrawTrack(ctx, id)
}

// deleteRelease withdraws a release together with its tracks, live ones
// included, which is why the route requires a fresh confirmation.
func (m *Module) deleteRelease(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	me := web.IdentityFrom(ctx).ArtistID
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := m.q.WithTx(tx)

	if _, err := q.LockRelease(ctx, store.LockReleaseParams{ID: id, ArtistID: me}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return web.ErrNotFound
		}
		return err
	}
	tracks, err := q.LockReleaseTracks(ctx, &id)
	if err != nil {
		return err
	}
	for _, t := range tracks {
		if err := removeTrack(ctx, tx, t.ID, t.Status, t.OriginalKey); err != nil {
			return err
		}
	}
	// Withdrawn tracks still point at the release, so it stays as a row too.
	left, err := q.CountTracksPointingAtRelease(ctx, &id)
	if err != nil {
		return err
	}
	if left == 0 {
		err = q.DeleteRelease(ctx, id)
	} else {
		err = q.WithdrawRelease(ctx, id)
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// Tracks ----------------------------------------------------------------------

func (m *Module) ownTrack(r *http.Request, id, me uuid.UUID) (Track, error) {
	t, err := m.q.GetTrack(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && t.ArtistID != me) {
		return Track{}, web.ErrNotFound
	}
	if err != nil {
		return Track{}, err
	}
	return trackFromRow(m.urls, t), nil
}

func (m *Module) createTrack(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	me := web.IdentityFrom(ctx).ArtistID
	var in struct {
		Title     string         `json:"title"`
		ReleaseID opt[uuid.UUID] `json:"releaseId"`
		Position  *int32         `json:"position"`
		Credits   []Credit       `json:"credits"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	title, err := cleanTitle(in.Title)
	if err != nil {
		return err
	}
	credits, err := cleanCredits(in.Credits)
	if err != nil {
		return err
	}
	if in.Position != nil {
		if err := checkPosition(*in.Position); err != nil {
			return err
		}
	}

	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := m.q.WithTx(tx)

	// The artist row lock serialises this artist's creations, so the daily
	// count below cannot be passed by parallel requests.
	a, err := q.LockArtistForUpload(ctx, me)
	if errors.Is(err, pgx.ErrNoRows) {
		return web.ErrForbidden
	}
	if err != nil {
		return err
	}
	if a.SuspendedAt != nil {
		return web.Err(http.StatusForbidden, "forbidden", "This artist account is suspended.")
	}
	if a.TermsAcceptedAt == nil {
		return web.Err(http.StatusForbidden, "forbidden", "Accept the upload terms before adding tracks.")
	}
	dayStart := time.Now().UTC().Truncate(24 * time.Hour)
	today, err := q.CountTracksCreatedSince(ctx, store.CountTracksCreatedSinceParams{ArtistID: me, Since: dayStart})
	if err != nil {
		return err
	}
	perDay := int64(m.d.Cfg.UploadsPerDay)
	if a.TracksPerDay != nil {
		perDay = int64(*a.TracksPerDay)
	}
	if today >= perDay {
		return web.Err(errRateStatus, "rate_limited", "The daily limit for new tracks has been reached. Try again tomorrow.")
	}

	p := store.InsertTrackParams{ArtistID: me, Title: title, Position: 1, Credits: credits}
	if in.ReleaseID.Set && !in.ReleaseID.Null {
		rid := in.ReleaseID.Value
		owned, err := q.ReleaseOwned(ctx, store.ReleaseOwnedParams{ID: rid, ArtistID: me})
		if err != nil {
			return err
		}
		if !owned {
			return invalid("releaseId is not one of your releases.")
		}
		p.ReleaseID = &rid
		if in.Position == nil {
			if p.Position, err = q.NextPosition(ctx, &rid); err != nil {
				return err
			}
		}
	}
	if in.Position != nil {
		p.Position = *in.Position
	}
	id, err := q.InsertTrack(ctx, p)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	t, err := m.ownTrack(r, id, me)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, t)
	return nil
}

// updateTrack edits descriptive fields only. Status is deliberately not
// editable here: a taken-down track must stay taken down.
func (m *Module) updateTrack(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	me := web.IdentityFrom(ctx).ArtistID
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var in struct {
		Title     *string        `json:"title"`
		ReleaseID opt[uuid.UUID] `json:"releaseId"`
		Position  *int32         `json:"position"`
		Credits   *[]Credit      `json:"credits"`
		ISRC      opt[string]    `json:"isrc"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	p := store.UpdateTrackParams{ID: id, ArtistID: me, Position: in.Position, SetIsrc: in.ISRC.Set}
	if in.ISRC.Set && !in.ISRC.Null && strip(in.ISRC.Value) != "" {
		s, err := cleanISRC(in.ISRC.Value)
		if err != nil {
			return err
		}
		p.Isrc = &s
	}
	if in.Title != nil {
		t, err := cleanTitle(*in.Title)
		if err != nil {
			return err
		}
		p.Title = &t
	}
	if in.Position != nil {
		if err := checkPosition(*in.Position); err != nil {
			return err
		}
	}
	if in.Credits != nil {
		if p.Credits, err = cleanCredits(*in.Credits); err != nil {
			return err
		}
	}
	if in.ReleaseID.Set {
		p.SetRelease = true
		if !in.ReleaseID.Null {
			rid := in.ReleaseID.Value
			owned, err := m.q.ReleaseOwned(ctx, store.ReleaseOwnedParams{ID: rid, ArtistID: me})
			if err != nil {
				return err
			}
			if !owned {
				return invalid("releaseId is not one of your releases.")
			}
			p.ReleaseID = &rid
		}
	}
	n, err := m.q.UpdateTrack(ctx, p)
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "tracks_isrc" {
		return conflict("Another track on the site already has that ISRC. Each recording has its own.")
	}
	if err != nil {
		return err
	}
	if n == 0 {
		return web.ErrNotFound
	}
	t, err := m.ownTrack(r, id, me)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, t)
	return nil
}

// releaseAsSingle makes a one-track release of a track that is in none:
// kind single, titled like the track (or as given), with the track's own
// artwork moved to it.
func (m *Module) releaseAsSingle(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	me := web.IdentityFrom(ctx).ArtistID
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var in struct {
		Title       *string     `json:"title"`
		ReleaseDate opt[string] `json:"releaseDate"`
	}
	if err := web.DecodeJSON(w, r, &in); err != nil {
		return err
	}
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	q := m.q.WithTx(tx)
	t, err := q.LockTrackForSingle(ctx, store.LockTrackForSingleParams{ID: id, ArtistID: me})
	if errors.Is(err, pgx.ErrNoRows) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	if t.ReleaseID != nil {
		return conflict("This track is already in a release.")
	}
	if t.Status == "taken_down" {
		return conflict("This track was taken down.")
	}
	if t.Status == "held" {
		return conflict("This track is held for review, so it can't be released until an admin has checked it.")
	}
	title := t.Title
	if in.Title != nil {
		if title, err = cleanTitle(*in.Title); err != nil {
			return err
		}
	}
	p := store.InsertReleaseParams{ArtistID: me, Title: title, Kind: "single", Genres: []string{}}
	if in.ReleaseDate.Set && !in.ReleaseDate.Null {
		if p.ReleaseDate, err = parseDate(in.ReleaseDate.Value); err != nil {
			return err
		}
	}
	relID, err := q.InsertRelease(ctx, p)
	if err != nil {
		return err
	}
	if err := q.MakeTrackSingle(ctx, store.MakeTrackSingleParams{ID: id, ReleaseID: &relID}); err != nil {
		return err
	}
	if t.ArtworkKey != nil {
		if err := q.SetNewReleaseArtwork(ctx, store.SetNewReleaseArtworkParams{ID: relID, ArtworkKey: t.ArtworkKey, ArtworkColor: t.ArtworkColor}); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	rel, err := m.oneRelease(ctx, relID, &me, false)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, rel)
	return nil
}

// deleteTrack withdraws a track (see removeTrack). Taking a live track away
// from members needs a fresh confirmation; drafts and other non-live tracks
// do not.
func (m *Module) deleteTrack(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	ident := web.IdentityFrom(ctx)
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	t, err := m.q.WithTx(tx).LockOwnTrack(ctx, store.LockOwnTrackParams{ID: id, ArtistID: ident.ArtistID})
	if errors.Is(err, pgx.ErrNoRows) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	if t.Status == StatusLive && !ident.Fresh() {
		return web.ErrConfirmation
	}
	if err := removeTrack(ctx, tx, t.ID, t.Status, t.OriginalKey); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (m *Module) getOwnTrack(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	t, err := m.ownTrack(r, id, web.IdentityFrom(r.Context()).ArtistID)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, t)
	return nil
}

// ownTracks lists every track of the artist, newest first, whatever its
// status and whether or not it is in a release.
func (m *Module) ownTracks(w http.ResponseWriter, r *http.Request) error {
	limit, cur, err := ParsePage(r)
	if err != nil {
		return err
	}
	items, next, err := m.loadTracks(r.Context(), web.IdentityFrom(r.Context()).ArtistID, false, cur, limit)
	if err != nil {
		return err
	}
	web.WriteJSON(w, http.StatusOK, List[Track]{Items: items, Next: next})
	return nil
}

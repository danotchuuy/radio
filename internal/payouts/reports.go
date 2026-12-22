package payouts

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/danotchuuy/radio/internal/payouts/store"
	"github.com/danotchuuy/radio/internal/web"
)

// The reports. Every query here is keyed by the caller's own user or artist id
// taken from the session, never from the request, so a member sees only their
// own allocations and an artist only their own figures. The artist reports are
// totals only: no query returns a listener's identity.

type artistCard struct {
	ID       uuid.UUID `json:"id"`
	Slug     string    `json:"slug"`
	Name     string    `json:"name"`
	ImageURL *string   `json:"imageUrl"`
}

func (m *Module) card(id uuid.UUID, slug, name string, imageKey *string) artistCard {
	c := artistCard{ID: id, Slug: slug, Name: name}
	if imageKey != nil && *imageKey != "" {
		u := m.d.Cfg.MediaBaseURL + "/art/" + *imageKey
		c.ImageURL = &u
	}
	return c
}

type memberArtist struct {
	Artist      artistCard `json:"artist"`
	Seconds     int64      `json:"seconds"`
	AmountCents int64      `json:"amountCents"`
}

type memberMonth struct {
	Month            string         `json:"month"`
	Closed           bool           `json:"closed"`
	FeeCents         int64          `json:"feeCents"`
	ProcessingCents  int64          `json:"processingCents"`
	SiteShareCents   int64          `json:"siteShareCents"`
	DistributedCents int64          `json:"distributedCents"`
	Artists          []memberArtist `json:"artists"`
}

// monthParam reads ?month=. Without it the default is used.
func monthParam(r *http.Request, def time.Time) (time.Time, error) {
	s := r.URL.Query().Get("month")
	if s == "" {
		return def, nil
	}
	t, err := parseMonth(s)
	if err != nil {
		return time.Time{}, errInvalid("The month must look like 2025-01.")
	}
	return t, nil
}

// handleMemberMonth is "where my fee went". Without ?month= it shows the most
// recently closed month, or the current month when none has closed.
//
// For a closed month the amounts are what the ledger holds: money held for
// review still shows against the artist it was allocated to; money returned
// after a confirmed flag shows against the artists who received it; a charge
// that was refunded or disputed is left out altogether, and one recorded after
// the month closed appears once the next close has allocated it. The site share is
// whatever of the fee is neither processing nor distributed, so the four
// figures always add up. For a month still open only the fee, the processing
// cost and the listening so far are known.
func (m *Module) handleMemberMonth(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	user := web.IdentityFrom(ctx).UserID
	q := store.New(m.d.Pool)

	def := monthStart(m.now())
	if latest, err := q.LatestClosedMonth(ctx); err == nil {
		def = latest.Time
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return m.internal(r, err)
	}
	month, err := monthParam(r, def)
	if err != nil {
		return err
	}
	closed, err := q.IsMonthClosed(ctx, pgDate(month))
	if err != nil {
		return m.internal(r, err)
	}
	charges, err := q.MemberMonthCharges(ctx, store.MemberMonthChargesParams{UserID: user, Month: pgDate(month), AllocatedOnly: closed})
	if err != nil {
		return m.internal(r, err)
	}
	out := memberMonth{
		Month: formatMonth(month), Closed: closed,
		FeeCents: charges.FeeCents, ProcessingCents: charges.ProcessingCents,
		Artists: []memberArtist{},
	}
	if closed {
		rows, err := q.MemberMonthAllocations(ctx, store.MemberMonthAllocationsParams{UserID: user, Month: pgDate(month)})
		if err != nil {
			return m.internal(r, err)
		}
		for _, a := range rows {
			out.Artists = append(out.Artists, memberArtist{m.card(a.ID, a.Slug, a.Name, a.ImageKey), a.TotalSeconds, a.TotalCents})
			out.DistributedCents += a.TotalCents
		}
		out.SiteShareCents = max(out.FeeCents-out.ProcessingCents-out.DistributedCents, 0)
	} else {
		rows, err := q.MemberLiveListening(ctx, store.MemberLiveListeningParams{
			UserID: user, MonthStart: month, MonthEnd: month.AddDate(0, 1, 0),
		})
		if err != nil {
			return m.internal(r, err)
		}
		for _, a := range rows {
			out.Artists = append(out.Artists, memberArtist{m.card(a.ID, a.Slug, a.Name, a.ImageKey), a.TotalSeconds, 0})
		}
	}
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}

type dashboardTrack struct {
	TrackID uuid.UUID `json:"trackId"`
	Title   string    `json:"title"`
	Plays   int64     `json:"plays"`
	Seconds int64     `json:"seconds"`
}

type dashboardMonth struct {
	Month       string `json:"month"`
	EarnedCents int64  `json:"earnedCents"`
	Listeners   int64  `json:"listeners"`
}

type artistDashboard struct {
	Month     string `json:"month"`
	Closed    bool   `json:"closed"`
	Plays     int64  `json:"plays"`
	Listeners int64  `json:"listeners"`
	Seconds   int64  `json:"seconds"`
	// Plays by Twitch subscribers without a membership: not paid out.
	SubscriberPlays int64 `json:"subscriberPlays"`
	// The same for patrons let in by Patreon.
	PatronPlays  int64            `json:"patronPlays"`
	InvitedPlays int64            `json:"invitedPlays"`
	EarnedCents  int64            `json:"earnedCents"`
	HeldCents    int64            `json:"heldCents"`
	BalanceCents int64            `json:"balanceCents"`
	Tracks       []dashboardTrack `json:"tracks"`
	History      []dashboardMonth `json:"history"`
}

// handleArtistDashboard shows one month (default: the current one). Listening
// figures are live. earnedCents and heldCents exist only once the month has
// closed; balanceCents is the artist's running balance across all months (what
// the next payout would be), whichever month is shown. History is the last
// twelve closed months.
func (m *Module) handleArtistDashboard(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	artist := web.IdentityFrom(ctx).ArtistID
	q := store.New(m.d.Pool)

	month, err := monthParam(r, monthStart(m.now()))
	if err != nil {
		return err
	}
	end := month.AddDate(0, 1, 0)
	out := artistDashboard{Month: formatMonth(month), Tracks: []dashboardTrack{}, History: []dashboardMonth{}}

	if out.Closed, err = q.IsMonthClosed(ctx, pgDate(month)); err != nil {
		return m.internal(r, err)
	}
	stats, err := q.ArtistMonthListening(ctx, store.ArtistMonthListeningParams{ArtistID: artist, MonthStart: month, MonthEnd: end})
	if err != nil {
		return m.internal(r, err)
	}
	out.Plays, out.Listeners, out.Seconds = stats.Plays, stats.Listeners, stats.Seconds
	if out.SubscriberPlays, err = q.ArtistMonthSubscriberPlays(ctx, store.ArtistMonthSubscriberPlaysParams{ArtistID: artist, MonthStart: month, MonthEnd: end}); err != nil {
		return m.internal(r, err)
	}
	if out.InvitedPlays, err = q.ArtistMonthInvitedPlays(ctx, store.ArtistMonthInvitedPlaysParams{ArtistID: artist, MonthStart: month, MonthEnd: end}); err != nil {
		return m.internal(r, err)
	}
	if out.PatronPlays, err = q.ArtistMonthPatronPlays(ctx, store.ArtistMonthPatronPlaysParams{ArtistID: artist, MonthStart: month, MonthEnd: end}); err != nil {
		return m.internal(r, err)
	}

	tracks, err := q.ArtistMonthTracks(ctx, store.ArtistMonthTracksParams{ArtistID: artist, MonthStart: month, MonthEnd: end})
	if err != nil {
		return m.internal(r, err)
	}
	for _, t := range tracks {
		out.Tracks = append(out.Tracks, dashboardTrack{t.ID, t.Title, t.Plays, t.TotalSeconds})
	}
	if out.Closed {
		money, err := q.ArtistMonthMoney(ctx, store.ArtistMonthMoneyParams{ArtistID: artist, Month: pgDate(month)})
		if err != nil {
			return m.internal(r, err)
		}
		out.EarnedCents, out.HeldCents = money.EarnedCents, money.HeldCents
	}
	if out.BalanceCents, err = q.ArtistBalance(ctx, artist); err != nil {
		return m.internal(r, err)
	}
	history, err := q.ArtistHistory(ctx, artist)
	if err != nil {
		return m.internal(r, err)
	}
	for _, h := range history {
		out.History = append(out.History, dashboardMonth{formatMonth(h.Month.Time), h.EarnedCents, h.Listeners})
	}
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}

// Lists -----------------------------------------------------------------------

type page struct {
	limit, offset int32
}

// pageParams reads ?cursor=&limit=. The cursor is the offset of the next page.
func pageParams(r *http.Request) (page, error) {
	p := page{limit: 50}
	if s := r.URL.Query().Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return p, errInvalid("The limit is not valid.")
		}
		p.limit = int32(min(n, 200))
	}
	if s := r.URL.Query().Get("cursor"); s != "" {
		n, err := strconv.ParseInt(s, 10, 32)
		if err != nil || n < 0 {
			return p, errInvalid("The cursor is not valid.")
		}
		p.offset = int32(n)
	}
	return p, nil
}

// writeList sends one page. The query asks for limit+1 rows, so an extra row
// means there is another page.
func writeList[T any](w http.ResponseWriter, p page, items []T) {
	next := ""
	if len(items) > int(p.limit) {
		items = items[:p.limit]
		next = strconv.Itoa(int(p.offset + p.limit))
	}
	if items == nil {
		items = []T{}
	}
	web.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "next": next})
}

type payoutJSON struct {
	ID          uuid.UUID  `json:"id"`
	Month       string     `json:"month"`
	AmountCents int64      `json:"amountCents"`
	Status      string     `json:"status"`
	PaidAt      *time.Time `json:"paidAt"`
}

func (m *Module) handleArtistPayouts(w http.ResponseWriter, r *http.Request) error {
	p, err := pageParams(r)
	if err != nil {
		return err
	}
	rows, err := store.New(m.d.Pool).ListArtistPayouts(r.Context(), store.ListArtistPayoutsParams{
		ArtistID: web.IdentityFrom(r.Context()).ArtistID, Limit: p.limit + 1, Offset: p.offset,
	})
	if err != nil {
		return m.internal(r, err)
	}
	items := make([]payoutJSON, 0, len(rows))
	for _, row := range rows {
		item := payoutJSON{ID: row.ID, Month: formatMonth(row.Month.Time), AmountCents: row.AmountCents, Status: row.Status}
		if row.PaidAt != nil {
			t := row.PaidAt.UTC()
			item.PaidAt = &t
		}
		items = append(items, item)
	}
	writeList(w, p, items)
	return nil
}

type closeJSON struct {
	Month    string          `json:"month"`
	ClosedAt time.Time       `json:"closedAt"`
	Summary  json.RawMessage `json:"summary"`
}

func (m *Module) handleAdminMonths(w http.ResponseWriter, r *http.Request) error {
	p, err := pageParams(r)
	if err != nil {
		return err
	}
	rows, err := store.New(m.d.Pool).ListCloses(r.Context(), store.ListClosesParams{Limit: p.limit + 1, Offset: p.offset})
	if err != nil {
		return m.internal(r, err)
	}
	items := make([]closeJSON, 0, len(rows))
	for _, row := range rows {
		items = append(items, closeJSON{formatMonth(row.Month.Time), row.ClosedAt.UTC(), json.RawMessage(row.Summary)})
	}
	writeList(w, p, items)
	return nil
}

type flagJSON struct {
	ID        uuid.UUID       `json:"id"`
	Month     string          `json:"month"`
	UserID    *uuid.UUID      `json:"userId"`
	Artist    *artistCard     `json:"artist"`
	Reason    string          `json:"reason"`
	Details   json.RawMessage `json:"details"`
	Status    string          `json:"status"`
	CreatedAt time.Time       `json:"createdAt"`
}

func (m *Module) flagJSON(row store.ListFlagsRow) flagJSON {
	f := flagJSON{
		ID: row.ID, Month: formatMonth(row.Month.Time), UserID: row.UserID, Reason: row.Reason,
		Details: json.RawMessage(row.Details), Status: row.Status, CreatedAt: row.CreatedAt.UTC(),
	}
	if row.ArtistID != nil && row.ArtistSlug != nil && row.ArtistName != nil {
		c := m.card(*row.ArtistID, *row.ArtistSlug, *row.ArtistName, row.ArtistImageKey)
		f.Artist = &c
	}
	return f
}

func (m *Module) handleAdminFlags(w http.ResponseWriter, r *http.Request) error {
	p, err := pageParams(r)
	if err != nil {
		return err
	}
	status := r.URL.Query().Get("status")
	switch status {
	case "", "open", "cleared", "confirmed":
	default:
		return errInvalid("The status must be open, cleared or confirmed.")
	}
	rows, err := store.New(m.d.Pool).ListFlags(r.Context(), store.ListFlagsParams{
		Status: status, RowLimit: p.limit + 1, RowOffset: p.offset,
	})
	if err != nil {
		return m.internal(r, err)
	}
	items := make([]flagJSON, 0, len(rows))
	for _, row := range rows {
		items = append(items, m.flagJSON(row))
	}
	writeList(w, p, items)
	return nil
}

type adminPayoutJSON struct {
	payoutJSON
	Artist           artistCard `json:"artist"`
	NeedsReview      bool       `json:"needsReview"`
	FailureReason    *string    `json:"failureReason"`
	StripeTransferID *string    `json:"stripeTransferId"`
	CreatedAt        time.Time  `json:"createdAt"`
}

// handleAdminPayouts lists payouts, newest first. needsReview marks a pending
// payout past the retry window: the run will not touch it again, so a person
// has to settle it with POST /api/admin/payouts/{id}/resolve.
func (m *Module) handleAdminPayouts(w http.ResponseWriter, r *http.Request) error {
	p, err := pageParams(r)
	if err != nil {
		return err
	}
	status := r.URL.Query().Get("status")
	switch status {
	case "", "pending", "paid", "failed":
	default:
		return errInvalid("The status must be pending, paid or failed.")
	}
	arg := store.ListAdminPayoutsParams{Status: status, RowLimit: p.limit + 1, RowOffset: p.offset}
	if r.URL.Query().Get("month") != "" {
		month, err := monthParam(r, time.Time{})
		if err != nil {
			return err
		}
		arg.Month = pgDate(month)
	}
	rows, err := store.New(m.d.Pool).ListAdminPayouts(r.Context(), arg)
	if err != nil {
		return m.internal(r, err)
	}
	now := m.now()
	items := make([]adminPayoutJSON, 0, len(rows))
	for _, row := range rows {
		item := adminPayoutJSON{
			payoutJSON:       payoutJSON{ID: row.ID, Month: formatMonth(row.Month.Time), AmountCents: row.AmountCents, Status: row.Status},
			Artist:           m.card(row.ArtistID, row.ArtistSlug, row.ArtistName, row.ArtistImageKey),
			NeedsReview:      row.Status == "pending" && now.Sub(row.CreatedAt) > staleAfter,
			FailureReason:    row.FailureReason,
			StripeTransferID: row.StripeTransferID,
			CreatedAt:        row.CreatedAt.UTC(),
		}
		if row.PaidAt != nil {
			t := row.PaidAt.UTC()
			item.PaidAt = &t
		}
		items = append(items, item)
	}
	writeList(w, p, items)
	return nil
}

// ReviewCounts says how many fraud flags are open and how many payouts need a
// person to settle them, for the admin review page.
func (m *Module) ReviewCounts(ctx context.Context) (flags, payouts int64, err error) {
	q := store.New(m.d.Pool)
	if flags, err = q.CountOpenFlags(ctx); err != nil {
		return 0, 0, err
	}
	payouts, err = q.CountStalePayouts(ctx, m.now().Add(-staleAfter))
	return flags, payouts, err
}

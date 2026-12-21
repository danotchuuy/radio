package payouts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/danotchuuy/radio/internal/audit"
	"github.com/danotchuuy/radio/internal/payouts/store"
	"github.com/danotchuuy/radio/internal/web"
)

// Advisory lock keys. runLock is held for a whole run so two runs never
// overlap. ledgerLock is taken inside every transaction that rewrites
// allocation statuses or adds allocation rows (the close and flag resolution),
// so those never interleave.
const (
	runLockKey    int64 = 0x7261_6469_6f70_6179 // "radiopay"
	ledgerLockKey int64 = 0x7261_6469_6f6c_6567 // "radioleg"
)

var ErrMonthNotEnded = errors.New("payouts: the month has not ended")

// CloseSummary is stored in monthly_closes.summary when a month closes. For
// the charges that were allocated,
// charged = processing + site_share + distributed + unallocated.
type CloseSummary struct {
	SiteShareBPS int64 `json:"site_share_bps"`

	Charges            int   `json:"charges"`          // charges allocated (net of the excluded ones)
	ChargedCents       int64 `json:"charged_cents"`    // what those members paid, net of partial refunds
	ProcessingCents    int64 `json:"processing_cents"` // card processing
	SiteShareCents     int64 `json:"site_share_cents"`
	DistributedCents   int64 `json:"distributed_cents"`    // written to artists
	ListeningCents     int64 `json:"listening_cents"`      // ... by the member's own listening
	InactiveSplitCents int64 `json:"inactive_split_cents"` // ... by site-wide listening, for members who did not listen
	Allocations        int   `json:"allocations"`

	// Distributable money with nobody to give it to: a member who did not
	// listen in a month when nobody listened to anything. It stays with the site.
	UnallocatedCharges int   `json:"unallocated_charges"`
	UnallocatedCents   int64 `json:"unallocated_cents"`

	ExcludedCharges      int   `json:"excluded_charges"`       // fully refunded or disputed before the close
	ExcludedCents        int64 `json:"excluded_cents"`         // what those charges were for
	PartialRefundCharges int   `json:"partial_refund_charges"` // allocated on the net amount
	PartialRefundCents   int64 `json:"partial_refund_cents"`

	// Charges whose processing fee was still the billing side's estimate when
	// the month closed. They were allocated on the estimate, for good.
	EstimatedFeeCharges int `json:"estimated_fee_charges"`

	// Charges recorded for a month that had already closed, picked up by this
	// close. They are included in the totals above.
	LateCharges      int   `json:"late_charges"`
	LateChargedCents int64 `json:"late_charged_cents"`

	// Earlier months' charges refunded or disputed since they closed.
	ReversedCharges int   `json:"reversed_charges"`
	ReversedCents   int64 `json:"reversed_cents"`    // taken back from artists (a positive number)
	VoidedHeldCents int64 `json:"voided_held_cents"` // held allocations of those charges, cancelled

	Flags     int   `json:"flags"`
	HeldCents int64 `json:"held_cents"`
}

// RunResult describes one run.
type RunResult struct {
	Month         string
	Skipped       string        // why nothing was done, if nothing was
	ClosedNow     bool          // this run closed the month (false: it was already closed)
	Summary       *CloseSummary // set when ClosedNow
	PayoutsPaid   int
	PayoutsFailed int
	// Transfers that were interrupted or timed out, so their outcome is not
	// known. They stay pending and are asked again, same key, by the next run.
	PayoutsUnresolved int
	// Pending payouts too old to ask about again (see staleAfter). A person
	// must check the payment provider and settle each one.
	PayoutsNeedReview []uuid.UUID
	PaidCents         int64
}

// RunMonth closes the month if it is not closed yet, then pays artists. Every
// step can be repeated: a closed month is never recomputed, a payout row is
// unique per month and artist, and a transfer is always retried with the key
// stored on its row.
func (m *Module) RunMonth(ctx context.Context, month time.Time) (*RunResult, error) {
	month = monthStart(month)
	res := &RunResult{Month: formatMonth(month)}
	if !m.d.Cfg.SiteActive {
		res.Skipped = "this site is not active"
		return res, nil
	}
	if !m.monthEnded(month) {
		return nil, fmt.Errorf("%w: %s", ErrMonthNotEnded, formatMonth(month))
	}

	unlock, err := m.lockRun(ctx)
	if err != nil {
		return nil, fmt.Errorf("payouts: run lock: %w", err)
	}
	defer unlock()

	m.backfillFees(ctx, month)
	summary, err := m.closeMonth(ctx, month)
	if err != nil {
		return nil, fmt.Errorf("payouts: close %s: %w", formatMonth(month), err)
	}
	if summary != nil {
		res.ClosedNow, res.Summary = true, summary
	}
	if err := m.payArtists(ctx, month, res); err != nil {
		return res, fmt.Errorf("payouts: pay %s: %w", formatMonth(month), err)
	}
	return res, nil
}

// backfillFees asks the billing side to replace estimated processing fees
// with the real ones before a month is closed on them. It is best effort: a
// failure is logged and the close goes ahead, counting what is still estimated.
func (m *Module) backfillFees(ctx context.Context, month time.Time) {
	if m.fees == nil {
		return
	}
	closed, err := store.New(m.d.Pool).IsMonthClosed(ctx, pgDate(month))
	if err != nil || closed {
		return
	}
	n, err := m.fees.BackfillFees(ctx, month)
	if err != nil {
		m.d.Log.Error("payouts: fee backfill failed, closing on estimates", "month", formatMonth(month), "err", err)
		return
	}
	m.d.Log.Info("payouts: fee backfill", "month", formatMonth(month), "updated", n)
}

// lockRun takes the run lock, waiting for a run already in progress to finish.
//
// It is a session-level advisory lock on a connection of its own, so it lasts
// across the run's transactions and vanishes if the process dies. While
// waiting it holds no connection: runs queued behind one another must not
// starve the pool that the running one needs for its transactions.
func (m *Module) lockRun(ctx context.Context) (unlock func(), err error) {
	for {
		conn, err := m.d.Pool.Acquire(ctx)
		if err != nil {
			return nil, err
		}
		var got bool
		if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", runLockKey).Scan(&got); err != nil {
			conn.Release()
			return nil, err
		}
		if got {
			return func() {
				unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				defer cancel()
				if _, err := conn.Exec(unlockCtx, "SELECT pg_advisory_unlock($1)", runLockKey); err != nil {
					// Closing the connection releases the lock for certain.
					_ = conn.Conn().Close(unlockCtx)
				}
				conn.Release()
			}, nil
		}
		conn.Release()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// closeMonth writes the month's allocations, the reversals that have come due,
// the review holds and the monthly_closes row in one transaction: a month is
// either wholly closed or untouched. It returns nil when the month was already
// closed.
func (m *Module) closeMonth(ctx context.Context, month time.Time) (*CloseSummary, error) {
	rules, err := LoadRules(m.d.Cfg.AbuseRulesFile)
	if err != nil {
		return nil, err
	}
	var summary *CloseSummary
	err = pgx.BeginFunc(ctx, m.d.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", ledgerLockKey); err != nil {
			return err
		}
		q := store.New(tx)
		closed, err := q.IsMonthClosed(ctx, pgDate(month))
		if err != nil {
			return err
		}
		if closed {
			return nil
		}
		s := &CloseSummary{SiteShareBPS: m.d.Cfg.SiteShareBPS}
		listening, err := m.allocate(ctx, q, month, s)
		if err != nil {
			return fmt.Errorf("allocate: %w", err)
		}
		if err := m.reverse(ctx, q, month, s); err != nil {
			return fmt.Errorf("reverse: %w", err)
		}
		if err := m.review(ctx, q, month, rules, listening, s); err != nil {
			return fmt.Errorf("review: %w", err)
		}
		b, err := json.Marshal(s)
		if err != nil {
			return err
		}
		if err := q.InsertClose(ctx, store.InsertCloseParams{Month: pgDate(month), ClosedAt: m.now().UTC(), Summary: b}); err != nil {
			return err
		}
		summary = s
		return audit.Write(ctx, tx, audit.Entry{
			Actor: "payout-run", Action: "payout.run.closed",
			SubjectType: "month", SubjectID: formatMonth(month), Details: s,
		})
	})
	if err != nil {
		return nil, err
	}
	return summary, nil
}

// allocate divides every charge the close is responsible for: the month's own
// charges, and late ones, recorded for another month after that month closed.
// A late charge is split by the listening of its own month, but its rows carry
// the closing month, since that is the ledger month they become payable in.
// Every charge handled, whether or not it produced rows, is marked with the
// closing month so no close handles it again.
//
// It returns the closing month's listening (member -> artist -> credited
// seconds) for the review that follows.
//
// Refund rule at the close:
//   - a disputed charge, or one refunded in full, gets no allocation and is
//     also marked reversed so no later run looks at it again;
//   - a partly refunded charge is allocated on what the member still paid,
//     amount − refunded, less the whole processing fee (the card processor
//     keeps its fee on refunds);
//   - a charge whose processing fee is still an estimate is allocated on the
//     estimate and counted in the summary: one late fee must not hold up
//     everyone's month, and a closed month is not reopened when the real fee
//     arrives.
func (m *Module) allocate(ctx context.Context, q *store.Queries, month time.Time, s *CloseSummary) (map[uuid.UUID]map[uuid.UUID]int64, error) {
	charges, err := q.ChargesToAllocate(ctx, pgDate(month))
	if err != nil {
		return nil, err
	}
	type monthListening struct {
		byMember      map[uuid.UUID]map[uuid.UUID]int64
		memberWeights map[uuid.UUID][]Weight
		siteWeights   []Weight
	}
	loaded := map[time.Time]*monthListening{}
	load := func(of time.Time) (*monthListening, error) {
		if l, ok := loaded[of]; ok {
			return l, nil
		}
		rows, err := q.MonthListening(ctx, store.MonthListeningParams{MonthStart: of, MonthEnd: of.AddDate(0, 1, 0)})
		if err != nil {
			return nil, err
		}
		l := &monthListening{byMember: map[uuid.UUID]map[uuid.UUID]int64{}, memberWeights: map[uuid.UUID][]Weight{}}
		site := map[uuid.UUID]int64{}
		for _, r := range rows {
			if l.byMember[r.UserID] == nil {
				l.byMember[r.UserID] = map[uuid.UUID]int64{}
			}
			l.byMember[r.UserID][r.ArtistID] = r.Seconds
			l.memberWeights[r.UserID] = append(l.memberWeights[r.UserID], Weight{r.ArtistID, r.Seconds})
			site[r.ArtistID] += r.Seconds
		}
		for artist, seconds := range site {
			l.siteWeights = append(l.siteWeights, Weight{artist, seconds})
		}
		loaded[of] = l
		return l, nil
	}
	own, err := load(month)
	if err != nil {
		return nil, err
	}

	var out []store.InsertAllocationsParams
	var handled, excluded []uuid.UUID
	for _, c := range charges {
		handled = append(handled, c.ID)
		chargeMonth := monthStart(c.Month.Time)
		if !chargeMonth.Equal(month) {
			s.LateCharges++
			s.LateChargedCents += c.AmountCents
		}
		if c.Disputed || c.RefundedCents >= c.AmountCents {
			excluded = append(excluded, c.ID)
			s.ExcludedCharges++
			s.ExcludedCents += c.AmountCents
			continue
		}
		if c.RefundedCents > 0 {
			s.PartialRefundCharges++
			s.PartialRefundCents += c.RefundedCents
		}
		if c.ProcessingFeeEstimated {
			s.EstimatedFeeCharges++
		}
		b := Distribute(c.AmountCents-max(c.RefundedCents, 0), c.ProcessingFeeCents, m.d.Cfg.SiteShareBPS)
		s.Charges++
		s.ChargedCents += b.ChargedCents
		s.ProcessingCents += b.ProcessingCents
		s.SiteShareCents += b.SiteShareCents
		if b.DistributableCents == 0 {
			continue
		}
		l, err := load(chargeMonth)
		if err != nil {
			return nil, err
		}
		kind, weights := "listening", l.memberWeights[c.UserID]
		if len(weights) == 0 {
			kind, weights = "inactive_split", l.siteWeights
		}
		shares := Split(b.DistributableCents, weights)
		if shares == nil {
			s.UnallocatedCharges++
			s.UnallocatedCents += b.DistributableCents
			continue
		}
		s.DistributedCents += b.DistributableCents
		if kind == "listening" {
			s.ListeningCents += b.DistributableCents
		} else {
			s.InactiveSplitCents += b.DistributableCents
		}
		for _, sh := range shares {
			row := store.InsertAllocationsParams{
				Month: pgDate(month), UserID: c.UserID, ArtistID: sh.ArtistID, ChargeID: c.ID,
				Kind: kind, Seconds: sh.Seconds, AmountCents: sh.AmountCents, Status: "final",
			}
			if kind == "inactive_split" {
				// Not this member's listening: the seconds column stays zero, and
				// artists whose share rounds to nothing get no row.
				if sh.AmountCents == 0 {
					continue
				}
				row.Seconds = 0
			}
			out = append(out, row)
		}
	}
	if len(out) > 0 {
		n, err := q.InsertAllocations(ctx, out)
		if err != nil {
			return nil, err
		}
		if n != int64(len(out)) {
			return nil, fmt.Errorf("wrote %d of %d allocations", n, len(out))
		}
	}
	s.Allocations = len(out)
	if len(excluded) > 0 {
		if err := q.MarkChargesReversed(ctx, store.MarkChargesReversedParams{Month: pgDate(month), Ids: excluded}); err != nil {
			return nil, err
		}
	}
	if len(handled) > 0 {
		if err := q.MarkChargesAllocated(ctx, store.MarkChargesAllocatedParams{Month: pgDate(month), Ids: handled}); err != nil {
			return nil, err
		}
	}
	return own.byMember, nil
}

// reverse takes back the allocations of charges handled by an earlier close
// that have since been disputed or refunded in full. Each artist gets
// one negative 'reversal' row in the month now closing, equal to what the
// charge was paying them (their final and released rows, including amounts
// returned to them after a confirmed flag). Allocations of the charge still
// held for review are cancelled instead (status 'returned'), since that money
// was never payable. The charge is then marked so it is never reversed twice.
//
// A partial refund that arrives after the month closed is not clawed back.
func (m *Module) reverse(ctx context.Context, q *store.Queries, month time.Time, s *CloseSummary) error {
	ids, err := q.ReversalCandidates(ctx, pgDate(month))
	if err != nil || len(ids) == 0 {
		return err
	}
	totals, err := q.ChargeTotalsForReversal(ctx, ids)
	if err != nil {
		return err
	}
	var out []store.InsertAllocationsParams
	for _, t := range totals {
		if t.AmountCents == 0 {
			continue
		}
		out = append(out, store.InsertAllocationsParams{
			Month: pgDate(month), UserID: t.UserID, ArtistID: t.ArtistID, ChargeID: t.ChargeID,
			Kind: "reversal", Seconds: 0, AmountCents: -t.AmountCents, Status: "final",
		})
		s.ReversedCents += t.AmountCents
	}
	if len(out) > 0 {
		if _, err := q.InsertAllocations(ctx, out); err != nil {
			return err
		}
	}
	voided, err := q.VoidHeldForCharges(ctx, ids)
	if err != nil {
		return err
	}
	s.VoidedHeldCents = voided.AmountCents
	s.ReversedCharges = len(ids)
	return q.MarkChargesReversed(ctx, store.MarkChargesReversedParams{Month: pgDate(month), Ids: ids})
}

// review applies the abuse rules to the month's listening allocations, holds
// the ones they catch and opens a flag for each finding.
func (m *Module) review(ctx context.Context, q *store.Queries, month time.Time, rules Rules,
	listening map[uuid.UUID]map[uuid.UUID]int64, s *CloseSummary) error {
	end := month.AddDate(0, 1, 0)
	allocs, err := q.MonthListeningAllocations(ctx, pgDate(month))
	if err != nil || len(allocs) == 0 {
		return err
	}
	in := reviewInput{MonthEnd: end, Listening: listening, ArtistIncome: map[uuid.UUID]int64{}, NewUsers: map[uuid.UUID]bool{}}
	users := map[uuid.UUID]bool{}
	for _, a := range allocs {
		in.Allocations = append(in.Allocations, reviewAllocation{a.ID, a.UserID, a.ArtistID, a.AmountCents})
		users[a.UserID] = true
	}
	income, err := q.MonthIncomeByArtist(ctx, pgDate(month))
	if err != nil {
		return err
	}
	for _, r := range income {
		in.ArtistIncome[r.ArtistID] = r.AmountCents
	}
	addresses, err := q.MonthAddressListening(ctx, store.MonthAddressListeningParams{MonthStart: month, MonthEnd: end})
	if err != nil {
		return err
	}
	for _, r := range addresses {
		in.Addresses = append(in.Addresses, addressListen{string(r.IpHash), r.ArtistID, r.UserID})
	}
	fresh, err := q.UsersCreatedSince(ctx, store.UsersCreatedSinceParams{
		Since: end.AddDate(0, 0, -rules.NewAccounts.MaxAccountDays), Ids: sortedIDs(users),
	})
	if err != nil {
		return err
	}
	for _, id := range fresh {
		in.NewUsers[id] = true
	}

	held := map[uuid.UUID]bool{}
	for _, d := range evaluateRules(rules, in) {
		details := d.Details
		details["allocation_ids"] = d.AllocationIDs
		details["held_cents"] = d.HeldCents
		b, err := json.Marshal(details)
		if err != nil {
			return err
		}
		artist := d.ArtistID
		if _, err := q.InsertFlag(ctx, store.InsertFlagParams{
			Month: pgDate(month), UserID: d.UserID, ArtistID: &artist, Reason: d.Reason, Details: b,
		}); err != nil {
			return err
		}
		n, err := q.HoldAllocations(ctx, d.AllocationIDs)
		if err != nil {
			return err
		}
		_ = n // an allocation named by two flags is held once
		s.Flags++
		for _, id := range d.AllocationIDs {
			held[id] = true
		}
	}
	for _, a := range allocs {
		if held[a.ID] {
			s.HeldCents += a.AmountCents
		}
	}
	return nil
}

// staleAfter is how old a pending payout may be and still be asked about
// again. Payment providers forget idempotency keys after about a day; past
// that, repeating the request could move the money a second time.
const staleAfter = 20 * time.Hour

const needsReviewNote = "outcome unknown: the transfer may or may not have been made; check the payment provider and resolve by hand"

func payable(enabled, paused bool, suspendedAt *time.Time, account *string) bool {
	return enabled && !paused && suspendedAt == nil && account != nil && *account != ""
}

// payArtists pays what is owed, in three steps that each commit on their own:
//
//  1. Failed payouts from this or an earlier month are put back in flight, but
//     only while the artist may be paid and is still owed at least that
//     amount. The amount and the key never change.
//  2. Every payable artist with no payout row for this month and a balance at
//     or above the minimum gets a pending row for the whole balance. Paused,
//     suspended, unverified and unconnected artists are skipped; their
//     balance carries forward.
//  3. Every pending row is sent, with the key stored on it, and marked paid or
//     failed. A row left pending by an earlier run (a crash, a timeout) is
//     sent again while it is younger than staleAfter: the key makes the
//     second call return the first transfer. An older one is not touched: it
//     stays pending and is raised for a person to settle.
//
// The balance counts paid and pending payouts, so money in flight is never
// paid twice, while a failed payout's amount returns to the balance and carries
// forward.
func (m *Module) payArtists(ctx context.Context, month time.Time, res *RunResult) error {
	minimum := max(m.d.Cfg.PayoutMinCents, 1) // a zero or negative balance never pays
	now := m.now().UTC()
	fresh := map[uuid.UUID]bool{} // put in flight by this run

	err := pgx.BeginFunc(ctx, m.d.Pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		failed, err := q.OpenPayouts(ctx, store.OpenPayoutsParams{Status: "failed", Month: pgDate(month)})
		if err != nil {
			return err
		}
		for _, p := range failed {
			if !payable(p.PayoutsEnabled, p.PayoutsPaused, p.SuspendedAt, p.StripeAccountID) {
				continue
			}
			balance, err := q.ArtistBalance(ctx, p.ArtistID)
			if err != nil {
				return err
			}
			if balance < p.AmountCents {
				continue
			}
			if _, err := q.ReclaimFailedPayout(ctx, p.ID); err != nil {
				return err
			}
			fresh[p.ID] = true
		}
		artists, err := q.PayableArtists(ctx, pgDate(month))
		if err != nil {
			return err
		}
		for _, a := range artists {
			if a.BalanceCents < minimum {
				continue
			}
			id, err := q.InsertPayout(ctx, store.InsertPayoutParams{
				Month: pgDate(month), ArtistID: a.ID, AmountCents: a.BalanceCents,
				IdempotencyKey: fmt.Sprintf("payout:%s:%s", formatMonth(month), a.ID), CreatedAt: now,
			})
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			fresh[id] = true
		}
		return nil
	})
	if err != nil {
		// Nothing committed, so nothing was put in flight.
		return err
	}

	pending, err := store.New(m.d.Pool).OpenPayouts(ctx, store.OpenPayoutsParams{Status: "pending", Month: pgDate(month)})
	if err != nil {
		return err
	}
	for _, p := range pending {
		if !fresh[p.ID] && now.Sub(p.CreatedAt) > staleAfter {
			if err := m.raiseForReview(ctx, p, res); err != nil {
				return err
			}
			continue
		}
		if err := m.send(ctx, p, res); err != nil {
			return err
		}
	}
	return nil
}

// raiseForReview leaves an old pending payout alone and records, once, that a
// person has to settle it (POST /api/admin/payouts/{id}/resolve).
func (m *Module) raiseForReview(ctx context.Context, p store.OpenPayoutsRow, res *RunResult) error {
	res.PayoutsNeedReview = append(res.PayoutsNeedReview, p.ID)
	return pgx.BeginFunc(ctx, m.d.Pool, func(tx pgx.Tx) error {
		note := needsReviewNote
		n, err := store.New(tx).FlagPayoutForReview(ctx, store.FlagPayoutForReviewParams{ID: p.ID, Note: &note})
		if err != nil || n == 0 {
			return err // already raised by an earlier run
		}
		return audit.Write(ctx, tx, audit.Entry{
			Actor: "payout-run", Action: "payout.needs_review", SubjectType: "payout", SubjectID: p.ID.String(),
			Details: map[string]any{
				"month": formatMonth(p.Month.Time), "artist_id": p.ArtistID, "amount_cents": p.AmountCents,
				"idempotency_key": p.IdempotencyKey, "pending_since": p.CreatedAt.UTC(),
			},
		})
	})
}

// send makes one transfer and records the outcome. It returns an error only
// when the run should stop; a refused transfer is recorded and the run goes on.
func (m *Module) send(ctx context.Context, p store.OpenPayoutsRow, res *RunResult) error {
	payoutMonth := formatMonth(p.Month.Time)
	var transferID string
	var terr error
	if p.StripeAccountID == nil || *p.StripeAccountID == "" {
		terr = errors.New("the artist has no connected payout account")
	} else {
		transferID, terr = m.transfer.CreateTransfer(ctx, *p.StripeAccountID, p.AmountCents, p.IdempotencyKey,
			fmt.Sprintf("%s payout %s", m.d.Cfg.SiteName, payoutMonth))
		if terr == nil && transferID == "" {
			terr = errors.New("the transfer returned no id")
		}
	}
	if terr != nil && (ctx.Err() != nil || errors.Is(terr, context.DeadlineExceeded) || errors.Is(terr, context.Canceled)) {
		// Interrupted or timed out: the transfer may or may not have happened.
		// The row stays pending, counted against the balance, and the next run
		// asks again with the same key (while the key is young enough).
		res.PayoutsUnresolved++
		m.d.Log.Warn("payout transfer outcome unknown, left pending", "payout", p.ID, "err", terr)
		return ctx.Err()
	}

	// Recording the outcome must not be lost to a shutdown that arrives now.
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	return pgx.BeginFunc(recordCtx, m.d.Pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		entry := audit.Entry{Actor: "payout-run", SubjectType: "payout", SubjectID: p.ID.String()}
		details := map[string]any{
			"month": payoutMonth, "artist_id": p.ArtistID, "amount_cents": p.AmountCents,
			"idempotency_key": p.IdempotencyKey,
		}
		if terr != nil {
			reason := terr.Error()
			if len(reason) > 500 {
				reason = reason[:500]
			}
			if _, err := q.MarkPayoutFailed(recordCtx, store.MarkPayoutFailedParams{ID: p.ID, Reason: &reason}); err != nil {
				return err
			}
			details["reason"] = reason
			entry.Action, entry.Details = "payout.failed", details
			res.PayoutsFailed++
		} else {
			if err := m.markPaid(recordCtx, tx, p.ID, p.ArtistID, p.Month.Time, p.AmountCents, transferID); err != nil {
				return err
			}
			details["transfer_id"] = transferID
			entry.Action, entry.Details = "payout.paid", details
			res.PayoutsPaid++
			res.PaidCents += p.AmountCents
		}
		return audit.Write(recordCtx, tx, entry)
	})
}

// markPaid marks a pending payout paid and, in the same transaction, queues
// the notice to the artist. The notice is a job of its own, so a mail failure
// can never undo or delay the payout.
func (m *Module) markPaid(ctx context.Context, tx pgx.Tx, id, artistID uuid.UUID, month time.Time, amountCents int64, transferID string) error {
	now := m.now().UTC()
	n, err := store.New(tx).MarkPayoutPaid(ctx, store.MarkPayoutPaidParams{ID: id, TransferID: &transferID, PaidAt: &now})
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("payout %s is no longer pending", id)
	}
	if m.notifier == nil || m.d.River == nil {
		return nil
	}
	_, err = m.d.River.InsertTx(ctx, tx, NoticeArgs{
		PayoutID: id, ArtistID: artistID, Month: formatMonth(month), AmountCents: amountCents,
	}, nil)
	return err
}

// ResolvePayout settles, by hand, a payout stuck pending with an unknown
// outcome, after a person has checked the payment provider.
//
// paid: the transfer was made; transferID is required and recorded, and the
// artist's notice is queued. failed: no transfer was made; the amount returns
// to the artist's balance and a later run pays it. Only a pending payout can
// be resolved, and not while a run is in progress.
func (m *Module) ResolvePayout(ctx context.Context, payoutID, reviewer uuid.UUID, outcome, transferID string) error {
	transferID = strings.TrimSpace(transferID)
	switch {
	case outcome != "paid" && outcome != "failed":
		return errInvalid("The outcome must be paid or failed.")
	case outcome == "paid" && transferID == "":
		return errInvalid("A transfer id is required to mark a payout paid.")
	}
	conn, err := m.d.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		// The run sends pending payouts; do not settle one under its feet.
		var free bool
		if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1)", runLockKey).Scan(&free); err != nil {
			return err
		}
		if !free {
			return web.Err(http.StatusConflict, "conflict", "A payout run is in progress. Try again when it has finished.")
		}
		q := store.New(tx)
		p, err := q.GetPayoutForUpdate(ctx, payoutID)
		if errors.Is(err, pgx.ErrNoRows) {
			return web.ErrNotFound
		}
		if err != nil {
			return err
		}
		if p.Status != "pending" {
			return web.Err(http.StatusConflict, "conflict", "Only a pending payout can be resolved.")
		}
		details := map[string]any{
			"month": formatMonth(p.Month.Time), "artist_id": p.ArtistID, "amount_cents": p.AmountCents,
			"idempotency_key": p.IdempotencyKey, "outcome": outcome,
		}
		if outcome == "paid" {
			if err := m.markPaid(ctx, tx, p.ID, p.ArtistID, p.Month.Time, p.AmountCents, transferID); err != nil {
				return err
			}
			details["transfer_id"] = transferID
		} else {
			reason := "resolved by hand: no transfer was made"
			if _, err := q.MarkPayoutFailed(ctx, store.MarkPayoutFailedParams{ID: p.ID, Reason: &reason}); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: reviewer, Actor: "admin", Action: "payout.resolved." + outcome,
			SubjectType: "payout", SubjectID: p.ID.String(), Details: details,
		})
	})
}

func (m *Module) handleResolvePayout(w http.ResponseWriter, r *http.Request) error {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return web.ErrNotFound
	}
	var body struct {
		Outcome    string `json:"outcome"`
		TransferID string `json:"transferId"`
	}
	if err := web.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	if err := m.ResolvePayout(r.Context(), id, web.IdentityFrom(r.Context()).UserID, body.Outcome, body.TransferID); err != nil {
		return m.internal(r, err)
	}
	p, err := store.New(m.d.Pool).GetPayoutForUpdate(r.Context(), id)
	if err != nil {
		return m.internal(r, err)
	}
	out := payoutJSON{ID: p.ID, Month: formatMonth(p.Month.Time), AmountCents: p.AmountCents, Status: p.Status}
	if p.PaidAt != nil {
		t := p.PaidAt.UTC()
		out.PaidAt = &t
	}
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}

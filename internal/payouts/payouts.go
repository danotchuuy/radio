// Package payouts is the money ledger: it divides each membership charge among
// the artists that member listened to, closes months, holds suspicious
// allocations for review, pays artists, and serves the earnings reports.
//
// Reading order: engine.go (the arithmetic, no database), run.go (the monthly
// run), flags.go (review outcomes), reports.go (HTTP reports).
package payouts

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"

	"github.com/danotchuuy/radio/internal/app"
	"github.com/danotchuuy/radio/internal/audit"
	"github.com/danotchuuy/radio/internal/web"
)

// Transferer moves money to an artist's connected account. The call must be
// idempotent on idempotencyKey: repeating it with the same key and the same
// arguments returns the original transfer and moves no more money.
type Transferer interface {
	CreateTransfer(ctx context.Context, destinationAccountID string, amountCents int64, idempotencyKey, description string) (transferID string, err error)
}

// FeeBackfiller replaces estimated processing fees with the real ones for
// charges made since the given time. It returns how many charges it updated.
type FeeBackfiller interface {
	BackfillFees(ctx context.Context, since time.Time) (int, error)
}

// Notifier tells an artist that a payout was sent.
type Notifier interface {
	PayoutSent(ctx context.Context, artistID uuid.UUID, month time.Time, amountCents int64, payoutID uuid.UUID) error
}

type Module struct {
	d        *app.Deps
	transfer Transferer
	fees     FeeBackfiller    // optional
	notifier Notifier         // optional
	now      func() time.Time // replaced in tests
}

// SetFeeBackfiller makes the run settle estimated fees before closing a month.
// Call it before any job runs.
func (m *Module) SetFeeBackfiller(f FeeBackfiller) { m.fees = f }

// SetNotifier makes each payout, once paid, send the artist a notice. Call it
// before any job runs. Without one no notice is queued.
func (m *Module) SetNotifier(n Notifier) { m.notifier = n }

var _ app.Module = (*Module)(nil)

func New(d *app.Deps, t Transferer) *Module {
	return &Module{d: d, transfer: t, now: time.Now}
}

func (m *Module) Routes(mux *http.ServeMux) {
	mux.Handle("GET /api/me/allocations", web.RequireUser(web.HandlerFunc(m.handleMemberMonth)))
	mux.Handle("GET /api/artist/dashboard", web.RequireArtist(web.HandlerFunc(m.handleArtistDashboard)))
	mux.Handle("GET /api/artist/payouts", web.RequireArtist(web.HandlerFunc(m.handleArtistPayouts)))
	mux.Handle("GET /api/admin/months", web.RequireAdmin(web.HandlerFunc(m.handleAdminMonths)))
	mux.Handle("POST /api/admin/months/{month}/run", web.RequireAdmin(web.HandlerFunc(m.handleAdminRun)))
	mux.Handle("GET /api/admin/flags", web.RequireAdmin(web.HandlerFunc(m.handleAdminFlags)))
	mux.Handle("POST /api/admin/flags/{id}/resolve", web.RequireAdmin(web.HandlerFunc(m.handleResolveFlag)))
	mux.Handle("GET /api/admin/payouts", web.RequireAdmin(web.HandlerFunc(m.handleAdminPayouts)))
	mux.Handle("POST /api/admin/payouts/{id}/resolve", web.RequireAdmin(web.HandlerFunc(m.handleResolvePayout)))
}

// RunArgs is the monthly run job. Month is "YYYY-MM"; empty means the daily
// scheduled check, which runs the previous month once the payout day is reached.
type RunArgs struct {
	Month string `json:"month"`
}

func (RunArgs) Kind() string { return "payouts_run" }

func (RunArgs) InsertOpts() river.InsertOpts {
	// The run is safe to repeat, so a few retries cost nothing; the daily
	// check picks up whatever is still unpaid after that.
	return river.InsertOpts{MaxAttempts: 5}
}

type runWorker struct {
	river.WorkerDefaults[RunArgs]
	m *Module
}

func (w *runWorker) Timeout(*river.Job[RunArgs]) time.Duration { return time.Hour }

func (w *runWorker) Work(ctx context.Context, job *river.Job[RunArgs]) error {
	m := w.m
	if !m.d.Cfg.SiteActive {
		m.d.Log.Info("payout run skipped: this site is not active")
		return nil
	}
	var month time.Time
	if job.Args.Month == "" {
		now := m.now().UTC()
		if now.Day() < m.payoutDay() {
			return nil
		}
		month = monthStart(now).AddDate(0, -1, 0)
	} else {
		var err error
		if month, err = parseMonth(job.Args.Month); err != nil {
			return river.JobCancel(err)
		}
	}
	res, err := m.RunMonth(ctx, month)
	if errors.Is(err, ErrMonthNotEnded) {
		return river.JobCancel(err)
	}
	if err != nil {
		return err
	}
	m.d.Log.Info("payout run finished", "month", res.Month, "closed_now", res.ClosedNow,
		"paid", res.PayoutsPaid, "paid_cents", res.PaidCents, "failed", res.PayoutsFailed)
	if len(res.PayoutsNeedReview) > 0 {
		// Not a job failure: retrying cannot help, a person has to settle these.
		m.d.Log.Error("payouts pending too long to retry; resolve them by hand", "payouts", res.PayoutsNeedReview)
	}
	if res.PayoutsFailed+res.PayoutsUnresolved > 0 {
		return fmt.Errorf("payout run %s: %d payouts failed, %d unresolved", res.Month, res.PayoutsFailed, res.PayoutsUnresolved)
	}
	return nil
}

// NoticeArgs is the payout notice job, queued when a payout becomes paid.
type NoticeArgs struct {
	PayoutID    uuid.UUID `json:"payout_id"`
	ArtistID    uuid.UUID `json:"artist_id"`
	Month       string    `json:"month"`
	AmountCents int64     `json:"amount_cents"`
}

func (NoticeArgs) Kind() string { return "payouts_notice" }

func (NoticeArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 5} }

type noticeWorker struct {
	river.WorkerDefaults[NoticeArgs]
	m *Module
}

func (w *noticeWorker) Work(ctx context.Context, job *river.Job[NoticeArgs]) error {
	if w.m.notifier == nil {
		return nil
	}
	month, err := parseMonth(job.Args.Month)
	if err != nil {
		return river.JobCancel(err)
	}
	return w.m.notifier.PayoutSent(ctx, job.Args.ArtistID, month, job.Args.AmountCents, job.Args.PayoutID)
}

func (m *Module) Workers(w *river.Workers) {
	river.AddWorker(w, &runWorker{m: m})
	river.AddWorker(w, &noticeWorker{m: m})
}

// Periodic schedules a daily check rather than one job on the payout day, so a
// worker that was down on the day still runs the month, and payouts that
// failed or became payable later (an artist finishing verification, a hold
// released) go out the next day. Every repeat is a no-op when nothing changed.
func (m *Module) Periodic() []*river.PeriodicJob {
	return []*river.PeriodicJob{
		river.NewPeriodicJob(
			river.PeriodicInterval(24*time.Hour),
			func() (river.JobArgs, *river.InsertOpts) { return RunArgs{}, nil },
			&river.PeriodicJobOpts{RunOnStart: true},
		),
	}
}

func (m *Module) payoutDay() int {
	return min(max(m.d.Cfg.PayoutDayOfMonth, 1), 28)
}

// handleAdminRun enqueues the run for a month that has ended.
func (m *Module) handleAdminRun(w http.ResponseWriter, r *http.Request) error {
	month, err := parseMonth(r.PathValue("month"))
	if err != nil {
		return errInvalid("The month must look like 2025-01.")
	}
	if !m.monthEnded(month) {
		return errInvalid("That month has not ended yet.")
	}
	if !m.d.Cfg.SiteActive {
		return web.Err(http.StatusConflict, "conflict", "Payouts only run at the active site.")
	}
	id := web.IdentityFrom(r.Context())
	err = pgx.BeginFunc(r.Context(), m.d.Pool, func(tx pgx.Tx) error {
		if _, err := m.d.River.InsertTx(r.Context(), tx, RunArgs{Month: formatMonth(month)}, nil); err != nil {
			return err
		}
		return audit.Write(r.Context(), tx, audit.Entry{
			ActorUserID: id.UserID, Actor: "admin", Action: "payout.run.requested",
			SubjectType: "month", SubjectID: formatMonth(month),
		})
	})
	if err != nil {
		return m.internal(r, err)
	}
	web.WriteJSON(w, http.StatusAccepted, map[string]any{"month": formatMonth(month)})
	return nil
}

// Months ----------------------------------------------------------------------

const monthLayout = "2006-01"

func parseMonth(s string) (time.Time, error) {
	t, err := time.ParseInLocation(monthLayout, s, time.UTC)
	if err != nil {
		return time.Time{}, fmt.Errorf("month %q is not YYYY-MM", s)
	}
	return t, nil
}

func formatMonth(t time.Time) string { return t.UTC().Format(monthLayout) }

func monthStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func (m *Module) monthEnded(month time.Time) bool {
	return !m.now().UTC().Before(monthStart(month).AddDate(0, 1, 0))
}

func pgDate(t time.Time) pgtype.Date { return pgtype.Date{Time: monthStart(t), Valid: true} }

// Errors ----------------------------------------------------------------------

func errInvalid(msg string) *web.Error {
	return web.Err(http.StatusUnprocessableEntity, "invalid", msg)
}

// internal logs err and returns it; web.WriteError turns it into a plain 500.
func (m *Module) internal(r *http.Request, err error) error {
	var we *web.Error
	if errors.As(err, &we) {
		return err
	}
	m.d.Log.Error("payouts request failed", "path", r.URL.Path, "err", err)
	return err
}

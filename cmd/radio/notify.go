package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/danotchuuy/radio/internal/config"
	"github.com/danotchuuy/radio/internal/mail"
)

// notifier turns billing and payout events into emails. It satisfies
// billing.Notifier and payouts.Notifier.
type notifier struct {
	cfg  *config.Config
	pool *pgxpool.Pool
	send mail.Sender
	log  *slog.Logger
	// currency reports the membership currency, which payouts are made in.
	currency func(ctx context.Context) (int64, string, bool)
}

func money(cents int64, currency string) string {
	if currency == "" {
		currency = "usd"
	}
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	return fmt.Sprintf("%s%d.%02d %s", sign, cents/100, cents%100, upper(currency))
}

func upper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - 32
		}
	}
	return string(b)
}

// deliver sends m. A suppressed or deleted address is not an error: retrying
// would never succeed.
func (n *notifier) deliver(ctx context.Context, m mail.Message) error {
	err := n.send.Send(ctx, m)
	if errors.Is(err, mail.ErrSuppressed) {
		return nil
	}
	return err
}

func (n *notifier) MembershipReceipt(ctx context.Context, userID uuid.UUID, amountCents int64, currency string, chargedAt time.Time, invoiceID string) error {
	var email string
	err := n.pool.QueryRow(ctx, `SELECT email FROM users WHERE id = $1 AND deleted_at IS NULL`, userID).Scan(&email)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return n.deliver(ctx, mail.Compose(n.cfg, mail.Content{
		To:      email,
		Subject: fmt.Sprintf("Your %s membership receipt", n.cfg.SiteName),
		Heading: "Membership receipt",
		Paragraphs: []string{
			fmt.Sprintf("We received your membership payment of %s on %s.", money(amountCents, currency), chargedAt.UTC().Format("2 January 2006")),
			"After card processing and the site's share, your subscription is divided among the artists you listen to this month. Your account page shows where it went once the month closes.",
			"Reference: " + invoiceID,
		},
		ActionLabel: "See where your subscription went",
		ActionURL:   n.cfg.PublicBaseURL + "/membership",
	}))
}

func (n *notifier) PayoutSent(ctx context.Context, artistID uuid.UUID, month time.Time, amountCents int64, payoutID uuid.UUID) error {
	var email string
	err := n.pool.QueryRow(ctx,
		`SELECT u.email FROM artists a JOIN users u ON u.id = a.user_id
		  WHERE a.id = $1 AND u.deleted_at IS NULL`, artistID).Scan(&email)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	currency := "usd"
	if n.currency != nil {
		if _, cur, ok := n.currency(ctx); ok {
			currency = cur
		}
	}
	return n.deliver(ctx, mail.Compose(n.cfg, mail.Content{
		To:      email,
		Subject: fmt.Sprintf("Your %s payout for %s", n.cfg.SiteName, month.UTC().Format("January 2006")),
		Heading: "Payout sent",
		Paragraphs: []string{
			fmt.Sprintf("We sent %s to your connected Stripe account for listening up to the end of %s.", money(amountCents, currency), month.UTC().Format("January 2006")),
			"Stripe pays it out to your bank on your usual schedule.",
			"Reference: " + payoutID.String(),
		},
		ActionLabel: "Open your dashboard",
		ActionURL:   n.cfg.PublicBaseURL + "/artist/payouts",
	}))
}

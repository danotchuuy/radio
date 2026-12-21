-- name: GetMembershipByUser :one
SELECT * FROM memberships WHERE user_id = $1;

-- name: GetMembershipByCustomerForUpdate :one
SELECT * FROM memberships WHERE stripe_customer_id = $1 FOR UPDATE;

-- name: GetMembershipByCustomer :one
SELECT * FROM memberships WHERE stripe_customer_id = $1;

-- name: InsertMembershipIncomplete :execrows
INSERT INTO memberships (user_id, stripe_customer_id)
VALUES ($1, $2)
ON CONFLICT DO NOTHING;

-- name: UpdateMembership :exec
UPDATE memberships
SET stripe_subscription_id = $2,
    status                 = $3,
    current_period_start   = $4,
    current_period_end     = $5,
    grace_until            = $6,
    cancel_at_period_end   = $7,
    updated_at             = now()
WHERE id = $1;

-- name: ListMembershipsWithSubscription :many
SELECT id, stripe_customer_id, stripe_subscription_id
FROM memberships
WHERE stripe_subscription_id IS NOT NULL
ORDER BY id;

-- name: ListPendingMembershipsWithoutSubscription :many
SELECT id, stripe_customer_id
FROM memberships
WHERE stripe_subscription_id IS NULL AND updated_at >= $1
ORDER BY id;

-- name: InsertEvent :execrows
INSERT INTO stripe_events (id, type) VALUES ($1, $2) ON CONFLICT (id) DO NOTHING;

-- name: MarkEventProcessed :exec
UPDATE stripe_events SET processed_at = now() WHERE id = $1;

-- name: EventProcessed :one
SELECT EXISTS (SELECT 1 FROM stripe_events WHERE id = $1 AND processed_at IS NOT NULL);

-- name: InsertCharge :execrows
INSERT INTO membership_charges
    (user_id, stripe_invoice_id, stripe_charge_id, amount_cents, processing_fee_cents,
     charged_at, month, refunded_cents, refunded_at, disputed, processing_fee_estimated)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
ON CONFLICT (stripe_invoice_id) DO NOTHING;

-- name: GetChargeByInvoice :one
SELECT * FROM membership_charges WHERE stripe_invoice_id = $1;

-- name: GetChargeByInvoiceForUpdate :one
SELECT * FROM membership_charges WHERE stripe_invoice_id = $1 FOR UPDATE;

-- name: GetChargeByStripeChargeForUpdate :one
SELECT * FROM membership_charges WHERE stripe_charge_id = $1 FOR UPDATE;

-- name: UpdateChargeRefund :exec
UPDATE membership_charges SET refunded_cents = $2, refunded_at = $3 WHERE id = $1;

-- name: UpdateChargeDisputed :exec
UPDATE membership_charges SET disputed = $2 WHERE id = $1;

-- The fee feeds the allocation, so it is frozen once the month has closed.
-- name: UpdateChargeFee :execrows
UPDATE membership_charges c
SET stripe_charge_id = $2, processing_fee_cents = $3, processing_fee_estimated = false
WHERE c.stripe_invoice_id = $1
  AND (c.processing_fee_estimated OR c.stripe_charge_id IS DISTINCT FROM $2 OR c.processing_fee_cents <> $3)
  AND NOT EXISTS (SELECT 1 FROM monthly_closes mc WHERE mc.month = c.month);

-- name: SetChargeStripeID :exec
UPDATE membership_charges SET stripe_charge_id = $2
WHERE stripe_invoice_id = $1 AND stripe_charge_id IS NULL;

-- Charges still holding an estimated fee, in months that have not closed.
-- name: ListEstimatedChargesSince :many
SELECT c.stripe_invoice_id, c.stripe_charge_id
FROM membership_charges c
WHERE c.processing_fee_estimated AND c.charged_at >= $1
  AND NOT EXISTS (SELECT 1 FROM monthly_closes mc WHERE mc.month = c.month)
ORDER BY c.charged_at;

-- name: GetArtistConnect :one
SELECT id, stripe_account_id, payouts_enabled FROM artists WHERE id = $1;

-- name: SetArtistStripeAccount :execrows
UPDATE artists SET stripe_account_id = $2 WHERE id = $1 AND stripe_account_id IS NULL;

-- name: SetArtistPayoutsEnabledByAccount :many
UPDATE artists SET payouts_enabled = $2
WHERE stripe_account_id = $1 AND payouts_enabled <> $2
RETURNING id;

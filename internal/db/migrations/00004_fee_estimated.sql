-- +goose Up
-- True while processing_fee_cents is an estimate awaiting Stripe's balance transaction.
ALTER TABLE membership_charges ADD COLUMN processing_fee_estimated boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE membership_charges DROP COLUMN processing_fee_estimated;

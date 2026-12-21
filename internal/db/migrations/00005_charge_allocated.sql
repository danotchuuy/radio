-- +goose Up
-- The month whose payout run allocated (or deliberately skipped) this charge.
-- A charge recorded after its own month closed is picked up by the next close.
ALTER TABLE membership_charges ADD COLUMN allocated_in_month date;
UPDATE membership_charges c SET allocated_in_month = c.month
 WHERE EXISTS (SELECT 1 FROM monthly_closes m WHERE m.month = c.month);

-- +goose Down
ALTER TABLE membership_charges DROP COLUMN allocated_in_month;

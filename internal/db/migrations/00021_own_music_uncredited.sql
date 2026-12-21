-- +goose Up
-- Artists listening to their own music earn nothing from it. Plays recorded
-- before that rule, in months whose payouts have not been run, lose their
-- credit here. Closed months are left alone: their allocations are final.
UPDATE play_sessions p
SET credited_seconds = 0
FROM artists a
WHERE a.id = p.artist_id
  AND a.user_id = p.user_id
  AND p.credited_seconds > 0
  AND p.started_at >= COALESCE(
        (SELECT max(month) + interval '1 month' FROM monthly_closes),
        '-infinity'::timestamptz);

-- +goose Down
-- The credit removed above is not restored.
SELECT 1;

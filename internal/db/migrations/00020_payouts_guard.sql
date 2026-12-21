-- The allocation ledger is append-only. After a row is written only its status
-- may move, and only final -> held, held -> released, held -> returned.
-- Corrections are new rows (kind 'reversal' or 'returned'), never edits.

-- +goose Up
-- +goose StatementBegin
CREATE FUNCTION monthly_allocations_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'monthly_allocations is append-only: rows cannot be deleted'
            USING ERRCODE = 'restrict_violation';
    END IF;
    IF TG_OP = 'TRUNCATE' THEN
        RAISE EXCEPTION 'monthly_allocations is append-only: it cannot be truncated'
            USING ERRCODE = 'restrict_violation';
    END IF;
    IF NEW.id IS DISTINCT FROM OLD.id
        OR NEW.month IS DISTINCT FROM OLD.month
        OR NEW.user_id IS DISTINCT FROM OLD.user_id
        OR NEW.artist_id IS DISTINCT FROM OLD.artist_id
        OR NEW.charge_id IS DISTINCT FROM OLD.charge_id
        OR NEW.kind IS DISTINCT FROM OLD.kind
        OR NEW.seconds IS DISTINCT FROM OLD.seconds
        OR NEW.amount_cents IS DISTINCT FROM OLD.amount_cents
        OR NEW.created_at IS DISTINCT FROM OLD.created_at THEN
        RAISE EXCEPTION 'monthly_allocations is append-only: only status may change'
            USING ERRCODE = 'restrict_violation';
    END IF;
    IF NEW.status IS DISTINCT FROM OLD.status
        AND NOT ((OLD.status = 'final' AND NEW.status = 'held')
              OR (OLD.status = 'held' AND NEW.status IN ('released', 'returned'))) THEN
        RAISE EXCEPTION 'monthly_allocations status cannot move from % to %', OLD.status, NEW.status
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER monthly_allocations_guard_row
    BEFORE UPDATE OR DELETE ON monthly_allocations
    FOR EACH ROW EXECUTE FUNCTION monthly_allocations_guard();

CREATE TRIGGER monthly_allocations_guard_truncate
    BEFORE TRUNCATE ON monthly_allocations
    FOR EACH STATEMENT EXECUTE FUNCTION monthly_allocations_guard();

-- +goose Down
DROP TRIGGER monthly_allocations_guard_truncate ON monthly_allocations;
DROP TRIGGER monthly_allocations_guard_row ON monthly_allocations;
DROP FUNCTION monthly_allocations_guard();

-- name: IsSuppressed :one
SELECT EXISTS (SELECT 1 FROM email_suppressions WHERE email = $1);

-- name: LockNotification :exec
SELECT pg_advisory_xact_lock(hashtextextended(sqlc.arg('message_id')::text, 0));

-- name: NotificationSeen :one
SELECT EXISTS (SELECT 1 FROM email_events WHERE message_id = $1);

-- name: InsertEmailEvent :exec
INSERT INTO email_events (email, kind, permanent, message_id, details)
VALUES ($1, $2, $3, $4, $5);

-- name: InsertSuppression :exec
INSERT INTO email_suppressions (email, reason, details)
VALUES ($1, $2, $3)
ON CONFLICT (email) DO NOTHING;

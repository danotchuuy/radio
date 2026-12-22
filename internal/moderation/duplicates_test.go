package moderation

import (
	"context"
	"testing"
	"time"
)

func TestRejectDuplicateStrikesAndSuspends(t *testing.T) {
	e := newEnv(t)
	a := e.artist("copier")
	ctx := context.Background()
	reject := func() {
		t.Helper()
		tr := e.track(a, "live", true)
		e.exec(`UPDATE tracks SET status = 'held' WHERE id = $1`, tr)
		tx, err := e.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.mod.RejectDuplicate(ctx, tx, tr, e.admin.UserID); err != nil {
			t.Fatal(err)
		}
		// Rejecting the same track again does not count twice.
		if err := e.mod.RejectDuplicate(ctx, tx, tr, e.admin.UserID); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		var status string
		e.scan(`SELECT status FROM tracks WHERE id = $1`, []any{tr}, &status)
		if status != "taken_down" {
			t.Fatalf("status %s", status)
		}
	}
	var strikes int
	var suspended *time.Time
	for i := 1; i <= StrikeThreshold; i++ {
		reject()
		e.scan(`SELECT strikes, suspended_at FROM artists WHERE id = $1`, []any{a.ArtistID}, &strikes, &suspended)
		if strikes != i || (suspended != nil) != (i == StrikeThreshold) {
			t.Fatalf("after %d: strikes %d suspended %v", i, strikes, suspended)
		}
	}
	var audits int
	e.scan(`SELECT count(*) FROM audit_entries WHERE action = 'artist.suspend' AND subject_id = $1`, []any{a.ArtistID.String()}, &audits)
	if audits != 1 {
		t.Fatalf("suspend audits %d", audits)
	}
	var last int
	e.scan(`SELECT (details->>'strikes')::int FROM audit_entries WHERE action = 'artist.strike' AND subject_id = $1 ORDER BY id DESC LIMIT 1`, []any{a.ArtistID.String()}, &last)
	if last != StrikeThreshold {
		t.Fatalf("last strike audit says %d", last)
	}
}

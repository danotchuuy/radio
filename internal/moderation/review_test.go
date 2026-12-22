package moderation

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestReviewPage(t *testing.T) {
	e := newEnv(t)
	e.mod.SetReviewSources(ReviewSources{
		Payouts:     func(context.Context) (int64, int64, error) { return 2, 1, nil },
		HeldUploads: func(context.Context) (int64, error) { return 3, nil },
	})
	fresh, quiet, banned := e.artist("fresh"), e.artist("quiet"), e.artist("banned")
	for range 7 {
		e.track(fresh, "live", true)
	}
	e.track(quiet, "pending_upload", false) // nothing out yet
	e.track(banned, "live", true)
	e.exec(`UPDATE artists SET suspended_at = now() WHERE id = $1`, banned.ArtistID)

	var counts reviewCounts
	e.want(200, e.do(e.admin, "GET", "/api/admin/review", nil, &counts), "overview")
	if counts != (reviewCounts{Takedowns: 0, Flags: 2, Payouts: 1, HeldUploads: 3, NewArtists: 1}) {
		t.Fatalf("counts %+v", counts)
	}
	e.want(403, e.do(fresh, "GET", "/api/admin/review", nil, nil), "artist")

	var list struct{ Items []newArtist }
	e.want(200, e.do(e.admin, "GET", "/api/admin/new-artists", nil, &list), "new artists")
	if len(list.Items) != 1 || list.Items[0].Slug != "fresh" || list.Items[0].LiveTracks != 7 || len(list.Items[0].Tracks) != 5 ||
		list.Items[0].Tracks[0].PreviewURL == nil {
		t.Fatalf("new artists %+v", list.Items)
	}
	id := list.Items[0].ID.String()
	e.want(422, e.do(e.admin, "POST", "/api/admin/new-artists/"+id+"/reviewed", map[string]any{"note": string(make([]rune, 501))}, nil), "long note")
	e.want(204, e.do(e.admin, "POST", "/api/admin/new-artists/"+id+"/reviewed", map[string]any{"note": "Original music, fine"}, nil), "reviewed")
	e.want(409, e.do(e.admin, "POST", "/api/admin/new-artists/"+id+"/reviewed", map[string]any{}, nil), "twice")
	e.want(404, e.do(e.admin, "POST", "/api/admin/new-artists/"+uuid.NewString()+"/reviewed", map[string]any{}, nil), "unknown")
	e.want(200, e.do(e.admin, "GET", "/api/admin/new-artists", nil, &list), "after")
	if len(list.Items) != 0 {
		t.Fatalf("still listed %+v", list.Items)
	}
	var audits int
	e.scan(`SELECT count(*) FROM audit_entries WHERE action = 'artist.reviewed' AND subject_id = $1`, []any{id}, &audits)
	if audits != 1 {
		t.Fatalf("audits %d", audits)
	}
}

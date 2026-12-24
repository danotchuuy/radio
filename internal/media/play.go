package media

import (
	"context"
	"crypto/sha256"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/danotchuuy/radio/internal/media/store"
	"github.com/danotchuuy/radio/internal/web"
)

const (
	// heartbeatInterval is how often the player reports while audio plays.
	heartbeatInterval = 10 * time.Second
	// heartbeatSlack absorbs network jitter. One heartbeat never adds more
	// than interval + slack, however long ago the previous one was.
	heartbeatSlack = 5 * time.Second
	// A session with no heartbeat for this long no longer counts as live.
	liveWindow = 3 * heartbeatInterval

	// A play counts once the member has listened for this long.
	minCreditSeconds = 30
	// At most 24 hours of listening is credited per member per UTC day.
	dailyCapSeconds = 24 * 60 * 60
	// Listening time may pass the track's length by this much (rounding and
	// the last partial heartbeat), no more.
	durationMarginSeconds = 5

	// Tokens are replaced this long before they expire, and a replacement is
	// offered on every heartbeat for refreshWindow after that point, so one
	// lost response does not strand the player.
	refreshMargin = 5 * time.Minute
	refreshWindow = 3 * heartbeatInterval

	// A session with no heartbeat for this long and no end call is closed by
	// the sweep; a player returning after that starts a new session.
	abandonedAfter = 2 * time.Hour

	maxDeviceLen = 64
)

type playRequest struct {
	Device string `json:"device"`
}

type playGrant struct {
	SessionID        uuid.UUID `json:"sessionId"`
	PlaylistURL      string    `json:"playlistUrl"`
	Token            string    `json:"token"`
	SegmentToken     string    `json:"segmentToken"` // for segment URLs, `?st=` (native players)
	ExpiresAt        time.Time `json:"expiresAt"`
	HeartbeatSeconds int       `json:"heartbeatSeconds"`
}

type heartbeatResponse struct {
	Token        string     `json:"token,omitempty"`
	SegmentToken string     `json:"segmentToken,omitempty"`
	ExpiresAt    *time.Time `json:"expiresAt,omitempty"`
}

// POST /api/play/{trackId}
func (m *Module) handlePlay(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := web.IdentityFrom(ctx)
	trackID, err := pathUUID(r, "trackId")
	if err != nil {
		return err
	}
	var req playRequest
	if err := decodeBody(w, r, &req); err != nil {
		return err
	}
	if len(req.Device) > maxDeviceLen {
		req.Device = req.Device[:maxDeviceLen]
	}
	track, err := store.New(m.d.Pool).GetPlayableTrack(ctx, trackID)
	if errors.Is(err, pgx.ErrNoRows) {
		return web.ErrNotFound
	}
	if err != nil {
		return err
	}
	if !track.Released && (!id.IsArtist() || track.ArtistID != id.ArtistID) {
		return web.ErrNotFound // scheduled: only its artist can play it yet
	}
	viaTwitch, viaPatreon, viaGrant := false, false, false
	if !id.MemberActive && (!id.IsArtist() || track.ArtistID != id.ArtistID) {
		// Asked before the transaction: it may wait on Twitch.
		switch {
		case m.grantUnlocks(r, id.UserID, track):
			viaGrant = true
		case m.twitchUnlocks(r, id.UserID, track):
			viaTwitch = true
		case m.patreonUnlocks(r, id.UserID, track):
			viaPatreon = true
		default:
			return web.ErrMembership
		}
	}
	now := m.now().UTC()

	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)

	if err := q.LockMemberListening(ctx, id.UserID); err != nil {
		return err
	}
	live, err := q.CountLiveSessions(ctx, store.CountLiveSessionsParams{UserID: id.UserID, Cutoff: now.Add(-liveWindow)})
	if err != nil {
		return err
	}
	if live >= int64(m.rules.MaxSimultaneousSessions) {
		return errRateLimited("Too many streams are playing on this account.")
	}

	sessionID, err := q.InsertPlaySession(ctx, store.InsertPlaySessionParams{
		UserID:     id.UserID,
		TrackID:    trackID,
		ArtistID:   track.ArtistID,
		Device:     req.Device,
		IpHash:     m.ipHash(r),
		ViaTwitch:  viaTwitch,
		ViaPatreon: viaPatreon,
		ViaGrant:   viaGrant,
		Now:        now,
	})
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}

	token, expires := m.signer.issue(id.UserID, sessionID, trackID, now)
	web.WriteJSON(w, http.StatusOK, playGrant{
		SessionID:        sessionID,
		PlaylistURL:      m.mediaURL(*track.HlsPrefix + playlistName),
		Token:            token,
		SegmentToken:     m.signer.issueSegment(id.UserID, sessionID, trackID, now),
		ExpiresAt:        expires.UTC(),
		HeartbeatSeconds: int(heartbeatInterval / time.Second),
	})
	return nil
}

// grantUnlocks reports whether the artist has given the listener access by
// address or code. Any failure to find out means no.
func (m *Module) grantUnlocks(r *http.Request, userID uuid.UUID, track store.GetPlayableTrackRow) bool {
	if m.grants == nil {
		return false
	}
	ok, err := m.grants.HasAccess(r.Context(), userID, track.ArtistID)
	if err != nil {
		m.d.Log.WarnContext(r.Context(), "media: access grant check failed", "err", err)
		return false
	}
	return ok
}

// twitchUnlocks reports whether the listener's Twitch subscription meets the
// tier that unlocks the track. Any failure to find out means no.
func (m *Module) twitchUnlocks(r *http.Request, userID uuid.UUID, track store.GetPlayableTrackRow) bool {
	if m.subscribers == nil || track.TwitchTier <= 0 || track.TwitchBroadcasterID == nil {
		return false
	}
	tier, err := m.subscribers.TwitchTier(r.Context(), userID, track.ArtistID, *track.TwitchBroadcasterID)
	if err != nil {
		m.d.Log.WarnContext(r.Context(), "media: twitch subscription check failed", "err", err)
		return false
	}
	return tier >= int(track.TwitchTier)
}

// patreonUnlocks reports whether the listener's active Patreon pledge to the
// artist meets the amount that unlocks the track. Any failure means no.
func (m *Module) patreonUnlocks(r *http.Request, userID uuid.UUID, track store.GetPlayableTrackRow) bool {
	if m.subscribers == nil || track.PatreonMinCents <= 0 || track.PatreonCampaignID == nil {
		return false
	}
	cents, err := m.subscribers.PatronCents(r.Context(), userID, track.ArtistID, *track.PatreonCampaignID)
	if err != nil {
		m.d.Log.WarnContext(r.Context(), "media: patreon membership check failed", "err", err)
		return false
	}
	return cents >= int(track.PatreonMinCents)
}

// POST /api/play/sessions/{id}/heartbeat
//
// The body ({positionMs, segment}) is accepted and ignored: listening time
// comes only from when heartbeats arrive.
func (m *Module) handleHeartbeat(w http.ResponseWriter, r *http.Request) error {
	id := web.IdentityFrom(r.Context())
	sessionID, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	var ignored struct{}
	if err := decodeBody(w, r, &ignored); err != nil {
		return err
	}
	res, err := m.recordListening(r.Context(), id, sessionID, false)
	if err != nil {
		return err
	}
	var out heartbeatResponse
	if needsRefresh(res.startedAt, res.previousAt, res.now, m.signer.ttl) {
		token, expires := m.signer.issue(id.UserID, sessionID, res.trackID, res.now)
		expires = expires.UTC()
		out = heartbeatResponse{Token: token, SegmentToken: m.signer.issueSegment(id.UserID, sessionID, res.trackID, res.now), ExpiresAt: &expires}
	}
	web.WriteJSON(w, http.StatusOK, out)
	return nil
}

// POST /api/play/sessions/{id}/end
func (m *Module) handleEnd(w http.ResponseWriter, r *http.Request) error {
	id := web.IdentityFrom(r.Context())
	sessionID, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	if _, err := m.recordListening(r.Context(), id, sessionID, true); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type listeningResult struct {
	trackID    uuid.UUID
	startedAt  time.Time
	previousAt time.Time // last_heartbeat_at before this request
	now        time.Time
}

// recordListening applies one heartbeat (or the end of the session) to a play
// session that must belong to the caller.
func (m *Module) recordListening(ctx context.Context, who web.Identity, sessionID uuid.UUID, end bool) (listeningResult, error) {
	var res listeningResult
	userID := who.UserID
	now := m.now().UTC()

	tx, err := m.d.Pool.Begin(ctx)
	if err != nil {
		return res, err
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)

	if err := q.LockMemberListening(ctx, userID); err != nil {
		return res, err
	}
	s, err := q.LockPlaySession(ctx, sessionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return res, web.ErrNotFound
	}
	if err != nil {
		return res, err
	}
	if s.UserID != userID {
		// Someone else's session: answer as if it does not exist.
		return res, web.ErrNotFound
	}
	if !who.MemberActive && !s.OwnMusic && !s.ViaTwitch && !s.ViaPatreon && !s.ViaGrant {
		// The membership lapsed while the track played. (A Twitch session
		// keeps the access it was given until the track ends.)
		return res, web.ErrMembership
	}
	res = listeningResult{trackID: s.TrackID, startedAt: s.StartedAt, previousAt: s.LastHeartbeatAt, now: now}

	if s.EndedAt != nil {
		if end {
			return res, nil
		}
		return res, errConflict("This play session has ended.")
	}

	if !s.Playable {
		// The track was withdrawn or taken down, or its artist suspended,
		// while it played: stop crediting, close the session, and tell the
		// player it is gone.
		if err := q.EndPlaySession(ctx, store.EndPlaySessionParams{ID: s.ID, SecondsListened: s.SecondsListened, CreditedSeconds: s.CreditedSeconds, EndedAt: now}); err != nil {
			return res, err
		}
		if err := tx.Commit(ctx); err != nil {
			return res, err
		}
		if end {
			return res, nil
		}
		return res, web.ErrNotFound
	}

	if !end {
		// Sessions started after this one take precedence: when the account
		// has its full allowance of newer live sessions, this one stops counting.
		newer, err := q.CountNewerLiveSessions(ctx, store.CountNewerLiveSessionsParams{
			UserID: userID, Cutoff: now.Add(-liveWindow), StartedAt: s.StartedAt, ID: s.ID,
		})
		if err != nil {
			return res, err
		}
		if newer >= int64(m.rules.MaxSimultaneousSessions) {
			return res, errRateLimited("Too many streams are playing on this account.")
		}
	}

	seconds, last := accrue(int(s.SecondsListened), s.StartedAt, s.LastHeartbeatAt, now, int(s.DurationMs))
	credited, err := m.credited(ctx, q, s, seconds)
	if err != nil {
		return res, err
	}
	if end {
		err = q.EndPlaySession(ctx, store.EndPlaySessionParams{ID: s.ID, SecondsListened: int32(seconds), CreditedSeconds: int32(credited), EndedAt: now})
	} else {
		err = q.UpdatePlaySession(ctx, store.UpdatePlaySessionParams{ID: s.ID, LastHeartbeatAt: last, SecondsListened: int32(seconds), CreditedSeconds: int32(credited)})
	}
	if err != nil {
		return res, err
	}
	return res, tx.Commit(ctx)
}

// accrue returns the session's listening time after a heartbeat arriving at
// now, and the new last_heartbeat_at.
//
// The time added is the server-observed gap since the previous heartbeat,
// capped at interval + slack, so a paused or stalled player earns nothing for
// the pause and no sequence of requests can add time faster than the clock.
// When the gap is within the cap, last only advances by the whole seconds
// added, carrying the fraction to the next heartbeat instead of dropping it.
// The total never exceeds the wall-clock age of the session, nor the track's
// length plus a small margin.
func accrue(seconds int, started, last, now time.Time, durationMs int) (int, time.Time) {
	gap := now.Sub(last)
	if gap <= 0 {
		return seconds, last
	}
	var add int
	newLast := now
	if limit := heartbeatInterval + heartbeatSlack; gap > limit {
		add = int(limit / time.Second)
	} else {
		add = int(gap / time.Second)
		newLast = last.Add(time.Duration(add) * time.Second)
	}
	total := seconds + add
	if age := int(now.Sub(started) / time.Second); total > age {
		total = age
	}
	if durationMs > 0 {
		if limit := (durationMs+999)/1000 + durationMarginSeconds; total > limit {
			total = limit
		}
	}
	if total < seconds { // never take back what earlier heartbeats recorded
		total = seconds
	}
	return total, newLast
}

// credited is how much of a session's listening counts toward payouts:
// nothing for an artist listening to their own music; nothing for a listener
// let in by a Twitch subscription or a Patreon pledge (those pay the
// artist); nothing before 30
// seconds; nothing for plays of the same track beyond the per-day repeat
// limit; and no more than 24 hours per member per UTC day.
// A session belongs to the UTC day it started on.
func (m *Module) credited(ctx context.Context, q *store.Queries, s store.LockPlaySessionRow, seconds int) (int, error) {
	if s.OwnMusic || s.ViaTwitch || s.ViaPatreon || s.ViaGrant || seconds < minCreditSeconds {
		return 0, nil
	}
	dayStart := s.StartedAt.UTC().Truncate(24 * time.Hour)
	dayEnd := dayStart.Add(24 * time.Hour)

	earlier, err := q.CountEarlierPlaysOfTrack(ctx, store.CountEarlierPlaysOfTrackParams{
		UserID: s.UserID, TrackID: s.TrackID, DayStart: dayStart, DayEnd: dayEnd,
		MinSeconds: minCreditSeconds, StartedAt: s.StartedAt, ID: s.ID,
	})
	if err != nil {
		return 0, err
	}
	if earlier >= int64(m.rules.MaxCreditedPlaysPerTrackPerDay) {
		return 0, nil
	}

	others, err := q.SumOtherCreditedSeconds(ctx, store.SumOtherCreditedSecondsParams{
		UserID: s.UserID, ID: s.ID, DayStart: dayStart, DayEnd: dayEnd,
	})
	if err != nil {
		return 0, err
	}
	room := dailyCapSeconds - int(others)
	if room < 0 {
		room = 0
	}
	if seconds > room {
		seconds = room
	}
	return seconds, nil
}

// needsRefresh decides whether a heartbeat's response carries a new token.
//
// The server does not store token expiry. Tokens are instead replaced on a
// fixed schedule counted from the session's start: every ttl - refreshMargin,
// for refreshWindow after each such point. A player that kept heartbeating
// therefore always holds a token with at least refreshMargin left. A player
// that went quiet (paused) gets a new one on its first heartbeat back, since
// its old token may have expired meanwhile.
func needsRefresh(started, previous, now time.Time, ttl time.Duration) bool {
	if now.Sub(previous) > liveWindow {
		return true
	}
	period := ttl - refreshMargin
	if period < ttl/2 {
		period = ttl / 2
	}
	if period <= 0 {
		return true
	}
	age := now.Sub(started)
	return age >= period && age%period < refreshWindow
}

// ipHash is sha256(IP_HASH_SALT + client address): enough to notice many
// accounts behind one address without storing the address.
func (m *Module) ipHash(r *http.Request) []byte {
	sum := sha256.Sum256([]byte(m.d.Cfg.IPHashSalt + clientIP(r)))
	return sum[:]
}

// clientIP prefers Cloudflare's header: both sites are reachable only through
// a Cloudflare tunnel, so the socket's peer is always the tunnel.
func clientIP(r *http.Request) string {
	if ip := net.ParseIP(r.Header.Get("CF-Connecting-IP")); ip != nil {
		return ip.String()
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

import { Link } from 'react-router'
import { PauseIcon, PlayIcon } from '../app/icons'
import { useMyAccess } from '../app/access'
import { usePatreonMemberships } from '../app/patreon'
import { useSession } from '../app/session'
import { useTwitchSubscriptions } from '../app/twitch'
import type { Track } from '../api/types'
import { formatDuration } from '../lib/format'
import { formatISRC } from '../lib/identifiers'
import { trackPath } from '../lib/share'
import { usePlayer, usePlayerState } from './PlayerContext'
import { TrackActions } from './TrackActions'

/** Whether the listener hears a track in full (else the preview), as far as the page can tell. */
export function useFullAccess(): (t: Track) => boolean {
  const { user } = useSession()
  const member = !!user?.membership?.active
  // A non-member may hear an artist in full through a Twitch subscription. The tier is checked when
  // playing starts; a track the subscription does not unlock falls back to the preview.
  const twitch = useTwitchSubscriptions(user, { onlyNonMembers: true })
  const subscribed = new Set(twitch.data?.items.map((s) => s.artist.id))
  // Likewise through a Patreon pledge; the amount is checked when playing starts.
  const patreon = usePatreonMemberships(user, { onlyNonMembers: true })
  for (const m of patreon.data?.items ?? []) subscribed.add(m.artist.id)
  // And through access the artist gave them, by address or with a code.
  const granted = useMyAccess(user, { onlyNonMembers: true })
  for (const a of granted.data?.items ?? []) subscribed.add(a.artist.id)
  // Artists hear their own tracks in full without a membership.
  return (t) => member || (!!user?.artistId && t.artist.id === user.artistId) || subscribed.has(t.artist.id)
}

/**
 * Tracks with play buttons. Playing one queues the whole list from that point. Each title links to
 * the track's page and each row can be shared; signed-in people also get a heart and "Add to playlist". `numbered` counts rows instead of showing
 * each track's place on its release. `showIsrc` adds each track's ISRC, when it has one, after its credits.
 */
export function TrackList({ tracks, showArtist, numbered, showIsrc }: { tracks: Track[]; showArtist?: boolean; numbered?: boolean; showIsrc?: boolean }) {
  const player = usePlayer()
  const currentId = usePlayerState((s) => s.current?.id ?? null)
  const active = usePlayerState((s) => s.status === 'playing' || s.status === 'loading')
  const full = useFullAccess()

  return (
    <ol className="tracks has-actions">
      {tracks.map((t, i) => {
        const isCurrent = t.id === currentId
        const playing = isCurrent && active
        const verb = playing ? 'Pause' : full(t) ? 'Play' : 'Play preview of'
        const credits = t.credits.map((c) => `${c.role}: ${c.name}`).join(' · ')
        const isrc = showIsrc && t.isrc ? `ISRC ${formatISRC(t.isrc)}` : ''
        return (
          <li key={t.id} className={isCurrent ? 'track is-current' : 'track'}>
            <button
              type="button"
              className="icon-button track-play"
              aria-label={`${verb} ${t.title}`}
              onClick={() => (isCurrent ? player.toggle() : void player.playQueue(tracks, i))}
            >
              {playing ? <PauseIcon /> : <PlayIcon />}
            </button>
            <span className="track-pos" aria-hidden="true">{numbered ? i + 1 : t.position || i + 1}</span>
            <span className="track-title">
              <Link className="track-link" to={trackPath(t.id)}>{t.title}</Link>
              {showArtist ? <span className="muted"> · {t.artist.name}</span> : null}
              {credits || isrc ? (
                <span className="track-credits muted">
                  {credits}
                  {credits && isrc ? ' · ' : null}
                  {/* A code broken at its dashes is hard to copy. */}
                  {isrc ? <span style={{ whiteSpace: 'nowrap' }}>{isrc}</span> : null}
                </span>
              ) : null}
            </span>
            <span className="track-time">{formatDuration(t.durationMs)}</span>
            <TrackActions track={t} />
          </li>
        )
      })}
    </ol>
  )
}

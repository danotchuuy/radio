import { PauseIcon, PlayIcon } from '../app/icons'
import { usePatreonMemberships } from '../app/patreon'
import { useSession } from '../app/session'
import { useTwitchSubscriptions } from '../app/twitch'
import type { Track } from '../api/types'
import { formatDuration } from '../lib/format'
import { usePlayer, usePlayerState } from './PlayerContext'

/** A release's tracks with play buttons. Playing one queues the whole list from that point. */
export function TrackList({ tracks, showArtist }: { tracks: Track[]; showArtist?: boolean }) {
  const player = usePlayer()
  const { user } = useSession()
  const currentId = usePlayerState((s) => s.current?.id ?? null)
  const active = usePlayerState((s) => s.status === 'playing' || s.status === 'loading')
  const member = !!user?.membership?.active
  // A non-member may hear an artist in full through a Twitch subscription. The tier is checked when
  // playing starts; a track the subscription does not unlock falls back to the preview.
  const twitch = useTwitchSubscriptions(user, { onlyNonMembers: true })
  const subscribed = new Set(twitch.data?.items.map((s) => s.artist.id))
  // Likewise through a Patreon pledge; the amount is checked when playing starts.
  const patreon = usePatreonMemberships(user, { onlyNonMembers: true })
  for (const m of patreon.data?.items ?? []) subscribed.add(m.artist.id)

  return (
    <ol className="tracks">
      {tracks.map((t, i) => {
        const isCurrent = t.id === currentId
        const playing = isCurrent && active
        // Artists hear their own tracks in full without a membership.
        const full = member || (!!user?.artistId && t.artist.id === user.artistId) || subscribed.has(t.artist.id)
        const verb = playing ? 'Pause' : full ? 'Play' : 'Play preview of'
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
            <span className="track-pos" aria-hidden="true">{t.position || i + 1}</span>
            <span className="track-title">
              {t.title}
              {showArtist ? <span className="muted"> · {t.artist.name}</span> : null}
              {t.credits.length ? <span className="track-credits muted">{t.credits.map((c) => `${c.role}: ${c.name}`).join(' · ')}</span> : null}
            </span>
            <span className="track-time">{formatDuration(t.durationMs)}</span>
          </li>
        )
      })}
    </ol>
  )
}

import { artStyle } from '../lib/artColor'
import { useLocation, useParams } from 'react-router'
import { api } from '../api/client'
import type { Track } from '../api/types'
import { PauseIcon, PlayIcon } from '../app/icons'
import { useSession } from '../app/session'
import { ShareButton } from '../app/share'
import { useMoney, useSite } from '../app/site'
import { QueryView, Section, useTitle } from '../app/states'
import { useQuery } from '../app/useQuery'
import { formatDuration } from '../lib/format'
import { formatISRC } from '../lib/identifiers'
import { isSection, sectionLabel } from '../lib/lyrics'
import { artistPath, releasePath, trackPath } from '../lib/share'
import { LyricText, loadLyrics, useHasLyrics } from '../player/Lyrics'
import { usePlayer, usePlayerState } from '../player/PlayerContext'
import { StartRadioButton } from '../player/Station'
import { TrackActions } from '../player/TrackActions'
import { useFullAccess } from '../player/TrackList'
import { Button, Link } from '../ui'

/** Asks a listener who hears only the preview to join; visitors may also log in. */
function JoinStrip() {
  const { user } = useSession()
  const site = useSite()
  const money = useMoney()
  const { pathname } = useLocation()
  const price = site.membershipPriceCents
  return (
    <div className="join-strip">
      <p>{price != null ? `Hear the whole track: join for ${money(price)} a month.` : 'Hear the whole track: join to stream everything.'}</p>
      <div className="row">
        {user ? null : <Button label="Log in" href={`/login?next=${encodeURIComponent(pathname)}`} />}
        <Button label="Join" variant="primary" href="/membership" />
      </div>
    </div>
  )
}

/** The words, without timing: the player's lyrics panel follows the music. */
function TrackLyrics({ track }: { track: Track }) {
  const q = useQuery(`lyrics:${track.id}`, () => loadLyrics(track.id))
  return (
    <Section title="Lyrics">
      <QueryView query={q} label="Loading the lyrics">
        {(lyrics) =>
          lyrics?.lines.length ? (
            <ol className="track-lyrics" aria-label={`Lyrics of ${track.title}`}>
              {lyrics.lines.map((l, i) =>
                l.text === '' ? (
                  <li key={i} className="lyrics-gap" aria-hidden="true" />
                ) : isSection(l.text) ? (
                  <li key={i} className="lyrics-section">
                    <span className="lyrics-section-label">{sectionLabel(l.text)}</span>
                  </li>
                ) : (
                  <li key={i}>
                    <span className="lyrics-line">
                      <LyricText text={l.text} />
                    </span>
                  </li>
                ),
              )}
            </ol>
          ) : (
            <p className="muted">This track has no lyrics.</p>
          )
        }
      </QueryView>
    </Section>
  )
}

function TrackView({ track }: { track: Track }) {
  useTitle(`${track.title} — ${track.artist.name}`)
  const player = usePlayer()
  const full = useFullAccess()(track)
  const isCurrent = usePlayerState((s) => s.current?.id === track.id)
  const active = usePlayerState((s) => s.status === 'playing' || s.status === 'loading')
  const playing = isCurrent && active
  const hasLyrics = useHasLyrics(track)
  // The track carries only its release's id; the title comes from the release itself.
  const release = useQuery(`release:${track.releaseId ?? ''}`, (signal) => (track.releaseId ? api.release(track.releaseId, signal) : Promise.resolve(null)))

  const art = artStyle(track.artworkColor)
  return (
    <div className={art ? 'page art-page' : 'page'} style={art}>
      <header className="hero track-hero">
        {track.artworkUrl ? <img className="hero-art" src={track.artworkUrl} alt={`Artwork of ${track.title}`} /> : <div className="hero-art art-fallback" aria-hidden="true" />}
        <div className="stack tight">
          <span className="eyebrow">Track</span>
          <h1>{track.title}</h1>
          <div>
            <Link to={artistPath(track.artist.slug)}>{track.artist.name}</Link>
          </div>
          {track.releaseId && release.data ? (
            <div>
              From <Link to={releasePath(track.releaseId)}>{release.data.title}</Link>
            </div>
          ) : track.releaseId && release.error ? (
            <div>
              <Link to={releasePath(track.releaseId)}>See the release</Link>
            </div>
          ) : null}
          <dl className="track-facts">
            <dt>Length</dt>
            <dd>{formatDuration(track.durationMs)}</dd>
            {track.credits.map((c, i) => (
              <div key={i} style={{ display: 'contents' }}>
                <dt>{c.role}</dt>
                <dd>{c.name}</dd>
              </div>
            ))}
            {track.isrc ? (
              <>
                <dt>ISRC</dt>
                <dd className="num">{formatISRC(track.isrc)}</dd>
              </>
            ) : null}
          </dl>
          <div className="row">
            <Button
              label={playing ? 'Pause' : full ? 'Play' : 'Play preview'}
              variant="primary"
              size="lg"
              icon={playing ? <PauseIcon /> : <PlayIcon />}
              onClick={() => (isCurrent ? player.toggle() : void player.playQueue([track], 0))}
            />
            <Button label="Add to queue" onClick={() => player.enqueue([track])} />
            <StartRadioButton seed={`track:${track.id}`} track={track} />
            <ShareButton title={`${track.title} — ${track.artist.name}`} path={trackPath(track.id)} />
            <TrackActions track={track} share={false} radio={false} />
          </div>
        </div>
      </header>
      {full ? null : <JoinStrip />}
      {hasLyrics ? <TrackLyrics track={track} /> : null}
      {track.releaseId ? (
        <p className="muted" style={{ fontSize: 14 }}>
          Is this yours and posted without permission? <Link to={`/legal/copyright?release=${track.releaseId}`}>Report it</Link>.
        </p>
      ) : null}
    </div>
  )
}

export function TrackPublic() {
  const { id = '' } = useParams()
  const q = useQuery(`track:${id}`, (signal) => api.track(id, signal))
  return <QueryView query={q}>{(track) => <TrackView track={track} />}</QueryView>
}

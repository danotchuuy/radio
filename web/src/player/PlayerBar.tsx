import { artStyle } from '../lib/artColor'
import { useEffect, useId, useRef, useState } from 'react'
import { Link } from 'react-router'
import type { Track } from '../api/types'
import { useGenreNames } from '../app/genres'
import { CloseIcon, CollapseIcon, ExpandIcon, LyricsIcon, NextIcon, PauseIcon, PlayIcon, PrevIcon, QueueIcon, RepeatIcon, ShuffleIcon, ThumbDownIcon, ThumbUpIcon, VolumeIcon } from '../app/icons'
import { useRating } from '../app/ratings'
import { ShareButton } from '../app/share'
import { useSite } from '../app/site'
import { formatDuration } from '../lib/format'
import { trackPath } from '../lib/share'
import { reasonHint, stationName } from '../lib/stations'
import { Button } from '../ui'
import { LyricsPanel, useHasLyrics } from './Lyrics'
import { activeShuffle } from './controller'
import { connectMediaSession } from './mediaSession'
import { usePlayer, usePlayerState } from './PlayerContext'

/** Where single-key shortcuts must stay out of the way: text entry, and open dialogs and menus. */
const isTyping = (t: EventTarget | null): boolean => {
  if (!(t instanceof HTMLElement)) return false
  if (t.isContentEditable || ['TEXTAREA', 'SELECT'].includes(t.tagName)) return true
  if (t instanceof HTMLInputElement && !['range', 'checkbox', 'radio', 'button', 'submit'].includes(t.type)) return true
  return !!t.closest('[role="dialog"],[role="alertdialog"],[role="menu"],[role="listbox"],[role="combobox"],dialog')
}
/** Space already activates a focused button, link or control, so it must not also toggle playback. */
const spaceIsTaken = (t: EventTarget | null): boolean => t instanceof HTMLElement && !!t.closest('button,a,input,summary,[role="button"],[role="tab"],[role="checkbox"]')

/** Thumbs up and down for the track playing, for signed-in people. Thumbs down on a station track also skips it. */
function Thumbs({ track }: { track: Track }) {
  const player = usePlayer()
  const { enabled, rating, set } = useRating(track.id)
  if (!enabled) return null
  const up = rating === 1
  const down = rating === -1
  const onStation = player.isStationTrack(track.id)
  return (
    <span className="player-thumbs">
      <button type="button" className="icon-button thumb" aria-label="Thumbs up" aria-pressed={up} title={up ? 'Take back the thumbs up' : 'Thumbs up: more like this on stations'} onClick={() => set(up ? 0 : 1)}>
        <ThumbUpIcon filled={up} />
      </button>
      <button
        type="button"
        className="icon-button thumb"
        aria-label="Thumbs down"
        aria-pressed={down}
        title={down ? 'Take back the thumbs down' : onStation ? 'Thumbs down: skip it, and stations leave it out' : 'Thumbs down: stations leave it out'}
        onClick={() => {
          set(down ? 0 : -1)
          if (!down && onStation) player.next()
        }}
      >
        <ThumbDownIcon filled={down} />
      </button>
    </span>
  )
}

/** The now-playing strip. It sits outside the routed page, so it survives navigation. */
export function PlayerBar() {
  const player = usePlayer()
  const site = useSite()
  const s = usePlayerState((x) => x)
  // One panel at a time above the bar: the queue or the lyrics.
  const [panel, setPanel] = useState<'queue' | 'lyrics' | null>(null)
  const queueOpen = panel === 'queue'
  // The queue can fill the screen above the bar; closing it goes back to the small panel next time.
  const [queueFull, setQueueFull] = useState(false)
  const queueRef = useRef<HTMLDivElement>(null)
  const queueId = useId()
  const lyricsId = useId()
  const { current } = s
  const hasLyrics = useHasLyrics(current)
  const genreNames = useGenreNames()

  // Keyboard: space or K play/pause, J and L seek 10 s, Shift+N / Shift+P next and previous, M mute,
  // Shift+S shuffle, Shift+R repeat.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented || e.ctrlKey || e.metaKey || e.altKey || isTyping(e.target)) return
      if (player.getState().index < 0) return
      const k = e.key.toLowerCase()
      if (k === ' ' && spaceIsTaken(e.target)) return
      if (k === ' ' || k === 'k') player.toggle()
      else if (k === 'j') player.seekBy(-10_000)
      else if (k === 'l') player.seekBy(10_000)
      else if (k === 'm') player.toggleMute()
      else if (k === 'n' && e.shiftKey) player.next()
      else if (k === 'p' && e.shiftKey) player.previous()
      else if (k === 's' && e.shiftKey) player.toggleShuffle()
      else if (k === 'r' && e.shiftKey) player.cycleRepeat()
      else return
      e.preventDefault()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [player])

  // Escape leaves the full-screen queue for the small panel.
  useEffect(() => {
    if (!queueOpen || !queueFull) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented) return
      e.preventDefault()
      setQueueFull(false)
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [queueOpen, queueFull])

  // Opening or resizing the queue brings the current track into view.
  useEffect(() => {
    if (!queueOpen) return
    queueRef.current?.querySelector('.is-current')?.scrollIntoView({ block: 'nearest' })
  }, [queueOpen, queueFull])

  // Media Session: OS media controls, lock screens, media keys and headphone buttons.
  useEffect(() => connectMediaSession(player, { album: site.name }), [player, site.name])

  if (!current) return null

  const playing = s.status === 'playing' || s.status === 'loading'
  const duration = s.durationMs
  const notice = s.notice
  const { station } = s
  const shuffle = activeShuffle(s)
  const repeat = s.repeat
  const repeatLabel = repeat === 'one' ? 'Repeat one' : repeat === 'all' ? 'Repeat: all' : 'Repeat: off'
  const shuffleTitle = station ? 'Shuffle is off during a station' : 'Shuffle'

  return (
    <aside className="player t-rise" aria-label="Player" style={artStyle(current.artworkColor)}>
      {notice ? (
        <div className={`player-notice ${notice.kind === 'error' || notice.kind === 'unsupported' ? 'is-error' : ''}`} role={notice.kind === 'error' || notice.kind === 'unsupported' ? 'alert' : 'status'}>
          <span>{notice.message}</span>
          <span className="row">
            {notice.kind === 'join' ? <Button label="Join" variant="primary" size="sm" href="/membership" /> : null}
            {notice.kind === 'login' ? (
              <>
                <Button label="Log in" size="sm" href="/login" />
                <Button label="Join" variant="primary" size="sm" href="/membership" />
              </>
            ) : null}
            <button type="button" className="icon-button" aria-label="Dismiss message" onClick={() => player.dismissNotice()}>
              <CloseIcon />
            </button>
          </span>
        </div>
      ) : null}

      <div className="player-row">
        <div className="player-now">
          {current.artworkUrl ? <img className="player-art" src={current.artworkUrl} alt="" /> : <div className="player-art art-fallback" aria-hidden="true" />}
          <div className="player-meta">
            <div className="player-title" title={current.title}>
              {current.releaseId ? <Link to={`/releases/${current.releaseId}`}>{current.title}</Link> : current.title}
              {s.mode === 'preview' ? <span className="chip">Preview</span> : null}
            </div>
            <div className="player-artist">
              <Link to={`/artists/${current.artist.slug}`}>{current.artist.name}</Link>
              {station ? <span className="player-station"> · {stationName(station.title)}</span> : null}
            </div>
          </div>
        </div>

        <div className="player-controls">
          <div className="player-buttons">
            <button type="button" className="icon-button mode-button" aria-label="Shuffle" aria-pressed={shuffle} aria-keyshortcuts="Shift+S" title={shuffleTitle} disabled={!!station} onClick={() => player.toggleShuffle()}>
              <ShuffleIcon />
            </button>
            <button type="button" className="icon-button" aria-label="Previous track" onClick={() => player.previous()}>
              <PrevIcon />
            </button>
            <button type="button" className="icon-button play-button" aria-label={playing ? 'Pause' : 'Play'} aria-busy={s.status === 'loading'} onClick={() => player.toggle()}>
              {playing ? <PauseIcon /> : <PlayIcon />}
            </button>
            <button type="button" className="icon-button" aria-label="Next track" disabled={!player.hasNext()} onClick={() => player.next()}>
              <NextIcon />
            </button>
            <button type="button" className="icon-button mode-button" aria-label={repeatLabel} aria-pressed={repeat !== 'off'} aria-keyshortcuts="Shift+R" title={repeatLabel} onClick={() => player.cycleRepeat()}>
              <RepeatIcon />
              {repeat === 'one' ? <span className="mode-badge" aria-hidden="true">1</span> : null}
            </button>
          </div>
          <div className="player-progress">
            <span className="time" aria-hidden="true">{formatDuration(s.positionMs)}</span>
            <input
              className="range"
              type="range"
              aria-label="Position in track"
              min={0}
              max={Math.max(duration, 1)}
              step={1000}
              value={Math.min(s.positionMs, Math.max(duration, 1))}
              aria-valuetext={`${formatDuration(s.positionMs)} of ${formatDuration(duration)}`}
              style={{ '--fill': `${duration ? (s.positionMs / duration) * 100 : 0}%` } as React.CSSProperties}
              onChange={(e) => player.seek(Number(e.target.value))}
              disabled={!duration}
            />
            <span className="time" aria-hidden="true">{duration ? formatDuration(duration) : '–:––'}</span>
          </div>
        </div>

        <div className="player-side">
          <Thumbs track={current} />
          <button type="button" className="icon-button player-mute" aria-label={s.muted ? 'Unmute' : 'Mute'} aria-pressed={s.muted} onClick={() => player.toggleMute()}>
            <VolumeIcon muted={s.muted || s.volume === 0} />
          </button>
          <input
            className="range volume"
            type="range"
            aria-label="Volume"
            min={0}
            max={1}
            step={0.05}
            value={s.muted ? 0 : s.volume}
            aria-valuetext={`${Math.round((s.muted ? 0 : s.volume) * 100)}%`}
            style={{ '--fill': `${(s.muted ? 0 : s.volume) * 100}%` } as React.CSSProperties}
            onChange={(e) => player.setVolume(Number(e.target.value))}
          />
          {/* Phones have little room here; the track page and track rows have Share too. */}
          <span className="player-share">
            <ShareButton icon title={`${current.title} — ${current.artist.name}`} name={current.title} path={trackPath(current.id)} />
          </span>
          {hasLyrics ? (
            <button type="button" className="icon-button" aria-label="Lyrics" aria-expanded={panel === 'lyrics'} aria-controls={lyricsId} onClick={() => setPanel((p) => (p === 'lyrics' ? null : 'lyrics'))}>
              <LyricsIcon />
            </button>
          ) : null}
          <button type="button" className="icon-button" aria-label="Queue" aria-expanded={queueOpen} aria-controls={queueId} onClick={() => {
              if (queueOpen) setQueueFull(false)
              setPanel((p) => (p === 'queue' ? null : 'queue'))
            }}>
            <QueueIcon />
          </button>
        </div>
      </div>

      {panel === 'lyrics' && hasLyrics ? <LyricsPanel track={current} id={lyricsId} onClose={() => setPanel(null)} /> : null}
      {queueOpen ? (
        <div id={queueId} ref={queueRef} className={queueFull ? 'queue is-full' : 'queue t-pop'} role="region" aria-label="Queue">
          <div className="queue-head">
            {station ? (
              <span className="queue-station">
                <strong>{stationName(station.title)}</strong>
                <span className="muted" role="status">
                  {station.loading ? 'Finding more…' : station.exhausted ? 'No more to add for now' : 'Keeps going as you listen'}
                </span>
              </span>
            ) : (
              <strong>Queue</strong>
            )}
            <span className="row">
              <button
                type="button"
                className="icon-button"
                aria-label={queueFull ? 'Exit full screen' : 'Full screen'}
                title={queueFull ? 'Exit full screen' : 'Full screen'}
                aria-keyshortcuts={queueFull ? 'Escape' : undefined}
                onClick={() => setQueueFull((f) => !f)}
              >
                {queueFull ? <CollapseIcon /> : <ExpandIcon />}
              </button>
              <button
                type="button"
                className="icon-button"
                aria-label="Close queue"
                onClick={() => {
                  setPanel(null)
                  setQueueFull(false)
                }}
              >
                <CloseIcon />
              </button>
            </span>
          </div>
          {/* In play order, so what follows the current track is what plays next, shuffled or not. */}
          <ol className="queue-list">
            {s.order.map((i) => ({ i, t: s.queue[i]! })).map(({ i, t }) => (
              <li key={`${t.id}-${i}`} className={i === s.index ? 'is-current' : undefined}>
                <button type="button" className="queue-item" aria-current={i === s.index ? 'true' : undefined} onClick={() => void player.playAt(i)}>
                  {queueFull ? t.artworkUrl ? <img className="queue-art" src={t.artworkUrl} alt="" loading="lazy" /> : <span className="queue-art art-fallback" aria-hidden="true" /> : null}
                  <span className="queue-text">
                    <span className="queue-title">{t.title}</span>
                    <span className="muted">{t.artist.name}</span>
                    {station?.reasons[t.id] ? <span className="queue-reason">{reasonHint(station.reasons[t.id], genreNames)}</span> : null}
                  </span>
                  {queueFull && t.durationMs ? <span className="queue-time muted">{formatDuration(t.durationMs)}</span> : null}
                </button>
                {i !== s.index ? (
                  <button type="button" className="icon-button" aria-label={`Remove ${t.title} from the queue`} onClick={() => player.removeFromQueue(i)}>
                    <CloseIcon />
                  </button>
                ) : (
                  <span className="queue-remove-space" aria-hidden="true" />
                )}
              </li>
            ))}
          </ol>
        </div>
      ) : null}
    </aside>
  )
}

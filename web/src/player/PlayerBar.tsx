import { useEffect, useId, useState } from 'react'
import { Link } from 'react-router'
import { CloseIcon, LyricsIcon, NextIcon, PauseIcon, PlayIcon, PrevIcon, QueueIcon, RepeatIcon, ShuffleIcon, VolumeIcon } from '../app/icons'
import { useSite } from '../app/site'
import { formatDuration } from '../lib/format'
import { Button } from '../ui'
import { LyricsPanel, useHasLyrics } from './Lyrics'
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

/** The now-playing strip. It sits outside the routed page, so it survives navigation. */
export function PlayerBar() {
  const player = usePlayer()
  const site = useSite()
  const s = usePlayerState((x) => x)
  // One panel at a time above the bar: the queue or the lyrics.
  const [panel, setPanel] = useState<'queue' | 'lyrics' | null>(null)
  const queueOpen = panel === 'queue'
  const queueId = useId()
  const lyricsId = useId()
  const { current } = s
  const hasLyrics = useHasLyrics(current)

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

  // Media Session: lock-screen and hardware media keys.
  const artwork = current?.artworkUrl
  const title = current?.title
  const artistName = current?.artist.name
  useEffect(() => {
    const ms = navigator.mediaSession
    if (!ms) return
    if (!title) {
      ms.metadata = null
      return
    }
    ms.metadata = new MediaMetadata({
      title,
      artist: artistName,
      album: site.name,
      artwork: artwork ? [{ src: artwork }] : [],
    })
    const set = (action: MediaSessionAction, fn: MediaSessionActionHandler | null) => {
      try {
        ms.setActionHandler(action, fn)
      } catch {
        // This browser does not know the action.
      }
    }
    set('play', () => player.toggle())
    set('pause', () => player.pause())
    set('previoustrack', () => player.previous())
    set('nexttrack', () => player.next())
    set('seekto', (d) => d.seekTime != null && player.seek(d.seekTime * 1000))
    set('seekbackward', (d) => player.seekBy(-(d.seekOffset ?? 10) * 1000))
    set('seekforward', (d) => player.seekBy((d.seekOffset ?? 10) * 1000))
  }, [player, title, artistName, artwork, site.name])
  useEffect(() => {
    if (navigator.mediaSession) navigator.mediaSession.playbackState = s.status === 'playing' ? 'playing' : s.status === 'paused' ? 'paused' : 'none'
  }, [s.status])

  if (!current) return null

  const playing = s.status === 'playing' || s.status === 'loading'
  const duration = s.durationMs
  const notice = s.notice
  const repeatLabel = s.repeat === 'one' ? 'Repeat one' : s.repeat === 'all' ? 'Repeat: all' : 'Repeat: off'

  return (
    <aside className="player t-rise" aria-label="Player">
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
            </div>
          </div>
        </div>

        <div className="player-controls">
          <div className="player-buttons">
            <button type="button" className="icon-button mode-button" aria-label="Shuffle" aria-pressed={s.shuffle} aria-keyshortcuts="Shift+S" title="Shuffle" onClick={() => player.toggleShuffle()}>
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
            <button type="button" className="icon-button mode-button" aria-label={repeatLabel} aria-pressed={s.repeat !== 'off'} aria-keyshortcuts="Shift+R" title={repeatLabel} onClick={() => player.cycleRepeat()}>
              <RepeatIcon />
              {s.repeat === 'one' ? <span className="mode-badge" aria-hidden="true">1</span> : null}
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
          <button type="button" className="icon-button" aria-label={s.muted ? 'Unmute' : 'Mute'} aria-pressed={s.muted} onClick={() => player.toggleMute()}>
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
          {hasLyrics ? (
            <button type="button" className="icon-button" aria-label="Lyrics" aria-expanded={panel === 'lyrics'} aria-controls={lyricsId} onClick={() => setPanel((p) => (p === 'lyrics' ? null : 'lyrics'))}>
              <LyricsIcon />
            </button>
          ) : null}
          <button type="button" className="icon-button" aria-label="Queue" aria-expanded={queueOpen} aria-controls={queueId} onClick={() => setPanel((p) => (p === 'queue' ? null : 'queue'))}>
            <QueueIcon />
          </button>
        </div>
      </div>

      {panel === 'lyrics' && hasLyrics ? <LyricsPanel track={current} id={lyricsId} onClose={() => setPanel(null)} /> : null}
      {queueOpen ? (
        <div id={queueId} className="queue t-pop" role="region" aria-label="Queue">
          <div className="queue-head">
            <strong>Queue</strong>
            <button type="button" className="icon-button" aria-label="Close queue" onClick={() => setPanel(null)}>
              <CloseIcon />
            </button>
          </div>
          {/* In play order, so what follows the current track is what plays next, shuffled or not. */}
          <ol className="queue-list">
            {s.order.map((i) => ({ i, t: s.queue[i]! })).map(({ i, t }) => (
              <li key={`${t.id}-${i}`} className={i === s.index ? 'is-current' : undefined}>
                <button type="button" className="queue-item" aria-current={i === s.index ? 'true' : undefined} onClick={() => void player.playAt(i)}>
                  <span className="queue-title">{t.title}</span>
                  <span className="muted">{t.artist.name}</span>
                </button>
                {i !== s.index ? (
                  <button type="button" className="icon-button" aria-label={`Remove ${t.title} from the queue`} onClick={() => player.removeFromQueue(i)}>
                    <CloseIcon />
                  </button>
                ) : null}
              </li>
            ))}
          </ol>
        </div>
      ) : null}
    </aside>
  )
}

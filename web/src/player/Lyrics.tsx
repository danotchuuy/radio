import { useEffect, useRef, useState, useSyncExternalStore } from 'react'
import { api, isApiError } from '../api/client'
import type { Lyrics, Track } from '../api/types'
import { CloseIcon } from '../app/icons'
import { activeLine, isSection, isSung, lineParts, sectionLabel } from '../lib/lyrics'
import { usePlayer, usePlayerState } from './PlayerContext'

// Lyrics change rarely; one fetch per track per page load is enough. Null when the track has none.
const cache = new Map<string, Promise<Lyrics | null>>()
export function loadLyrics(trackId: string): Promise<Lyrics | null> {
  let p = cache.get(trackId)
  if (!p) {
    p = api.lyrics(trackId).catch((e: unknown) => {
      cache.delete(trackId) // try again next time, unless the track simply has none
      if (isApiError(e, 'not_found')) return null
      throw e
    })
    cache.set(trackId, p)
  }
  return p
}

// Tracks whose lyrics were added or removed in this browser since the player got its copy.
const changed = new Map<string, boolean>()
const listeners = new Set<() => void>()
const subscribe = (fn: () => void) => {
  listeners.add(fn)
  return () => listeners.delete(fn)
}

/** After an artist saves (true) or removes (false) a track's lyrics: show the change at once in this browser. */
export function lyricsChanged(trackId: string, has: boolean) {
  cache.delete(trackId)
  changed.set(trackId, has)
  listeners.forEach((fn) => fn())
}

/** Whether the track has lyrics, counting edits made in this browser. */
export function useHasLyrics(track: Track | null): boolean {
  const override = useSyncExternalStore(subscribe, () => (track ? changed.get(track.id) : undefined))
  return override ?? !!track?.hasLyrics
}

/** A sung line's words, with `[cues]` and `(backing vocals)` styled apart. */
export function LyricText({ text }: { text: string }) {
  return (
    <>
      {lineParts(text).map((p, i) =>
        p.kind === 'sung' ? (
          p.text
        ) : (
          <span key={i} className={p.kind === 'cue' ? 'lyrics-cue' : 'lyrics-aside'}>
            {p.text}
          </span>
        ),
      )}
    </>
  )
}

/** When the first sung line after `i` starts, or null. */
function sectionStart(lines: { text: string; timeMs: number | null }[], i: number): number | null {
  for (let j = i + 1; j < lines.length; j++) if (isSung(lines[j]!)) return lines[j]!.timeMs
  return null
}

type Loaded = { trackId: string; lyrics: Lyrics | null } | { trackId: string; error: true }

/**
 * The lyrics of the playing track; `inline` sits them in the now-playing view. Synced lyrics highlight the line being sung and follow it;
 * choosing a line plays from there.
 */
export function LyricsPanel({ track, id, onClose, inline = false }: { track: Track; id: string; onClose: () => void; inline?: boolean }) {
  const player = usePlayer()
  const positionMs = usePlayerState((s) => s.positionMs)
  const [loaded, setLoaded] = useState<Loaded | null>(null)
  const listRef = useRef<HTMLOListElement | null>(null)
  // While the listener scrolls by hand, the panel does not pull them back for a moment.
  const manualUntil = useRef(0)

  useEffect(() => {
    let live = true
    loadLyrics(track.id).then(
      (lyrics) => live && setLoaded({ trackId: track.id, lyrics }),
      () => live && setLoaded({ trackId: track.id, error: true }),
    )
    return () => {
      live = false
    }
  }, [track.id])

  const current = loaded?.trackId === track.id ? loaded : null
  const lyrics = current && 'lyrics' in current ? current.lyrics : null
  const synced = !!lyrics?.synced
  const active = synced && lyrics ? activeLine(lyrics.lines, positionMs) : -1

  useEffect(() => {
    if (active < 0 || Date.now() < manualUntil.current) return
    const el = listRef.current?.querySelector<HTMLElement>(`[data-line="${active}"]`)
    const list = listRef.current
    if (!el || !list) return
    // Keep the sung line a third of the way down, where the eye rests.
    const top = el.offsetTop - list.clientHeight / 3
    list.scrollTo({ top, behavior: window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth' })
  }, [active])

  return (
    <div id={id} className={inline ? 'lyrics-panel is-inline' : 'lyrics-panel t-pop'} role="region" aria-label={`Lyrics of ${track.title}`}>
      <div className="queue-head">
        <strong>Lyrics</strong>
        <button type="button" className="icon-button" aria-label="Close lyrics" onClick={onClose}>
          <CloseIcon />
        </button>
      </div>
      {!current ? (
        <p className="muted lyrics-note" role="status">Loading the lyrics…</p>
      ) : 'error' in current ? (
        <p className="lyrics-note" role="alert">The lyrics could not be loaded. Close this and try again.</p>
      ) : !lyrics ? (
        <p className="muted lyrics-note">This track has no lyrics.</p>
      ) : (
        <>
          {!synced ? <p className="muted lyrics-note">These lyrics are not synced to the music.</p> : null}
          <ol
            ref={listRef}
            className={synced ? 'lyrics-lines is-synced' : 'lyrics-lines'}
            onWheel={() => (manualUntil.current = Date.now() + 4000)}
            onTouchMove={() => (manualUntil.current = Date.now() + 4000)}
          >
            {lyrics.lines.map((l, i) => {
              if (l.text === '') return <li key={i} className="lyrics-gap" aria-hidden="true" />
              if (isSection(l.text)) {
                const label = sectionLabel(l.text)
                const start = synced ? sectionStart(lyrics.lines, i) : null
                return (
                  <li key={i} className={i < active ? 'lyrics-section is-past' : 'lyrics-section'}>
                    {start !== null ? (
                      <button type="button" className="lyrics-section-label" aria-label={`Play from ${label}`} onClick={() => player.seek(start)}>
                        {label}
                      </button>
                    ) : (
                      <span className="lyrics-section-label">{label}</span>
                    )}
                  </li>
                )
              }
              return (
                <li key={i} data-line={i} className={i === active ? 'is-active' : i < active ? 'is-past' : undefined} aria-current={i === active ? 'true' : undefined}>
                  {synced && l.timeMs !== null ? (
                    <button type="button" className="lyrics-line" onClick={() => player.seek(l.timeMs!)}>
                      <LyricText text={l.text} />
                    </button>
                  ) : (
                    <span className="lyrics-line">
                      <LyricText text={l.text} />
                    </span>
                  )}
                </li>
              )
            })}
          </ol>
        </>
      )}
    </div>
  )
}

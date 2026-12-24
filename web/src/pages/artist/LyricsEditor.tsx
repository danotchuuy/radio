import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { api, isApiError } from '../../api/client'
import type { Autosync, LyricLine, Track } from '../../api/types'
import { useSite } from '../../app/site'
import { ActionError, Loading } from '../../app/states'
import { CloseIcon, PlayIcon } from '../../app/icons'
import { useAction } from '../../app/useQuery'
import { readFileLyrics } from '../../lib/audioTags'
import { AUDIO_ACCEPT } from './common'
import { activeLine, formatLyricTime, isLrc, isSection, isSung, isSynced, parseLyrics, parseLyricTime, parseTagLyrics, retime, sectionLabel, toLrc, toPlainText } from '../../lib/lyrics'
import { LyricText, lyricsChanged } from '../../player/Lyrics'
import { usePlayer, usePlayerState } from '../../player/PlayerContext'
import { Badge, Button, ConfirmDialog, Dialog, Notice, Spinner, Tabs, TextArea, useToast } from '../../ui'

export type LyricsStep = 'write' | 'sync'
type Step = LyricsStep

/** Jumping to a line starts this much before it, so its first word is heard. */
const JUMP_LEAD_MS = 1000

const isAudio = (f: File) => f.type.startsWith('audio/') || /\.(mp3|m4a|aac|flac|wav|aiff?|ogg|opus|wma)$/i.test(f.name)

/** The next sung line (not a gap or a section label) at or after `from`, or -1. */
function nextWords(lines: LyricLine[], from: number): number {
  for (let i = Math.max(0, from); i < lines.length; i++) if (isSung(lines[i]!)) return i
  return -1
}

/** The first line whose time is earlier than a timed line before it, or -1. */
function outOfOrder(lines: LyricLine[]): number {
  let last = -1
  for (let i = 0; i < lines.length; i++) {
    const t = lines[i]!.timeMs
    if (!isSung(lines[i]!) || t === null) continue
    if (t < last) return i
    last = t
  }
  return -1
}

/**
 * Write or import a track's lyrics, then sync them: play the track and tap as each line starts.
 * Times can be typed or nudged by hand afterwards. A track without lyrics starts from those found
 * in its uploaded file, if any: they are published only when saved.
 */
export function LyricsEditor({
  track,
  onClose,
  onChange,
  initialStep = 'write',
  onDismissTags,
}: {
  track: Track
  onClose: () => void
  onChange: (t: Track) => void
  /** The step to open on: 'sync' when suggested times are ready. */
  initialStep?: Step
  /** Called when the artist turns down the lyrics found in the file. */
  onDismissTags?: () => void
}) {
  const toast = useToast()
  const site = useSite()
  const [lines, setLines] = useState<LyricLine[] | null>(null)
  const [loadError, setLoadError] = useState<unknown>(null)
  const [step, setStep] = useState<Step>(initialStep)
  const [removing, setRemoving] = useState(false)
  // Whether the lines are the ones found in the uploaded file, not saved yet.
  const [fromTags, setFromTags] = useState(false)
  // Bumped to start the words box again from new lines.
  const [version, setVersion] = useState(0)
  // Lines an automatic sync was unsure of, until the artist sets their time.
  const [unsure, setUnsure] = useState<ReadonlySet<number>>(new Set())

  useEffect(() => {
    const ctrl = new AbortController()
    const failed = (e: unknown) => {
      if (ctrl.signal.aborted) return
      if (isApiError(e, 'not_found')) setLines([])
      else setLoadError(e)
    }
    if (track.hasLyrics) api.ownLyrics(track.id, ctrl.signal).then((l) => setLines(l.lines), failed)
    else
      // Lyrics found in the file are a head start: without them the artist starts from nothing.
      api.tagLyrics(track.id, ctrl.signal).then(
        (l) => {
          setLines(l.lines)
          setFromTags(true)
        },
        () => !ctrl.signal.aborted && setLines([]),
      )
    return () => ctrl.abort()
  }, [track.id, track.hasLyrics])

  const dismiss = useAction(async () => {
    await api.dismissTagLyrics(track.id)
    setFromTags(false)
    setLines([])
    setUnsure(new Set())
    setStep('write')
    setVersion((v) => v + 1)
    onDismissTags?.()
    toast(`The lyrics from the file won’t be used for “${track.title}”`)
  })

  const save = useAction(async () => {
    if (!lines) return
    const saved = await api.saveLyrics(track.id, lines)
    lyricsChanged(track.id, true)
    onChange({ ...track, hasLyrics: true })
    toast(saved.synced ? `Synced lyrics saved for “${track.title}”` : `Lyrics saved for “${track.title}”`)
    onClose()
  })
  const remove = useAction(async () => {
    await api.deleteLyrics(track.id)
    lyricsChanged(track.id, false)
    onChange({ ...track, hasLyrics: false })
    toast(`Lyrics removed from “${track.title}”`)
    onClose()
  })

  // Section labels count as content for saving, but have no time.
  const hasText = lines?.some((l) => l.text !== '') ?? false
  const words = lines?.filter(isSung).length ?? 0
  const timed = lines?.filter((l) => isSung(l) && l.timeMs !== null).length ?? 0
  const badOrder = lines ? outOfOrder(lines) : -1
  const notices =
    unsure.size > 0 || badOrder >= 0 ? (
      <div className="lyrics-notices">
        {unsure.size > 0 ? (
          <Notice tone="warning" title={`Check ${unsure.size === 1 ? '1 line' : `${unsure.size} lines`} marked “Check”`}>
            The automatic sync was not sure of {unsure.size === 1 ? 'its time' : 'their times'}. Play from just before each one and fix it, or press Now as it starts. If a time is right, choose its “Check” mark to accept it.
          </Notice>
        ) : null}
        {badOrder >= 0 ? (
          <Notice tone="error" title={`Line ${badOrder + 1} starts before the line above it`}>
            Fix its time, or sync again from the line above.
          </Notice>
        ) : null}
      </div>
    ) : null

  return (
    <Dialog open onClose={onClose} title={`Lyrics for “${track.title}”`} width={720}>
      {lines === null ? (
        loadError ? <ActionError error={loadError} /> : <Loading label="Getting the lyrics" />
      ) : (
        // Only the middle scrolls: the steps stay at the top and the status and Save at the bottom.
        // Notices sit in the scrolling part, in the flow, so they never cover or push out anything.
        <div className="lyrics-editor">
          <Tabs<Step>
            label="Lyrics steps"
            value={step}
            onChange={setStep}
            tabs={[
              { value: 'write', label: 'Words' },
              { value: 'sync', label: 'Sync to the music' },
            ]}
          />
          <div className="lyrics-editor-step">
            {fromTags ? (
              <Notice
                tone="info"
                title="These lyrics came from the uploaded file"
                action={<Button label="Don’t use them" size="sm" variant="ghost" loading={dismiss.pending} onClick={() => void dismiss.run()} />}
              >
                Listeners don’t see them yet. Check the words{site.lyricsAutoSync ? ' and the suggested times' : ''}, then save them to publish them.
              </Notice>
            ) : null}
            {step === 'write' ? (
              <>
                {notices}
                <WriteStep
                  key={version}
                  lines={lines}
                  setLines={(l) => {
                    setLines(l)
                    setUnsure(new Set()) // the lines may have moved
                  }}
                />
              </>
            ) : (
              <SyncStep track={track} lines={lines} setLines={setLines} unsure={unsure} setUnsure={setUnsure} notices={notices} />
            )}
          </div>

          <div className="lyrics-editor-footer">
            <ActionError error={save.error ?? remove.error ?? dismiss.error} />
            <div className="row between" style={{ alignItems: 'center' }}>
              <span className="muted" style={{ fontSize: 14 }} role="status">
                {!hasText ? 'No lyrics yet.' : words === 0 ? 'No sung lines yet.' : `${timed} of ${words} lines have a time.`}{' '}
                {lines.length && isSynced(lines) ? <Badge tone="success">Synced</Badge> : null}
              </span>
              <div className="row">
                {track.hasLyrics ? <Button label="Remove lyrics" variant="ghost" onClick={() => setRemoving(true)} /> : null}
                <Button label="Cancel" onClick={onClose} />
                <Button label="Save lyrics" variant="primary" disabled={!hasText || badOrder >= 0} loading={save.pending} onClick={() => void save.run()} />
              </div>
            </div>
          </div>
          <ConfirmDialog
            open={removing}
            onClose={() => setRemoving(false)}
            title="Remove the lyrics?"
            description="Listeners will no longer see lyrics for this track. You can add them again later."
            confirmLabel="Remove lyrics"
            destructive
            loading={remove.pending}
            onConfirm={async () => {
              await remove.run()
              setRemoving(false)
            }}
          />
        </div>
      )}
    </Dialog>
  )
}

function WriteStep({ lines, setLines }: { lines: LyricLine[]; setLines: (l: LyricLine[]) => void }) {
  const [importError, setImportError] = useState<string | null>(null)
  // The text box shows words only; times live alongside and survive edits to other lines.
  const [text, setText] = useState(() => toPlainText(lines))
  const onText = (v: string) => {
    if (isLrc(v)) {
      // Pasted LRC: take its times, show its words.
      const parsed = parseLyrics(v)
      setLines(parsed)
      setText(toPlainText(parsed))
      return
    }
    setText(v)
    setLines(retime(lines, v))
  }
  const [reading, setReading] = useState(false)
  const onFile = async (file: File) => {
    setImportError(null)
    // An audio file: the lyrics in its tags, as Suno and many taggers write them.
    if (isAudio(file)) {
      setReading(true)
      const found = await readFileLyrics(file)
      setReading(false)
      const parsed = found ? parseTagLyrics(found) : []
      if (!parsed.length) return setImportError('That audio file has no lyrics in its tags.')
      setLines(parsed)
      setText(toPlainText(parsed))
      return
    }
    if (file.size > 200_000) return setImportError('That file is too large for lyrics.')
    const parsed = parseLyrics(await file.text())
    if (!parsed.length) return setImportError('That file has no lyrics in it.')
    setLines(parsed)
    setText(toPlainText(parsed))
  }
  return (
    <div className="stack">
      <TextArea
        label="Lyrics"
        value={text}
        onChange={onText}
        rows={14}
        description="One line per line, with an empty line between verses. A line like [Chorus] labels a section, [whispered] inside a line is a cue, and (parentheses) are backing vocals. Pasting lyrics in LRC format keeps their times."
      />
      <div className="stack tight">
        <label htmlFor="lyrics-file" style={{ fontSize: 14 }}>
          Or import them from a lyrics file (.lrc or .txt), or from the song’s audio file if its tags hold the lyrics (Suno’s downloads often do)
        </label>
        <input
          id="lyrics-file"
          className="file-input"
          type="file"
          accept={`.lrc,.txt,text/plain,${AUDIO_ACCEPT}`}
          onChange={(e) => {
            const f = e.target.files?.[0]
            if (f) void onFile(f)
            e.target.value = ''
          }}
        />
        {reading ? <span className="muted" role="status" style={{ fontSize: 14 }}>Reading the file…</span> : null}
        {importError ? <p role="alert" style={{ margin: 0, color: 'var(--color-text-error)' }}>{importError}</p> : null}
      </div>
      {lines.some((l) => l.timeMs !== null) ? (
        <div className="row">
          <Button
            label="Download as .lrc"
            size="sm"
            variant="ghost"
            onClick={() => {
              const url = URL.createObjectURL(new Blob([toLrc(lines)], { type: 'text/plain' }))
              const a = Object.assign(document.createElement('a'), { href: url, download: 'lyrics.lrc' })
              a.click()
              URL.revokeObjectURL(url)
            }}
          />
        </div>
      ) : null}
    </div>
  )
}

type SyncProps = {
  track: Track
  lines: LyricLine[]
  setLines: (l: LyricLine[]) => void
  unsure: ReadonlySet<number>
  setUnsure: (s: ReadonlySet<number>) => void
  /** Warnings about the times, shown above the lines. */
  notices: ReactNode
}

function SyncStep({ track, lines, setLines, unsure, setUnsure, notices }: SyncProps) {
  const site = useSite()
  const player = usePlayer()
  const mine = usePlayerState((s) => s.current?.id === track.id)
  const positionMs = usePlayerState((s) => (s.current?.id === track.id ? s.positionMs : 0))
  const status = usePlayerState((s) => (s.current?.id === track.id ? s.status : 'idle'))
  const [cursor, setCursor] = useState(() => {
    const firstUntimed = lines.findIndex((l) => isSung(l) && l.timeMs === null)
    return firstUntimed >= 0 ? firstUntimed : nextWords(lines, 0)
  })
  const listRef = useRef<HTMLOListElement | null>(null)
  const playing = mine && (status === 'playing' || status === 'loading')
  const active = mine ? activeLine(lines, positionMs) : -1

  // Keep the line to tap in view.
  useEffect(() => {
    listRef.current?.querySelector(`[data-line="${cursor}"]`)?.scrollIntoView({ block: 'nearest' })
  }, [cursor])

  const words = useMemo(() => lines.filter(isSung).length, [lines])
  if (track.status === 'held') {
    return <Notice tone="info" title="Syncing opens once the track is live">This track is held for review. You can write the words now.</Notice>
  }
  if (track.status !== 'live') {
    return <Notice tone="info" title="Syncing opens once the track is live">Upload the audio and wait for it to finish converting. You can write the words now.</Notice>
  }
  if (words === 0) return <Notice tone="info" title="Write the words first">Syncing sets when each sung line starts. Section labels like [Chorus] need no time.</Notice>

  const setTime = (i: number, t: number | null) => {
    setLines(lines.map((l, j) => (j === i ? { ...l, timeMs: t } : l)))
    if (unsure.has(i)) setUnsure(new Set([...unsure].filter((x) => x !== i)))
  }
  const applySuggestions = (a: Autosync) => {
    const s = a.suggestions ?? []
    // A line the sync could not place keeps whatever time it had.
    setLines(lines.map((l, i) => (!isSung(l) || s[i]?.timeMs == null ? l : { ...l, timeMs: s[i]!.timeMs })))
    setUnsure(new Set(lines.flatMap((l, i) => (isSung(l) && !s[i]?.sure ? [i] : []))))
    setCursor(lines.findIndex((l, i) => isSung(l) && s[i]?.timeMs == null && l.timeMs === null))
  }
  /**
   * Deletes a line. Every other line keeps its time and any “Check” mark; a gap left beside
   * another gap, or at either end, goes too. When the line was next to tap, the one after it is.
   */
  const removeLine = (i: number) => {
    const order: number[] = []
    for (let j = 0; j < lines.length; j++) {
      if (j === i) continue
      if (lines[j]!.text === '' && (order.length === 0 || lines[order.at(-1)!]!.text === '')) continue
      order.push(j)
    }
    while (order.length > 0 && lines[order.at(-1)!]!.text === '') order.pop()
    const moved = new Map(order.map((j, k) => [j, k]))
    setLines(order.map((j) => lines[j]!))
    setUnsure(new Set([...unsure].flatMap((j) => (moved.has(j) ? [moved.get(j)!] : []))))
    const c = cursor === i ? nextWords(lines, i + 1) : cursor
    setCursor(c < 0 ? -1 : (moved.get(c) ?? -1))
  }
  const removeButton = (i: number) => (
    <Button label={`Remove line ${i + 1}`} size="sm" variant="ghost" icon={<CloseIcon />} iconOnly onClick={() => removeLine(i)} />
  )
  /** Keeps a doubtful line's suggested time as it is. */
  const accept = (i: number) => setUnsure(new Set([...unsure].filter((x) => x !== i)))
  const stamp = () => {
    if (cursor < 0 || !mine) return
    setTime(cursor, positionMs)
    setCursor(nextWords(lines, cursor + 1))
  }
  const undo = () => {
    // Back to the line before the cursor, clearing its time.
    let i = (cursor < 0 ? lines.length : cursor) - 1
    while (i >= 0 && !isSung(lines[i]!)) i--
    if (i < 0) return
    setTime(i, null)
    setCursor(i)
  }
  /**
   * Plays the track from just before line i: its own time, or for an untimed line the time of the
   * timed line above it (the start of the track when there is none), and makes that line the next
   * to tap. Scrubbing this way is quicker than seeking by ear.
   */
  const jumpTo = (i: number) => {
    let at = 0
    for (let j = i; j >= 0; j--) {
      const t = lines[j]!.timeMs
      if (isSung(lines[j]!) && t !== null) {
        at = t
        break
      }
    }
    if (lines[i]!.timeMs === null) setCursor(i)
    const to = Math.max(0, at - JUMP_LEAD_MS)
    if (!mine) {
      void player.playQueue([track], 0).then(() => player.seek(to))
      return
    }
    player.seek(to)
    if (status !== 'playing' && status !== 'loading') player.toggle()
  }
  const playPause = () => {
    if (!mine) void player.playQueue([track], 0)
    else player.toggle()
  }

  return (
    <div className="lyrics-sync-step">
      <p className="muted" style={{ margin: 0, fontSize: 14 }}>
        Press Play, then press <strong>Next line</strong> (or Space or Enter while it is focused) as each line starts. Choose a line to sync again from
        there, or ▶ beside it to play from just before it. You can also type a time, like 1:05.25, or remove a line with ×.
      </p>
      <div className="row lyrics-sync-controls" style={{ alignItems: 'center' }}>
        <Button label={playing ? 'Pause' : mine ? 'Play' : 'Play the track'} onClick={playPause} />
        <Button label="Back 5 seconds" size="sm" variant="ghost" disabled={!mine} onClick={() => player.seekBy(-5000)} />
        <span className="num" aria-label="Position" style={{ minWidth: 72 }}>{formatLyricTime(positionMs)}</span>
        <Button label={cursor < 0 ? 'All lines synced' : 'Next line'} variant="primary" disabled={!mine || cursor < 0} onClick={stamp} />
        <Button label="Undo" size="sm" variant="ghost" disabled={cursor === nextWords(lines, 0)} onClick={undo} />
        <Button
          label="Clear all times"
          size="sm"
          variant="ghost"
          onClick={() => {
            setLines(lines.map((l) => ({ ...l, timeMs: null })))
            setUnsure(new Set())
            setCursor(nextWords(lines, 0))
          }}
        />
      </div>
      {site.lyricsAutoSync ? <AutoSync track={track} lines={lines} onApply={applySuggestions} /> : null}
      {notices}
      <ol ref={listRef} className="lyrics-sync">
        {lines.map((l, i) =>
          l.text === '' ? (
            <li key={i} className="lyrics-gap" aria-hidden="true" />
          ) : isSection(l.text) ? (
            <li key={i} className="lyrics-section">
              <span className="lyrics-section-label">{sectionLabel(l.text)}</span>
              {removeButton(i)}
            </li>
          ) : (
            <li
              key={i}
              data-line={i}
              className={[i === cursor ? 'is-next' : '', i === active ? 'is-active' : '', unsure.has(i) ? 'is-unsure' : ''].join(' ')}
              aria-current={i === active ? 'true' : undefined}
            >
              <TimeInput label={`Time of line ${i + 1}`} value={l.timeMs} onChange={(t) => setTime(i, t)} />
              <Button
                label={l.timeMs === null ? `Play from before line ${i + 1}` : `Play from line ${i + 1}`}
                size="sm"
                variant="ghost"
                icon={<PlayIcon />}
                iconOnly
                onClick={() => jumpTo(i)}
              />
              <span className="lyrics-sync-cell">
                <button type="button" className="lyrics-sync-text" onClick={() => setCursor(i)} aria-label={`Sync from “${l.text}”${unsure.has(i) ? ', time needs checking' : ''}`}>
                  <LyricText text={l.text} />
                </button>
                {unsure.has(i) ? (
                  <button type="button" className="lyrics-check" onClick={() => accept(i)} aria-label={`Accept the suggested time for line ${i + 1}`} title="The time is right: accept it">
                    <Badge tone="warning">Check</Badge>
                  </button>
                ) : null}
              </span>
              <Button label="Now" size="sm" variant="ghost" disabled={!mine} onClick={() => setTime(i, positionMs)} />
              {removeButton(i)}
            </li>
          ),
        )}
      </ol>
    </div>
  )
}

const sameWords = (a: string[], lines: LyricLine[]) => a.length === lines.length && a.every((t, i) => t === lines[i]!.text.trim())

/**
 * Asks the server to listen to the track and suggest when each line starts. It takes a few
 * minutes, so the request outlives this dialog: opening it again picks up where it is.
 */
function AutoSync({ track, lines, onApply }: { track: Track; lines: LyricLine[]; onApply: (a: Autosync) => void }) {
  const [job, setJob] = useState<Autosync | null | undefined>(undefined) // undefined: not loaded yet
  const [applied, setApplied] = useState<string | null>(null) // requestedAt of the suggestions in use
  const busy = job?.status === 'queued' || job?.status === 'running'

  useEffect(() => {
    const ctrl = new AbortController()
    const load = () =>
      api.autosync(track.id, ctrl.signal).then(
        (j) => setJob(j),
        (e: unknown) => !ctrl.signal.aborted && isApiError(e, 'not_found') && setJob(null),
      )
    void load()
    if (!busy) return () => ctrl.abort()
    const t = window.setInterval(() => void load(), 3000)
    return () => {
      ctrl.abort()
      window.clearInterval(t)
    }
  }, [track.id, busy])

  const start = useAction(async () => {
    setJob(await api.startAutosync(track.id, lines.map((l) => l.text)))
    setApplied(null)
  })

  if (job === undefined) return null
  const startButton = (label: string) => <Button label={label} size="sm" loading={start.pending} onClick={() => void start.run()} />
  const found = job?.suggestions?.filter((s, i) => isSung({ text: job.lines[i] ?? '' }) && s.timeMs !== null).length ?? 0
  const total = job?.lines.filter((l) => isSung({ text: l })).length ?? 0

  return (
    <div className="lyrics-autosync" aria-live="polite">
      {busy ? (
        <div className="row" style={{ alignItems: 'center' }}>
          <Spinner size="sm" label="Listening" />
          <span>
            <strong>Listening to the track…</strong> <span className="muted">This can take a few minutes. You can close this and come back.</span>
          </span>
        </div>
      ) : job?.status === 'done' && sameWords(job.lines, lines) ? (
        applied === job.requestedAt ? (
          <div className="row between" style={{ alignItems: 'center' }}>
            <span>
              Suggested times are in use: {found} of {total} lines found. <span className="muted">Play it through to check them, then save.</span>
            </span>
            {startButton('Sync automatically again')}
          </div>
        ) : (
          <div className="row between" style={{ alignItems: 'center' }}>
            <span>
              <strong>Suggested times are ready:</strong> {found} of {total} lines found.
            </span>
            <Button
              label="Use the suggested times"
              variant="primary"
              size="sm"
              onClick={() => {
                onApply(job)
                setApplied(job.requestedAt)
              }}
            />
          </div>
        )
      ) : (
        <div className="row between" style={{ alignItems: 'center' }}>
          <span className="muted" style={{ fontSize: 14 }}>
            {job?.status === 'failed' ? (
              <span role="alert" style={{ color: 'var(--color-text-error)' }}>
                {job.error}
              </span>
            ) : job?.status === 'done' ? (
              'The words have changed since the last automatic sync.'
            ) : (
              'Or let the server listen to the track and suggest when each line starts. You check the times before saving.'
            )}
          </span>
          {startButton(job?.status === 'failed' ? 'Try again' : 'Sync automatically')}
        </div>
      )}
      <ActionError error={start.error} />
    </div>
  )
}

/** A line's time, typed as m:ss.cc. It applies when the field loses focus or Enter is pressed. */
function TimeInput({ label, value, onChange }: { label: string; value: number | null; onChange: (t: number | null) => void }) {
  const shown = value === null ? '' : formatLyricTime(value)
  const [draft, setDraft] = useState<string | null>(null)
  const [bad, setBad] = useState(false)
  const commit = () => {
    if (draft === null) return
    const t = draft.trim() === '' ? null : parseLyricTime(draft)
    if (draft.trim() !== '' && t === null) return setBad(true)
    setBad(false)
    setDraft(null)
    onChange(t)
  }
  return (
    <input
      className="lyrics-time num"
      aria-label={label}
      aria-invalid={bad || undefined}
      inputMode="decimal"
      placeholder="–:––.––"
      value={draft ?? shown}
      onChange={(e) => setDraft(e.target.value)}
      onBlur={commit}
      onKeyDown={(e) => {
        if (e.key === 'Enter') {
          e.preventDefault()
          commit()
        }
      }}
    />
  )
}


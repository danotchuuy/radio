import { useEffect, useMemo, useRef, useState } from 'react'
import { api, isApiError } from '../../api/client'
import type { LyricLine, Track } from '../../api/types'
import { ActionError, Loading } from '../../app/states'
import { useAction } from '../../app/useQuery'
import { activeLine, formatLyricTime, isLrc, isSynced, parseLyrics, parseLyricTime, retime, toLrc, toPlainText } from '../../lib/lyrics'
import { lyricsChanged } from '../../player/Lyrics'
import { usePlayer, usePlayerState } from '../../player/PlayerContext'
import { Badge, Button, ConfirmDialog, Dialog, Notice, Tabs, TextArea, useToast } from '../../ui'

type Step = 'write' | 'sync'

/** The next line with words at or after `from`, or -1. */
function nextWords(lines: LyricLine[], from: number): number {
  for (let i = Math.max(0, from); i < lines.length; i++) if (lines[i]!.text !== '') return i
  return -1
}

/** The first line whose time is earlier than a timed line before it, or -1. */
function outOfOrder(lines: LyricLine[]): number {
  let last = -1
  for (let i = 0; i < lines.length; i++) {
    const t = lines[i]!.timeMs
    if (lines[i]!.text === '' || t === null) continue
    if (t < last) return i
    last = t
  }
  return -1
}

/**
 * Write or import a track's lyrics, then sync them: play the track and tap as each line starts.
 * Times can be typed or nudged by hand afterwards.
 */
export function LyricsEditor({ track, onClose, onChange }: { track: Track; onClose: () => void; onChange: (t: Track) => void }) {
  const toast = useToast()
  const [lines, setLines] = useState<LyricLine[] | null>(track.hasLyrics ? null : [])
  const [loadError, setLoadError] = useState<unknown>(null)
  const [step, setStep] = useState<Step>('write')
  const [removing, setRemoving] = useState(false)

  useEffect(() => {
    if (!track.hasLyrics) return
    const ctrl = new AbortController()
    api.ownLyrics(track.id, ctrl.signal).then(
      (l) => setLines(l.lines),
      (e: unknown) => {
        if (ctrl.signal.aborted) return
        if (isApiError(e, 'not_found')) setLines([])
        else setLoadError(e)
      },
    )
    return () => ctrl.abort()
  }, [track.id, track.hasLyrics])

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

  const words = lines?.filter((l) => l.text !== '').length ?? 0
  const timed = lines?.filter((l) => l.text !== '' && l.timeMs !== null).length ?? 0
  const badOrder = lines ? outOfOrder(lines) : -1

  return (
    <Dialog open onClose={onClose} title={`Lyrics for “${track.title}”`} width={720}>
      {lines === null ? (
        loadError ? <ActionError error={loadError} /> : <Loading label="Getting the lyrics" />
      ) : (
        <div className="stack">
          <Tabs<Step>
            label="Lyrics steps"
            value={step}
            onChange={setStep}
            tabs={[
              { value: 'write', label: 'Words' },
              { value: 'sync', label: 'Sync to the music' },
            ]}
          />
          {step === 'write' ? <WriteStep lines={lines} setLines={setLines} /> : <SyncStep track={track} lines={lines} setLines={setLines} />}

          <div className="row between" style={{ alignItems: 'center' }}>
            <span className="muted" style={{ fontSize: 14 }} role="status">
              {words === 0 ? 'No lyrics yet.' : `${timed} of ${words} lines have a time.`}{' '}
              {lines.length && isSynced(lines) ? <Badge tone="success">Synced</Badge> : null}
            </span>
          </div>
          {badOrder >= 0 ? (
            <Notice tone="error" title={`Line ${badOrder + 1} starts before the line above it`}>
              Fix its time, or sync again from the line above.
            </Notice>
          ) : null}
          <ActionError error={save.error ?? remove.error} />
          <div className="row between">
            <div>{track.hasLyrics ? <Button label="Remove lyrics" variant="ghost" onClick={() => setRemoving(true)} /> : null}</div>
            <div className="row">
              <Button label="Cancel" onClick={onClose} />
              <Button label="Save lyrics" variant="primary" disabled={words === 0 || badOrder >= 0} loading={save.pending} onClick={() => void save.run()} />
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
  const onFile = async (file: File) => {
    setImportError(null)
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
        description="One line per line, with an empty line between verses. Pasting lyrics in LRC format keeps their times."
      />
      <div className="stack tight">
        <label htmlFor="lyrics-file" style={{ fontSize: 14 }}>
          Or import a lyrics file (.lrc or .txt)
        </label>
        <input
          id="lyrics-file"
          className="file-input"
          type="file"
          accept=".lrc,.txt,text/plain"
          onChange={(e) => {
            const f = e.target.files?.[0]
            if (f) void onFile(f)
            e.target.value = ''
          }}
        />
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

function SyncStep({ track, lines, setLines }: { track: Track; lines: LyricLine[]; setLines: (l: LyricLine[]) => void }) {
  const player = usePlayer()
  const mine = usePlayerState((s) => s.current?.id === track.id)
  const positionMs = usePlayerState((s) => (s.current?.id === track.id ? s.positionMs : 0))
  const status = usePlayerState((s) => (s.current?.id === track.id ? s.status : 'idle'))
  const [cursor, setCursor] = useState(() => {
    const firstUntimed = lines.findIndex((l) => l.text !== '' && l.timeMs === null)
    return firstUntimed >= 0 ? firstUntimed : nextWords(lines, 0)
  })
  const listRef = useRef<HTMLOListElement | null>(null)
  const playing = mine && (status === 'playing' || status === 'loading')
  const active = mine ? activeLine(lines, positionMs) : -1

  // Keep the line to tap in view.
  useEffect(() => {
    listRef.current?.querySelector(`[data-line="${cursor}"]`)?.scrollIntoView({ block: 'nearest' })
  }, [cursor])

  const words = useMemo(() => lines.filter((l) => l.text !== '').length, [lines])
  if (track.status !== 'live') {
    return <Notice tone="info" title="Syncing opens once the track is live">Upload the audio and wait for it to finish converting. You can write the words now.</Notice>
  }
  if (words === 0) return <Notice tone="info" title="Write the words first">Syncing sets when each line starts.</Notice>

  const setTime = (i: number, t: number | null) => setLines(lines.map((l, j) => (j === i ? { ...l, timeMs: t } : l)))
  const stamp = () => {
    if (cursor < 0 || !mine) return
    setTime(cursor, positionMs)
    setCursor(nextWords(lines, cursor + 1))
  }
  const undo = () => {
    // Back to the line before the cursor, clearing its time.
    let i = (cursor < 0 ? lines.length : cursor) - 1
    while (i >= 0 && lines[i]!.text === '') i--
    if (i < 0) return
    setTime(i, null)
    setCursor(i)
  }
  const playPause = () => {
    if (!mine) void player.playQueue([track], 0)
    else player.toggle()
  }

  return (
    <div className="stack">
      <p className="muted" style={{ margin: 0, fontSize: 14 }}>
        Press Play, then press <strong>Next line</strong> (or Space or Enter while it is focused) as each line starts. Choose a line to sync again from
        there. You can also type a time, like 1:05.25.
      </p>
      <div className="row" style={{ alignItems: 'center' }}>
        <Button label={playing ? 'Pause' : mine ? 'Play' : 'Play the track'} onClick={playPause} />
        <Button label="Back 5 seconds" size="sm" variant="ghost" disabled={!mine} onClick={() => player.seekBy(-5000)} />
        <span className="num" aria-label="Position" style={{ minWidth: 72 }}>{formatLyricTime(positionMs)}</span>
        <Button label={cursor < 0 ? 'All lines synced' : 'Next line'} variant="primary" disabled={!mine || cursor < 0} onClick={stamp} />
        <Button label="Undo" size="sm" variant="ghost" disabled={cursor === nextWords(lines, 0)} onClick={undo} />
        <Button label="Clear all times" size="sm" variant="ghost" onClick={() => { setLines(lines.map((l) => ({ ...l, timeMs: null }))); setCursor(nextWords(lines, 0)) }} />
      </div>
      <ol ref={listRef} className="lyrics-sync">
        {lines.map((l, i) =>
          l.text === '' ? (
            <li key={i} className="lyrics-gap" aria-hidden="true" />
          ) : (
            <li key={i} data-line={i} className={[i === cursor ? 'is-next' : '', i === active ? 'is-active' : ''].join(' ')} aria-current={i === active ? 'true' : undefined}>
              <TimeInput label={`Time of line ${i + 1}`} value={l.timeMs} onChange={(t) => setTime(i, t)} />
              <button type="button" className="lyrics-sync-text" onClick={() => setCursor(i)} aria-label={`Sync from “${l.text}”`}>
                {l.text}
              </button>
              <Button label="Now" size="sm" variant="ghost" disabled={!mine} onClick={() => setTime(i, positionMs)} />
            </li>
          ),
        )}
      </ol>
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


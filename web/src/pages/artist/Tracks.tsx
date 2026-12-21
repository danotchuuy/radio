import { useState, type FormEvent } from 'react'
import { api } from '../../api/client'
import type { Credit, Track } from '../../api/types'
import { ActionError } from '../../app/states'
import { useAction } from '../../app/useQuery'
import { formatDuration } from '../../lib/format'
import { Button, ConfirmDialog, Dialog, EmptyState, Notice, Progress, TextArea, TextField, useToast } from '../../ui'
import { AUDIO_ACCEPT, contentTypeOf, TrackStatusBadge, useTrackPolling, useUpload } from './common'

const parseCredits = (text: string): Credit[] =>
  text
    .split('\n')
    .map((line) => line.split(':'))
    .filter((p) => p.length >= 2 && p[0]!.trim() && p.slice(1).join(':').trim())
    .map((p) => ({ role: p[0]!.trim(), name: p.slice(1).join(':').trim() }))

const creditsText = (credits: Credit[]) => credits.map((c) => `${c.role}: ${c.name}`).join('\n')

function TrackDialog(props: { open: boolean; onClose: () => void; track?: Track; releaseId?: string; nextPosition: number; onSaved: (t: Track) => void }) {
  const { track } = props
  const [title, setTitle] = useState(track?.title ?? '')
  const [credits, setCredits] = useState(creditsText(track?.credits ?? []))
  const [missing, setMissing] = useState(false)
  const save = useAction(async () => {
    const body = { title: title.trim(), credits: parseCredits(credits) }
    const saved = track ? await api.updateTrack(track.id, body) : await api.createTrack({ ...body, releaseId: props.releaseId, position: props.nextPosition })
    props.onSaved(saved)
    props.onClose()
  })
  return (
    <Dialog open={props.open} onClose={props.onClose} title={track ? 'Edit track' : 'Add a track'} subtitle={track ? undefined : 'Enter the details first, then choose the audio file.'}>
      <form
        className="stack"
        noValidate
        onSubmit={(e: FormEvent) => {
          e.preventDefault()
          if (!title.trim()) return setMissing(true)
          void save.run()
        }}
      >
        <TextField label="Title" value={title} onChange={setTitle} required autoFocus error={missing && !title.trim() ? 'Enter a title.' : null} />
        <TextArea label="Credits" value={credits} onChange={setCredits} rows={3} optional description="One per line as role: name. For example “Written by: A. Writer”." placeholder="Written by: " />
        <ActionError error={save.error} />
        <div className="row end">
          <Button label="Cancel" onClick={props.onClose} />
          <Button label={track ? 'Save' : 'Add track'} variant="primary" type="submit" loading={save.pending} />
        </div>
      </form>
    </Dialog>
  )
}

function TrackRow({ track, onChange, onRemoved }: { track: Track; onChange: (t: Track) => void; onRemoved: (id: string) => void }) {
  const toast = useToast()
  const [editing, setEditing] = useState(false)
  const [deleting, setDeleting] = useState(false)
  useTrackPolling(track, (t) => {
    onChange(t)
    toast(t.status === 'live' ? `“${t.title}” is live` : `“${t.title}” could not be converted`, { tone: t.status === 'live' ? 'info' : 'error' })
  })
  const up = useUpload(
    (file) => api.trackUpload(track.id, { contentType: contentTypeOf(file, 'application/octet-stream'), sizeBytes: file.size }),
    async () => onChange(await api.trackUploadComplete(track.id)),
  )
  const remove = useAction(async () => {
    setDeleting(false)
    // Deleting a live track is a "fresh" route; the API client handles the confirmation.
    await api.deleteTrack(track.id)
    onRemoved(track.id)
    toast('Track withdrawn')
  })
  const busy = up.state.phase === 'uploading' || up.state.phase === 'finishing'
  const canUpload = track.status === 'pending_upload' || track.status === 'failed'
  const inputId = `audio-${track.id}`

  return (
    <li className="item-card">
      <div className="row between">
        <div className="row">
          <span className="muted num">{track.position}</span>
          <strong>{track.title}</strong>
          <TrackStatusBadge status={track.status} />
          {track.status === 'live' ? <span className="muted num">{formatDuration(track.durationMs)}</span> : null}
        </div>
        <div className="row">
          <Button label={`Edit ${track.title}`} size="sm" onClick={() => setEditing(true)} />
          <Button label={`Delete ${track.title}`} size="sm" variant="ghost" loading={remove.pending} onClick={() => setDeleting(true)} />
        </div>
      </div>
      {track.credits.length ? <span className="muted" style={{ fontSize: 14 }}>{track.credits.map((c) => `${c.role}: ${c.name}`).join(' · ')}</span> : null}

      {track.status === 'processing' ? (
        <div role="status" className="stack tight">
          <Progress label="Converting for streaming" />
          <span className="muted" style={{ fontSize: 14 }}>This usually takes a minute or two. You can leave this page.</span>
        </div>
      ) : null}
      {track.status === 'failed' && up.state.phase === 'idle' ? <Notice tone="error" title="This file could not be converted">Check that it is a normal audio file (WAV, FLAC, AIFF or a high-quality MP3) and upload it again.</Notice> : null}
      {track.status === 'taken_down' ? <Notice tone="warning" title="This track was taken down after a copyright notice" action={<Button label="See takedowns" size="sm" href="/artist/takedowns" />} /> : null}

      {canUpload ? (
        <div className="stack tight">
          {busy ? null : (
            <>
              <label htmlFor={inputId}>{track.status === 'failed' ? 'Choose a replacement audio file' : 'Choose the audio file'} for “{track.title}”</label>
              <input id={inputId} className="file-input" type="file" accept={AUDIO_ACCEPT} onChange={(e) => { const f = e.target.files?.[0]; if (f) void up.start(f); e.target.value = '' }} />
              <span className="muted" style={{ fontSize: 14 }}>Upload the best quality you have: WAV, FLAC or AIFF. The file goes straight to storage.</span>
            </>
          )}
          {up.state.phase === 'uploading' ? (
            <div className="row" style={{ flexWrap: 'nowrap' }}>
              <div style={{ flex: 1 }}><Progress label={`Uploading “${track.title}”`} value={up.state.fraction} /></div>
              <Button label="Cancel upload" size="sm" onClick={up.cancel} />
            </div>
          ) : null}
          {up.state.phase === 'finishing' ? <Progress label="Finishing upload" /> : null}
          {up.state.phase === 'error' ? <div role="alert"><Notice tone="error" title="The upload did not finish" onDismiss={up.reset}>{up.state.message}</Notice></div> : null}
        </div>
      ) : null}
      <ActionError error={remove.error} />

      {editing ? <TrackDialog open onClose={() => setEditing(false)} track={track} nextPosition={track.position} onSaved={onChange} /> : null}
      <ConfirmDialog
        open={deleting}
        onClose={() => setDeleting(false)}
        title={`Delete “${track.title}”?`}
        description={
          track.status === 'live'
            ? 'This withdraws the track from the site permanently. Members can no longer play it, and it cannot be brought back: you would have to upload it again as a new track. Earnings already recorded are kept. We email you a link to confirm.'
            : 'This withdraws the track permanently. It cannot be undone.'
        }
        confirmLabel="Delete track"
        destructive
        onConfirm={() => void remove.run()}
      />
    </li>
  )
}

/** A list of the artist's own tracks with add, edit, upload and delete. */
export function TrackManager({ tracks, releaseId, onTracks }: { tracks: Track[]; releaseId?: string; onTracks: (update: (prev: Track[]) => Track[]) => void }) {
  const [adding, setAdding] = useState(false)
  const sorted = [...tracks].sort((a, b) => a.position - b.position)
  const nextPosition = sorted.reduce((m, t) => Math.max(m, t.position), 0) + 1
  return (
    <div className="stack">
      {sorted.length ? (
        <ol className="list-plain">
          {sorted.map((t) => (
            <TrackRow key={t.id} track={t} onChange={(n) => onTracks((prev) => prev.map((x) => (x.id === n.id ? n : x)))} onRemoved={(id) => onTracks((prev) => prev.filter((x) => x.id !== id))} />
          ))}
        </ol>
      ) : (
        <EmptyState compact title="No tracks yet" description="Add a track, then upload its audio. It goes live when conversion finishes." />
      )}
      <div className="row">
        <Button label="Add a track" variant={sorted.length ? 'secondary' : 'primary'} onClick={() => setAdding(true)} />
      </div>
      {adding ? <TrackDialog open onClose={() => setAdding(false)} releaseId={releaseId} nextPosition={nextPosition} onSaved={(t) => onTracks((prev) => [...prev, t])} /> : null}
    </div>
  )
}

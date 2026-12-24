import { useEffect, useRef, useState, type FormEvent } from 'react'
import { useNavigate } from 'react-router'
import { api } from '../../api/client'
import type { Credit, Track } from '../../api/types'
import { ActionError, errorMessage, ErrorView, Loading } from '../../app/states'
import { useAction, useQuery } from '../../app/useQuery'
import { readFileDetails, type FileDetails } from '../../lib/audioTags'
import { isSung, isSynced, parseTagLyrics } from '../../lib/lyrics'
import { formatDuration } from '../../lib/format'
import { readAudioDuration } from '../../lib/audioDuration'
import { checkAudioFile, formatBytes, minutesText } from '../../lib/limits'
import { cleanISRC, formatISRC, isBlank, ISRC_PROBLEM } from '../../lib/identifiers'
import { Button, Checkbox, ConfirmDialog, Dialog, EmptyState, Notice, Progress, Select, TextArea, TextField, useToast } from '../../ui'
import { putFile } from '../../api/upload'
import { CloseIcon } from '../../app/icons'
import { AUDIO_ACCEPT, contentTypeOf, IMAGE_ACCEPT, TrackStatusBadge, useTrackPolling, useUpload } from './common'
import { LyricsEditor } from './LyricsEditor'
import { PictureEditor, type PreviewSpec } from './PictureEditor'
import { useUploadLimits } from './limits'

const parseCredits = (text: string): Credit[] =>
  text
    .split('\n')
    .map((line) => line.split(':'))
    .filter((p) => p.length >= 2 && p[0]!.trim() && p.slice(1).join(':').trim())
    .map((p) => ({ role: p[0]!.trim(), name: p.slice(1).join(':').trim() }))

const creditsText = (credits: Credit[]) => credits.map((c) => `${c.role}: ${c.name}`).join('\n')

/** What to do with cover art found in an added file. */
type CoverUse = 'none' | 'track' | 'release'

/**
 * The choices for a found cover, first the default. Outside a release it becomes the track's own
 * artwork. In a release it fills the release's artwork when there is none; existing release artwork
 * is kept unless the artist chooses otherwise.
 */
function coverChoices(artwork: ReleaseArtwork | undefined): { value: CoverUse; label: string }[] {
  if (!artwork) return [{ value: 'track', label: 'Use it as the track’s artwork' }, { value: 'none', label: 'Don’t use it' }]
  if (!artwork.has)
    return [
      { value: 'release', label: 'Use it as the release artwork' },
      { value: 'track', label: 'Use it for this track only' },
      { value: 'none', label: 'Don’t use it' },
    ]
  return [
    { value: 'none', label: 'Keep the release artwork' },
    { value: 'track', label: 'Use it for this track only' },
    { value: 'release', label: 'Replace the release artwork' },
  ]
}

/**
 * Adds or edits a track. When adding, the artist can start from the audio file: its tags
 * pre-fill the form, and the file is uploaded as soon as the track is created.
 */
function TrackDialog(props: {
  open: boolean
  onClose: () => void
  track?: Track
  releaseId?: string
  nextPosition: number
  /** Positions already taken in the release, so a tagged track number is used only when free. */
  usedPositions?: number[]
  /** The release's artwork, so cover art embedded in the file can be offered for it too. */
  artwork?: ReleaseArtwork
  onSaved: (t: Track, file?: File) => void
}) {
  const toast = useToast()
  const { track } = props
  const [title, setTitle] = useState(track?.title ?? '')
  const [credits, setCredits] = useState(creditsText(track?.credits ?? []))
  const [isrc, setIsrc] = useState(formatISRC(track?.isrc ?? ''))
  const [tried, setTried] = useState(false)
  const [file, setFile] = useState<File | null>(null)
  const [reading, setReading] = useState(false)
  const [filled, setFilled] = useState<string | null>(null)
  const [taggedNumber, setTaggedNumber] = useState<number | null>(null)
  const [cover, setCover] = useState<Blob | null>(null)
  const [coverUse, setCoverUse] = useState<CoverUse>('none')
  // Lyrics found in the file's tags. The server reads them too, once the file is converted, and
  // keeps them for the artist to confirm: they are not published from here.
  const [fileLyrics, setFileLyrics] = useState<string | null>(null)
  const lyricLines = fileLyrics ? parseTagLyrics(fileLyrics) : []
  const [refused, setRefused] = useState<string | null>(null)
  const limits = useUploadLimits()?.data
  const latest = useRef(0)
  // A preview address for the embedded cover, released when it changes or the dialog closes.
  const [coverUrl, setCoverUrl] = useState<string | null>(null)
  useEffect(() => {
    if (!cover) return setCoverUrl(null)
    const url = URL.createObjectURL(cover)
    setCoverUrl(url)
    return () => URL.revokeObjectURL(url)
  }, [cover])

  const choose = async (f: File) => {
    const turn = ++latest.current
    setFile(null)
    setRefused(null)
    setReading(true)
    setFilled(null)
    // Refuse a file over the artist's limits here, before the track is created for it.
    const problem = limits ? await checkAudioFile(f, limits, readAudioDuration) : null
    if (turn !== latest.current) return
    if (problem) {
      setReading(false)
      setCover(null)
      setCoverUse('none')
      setFileLyrics(null)
      return setRefused(problem)
    }
    setFile(f)
    const d = await readFileDetails(f)
    if (turn !== latest.current) return // a newer file was chosen meanwhile
    setReading(false)
    setTitle(d.title)
    setCredits(creditsText(d.credits))
    setIsrc(d.isrc ? formatISRC(d.isrc) : '')
    setTaggedNumber(d.trackNumber)
    setCover(d.cover)
    setCoverUse(d.cover ? coverChoices(props.artwork)[0]!.value : 'none')
    setFileLyrics(d.lyrics)
    setFilled(d.fromTags ? 'Filled in from the file’s tags. Check the details before adding.' : 'This file has no title tag, so the title comes from its name.')
  }

  // Checked here the way the server does; the server still has the last word, and alone knows about duplicates.
  const isrcCheck = isBlank(isrc) ? null : cleanISRC(isrc)
  const isrcError = tried && isrcCheck && !isrcCheck.ok ? ISRC_PROBLEM : null
  const save = useAction(async () => {
    const body = { title: title.trim(), credits: parseCredits(credits) }
    const newIsrc = isrcCheck?.ok ? isrcCheck.value : null
    if (track) {
      // Sent only when it changed, so other edits never trip over it.
      props.onSaved(await api.updateTrack(track.id, newIsrc === (track.isrc ?? null) ? body : { ...body, isrc: newIsrc }))
    } else {
      const free = taggedNumber !== null && props.releaseId !== undefined && !(props.usedPositions ?? []).includes(taggedNumber)
      let saved = await api.createTrack({ ...body, releaseId: props.releaseId, position: free ? taggedNumber : props.nextPosition })
      if (newIsrc) {
        // Creating a track takes no ISRC, so it is set straight after. The track is created either way.
        try {
          saved = await api.updateTrack(saved.id, { isrc: newIsrc })
        } catch (e) {
          toast(`“${saved.title}” was added without its ISRC. ${errorMessage(e)}`, { tone: 'error' })
        }
      }
      if (cover && coverUse !== 'none') {
        // The track is already created: a problem with the picture must not lose it.
        try {
          if (coverUse === 'release' && props.artwork && props.releaseId) {
            const link = await api.artworkUpload(props.releaseId, { contentType: cover.type, sizeBytes: cover.size })
            await putFile(link, cover).done
            props.artwork.onChanged((await api.artworkComplete(props.releaseId, link.key)).artworkUrl)
          } else {
            const link = await api.trackArtworkUpload(saved.id, { contentType: cover.type, sizeBytes: cover.size })
            await putFile(link, cover).done
            saved = await api.trackArtworkComplete(saved.id, link.key)
          }
          toast('Artwork set from the file')
        } catch {
          toast('The cover in the file could not be used. You can add artwork yourself below.', { tone: 'error' })
        }
      }
      props.onSaved(saved, file ?? undefined)
    }
    props.onClose()
  })
  return (
    <Dialog open={props.open} onClose={props.onClose} title={track ? 'Edit track' : 'Add a track'} subtitle={track ? undefined : 'Start from the audio file, or enter the details and add the file later.'}>
      <form
        className="stack"
        noValidate
        onSubmit={(e: FormEvent) => {
          e.preventDefault()
          setTried(true)
          if (!title.trim() || (isrcCheck && !isrcCheck.ok)) return
          void save.run()
        }}
      >
        {track ? null : (
          <div className="stack tight">
            <label htmlFor="new-track-file">Audio file</label>
            <input id="new-track-file" className="file-input" type="file" accept={AUDIO_ACCEPT} onChange={(e) => { const f = e.target.files?.[0]; if (f) void choose(f) }} />
            <span className="muted" style={{ fontSize: 14 }} role="status">
              {reading ? 'Reading the file’s details…' : (filled ?? `Optional. Upload the best quality you have: WAV, FLAC or AIFF${limits ? `, up to ${formatBytes(limits.maxFileBytes)} and ${minutesText(limits.maxMinutes)}` : ''}. Its title and credits are filled in for you.`)}
            </span>
            {refused ? <div role="alert"><Notice tone="error" title="This file can’t be uploaded">{refused}</Notice></div> : null}
            {cover && coverUrl ? (
              <div className="row" style={{ alignItems: 'center', gap: 12, flexWrap: 'nowrap' }}>
                <img src={coverUrl} alt="Cover art found in the file" width={56} height={56} style={{ borderRadius: 6, objectFit: 'cover' }} />
                {props.artwork ? (
                  <Select<CoverUse> label="Use the cover from the file" value={coverUse} onChange={setCoverUse} options={coverChoices(props.artwork)} />
                ) : (
                  <Checkbox label="Use this cover as the track’s artwork" checked={coverUse === 'track'} onChange={(on) => setCoverUse(on ? 'track' : 'none')} />
                )}
              </div>
            ) : null}
            {lyricLines.some(isSung) ? (
              <span className="muted" style={{ fontSize: 14 }}>
                This file has lyrics in its tags ({lyricLines.filter(isSung).length} lines{isSynced(lyricLines) ? ', already synced' : ''}). Once it is converted they wait under “Lyrics to confirm” on Your music, so you can check them before listeners see them.
              </span>
            ) : null}
          </div>
        )}
        <TextField label="Title" value={title} onChange={setTitle} required autoFocus={!!track} error={tried && !title.trim() ? 'Enter a title.' : null} />
        <TextArea label="Credits" value={credits} onChange={setCredits} rows={3} optional description="One per line as role: name. For example “Written by: A. Writer”." placeholder="Written by: " />
        <TextField label="ISRC" value={isrc} onChange={setIsrc} optional placeholder="CC-XXX-YY-NNNNN" description="The recording’s code, from your distributor or national ISRC agency." error={isrcError} />
        <ActionError error={save.error} />
        <div className="row end">
          <Button label="Cancel" onClick={props.onClose} />
          <Button label={track ? 'Save' : file ? 'Add and upload' : 'Add track'} variant="primary" type="submit" loading={save.pending} disabled={reading} />
        </div>
      </form>
    </Dialog>
  )
}

/** Track artwork shows wherever the track does: on its own, in lists and in the player. */
const TRACK_ART_PREVIEWS: PreviewSpec[] = [
  { size: 160, round: false, label: 'Track' },
  { size: 80, round: false, label: 'Lists' },
  { size: 40, round: false, label: 'Player' },
]

/** A track's own artwork: chosen, cropped and uploaded here, or removed to show the release's again. */
function TrackArtwork({ track, onChange }: { track: Track; onChange: (t: Track) => void }) {
  const toast = useToast()
  const [editing, setEditing] = useState<File | null>(null)
  const up = useUpload(
    (file) => api.trackArtworkUpload(track.id, { contentType: contentTypeOf(file, 'image/jpeg'), sizeBytes: file.size }),
    async (link) => {
      onChange(await api.trackArtworkComplete(track.id, link.key))
      toast(`Artwork saved for “${track.title}”`)
    },
  )
  const remove = useAction(async () => {
    onChange(await api.removeTrackArtwork(track.id))
    toast(track.releaseId ? `“${track.title}” uses the release artwork again` : `Artwork removed from “${track.title}”`)
  })
  const busy = up.state.phase === 'uploading' || up.state.phase === 'finishing'
  const inputId = `track-art-${track.id}`
  const own = !!track.ownArtwork
  return (
    <div className="row" style={{ alignItems: 'center', gap: 12 }}>
      {track.artworkUrl ? (
        <img src={track.artworkUrl} alt={own ? `Artwork for ${track.title}` : `Release artwork shown for ${track.title}`} width={40} height={40} style={{ borderRadius: 4, objectFit: 'cover' }} />
      ) : (
        <div className="art-fallback" style={{ width: 40, height: 40, borderRadius: 4 }} aria-hidden="true" />
      )}
      <div className="stack tight" style={{ flex: '1 1 220px' }}>
        <label htmlFor={inputId} style={{ fontSize: 14 }}>
          {own ? 'Change the artwork' : 'Add artwork'} for “{track.title}” <span className="muted">· {own ? 'its own' : track.releaseId ? 'now uses the release artwork' : 'none yet'}</span>
        </label>
        <input
          id={inputId}
          className="file-input"
          type="file"
          accept={IMAGE_ACCEPT}
          disabled={busy}
          onChange={(e) => {
            const f = e.target.files?.[0]
            if (f) setEditing(f)
            e.target.value = ''
          }}
        />
      </div>
      {own ? <Button label={track.releaseId ? 'Use release artwork' : 'Remove artwork'} size="sm" variant="ghost" loading={remove.pending} onClick={() => void remove.run()} /> : null}
      {up.state.phase === 'uploading' ? <div style={{ flex: '1 1 160px' }}><Progress label="Uploading artwork" value={up.state.fraction} /></div> : null}
      {up.state.phase === 'error' ? <div role="alert"><Notice tone="error" title={up.state.message} onDismiss={up.reset} /></div> : null}
      <ActionError error={remove.error} />
      {editing ? (
        <Dialog open onClose={() => setEditing(null)} title={`Artwork for “${track.title}”`} width={640}>
          <PictureEditor
            file={editing}
            previews={TRACK_ART_PREVIEWS}
            outputMax={3000}
            softBelow={1400}
            baseName="track-artwork"
            onCancel={() => setEditing(null)}
            onSave={(cropped) => {
              setEditing(null)
              void up.start(cropped)
            }}
          />
        </Dialog>
      ) : null}
    </div>
  )
}

/** Makes a one-track release of a track in no release, then opens it. */
function SingleDialog({ track, onClose }: { track: Track; onClose: () => void }) {
  const navigate = useNavigate()
  const [title, setTitle] = useState(track.title)
  const [date, setDate] = useState('')
  const [tried, setTried] = useState(false)
  const validDate = date === '' || (/^\d{4}-\d{2}-\d{2}$/.test(date) && !Number.isNaN(Date.parse(date)))
  const make = useAction(async () => {
    const r = await api.releaseAsSingle(track.id, { title: title.trim(), releaseDate: date || undefined })
    navigate(`/artist/releases/${r.id}`)
  })
  return (
    <Dialog open onClose={onClose} title={`Release “${track.title}” as a single`} subtitle="This makes a new single with just this track. You can change everything on the release’s page next.">
      <form
        className="stack"
        noValidate
        onSubmit={(e: FormEvent) => {
          e.preventDefault()
          setTried(true)
          if (title.trim() && validDate) void make.run()
        }}
      >
        <TextField label="Release title" value={title} onChange={setTitle} required error={tried && !title.trim() ? 'Enter a title.' : null} autoFocus />
        <TextField label="Release date" value={date} onChange={setDate} optional placeholder="YYYY-MM-DD" description="Year, month and day, like 2026-03-14." error={tried && !validDate ? 'Use the form YYYY-MM-DD.' : null} />
        <span className="muted" style={{ fontSize: 14 }}>
          {track.ownArtwork ? 'The track’s artwork becomes the release artwork.' : 'The track has no artwork of its own. You can add release artwork on the next page.'}
        </span>
        <ActionError error={make.error} />
        <div className="row end">
          <Button label="Cancel" onClick={onClose} />
          <Button label="Create single" variant="primary" type="submit" loading={make.pending} />
        </div>
      </form>
    </Dialog>
  )
}

function TrackRow({ track, onChange, onRemoved, initialFile }: { track: Track; onChange: (t: Track) => void; onRemoved: (id: string) => void; initialFile?: File }) {
  const toast = useToast()
  const [editing, setEditing] = useState(false)
  const [deleting, setDeleting] = useState(false)
  const [lyricsOpen, setLyricsOpen] = useState(false)
  const [single, setSingle] = useState(false)
  useTrackPolling(track, (t) => {
    onChange(t)
    if (t.status === 'held') toast(`“${t.title}” is held for review`, { tone: 'info' })
    else toast(t.status === 'live' ? `“${t.title}” is live` : `“${t.title}” could not be converted`, { tone: t.status === 'live' ? 'info' : 'error' })
  })
  const limitsQuery = useUploadLimits()
  const limits = limitsQuery?.data
  const up = useUpload(
    (file) => api.trackUpload(track.id, { contentType: contentTypeOf(file, 'application/octet-stream'), sizeBytes: file.size }),
    async () => {
      onChange(await api.trackUploadComplete(track.id))
      limitsQuery?.reload()
    },
    // Without the limits (still loading or failed) the server decides alone.
    limits ? (file) => checkAudioFile(file, limits, readAudioDuration) : undefined,
  )
  const remove = useAction(async () => {
    setDeleting(false)
    // Deleting a live track is a "fresh" route; the API client handles the confirmation.
    await api.deleteTrack(track.id)
    limitsQuery?.reload()
    onRemoved(track.id)
    toast('Track withdrawn')
  })
  // A file chosen while adding the track starts uploading as soon as the row appears.
  const started = useRef(false)
  useEffect(() => {
    if (initialFile && !started.current) {
      started.current = true
      void up.start(initialFile)
    }
  })
  const busy = up.state.phase === 'checking' || up.state.phase === 'uploading' || up.state.phase === 'finishing'
  const canUpload = track.status === 'pending_upload' || track.status === 'failed'
  const inputId = `audio-${track.id}`

  return (
    <li className="item-card">
      <div className="row between">
        <div className="row">
          <span className="muted num">{track.position}</span>
          <strong>{track.title}</strong>
          <TrackStatusBadge status={track.status} />
          {track.status === 'live' || track.status === 'held' ? <span className="muted num">{formatDuration(track.durationMs)}</span> : null}
        </div>
        <div className="row">
          <Button label={`Edit ${track.title}`} size="sm" onClick={() => setEditing(true)} />
          <Button label={`${track.hasLyrics ? 'Edit lyrics' : 'Add lyrics'} for ${track.title}`} size="sm" onClick={() => setLyricsOpen(true)} />
          {!track.releaseId && track.status !== 'taken_down' && track.status !== 'held' ? <Button label={`Release ${track.title} as a single`} size="sm" onClick={() => setSingle(true)} /> : null}
          <Button label={`Delete ${track.title}`} size="sm" variant="ghost" loading={remove.pending} onClick={() => setDeleting(true)} />
        </div>
      </div>
      {track.credits.length || track.isrc ? (
        <span className="muted" style={{ fontSize: 14 }}>
          {track.credits.map((c) => `${c.role}: ${c.name}`).join(' · ')}
          {track.credits.length && track.isrc ? ' · ' : null}
          {track.isrc ? <span style={{ whiteSpace: 'nowrap' }}>ISRC {formatISRC(track.isrc)}</span> : null}
        </span>
      ) : null}
      {track.status !== 'taken_down' ? <TrackArtwork track={track} onChange={onChange} /> : null}

      {track.status === 'processing' ? (
        <div role="status" className="stack tight">
          <Progress label="Converting for streaming" />
          <span className="muted" style={{ fontSize: 14 }}>This usually takes a minute or two. You can leave this page.</span>
        </div>
      ) : null}
      {track.status === 'failed' && up.state.phase === 'idle' ? (
        <Notice tone="error" title="This file could not be converted">
          Check that it is a normal audio file (WAV, FLAC, AIFF or a high-quality MP3) and no longer than your length limit{limits ? ` of ${minutesText(limits.maxMinutes)}` : ''}, then upload it again.
        </Notice>
      ) : null}
      {track.status === 'taken_down' ? <Notice tone="warning" title="This track was taken down after a copyright notice" action={<Button label="See takedowns" size="sm" href="/artist/takedowns" />} /> : null}
      {track.status === 'held' ? <HeldNotice /> : null}

      {canUpload ? (
        <div className="stack tight">
          {busy ? null : (
            <>
              <label htmlFor={inputId}>{track.status === 'failed' ? 'Choose a replacement audio file' : 'Choose the audio file'} for “{track.title}”</label>
              <input id={inputId} className="file-input" type="file" accept={AUDIO_ACCEPT} onChange={(e) => { const f = e.target.files?.[0]; if (f) void up.start(f); e.target.value = '' }} />
              <span className="muted" style={{ fontSize: 14 }}>
                Upload the best quality you have: WAV, FLAC or AIFF{limits ? `, up to ${formatBytes(limits.maxFileBytes)} and ${minutesText(limits.maxMinutes)}` : ''}. The file goes straight to storage.
              </span>
            </>
          )}
          {up.state.phase === 'uploading' ? (
            <div className="row" style={{ flexWrap: 'nowrap' }}>
              <div style={{ flex: 1 }}><Progress label={`Uploading “${track.title}”`} value={up.state.fraction} /></div>
              <Button label="Cancel upload" size="sm" onClick={up.cancel} />
            </div>
          ) : null}
          {up.state.phase === 'checking' ? <Progress label="Checking the file" /> : null}
          {up.state.phase === 'finishing' ? <Progress label="Finishing upload" /> : null}
          {up.state.phase === 'error' ? (
            <div role="alert">
              <Notice tone="error" title={up.state.refused ? 'This file can’t be uploaded' : 'The upload did not finish'} onDismiss={up.reset}>{up.state.message}</Notice>
            </div>
          ) : null}
        </div>
      ) : null}
      <ActionError error={remove.error} />

      {single ? <SingleDialog track={track} onClose={() => setSingle(false)} /> : null}
      {lyricsOpen ? <LyricsEditor track={track} onClose={() => setLyricsOpen(false)} onChange={onChange} /> : null}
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

/** Why a held track is not public yet. */
function HeldNotice() {
  return (
    <Notice tone="warning" title="An admin will check this upload">
      This upload sounds like another track on the site, so an admin will listen to both before it goes out. Until then it isn’t public and can’t be played. You don’t need to do anything.
    </Notice>
  )
}

/** What the track dialog needs to know about a release's artwork. */
export type ReleaseArtwork = { has: boolean; onChanged: (artworkUrl: string) => void }

/** Lets the artist move tracks that are in no release into this one. */
function ExistingTracksDialog(props: { open: boolean; onClose: () => void; releaseId: string; nextPosition: number; onAdded: (tracks: Track[]) => void }) {
  // Every own track; the ones in no release are the candidates.
  const q = useQuery('my-tracks-unreleased', async (signal) => {
    const all: Track[] = []
    let cursor: string | undefined
    do {
      const page = await api.myTracks({ limit: 100, cursor }, signal)
      all.push(...page.items)
      cursor = page.next || undefined
    } while (cursor && all.length < 1000)
    return all.filter((t) => t.releaseId === null)
  })
  const [picked, setPicked] = useState<string[]>([])
  const add = useAction(async () => {
    const chosen = (q.data ?? []).filter((t) => picked.includes(t.id))
    const moved: Track[] = []
    try {
      for (const [i, t] of chosen.entries()) moved.push(await api.updateTrack(t.id, { releaseId: props.releaseId, position: props.nextPosition + i }))
    } finally {
      // Keep what was moved even if a later one failed.
      if (moved.length) props.onAdded(moved)
    }
    props.onClose()
  })
  const toggle = (id: string, on: boolean) => setPicked((p) => (on ? [...p, id] : p.filter((x) => x !== id)))
  return (
    <Dialog open={props.open} onClose={props.onClose} title="Add existing tracks" subtitle="Tracks you have uploaded that are not in a release yet.">
      {q.data === undefined ? (
        q.error ? <ErrorView error={q.error} retry={q.reload} /> : <Loading />
      ) : q.data.length === 0 ? (
        <div className="stack">
          <EmptyState compact title="No tracks to add" description="Every track you have uploaded is already in a release." />
          <div className="row end"><Button label="Close" onClick={props.onClose} /></div>
        </div>
      ) : (
        <form className="stack" onSubmit={(e: FormEvent) => { e.preventDefault(); if (picked.length) void add.run() }}>
          <ul className="list-plain">
            {q.data.map((t) => (
              <li key={t.id} className="row between">
                <Checkbox label={t.title} checked={picked.includes(t.id)} onChange={(on) => toggle(t.id, on)} description={t.status === 'live' ? formatDuration(t.durationMs) : undefined} />
                <TrackStatusBadge status={t.status} />
              </li>
            ))}
          </ul>
          <ActionError error={add.error} />
          <div className="row end">
            <Button label="Cancel" onClick={props.onClose} />
            <Button label={picked.length > 1 ? `Add ${picked.length} tracks` : 'Add track'} variant="primary" type="submit" loading={add.pending} disabled={picked.length === 0} />
          </div>
        </form>
      )}
    </Dialog>
  )
}

/** A file chosen in the bulk upload dialog, and what was read from it. */
type BulkFile = { key: number; file: File; title: string; details: FileDetails | null; problem: string | null; reading: boolean }

/**
 * Adds several tracks at once from their audio files. Each file's tags fill in its track, as in
 * the single dialog; the tracks are created one at a time, and each row uploads its own file.
 */
function BulkUploadDialog(props: {
  onClose: () => void
  releaseId?: string
  nextPosition: number
  usedPositions: number[]
  artwork?: ReleaseArtwork
  onSaved: (t: Track, file: File) => void
}) {
  const toast = useToast()
  const limits = useUploadLimits()?.data
  const [items, setItems] = useState<BulkFile[]>([])
  const [useCovers, setUseCovers] = useState(true)
  const [stopped, setStopped] = useState<string | null>(null)
  const nextKey = useRef(0)
  const update = (key: number, patch: Partial<BulkFile>) => setItems((all) => all.map((x) => (x.key === key ? { ...x, ...patch } : x)))

  const choose = async (files: File[]) => {
    setStopped(null)
    const added = files.map((file) => ({ key: nextKey.current++, file, title: '', details: null, problem: null, reading: true }))
    setItems((all) => [...all, ...added])
    // One at a time: each read decodes part of the file.
    for (const it of added) {
      const problem = limits ? await checkAudioFile(it.file, limits, readAudioDuration) : null
      if (problem) {
        update(it.key, { problem, reading: false })
        continue
      }
      const details = await readFileDetails(it.file)
      update(it.key, { details, title: details.title, reading: false })
    }
  }

  const ready = items.filter((x) => !x.reading && !x.problem)
  const refused = items.filter((x) => x.problem)
  const reading = items.some((x) => x.reading)
  const left = limits ? Math.max(0, limits.tracksPerDay - limits.tracksToday) : null
  const untitled = ready.some((x) => !x.title.trim())
  const covers = ready.filter((x) => x.details?.cover).length
  const withLyrics = ready.filter((x) => x.details?.lyrics && parseTagLyrics(x.details.lyrics).some(isSung)).length

  const save = useAction(async () => {
    setStopped(null)
    const used = new Set(props.usedPositions)
    let releaseArt = props.artwork?.has ?? true
    let done = 0
    for (const [i, it] of ready.entries()) {
      const d = it.details
      try {
        // A tagged track number is used in a release when it is free; otherwise the next place.
        let position = props.nextPosition + i
        if (props.releaseId && d?.trackNumber && !used.has(d.trackNumber)) position = d.trackNumber
        while (used.has(position)) position++
        used.add(position)
        let saved = await api.createTrack({ title: it.title.trim(), credits: d?.credits ?? [], releaseId: props.releaseId, position })
        if (d?.isrc) {
          try {
            saved = await api.updateTrack(saved.id, { isrc: d.isrc })
          } catch (e) {
            toast(`“${saved.title}” was added without its ISRC. ${errorMessage(e)}`, { tone: 'error' })
          }
        }
        const cover = d?.cover
        if (cover) {
          // The track is created either way: a problem with a picture must not stop the rest.
          try {
            if (props.releaseId && props.artwork && !releaseArt) {
              const link = await api.artworkUpload(props.releaseId, { contentType: cover.type, sizeBytes: cover.size })
              await putFile(link, cover).done
              props.artwork.onChanged((await api.artworkComplete(props.releaseId, link.key)).artworkUrl)
              releaseArt = true
            } else if (!props.releaseId && useCovers) {
              const link = await api.trackArtworkUpload(saved.id, { contentType: cover.type, sizeBytes: cover.size })
              await putFile(link, cover).done
              saved = await api.trackArtworkComplete(saved.id, link.key)
            }
          } catch {
            toast(`The cover in “${it.file.name}” could not be used.`, { tone: 'error' })
          }
        }
        props.onSaved(saved, it.file)
        done++
        setItems((all) => all.filter((x) => x.key !== it.key))
      } catch (e) {
        setStopped(`${done === 0 ? 'No tracks were added' : `${done} of ${ready.length} tracks were added`}. “${it.title.trim()}” could not be added: ${errorMessage(e)}`)
        return
      }
    }
    toast(done === 1 ? 'Added 1 track. Its upload has started.' : `Added ${done} tracks. Their uploads have started.`)
    props.onClose()
  })

  return (
    <Dialog open onClose={props.onClose} title="Upload several tracks" subtitle="Each file becomes a track, filled in from its tags. Check the titles, then add them." width={720}>
      <form
        className="stack"
        noValidate
        onSubmit={(e: FormEvent) => {
          e.preventDefault()
          if (ready.length && !untitled && !reading) void save.run()
        }}
      >
        <div className="stack tight">
          <label htmlFor="bulk-files">Audio files</label>
          <input
            id="bulk-files"
            className="file-input"
            type="file"
            multiple
            accept={AUDIO_ACCEPT}
            onChange={(e) => {
              const files = [...(e.target.files ?? [])]
              e.target.value = ''
              if (files.length) void choose(files)
            }}
          />
          <span className="muted" style={{ fontSize: 14 }}>
            Upload the best quality you have: WAV, FLAC or AIFF{limits ? `, each up to ${formatBytes(limits.maxFileBytes)} and ${minutesText(limits.maxMinutes)}` : ''}.
          </span>
        </div>
        {items.length ? (
          <ul className="list-plain bulk-files">
            {items.map((it) => (
              <li key={it.key} className="row" style={{ alignItems: 'flex-start', flexWrap: 'nowrap' }}>
                <div style={{ flex: 1, minWidth: 0 }}>
                  {it.reading ? (
                    <span className="muted" role="status">Reading “{it.file.name}”…</span>
                  ) : it.problem ? (
                    <Notice tone="error" title={`“${it.file.name}” can’t be uploaded`}>{it.problem}</Notice>
                  ) : (
                    <TextField
                      label={`Title for ${it.file.name}`}
                      value={it.title}
                      onChange={(v) => update(it.key, { title: v })}
                      required
                      error={!it.title.trim() ? 'Enter a title.' : null}
                    />
                  )}
                </div>
                <Button label={`Remove ${it.file.name}`} size="sm" variant="ghost" icon={<CloseIcon />} iconOnly disabled={save.pending} onClick={() => setItems((all) => all.filter((x) => x.key !== it.key))} />
              </li>
            ))}
          </ul>
        ) : null}
        {left !== null && ready.length > left ? (
          <Notice tone="warning" title={left === 0 ? 'You can’t add more tracks today' : `You can add ${left} more ${left === 1 ? 'track' : 'tracks'} today`}>
            Tracks past your daily limit of {limits!.tracksPerDay} will be refused. Remove some files, or add the rest tomorrow.
          </Notice>
        ) : null}
        {covers > 0 && !props.releaseId ? (
          <Checkbox label="Use the cover in each file as its track’s artwork" checked={useCovers} onChange={setUseCovers} />
        ) : null}
        {covers > 0 && props.releaseId && props.artwork && !props.artwork.has ? (
          <span className="muted" style={{ fontSize: 14 }}>The release has no artwork yet: the first cover found in these files becomes its artwork.</span>
        ) : null}
        {withLyrics > 0 ? (
          <span className="muted" style={{ fontSize: 14 }}>
            {withLyrics === 1 ? '1 file has' : `${withLyrics} files have`} lyrics in its tags. Once converted, they wait under “Lyrics to confirm” on Your music.
          </span>
        ) : null}
        {refused.length && ready.length ? <span className="muted" style={{ fontSize: 14 }}>Files that can’t be uploaded are left out.</span> : null}
        {stopped ? <div role="alert"><Notice tone="error" title="Adding stopped">{stopped}</Notice></div> : null}
        <div className="row end">
          <Button label="Cancel" onClick={props.onClose} />
          <Button
            label={ready.length > 1 ? `Add ${ready.length} tracks` : 'Add track'}
            variant="primary"
            type="submit"
            loading={save.pending}
            disabled={reading || ready.length === 0 || untitled}
          />
        </div>
      </form>
    </Dialog>
  )
}

/** A list of the artist's own tracks with add, edit, upload and delete. */
export function TrackManager({ tracks, releaseId, onTracks, artwork }: { tracks: Track[]; releaseId?: string; onTracks: (update: (prev: Track[]) => Track[]) => void; artwork?: ReleaseArtwork }) {
  const [adding, setAdding] = useState(false)
  const [choosing, setChoosing] = useState(false)
  const [bulk, setBulk] = useState(false)
  // Files chosen in the add dialog, waiting for their track's row to upload them.
  const [files, setFiles] = useState<Record<string, File>>({})
  const sorted = [...tracks].sort((a, b) => a.position - b.position)
  const nextPosition = sorted.reduce((m, t) => Math.max(m, t.position), 0) + 1
  return (
    <div className="stack">
      {sorted.length ? (
        <ol className="list-plain">
          {sorted.map((t) => (
            <TrackRow key={t.id} track={t} initialFile={files[t.id]} onChange={(n) => onTracks((prev) => prev.map((x) => (x.id === n.id ? n : x)))} onRemoved={(id) => onTracks((prev) => prev.filter((x) => x.id !== id))} />
          ))}
        </ol>
      ) : (
        <EmptyState compact title="No tracks yet" description="Add a track from its audio file. It goes live when conversion finishes." />
      )}
      <div className="row">
        <Button label="Add a track" variant={sorted.length ? 'secondary' : 'primary'} onClick={() => setAdding(true)} />
        <Button label="Upload several tracks" onClick={() => setBulk(true)} />
        {releaseId ? <Button label="Add existing tracks" onClick={() => setChoosing(true)} /> : null}
      </div>
      {adding ? (
        <TrackDialog
          open
          onClose={() => setAdding(false)}
          releaseId={releaseId}
          nextPosition={nextPosition}
          usedPositions={sorted.map((t) => t.position)}
          artwork={releaseId ? artwork : undefined}
          onSaved={(t, file) => {
            if (file) setFiles((f) => ({ ...f, [t.id]: file }))
            onTracks((prev) => [...prev, t])
          }}
        />
      ) : null}
      {bulk ? (
        <BulkUploadDialog
          onClose={() => setBulk(false)}
          releaseId={releaseId}
          nextPosition={nextPosition}
          usedPositions={sorted.map((t) => t.position)}
          artwork={releaseId ? artwork : undefined}
          onSaved={(t, file) => {
            setFiles((f) => ({ ...f, [t.id]: file }))
            onTracks((prev) => [...prev, t])
          }}
        />
      ) : null}
      {choosing && releaseId ? (
        <ExistingTracksDialog open onClose={() => setChoosing(false)} releaseId={releaseId} nextPosition={nextPosition} onAdded={(moved) => onTracks((prev) => [...prev, ...moved])} />
      ) : null}
    </div>
  )
}

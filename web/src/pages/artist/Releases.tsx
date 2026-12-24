import { useEffect, useRef, useState, type FormEvent } from 'react'
import { Link as RouterLink, useNavigate } from 'react-router'
import { api } from '../../api/client'
import type { Autosync, LyricsToConfirm, Release, ReleaseKind, Track } from '../../api/types'
import { useGenreNames } from '../../app/genres'
import { ActionError, Page, QueryView, Section } from '../../app/states'
import { useAction, useQuery } from '../../app/useQuery'
import { formatDate } from '../../lib/format'
import { genresOf } from '../../lib/genres'
import { isSung } from '../../lib/lyrics'
import { formatScheduleShort } from '../../lib/schedule'
import { Badge, Button, Dialog, EmptyState, Select, TextField, useToast } from '../../ui'
import { ArtistNav, TrackStatusBadge } from './common'
import { LyricsEditor } from './LyricsEditor'
import { StorageMeter, UploadLimitsProvider } from './limits'
import { TrackManager } from './Tracks'

export const KINDS: { value: ReleaseKind; label: string }[] = [
  { value: 'album', label: 'Album' },
  { value: 'ep', label: 'EP' },
  { value: 'single', label: 'Single' },
]

export function ReleaseFields(props: { title: string; setTitle: (v: string) => void; kind: ReleaseKind; setKind: (v: ReleaseKind) => void; date: string; setDate: (v: string) => void; titleError?: string | null; dateError?: string | null }) {
  return (
    <>
      <TextField label="Title" value={props.title} onChange={props.setTitle} required error={props.titleError} autoFocus />
      <Select label="Type" value={props.kind} onChange={props.setKind} options={KINDS} />
      <TextField label="Release date" value={props.date} onChange={props.setDate} optional placeholder="YYYY-MM-DD" description="Year, month and day, like 2026-03-14." error={props.dateError} />
    </>
  )
}

export const validDate = (d: string) => d === '' || (/^\d{4}-\d{2}-\d{2}$/.test(d) && !Number.isNaN(Date.parse(d)))

function NewRelease({ onClose }: { onClose: () => void }) {
  const navigate = useNavigate()
  const [title, setTitle] = useState('')
  const [kind, setKind] = useState<ReleaseKind>('album')
  const [date, setDate] = useState('')
  const [tried, setTried] = useState(false)
  const create = useAction(async () => {
    const r = await api.createRelease({ title: title.trim(), kind, releaseDate: date || undefined })
    navigate(`/artist/releases/${r.id}`)
  })
  return (
    <Dialog open onClose={onClose} title="New release">
      <form
        className="stack"
        noValidate
        onSubmit={(e: FormEvent) => {
          e.preventDefault()
          setTried(true)
          if (title.trim() && validDate(date)) void create.run()
        }}
      >
        <ReleaseFields title={title} setTitle={setTitle} kind={kind} setKind={setKind} date={date} setDate={setDate} titleError={tried && !title.trim() ? 'Enter a title.' : null} dateError={tried && !validDate(date) ? 'Use the form YYYY-MM-DD.' : null} />
        <ActionError error={create.error} />
        <div className="row end">
          <Button label="Cancel" onClick={onClose} />
          <Button label="Create release" variant="primary" type="submit" loading={create.pending} />
        </div>
      </form>
    </Dialog>
  )
}

function ReleaseCard({ release }: { release: Release }) {
  const genreNames = useGenreNames()
  const genres = genreNames ? genresOf(release.genres ?? [], genreNames).map((g) => g.name).join(', ') : ''
  const counts = release.tracks.reduce<Record<string, number>>((a, t) => ({ ...a, [t.status]: (a[t.status] ?? 0) + 1 }), {})
  return (
    <li className="item-card">
      <div className="row between">
        <div className="row" style={{ flexWrap: 'nowrap', minWidth: 0 }}>
          {release.artworkUrl ? <img src={release.artworkUrl} alt="" width={56} height={56} style={{ borderRadius: 6, objectFit: 'cover' }} /> : <div className="art-fallback" style={{ width: 56, height: 56, borderRadius: 6, flex: 'none' }} aria-hidden="true" />}
          <div style={{ minWidth: 0 }}>
            <RouterLink to={`/artist/releases/${release.id}`}><strong>{release.title}</strong></RouterLink>
            <div className="muted" style={{ fontSize: 14 }}>
              {KINDS.find((k) => k.value === release.kind)?.label} · {release.releaseDate ? formatDate(release.releaseDate) : 'No date'} · {release.tracks.length} {release.tracks.length === 1 ? 'track' : 'tracks'}
              {genres ? ` · ${genres}` : ''}
            </div>
          </div>
        </div>
        <div className="row">
          {release.publishAt ? <Badge tone="info">Scheduled: {formatScheduleShort(release.publishAt)}</Badge> : null}
          {(Object.keys(counts) as (keyof typeof counts)[]).filter((s) => s !== 'live').map((s) => (
            <TrackStatusBadge key={s} status={s as Release['tracks'][number]['status']} />
          ))}
          <Button label={`Manage ${release.title}`} size="sm" href={`/artist/releases/${release.id}`} />
        </div>
      </div>
    </li>
  )
}

const syncBusy = (a: Autosync | null) => a?.status === 'queued' || a?.status === 'running'

/** How far the lyrics found in a track's file have got towards having times. */
function SyncBadge({ item }: { item: LyricsToConfirm }) {
  const a = item.autosync
  if (item.synced) return <Badge tone="success">Times came with the file</Badge>
  if (syncBusy(a)) return <Badge tone="info">Listening…</Badge>
  if (a?.status === 'done') {
    const sung = a.lines.map((l, i) => (isSung({ text: l }) ? i : -1)).filter((i) => i >= 0)
    const found = sung.filter((i) => a.suggestions?.[i]?.timeMs != null).length
    return <Badge tone="success">Suggested times ready: {found} of {sung.length} lines</Badge>
  }
  if (a?.status === 'failed') return <Badge tone="warning">{a.error || 'Automatic syncing failed'}</Badge>
  return <Badge tone="neutral">Not synced yet</Badge>
}

/**
 * Tracks whose uploaded files had lyrics in their tags. Listeners don't see them until the artist
 * reviews and saves them, or they are dismissed. Shown only when there are some.
 */
function LyricsToConfirmSection({ live, onTrack }: { live: number | undefined; onTrack: (t: Track) => void }) {
  const toast = useToast()
  const q = useQuery('lyrics-to-confirm', (signal) => api.lyricsToConfirm(signal))
  const { reload } = q
  const [open, setOpen] = useState<LyricsToConfirm | null>(null)
  const items = q.data?.items ?? []
  const busy = items.some((x) => syncBusy(x.autosync))

  // Look again while a sync is listening, and when more tracks go live (they may bring lyrics).
  useEffect(() => {
    if (!busy) return
    const t = window.setInterval(reload, 10_000)
    return () => window.clearInterval(t)
  }, [busy, reload])
  const seenLive = useRef(live)
  useEffect(() => {
    if (live !== undefined && seenLive.current !== undefined && live > seenLive.current) reload()
    seenLive.current = live
  }, [live, reload])

  const dismiss = useAction(async (item: LyricsToConfirm) => {
    await api.dismissTagLyrics(item.track.id)
    q.setData((d) => (d ? { items: d.items.filter((x) => x.track.id !== item.track.id) } : d))
    toast(`The lyrics from the file won’t be used for “${item.track.title}”`)
  })

  if (!items.length) return null
  return (
    <Section title="Lyrics to confirm">
      <p className="muted" style={{ margin: 0, fontSize: 14 }}>
        These uploads had lyrics in their files. Listeners don’t see them until you check and save them.
      </p>
      <ul className="list-plain">
        {items.map((item) => (
          <li key={item.track.id} className="item-card">
            <div className="row between">
              <div className="row">
                <strong>{item.track.title}</strong>
                <span className="muted">{item.lines.filter(isSung).length} lines</span>
                <SyncBadge item={item} />
              </div>
              <div className="row">
                <Button label={`Review lyrics for ${item.track.title}`} size="sm" variant="primary" onClick={() => setOpen(item)} />
                <Button label={`Dismiss lyrics for ${item.track.title}`} size="sm" variant="ghost" loading={dismiss.pending} onClick={() => void dismiss.run(item)} />
              </div>
            </div>
          </li>
        ))}
      </ul>
      <ActionError error={dismiss.error} />
      {open ? (
        <LyricsEditor
          track={open.track}
          initialStep={open.autosync?.status === 'done' || open.synced ? 'sync' : 'write'}
          onClose={() => {
            setOpen(null)
            reload()
          }}
          onChange={onTrack}
          onDismissTags={reload}
        />
      ) : null}
    </Section>
  )
}

export function ArtistReleases() {
  const [creating, setCreating] = useState(false)
  const releases = useQuery('my-releases', (signal) => api.myReleases({ limit: 100 }, signal))
  const tracks = useQuery('my-tracks', (signal) => api.myTracks({ limit: 200 }, signal))
  return (
    <UploadLimitsProvider>
      <Page title="Your music" actions={<Button label="New release" variant="primary" onClick={() => setCreating(true)} />}>
        <ArtistNav />
        <LyricsToConfirmSection
          live={tracks.data?.items.filter((t) => t.status === 'live').length}
          onTrack={(n) => tracks.setData((d) => (d ? { ...d, items: d.items.map((x) => (x.id === n.id ? n : x)) } : d))}
        />
        <Section title="Releases">
          <QueryView query={releases}>
            {(data) =>
              data.items.length ? (
                <ul className="list-plain">
                  {data.items.map((r) => (
                    <ReleaseCard key={r.id} release={r} />
                  ))}
                </ul>
              ) : (
                <EmptyState compact title="No releases yet" description="A release groups tracks into an album, EP or single, with artwork." actions={<Button label="New release" variant="primary" onClick={() => setCreating(true)} />} />
              )
            }
          </QueryView>
        </Section>
        <Section title="Tracks not in a release">
          <QueryView query={tracks}>
            {(data) => (
              <TrackManager
                tracks={data.items.filter((t) => !t.releaseId)}
                onTracks={(update) =>
                  tracks.setData((d) => {
                    if (!d) return d
                    const loose = update(d.items.filter((t) => !t.releaseId))
                    return { ...d, items: [...d.items.filter((t) => t.releaseId), ...loose] }
                  })
                }
              />
            )}
          </QueryView>
        </Section>
        <Section title="Storage and upload limits">
          <StorageMeter />
        </Section>
        {creating ? <NewRelease onClose={() => setCreating(false)} /> : null}
      </Page>
    </UploadLimitsProvider>
  )
}

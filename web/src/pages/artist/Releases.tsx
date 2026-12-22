import { useState, type FormEvent } from 'react'
import { Link as RouterLink, useNavigate } from 'react-router'
import { api } from '../../api/client'
import type { Release, ReleaseKind } from '../../api/types'
import { useGenreNames } from '../../app/genres'
import { ActionError, Page, QueryView, Section } from '../../app/states'
import { useAction, useQuery } from '../../app/useQuery'
import { formatDate } from '../../lib/format'
import { genresOf } from '../../lib/genres'
import { formatScheduleShort } from '../../lib/schedule'
import { Badge, Button, Dialog, EmptyState, Select, TextField } from '../../ui'
import { ArtistNav, TrackStatusBadge } from './common'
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

export function ArtistReleases() {
  const [creating, setCreating] = useState(false)
  const releases = useQuery('my-releases', (signal) => api.myReleases({ limit: 100 }, signal))
  const tracks = useQuery('my-tracks', (signal) => api.myTracks({ limit: 200 }, signal))
  return (
    <UploadLimitsProvider>
      <Page title="Your music" actions={<Button label="New release" variant="primary" onClick={() => setCreating(true)} />}>
        <ArtistNav />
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

import { useState, type FormEvent, type SyntheticEvent } from 'react'
import { Link as RouterLink } from 'react-router'
import { api, isApiError } from '../../api/client'
import type { NewArtist, ReviewCounts } from '../../api/types'
import { ActionError, QueryView } from '../../app/states'
import { useAction, useQuery } from '../../app/useQuery'
import { formatDate, formatDuration } from '../../lib/format'
import { Badge, Button, EmptyState, Link, TextArea, useToast } from '../../ui'
import { AdminPage, useReviewCounts } from './Admin'

// Overview

const TILES: { key: keyof ReviewCounts; label: string; to: string; waiting: string }[] = [
  { key: 'takedowns', label: 'Takedown notices', to: '/admin/takedowns', waiting: 'Not acted on yet' },
  { key: 'flags', label: 'Fraud flags', to: '/admin/flags', waiting: 'Open, with money held' },
  { key: 'payouts', label: 'Payouts', to: '/admin/payouts', waiting: 'Outcome unknown' },
  { key: 'heldUploads', label: 'Held uploads', to: '/admin/duplicates', waiting: 'Look like duplicates' },
  { key: 'newArtists', label: 'New artists', to: '/admin/new-artists', waiting: 'Music out, not reviewed' },
]

const things = (n: number) => `${n.toLocaleString('en-US')} ${n === 1 ? 'thing waits' : 'things wait'} for a person.`

export function AdminReview() {
  const counts = useReviewCounts()
  return (
    <AdminPage title="Review" intro="What waits for a person across the site. Open a queue to work through it.">
      {counts ? (
        <QueryView query={counts}>
          {(c) => {
            const total = TILES.reduce((sum, t) => sum + c[t.key], 0)
            return (
              <>
                <p className="review-summary" role="status">{total ? things(total) : 'All clear: nothing is waiting for a person.'}</p>
                <ul className="review-tiles" aria-label="Waiting for review">
                  {TILES.map((t) => {
                    const n = c[t.key]
                    return (
                      <li key={t.key}>
                        <RouterLink to={t.to} className={n ? 'review-tile is-waiting' : 'review-tile'}>
                          <span className="review-tile-label">{t.label}</span>
                          <span className="review-tile-value">{n.toLocaleString('en-US')}</span>
                          <span className="review-tile-note">{n ? t.waiting : 'Nothing waiting'}</span>
                        </RouterLink>
                      </li>
                    )
                  })}
                </ul>
              </>
            )
          }}
        </QueryView>
      ) : null}
    </AdminPage>
  )
}

// New artists

const NOTE_MAX = 500

/** Only one preview plays at a time. */
function pauseOthers(e: SyntheticEvent<HTMLAudioElement>) {
  for (const a of document.querySelectorAll<HTMLAudioElement>('.new-artist audio')) if (a !== e.currentTarget) a.pause()
}

function NewArtistCard({ artist, onReviewed }: { artist: NewArtist; onReviewed: () => void }) {
  const [note, setNote] = useState('')
  const [tried, setTried] = useState(false)
  const counts = useReviewCounts()
  const tooLong = [...note.trim()].length > NOTE_MAX
  const mark = useAction(async () => {
    try {
      await api.markArtistReviewed(artist.id, note.trim() ? { note: note.trim() } : {})
    } catch (e) {
      // Someone else got there first: the count is out of date too.
      if (isApiError(e, 'conflict')) counts?.reload()
      throw e
    }
    onReviewed()
  })
  const more = artist.liveTracks - artist.tracks.length
  return (
    <li className="item-card new-artist" aria-labelledby={`na-${artist.id}`}>
      <div className="row between">
        <h2 className="new-artist-name" id={`na-${artist.id}`}>
          <RouterLink to={`/artists/${artist.slug}`}>{artist.name}</RouterLink>
        </h2>
        <Badge tone="info">{artist.liveTracks === 1 ? '1 live track' : `${artist.liveTracks.toLocaleString('en-US')} live tracks`}</Badge>
      </div>
      <dl className="kv">
        <dt>Joined</dt>
        <dd>{formatDate(artist.joinedAt)}</dd>
        <dt>First live</dt>
        <dd>{formatDate(artist.firstLiveAt)}</dd>
      </dl>
      <ol className="list-plain new-artist-tracks" aria-label={`First tracks by ${artist.name}`}>
        {artist.tracks.map((t) => (
          <li key={t.id} className="new-artist-track">
            <span className="new-artist-track-title">
              <Link to={`/tracks/${t.id}`}>{t.title}</Link>
              <span className="muted num"> · {formatDuration(t.durationMs)}</span>
            </span>
            {t.previewUrl ? (
              <audio controls preload="none" src={t.previewUrl} aria-label={`Preview of ${t.title}`} onPlay={pauseOthers} />
            ) : (
              <span className="muted">No preview yet</span>
            )}
          </li>
        ))}
      </ol>
      {more > 0 ? <p className="muted" style={{ margin: 0, fontSize: 14 }}>And {more.toLocaleString('en-US')} more on <Link to={`/artists/${artist.slug}`}>their page</Link>.</p> : null}
      <form
        className="stack tight"
        noValidate
        onSubmit={(e: FormEvent) => {
          e.preventDefault()
          setTried(true)
          if (!tooLong) void mark.run()
        }}
      >
        <TextArea label="Note" value={note} onChange={setNote} optional rows={2} description="For other admins. Saved in the audit log." error={tried && tooLong ? `Keep the note to ${NOTE_MAX} characters.` : null} />
        <ActionError error={mark.error} />
        <div className="row end">
          <Button label="Mark reviewed" variant="primary" type="submit" loading={mark.pending} />
        </div>
      </form>
    </li>
  )
}

export function AdminNewArtists() {
  const toast = useToast()
  const counts = useReviewCounts()
  const q = useQuery('adm-new-artists', (signal) => api.newArtists(signal))
  return (
    <AdminPage title="New artists" intro="Artists whose music is out and whom no admin has looked at yet, oldest first. Listen to a few tracks, then mark the artist reviewed.">
      <QueryView query={q}>
        {(data) =>
          data.items.length ? (
            <ul className="list-plain new-artists">
              {data.items.map((a) => (
                <NewArtistCard
                  key={a.id}
                  artist={a}
                  onReviewed={() => {
                    q.setData((d) => (d ? { items: d.items.filter((x) => x.id !== a.id) } : d))
                    counts?.setData((c) => (c ? { ...c, newArtists: Math.max(c.newArtists - 1, 0) } : c))
                    toast(`${a.name} marked reviewed`)
                  }}
                />
              ))}
            </ul>
          ) : (
            <EmptyState compact title="Everyone is reviewed" description="New artists appear here once their first track is live." />
          )
        }
      </QueryView>
    </AdminPage>
  )
}

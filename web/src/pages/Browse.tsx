import { useEffect, useState } from 'react'
import { Link } from 'react-router'
import { api, isApiError } from '../api/client'
import type { ArtistCard, Release } from '../api/types'
import { canUsePatreon, usePatreonMemberships } from '../app/patreon'
import { useSession } from '../app/session'
import { ActionError, Page, QueryView, Section } from '../app/states'
import { canUseTwitch, useTwitchSubscriptions } from '../app/twitch'
import { useAction, useQuery } from '../app/useQuery'
import { useSite } from '../app/site'
import { formatDateTime } from '../lib/format'
import { Button, EmptyState, TextField } from '../ui'

export function ReleaseTile({ release, index = 0 }: { release: Release; index?: number }) {
  return (
    <li style={{ '--i': index } as React.CSSProperties}>
      <Link to={`/releases/${release.id}`} className="tile">
        {release.artworkUrl ? <img className="tile-art" src={release.artworkUrl} alt="" loading="lazy" /> : <div className="tile-art art-fallback" aria-hidden="true" />}
        <span className="tile-title">{release.title}</span>
        <span className="tile-sub">{release.artist.name}</span>
      </Link>
    </li>
  )
}

export function ArtistTile({ artist, index = 0 }: { artist: ArtistCard; index?: number }) {
  return (
    <li style={{ '--i': index } as React.CSSProperties}>
      <Link to={`/artists/${artist.slug}`} className="tile">
        {artist.imageUrl ? <img className="tile-art round" src={artist.imageUrl} alt="" loading="lazy" /> : <div className="tile-art round art-fallback" aria-hidden="true" />}
        <span className="tile-title">{artist.name}</span>
      </Link>
    </li>
  )
}

function useDebounced<T>(value: T, ms: number): T {
  const [v, setV] = useState(value)
  useEffect(() => {
    const t = setTimeout(() => setV(value), ms)
    return () => clearTimeout(t)
  }, [value, ms])
  return v
}

/** Artists the listener subscribes to on Twitch. Shown only when the server may check their subscriptions. */
function TwitchArtists() {
  const { user } = useSession()
  const q = useTwitchSubscriptions(user)
  const refresh = useAction(async () => q.setData(await api.refreshTwitchSubscriptions()))
  const data = q.data
  if (!data) return null
  const checkAgain = <Button label="Check again" size="sm" loading={refresh.pending} onClick={() => void refresh.run()} />
  const error = isApiError(refresh.error, 'conflict') ? new Error('We cannot check your Twitch subscriptions. Link Twitch again on your Account page.') : refresh.error
  const checked = data.checkedAt ? `Checked ${formatDateTime(data.checkedAt)}.` : 'Not checked yet.'
  if (!data.items.length) {
    return (
      <div className="stack tight">
        <div className="row">
          <p className="muted" style={{ margin: 0 }}>No artists here that you subscribe to on Twitch. {checked}</p>
          {checkAgain}
        </div>
        <ActionError error={error} />
      </div>
    )
  }
  return (
    <Section title="Artists you subscribe to on Twitch" actions={checkAgain}>
      <p className="muted" style={{ margin: 0 }}>Your Twitch subscription can unlock their music. {checked}</p>
      <ActionError error={error} />
      <ul className="grid t-stagger">
        {data.items.map((s, i) => (
          <ArtistTile key={s.artist.id} artist={s.artist} index={i} />
        ))}
      </ul>
    </Section>
  )
}

/** Artists the listener supports on Patreon. Shown only when the server may check their memberships. */
function PatreonArtists() {
  const { user } = useSession()
  const q = usePatreonMemberships(user)
  const refresh = useAction(async () => q.setData(await api.refreshPatreonMemberships()))
  const data = q.data
  if (!data) return null
  const checkAgain = <Button label="Check again" size="sm" loading={refresh.pending} onClick={() => void refresh.run()} />
  const error = isApiError(refresh.error, 'conflict') ? new Error('We cannot check your Patreon memberships. Link Patreon again on your Account page.') : refresh.error
  const checked = data.checkedAt ? `Checked ${formatDateTime(data.checkedAt)}.` : 'Not checked yet.'
  if (!data.items.length) {
    return (
      <div className="stack tight">
        <div className="row">
          <p className="muted" style={{ margin: 0 }}>No artists here that you support on Patreon. {checked}</p>
          {checkAgain}
        </div>
        <ActionError error={error} />
      </div>
    )
  }
  return (
    <Section title="Artists you support on Patreon" actions={checkAgain}>
      <p className="muted" style={{ margin: 0 }}>Your Patreon pledge can unlock their music. {checked}</p>
      <ActionError error={error} />
      <ul className="grid t-stagger">
        {data.items.map((m, i) => (
          <ArtistTile key={m.artist.id} artist={m.artist} index={i} />
        ))}
      </ul>
    </Section>
  )
}

export function Browse() {
  const { user } = useSession()
  const site = useSite()
  const [q, setQ] = useState('')
  const term = useDebounced(q.trim(), 250)
  const [more, setMore] = useState<{ items: Release[]; next: string } | null>(null)
  const recent = useQuery('recent', (signal) => api.recent({ limit: 24 }, signal))
  const artists = useQuery(`artists:${term}`, (signal) => api.artists({ q: term || undefined, limit: 24 }, signal))
  const [loadingMore, setLoadingMore] = useState(false)

  const loadMore = async (cursor: string) => {
    setLoadingMore(true)
    try {
      const page = await api.recent({ cursor, limit: 24 })
      setMore((m) => ({ items: [...(m?.items ?? []), ...page.items], next: page.next }))
    } finally {
      setLoadingMore(false)
    }
  }

  return (
    <Page title="Browse" intro={site.tagline} wide>
      <div className="search">
        <TextField label="Search artists" type="search" value={q} onChange={setQ} placeholder="Artist name" />
      </div>

      {term ? (
        <Section title={`Artists matching “${term}”`}>
          <QueryView query={artists} label="Searching">
            {(data) =>
              data.items.length ? (
                <ul className="grid t-stagger">
                  {data.items.map((a, i) => (
                    <ArtistTile key={a.id} artist={a} index={i} />
                  ))}
                </ul>
              ) : (
                <EmptyState compact title="No artists found" description="Check the spelling, or try a shorter name." actions={<Button label="Clear search" onClick={() => setQ('')} />} />
              )
            }
          </QueryView>
        </Section>
      ) : (
        <>
          {canUseTwitch(user) ? <TwitchArtists /> : null}
          {canUsePatreon(user) ? <PatreonArtists /> : null}
          <Section title="Recent releases">
            <QueryView query={recent} label="Loading releases">
              {(data) => {
                const items = [...data.items, ...(more?.items ?? [])]
                const next = more ? more.next : data.next
                return items.length ? (
                  <>
                    <ul className="grid t-stagger">
                      {items.map((r, i) => (
                        <ReleaseTile key={r.id} release={r} index={i} />
                      ))}
                    </ul>
                    {next ? (
                      <div className="row">
                        <Button label="Show more" loading={loadingMore} onClick={() => void loadMore(next)} />
                      </div>
                    ) : null}
                  </>
                ) : (
                  <EmptyState title="No music yet" description="Releases appear here as soon as artists publish them." actions={<Button label="Upload your music" href="/artist/start" />} />
                )
              }}
            </QueryView>
          </Section>
          <Section title="Artists">
            <QueryView query={artists} label="Loading artists">
              {(data) =>
                data.items.length ? (
                  <ul className="grid t-stagger">
                    {data.items.map((a, i) => (
                      <ArtistTile key={a.id} artist={a} index={i} />
                    ))}
                  </ul>
                ) : (
                  <p className="muted">No artists yet.</p>
                )
              }
            </QueryView>
          </Section>
        </>
      )}
    </Page>
  )
}

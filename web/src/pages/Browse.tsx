import { useEffect, useState } from 'react'
import { Link } from 'react-router'
import { api } from '../api/client'
import type { ArtistCard, Release } from '../api/types'
import { Page, QueryView, Section } from '../app/states'
import { useQuery } from '../app/useQuery'
import { useSite } from '../app/site'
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

export function Browse() {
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

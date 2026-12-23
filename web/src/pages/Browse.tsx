import { artStyle } from '../lib/artColor'
import { useEffect, useRef, useState } from 'react'
import { Link, useSearchParams } from 'react-router'
import { api, isApiError } from '../api/client'
import type { ArtistCard, GenreCount, Release, SearchResults } from '../api/types'
import { useMyAccess } from '../app/access'
import { useGenreNames } from '../app/genres'
import { canUsePatreon, usePatreonMemberships } from '../app/patreon'
import { useSession } from '../app/session'
import { ActionError, Page, QueryView, Section } from '../app/states'
import { canUseTwitch, useTwitchSubscriptions } from '../app/twitch'
import { useAction, useQuery } from '../app/useQuery'
import { useSite } from '../app/site'
import { formatDateTime } from '../lib/format'
import { genreChips, genreHref, genresOf } from '../lib/genres'
import { stationName } from '../lib/stations'
import { cleanQuery, describeResults, resultCount, searchable, withParams } from '../lib/search'
import { StartRadioButton } from '../player/Station'
import { TrackList } from '../player/TrackList'
import { Button, EmptyState, TextField } from '../ui'

export function ReleaseTile({ release, index = 0 }: { release: Release; index?: number }) {
  return (
    <li style={{ '--i': index } as React.CSSProperties}>
      <Link to={`/releases/${release.id}`} className="tile" style={artStyle(release.artworkColor)}>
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

/** A release's or artist's genres as links to their releases on Browse. */
export function GenreLinks({ ids, label = 'Genres' }: { ids: string[]; label?: string }) {
  const list = useGenreNames()
  // Wait for the names rather than flash raw ids.
  if (!ids.length || !list) return null
  return (
    <ul className="genre-chips" aria-label={label}>
      {genresOf(ids, list).map((g) => (
        <li key={g.id}>
          <Link className="genre-chip" to={genreHref(g.id)}>
            {g.name}
          </Link>
        </li>
      ))}
    </ul>
  )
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

/** Artists who gave the listener access, by address or with a code. Shown only when there are some. */
function GrantedArtists() {
  const { user } = useSession()
  const q = useMyAccess(user)
  const items = q.data?.items ?? []
  if (!items.length) return null
  return (
    <Section title="Artists who gave you access" actions={<Button label="Redeem a code" size="sm" href="/redeem" />}>
      <ul className="grid t-stagger">
        {items.map((a, i) => (
          <ArtistTile key={a.artist.id} artist={a.artist} index={i} />
        ))}
      </ul>
    </Section>
  )
}

const NO_RESULTS: SearchResults = { artists: [], releases: [], tracks: [] }
const SEARCH_DELAY_MS = 250

function Results({ results, onClear }: { results: SearchResults; onClear: () => void }) {
  if (!resultCount(results)) {
    return <EmptyState title="Nothing found" description="Check the spelling, or try fewer words." actions={<Button label="Clear search" onClick={onClear} />} />
  }
  return (
    <>
      {results.artists.length ? (
        <Section title="Artists">
          <ul className="grid t-stagger">
            {results.artists.map((a, i) => (
              <ArtistTile key={a.id} artist={a} index={i} />
            ))}
          </ul>
        </Section>
      ) : null}
      {results.releases.length ? (
        <Section title="Releases">
          <ul className="grid t-stagger">
            {results.releases.map((r, i) => (
              <ReleaseTile key={r.id} release={r} index={i} />
            ))}
          </ul>
        </Section>
      ) : null}
      {results.tracks.length ? (
        <Section title="Tracks">
          <TrackList tracks={results.tracks} showArtist numbered />
        </Section>
      ) : null}
    </>
  )
}

/** Genre chips that filter recent releases through `?genre=` in the address. */
function GenreFilter({ genres, current, params }: { genres: GenreCount[]; current: string; params: URLSearchParams }) {
  const chips = genreChips(genres, current)
  if (!chips.length) return null
  const to = (genre: string | null) => {
    const qs = withParams(params, { genre }).toString()
    return { search: qs ? `?${qs}` : '' }
  }
  return (
    <nav aria-label="Genres">
      <ul className="genre-chips">
        <li>
          <Link className="genre-chip" to={to(null)} aria-current={current ? undefined : 'true'}>
            All
          </Link>
        </li>
        {chips.map((g) => (
          <li key={g.id}>
            <Link className="genre-chip" to={to(g.id)} aria-current={g.id === current ? 'true' : undefined}>
              {g.name}
              <span className="genre-count" aria-hidden="true">{g.releases}</span>
              <span className="sr-only">, {g.releases} {g.releases === 1 ? 'release' : 'releases'}</span>
            </Link>
          </li>
        ))}
      </ul>
    </nav>
  )
}

function RecentReleases({ genre, params }: { genre: string; params: URLSearchParams }) {
  const genres = useQuery('genres', (signal) => api.genres(signal))
  const known = genres.data?.items.find((g) => g.id === genre)
  const unknown = !!genre && genres.data !== undefined && !known
  const recent = useQuery(`recent:${unknown ? '!' : genre}`, (signal) => (unknown ? Promise.resolve({ items: [], next: '' }) : api.recent({ limit: 24, genre: genre || undefined }, signal)))
  // "Show more" pages of the genre shown now; choosing another genre drops them.
  const [more, setMore] = useState<{ genre: string; items: Release[]; next: string } | null>(null)
  if (more && more.genre !== genre) setMore(null)
  const extra = more?.genre === genre ? more : null
  const [loadingMore, setLoadingMore] = useState(false)

  const loadMore = async (cursor: string) => {
    setLoadingMore(true)
    try {
      const page = await api.recent({ cursor, limit: 24, genre: genre || undefined })
      setMore((m) => ({ genre, items: [...(m?.genre === genre ? m.items : []), ...page.items], next: page.next }))
    } finally {
      setLoadingMore(false)
    }
  }

  const allReleases = <Button label="All releases" href="/browse" />
  const title = known ? `Recent releases in ${known.name}` : 'Recent releases'
  return (
    <Section title={title} actions={known ? <StartRadioButton seed={`genre:${known.id}`} label={`Start ${stationName(known.name)}`} size="sm" /> : undefined}>
      {genres.data ? <GenreFilter genres={genres.data.items} current={genre} params={params} /> : null}
      {unknown || isApiError(recent.error, 'invalid') ? (
        <EmptyState compact title="Unknown genre" description="This genre is not on our list." actions={allReleases} />
      ) : (
        <QueryView query={recent} label="Loading releases">
          {(data) => {
            const items = [...data.items, ...(extra?.items ?? [])]
            const next = extra ? extra.next : data.next
            if (!items.length) {
              return genre ? (
                <EmptyState compact title={`No ${known?.name ?? genre} releases yet`} description="Try another genre." actions={allReleases} />
              ) : (
                <EmptyState title="No music yet" description="Releases appear here as soon as artists publish them." actions={<Button label="Upload your music" href="/artist/start" />} />
              )
            }
            return (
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
            )
          }}
        </QueryView>
      )}
    </Section>
  )
}

export function Browse() {
  const { user } = useSession()
  const site = useSite()
  const [params, setParams] = useSearchParams()
  // The address holds the search (`?q=`) and the genre (`?genre=`), so both can be linked to and
  // survive a reload or the back button. The field updates the address a moment after typing stops.
  const q = cleanQuery(params.get('q') ?? '')
  const genre = params.get('genre') ?? ''
  const [text, setText] = useState(q)
  const [shownQ, setShownQ] = useState(q)
  if (q !== shownQ) {
    // The address changed from outside the field (back, forward, a link): follow it.
    setShownQ(q)
    if (cleanQuery(text) !== q) setText(q)
  }
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined)
  useEffect(() => () => clearTimeout(timer.current), [])
  const commit = (value: string) => {
    clearTimeout(timer.current)
    const next = cleanQuery(value)
    // Typing more replaces the history entry; starting or ending a search adds one.
    const replace = !!next && !!new URLSearchParams(window.location.search).get('q')
    setParams((p) => withParams(p, { q: next }), { replace })
  }
  const type = (value: string) => {
    setText(value)
    clearTimeout(timer.current)
    timer.current = setTimeout(() => commit(value), SEARCH_DELAY_MS)
  }
  const clear = () => {
    setText('')
    commit('')
  }

  const searching = q !== ''
  const active = searchable(q)
  const results = useQuery(`search:${active ? q : ''}`, (signal) => (active ? api.search(q, signal) : Promise.resolve(NO_RESULTS)))
  const artists = useQuery('artists', (signal) => api.artists({ limit: 24 }, signal))
  const status = !searching ? '' : !active ? 'Type at least two letters.' : results.data ? describeResults(results.data, q) : 'Searching…'

  return (
    <Page title={searching ? `Search: ${q}` : 'Browse'} intro={site.tagline} wide>
      <div className="stack tight">
        <div className="search" role="search">
          <TextField label="Search artists, releases and tracks" type="search" value={text} onChange={type} onEnter={() => commit(text)} placeholder="Artist, release or track" />
        </div>
        <div className="row search-status">
          <p className="muted" role="status" aria-live="polite" style={{ margin: 0 }}>
            {status}
          </p>
          {/* An empty result offers its own "Clear search". */}
          {searching && !(results.data && !resultCount(results.data)) ? <Button label="Clear search" size="sm" variant="ghost" onClick={clear} /> : null}
        </div>
      </div>

      {searching ? (
        active ? (
          <QueryView query={results} label="Searching">
            {(data) => <Results results={data} onClear={clear} />}
          </QueryView>
        ) : null
      ) : (
        <>
          {canUseTwitch(user) ? <TwitchArtists /> : null}
          {canUsePatreon(user) ? <PatreonArtists /> : null}
          {user ? <GrantedArtists /> : null}
          <RecentReleases genre={genre} params={params} />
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

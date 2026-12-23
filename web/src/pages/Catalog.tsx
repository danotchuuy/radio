import { artStyle } from '../lib/artColor'
import { useParams } from 'react-router'
import { api } from '../api/client'
import type { ArtistPage, Release, Upcoming } from '../api/types'
import { PlatformIcon } from '../app/platformIcons'
import { ShareButton } from '../app/share'
import { QueryView, Section, useTitle } from '../app/states'
import { useQuery } from '../app/useQuery'
import { formatDate, formatDuration } from '../lib/format'
import { barcodeKind } from '../lib/identifiers'
import { formatSchedule } from '../lib/schedule'
import { artistPath, releasePath } from '../lib/share'
import { usePlayer } from '../player/PlayerContext'
import { StartRadioButton } from '../player/Station'
import { TrackList } from '../player/TrackList'
import { Button, EmptyState, Link } from '../ui'
import { GenreLinks, ReleaseTile } from './Browse'

const KIND = { album: 'Album', ep: 'EP', single: 'Single' } as const

/** The artist's scheduled releases: a teaser with no music and no link, since the release page is not public yet. */
function ComingSoon({ items }: { items: Upcoming[] }) {
  return (
    <Section title="Coming soon">
      <ul className="coming-soon">
        {items.map((u) => (
          <li key={u.id} className="coming-soon-item">
            {u.artworkUrl ? <img src={u.artworkUrl} alt="" loading="lazy" /> : <div className="art-fallback" aria-hidden="true" />}
            <div className="stack" style={{ gap: 2, minWidth: 0 }}>
              <span className="tile-title">{u.title}</span>
              <span className="tile-sub">{KIND[u.kind]}</span>
              <span style={{ fontSize: 14 }}>
                Out <time dateTime={u.publishAt}>{formatSchedule(u.publishAt)}</time>
              </span>
            </div>
          </li>
        ))}
      </ul>
    </Section>
  )
}

function ArtistView({ artist }: { artist: ArtistPage }) {
  useTitle(artist.name)
  const player = usePlayer()
  const loose = artist.tracks ?? []
  const all = [...artist.releases.flatMap((r) => r.tracks), ...loose]
  // The photo's colour, else the newest cover's; with neither the band takes the site's accent.
  const art = artStyle(artist.imageColor ?? [...artist.releases, ...(artist.upcoming ?? [])].find((r) => r.artworkColor)?.artworkColor)
  return (
    <div className="page page-wide art-page" style={art}>
      <header className="hero">
        {artist.imageUrl ? <img className="hero-art" src={artist.imageUrl} alt="" /> : <div className="hero-art art-fallback" aria-hidden="true" />}
        <div className="stack tight">
          <span className="eyebrow">Artist</span>
          <h1>{artist.name}</h1>
          {artist.bio ? <p className="muted" style={{ whiteSpace: 'pre-line', margin: 0 }}>{artist.bio}</p> : null}
          <GenreLinks ids={artist.genres ?? []} label={`Genres of ${artist.name}`} />
          <div className="row">
            {all.length ? <Button label="Play all" variant="primary" onClick={() => void player.playQueue(all, 0)} /> : null}
            {all.length ? <StartRadioButton seed={`artist:${artist.slug}`} /> : null}
            <ShareButton title={artist.name} path={artistPath(artist.slug)} />
          </div>
          {artist.links.length ? (
            <ul className="link-pills" aria-label={`${artist.name} elsewhere`}>
              {artist.links.map((l, i) => (
                <li key={`${i}:${l.url}`}>
                  <a className="link-pill" href={l.url} target="_blank" rel="noopener noreferrer" data-platform={l.platform}>
                    <PlatformIcon platform={l.platform} />
                    <span>{l.label}</span>
                    <span className="sr-only"> (opens in a new tab)</span>
                  </a>
                </li>
              ))}
            </ul>
          ) : null}
        </div>
      </header>
      {artist.upcoming?.length ? <ComingSoon items={artist.upcoming} /> : null}
      <Section title="Releases">
        {artist.releases.length || loose.length ? null : (
          <EmptyState compact title="Nothing released yet" description={artist.upcoming?.length ? 'Their first music is coming soon.' : 'This artist has not published any music so far.'} />
        )}
        {artist.releases.length ? (
          <ul className="grid t-stagger">
            {artist.releases.map((r, i) => (
              <ReleaseTile key={r.id} release={r} index={i} />
            ))}
          </ul>
        ) : null}
      </Section>
      {loose.length ? (
        <Section title="Tracks">
          <TrackList tracks={loose} />
        </Section>
      ) : null}
    </div>
  )
}

export function ArtistPublic() {
  const { slug = '' } = useParams()
  const q = useQuery(`artist:${slug}`, (signal) => api.artistPage(slug, signal))
  return <QueryView query={q}>{(artist) => <ArtistView artist={artist} />}</QueryView>
}

function ReleaseView({ release }: { release: Release }) {
  useTitle(`${release.title} by ${release.artist.name}`)
  const player = usePlayer()
  const total = release.tracks.reduce((a, t) => a + t.durationMs, 0)
  const art = artStyle(release.artworkColor)
  return (
    <div className="page art-page" style={art}>
      <header className="hero">
        {release.artworkUrl ? <img className="hero-art" src={release.artworkUrl} alt={`Cover of ${release.title}`} /> : <div className="hero-art art-fallback" aria-hidden="true" />}
        <div className="stack tight">
          <span className="eyebrow">{KIND[release.kind]}</span>
          <h1>{release.title}</h1>
          <div>
            <Link to={`/artists/${release.artist.slug}`}>{release.artist.name}</Link>
          </div>
          <span className="muted">
            {[release.releaseDate ? formatDate(release.releaseDate) : null, `${release.tracks.length} ${release.tracks.length === 1 ? 'track' : 'tracks'}`, formatDuration(total)]
              .filter(Boolean)
              .join(' · ')}
          </span>
          <GenreLinks ids={release.genres ?? []} label={`Genres of ${release.title}`} />
          <div className="row">
            {release.tracks.length ? <Button label="Play" variant="primary" onClick={() => void player.playQueue(release.tracks, 0)} /> : null}
            {release.tracks.length ? <Button label="Add to queue" onClick={() => player.enqueue(release.tracks)} /> : null}
            {release.tracks.length ? <StartRadioButton seed={`release:${release.id}`} /> : null}
            <ShareButton title={`${release.title} by ${release.artist.name}`} path={releasePath(release.id)} />
          </div>
        </div>
      </header>
      {release.tracks.length ? (
        <TrackList tracks={release.tracks} showIsrc />
      ) : (
        <EmptyState compact title="No tracks available" description="The tracks on this release are not available right now." />
      )}
      {release.upc ? (
        <p className="muted num" style={{ fontSize: 13, margin: 0 }}>
          {barcodeKind(release.upc)} {release.upc}
        </p>
      ) : null}
      <p className="muted" style={{ fontSize: 14 }}>
        Is something here yours and posted without permission? <Link to={`/legal/copyright?release=${release.id}`}>Report it</Link>.
      </p>
    </div>
  )
}

export function ReleasePublic() {
  const { id = '' } = useParams()
  const q = useQuery(`release:${id}`, (signal) => api.release(id, signal))
  return <QueryView query={q}>{(release) => <ReleaseView release={release} />}</QueryView>
}

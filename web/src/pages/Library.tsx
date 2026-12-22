import { useLayoutEffect, useRef, useState, type FormEvent } from 'react'
import { Link, useNavigate, useParams } from 'react-router'
import { api, isApiError, type Page as Cursor } from '../api/client'
import type { List, Playlist, PlaylistItem, PlaylistSummary } from '../api/types'
import { CloseIcon, DownIcon, PauseIcon, PlayIcon, UpIcon } from '../app/icons'
import { ActionError, Page, QueryView, Section, useTitle } from '../app/states'
import { useAction, useQuery } from '../app/useQuery'
import { formatDuration } from '../lib/format'
import { moveItem, nameError, playlistMeta } from '../lib/library'
import { trackPath } from '../lib/share'
import { usePlayer, usePlayerState } from '../player/PlayerContext'
import { TrackActions } from '../player/TrackActions'
import { TrackList, useFullAccess } from '../player/TrackList'
import { Button, ConfirmDialog, Dialog, EmptyState, TextField, useToast } from '../ui'

const PAGE = 50

/** A first page loaded on mount, and later pages added by "Show more". */
function usePaged<I>(key: string, load: (page: Cursor, signal?: AbortSignal) => Promise<List<I>>) {
  const query = useQuery(key, (signal) => load({ limit: PAGE }, signal))
  const [more, setMore] = useState<List<I> | null>(null)
  const [loadingMore, setLoadingMore] = useState(false)
  const items = query.data ? [...query.data.items, ...(more?.items ?? [])] : []
  const next = more ? more.next : (query.data?.next ?? '')
  const loadMore = async () => {
    setLoadingMore(true)
    try {
      const page = await load({ cursor: next, limit: PAGE })
      setMore((m) => ({ items: [...(m?.items ?? []), ...page.items], next: page.next }))
    } finally {
      setLoadingMore(false)
    }
  }
  return { query, items, next, loadMore, loadingMore }
}

/** Up to four covers in a square: four make a grid, fewer show the first. */
export function Mosaic({ urls, className = 'tile-art' }: { urls: string[]; className?: string }) {
  if (urls.length >= 4) {
    return (
      <div className={`${className} mosaic`} aria-hidden="true">
        {urls.slice(0, 4).map((u, i) => (
          <img key={i} src={u} alt="" loading="lazy" />
        ))}
      </div>
    )
  }
  if (urls.length) return <img className={className} src={urls[0]} alt="" loading="lazy" />
  return <div className={`${className} art-fallback`} aria-hidden="true" />
}

function PlaylistTile({ playlist, index }: { playlist: PlaylistSummary; index: number }) {
  return (
    <li style={{ '--i': index } as React.CSSProperties}>
      <Link to={`/library/playlists/${playlist.id}`} className="tile">
        <Mosaic urls={playlist.artworkUrls} />
        <span className="tile-title">{playlist.name}</span>
        <span className="tile-sub">{playlistMeta(playlist.trackCount, playlist.durationMs)}</span>
      </Link>
    </li>
  )
}

/** Asks for a name. Used to make a playlist and to rename one. */
function NameDialog(props: { title: string; initial?: string; submitLabel: string; onClose: () => void; onSubmit: (name: string) => Promise<void> }) {
  const [name, setName] = useState(props.initial ?? '')
  const [tried, setTried] = useState(false)
  const save = useAction(props.onSubmit)
  const error = tried ? nameError(name) : null
  return (
    <Dialog open onClose={props.onClose} title={props.title}>
      <form
        className="stack"
        noValidate
        onSubmit={(e: FormEvent) => {
          e.preventDefault()
          setTried(true)
          if (!nameError(name)) void save.run(name.trim())
        }}
      >
        <TextField label="Name" value={name} onChange={setName} error={error} required autoFocus />
        <ActionError error={isApiError(save.error, 'conflict') ? new Error('You have reached the limit of playlists. Delete one to make another.') : save.error} />
        <div className="row end">
          <Button label="Cancel" onClick={props.onClose} />
          <Button label={props.submitLabel} variant="primary" type="submit" loading={save.pending} />
        </div>
      </form>
    </Dialog>
  )
}

function NewPlaylistDialog({ onClose }: { onClose: () => void }) {
  const navigate = useNavigate()
  return (
    <NameDialog
      title="New playlist"
      submitLabel="Create playlist"
      onClose={onClose}
      onSubmit={async (name) => {
        const p = await api.createPlaylist({ name })
        navigate(`/library/playlists/${p.id}`)
      }}
    />
  )
}

export function Library() {
  const player = usePlayer()
  const [creating, setCreating] = useState(false)
  const playlists = usePaged('library:playlists', api.playlists)
  const favorites = usePaged('library:favorites', api.favorites)
  const newButton = <Button label="New playlist" onClick={() => setCreating(true)} />

  return (
    <Page title="Library" intro="Your favorite tracks and your playlists. Only you can see them." wide>
      <Section title="Playlists" actions={playlists.items.length ? newButton : undefined}>
        <QueryView query={playlists.query} label="Loading playlists">
          {() =>
            playlists.items.length ? (
              <>
                <ul className="grid t-stagger">
                  {playlists.items.map((p, i) => (
                    <PlaylistTile key={p.id} playlist={p} index={i} />
                  ))}
                </ul>
                {playlists.next ? (
                  <div className="row">
                    <Button label="Show more playlists" loading={playlists.loadingMore} onClick={() => void playlists.loadMore()} />
                  </div>
                ) : null}
              </>
            ) : (
              <EmptyState compact title="No playlists yet" description="Make one here, or use “Add to playlist” on any track." actions={<Button label="New playlist" variant="primary" onClick={() => setCreating(true)} />} />
            )
          }
        </QueryView>
      </Section>
      <Section title="Favorites" actions={favorites.items.length ? <Button label="Play all favorites" variant="primary" onClick={() => void player.playQueue(favorites.items, 0)} /> : undefined}>
        <QueryView query={favorites.query} label="Loading favorites">
          {() =>
            favorites.items.length ? (
              <>
                <TrackList tracks={favorites.items} showArtist numbered />
                {favorites.next ? (
                  <div className="row">
                    <Button label="Show more favorites" loading={favorites.loadingMore} onClick={() => void favorites.loadMore()} />
                  </div>
                ) : null}
              </>
            ) : (
              <EmptyState compact title="No favorites yet" description="Choose the heart next to any track to keep it here." actions={<Button label="Browse music" href="/browse" />} />
            )
          }
        </QueryView>
      </Section>
      {creating ? <NewPlaylistDialog onClose={() => setCreating(false)} /> : null}
    </Page>
  )
}

type Focus = { itemId: string; control: 'up' | 'down' | 'remove' } | { heading: true }

function PlaylistView({ playlist, setPlaylist, reload }: { playlist: Playlist; setPlaylist: (p: Playlist) => void; reload: () => void }) {
  useTitle(playlist.name)
  const player = usePlayer()
  const toast = useToast()
  const navigate = useNavigate()
  const full = useFullAccess()
  const currentId = usePlayerState((s) => s.current?.id ?? null)
  const active = usePlayerState((s) => s.status === 'playing' || s.status === 'loading')
  const [renaming, setRenaming] = useState(false)
  const [deleting, setDeleting] = useState(false)
  const [announce, setAnnounce] = useState('')
  const remove = useAction(async () => {
    await api.deletePlaylist(playlist.id)
    toast(`Deleted ${playlist.name}.`)
    navigate('/library')
    return true
  })

  // Changes go to the server one after another, so each sees the order the one before left.
  // Only the newest answer is shown; a failure puts back what was there before it.
  const chain = useRef<Promise<unknown>>(Promise.resolve())
  const seq = useRef(0)
  const latest = useRef(playlist)
  useLayoutEffect(() => {
    latest.current = playlist
  })
  const change = (next: Playlist, send: () => Promise<Playlist>, failure: string) => {
    const before = latest.current
    const mine = ++seq.current
    latest.current = next
    setPlaylist(next)
    const request = chain.current.catch(() => undefined).then(send)
    chain.current = request
    request.then(
      (res) => {
        if (seq.current === mine) setPlaylist(res)
      },
      (e: unknown) => {
        if (seq.current === mine && !isApiError(e, 'invalid')) setPlaylist(before)
        else reload()
        toast(failure, { tone: 'error' })
      },
    )
  }

  // Keyboard focus stays with the item that moved, or goes to a neighbour after a removal.
  const list = useRef<HTMLOListElement>(null)
  const heading = useRef<HTMLHeadingElement>(null)
  const focusNext = useRef<Focus | null>(null)
  useLayoutEffect(() => {
    const f = focusNext.current
    if (!f) return
    focusNext.current = null
    if ('heading' in f) return heading.current?.focus()
    const row = list.current?.querySelector(`[data-item="${f.itemId}"]`)
    const order = f.control === 'up' ? ['up', 'down'] : f.control === 'down' ? ['down', 'up'] : ['remove']
    for (const c of order) {
      const b = row?.querySelector<HTMLButtonElement>(`[data-control="${c}"]`)
      if (b && !b.disabled) return b.focus()
    }
  })

  const items = playlist.items
  const tracks = items.map((i) => i.track)
  const duration = tracks.reduce((a, t) => a + t.durationMs, 0)

  const move = (index: number, delta: number) => {
    const moved = moveItem(items, index, delta)
    if (moved === items) return
    const item = items[index]!
    focusNext.current = { itemId: item.id, control: delta < 0 ? 'up' : 'down' }
    setAnnounce(`Moved ${item.track.title} to position ${index + delta + 1} of ${items.length}.`)
    change({ ...playlist, items: moved }, () => api.reorderPlaylist(playlist.id, moved.map((i) => i.id)), 'The new order could not be saved.')
  }
  const removeItem = (index: number) => {
    const item = items[index]!
    const rest = items.filter((i) => i.id !== item.id)
    const neighbour = items[index + 1] ?? items[index - 1]
    focusNext.current = neighbour ? { itemId: neighbour.id, control: 'remove' } : { heading: true }
    setAnnounce(`Removed ${item.track.title}.`)
    change(
      { ...playlist, items: rest, trackCount: rest.length, durationMs: rest.reduce((a, i) => a + i.track.durationMs, 0) },
      () => api.removeFromPlaylist(playlist.id, item.id),
      `${item.track.title} could not be removed.`,
    )
  }

  return (
    <div className="page">
      <header className="hero">
        <Mosaic urls={playlist.artworkUrls} className="hero-art" />
        <div className="stack tight">
          <span className="eyebrow">Playlist</span>
          <h1 ref={heading} tabIndex={-1}>{playlist.name}</h1>
          <span className="muted">{playlistMeta(items.length, duration)}</span>
          <div className="row">
            {items.length ? <Button label="Play all" variant="primary" onClick={() => void player.playQueue(tracks, 0)} /> : null}
            <Button label="Rename" onClick={() => setRenaming(true)} />
            <Button label="Delete playlist" variant="ghost" onClick={() => setDeleting(true)} />
          </div>
        </div>
      </header>
      <p className="sr-only" role="status" aria-live="polite">{announce}</p>
      {items.length ? (
        <ol ref={list} className="tracks has-actions playlist-items">
          {items.map((item: PlaylistItem, i) => {
            const t = item.track
            const isCurrent = t.id === currentId
            const playing = isCurrent && active
            const verb = playing ? 'Pause' : full(t) ? 'Play' : 'Play preview of'
            return (
              <li key={item.id} data-item={item.id} className={isCurrent ? 'track playlist-item is-current' : 'track playlist-item'}>
                <button
                  type="button"
                  className="icon-button track-play"
                  aria-label={`${verb} ${t.title}`}
                  onClick={() => (isCurrent ? player.toggle() : void player.playQueue(tracks, i))}
                >
                  {playing ? <PauseIcon /> : <PlayIcon />}
                </button>
                <span className="track-pos" aria-hidden="true">{i + 1}</span>
                <span className="track-title">
                  <Link className="track-link" to={trackPath(t.id)}>{t.title}</Link>
                  <span className="muted"> · {t.artist.name}</span>
                </span>
                <span className="track-time">{formatDuration(t.durationMs)}</span>
                <span className="track-actions">
                  <TrackActions track={t} />
                  <button type="button" className="icon-button" data-control="up" aria-label={`Move ${t.title} up`} disabled={i === 0} onClick={() => move(i, -1)}>
                    <UpIcon />
                  </button>
                  <button type="button" className="icon-button" data-control="down" aria-label={`Move ${t.title} down`} disabled={i === items.length - 1} onClick={() => move(i, 1)}>
                    <DownIcon />
                  </button>
                  <button type="button" className="icon-button" data-control="remove" aria-label={`Remove ${t.title} from this playlist`} onClick={() => removeItem(i)}>
                    <CloseIcon />
                  </button>
                </span>
              </li>
            )
          })}
        </ol>
      ) : (
        <EmptyState compact title="This playlist is empty" description="Use “Add to playlist” on any track to put it here." actions={<Button label="Browse music" href="/browse" />} />
      )}
      {renaming ? (
        <NameDialog
          title="Rename playlist"
          initial={playlist.name}
          submitLabel="Save"
          onClose={() => setRenaming(false)}
          onSubmit={async (name) => {
            const p = await api.renamePlaylist(playlist.id, name)
            // Answers to earlier changes would bring back the old name.
            seq.current++
            latest.current = p
            setPlaylist(p)
            setRenaming(false)
            toast('Playlist renamed.')
          }}
        />
      ) : null}
      <ConfirmDialog
        open={deleting}
        onClose={() => setDeleting(false)}
        title={`Delete ${playlist.name}?`}
        description="The playlist is deleted for good. The tracks stay on the site and in your favorites."
        confirmLabel="Delete playlist"
        destructive
        loading={remove.pending}
        onConfirm={async () => {
          if (!(await remove.run())) setDeleting(false)
        }}
      />
      <ActionError error={remove.error} />
    </div>
  )
}

export function PlaylistPage() {
  const { id = '' } = useParams()
  const q = useQuery(`playlist:${id}`, (signal) => api.playlist(id, signal))
  return <QueryView query={q}>{(p) => <PlaylistView playlist={p} setPlaylist={q.setData} reload={q.reload} />}</QueryView>
}

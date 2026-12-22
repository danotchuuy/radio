import { useState, type FormEvent } from 'react'
import { api, isApiError } from '../api/client'
import type { PlaylistSummary, Track } from '../api/types'
import { useFavorites } from '../app/favorites'
import { HeartIcon, PlaylistAddIcon } from '../app/icons'
import { ShareButton } from '../app/share'
import { ActionError, Loading } from '../app/states'
import { useAction, useQuery } from '../app/useQuery'
import { nameError, playlistMeta } from '../lib/library'
import { trackPath } from '../lib/share'
import { Button, Dialog, TextField, useToast } from '../ui'
import { StartRadioIconButton } from './Station'

/** The heart that marks a track as a favorite. Renders nothing for visitors. */
export function FavoriteButton({ track }: { track: Track }) {
  const fav = useFavorites()
  if (!fav.enabled) return null
  const on = fav.ids.has(track.id)
  return (
    <button
      type="button"
      className={on ? 'icon-button heart is-on' : 'icon-button heart'}
      aria-label={on ? `Remove ${track.title} from favorites` : `Add ${track.title} to favorites`}
      aria-pressed={on}
      onClick={() => fav.toggle(track)}
    >
      <HeartIcon filled={on} />
    </button>
  )
}

/** Every one of the person's playlists, following the cursor to the end. */
async function allPlaylists(signal: AbortSignal): Promise<PlaylistSummary[]> {
  const items: PlaylistSummary[] = []
  let cursor: string | undefined
  do {
    const page = await api.playlists({ cursor, limit: 200 }, signal)
    items.push(...page.items)
    cursor = page.next || undefined
  } while (cursor)
  return items
}

function addError(e: unknown): unknown {
  if (isApiError(e, 'conflict')) return new Error('This playlist is full. Remove some tracks or use another playlist.')
  if (isApiError(e, 'invalid')) return new Error('This track is no longer available.')
  return e
}

function createError(e: unknown): unknown {
  if (isApiError(e, 'conflict')) return new Error('You have reached the limit of playlists. Delete one to make another.')
  return e
}

/** Picks one of the person's playlists, or makes a new one, for a track. */
export function AddToPlaylistDialog({ track, onClose }: { track: Track; onClose: () => void }) {
  const toast = useToast()
  const lists = useQuery('playlists:all', allPlaylists)
  const [creating, setCreating] = useState(false)
  const [name, setName] = useState('')
  const [tried, setTried] = useState(false)
  const add = useAction(async (p: PlaylistSummary) => {
    await api.addToPlaylist(p.id, [track.id])
    toast(`Added ${track.title} to ${p.name}.`)
    onClose()
  })
  const create = useAction(async () => {
    const p = await api.createPlaylist({ name: name.trim(), trackIds: [track.id] })
    toast(`Made the playlist ${p.name} with ${track.title}.`)
    onClose()
  })
  const error = name.trim() || tried ? nameError(name) : null
  const showForm = creating || lists.data?.length === 0

  return (
    <Dialog open onClose={onClose} title="Add to playlist" subtitle={track.title}>
      {lists.data ? (
        lists.data.length ? (
          <ul className="picker" aria-label="Your playlists">
            {lists.data.map((p) => (
              <li key={p.id}>
                <button type="button" className="picker-item" disabled={add.pending || create.pending} onClick={() => void add.run(p)}>
                  <span className="picker-name">{p.name}</span>
                  <span className="muted">{playlistMeta(p.trackCount, p.durationMs)}</span>
                </button>
              </li>
            ))}
          </ul>
        ) : (
          <p className="muted" style={{ margin: 0 }}>You have no playlists yet. Name one to start it with this track.</p>
        )
      ) : lists.error ? (
        <ActionError error={lists.error} />
      ) : (
        <Loading label="Loading your playlists" />
      )}
      <ActionError error={addError(add.error)} />
      {showForm ? (
        <form
          className="stack"
          noValidate
          onSubmit={(e: FormEvent) => {
            e.preventDefault()
            setTried(true)
            if (!nameError(name)) void create.run()
          }}
        >
          <TextField label="New playlist name" value={name} onChange={setName} error={error} required autoFocus />
          <ActionError error={createError(create.error)} />
          <div className="row end">
            <Button label="Cancel" onClick={onClose} />
            <Button label="Create playlist" variant="primary" type="submit" loading={create.pending} />
          </div>
        </form>
      ) : (
        <div className="row between">
          <Button label="New playlist…" onClick={() => setCreating(true)} disabled={!lists.data} />
          <Button label="Cancel" onClick={onClose} />
        </div>
      )}
    </Dialog>
  )
}

/** A row's "Start radio" and Share buttons, and for signed-in people its heart and "Add to playlist" button. */
export function TrackActions({ track, share = true, radio = true }: { track: Track; share?: boolean; radio?: boolean }) {
  const fav = useFavorites()
  const [adding, setAdding] = useState(false)
  if (!fav.enabled && !share && !radio) return null
  return (
    <span className="track-actions">
      {radio ? <StartRadioIconButton track={track} /> : null}
      {fav.enabled ? (
        <>
          <FavoriteButton track={track} />
          <button type="button" className="icon-button" aria-label={`Add ${track.title} to a playlist`} aria-haspopup="dialog" onClick={() => setAdding(true)}>
            <PlaylistAddIcon />
          </button>
        </>
      ) : null}
      {/* Phones have little room on a row; the track's page, which the title links to, has Share too. */}
      {share ? (
        <span className="track-share">
          <ShareButton icon title={`${track.title} — ${track.artist.name}`} name={track.title} path={trackPath(track.id)} />
        </span>
      ) : null}
      {adding ? <AddToPlaylistDialog track={track} onClose={() => setAdding(false)} /> : null}
    </span>
  )
}

import { useEffect, useRef, useState } from 'react'
import { NavLink } from 'react-router'
import { api } from '../../api/client'
import type { Track, TrackStatus, TwitchTier, UploadLink } from '../../api/types'
import { putFile, type UploadHandle } from '../../api/upload'
import { isApiError } from '../../api/client'
import { errorMessage } from '../../app/states'
import { Badge, type Tone } from '../../ui'

export function ArtistNav() {
  return (
    <nav className="subnav" aria-label="Artist">
      <NavLink end to="/artist" className="nav-link">Dashboard</NavLink>
      <NavLink to="/artist/releases" className="nav-link">Music</NavLink>
      <NavLink to="/artist/profile" className="nav-link">Profile</NavLink>
      <NavLink to="/artist/payouts" className="nav-link">Payouts</NavLink>
      <NavLink to="/artist/access" className="nav-link">Access</NavLink>
      <NavLink to="/artist/takedowns" className="nav-link">Takedowns</NavLink>
    </nav>
  )
}

/** A Twitch tier as a Select value. */
export type TierValue = '1' | '2' | '3'
export const TWITCH_TIERS: { value: TierValue; label: string }[] = [
  { value: '1', label: 'Tier 1' },
  { value: '2', label: 'Tier 2' },
  { value: '3', label: 'Tier 3' },
]
export const tierOf = (v: TierValue) => Number(v) as TwitchTier

const TRACK_STATUS: Record<TrackStatus, { label: string; tone: Tone }> = {
  pending_upload: { label: 'Needs audio', tone: 'neutral' },
  processing: { label: 'Converting', tone: 'info' },
  live: { label: 'Live', tone: 'success' },
  failed: { label: 'Conversion failed', tone: 'error' },
  taken_down: { label: 'Taken down', tone: 'warning' },
  held: { label: 'Held for review', tone: 'warning' },
}

export function TrackStatusBadge({ status }: { status: TrackStatus }) {
  const s = TRACK_STATUS[status] ?? { label: status, tone: 'neutral' as const }
  return <Badge tone={s.tone}>{s.label}</Badge>
}

export type UploadState =
  | { phase: 'idle' }
  | { phase: 'checking' }
  | { phase: 'uploading'; fraction: number }
  | { phase: 'finishing' }
  | { phase: 'done' }
  | { phase: 'error'; message: string; refused?: boolean }

/**
 * Sends one file through a one-time upload link: ask for the link, PUT the file straight to
 * storage with progress, then tell the caller. Cancels the transfer if the screen goes away.
 * `check`, when given, runs first: a message from it refuses the file before any link is asked for.
 */
export function useUpload<L extends UploadLink>(requestLink: (file: File) => Promise<L>, onUploaded: (link: L) => Promise<void>, check?: (file: File) => Promise<string | null>) {
  const [state, setState] = useState<UploadState>({ phase: 'idle' })
  const handle = useRef<UploadHandle | null>(null)
  const alive = useRef(true)
  useEffect(() => {
    alive.current = true
    return () => {
      alive.current = false
      handle.current?.abort()
    }
  }, [])
  const set = (s: UploadState) => {
    if (alive.current) setState(s)
  }

  const start = async (file: File) => {
    if (check) {
      set({ phase: 'checking' })
      const problem = await check(file)
      if (problem) return set({ phase: 'error', message: problem, refused: true })
    }
    set({ phase: 'uploading', fraction: 0 })
    try {
      const link = await requestLink(file)
      const h = putFile(link, file, (fraction) => set({ phase: 'uploading', fraction }))
      handle.current = h
      await h.done
      handle.current = null
      set({ phase: 'finishing' })
      await onUploaded(link)
      set({ phase: 'done' })
    } catch (e) {
      handle.current = null
      if (e instanceof DOMException && e.name === 'AbortError') return set({ phase: 'idle' })
      const message =
        isApiError(e) && e.status === 503
          ? 'Uploads are not set up yet. Try again later.'
          : isApiError(e, 'conflict')
            ? 'This track has been taken down, so it cannot take a new file.'
            : isApiError(e, 'not_found')
              ? 'This item has been withdrawn, so it cannot take a new file.'
              : errorMessage(e)
      set({ phase: 'error', message })
    }
  }
  const cancel = () => handle.current?.abort()
  return { state, start, cancel, reset: () => set({ phase: 'idle' }) }
}

/** Re-reads a track every few seconds while it is being converted, until it is live, held or has failed. */
export function useTrackPolling(track: Track, onChange: (t: Track) => void, intervalMs = 3000): void {
  const cb = useRef(onChange)
  useEffect(() => {
    cb.current = onChange
  })
  const { id, status } = track
  useEffect(() => {
    if (status !== 'processing') return
    let stop = false
    let timer: ReturnType<typeof setTimeout>
    const tick = async () => {
      try {
        const next = await api.myTrack(id)
        if (stop) return
        if (next.status !== 'processing') return cb.current(next)
      } catch {
        // Keep polling: a failed read says nothing about the conversion.
      }
      if (!stop) timer = setTimeout(() => void tick(), intervalMs)
    }
    timer = setTimeout(() => void tick(), intervalMs)
    return () => {
      stop = true
      clearTimeout(timer)
    }
  }, [id, status, intervalMs])
}

export const AUDIO_ACCEPT = 'audio/wav,audio/x-wav,audio/flac,audio/x-flac,audio/aiff,audio/x-aiff,audio/mpeg,audio/mp4,audio/ogg,.wav,.flac,.aif,.aiff,.mp3,.m4a,.ogg'
export const IMAGE_ACCEPT = 'image/jpeg,image/png,image/webp'

export function contentTypeOf(file: File, fallback: string): string {
  return file.type || fallback
}

import { useState } from 'react'
import { isApiError } from '../api/client'
import type { StationSeed, Track } from '../api/types'
import { RadioIcon } from '../app/icons'
import { errorMessage } from '../app/states'
import { Button, useToast } from '../ui'
import { usePlayer } from './PlayerContext'

function stationError(e: unknown): string {
  if (isApiError(e, 'not_found')) return 'This station is not available.'
  return `The station could not start. ${errorMessage(e)}`
}

/** Starts a station, saying so in a toast when it cannot. `pending` while the first batch loads. */
export function useStartStation() {
  const player = usePlayer()
  const toast = useToast()
  const [pending, setPending] = useState(false)
  const start = async (seed: StationSeed, track?: Track) => {
    setPending(true)
    try {
      await player.startStation(seed, { track })
    } catch (e) {
      toast(stationError(e), { tone: 'error' })
    } finally {
      setPending(false)
    }
  }
  return { start, pending }
}

/** A labelled "Start radio" button for a page's header. */
export function StartRadioButton({ seed, track, label = 'Start radio', size }: { seed: StationSeed; track?: Track; label?: string; size?: 'sm' | 'md' | 'lg' }) {
  const { start, pending } = useStartStation()
  return <Button label={label} icon={<RadioIcon />} size={size} loading={pending} onClick={() => void start(seed, track)} />
}

/** The icon button on a track row. */
export function StartRadioIconButton({ track }: { track: Track }) {
  const { start, pending } = useStartStation()
  return (
    <button type="button" className="icon-button" aria-label={`Start radio from ${track.title}`} title="Start radio" aria-busy={pending} disabled={pending} onClick={() => void start(`track:${track.id}`, track)}>
      <RadioIcon />
    </button>
  )
}

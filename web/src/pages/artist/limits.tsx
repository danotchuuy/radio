import { createContext, useContext, type ReactNode } from 'react'
import { api } from '../../api/client'
import type { UploadLimits } from '../../api/types'
import { ErrorView } from '../../app/states'
import { useQuery, type Query } from '../../app/useQuery'
import { formatBytes, freeBytes, minutesText, storageFraction, storageGrowthText } from '../../lib/limits'
import { Notice, Progress } from '../../ui'

const LimitsContext = createContext<Query<UploadLimits> | null>(null)

/**
 * Loads the artist's upload limits once for a page, so the meter and every track row agree and
 * an upload or a deletion can refresh them all.
 */
export function UploadLimitsProvider({ children }: { children: ReactNode }) {
  const q = useQuery('artist-limits', (signal) => api.artistLimits(signal))
  return <LimitsContext.Provider value={q}>{children}</LimitsContext.Provider>
}

/** The page's limits query; null outside a provider (then nothing is checked before upload). */
export const useUploadLimits = () => useContext(LimitsContext)

const tracksTodayText = (l: UploadLimits) =>
  l.tracksPerDay === 0 ? 'None allowed right now' : `${l.tracksToday.toLocaleString('en-US')} of ${l.tracksPerDay.toLocaleString('en-US')}`

/** Storage used against the allowance, how it grows, and the limits on each upload. */
export function StorageMeter({ compact = false }: { compact?: boolean }) {
  const q = useUploadLimits()
  if (!q) return null
  const l = q.data
  if (!l) return q.error && !compact ? <ErrorView error={q.error} retry={q.reload} /> : null
  const full = l.usedBytes >= l.storageBytes
  const usedText = `${formatBytes(l.usedBytes)} of ${formatBytes(l.storageBytes)} used`
  if (compact) {
    return (
      <p className="muted limits-line" aria-label="Storage and upload limits">
        Storage: {usedText}{full ? ' (full)' : ''} · Files up to {formatBytes(l.maxFileBytes)} and {minutesText(l.maxMinutes)}
      </p>
    )
  }
  return (
    <div className="stack limits" aria-label="Storage and upload limits" role="group">
      <div className="stack tight">
        <Progress label="Storage used" value={storageFraction(l.usedBytes, l.storageBytes)} tone={full ? 'error' : 'accent'} />
        <div className="limits-usage">
          <strong className="num">{usedText}</strong>
          <span className="muted num">{full ? 'No space left' : `${formatBytes(freeBytes(l))} free`}</span>
        </div>
        <span className="muted limits-note">
          Counts each track’s original file and its streaming copies. Images don’t count. {storageGrowthText(l)}
        </span>
        {l.unmeasured > 0 ? (
          <span className="muted limits-note">
            {l.unmeasured === 1 ? 'One older file is' : `${l.unmeasured.toLocaleString('en-US')} older files are`} still being measured and will be counted soon.
          </span>
        ) : null}
      </div>
      {full ? (
        <Notice tone="warning" title="Your storage is full">
          Delete tracks you no longer need to make room. Nothing you have published is removed.
        </Notice>
      ) : null}
      <div className="stats">
        <div className="stat">
          <div className="stat-label">Largest file</div>
          <div className="stat-value">{formatBytes(l.maxFileBytes)}</div>
        </div>
        <div className="stat">
          <div className="stat-label">Longest track</div>
          <div className="stat-value">{minutesText(l.maxMinutes)}</div>
        </div>
        <div className="stat">
          <div className="stat-label">New tracks today</div>
          <div className="stat-value num">{tracksTodayText(l)}</div>
          <div className="stat-note">Resets at midnight UTC</div>
        </div>
      </div>
    </div>
  )
}

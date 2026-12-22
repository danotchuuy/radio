import type { UploadLimits } from '../api/types'
import { formatDuration } from './format'

const MB = 1 << 20

/**
 * A size the way people read storage: `1.5 GB`, `420 MB`, `12 KB`. The same rules as the
 * server's messages (internal/media/limits.go humanBytes), so the two never disagree.
 */
export function formatBytes(n: number): string {
  if (!Number.isFinite(n) || n < 0) n = 0
  if (n >= 1000 * MB) return `${(n / (1024 * MB)).toFixed(1).replace(/\.0$/, '')} GB`
  if (n >= MB) return `${Math.floor((n + MB / 2) / MB)} MB`
  if (n >= 1024) return `${Math.floor((n + 512) / 1024)} KB`
  return `${n} bytes`
}

/** `1` → `1 minute`, `20` → `20 minutes`. */
export const minutesText = (n: number) => `${n.toLocaleString('en-US')} ${n === 1 ? 'minute' : 'minutes'}`

/** The server's own message for a file over the size limit, or null when it fits. */
export function fileSizeProblem(sizeBytes: number, maxFileBytes: number): string | null {
  return sizeBytes > maxFileBytes ? `That file is too large: the limit is ${formatBytes(maxFileBytes)}.` : null
}

/**
 * Why a track of this length would be refused, or null when it is within the limit. The
 * server refuses anything longer than the limit at conversion, so a track of exactly the limit
 * passes here too.
 */
export function durationProblem(seconds: number | null, maxMinutes: number): string | null {
  if (seconds === null || !Number.isFinite(seconds) || seconds <= maxMinutes * 60) return null
  return `That track is ${formatDuration(seconds * 1000)} long, and the limit is ${minutesText(maxMinutes)}. Upload a shorter file.`
}

/** Share of the allowance in use, 0 to 1 (more than 1 is shown as full). */
export function storageFraction(used: number, allowed: number): number {
  if (allowed <= 0) return used > 0 ? 1 : 0
  return Math.min(Math.max(used / allowed, 0), 1)
}

/** What the meter says under the bar about how storage grows. */
export function storageGrowthText(l: Pick<UploadLimits, 'storageSet' | 'countedPlays' | 'nextStepPlays' | 'nextStepBytes'>): string {
  if (l.storageSet) return 'Your storage was set by the site’s team.'
  if (l.nextStepPlays === null || l.nextStepBytes === null) return 'Your storage has grown as far as plays can take it.'
  const toGo = Math.max(l.nextStepPlays - l.countedPlays, 0)
  return `Storage grows as members listen: at ${l.nextStepPlays.toLocaleString('en-US')} counted plays by paying members (${toGo.toLocaleString('en-US')} to go) it becomes ${formatBytes(l.nextStepBytes)}.`
}

/** Free space left, never below zero. */
export const freeBytes = (l: Pick<UploadLimits, 'storageBytes' | 'usedBytes'>) => Math.max(l.storageBytes - l.usedBytes, 0)

/**
 * The checks made before asking for an upload link: the size, then the length when the browser
 * can read it (`readDuration`, normally `readAudioDuration` from ./audioDuration). Resolves the
 * message to show, or null to go ahead.
 */
export async function checkAudioFile<F extends { size: number }>(file: F, limits: Pick<UploadLimits, 'maxFileBytes' | 'maxMinutes'>, readDuration: (file: F) => Promise<number | null>): Promise<string | null> {
  const size = fileSizeProblem(file.size, limits.maxFileBytes)
  if (size) return size
  return durationProblem(await readDuration(file), limits.maxMinutes)
}

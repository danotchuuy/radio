import { describe, expect, it } from 'vitest'
import { checkAudioFile, durationProblem, fileSizeProblem, formatBytes, freeBytes, minutesText, storageFraction, storageGrowthText } from './limits'

const MB = 1 << 20

describe('formatBytes', () => {
  it('follows the server’s rules', () => {
    expect(formatBytes(0)).toBe('0 bytes')
    expect(formatBytes(1023)).toBe('1023 bytes')
    expect(formatBytes(1024)).toBe('1 KB')
    expect(formatBytes(1536)).toBe('2 KB')
    expect(formatBytes(MB)).toBe('1 MB')
    expect(formatBytes(420 * MB)).toBe('420 MB')
    expect(formatBytes(999 * MB)).toBe('999 MB')
    expect(formatBytes(1000 * MB)).toBe('1 GB')
    expect(formatBytes(1024 * MB)).toBe('1 GB')
    expect(formatBytes(1536 * MB)).toBe('1.5 GB')
    expect(formatBytes(2048 * MB)).toBe('2 GB')
    expect(formatBytes(51200 * MB)).toBe('50 GB')
  })
  it('treats nonsense as nothing', () => {
    expect(formatBytes(-5)).toBe('0 bytes')
    expect(formatBytes(Number.NaN)).toBe('0 bytes')
  })
})

describe('limit messages', () => {
  it('refuses a file over the size limit with the server’s wording', () => {
    expect(fileSizeProblem(500 * MB, 500 * MB)).toBeNull()
    expect(fileSizeProblem(500 * MB + 1, 500 * MB)).toBe('That file is too large: the limit is 500 MB.')
  })
  it('refuses a track longer than the limit, and lets an unknown length through', () => {
    expect(durationProblem(20 * 60, 20)).toBeNull()
    expect(durationProblem(null, 20)).toBeNull()
    expect(durationProblem(Number.POSITIVE_INFINITY, 20)).toBeNull()
    expect(durationProblem(20 * 60 + 1, 20)).toBe('That track is 20:01 long, and the limit is 20 minutes. Upload a shorter file.')
    expect(durationProblem(180, 1)).toBe('That track is 3:00 long, and the limit is 1 minute. Upload a shorter file.')
  })
  it('names minutes', () => {
    expect(minutesText(1)).toBe('1 minute')
    expect(minutesText(600)).toBe('600 minutes')
  })
})

describe('checkAudioFile', () => {
  const limits = { maxFileBytes: 5 * MB, maxMinutes: 2 }
  const file = (size: number) => new File([new Uint8Array(size)], 'a.wav', { type: 'audio/wav' })
  it('checks the size first, without reading the length', async () => {
    let read = false
    const msg = await checkAudioFile(file(5 * MB + 1), limits, async () => ((read = true), 10))
    expect(msg).toBe('That file is too large: the limit is 5 MB.')
    expect(read).toBe(false)
  })
  it('then the length when the browser can tell', async () => {
    expect(await checkAudioFile(file(10), limits, async () => 121)).toMatch(/^That track is 2:01 long/)
    expect(await checkAudioFile(file(10), limits, async () => 120)).toBeNull()
    expect(await checkAudioFile(file(10), limits, async () => null)).toBeNull()
  })
})

describe('storage', () => {
  it('measures the share used, capped at full', () => {
    expect(storageFraction(0, 100)).toBe(0)
    expect(storageFraction(50, 100)).toBe(0.5)
    expect(storageFraction(150, 100)).toBe(1)
    expect(storageFraction(0, 0)).toBe(0)
    expect(storageFraction(1, 0)).toBe(1)
    expect(freeBytes({ storageBytes: 100, usedBytes: 150 })).toBe(0)
  })
  it('explains how the allowance grows', () => {
    expect(storageGrowthText({ storageSet: false, countedPlays: 1450, nextStepPlays: 2000, nextStepBytes: 4096 * MB })).toBe(
      'Storage grows as members listen: at 2,000 counted plays by paying members (550 to go) it becomes 4 GB.',
    )
    expect(storageGrowthText({ storageSet: true, countedPlays: 0, nextStepPlays: null, nextStepBytes: null })).toMatch(/set by the site/)
    expect(storageGrowthText({ storageSet: false, countedPlays: 90_000, nextStepPlays: null, nextStepBytes: null })).toMatch(/as far as plays/)
  })
})

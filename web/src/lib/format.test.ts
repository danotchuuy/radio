import { describe, expect, it } from 'vitest'
import { addMonths, currentMonth, formatDate, formatDuration, formatListening, formatMoney, formatMonth, slugify } from './format'
import { breakdown, splitByListening } from './split'

describe('formatMoney', () => {
  it('formats cents in the given currency', () => {
    expect(formatMoney(500, 'USD', 'en-US')).toBe('$5.00')
    expect(formatMoney(387, 'usd', 'en-US')).toBe('$3.87')
    expect(formatMoney(0, 'USD', 'en-US')).toBe('$0.00')
    expect(formatMoney(123456, 'USD', 'en-US')).toBe('$1,234.56')
    expect(formatMoney(-45, 'USD', 'en-US')).toBe('-$0.45')
    expect(formatMoney(1050, 'EUR', 'en-IE')).toBe('€10.50')
    expect(formatMoney(999, 'GBP', 'en-GB')).toBe('£9.99')
  })
  it('respects currencies without minor units', () => {
    expect(formatMoney(500, 'JPY', 'en-US')).toBe('¥500')
  })
  it('does not throw on an unknown currency code', () => {
    expect(formatMoney(500, 'not a code', 'en-US')).toBe('5.00 NOT A CODE')
  })
})

describe('time and dates', () => {
  it('formats durations', () => {
    expect(formatDuration(0)).toBe('0:00')
    expect(formatDuration(185_000)).toBe('3:05')
    expect(formatDuration(3_723_000)).toBe('1:02:03')
    expect(formatDuration(Number.NaN)).toBe('0:00')
  })
  it('formats listening time', () => {
    expect(formatListening(0)).toBe('0 min')
    expect(formatListening(45)).toBe('under 1 min')
    expect(formatListening(5400)).toBe('1 h 30 min')
    expect(formatListening(7200)).toBe('2 h')
  })
  it('handles months in UTC', () => {
    expect(formatMonth('2026-11', 'en-US')).toBe('November 2026')
    expect(addMonths('2026-01', -1)).toBe('2025-12')
    expect(addMonths('2026-12', 1)).toBe('2027-01')
    expect(currentMonth(new Date('2026-12-31T23:59:59Z'))).toBe('2026-12')
  })
  it('shows a release date as the calendar day it names, in any time zone', () => {
    expect(formatDate('2026-03-01', 'en-US')).toBe('Mar 1, 2026')
    expect(formatDate(null)).toBe('—')
  })
  it('makes page addresses from names', () => {
    expect(slugify('Inès Moreau & The Band!')).toBe('ines-moreau-the-band')
  })
})

describe('the per-member split', () => {
  it('reproduces the worked example from the design', () => {
    expect(breakdown(500)).toEqual({ feeCents: 500, processingCents: 45, afterProcessingCents: 455, siteShareCents: 68, distributedCents: 387 })
    expect(splitByListening(387, [6 * 3600, 2 * 3600])).toEqual([290, 97])
  })
  it('accounts for every cent, giving the remainder to the most-played artist', () => {
    const shares = splitByListening(100, [1, 1, 1])
    expect(shares.reduce((a, b) => a + b, 0)).toBe(100)
    expect(splitByListening(387, [8 * 3600, 0])).toEqual([387, 0])
    expect(splitByListening(387, [0, 0])).toEqual([0, 0])
    for (const secs of [[5, 3, 2], [7, 7, 7, 7], [1, 999], [333, 333, 334]]) {
      expect(splitByListening(387, secs).reduce((a, b) => a + b, 0)).toBe(387)
    }
  })
  it('never lets processing exceed the subscription', () => {
    expect(breakdown(20).distributedCents).toBe(0)
  })
})

describe('readableOn', () => {
  it('picks the text colour with the better contrast on an accent colour', async () => {
    const { readableOn } = await import('../app/site')
    expect(readableOn('#3b6fd4')).toBe('#ffffff')
    expect(readableOn('#111')).toBe('#ffffff')
    expect(readableOn('#ffd400')).toBe('#000000')
    expect(readableOn('#fff')).toBe('#000000')
  })
})

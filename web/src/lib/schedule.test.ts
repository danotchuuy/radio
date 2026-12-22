import { describe, expect, it } from 'vitest'
import { defaultScheduleInput, formatSchedule, formatScheduleShort, fromLocalInput, scheduleProblem, toLocalInput, zoneLabel } from './schedule'

describe('local input and UTC', () => {
  it('reads a local time in a time zone ahead of UTC', () => {
    expect(fromLocalInput('2027-03-14T18:00', 'Asia/Tokyo')).toBe('2027-03-14T09:00:00Z')
    expect(toLocalInput('2027-03-14T09:00:00Z', 'Asia/Tokyo')).toBe('2027-03-14T18:00')
  })
  it('reads a local time behind UTC, crossing a day', () => {
    expect(fromLocalInput('2027-03-14T20:30', 'America/Los_Angeles')).toBe('2027-03-15T03:30:00Z')
    expect(toLocalInput('2027-03-15T03:30:00Z', 'America/Los_Angeles')).toBe('2027-03-14T20:30')
  })
  it('keeps zones with half and quarter hours', () => {
    expect(fromLocalInput('2027-01-10T12:00', 'Asia/Kathmandu')).toBe('2027-01-10T06:15:00Z')
    expect(fromLocalInput('2027-01-10T12:00', 'Asia/Kolkata')).toBe('2027-01-10T06:30:00Z')
  })
  it('uses summer time after the clocks go forward', () => {
    // London goes from GMT to BST at 01:00 UTC on 28 March 2027.
    expect(fromLocalInput('2027-03-27T18:00', 'Europe/London')).toBe('2027-03-27T18:00:00Z')
    expect(fromLocalInput('2027-03-28T18:00', 'Europe/London')).toBe('2027-03-28T17:00:00Z')
    expect(fromLocalInput('2027-03-28T03:00', 'Europe/London')).toBe('2027-03-28T02:00:00Z')
  })
  it('refuses a time the clocks skip', () => {
    expect(fromLocalInput('2027-03-28T01:30', 'Europe/London')).toBeNull()
    expect(fromLocalInput('2027-03-14T02:30', 'America/New_York')).toBeNull()
    expect(scheduleProblem('2027-03-14T02:30', 'America/New_York', Date.parse('2027-01-01T00:00:00Z'))).toMatch(/clocks change/)
  })
  it('takes the first of a time that happens twice', () => {
    // New York goes back from EDT to EST at 06:00 UTC on 7 November 2027: 01:30 happens twice.
    expect(fromLocalInput('2027-11-07T01:30', 'America/New_York')).toBe('2027-11-07T05:30:00Z')
    expect(toLocalInput('2027-11-07T06:30:00Z', 'America/New_York')).toBe('2027-11-07T01:30')
  })
  it('round-trips across a whole year', () => {
    for (let ms = Date.parse('2027-01-01T00:00:00Z'); ms < Date.parse('2028-01-01T00:00:00Z'); ms += 7 * 3_600_000 + 60_000) {
      const iso = new Date(ms).toISOString().replace('.000Z', 'Z')
      const local = toLocalInput(iso, 'Australia/Sydney')
      expect(toLocalInput(fromLocalInput(local, 'Australia/Sydney')!, 'Australia/Sydney')).toBe(local)
    }
  })
  it('refuses what is not a date and time', () => {
    expect(fromLocalInput('', 'UTC')).toBeNull()
    expect(fromLocalInput('2027-02-30T10:00', 'UTC')).toBeNull()
    expect(fromLocalInput('2027-03-14 18:00', 'UTC')).toBeNull()
    expect(fromLocalInput('2027-03-14T24:00', 'UTC')).toBeNull()
    expect(toLocalInput('soon', 'UTC')).toBe('')
  })
})

describe('scheduleProblem', () => {
  const now = Date.parse('2027-03-01T12:00:00Z')
  it('accepts a time ahead, within a year', () => {
    expect(scheduleProblem('2027-03-14T18:00', 'Europe/Paris', now)).toBeNull()
    expect(scheduleProblem('2028-02-28T12:00', 'UTC', now)).toBeNull()
  })
  it('asks for a time in the future', () => {
    expect(scheduleProblem('2027-03-01T12:00', 'UTC', now)).toBe('Choose a time in the future.')
    expect(scheduleProblem('2027-02-01T12:00', 'UTC', now)).toBe('Choose a time in the future.')
    // 12:30 in Paris is 11:30 UTC: already past.
    expect(scheduleProblem('2027-03-01T12:30', 'Europe/Paris', now)).toBe('Choose a time in the future.')
  })
  it('allows at most a year ahead', () => {
    expect(scheduleProblem('2028-03-01T12:01', 'UTC', now)).toBe('You can schedule a release at most a year ahead.')
  })
  it('asks for a value', () => {
    expect(scheduleProblem('', 'UTC', now)).toBe('Choose a date and a time.')
  })
})

describe('formatting', () => {
  const iso = '2027-03-14T18:00:00Z'
  it('writes the day and time in the locale and zone', () => {
    expect(formatSchedule(iso, { locale: 'en-GB', timeZone: 'UTC' })).toMatch(/^Sunday,? 14 March 2027 at 18:00$/)
    expect(formatSchedule(iso, { locale: 'en-GB', timeZone: 'Asia/Tokyo' })).toMatch(/^Monday,? 15 March 2027 at 03:00$/)
    expect(formatSchedule(iso, { locale: 'en-US', timeZone: 'America/New_York' })).toMatch(/^Sunday, March 14, 2027 at 2:00\sPM$/)
  })
  it('has a short form', () => {
    expect(formatScheduleShort(iso, { locale: 'en-GB', timeZone: 'Europe/London' })).toBe('14 Mar 2027, 18:00')
  })
  it('names the time zone', () => {
    expect(zoneLabel('UTC', Date.parse(iso), 'en-GB')).toBe('UTC')
    expect(zoneLabel('Europe/London', Date.parse('2027-07-01T00:00:00Z'), 'en-GB')).toBe('Europe/London (BST)')
    expect(zoneLabel('America/Los_Angeles', Date.parse(iso), 'en-US')).toBe('America/Los Angeles (PDT)')
  })
})

describe('defaultScheduleInput', () => {
  it('suggests a Friday evening at least two days away', () => {
    // Wednesday 3 March 2027 → Friday 5 March; Thursday 4 March → Friday 12 March.
    expect(defaultScheduleInput('UTC', Date.parse('2027-03-03T09:00:00Z'))).toBe('2027-03-05T18:00')
    expect(defaultScheduleInput('UTC', Date.parse('2027-03-04T09:00:00Z'))).toBe('2027-03-12T18:00')
    // Already Thursday in Tokyo.
    expect(defaultScheduleInput('Asia/Tokyo', Date.parse('2027-03-03T20:00:00Z'))).toBe('2027-03-12T18:00')
  })
})

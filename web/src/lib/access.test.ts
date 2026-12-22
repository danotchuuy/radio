import { describe, expect, it } from 'vitest'
import { codeProblem, dateInputFromNow, daysLabel, daysUntil, endDateProblem, endOfLocalDay, formatCode, normalizeCode, parseEmails, redeemUrl, shareMessage } from './access'

describe('parseEmails', () => {
  it('splits on commas, semicolons, spaces and new lines', () => {
    expect(parseEmails('a@x.org, b@y.org;c@z.org\nd@w.org  e@v.org').emails).toEqual(['a@x.org', 'b@y.org', 'c@z.org', 'd@w.org', 'e@v.org'])
  })
  it('lower-cases and keeps each address once', () => {
    expect(parseEmails('Fan@X.org\nfan@x.org, FAN@x.ORG').emails).toEqual(['fan@x.org'])
  })
  it('takes the address out of "Name <address>"', () => {
    expect(parseEmails('Sam Fan <sam@x.org>, "Lee, J" <lee@y.org>').emails).toEqual(['sam@x.org', 'lee@y.org'])
  })
  it('reports what is not an address, each once', () => {
    expect(parseEmails('a@x.org nope b@ c@d nope')).toEqual({ emails: ['a@x.org'], invalid: ['nope', 'b@', 'c@d'] })
  })
  it('finds nothing in empty text', () => {
    expect(parseEmails('  ,\n ')).toEqual({ emails: [], invalid: [] })
  })
})

describe('codes', () => {
  it('normalises case, spaces and dashes', () => {
    expect(normalizeCode(' abcde - fghjk ')).toBe('ABCDEFGHJK')
  })
  it('formats ten characters in two groups', () => {
    expect(formatCode('abcdefghjk')).toBe('ABCDE-FGHJK')
    expect(formatCode('ABCDE FGHJK')).toBe('ABCDE-FGHJK')
    expect(formatCode(' abc ')).toBe('abc')
  })
  it('says what is wrong with a typed code', () => {
    expect(codeProblem('')).toMatch(/Enter/)
    expect(codeProblem('ABCDE-FGH0K')).toMatch(/never use/)
    expect(codeProblem('abcde-fghjl')).toMatch(/never use/)
    expect(codeProblem('ABCDE-FGH')).toMatch(/10 letters/)
    expect(codeProblem('ABCDE_FGHJK')).toMatch(/only letters/)
    expect(codeProblem('abcde fghjk')).toBeNull()
  })
})

describe('share message', () => {
  it('links the redeem page with the code', () => {
    expect(redeemUrl('https://site.test/', 'abcdefghjk')).toBe('https://site.test/redeem?code=ABCDE-FGHJK')
  })
  it('reads as a sentence', () => {
    expect(shareMessage('https://site.test', 'ABCDE-FGHJK', 30)).toBe('Redeem this code at https://site.test/redeem?code=ABCDE-FGHJK for 30 days of access to my music.')
    expect(shareMessage('https://site.test', 'ABCDE-FGHJK', 1)).toContain('for 1 day of access')
  })
  it('counts days', () => {
    expect(daysLabel(1)).toBe('1 day')
    expect(daysLabel(7)).toBe('7 days')
  })
})

describe('dates', () => {
  it('ends a local day at its last second, in UTC', () => {
    expect(endOfLocalDay('2027-03-14', 'UTC')).toBe('2027-03-14T23:59:59Z')
    expect(endOfLocalDay('2027-03-14', 'Asia/Tokyo')).toBe('2027-03-14T14:59:59Z')
    expect(endOfLocalDay('2027-03-14', 'America/Los_Angeles')).toBe('2027-03-15T06:59:59Z')
  })
  it('follows summer time', () => {
    expect(endOfLocalDay('2027-01-10', 'Europe/London')).toBe('2027-01-10T23:59:59Z')
    expect(endOfLocalDay('2027-07-10', 'Europe/London')).toBe('2027-07-10T22:59:59Z')
  })
  it('refuses what is not a date', () => {
    expect(endOfLocalDay('', 'UTC')).toBeNull()
    expect(endOfLocalDay('2027-02-30', 'UTC')).toBeNull()
    expect(endOfLocalDay('14/03/2027', 'UTC')).toBeNull()
  })
  it('counts dates from today in the time zone', () => {
    const now = Date.parse('2027-03-14T20:00:00Z')
    expect(dateInputFromNow(0, 'UTC', now)).toBe('2027-03-14')
    expect(dateInputFromNow(0, 'Asia/Tokyo', now)).toBe('2027-03-15')
    expect(dateInputFromNow(30, 'UTC', now)).toBe('2027-04-13')
    expect(dateInputFromNow(365, 'UTC', now)).toBe('2028-03-13')
  })
  it('keeps end dates in the future and within a year', () => {
    const now = Date.parse('2027-03-14T20:00:00Z')
    expect(endDateProblem('2027-03-14', 'UTC', now)).toBeNull()
    expect(endDateProblem('2027-03-13', 'UTC', now)).toMatch(/future/)
    expect(endDateProblem('2028-03-13', 'UTC', now)).toBeNull()
    expect(endDateProblem('2028-03-14', 'UTC', now)).toMatch(/year/)
    expect(endDateProblem('', 'UTC', now)).toMatch(/Choose a date/)
  })
  it('keeps the latest date inside what the server allows', () => {
    const now = Date.parse('2027-03-14T00:00:01Z')
    const last = Date.parse(endOfLocalDay(dateInputFromNow(365, 'Pacific/Kiritimati', now), 'Pacific/Kiritimati')!)
    expect(last - now).toBeLessThanOrEqual(366 * 86_400_000)
  })
  it('counts whole days left', () => {
    const now = Date.parse('2027-03-14T00:00:00Z')
    expect(daysUntil('2027-03-15T00:00:00Z', now)).toBe(1)
    expect(daysUntil('2027-03-15T00:00:01Z', now)).toBe(2)
    expect(daysUntil('2027-03-13T00:00:00Z', now)).toBe(0)
  })
})

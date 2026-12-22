import { describe, expect, it } from 'vitest'
import { describePatreonMin, dollarsOf, parseDollars, pledgeTiers } from './patreon'

const money = (c: number) => `$${(c / 100).toFixed(2)}`
const tiers = [
  { id: 'free', title: 'Follower', amountCents: 0 },
  { id: 'a', title: 'Crew', amountCents: 500 },
  { id: 'b', title: 'Captain', amountCents: 1000 },
]

describe('Patreon amounts', () => {
  it('reads dollars as cents', () => {
    expect(parseDollars('5')).toBe(500)
    expect(parseDollars('4.5')).toBe(450)
    expect(parseDollars(' $12.05 ')).toBe(1205)
    expect(parseDollars('0.01')).toBe(1)
  })

  it('refuses amounts that are not a positive number of cents', () => {
    for (const bad of ['', '0', '0.00', '-3', '4.555', 'five', '4,50', '1e3']) expect(parseDollars(bad)).toBeNull()
  })

  it('writes cents as dollars for the amount field', () => {
    expect(dollarsOf(450)).toBe('4.50')
    expect(dollarsOf(1000)).toBe('10.00')
  })

  it('leaves free tiers out of the choices', () => {
    expect(pledgeTiers(tiers).map((t) => t.id)).toEqual(['a', 'b'])
  })

  it('describes a rule as any patron, a tier, or an amount that matches no tier', () => {
    expect(describePatreonMin(1, tiers, money)).toBe('Any paying patron')
    expect(describePatreonMin(500, tiers, money)).toBe('Crew ($5.00) and above')
    expect(describePatreonMin(700, tiers, money)).toBe('A pledge of $7.00 or more')
    expect(describePatreonMin(500, [], money)).toBe('A pledge of $5.00 or more')
  })
})

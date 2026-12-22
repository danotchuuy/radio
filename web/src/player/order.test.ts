import { describe, expect, it } from 'vitest'
import { advance, insertInto, makeOrder, nextIn, previousIn, removeFrom, shuffled, type Random } from './order'

/** A small repeatable random source (mulberry32). */
const seeded = (seed: number): Random => () => {
  seed = (seed + 0x6d2b79f5) | 0
  let t = Math.imul(seed ^ (seed >>> 15), 1 | seed)
  t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t
  return ((t ^ (t >>> 14)) >>> 0) / 4294967296
}
const sorted = (xs: number[]) => [...xs].sort((a, b) => a - b)
const range = (n: number) => Array.from({ length: n }, (_, i) => i)

describe('play order', () => {
  it('shuffles every item exactly once', () => {
    for (let seed = 1; seed < 50; seed++) expect(sorted(shuffled(range(9), seeded(seed)))).toEqual(range(9))
    const orders = new Set(range(20).map((seed) => shuffled(range(6), seeded(seed)).join()))
    expect(orders.size).toBeGreaterThan(10)
  })

  it('is the queue order with shuffle off, and starts with the chosen track with it on', () => {
    expect(makeOrder(4, false, 2, seeded(1))).toEqual([0, 1, 2, 3])
    for (let seed = 1; seed < 30; seed++) {
      const order = makeOrder(7, true, 3, seeded(seed))
      expect(order[0]).toBe(3)
      expect(sorted(order)).toEqual(range(7))
    }
    expect(sorted(makeOrder(5, true, -1, seeded(4)))).toEqual(range(5))
    expect(makeOrder(0, true, 0, seeded(1))).toEqual([])
  })

  it('finds the next and previous track in play order', () => {
    const order = [2, 0, 3, 1]
    expect(nextIn(order, 2)).toBe(0)
    expect(nextIn(order, 3)).toBe(1)
    expect(nextIn(order, 1)).toBeNull()
    expect(previousIn(order, 3)).toBe(0)
    expect(previousIn(order, 2)).toBeNull()
    expect(nextIn(order, 9)).toBeNull()
  })

  it('stops at the end without repeat, and under repeat one', () => {
    expect(advance([1, 0, 2], 0, true, 'off', seeded(1))).toEqual({ index: 2, order: [1, 0, 2] })
    expect(advance([1, 0, 2], 2, true, 'off', seeded(1))).toBeNull()
    expect(advance([1, 0, 2], 2, true, 'one', seeded(1))).toBeNull()
    expect(advance([], -1, false, 'all', seeded(1))).toBeNull()
  })

  it('starts again from the first track under repeat all', () => {
    expect(advance([0, 1, 2], 2, false, 'all', seeded(1))).toEqual({ index: 0, order: [0, 1, 2] })
    expect(advance([0], 0, true, 'all', seeded(1))).toEqual({ index: 0, order: [0] })
  })

  it('reshuffles a new round under repeat all with shuffle, never starting with the track that just ended', () => {
    const rounds = new Set<string>()
    for (let seed = 1; seed < 200; seed++) {
      const step = advance([3, 1, 0, 2], 2, true, 'all', seeded(seed))!
      expect(step.index).not.toBe(2)
      expect(step.order[0]).toBe(step.index)
      expect(sorted(step.order)).toEqual(range(4))
      rounds.add(step.order.join())
    }
    expect(rounds.size).toBeGreaterThan(5)
    // Two tracks: the new round must start with the other one.
    for (let seed = 1; seed < 20; seed++) expect(advance([1, 0], 0, true, 'all', seeded(seed))!.index).toBe(1)
    // When the reshuffle happens to put the track that ended first, it trades places with another.
    const script = [0, 0.9, 0]
    expect(advance([0, 1, 2], 2, true, 'all', () => script.shift()!)).toEqual({ index: 1, order: [1, 2, 0] })
  })

  it('appends added tracks in order, and mixes them into the unplayed part when shuffled', () => {
    expect(insertInto([0, 1, 2], 1, [3, 4], false, seeded(1))).toEqual([0, 1, 2, 3, 4])
    const seen = new Set<number>()
    for (let seed = 1; seed < 100; seed++) {
      const order = insertInto([2, 0, 1, 3], 0, [4, 5], true, seeded(seed))
      // What has played (2, then 0) stays put; the new ones land after the current track.
      expect(order.slice(0, 2)).toEqual([2, 0])
      expect(sorted(order)).toEqual(range(6))
      expect(order.filter((i) => i < 4)).toEqual([2, 0, 1, 3])
      seen.add(order.indexOf(4))
    }
    expect([...seen].sort()).toEqual([2, 3, 4, 5])
  })

  it('keeps the order consistent when a queue entry is removed', () => {
    expect(removeFrom([2, 0, 3, 1], 1)).toEqual([1, 0, 2])
    expect(removeFrom([2, 0, 3, 1], 3)).toEqual([2, 0, 1])
    expect(removeFrom([0, 1, 2], 0)).toEqual([0, 1])
  })
})

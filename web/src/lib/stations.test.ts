import { describe, expect, it } from 'vitest'
import { reasonHint, stationName, stationsDataSummary } from './stations'

const list = [
  { id: 'folk', name: 'Folk' },
  { id: 'indie', name: 'Indie' },
  { id: 'r-and-b', name: 'R&B and soul' },
  { id: 'jazz', name: 'Jazz' },
]

describe('stations', () => {
  it('names a station', () => {
    expect(stationName('Folk')).toBe('Folk radio')
  })

  it('says why a track was chosen', () => {
    expect(reasonHint({ kind: 'seed' }, list)).toBe('Where the station started')
    expect(reasonHint({ kind: 'shared_genres', genres: ['folk'] }, list)).toBe('Shares folk')
    expect(reasonHint({ kind: 'shared_genres', genres: ['folk', 'indie'] }, list)).toBe('Shares folk and indie')
    expect(reasonHint({ kind: 'shared_genres', genres: ['r-and-b', 'folk', 'jazz'] }, list)).toBe('Shares R&B and soul, folk and jazz')
    expect(reasonHint({ kind: 'shared_genres', genres: ['lo-fi'] }, undefined)).toBe('Shares lo-fi')
    expect(reasonHint({ kind: 'shared_genres' }, list)).toBe('Close match')
    expect(reasonHint({ kind: 'liked' }, list)).toBe('You liked this')
    expect(reasonHint({ kind: 'discovery' }, list)).toBe('Something different')
    expect(reasonHint(undefined, list)).toBeNull()
  })

  it('sums up the listening data in plain words', () => {
    const text = stationsDataSummary({ days: 90, members: 1, plays: 1234, skips: 1, ratings: 0, tracksWithListeners: 3, minListeners: 20, behaviourMatching: false })
    expect(text).toContain('is off')
    expect(text).toContain('In the last 90 days, 1 member listened, with 1,234 plays, 1 skip and 0 thumbs up or down.')
    expect(text).toContain('3 tracks have at least 20 different listeners')
  })
})

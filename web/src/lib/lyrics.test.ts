import { describe, expect, it } from 'vitest'
import { activeLine, formatLyricTime, isLrc, isSynced, parseLyrics, parseLyricTime, retime, toLrc } from './lyrics'

describe('parseLyrics', () => {
  it('turns plain text into untimed lines, trimming blank lines at the ends', () => {
    expect(parseLyrics('\n  Hello  \n\nWorld\n\n')).toEqual([
      { text: 'Hello', timeMs: null },
      { text: '', timeMs: null },
      { text: 'World', timeMs: null },
    ])
    expect(isLrc('Hello\nWorld')).toBe(false)
  })

  it('reads LRC times, metadata, offsets and repeated tags', () => {
    const lrc = ['[ar:Someone]', '[ti:A Song]', '[offset:500]', '[00:12.50]First line', '[00:20.00][01:05.25]Chorus', '[00:30.1]Second', '[00:40.00]', '[1:00:01.000]Very late'].join('\n')
    expect(isLrc(lrc)).toBe(true)
    expect(parseLyrics(lrc)).toEqual([
      { text: 'First line', timeMs: 12_000 },
      { text: 'Chorus', timeMs: 19_500 },
      { text: 'Second', timeMs: 29_600 },
      { text: '', timeMs: null },
      { text: 'Chorus', timeMs: 64_750 },
      { text: 'Very late', timeMs: 3_600_500 },
    ])
  })

  it('keeps an untimed line after the timed line before it', () => {
    expect(parseLyrics('[00:01.00]One\nno time\n[00:02.00]Two')).toEqual([
      { text: 'One', timeMs: 1000 },
      { text: 'no time', timeMs: null },
      { text: 'Two', timeMs: 2000 },
    ])
  })
})

describe('times', () => {
  it('formats and parses', () => {
    expect(formatLyricTime(65_250)).toBe('1:05.25')
    expect(formatLyricTime(0)).toBe('0:00.00')
    expect(parseLyricTime('1:05.25')).toBe(65_250)
    expect(parseLyricTime('1:05')).toBe(65_000)
    expect(parseLyricTime('1:05.5')).toBe(65_500)
    expect(parseLyricTime('12.3')).toBe(12_300)
    expect(parseLyricTime('1:75')).toBeNull()
    expect(parseLyricTime('soon')).toBeNull()
  })

  it('writes LRC that reads back the same', () => {
    const lines = [
      { text: 'A', timeMs: 1000 },
      { text: '', timeMs: null },
      { text: 'B', timeMs: 61_230 },
    ]
    expect(toLrc(lines)).toBe('[0:01.00]A\n\n[1:01.23]B')
    expect(parseLyrics(toLrc(lines))).toEqual(lines)
  })
})

describe('activeLine and isSynced', () => {
  const lines = [
    { text: 'A', timeMs: 1000 },
    { text: '', timeMs: null },
    { text: 'B', timeMs: 5000 },
    { text: 'C', timeMs: 9000 },
  ]
  it('finds the last line that has started, skipping blank lines', () => {
    expect(activeLine(lines, 0)).toBe(-1)
    expect(activeLine(lines, 1000)).toBe(0)
    expect(activeLine(lines, 4999)).toBe(0)
    expect(activeLine(lines, 5000)).toBe(2)
    expect(activeLine(lines, 60_000)).toBe(3)
  })
  it('is synced only when every line with words has a time', () => {
    expect(isSynced(lines)).toBe(true)
    expect(isSynced([{ text: 'A', timeMs: 1 }, { text: 'B', timeMs: null }])).toBe(false)
    expect(isSynced([{ text: '', timeMs: null }])).toBe(false)
  })
})

describe('retime', () => {
  const before = [
    { text: 'One', timeMs: 1000 },
    { text: 'Two', timeMs: 2000 },
    { text: 'Three', timeMs: 3000 },
  ]
  it('keeps times of unchanged lines when one is edited, added or removed', () => {
    expect(retime(before, 'One\nTwo!\nThree')).toEqual([
      { text: 'One', timeMs: 1000 },
      { text: 'Two!', timeMs: null },
      { text: 'Three', timeMs: 3000 },
    ])
    expect(retime(before, 'One\nNew\nTwo\nThree').map((l) => l.timeMs)).toEqual([1000, null, 2000, 3000])
    expect(retime(before, 'One\nThree').map((l) => l.timeMs)).toEqual([1000, 3000])
  })
})

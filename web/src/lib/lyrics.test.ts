import { describe, expect, it } from 'vitest'
import { activeLine, formatLyricTime, isLrc, isSection, isSung, isSynced, lineParts, parseLyrics, parseLyricTime, parseTagLyrics, retime, sectionLabel, toLrc } from './lyrics'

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

describe('markings', () => {
  const suno = ['[Intro]', '', '[Verse 1]', '[whispered] Rain on the window (on the window)', 'Counting the drops', '', '[Chorus] [loud]', 'Fine rain'].join('\n')

  it('tells section labels from sung lines', () => {
    expect(isSection('[Chorus]')).toBe(true)
    expect(isSection('[Verse 2] [Female vocals]')).toBe(true)
    expect(isSection('[Verse 2: soft, breathy]')).toBe(true)
    expect(isSection('[ ]')).toBe(false)
    expect(isSection('[whispered] I know')).toBe(false)
    expect(isSection('(Oh, oh)')).toBe(false)
    expect(isSection('[Chorus')).toBe(false)
    expect(sectionLabel('[Verse 2] [Female vocals]')).toBe('Verse 2 · Female vocals')
    expect(isSung({ text: '' })).toBe(false)
    expect(isSung({ text: '[Bridge]' })).toBe(false)
    expect(isSung({ text: '[spoken] Hey' })).toBe(true)
  })

  it('splits cues and asides out of a sung line', () => {
    expect(lineParts('[whispered] Rain on the window (on the window)')).toEqual([
      { kind: 'cue', text: 'whispered' },
      { kind: 'sung', text: ' Rain on the window ' },
      { kind: 'aside', text: '(on the window)' },
    ])
    expect(lineParts('Plain words')).toEqual([{ kind: 'sung', text: 'Plain words' }])
    expect(lineParts('Open ( paren')).toEqual([{ kind: 'sung', text: 'Open ( paren' }])
  })

  it('keeps pasted Suno lyrics as written, and syncs on sung lines alone', () => {
    const lines = parseLyrics(suno)
    expect(lines.map((l) => l.text)).toEqual(suno.split('\n'))
    const timed = lines.map((l, i) => (isSung(l) ? { ...l, timeMs: i * 1000 } : l))
    expect(isSynced(timed)).toBe(true)
    expect(activeLine(timed, 2500)).toBe(-1) // only labels and a gap before line 4 (index 3)
    expect(activeLine(timed, 3500)).toBe(3)
    expect(activeLine(timed, 6500)).toBe(4) // the Chorus label is never current
  })

  it('drops a section label’s time from LRC and on edits, and does not read [Verse: x] as LRC metadata', () => {
    expect(parseLyrics('[00:01.00][Chorus]\n[00:02.00]Fine rain\n[Verse: soft]\n[00:03.00]Again')).toEqual([
      { text: '[Chorus]', timeMs: null },
      { text: 'Fine rain', timeMs: 2000 },
      { text: '[Verse: soft]', timeMs: null },
      { text: 'Again', timeMs: 3000 },
    ])
    expect(retime([{ text: '[Chorus]', timeMs: 900 }], '[Chorus]')).toEqual([{ text: '[Chorus]', timeMs: null }])
  })
})

describe('parseTagLyrics', () => {
  const texts = (s: string) => parseTagLyrics(s).map((l) => l.text)
  it('moves the section labels Suno glues to the line before onto their own line', () => {
    expect(texts('[Intro]\r\nengines humming\r\nno more waiting time[Verse 1]\r\nstars go by\r\nfly away [Outro] [Fade out]')).toEqual([
      '[Intro]',
      'engines humming',
      'no more waiting time',
      '',
      '[Verse 1]',
      'stars go by',
      'fly away',
      '',
      '[Outro] [Fade out]',
    ])
  })
  it('leaves cues and labels on their own line alone, and collapses blank lines', () => {
    expect(texts('[whispered] I know\n\n\n\nI said [laughs]\n[Chorus]\nla la')).toEqual(['[whispered] I know', '', 'I said [laughs]', '[Chorus]', 'la la'])
  })
  it('keeps LRC times', () => {
    expect(parseTagLyrics('[00:01.00]one[Chorus]\n[00:02.50]two')).toEqual([
      { text: 'one', timeMs: 1000 },
      { text: '', timeMs: null },
      { text: '[Chorus]', timeMs: null },
      { text: 'two', timeMs: 2500 },
    ])
  })
})

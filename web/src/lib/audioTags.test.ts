import { describe, expect, it } from 'vitest'
import { COVER_MAX_BYTES, detailsFromTags, pickCover, titleFromFileName } from './audioTags'

describe('titleFromFileName', () => {
  it('drops the extension and a leading track number', () => {
    expect(titleFromFileName('03 - My Song.flac')).toBe('My Song')
    expect(titleFromFileName('12_night_drive.wav')).toBe('night drive')
    expect(titleFromFileName('1. Intro.mp3')).toBe('Intro')
  })
  it('keeps a name that is only a number', () => {
    expect(titleFromFileName('1999.mp3')).toBe('1999')
  })
})

describe('detailsFromTags', () => {
  it('uses the tagged title, track number, album and credits', () => {
    const d = detailsFromTags(
      { title: ' Harbour ', album: 'Tides', trackNumber: 4, artists: ['Ada'], composers: ['A. Writer', 'B. Writer'], producers: ['P. Roducer'] },
      '04 harbour.flac',
    )
    expect(d).toEqual({
      title: 'Harbour',
      album: 'Tides',
      trackNumber: 4,
      fromTags: true,
      cover: null,
      isrc: null,
      credits: [
        { role: 'Written by', name: 'A. Writer' },
        { role: 'Written by', name: 'B. Writer' },
        { role: 'Produced by', name: 'P. Roducer' },
      ],
    })
  })
  it('credits performers only when there are several', () => {
    expect(detailsFromTags({ title: 'x', artists: ['Ada'] }, 'x.mp3').credits).toEqual([])
    expect(detailsFromTags({ title: 'x', artists: ['Ada', 'Bo'] }, 'x.mp3').credits).toEqual([
      { role: 'Performed by', name: 'Ada' },
      { role: 'Performed by', name: 'Bo' },
    ])
  })
  it('falls back to the file name when there are no tags', () => {
    const d = detailsFromTags(null, '02 - Low Tide.wav')
    expect(d.title).toBe('Low Tide')
    expect(d.fromTags).toBe(false)
    expect(d.trackNumber).toBeNull()
    expect(d.credits).toEqual([])
  })
  it('takes the first well-formed ISRC', () => {
    expect(detailsFromTags({ title: 'x', isrcs: ['not one', 'us-s1z-99-00001'] }, 'x.mp3').isrc).toBe('USS1Z9900001')
    expect(detailsFromTags({ title: 'x', isrcs: ['nope'] }, 'x.mp3').isrc).toBeNull()
  })
  it('ignores a zero track number and repeated names', () => {
    const d = detailsFromTags({ title: 'x', trackNumber: 0, composers: ['Ada', 'ada '] }, 'x.mp3')
    expect(d.trackNumber).toBeNull()
    expect(d.credits).toEqual([{ role: 'Written by', name: 'Ada' }])
  })
})

describe('pickCover', () => {
  const bytes = (n: number) => new Uint8Array(n)
  it('prefers the picture marked as the front cover', () => {
    const back = { format: 'image/png', data: bytes(10), type: 'Cover (back)' }
    const front = { format: 'image/jpeg', data: bytes(20), type: 'Cover (front)' }
    expect(pickCover([back, front])).toBe(front)
  })
  it('takes the first usable picture when none is marked', () => {
    const a = { format: 'image/jpg', data: bytes(10) }
    expect(pickCover([a, { format: 'image/png', data: bytes(10) }])).toBe(a)
  })
  it('ignores formats the site does not accept, empty pictures and oversized ones', () => {
    expect(pickCover([{ format: 'image/gif', data: bytes(10) }])).toBeNull()
    expect(pickCover([{ format: 'image/png', data: bytes(0) }])).toBeNull()
    expect(pickCover([{ format: 'image/png', data: bytes(COVER_MAX_BYTES + 1) }])).toBeNull()
    expect(pickCover(undefined)).toBeNull()
  })
})

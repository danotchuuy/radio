import { describe, expect, it } from 'vitest'
import { artistPath, releasePath, shareUrl, trackPath } from './share'

describe('page paths', () => {
  it('builds the public paths', () => {
    expect(trackPath('t1')).toBe('/tracks/t1')
    expect(releasePath('r1')).toBe('/releases/r1')
    expect(artistPath('harbour-lights')).toBe('/artists/harbour-lights')
  })
  it('escapes what would break the path', () => {
    expect(trackPath('a/b?c')).toBe('/tracks/a%2Fb%3Fc')
  })
})

describe('shareUrl', () => {
  it('uses the base URL when it is set', () => {
    expect(shareUrl('/tracks/t1', 'https://music.test', 'http://localhost:5173')).toBe('https://music.test/tracks/t1')
  })
  it('drops trailing slashes on the base URL', () => {
    expect(shareUrl('/tracks/t1', 'https://music.test/', 'http://localhost')).toBe('https://music.test/tracks/t1')
    expect(shareUrl('/tracks/t1', 'https://music.test//', 'http://localhost')).toBe('https://music.test/tracks/t1')
  })
  it('keeps a path on the base URL', () => {
    expect(shareUrl('/releases/r1', 'https://host.test/radio/', 'http://localhost')).toBe('https://host.test/radio/releases/r1')
  })
  it('falls back to the page origin when the base URL is empty or unusable', () => {
    expect(shareUrl('/tracks/t1', '', 'http://localhost:5173')).toBe('http://localhost:5173/tracks/t1')
    expect(shareUrl('/tracks/t1', null, 'http://localhost:5173/')).toBe('http://localhost:5173/tracks/t1')
    expect(shareUrl('/tracks/t1', '   ', 'http://localhost:5173')).toBe('http://localhost:5173/tracks/t1')
    expect(shareUrl('/tracks/t1', 'not a url', 'http://localhost:5173')).toBe('http://localhost:5173/tracks/t1')
    expect(shareUrl('/tracks/t1', 'javascript:alert(1)', 'http://localhost:5173')).toBe('http://localhost:5173/tracks/t1')
  })
  it('drops a query or fragment on the base URL', () => {
    expect(shareUrl('/tracks/t1', 'https://music.test/?x=1#y', 'http://localhost')).toBe('https://music.test/tracks/t1')
  })
  it('adds the leading slash when missing', () => {
    expect(shareUrl('tracks/t1', 'https://music.test', 'http://localhost')).toBe('https://music.test/tracks/t1')
  })
})

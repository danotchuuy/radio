import { describe, expect, it } from 'vitest'
import { cleanQuery, describeResults, foldText, searchable, withParams } from './search'

describe('search queries', () => {
  it('reads the query as the server does', () => {
    expect(cleanQuery('  low   tide ')).toBe('low tide')
    expect(searchable('a')).toBe(false)
    expect(searchable(' a ')).toBe(false)
    expect(searchable('ab')).toBe(true)
    expect(searchable('è😀')).toBe(true)
  })
  it('ignores case and accents', () => {
    expect(foldText('Inès  Moreau')).toBe('ines moreau')
    expect(foldText('ÉTÉ')).toBe('ete')
  })
  it('sets and removes URL parameters, keeping the others', () => {
    const p = new URLSearchParams('genre=jazz&q=old')
    expect(withParams(p, { q: 'new' }).toString()).toBe('genre=jazz&q=new')
    expect(withParams(p, { q: '' }).toString()).toBe('genre=jazz')
    expect(withParams(p, { genre: null, q: 'a b' }).toString()).toBe('q=a+b')
    expect(p.toString()).toBe('genre=jazz&q=old')
  })
  it('describes the results for screen readers', () => {
    const none = { artists: [], releases: [], tracks: [] }
    expect(describeResults(none, 'zz')).toBe('No results for “zz”.')
    const one = { ...none, artists: [{ id: '1', slug: 's', name: 'N', imageUrl: null }] }
    expect(describeResults(one, 'n')).toBe('1 result for “n”.')
  })
})

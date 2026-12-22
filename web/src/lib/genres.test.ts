import { describe, expect, it } from 'vitest'
import { genreChips, genreHref, genresOf, toggleGenre } from './genres'

describe('choosing genres', () => {
  it('keeps the order they were ticked in', () => {
    let g: string[] = []
    g = toggleGenre(g, 'jazz', true).genres
    g = toggleGenre(g, 'folk', true).genres
    g = toggleGenre(g, 'ambient', true).genres
    expect(g).toEqual(['jazz', 'folk', 'ambient'])
  })
  it('refuses a fourth and says so', () => {
    const r = toggleGenre(['jazz', 'folk', 'ambient'], 'rock', true)
    expect(r).toEqual({ genres: ['jazz', 'folk', 'ambient'], full: true })
  })
  it('unticking frees a place; the others keep their order', () => {
    const r = toggleGenre(['jazz', 'folk', 'ambient'], 'folk', false)
    expect(r).toEqual({ genres: ['jazz', 'ambient'], full: false })
    expect(toggleGenre(r.genres, 'rock', true).genres).toEqual(['jazz', 'ambient', 'rock'])
  })
  it('ticking one already chosen changes nothing, even at the limit', () => {
    const g = ['jazz', 'folk', 'ambient']
    expect(toggleGenre(g, 'folk', true)).toEqual({ genres: g, full: false })
  })
  it('names ids from the list, in the given order', () => {
    const list = [{ id: 'folk', name: 'Folk' }, { id: 'jazz', name: 'Jazz' }]
    expect(genresOf(['jazz', 'folk', 'nope'], list)).toEqual([{ id: 'jazz', name: 'Jazz' }, { id: 'folk', name: 'Folk' }, { id: 'nope', name: 'nope' }])
    expect(genresOf(['jazz'], undefined)).toEqual([{ id: 'jazz', name: 'jazz' }])
  })
  it('offers chips for genres with releases and for the chosen one', () => {
    const list = [{ id: 'a', name: 'A', releases: 2 }, { id: 'b', name: 'B', releases: 0 }, { id: 'c', name: 'C', releases: 0 }]
    expect(genreChips(list, '').map((g) => g.id)).toEqual(['a'])
    expect(genreChips(list, 'c').map((g) => g.id)).toEqual(['a', 'c'])
  })
  it('links to the filtered browse page', () => {
    expect(genreHref('r-and-b')).toBe('/browse?genre=r-and-b')
  })
})

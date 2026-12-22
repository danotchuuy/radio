import { describe, expect, it } from 'vitest'
import { moveItem, nameError, playlistMeta, trackCount, withFavorite } from './library'

describe('playlist names', () => {
  it('needs 1 to 100 characters after trimming', () => {
    expect(nameError('Rainy day')).toBeNull()
    expect(nameError('  x  ')).toBeNull()
    expect(nameError('')).toBe('Enter a name.')
    expect(nameError('   ')).toBe('Enter a name.')
    expect(nameError('a'.repeat(100))).toBeNull()
    expect(nameError(` ${'a'.repeat(100)} `)).toBeNull()
    expect(nameError('a'.repeat(101))).toBe('Use at most 100 characters.')
  })
  it('counts characters, not UTF-16 units', () => {
    expect(nameError('🎵'.repeat(100))).toBeNull()
    expect(nameError('🎵'.repeat(101))).not.toBeNull()
  })
})

describe('moveItem', () => {
  const list = ['a', 'b', 'c', 'd']
  it('moves an item up or down by one', () => {
    expect(moveItem(list, 1, -1)).toEqual(['b', 'a', 'c', 'd'])
    expect(moveItem(list, 1, 1)).toEqual(['a', 'c', 'b', 'd'])
    expect(moveItem(list, 0, 3)).toEqual(['b', 'c', 'd', 'a'])
  })
  it('leaves the list alone at the ends and for bad positions', () => {
    expect(moveItem(list, 0, -1)).toBe(list)
    expect(moveItem(list, 3, 1)).toBe(list)
    expect(moveItem(list, 7, -1)).toBe(list)
    expect(moveItem(list, 2, 0)).toBe(list)
  })
  it('does not change the original', () => {
    moveItem(list, 0, 1)
    expect(list).toEqual(['a', 'b', 'c', 'd'])
  })
})

describe('playlist sizes', () => {
  it('counts tracks', () => {
    expect(trackCount(1)).toBe('1 track')
    expect(trackCount(0)).toBe('0 tracks')
    expect(trackCount(12)).toBe('12 tracks')
  })
  it('gives the count and the listening time', () => {
    expect(playlistMeta(0, 0)).toBe('No tracks')
    expect(playlistMeta(1, 185_000)).toBe('1 track · 3 min')
    expect(playlistMeta(14, 3_900_000)).toBe('14 tracks · 1 h 5 min')
    expect(playlistMeta(1, 20_000)).toBe('1 track · under 1 min')
  })
})

describe('withFavorite', () => {
  it('adds and removes without changing the original', () => {
    const ids = new Set(['a'])
    expect([...withFavorite(ids, 'b', true)]).toEqual(['a', 'b'])
    expect([...withFavorite(ids, 'a', false)]).toEqual([])
    expect([...ids]).toEqual(['a'])
  })
})

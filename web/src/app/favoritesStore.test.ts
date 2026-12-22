import { describe, expect, it, vi } from 'vitest'
import { ApiError } from '../api/client'
import { createFavoritesStore } from './favoritesStore'

function deferred<T = void>() {
  let resolve!: (v: T) => void
  let reject!: (e: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

const flush = () => new Promise((r) => setTimeout(r, 0))

describe('favorites store', () => {
  it('loads the ids once per user', async () => {
    const api = { favoriteIds: vi.fn(async () => ({ ids: ['t1', 't2'] })), addFavorite: vi.fn(), removeFavorite: vi.fn() }
    const store = createFavoritesStore(api)
    store.load('u1')
    store.load('u1')
    await flush()
    expect(api.favoriteIds).toHaveBeenCalledTimes(1)
    expect(store.getState()).toMatchObject({ userId: 'u1', loaded: true })
    expect([...store.getState().ids]).toEqual(['t1', 't2'])
  })

  it('shows a change at once and keeps it when the server agrees', async () => {
    const put = deferred()
    const api = { favoriteIds: vi.fn(async () => ({ ids: [] })), addFavorite: vi.fn(() => put.promise), removeFavorite: vi.fn() }
    const store = createFavoritesStore(api)
    store.load('u1')
    await flush()
    const seen = vi.fn()
    store.subscribe(seen)
    const done = store.setFavorite('t1', true)
    expect(store.getState().ids.has('t1')).toBe(true)
    expect(seen).toHaveBeenCalled()
    put.resolve()
    await done
    expect(api.addFavorite).toHaveBeenCalledWith('t1')
    expect(store.getState().ids.has('t1')).toBe(true)
  })

  it('undoes the change and rejects when the server says no', async () => {
    const api = { favoriteIds: vi.fn(async () => ({ ids: ['t1'] })), addFavorite: vi.fn(), removeFavorite: vi.fn(async () => Promise.reject(new ApiError(0, 'network', 'offline'))) }
    const store = createFavoritesStore(api)
    store.load('u1')
    await flush()
    await expect(store.setFavorite('t1', false)).rejects.toThrow('offline')
    expect(store.getState().ids.has('t1')).toBe(true)
  })

  it('sends requests for one track in order, and a late failure does not undo a newer choice', async () => {
    const add = deferred()
    const calls: string[] = []
    const api = {
      favoriteIds: vi.fn(async () => ({ ids: [] })),
      addFavorite: vi.fn(() => (calls.push('add'), add.promise)),
      removeFavorite: vi.fn(async () => void calls.push('remove')),
    }
    const store = createFavoritesStore(api)
    store.load('u1')
    await flush()
    const first = store.setFavorite('t1', true)
    const second = store.setFavorite('t1', false)
    await flush()
    // The removal waits for the addition to finish.
    expect(calls).toEqual(['add'])
    add.reject(new ApiError(404, 'not_found', 'gone'))
    await expect(first).rejects.toThrow('gone')
    await second
    expect(calls).toEqual(['add', 'remove'])
    expect(store.getState().ids.has('t1')).toBe(false)
  })

  it('keeps choices made while the ids were loading', async () => {
    const ids = deferred<{ ids: string[] }>()
    const api = { favoriteIds: vi.fn(() => ids.promise), addFavorite: vi.fn(async () => undefined), removeFavorite: vi.fn() }
    const store = createFavoritesStore(api)
    store.load('u1')
    await store.setFavorite('t9', true)
    ids.resolve({ ids: ['t1'] })
    await flush()
    expect([...store.getState().ids].sort()).toEqual(['t1', 't9'])
  })
})

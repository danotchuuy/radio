import { describe, expect, it, vi } from 'vitest'
import { ApiError } from '../api/client'
import { createRatingsStore } from './ratingsStore'

const flush = () => new Promise((r) => setTimeout(r, 0))

function deferred<T = void>() {
  let resolve!: (v: T) => void
  let reject!: (e: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

const setup = (ratings: Record<string, 1 | -1> = {}) => {
  const api = {
    ratings: vi.fn(async (ids: string[]) => ({ ratings: Object.fromEntries(ids.filter((id) => id in ratings).map((id) => [id, ratings[id]!])) })),
    rate: vi.fn(async (_id: string, _r: number): Promise<void> => undefined),
  }
  return { api, store: createRatingsStore(api) }
}

describe('ratings store', () => {
  it('asks once per track, marking unrated ones as 0', async () => {
    const { api, store } = setup({ t1: 1, t2: -1 })
    store.load('u1', ['t1', 't2', 't3'])
    store.load('u1', ['t1', 't3'])
    await flush()
    expect(api.ratings).toHaveBeenCalledTimes(1)
    expect(store.getState().ratings).toEqual({ t1: 1, t2: -1, t3: 0 })
    store.load('u1', ['t1', 't4'])
    await flush()
    expect(api.ratings).toHaveBeenLastCalledWith(['t4'])
  })

  it('asks at most 100 at a time, and starts over for another person', async () => {
    const { api, store } = setup()
    store.load('u1', Array.from({ length: 150 }, (_, i) => `t${i}`))
    expect(api.ratings).toHaveBeenCalledTimes(2)
    expect(api.ratings.mock.calls[0]![0]).toHaveLength(100)
    await flush()
    store.load('u2', ['t1'])
    expect(store.getState()).toEqual({ userId: 'u2', ratings: {} })
    await flush()
    expect(store.getState().ratings).toEqual({ t1: 0 })
  })

  it('shows a change at once, sends it, and undoes it when the server says no', async () => {
    const { api, store } = setup()
    store.load('u1', ['t1'])
    await flush()
    await store.setRating('t1', 1)
    expect(api.rate).toHaveBeenCalledWith('t1', 1)
    expect(store.getState().ratings['t1']).toBe(1)
    const put = deferred()
    api.rate.mockReturnValueOnce(put.promise)
    const done = store.setRating('t1', -1)
    expect(store.getState().ratings['t1']).toBe(-1)
    put.reject(new ApiError(404, 'not_found', 'gone'))
    await expect(done).rejects.toThrow('gone')
    expect(store.getState().ratings['t1']).toBe(1)
    // Setting the same thumb again sends nothing.
    await store.setRating('t1', 1)
    expect(api.rate).toHaveBeenCalledTimes(2)
  })

  it('keeps a choice made while the answer is on its way', async () => {
    const { api, store } = setup()
    const answer = deferred<{ ratings: Record<string, 1 | -1> }>()
    api.ratings.mockReturnValueOnce(answer.promise)
    store.load('u1', ['t1'])
    await store.setRating('t1', -1)
    answer.resolve({ ratings: {} })
    await flush()
    expect(store.getState().ratings['t1']).toBe(-1)
  })
})

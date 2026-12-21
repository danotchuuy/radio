import { useCallback, useEffect, useRef, useState } from 'react'

export type Query<T> = {
  data: T | undefined
  error: unknown
  loading: boolean
  reload: () => void
  /** Replaces the data locally, for example after a write that returns the new record. */
  setData: (next: T | ((prev: T | undefined) => T | undefined)) => void
}

/**
 * Loads data when the component mounts and whenever `key` changes. The request is aborted
 * when the key changes or the component goes away, so a slow answer never overwrites a newer one.
 */
export function useQuery<T>(key: string, load: (signal: AbortSignal) => Promise<T>): Query<T> {
  const [state, setState] = useState<{ key: string; data?: T; error?: unknown; loading: boolean }>({ key, loading: true })
  const [tick, setTick] = useState(0)
  const loadRef = useRef(load)
  useEffect(() => {
    loadRef.current = load
  })

  useEffect(() => {
    const ctrl = new AbortController()
    setState((s) => (s.key === key ? { ...s, loading: true, error: undefined } : { key, loading: true }))
    loadRef.current(ctrl.signal).then(
      (data) => {
        if (!ctrl.signal.aborted) setState({ key, data, loading: false })
      },
      (error: unknown) => {
        if (!ctrl.signal.aborted) setState((s) => ({ key, data: s.key === key ? s.data : undefined, error, loading: false }))
      },
    )
    return () => ctrl.abort()
  }, [key, tick])

  const reload = useCallback(() => setTick((t) => t + 1), [])
  const setData = useCallback<Query<T>['setData']>((next) => {
    setState((s) => ({ ...s, data: typeof next === 'function' ? (next as (p: T | undefined) => T | undefined)(s.data) : next }))
  }, [])

  const fresh = state.key === key
  return {
    data: fresh ? state.data : undefined,
    error: fresh ? state.error : undefined,
    loading: fresh ? state.loading : true,
    reload,
    setData,
  }
}

/** Runs an async action with pending and error state, for form submissions and buttons. */
export function useAction<A extends unknown[], R>(fn: (...args: A) => Promise<R>) {
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const fnRef = useRef(fn)
  useEffect(() => {
    fnRef.current = fn
  })
  const run = useCallback(async (...args: A): Promise<R | undefined> => {
    setPending(true)
    setError(null)
    try {
      return await fnRef.current(...args)
    } catch (e) {
      setError(e)
      return undefined
    } finally {
      setPending(false)
    }
  }, [])
  return { run, pending, error, clearError: useCallback(() => setError(null), []) }
}

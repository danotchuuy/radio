import { useEffect, useState } from 'react'
import { api } from '../api/client'
import type { Genre } from '../api/types'

// The list is fixed on the server, so its names are fetched once per page load and shared.
let names: Promise<Genre[]> | null = null

function loadNames(): Promise<Genre[]> {
  names ??= api.genres().then(
    (r) => r.items.map(({ id, name }) => ({ id, name })),
    (e: unknown) => {
      names = null // try again next time
      throw e
    },
  )
  return names
}

/** The genre list for naming genre ids; undefined until it loads (or when it cannot be loaded). */
export function useGenreNames(): Genre[] | undefined {
  const [list, setList] = useState<Genre[]>()
  useEffect(() => {
    let live = true
    loadNames().then(
      (l) => live && setList(l),
      () => undefined,
    )
    return () => {
      live = false
    }
  }, [])
  return list
}

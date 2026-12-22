import { useState } from 'react'
import { useGenreNames } from '../../app/genres'
import { GENRE_LIMIT_MESSAGE, genresOf, toggleGenre } from '../../lib/genres'
import { Checkbox } from '../../ui'

/** Up to three genres for a release, kept in the order they were ticked. */
export function GenrePicker({ value, onChange }: { value: string[]; onChange: (genres: string[]) => void }) {
  const list = useGenreNames()
  const [full, setFull] = useState(false)
  const chosen = genresOf(value, list)
    .map((g) => g.name)
    .join(', ')
  return (
    <fieldset className="stack tight genre-picker">
      <legend>
        Genres <span className="muted">(optional)</span>
      </legend>
      <p className="muted" style={{ margin: 0, fontSize: 14 }}>
        Choose up to three. They show in the order you choose them, and listeners can browse by them.
      </p>
      {list ? (
        <div className="genre-options">
          {list.map((g) => (
            <Checkbox
              key={g.id}
              label={g.name}
              checked={value.includes(g.id)}
              onChange={(on) => {
                const r = toggleGenre(value, g.id, on)
                setFull(r.full)
                onChange(r.genres)
              }}
            />
          ))}
        </div>
      ) : (
        <p className="muted" style={{ margin: 0 }}>Loading genres…</p>
      )}
      <div role="status" aria-live="polite" className="stack tight">
        {full ? <p className="genre-status is-full">{GENRE_LIMIT_MESSAGE}</p> : null}
        <p className="genre-status muted">{value.length ? `Chosen, in order: ${chosen}.` : 'No genres chosen.'}</p>
      </div>
    </fieldset>
  )
}

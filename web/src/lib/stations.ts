// Pure helpers for stations: their names and why a track was chosen.
import type { Genre, StationReason, StationsData } from '../api/types'
import { genresOf } from './genres'

/** What a station is called: "<title> radio". */
export const stationName = (title: string) => `${title} radio`

/** A genre name inside a sentence: "folk", but "R&B and soul" keeps its capitals. */
const inSentence = (name: string) => (/^[A-Z][a-z]/.test(name) ? name[0]!.toLowerCase() + name.slice(1) : name)

/** "a", "a and b", "a, b and c". */
const listOf = (items: string[]) => (items.length < 2 ? (items[0] ?? '') : `${items.slice(0, -1).join(', ')} and ${items.at(-1)}`)

/** A short hint for the queue: why the station chose this track. */
export function reasonHint(reason: StationReason | undefined, list: Genre[] | undefined): string | null {
  switch (reason?.kind) {
    case 'seed':
      return 'Where the station started'
    case 'shared_genres': {
      const names = genresOf(reason.genres ?? [], list).map((g) => inSentence(g.name))
      return names.length ? `Shares ${listOf(names)}` : 'Close match'
    }
    case 'liked':
      return 'You liked this'
    case 'discovery':
      return 'Something different'
    default:
      return null
  }
}

const count = (n: number, one: string, many: string) => `${n.toLocaleString()} ${n === 1 ? one : many}`

/** The admin page's plain account of the listening data and whether matching is on. */
export function stationsDataSummary(d: StationsData): string {
  const state = d.behaviourMatching
    ? 'Listener-behaviour matching is on.'
    : 'Listener-behaviour matching (“listeners who play this also play that”) is off: stations choose tracks by shared genres and thumbs up and down.'
  const listening = `In the last ${count(d.days, 'day', 'days')}, ${count(d.members, 'member', 'members')} listened, with ${count(d.plays, 'play', 'plays')}, ${count(d.skips, 'skip', 'skips')} and ${count(d.ratings, 'thumbs up or down', 'thumbs up or down')}.`
  const enough = `${count(d.tracksWithListeners, 'track has', 'tracks have')} at least ${count(d.minListeners, 'listener', 'different listeners')}, the least for matching to say anything about a track.`
  return `${state} ${listening} ${enough}`
}

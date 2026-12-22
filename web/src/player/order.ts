// The play order: which queue entry comes after which. The queue keeps its original order;
// the play order is a list of queue indices, shuffled or not. Pure functions, with the random
// source passed in so that tests are repeatable.

export type Repeat = 'off' | 'all' | 'one'
/** Returns a number in [0, 1), like Math.random. */
export type Random = () => number

const pick = (n: number, random: Random): number => Math.min(n - 1, Math.floor(random() * n))

/** Fisher–Yates: a new array in random order. */
export function shuffled<T>(items: readonly T[], random: Random): T[] {
  const out = [...items]
  for (let i = out.length - 1; i > 0; i--) {
    const j = pick(i + 1, random)
    ;[out[i], out[j]] = [out[j]!, out[i]!]
  }
  return out
}

const range = (n: number): number[] => Array.from({ length: n }, (_, i) => i)

/**
 * The play order for a queue of `length` tracks. In order, it is 0, 1, 2…. Shuffled, `first`
 * (the track playing or about to play) comes first and the rest follow in random order; with no
 * `first` (-1) everything is shuffled.
 */
export function makeOrder(length: number, shuffle: boolean, first: number, random: Random): number[] {
  if (!shuffle) return range(length)
  if (first < 0 || first >= length) return shuffled(range(length), random)
  return [first, ...shuffled(range(length).filter((i) => i !== first), random)]
}

/** The queue index after `index` in the play order, or null at the end. */
export function nextIn(order: readonly number[], index: number): number | null {
  const at = order.indexOf(index)
  return at >= 0 && at + 1 < order.length ? order[at + 1]! : null
}

/** The queue index before `index` in the play order, or null at the start. */
export function previousIn(order: readonly number[], index: number): number | null {
  const at = order.indexOf(index)
  return at > 0 ? order[at - 1]! : null
}

/**
 * What plays after `index`: the next in order or, at the end with repeat all, the first of a new
 * round. A shuffled new round is reshuffled and never starts with the track that just ended
 * (unless it is the only one). Returns null when nothing follows.
 */
export function advance(order: readonly number[], index: number, shuffle: boolean, repeat: Repeat, random: Random): { index: number; order: number[] } | null {
  const next = nextIn(order, index)
  if (next !== null) return { index: next, order: [...order] }
  if (repeat !== 'all' || !order.length) return null
  if (!shuffle) return { index: order[0]!, order: [...order] }
  const round = shuffled(order, random)
  if (round.length > 1 && round[0] === index) {
    const j = 1 + pick(round.length - 1, random)
    ;[round[0], round[j]] = [round[j]!, round[0]!]
  }
  return { index: round[0]!, order: round }
}

/**
 * Adds new queue indices to the order. In order they go at the end; shuffled, each goes to a
 * random place after `index` (the track playing), among the tracks not played yet.
 */
export function insertInto(order: readonly number[], index: number, added: readonly number[], shuffle: boolean, random: Random): number[] {
  const out = [...order]
  if (!shuffle) return [...out, ...added]
  const from = out.indexOf(index) + 1
  for (const a of added) out.splice(from + pick(out.length - from + 1, random), 0, a)
  return out
}

/** Takes queue index `removed` out of the order and renumbers the indices after it. */
export function removeFrom(order: readonly number[], removed: number): number[] {
  return order.filter((i) => i !== removed).map((i) => (i > removed ? i - 1 : i))
}

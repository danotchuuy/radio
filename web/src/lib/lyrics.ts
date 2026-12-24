/**
 * Lyrics as lines with optional start times, and the plain-text and LRC formats artists bring
 * them in. Kept free of the DOM so it can be tested.
 */

export type LyricLine = { text: string; timeMs: number | null }

/** `[mm:ss]`, `[mm:ss.x]`, `[mm:ss.xx]` or `[mm:ss.xxx]`, and hours as `[h:mm:ss.xx]`. */
const TIME_TAG = /\[(\d{1,3}):(\d{1,2})(?::(\d{1,2}))?(?:[.:](\d{1,3}))?\]/g
/** LRC's own `[id:value]` lines (title, artist, offset…), so `[Verse: soft]` is not mistaken for one. */
const META_TAG = /^\[(ar|al|ti|au|by|re|ve|la|id|length|offset|tool|lang|#):(.*)\]$/i

/*
 * Markings, the way song-writing tools such as Suno write them (the server reads them the same
 * way, in internal/lyricmarks):
 *
 *   [Verse 1]                                  a line of only [tags] labels a section: not sung, no time
 *   [whispered] I know you're there (you're there)
 *                                              [cues] inside a line are not sung; (parentheses) are
 *                                              backing vocals: sung
 */
const TAG = /\[([^\]]*)\]/g

/** Whether a line is only `[tags]`, such as `[Chorus]` or `[Verse 2] [Female vocals]`. */
export function isSection(text: string): boolean {
  const tags = [...text.matchAll(TAG)].map((m) => m[1]!.trim())
  return tags.some(Boolean) && text.replace(TAG, '').trim() === ''
}

/** A section line's label for display: `[Verse 2] [Female vocals]` → `Verse 2 · Female vocals`. */
export function sectionLabel(text: string): string {
  return [...text.matchAll(TAG)].map((m) => m[1]!.trim()).filter(Boolean).join(' · ')
}

/** Whether a line is sung, and so can have a time: not a gap and not a section label. */
export function isSung(line: { text: string }): boolean {
  return line.text !== '' && !isSection(line.text)
}

export type LinePart = { kind: 'sung' | 'cue' | 'aside'; text: string }

/** A sung line in parts for display: `[cues]` (without their brackets) and `(asides)` apart from the words. */
export function lineParts(text: string): LinePart[] {
  const parts: LinePart[] = []
  let at = 0
  for (const m of text.matchAll(/\[([^\]]*)\]|\([^()]*\)/g)) {
    if (m.index > at) parts.push({ kind: 'sung', text: text.slice(at, m.index) })
    if (m[0].startsWith('[')) {
      if (m[1]!.trim()) parts.push({ kind: 'cue', text: m[1]!.trim() })
    } else parts.push({ kind: 'aside', text: m[0] })
    at = m.index + m[0].length
  }
  if (at < text.length) parts.push({ kind: 'sung', text: text.slice(at) })
  return parts
}

/** Milliseconds from an LRC time tag's parts. */
function tagMs(a: string, b: string, c: string | undefined, frac: string | undefined): number {
  const [h, m, s] = c === undefined ? [0, Number(a), Number(b)] : [Number(a), Number(b), Number(c)]
  const ms = frac ? Math.round(Number(`0.${frac}`) * 1000) : 0
  return ((h * 60 + m) * 60 + s) * 1000 + ms
}

/** Whether the text looks like LRC: at least one line starts with a time tag. */
export function isLrc(text: string): boolean {
  return text.split(/\r?\n/).some((l) => /^\s*\[\d{1,3}:\d{1,2}/.test(l))
}

/**
 * Lines from pasted or imported text. LRC time tags become times (a line with several tags is
 * repeated at each, as LRC means), `[offset:±ms]` is applied, and other `[tag:value]` lines are
 * dropped. Plain text becomes untimed lines.
 */
export function parseLyrics(text: string): LyricLine[] {
  const raw = text.replace(/\r\n?/g, '\n').split('\n')
  if (!isLrc(text)) return trimBlank(raw.map((l) => ({ text: l.trim(), timeMs: null })))

  let offset = 0
  const timed: LyricLine[] = []
  let order = 0
  const seq = new Map<LyricLine, number>()
  for (const line of raw) {
    const trimmed = line.trim()
    const meta = META_TAG.exec(trimmed)
    if (meta && !/^\d/.test(meta[1]!)) {
      // LRC: a positive offset makes lyrics appear sooner.
      if (meta[1]!.toLowerCase() === 'offset') offset = Number(meta[2]) || 0
      continue
    }
    const times: number[] = []
    TIME_TAG.lastIndex = 0
    let rest = trimmed
    let m: RegExpExecArray | null
    while ((m = TIME_TAG.exec(trimmed)) && m.index === trimmed.length - rest.length) {
      times.push(tagMs(m[1]!, m[2]!, m[3], m[4]))
      rest = trimmed.slice(m.index + m[0].length)
    }
    const words = rest.trim()
    if (times.length === 0) {
      // An untimed line in LRC: keep it in place, as a gap or as text without a time.
      const l = { text: words, timeMs: null }
      seq.set(l, order++)
      timed.push(l)
      continue
    }
    for (const t of times) {
      const l = { text: words, timeMs: Math.max(0, t - offset) }
      seq.set(l, order++)
      timed.push(l)
    }
  }
  // Order by time, keeping untimed lines after the timed line before them.
  let lastTime = -1
  const keyed = timed.map((l) => {
    if (l.timeMs !== null) lastTime = l.timeMs
    return { l, key: l.timeMs ?? lastTime, seq: seq.get(l)! }
  })
  keyed.sort((a, b) => a.key - b.key || a.seq - b.seq)
  // An empty timed line in LRC marks an instrumental gap: keep it as a blank line. A section
  // label keeps its place but not its time.
  return trimBlank(keyed.map(({ l }) => (isSung(l) ? l : { text: l.text, timeMs: null })))
}

/** Section names Suno glues to the end of the line before them. */
const GLUED_SECTION = /^(.*[^\s[\]])\s*(\[\s*(?:intro|verse|pre-chorus|prechorus|chorus|post-chorus|bridge|hook|outro|interlude|break|breakdown|build|build-up|drop|instrumental|solo|guitar solo|refrain|end|outro chorus|final chorus)\b[^[\]]*\](?:\s*\[[^[\]]*\])*)$/i

/**
 * Lines from the lyrics in an audio file's tags, read the way the server reads them
 * (internal/media/taglyrics.go). Suno writes its section labels stuck to the end of the line
 * before ("no more waiting time[Verse 1]"): each moves to its own line after a gap. Runs of blank
 * lines become one gap.
 */
export function parseTagLyrics(text: string): LyricLine[] {
  const out: string[] = []
  for (const raw of text.replace(/\r\n?/g, '\n').split('\n')) {
    const line = raw.trim()
    const m = GLUED_SECTION.exec(line)
    if (m && !isSection(m[1]!)) out.push(m[1]!.trim(), '', m[2]!.trim())
    else out.push(line)
  }
  const lines = parseLyrics(out.join('\n'))
  return lines.filter((l, i) => l.text !== '' || (i > 0 && lines[i - 1]!.text !== ''))
}

function trimBlank(lines: LyricLine[]): LyricLine[] {
  let a = 0
  let b = lines.length
  while (a < b && lines[a]!.text === '') a++
  while (b > a && lines[b - 1]!.text === '') b--
  return lines.slice(a, b)
}

/** The lyrics as LRC, for export. Untimed lines, section labels among them, are written without a time. */
export function toLrc(lines: LyricLine[]): string {
  return lines.map((l) => (l.timeMs === null || l.text === '' ? l.text : `[${formatLyricTime(l.timeMs)}]${l.text}`)).join('\n')
}

/** The plain text of the lyrics, one line per line. */
export function toPlainText(lines: LyricLine[]): string {
  return lines.map((l) => l.text).join('\n')
}

/** `m:ss.cc`, the way LRC writes times. */
export function formatLyricTime(ms: number): string {
  const cs = Math.round(Math.max(0, ms) / 10)
  const m = Math.floor(cs / 6000)
  const s = Math.floor((cs % 6000) / 100)
  const c = cs % 100
  return `${m}:${String(s).padStart(2, '0')}.${String(c).padStart(2, '0')}`
}

/** Milliseconds from `m:ss`, `m:ss.c`, `m:ss.cc`, `m:ss.ccc` or plain seconds; null if it is not a time. */
export function parseLyricTime(s: string): number | null {
  const t = s.trim()
  let m = /^(\d{1,3}):(\d{1,2})(?:\.(\d{1,3}))?$/.exec(t)
  if (m && Number(m[2]) < 60) return tagMs(m[1]!, m[2]!, undefined, m[3])
  m = /^(\d{1,5})(?:\.(\d{1,3}))?$/.exec(t)
  if (m) return Number(m[1]) * 1000 + (m[2] ? Math.round(Number(`0.${m[2]}`) * 1000) : 0)
  return null
}

/** Whether every sung line has a time, so a player can highlight along. */
export function isSynced(lines: LyricLine[]): boolean {
  const words = lines.filter(isSung)
  return words.length > 0 && words.every((l) => l.timeMs !== null)
}

/**
 * The line being sung at `positionMs`: the last timed line that has started, or -1 before the
 * first. Blank lines and section labels are never current.
 */
export function activeLine(lines: LyricLine[], positionMs: number): number {
  let found = -1
  for (let i = 0; i < lines.length; i++) {
    const l = lines[i]!
    if (!isSung(l) || l.timeMs === null) continue
    if (l.timeMs > positionMs) break
    found = i
  }
  return found
}

/**
 * New lines from edited text, keeping the time of each line whose text is unchanged. Lines are
 * matched in order, so editing one line only drops that line's time.
 */
export function retime(previous: LyricLine[], text: string): LyricLine[] {
  const next = text.replace(/\r\n?/g, '\n').split('\n').map((t) => t.trim())
  const out: LyricLine[] = []
  let j = 0
  for (const t of next) {
    // Look a little ahead for the same text, so inserting or removing a line keeps the rest.
    let match = -1
    for (let k = j; k < Math.min(previous.length, j + 5); k++) {
      if (previous[k]!.text === t) {
        match = k
        break
      }
    }
    if (match >= 0) {
      out.push({ text: t, timeMs: isSung({ text: t }) ? previous[match]!.timeMs : null })
      j = match + 1
    } else {
      out.push({ text: t, timeMs: null })
    }
  }
  return out
}

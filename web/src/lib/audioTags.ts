import type { Credit } from '../api/types'
import { cleanISRC } from './identifiers'
import { formatLyricTime } from './lyrics'

/** What an audio file says about itself, used to pre-fill the track form. */
export type FileDetails = {
  title: string
  credits: Credit[]
  /** Track number from the tags, when present. */
  trackNumber: number | null
  album: string | null
  /** Whether the title came from the file's tags and not from its name. */
  fromTags: boolean
  /** Cover art embedded in the file, when it is an image the site accepts. */
  cover: Blob | null
  /** The first well-formed ISRC in the tags, as 12 characters, when there is one. */
  isrc: string | null
  /** Lyrics in the tags (Suno and many taggers put them there), as text or LRC; see `lyricsFromTags`. */
  lyrics: string | null
}

/** A picture embedded in an audio file (music-metadata's shape). */
export type EmbeddedPicture = { format: string; data: Uint8Array; type?: string }

const COVER_TYPES = ['image/jpeg', 'image/png', 'image/webp']
export const COVER_MAX_BYTES = 10 * 1024 * 1024

/**
 * Chooses the cover among a file's embedded pictures: the one marked as the front cover if
 * there is one, otherwise the first. Only formats and sizes the site accepts are considered.
 */
export function pickCover(pictures: EmbeddedPicture[] | undefined): EmbeddedPicture | null {
  const usable = (pictures ?? []).filter((p) => {
    const format = p.format.toLowerCase() === 'image/jpg' ? 'image/jpeg' : p.format.toLowerCase()
    return COVER_TYPES.includes(format) && p.data.byteLength > 0 && p.data.byteLength <= COVER_MAX_BYTES
  })
  return usable.find((p) => /front/i.test(p.type ?? '')) ?? usable[0] ?? null
}

function coverBlob(pictures: EmbeddedPicture[] | undefined): Blob | null {
  const p = pickCover(pictures)
  if (!p) return null
  const format = p.format.toLowerCase() === 'image/jpg' ? 'image/jpeg' : p.format.toLowerCase()
  // Copied so the Blob owns plain ArrayBuffer-backed bytes.
  return new Blob([new Uint8Array(p.data)], { type: format })
}

/** The fields of the tag reader's result that this module uses (music-metadata's names). */
export type CommonTags = {
  title?: string
  album?: string
  artists?: string[]
  trackNumber?: number
  composers?: string[]
  writers?: string[]
  lyricists?: string[]
  producers?: string[]
  mixers?: string[]
  engineers?: string[]
  remixers?: string[]
  arrangers?: string[]
  conductors?: string[]
  isrcs?: string[]
  lyrics?: LyricsTag[]
}

/** A lyrics tag (music-metadata's shape): plain text, or lines with times. */
export type LyricsTag = { text?: string; syncText?: { text: string; timestamp?: number }[]; timeStampFormat?: number }

/** music-metadata's TimestampFormat.milliseconds; the other timed format counts MPEG frames. */
const MILLISECONDS = 2
const MAX_LYRICS_CHARS = 100_000

/**
 * The lyrics in a file's tags, or null. Timed lyrics (ID3 SYLT) come back as LRC so their times
 * are kept; otherwise the first tag with text is used (ID3 USLT, Vorbis LYRICS, MP4 ©lyr), which
 * may itself be LRC. Section tags like [Verse] are left as they are, for the editor to read.
 */
export function lyricsFromTags(tags: LyricsTag[] | undefined): string | null {
  const all = tags ?? []
  const timed = all.find((t) => t.timeStampFormat === MILLISECONDS && t.syncText?.some((l) => l.text.trim() && typeof l.timestamp === 'number'))
  const text = timed
    ? timed.syncText!.map((l) => (typeof l.timestamp === 'number' ? `[${formatLyricTime(l.timestamp)}]${l.text.trim()}` : l.text.trim())).join('\n')
    : all.map((t) => t.text ?? '').find((t) => t.trim()) ?? ''
  const clean = text.replace(/\r\n?/g, '\n').trim()
  return clean && clean.length <= MAX_LYRICS_CHARS ? clean : null
}

const ROLES: [Exclude<keyof CommonTags, 'title' | 'album' | 'artists' | 'trackNumber' | 'isrcs' | 'lyrics'>, string][] = [
  ['composers', 'Written by'],
  ['writers', 'Written by'],
  ['lyricists', 'Lyrics by'],
  ['producers', 'Produced by'],
  ['arrangers', 'Arranged by'],
  ['mixers', 'Mixed by'],
  ['engineers', 'Engineered by'],
  ['remixers', 'Remixed by'],
  ['conductors', 'Conducted by'],
]

/** "03 - My Song.flac" → "My Song". */
export function titleFromFileName(name: string): string {
  const base = name.replace(/\.[A-Za-z0-9]{1,5}$/, '')
  const stripped = base.replace(/^\s*\d{1,3}\s*[-._)]\s*/, '').replace(/_/g, ' ').trim()
  return stripped || base.trim()
}

/** Turns the tags of a file into form values, falling back to the file name for the title. */
export function detailsFromTags(tags: CommonTags | null, fileName: string, cover: Blob | null = null): FileDetails {
  const tagTitle = tags?.title?.trim() ?? ''
  const credits: Credit[] = []
  const seen = new Set<string>()
  const add = (role: string, name: string) => {
    const n = name.trim()
    const key = `${role}\n${n.toLowerCase()}`
    if (n && !seen.has(key)) {
      seen.add(key)
      credits.push({ role, name: n })
    }
  }
  // One performer is the uploading artist, already shown on the page. Several are worth crediting.
  const artists = (tags?.artists ?? []).filter((a) => a.trim())
  if (artists.length > 1) for (const a of artists) add('Performed by', a)
  for (const [field, role] of ROLES) {
    for (const n of tags?.[field] ?? []) add(role, n)
  }
  const no = tags?.trackNumber
  const isrc = (tags?.isrcs ?? []).map(cleanISRC).find((c) => c.ok)
  return {
    title: tagTitle || titleFromFileName(fileName),
    credits,
    trackNumber: typeof no === 'number' && no > 0 ? no : null,
    album: tags?.album?.trim() || null,
    fromTags: tagTitle !== '',
    cover,
    isrc: isrc?.ok ? isrc.value : null,
    lyrics: lyricsFromTags(tags?.lyrics),
  }
}

/**
 * Reads the tags of an audio file in the browser. The file is not uploaded for this.
 * A file with no readable tags still gives a title from its name.
 */
export async function readFileDetails(file: File): Promise<FileDetails> {
  try {
    // Loaded on demand: the tag reader is only needed on the artist's upload screens.
    const { parseBlob } = await import('music-metadata')
    const meta = await parseBlob(file, { duration: false })
    // Assigned without a cast, so a renamed field in the library fails the type check.
    const common: CommonTags = meta.common
    return detailsFromTags(common, file.name, coverBlob(meta.common.picture))
  } catch {
    return detailsFromTags(null, file.name)
  }
}

/**
 * Only the lyrics in an audio file's tags, read in the browser; null when there are none or the
 * file cannot be read.
 */
export async function readFileLyrics(file: File): Promise<string | null> {
  try {
    const { parseBlob } = await import('music-metadata')
    const meta = await parseBlob(file, { duration: false, skipCovers: true })
    return lyricsFromTags(meta.common.lyrics)
  } catch {
    return null
  }
}

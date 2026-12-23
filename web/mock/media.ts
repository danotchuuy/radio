// Audio for the mock back end, generated in memory so that no binary files are committed.
import { createCipheriv, randomBytes } from 'node:crypto'
import { crc32, deflateSync } from 'node:zlib'

/** A 30-second mono WAV: a soft two-note tone that differs per track. The preview clip. */
export function previewWav(seed: number, seconds = 30): Buffer {
  const rate = 22050
  const n = rate * seconds
  const buf = Buffer.alloc(44 + n * 2)
  buf.write('RIFF', 0)
  buf.writeUInt32LE(36 + n * 2, 4)
  buf.write('WAVEfmt ', 8)
  buf.writeUInt32LE(16, 16)
  buf.writeUInt16LE(1, 20)
  buf.writeUInt16LE(1, 22)
  buf.writeUInt32LE(rate, 24)
  buf.writeUInt32LE(rate * 2, 28)
  buf.writeUInt16LE(2, 32)
  buf.writeUInt16LE(16, 34)
  buf.write('data', 36)
  buf.writeUInt32LE(n * 2, 40)
  const notes = [220, 247, 262, 294, 330, 392]
  const f1 = notes[seed % notes.length]!
  const f2 = notes[(seed + 2) % notes.length]! * 1.5
  for (let i = 0; i < n; i++) {
    const t = i / rate
    const beat = Math.floor(t * 2) % 2 === 0 ? f1 : f2
    const env = Math.min(1, t * 4, (seconds - t) * 2) * (0.6 + 0.4 * Math.sin(2 * Math.PI * 0.5 * t))
    const s = Math.sin(2 * Math.PI * beat * t) * 0.18 * env
    buf.writeInt16LE(Math.round(s * 32767), 44 + i * 2)
  }
  return buf
}

// One silent AAC-LC stereo frame (the same bytes hls.js uses to fill gaps), wrapped in ADTS.
// The member stream in the mock is therefore SILENT: it exists to exercise the real player
// path (encrypted HLS, a token on every request, heartbeats), not to sound like anything.
const SILENT = Buffer.from([0x21, 0x00, 0x49, 0x90, 0x02, 0x19, 0x00, 0x23, 0x80])
const SAMPLE_RATE = 44100
const FRAME_SAMPLES = 1024

function adtsFrame(): Buffer {
  const len = 7 + SILENT.length
  const h = Buffer.from([0xff, 0xf1, 0x50, 0x80 | (len >> 11), (len >> 3) & 0xff, ((len & 7) << 5) | 0x1f, 0xfc])
  return Buffer.concat([h, SILENT])
}

export const SEGMENT_FRAMES = 172
export const SEGMENT_SECONDS = (SEGMENT_FRAMES * FRAME_SAMPLES) / SAMPLE_RATE
export const SEGMENT_COUNT = 10
export const STREAM_MS = Math.round(SEGMENT_SECONDS * SEGMENT_COUNT * 1000)

const plainSegment = Buffer.concat(Array.from({ length: SEGMENT_FRAMES }, adtsFrame))

/** The per-track AES-128 key, as the edge Worker would serve it at /hls/{trackId}/key. */
const keys = new Map<string, Buffer>()
export function trackKey(trackId: string): Buffer {
  let k = keys.get(trackId)
  if (!k) keys.set(trackId, (k = randomBytes(16)))
  return k
}

/** Segment `sn`, encrypted the way HLS AES-128 expects when no IV is given: IV = sequence number. */
export function encryptedSegment(trackId: string, sn: number): Buffer {
  const iv = Buffer.alloc(16)
  iv.writeUInt32BE(sn, 12)
  const c = createCipheriv('aes-128-cbc', trackKey(trackId), iv)
  return Buffer.concat([c.update(plainSegment), c.final()])
}

export function playlist(): string {
  const lines = ['#EXTM3U', '#EXT-X-VERSION:3', `#EXT-X-TARGETDURATION:${Math.ceil(SEGMENT_SECONDS)}`, '#EXT-X-MEDIA-SEQUENCE:0', '#EXT-X-PLAYLIST-TYPE:VOD', '#EXT-X-KEY:METHOD=AES-128,URI="key"']
  for (let i = 0; i < SEGMENT_COUNT; i++) lines.push(`#EXTINF:${SEGMENT_SECONDS.toFixed(5)},`, `seg${i}.aac`)
  lines.push('#EXT-X-ENDLIST', '')
  return lines.join('\n')
}

/** The cover's base hue, from its id (FNV-1a, so ids that differ in one digit get far-apart hues). */
export function artHue(id: string): number {
  let h = 0x811c9dc5
  for (const ch of id) h = Math.imul(h ^ ch.charCodeAt(0), 0x01000193) >>> 0
  return h % 360
}

/** What the server would report as the cover's colour: its most prominent tone, as `#rrggbb`. */
export function artColor(id: string): string {
  const h = artHue(id), s = 0.7, l = 0.4
  const f = (n: number) => {
    const k = (n + h / 30) % 12
    const v = l - s * Math.min(l, 1 - l) * Math.max(-1, Math.min(k - 3, 9 - k, 1))
    return Math.round(v * 255).toString(16).padStart(2, '0')
  }
  return `#${f(0)}${f(8)}${f(4)}`
}

/** Adds `artworkColor` beside every mock `artworkUrl` in a response, and `imageColor` on artist pages, as the server does. */
export function withArtworkColors(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(withArtworkColors)
  if (!value || typeof value !== 'object') return value
  const out: Record<string, unknown> = {}
  for (const [k, v] of Object.entries(value)) out[k] = withArtworkColors(v)
  const m = typeof out.artworkUrl === 'string' ? /^\/mock-media\/art\/(.+)\.svg$/.exec(out.artworkUrl) : null
  if (m) out.artworkColor = artColor(m[1]!)
  // An artist page (an ArtistCard with a bio) carries its photo's colour too.
  const photo = 'bio' in out && typeof out.imageUrl === 'string' ? /^\/mock-media\/art\/(.+)\.svg$/.exec(out.imageUrl) : null
  if (photo) out.imageColor = artColor(photo[1]!)
  return out
}

/** Square cover art as SVG, coloured from the id. */
export function artSvg(id: string, label: string): string {
  const h = artHue(id)
  const esc = label.replace(/[<>&"]/g, '')
  return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 400 400"><defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="hsl(${h} 70% 40%)"/><stop offset="1" stop-color="hsl(${(h + 70) % 360} 70% 25%)"/></linearGradient></defs><rect width="400" height="400" fill="url(#g)"/><circle cx="${100 + (h % 200)}" cy="${120 + (h % 160)}" r="${60 + (h % 80)}" fill="rgb(255 255 255 / 0.12)"/><text x="24" y="368" font-family="system-ui,sans-serif" font-size="28" font-weight="700" fill="rgb(255 255 255 / 0.92)">${esc.slice(0, 22)}</text></svg>`
}

/** A square PNG of one colour: the app icons the server would generate. */
export function solidPng(size: number, hex: string): Buffer {
  const rgb = /^#([0-9a-f]{6})$/i.test(hex) ? Buffer.from(hex.slice(1), 'hex') : Buffer.from([0x3b, 0x6f, 0xd4])
  const chunk = (type: string, data: Buffer) => {
    const head = Buffer.alloc(8)
    head.writeUInt32BE(data.length, 0)
    head.write(type, 4)
    const crc = Buffer.alloc(4)
    crc.writeUInt32BE(crc32(Buffer.concat([head.subarray(4), data])), 0)
    return Buffer.concat([head, data, crc])
  }
  const ihdr = Buffer.alloc(13)
  ihdr.writeUInt32BE(size, 0)
  ihdr.writeUInt32BE(size, 4)
  ihdr[8] = 8 // bit depth
  ihdr[9] = 2 // truecolour
  // Each row: filter byte 0, then RGB per pixel.
  const row = Buffer.concat([Buffer.from([0]), ...Array.from({ length: size }, () => rgb)])
  const pixels = Buffer.concat(Array.from({ length: size }, () => row))
  return Buffer.concat([Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]), chunk('IHDR', ihdr), chunk('IDAT', deflateSync(pixels)), chunk('IEND', Buffer.alloc(0))])
}

import type { Platform } from '../api/types'

// The platform a profile link points to, worked out from its address with the same rules as the
// server (internal/links): the host, lower-cased, without a trailing dot and then without a leading
// `www.` and then `m.`, must be one of these exactly, or end in `.bandcamp.com`. Anything else,
// including an address that is not http or https, is a website.

/** The known platforms in the order the server lists them. */
export const KNOWN_PLATFORMS = ['twitch', 'youtube', 'instagram', 'tiktok', 'bandcamp', 'soundcloud', 'spotify', 'bluesky'] as const satisfies readonly Platform[]

/** The display name the server saves as the label of a known-platform link sent without one. */
export const PLATFORM_NAMES: Record<Platform, string> = {
  twitch: 'Twitch',
  youtube: 'YouTube',
  instagram: 'Instagram',
  tiktok: 'TikTok',
  bandcamp: 'Bandcamp',
  soundcloud: 'SoundCloud',
  spotify: 'Spotify',
  bluesky: 'Bluesky',
  website: 'Website',
}

const HOSTS: Record<string, Platform> = {
  'twitch.tv': 'twitch',
  'youtube.com': 'youtube',
  'youtu.be': 'youtube',
  'music.youtube.com': 'youtube',
  'instagram.com': 'instagram',
  'tiktok.com': 'tiktok',
  'bandcamp.com': 'bandcamp',
  'soundcloud.com': 'soundcloud',
  'on.soundcloud.com': 'soundcloud',
  'open.spotify.com': 'spotify',
  'spotify.link': 'spotify',
  'bsky.app': 'bluesky',
}

export function platformOf(raw: string): Platform {
  const s = raw.trim()
  // The server's parser needs the two slashes to find a host; the browser's does not.
  if (!/^https?:\/\//i.test(s)) return 'website'
  let host: string
  try {
    host = new URL(s).hostname.toLowerCase()
  } catch {
    return 'website'
  }
  if (host.endsWith('.')) host = host.slice(0, -1)
  for (const p of ['www.', 'm.']) if (host.startsWith(p)) host = host.slice(p.length)
  if (Object.hasOwn(HOSTS, host)) return HOSTS[host]!
  if (host.endsWith('.bandcamp.com')) return 'bandcamp'
  return 'website'
}

/** The text a link is shown with: its label, or the platform's name when a known platform has none. */
export const linkText = (l: { label: string; url: string }) => l.label.trim() || PLATFORM_NAMES[platformOf(l.url)]

// Icons for the platforms an artist links to. The brand glyphs come from simple-icons (CC0), one
// import each so the rest of the set stays out of the bundle. They are drawn in one colour and
// hidden from assistive technology: the platform's name or the link's label is always shown next to them.
import { siBandcamp, siBluesky, siInstagram, siSoundcloud, siSpotify, siTiktok, siTwitch, siYoutube } from 'simple-icons'
import type { Platform } from '../api/types'

const GLYPHS: Record<Exclude<Platform, 'website'>, { path: string }> = {
  twitch: siTwitch,
  youtube: siYoutube,
  instagram: siInstagram,
  tiktok: siTiktok,
  bandcamp: siBandcamp,
  soundcloud: siSoundcloud,
  spotify: siSpotify,
  bluesky: siBluesky,
}

export function PlatformIcon({ platform, size = 18 }: { platform: Platform; size?: number }) {
  const base = { width: size, height: size, viewBox: '0 0 24 24', 'aria-hidden': true, focusable: false, className: 'platform-icon', 'data-platform': platform } as const
  if (platform === 'website') {
    // A globe, in the line style of the player icons.
    return (
      <svg {...base} fill="none" stroke="currentColor" strokeWidth={2} strokeLinecap="round" strokeLinejoin="round">
        <circle cx="12" cy="12" r="9" />
        <path d="M3 12h18M12 3a14 14 0 0 1 0 18M12 3a14 14 0 0 0 0 18" />
      </svg>
    )
  }
  return (
    <svg {...base} fill="currentColor">
      <path d={GLYPHS[platform].path} />
    </svg>
  )
}

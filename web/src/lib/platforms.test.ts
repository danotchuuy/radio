import { describe, expect, it } from 'vitest'
import { KNOWN_PLATFORMS, linkText, PLATFORM_NAMES, platformOf } from './platforms'

describe('platformOf', () => {
  it('knows each platform by its hosts, with or without www. or m.', () => {
    const cases: Record<string, string> = {
      'https://www.twitch.tv/someone': 'twitch',
      'https://m.twitch.tv/someone': 'twitch',
      'https://twitch.tv/someone': 'twitch',
      'http://twitch.tv/someone': 'twitch',
      'https://youtu.be/abc': 'youtube',
      'https://music.youtube.com/channel/x': 'youtube',
      'https://www.YouTube.com/@band': 'youtube',
      'https://m.youtube.com/@band': 'youtube',
      'https://www.instagram.com/band/': 'instagram',
      'https://www.tiktok.com/@band': 'tiktok',
      'https://theband.bandcamp.com/': 'bandcamp',
      'https://bandcamp.com/theband': 'bandcamp',
      'https://soundcloud.com/band': 'soundcloud',
      'https://on.soundcloud.com/abc': 'soundcloud',
      'https://open.spotify.com/artist/1': 'spotify',
      'https://spotify.link/abc': 'spotify',
      'https://bsky.app/profile/band.example': 'bluesky',
      'HTTPS://TWITCH.TV/someone': 'twitch',
      '  https://twitch.tv/someone  ': 'twitch',
      'https://twitch.tv:443/someone': 'twitch',
      'https://www.twitch.tv./trailing-dot-is-ok': 'twitch',
      'https://www.m.twitch.tv/x': 'twitch',
    }
    for (const [url, want] of Object.entries(cases)) expect(platformOf(url), url).toBe(want)
  })

  it('treats look-alike hosts and anything else as a website', () => {
    for (const url of [
      'https://twitch.tv.evil.example/someone',
      'https://nottwitch.tv/someone',
      'https://evilbandcamp.com/x',
      'https://example.com/twitch.tv',
      'https://twitch.tv@evil.example/x',
      'https://spotify.com/artist/1',
      'https://m.www.twitch.tv/x',
      'https://youtube.com.evil.example/',
      'ftp://twitch.tv/x',
      'https:twitch.tv/x',
      'twitch.tv/someone',
      'not a url',
      '',
    ])
      expect(platformOf(url), url).toBe('website')
  })

  it('names every platform', () => {
    for (const p of [...KNOWN_PLATFORMS, 'website' as const]) expect(PLATFORM_NAMES[p]).toBeTruthy()
  })

  it('shows a known platform without a label by its name', () => {
    expect(linkText({ label: '', url: 'https://youtu.be/x' })).toBe('YouTube')
    expect(linkText({ label: 'Shop', url: 'https://theband.bandcamp.com/' })).toBe('Shop')
  })
})

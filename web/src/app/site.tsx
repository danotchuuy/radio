import { createContext, useContext } from 'react'
import type { Site } from '../api/types'
import { formatMoney } from '../lib/format'

export const SiteContext = createContext<Site | null>(null)

/** The site's name, contacts and branding, fetched once from GET /api/site. */
export function useSite(): Site {
  const site = useContext(SiteContext)
  if (!site) throw new Error('useSite needs a SiteContext provider')
  return site
}

/** Formats cents in the site's currency. */
export function useMoney(): (cents: number) => string {
  const { currency } = useSite()
  return (cents) => formatMoney(cents, currency)
}

/**
 * Fills in what an operator may have left unset, so no page prints an empty name or a broken
 * contact link: the legal entity falls back to the site name, and the copyright address to the
 * support address.
 */
export function normalizeSite(site: Site): Site {
  return {
    ...site,
    legalEntityName: site.legalEntityName || site.name,
    copyrightEmail: site.copyrightEmail || site.supportEmail,
  }
}

/** Applies branding that lives outside React: accent colour, theme colour, icon, base title. */
export function applyBranding(site: Site, doc: Document = document): void {
  if (/^#[0-9a-f]{3,8}$/i.test(site.accentColor)) {
    doc.documentElement.style.setProperty('--brand-accent', site.accentColor)
    doc.documentElement.style.setProperty('--brand-on-accent', readableOn(site.accentColor))
    // The browser and the installed app colour their title bar with it, as the manifest does.
    let meta = doc.querySelector<HTMLMetaElement>('meta[name="theme-color"]')
    if (!meta) {
      meta = doc.createElement('meta')
      meta.name = 'theme-color'
      doc.head.appendChild(meta)
    }
    meta.content = site.accentColor
  }
  if (site.iconUrl) {
    let link = doc.querySelector<HTMLLinkElement>('link[rel="icon"]')
    if (!link) {
      link = doc.createElement('link')
      link.rel = 'icon'
      doc.head.appendChild(link)
    }
    link.href = site.iconUrl
  }
  doc.title = site.name
}

/** `Page — Site name`, or just the site name. */
export function pageTitle(site: Site, page?: string): string {
  return page ? `${page} — ${site.name}` : site.name
}

/** Black or white, whichever reads better on the given hex colour (WCAG relative luminance). */
export function readableOn(hex: string): '#000000' | '#ffffff' {
  let h = hex.replace('#', '')
  if (h.length === 3 || h.length === 4) h = [...h].map((c) => c + c).join('')
  const channel = (i: number) => {
    const v = parseInt(h.slice(i, i + 2), 16) / 255
    return v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4
  }
  const lum = 0.2126 * channel(0) + 0.7152 * channel(2) + 0.0722 * channel(4)
  // Contrast against white is 1.05 / (lum + 0.05); against black it is (lum + 0.05) / 0.05.
  return 1.05 / (lum + 0.05) >= (lum + 0.05) / 0.05 ? '#ffffff' : '#000000'
}

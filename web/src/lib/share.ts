// Addresses of the public pages people share. The server puts link-preview tags on these paths.

export const trackPath = (id: string) => `/tracks/${encodeURIComponent(id)}`
export const releasePath = (id: string) => `/releases/${encodeURIComponent(id)}`
export const artistPath = (slug: string) => `/artists/${encodeURIComponent(slug)}`

/**
 * The absolute address of an in-app path: on the site's public base URL when it is set to an
 * http(s) address, else on the origin the page was loaded from. Any path on the base URL is kept.
 */
export function shareUrl(path: string, baseUrl: string | null | undefined, origin: string): string {
  const base = usableBase(baseUrl) ?? origin.replace(/\/+$/, '')
  return base + (path.startsWith('/') ? path : `/${path}`)
}

function usableBase(baseUrl: string | null | undefined): string | null {
  const raw = baseUrl?.trim()
  if (!raw) return null
  try {
    const u = new URL(raw)
    if (u.protocol !== 'https:' && u.protocol !== 'http:') return null
    return (u.origin + u.pathname).replace(/\/+$/, '')
  } catch {
    return null
  }
}

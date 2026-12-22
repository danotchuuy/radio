import { ShareIcon } from './icons'
import { useSite } from './site'
import { shareUrl } from '../lib/share'
import { Button, useToast } from '../ui'

/**
 * Shares an in-app page: the system share sheet where the browser has one (phones), else the
 * absolute address goes to the clipboard.
 */
export function useShare(): (title: string, path: string) => Promise<void> {
  const site = useSite()
  const toast = useToast()
  return async (title, path) => {
    const url = shareUrl(path, site.baseUrl, location.origin)
    if (typeof navigator.share === 'function') {
      try {
        await navigator.share({ title, url })
        return
      } catch (e) {
        // The person closed the share sheet.
        if (e instanceof DOMException && e.name === 'AbortError') return
        // Otherwise the sheet could not open here: copy instead.
      }
    }
    try {
      await navigator.clipboard.writeText(url)
      toast('Link copied')
    } catch {
      toast(`The link could not be copied. Here it is: ${url}`, { tone: 'error' })
    }
  }
}

/**
 * A Share button for a page: an icon in lists and the player, a labelled button on a page itself.
 * `title` goes to the share sheet; `name` (default: the title) labels the icon for screen readers.
 */
export function ShareButton({ title, path, icon, name }: { title: string; path: string; icon?: boolean; name?: string }) {
  const share = useShare()
  if (icon) {
    return (
      <button type="button" className="icon-button" aria-label={`Share ${name ?? title}`} onClick={() => void share(title, path)}>
        <ShareIcon />
      </button>
    )
  }
  return <Button label="Share" icon={<ShareIcon />} onClick={() => void share(title, path)} />
}

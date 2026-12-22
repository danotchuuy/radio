import { useEffect, useRef, useState, type ReactNode } from 'react'
import { Link as RouterLink, NavLink, useLocation, useNavigate } from 'react-router'
import { api } from '../api/client'
import { PlayerBar } from '../player/PlayerBar'
import { usePlayer } from '../player/PlayerContext'
import { cleanQuery } from '../lib/search'
import { Button, Menu, Notice, TextField } from '../ui'
import { useSession } from './session'
import { useSite } from './site'

/** The site logo, falling back to the site name as text when there is no image. */
export function Brand({ to = '/browse' }: { to?: string }) {
  const site = useSite()
  const [broken, setBroken] = useState(false)
  return (
    <RouterLink to={to} className="brand">
      {site.logoUrl && !broken ? (
        <img src={site.logoUrl} alt={site.name} height={28} onError={() => setBroken(true)} />
      ) : (
        <span className="brand-name">{site.name}</span>
      )}
    </RouterLink>
  )
}

/** A compact search field for wide screens; Enter opens the results on Browse, which has its own field. */
function TopSearch() {
  const navigate = useNavigate()
  const [q, setQ] = useState('')
  const go = () => {
    const term = cleanQuery(q)
    if (!term) return
    setQ('')
    navigate(`/browse?q=${encodeURIComponent(term)}`)
  }
  return (
    <div className="topbar-search" role="search">
      <TextField label="Search the site" hideLabel type="search" value={q} onChange={setQ} onEnter={go} placeholder="Search" />
    </div>
  )
}

export function Shell({ children }: { children: ReactNode }) {
  const site = useSite()
  const { user } = useSession()
  const player = usePlayer()
  const location = useLocation()
  const main = useRef<HTMLElement>(null)

  // Move focus to the page on navigation so keyboard and screen-reader users land on new content.
  const first = useRef(true)
  useEffect(() => {
    if (first.current) {
      first.current = false
      return
    }
    main.current?.focus({ preventScroll: true })
    window.scrollTo(0, 0)
  }, [location.pathname])

  const logout = async () => {
    player.stop()
    try {
      await api.logout()
    } catch {
      // Already signed out on the server is fine.
    }
    // A full page load, not a client-side move: clearing the session in place would make a
    // guarded page (such as account settings) bounce to the sign-in form first.
    window.location.assign('/browse')
  }

  const membership = user?.membership
  const signInHref = `/login?next=${encodeURIComponent(location.pathname + location.search)}`

  return (
    <div className="shell">
      <a className="skip-link" href="#main">
        Skip to content
      </a>
      <header className="topbar">
        <Brand />
        <nav className="nav" aria-label="Main">
          <NavLink to="/browse" className="nav-link">
            Browse
          </NavLink>
          {user ? (
            <NavLink to="/library" className="nav-link">
              Library
            </NavLink>
          ) : null}
          {user ? (
            <NavLink to="/membership" className="nav-link">
              Membership
            </NavLink>
          ) : null}
          {user?.artistId ? (
            <NavLink to="/artist" className="nav-link">
              Artist
            </NavLink>
          ) : null}
          {user?.isAdmin ? (
            <NavLink to="/admin/takedowns" className="nav-link">
              Admin
            </NavLink>
          ) : null}
        </nav>
        <div className="topbar-end">
          {location.pathname === '/browse' || location.pathname === '/' ? null : <TopSearch />}
          {user ? (
            <>
              {!membership?.active ? <Button label="Join" variant="primary" size="sm" href="/membership" /> : null}
              <Menu
                label={user.displayName || user.email}
                items={[
                  { label: 'Account settings', href: '/account' },
                  { label: 'Membership', href: '/membership' },
                  { label: 'Where my subscription went', href: '/membership/subscription' },
                  user.artistId ? { label: 'Artist dashboard', href: '/artist' } : { label: 'Upload your music', href: '/artist/start' },
                  { label: 'Log out', onSelect: () => void logout() },
                ]}
              />
            </>
          ) : (
            <>
              <Button label="Log in" variant="ghost" size="sm" href={signInHref} />
              <Button label="Join" variant="primary" size="sm" href="/membership" />
            </>
          )}
        </div>
      </header>

      {membership?.status === 'past_due' ? (
        <div className="shell-notice">
          <Notice tone="warning" title="Your last payment did not go through" action={<Button label="Fix payment" size="sm" href="/membership" />}>
            Update your card to keep streaming.
          </Notice>
        </div>
      ) : null}

      <main id="main" ref={main} tabIndex={-1} className="main">
        <div key={location.pathname} className="t-page">
          {children}
        </div>
      </main>

      <footer className="footer">
        <nav aria-label="Legal and policies" className="footer-links">
          <RouterLink to="/legal/terms">Terms</RouterLink>
          <RouterLink to="/legal/privacy">Privacy</RouterLink>
          <RouterLink to="/legal/copyright">Copyright and takedowns</RouterLink>
          <RouterLink to="/legal/content">Content rules</RouterLink>
          <RouterLink to="/legal/upload-terms">Upload terms</RouterLink>
          {site.supportEmail ? <a href={`mailto:${site.supportEmail}`}>Contact</a> : null}
        </nav>
        <p className="muted">
          © {new Date().getFullYear()} {site.legalEntityName}{site.tagline ? `. ${site.tagline}` : ''}
        </p>
      </footer>

      <PlayerBar />
    </div>
  )
}

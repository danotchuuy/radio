import { useEffect, type ReactNode } from 'react'
import { Navigate, useLocation } from 'react-router'
import { isApiError } from '../api/client'
import { Button, EmptyState, Notice, Spinner } from '../ui'
import type { Query } from './useQuery'
import { useSession } from './session'
import { pageTitle, useSite } from './site'

export function errorMessage(e: unknown): string {
  if (e instanceof Error && e.message) return e.message
  return 'Something went wrong. Try again.'
}

export function Loading({ label = 'Loading' }: { label?: string }) {
  return (
    <div className="state-center" role="status" aria-live="polite">
      <Spinner label={label} />
      <span className="muted">{label}…</span>
    </div>
  )
}

/** Sends the visitor to log in and brings them back afterwards. */
export function LoginRedirect() {
  const loc = useLocation()
  const next = loc.pathname + loc.search
  return <Navigate to={`/login?next=${encodeURIComponent(next)}`} replace />
}

export function JoinPrompt({ message }: { message?: string }) {
  return (
    <EmptyState
      title="This is for members"
      description={message ?? 'Join to stream every track. Your subscription is split among the artists you listen to.'}
      actions={<Button label="See membership" variant="primary" href="/membership" />}
    />
  )
}

/** Shows an API error. 401 goes to the login page; 402 asks the visitor to join. */
export function ErrorView({ error, retry }: { error: unknown; retry?: () => void }) {
  const { refresh } = useSession()
  const unauth = isApiError(error, 'unauthenticated')
  useEffect(() => {
    // The session ended on the server: make the header agree before redirecting.
    if (unauth) void refresh()
  }, [unauth, refresh])
  if (unauth) return <LoginRedirect />
  if (isApiError(error, 'membership_required')) return <JoinPrompt />
  if (isApiError(error, 'not_found')) {
    return <EmptyState title="Not found" description="This page does not exist, or it has been removed." actions={<Button label="Browse music" href="/browse" />} />
  }
  if (isApiError(error, 'forbidden')) {
    return <EmptyState title="Not allowed" description="Your account does not have access to this page." actions={<Button label="Browse music" href="/browse" />} />
  }
  return (
    <div role="alert">
      <Notice tone="error" title="This could not be loaded" action={retry ? <Button label="Try again" size="sm" onClick={retry} /> : undefined}>
        {errorMessage(error)}
      </Notice>
    </div>
  )
}

/** Inline error for a failed form submission or button action. */
export function ActionError({ error }: { error: unknown }) {
  if (!error) return null
  const text = isApiError(error, 'unauthenticated')
    ? 'You are signed out. Log in and try again.'
    : isApiError(error, 'billing_unconfigured')
      ? 'Payments are not set up yet. Try again later.'
    : isApiError(error, 'rate_limited')
      ? 'Too many attempts. Wait a moment and try again.'
      : errorMessage(error)
  return (
    <div role="alert">
      <Notice tone="error" title={text} />
    </div>
  )
}

/** Renders loading, error or the loaded data. Keeps showing old data while reloading. */
export function QueryView<T>({ query, children, label }: { query: Query<T>; children: (data: T) => ReactNode; label?: string }) {
  if (query.data !== undefined) return <>{children(query.data)}</>
  if (query.error) return <ErrorView error={query.error} retry={query.reload} />
  return <Loading label={label} />
}

/** Sets the document title for a screen. */
export function useTitle(page?: string): void {
  const site = useSite()
  useEffect(() => {
    document.title = pageTitle(site, page)
  }, [site, page])
}

export function Page({ title, children, actions, intro, wide }: { title: string; children: ReactNode; actions?: ReactNode; intro?: ReactNode; wide?: boolean }) {
  useTitle(title)
  return (
    <div className={wide ? 'page page-wide' : 'page'}>
      <header className="page-head">
        <div>
          <h1 className="page-title">{title}</h1>
          {intro ? <p className="muted">{intro}</p> : null}
        </div>
        {actions ? <div className="row">{actions}</div> : null}
      </header>
      {children}
    </div>
  )
}

export function Section({ title, children, actions }: { title: string; children: ReactNode; actions?: ReactNode }) {
  return (
    <section className="section">
      <div className="section-head">
        <h2 className="section-title">{title}</h2>
        {actions ? <div className="row">{actions}</div> : null}
      </div>
      {children}
    </section>
  )
}

export function RequireUser({ children }: { children: ReactNode }) {
  const { user } = useSession()
  if (!user) return <LoginRedirect />
  return <>{children}</>
}

export function RequireArtist({ children }: { children: ReactNode }) {
  const { user } = useSession()
  if (!user) return <LoginRedirect />
  if (!user.artistId) return <Navigate to="/artist/start" replace />
  return <>{children}</>
}

export function RequireAdmin({ children }: { children: ReactNode }) {
  const { user } = useSession()
  if (!user) return <LoginRedirect />
  if (!user.isAdmin) {
    return <EmptyState title="Not allowed" description="This page is for site administrators." actions={<Button label="Browse music" href="/browse" />} />
  }
  return <>{children}</>
}

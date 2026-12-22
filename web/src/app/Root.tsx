import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { BrowserRouter } from 'react-router'
import { api } from '../api/client'
import type { Me, Site, User } from '../api/types'
import { PlayerController } from '../player/controller'
import { PlayerContext } from '../player/PlayerContext'
import { hasGrantedAccess, useMyAccess } from './access'
import { UiProvider } from '../ui'
import { ConfirmGate } from './ConfirmGate'
import { NamePrompt } from './NamePrompt'
import { AppRoutes } from './routes'
import { SessionContext, type SessionValue } from './session'
import { applyBranding, normalizeSite, SiteContext } from './site'

type Boot = { status: 'loading' } | { status: 'error'; message: string } | { status: 'ready'; site: Site }

/** Loads the site settings and the session before anything that needs them is drawn. */
export function Root() {
  const [boot, setBoot] = useState<Boot>({ status: 'loading' })
  const [user, setUser] = useState<User | null>(null)
  const [attempt, setAttempt] = useState(0)
  const userRef = useRef<User | null>(null)

  const store = useCallback((next: User | null) => {
    userRef.current = next
    setUser(next)
  }, [])

  useEffect(() => {
    const ctrl = new AbortController()
    Promise.all([api.site(ctrl.signal).then(normalizeSite), api.me(ctrl.signal)]).then(
      ([site, me]) => {
        applyBranding(site)
        store(me.user)
        setBoot({ status: 'ready', site })
      },
      (e: unknown) => {
        if (ctrl.signal.aborted) return
        setBoot({ status: 'error', message: e instanceof Error ? e.message : 'Unknown error' })
      },
    )
    return () => ctrl.abort()
  }, [attempt, store])

  const player = useMemo(() => new PlayerController({ api, getUser: () => userRef.current, hasGrant: (artistId) => hasGrantedAccess(userRef.current, artistId) }), [])
  useEffect(() => {
    const onHide = () => player.handlePageHide()
    window.addEventListener('pagehide', onHide)
    return () => window.removeEventListener('pagehide', onHide)
  }, [player])

  const setMe = useCallback((me: Me) => store(me.user), [store])
  const refresh = useCallback(async () => {
    const me = await api.me()
    store(me.user)
    return me.user
  }, [store])
  const session = useMemo<SessionValue>(() => ({ user, setMe, refresh }), [user, setMe, refresh])
  // Load the artists who gave a non-member access, so the player knows wherever playback starts.
  useMyAccess(user, { onlyNonMembers: true })

  if (boot.status !== 'ready') {
    return (
      <UiProvider>
        <div className="boot" role={boot.status === 'error' ? 'alert' : 'status'}>
          {boot.status === 'loading' ? (
            <p className="muted">Loading…</p>
          ) : (
            <>
              <p>The site could not be loaded.</p>
              <p className="muted">{boot.message}</p>
              <button
                type="button"
                className="plain-button"
                onClick={() => {
                  setBoot({ status: 'loading' })
                  setAttempt((a) => a + 1)
                }}
              >
                Try again
              </button>
            </>
          )}
        </div>
      </UiProvider>
    )
  }

  return (
    <SiteContext.Provider value={boot.site}>
      <SessionContext.Provider value={session}>
        <PlayerContext.Provider value={player}>
          <BrowserRouter>
            <UiProvider>
              <AppRoutes />
              <ConfirmGate />
              <NamePrompt />
            </UiProvider>
          </BrowserRouter>
        </PlayerContext.Provider>
      </SessionContext.Provider>
    </SiteContext.Provider>
  )
}

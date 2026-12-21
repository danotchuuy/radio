import { useEffect, useRef, useState } from 'react'
import { api } from '../api/client'
import { Button, Dialog, Spinner } from '../ui'
import { waitForConfirmation, type ConfirmWait } from './confirm'
import { useSession } from './session'
import { errorMessage } from './states'

type Gate = { status: 'closed' } | { status: 'waiting' } | { status: 'failed'; message: string }

/**
 * Handles 403 `confirmation_required` for the whole application. The API client calls the
 * handler installed here, which emails a confirmation link, shows this dialog, waits until
 * the link has been opened (in any tab or device), and lets the client retry the request.
 */
export function ConfirmGate() {
  const { user, setMe } = useSession()
  const [gate, setGate] = useState<Gate>({ status: 'closed' })
  const wait = useRef<ConfirmWait | null>(null)
  const pending = useRef<Promise<void> | null>(null)
  const setMeRef = useRef(setMe)
  useEffect(() => {
    setMeRef.current = setMe
  })

  useEffect(() => {
    api.setConfirmationHandler(() => {
      // Several requests may need confirming at once: they share one email and one dialog.
      if (pending.current) return pending.current
      const w = waitForConfirmation(api, { next: window.location.pathname + window.location.search })
      wait.current = w
      setGate({ status: 'waiting' })
      const p = w.done.then(
        (fresh) => {
          setMeRef.current({ user: fresh })
          setGate({ status: 'closed' })
        },
        (e: unknown) => {
          const message = errorMessage(e)
          setGate(message === 'Cancelled' ? { status: 'closed' } : { status: 'failed', message })
          throw e
        },
      )
      pending.current = p
      const clear = () => {
        pending.current = null
        wait.current = null
      }
      p.then(clear, clear)
      return p
    })
    return () => {
      api.setConfirmationHandler(undefined)
      wait.current?.cancel()
    }
  }, [])

  const close = () => {
    wait.current?.cancel()
    setGate({ status: 'closed' })
  }

  return (
    <Dialog open={gate.status !== 'closed'} onClose={close} title="Confirm it is you">
      {gate.status === 'failed' ? (
        <div className="stack" role="alert">
          <p>We could not confirm this action. {gate.message}</p>
          <div className="row end">
            <Button label="Close" onClick={close} />
          </div>
        </div>
      ) : (
        <div className="stack">
          <p>
            This action needs a fresh confirmation. We have emailed a link to <strong>{user?.email}</strong>. Open it on any
            device, then come back to this tab: it carries on by itself.
          </p>
          <div className="row" role="status" aria-live="polite">
            <Spinner label="Waiting for confirmation" size="sm" />
            <span className="muted">Waiting for you to open the link…</span>
          </div>
          <div className="row end">
            <Button label="Cancel" onClick={close} />
          </div>
        </div>
      )}
    </Dialog>
  )
}

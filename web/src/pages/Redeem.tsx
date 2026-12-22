import { useState, type FormEvent } from 'react'
import { useLocation, useSearchParams } from 'react-router'
import { api, isApiError } from '../api/client'
import type { MyAccess } from '../api/types'
import { invalidateMyAccess } from '../app/access'
import { useSession } from '../app/session'
import { ActionError, errorMessage, Page } from '../app/states'
import { useAction } from '../app/useQuery'
import { codeProblem, formatCode } from '../lib/access'
import { formatDate } from '../lib/format'
import { Button, Link, Notice, TextField } from '../ui'

const INTRO = 'Got a code from an artist? Redeem it to hear their music in full.'

function SignedOut() {
  const loc = useLocation()
  const next = encodeURIComponent(loc.pathname + loc.search)
  return (
    <Page title="Redeem a code" intro={INTRO}>
      <Notice tone="info" title="Log in first">
        Log in or sign up, and we bring you back here with your code.
      </Notice>
      <div className="row">
        <Button label="Log in" variant="primary" href={`/login?next=${next}`} />
        <Button label="Sign up" href={`/signup?next=${next}`} />
      </div>
    </Page>
  )
}

function Redeemed({ access, onAnother }: { access: MyAccess; onAnother: () => void }) {
  const { user } = useSession()
  return (
    <div className="stack">
      <div role="status">
        <Notice tone="success" title={`You can now hear ${access.artist.name} in full until ${formatDate(access.expiresAt)}.`}>
          {user?.membership?.active ? 'You are a member, so this matters only if your membership ends before then.' : undefined}
        </Notice>
      </div>
      <div className="row">
        <Button label={`Go to ${access.artist.name}`} variant="primary" href={`/artists/${access.artist.slug}`} />
        <Button label="Redeem another code" onClick={onAnother} />
      </div>
    </div>
  )
}

export function Redeem() {
  const { user } = useSession()
  const [params, setParams] = useSearchParams()
  const [code, setCode] = useState(() => formatCode(params.get('code') ?? ''))
  const [problem, setProblem] = useState<string | null>(null)
  const [done, setDone] = useState<MyAccess | null>(null)
  const redeem = useAction(async (value: string) => {
    const access = await api.redeemCode(value)
    invalidateMyAccess()
    setDone(access)
  })
  if (!user) return <SignedOut />

  const submit = (e: FormEvent) => {
    e.preventDefault()
    const p = codeProblem(code)
    setProblem(p)
    redeem.clearError()
    if (!p) void redeem.run(formatCode(code))
  }
  const error = redeem.error
  return (
    <Page title="Redeem a code" intro={INTRO}>
      {done ? (
        <Redeemed
          access={done}
          onAnother={() => {
            setDone(null)
            setCode('')
            setParams({}, { replace: true })
          }}
        />
      ) : (
        <form className="redeem-form" noValidate onSubmit={submit}>
          <div className="redeem-input">
            <TextField
              label="Code"
              name="code"
              autoComplete="off"
              placeholder="ABCDE-FGHJK"
              value={code}
              onChange={(v) => {
                setCode(v)
                setProblem(null)
              }}
              error={problem}
              description="Ten letters and digits. Capitals, spaces and the dash don’t matter."
              autoFocus={!code}
            />
          </div>
          {/* The server's own words for a wrong code (404), too many tries (429) or the artist's own code (409). */}
          {error && isApiError(error) && (error.status === 404 || error.status === 409 || error.status === 429) ? (
            <div role="alert">
              <Notice tone="error" title={errorMessage(error)} />
            </div>
          ) : (
            <ActionError error={error} />
          )}
          <div className="row">
            <Button label="Redeem" variant="primary" type="submit" loading={redeem.pending} />
          </div>
          <p className="muted" style={{ margin: 0 }}>
            The artists who gave you access are listed on your <Link to="/account">account page</Link>.
          </p>
        </form>
      )}
    </Page>
  )
}

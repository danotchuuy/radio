import { useEffect, useRef, useState, type FormEvent } from 'react'
import { Navigate, useNavigate, useSearchParams } from 'react-router'
import { api, isApiError, oauthStartUrl, safeNext } from '../api/client'
import type { AppRedirect, LinkResult, OAuthProvider } from '../api/types'
import { useSession } from '../app/session'
import { useSite } from '../app/site'
import { ActionError, ErrorView, Loading, errorMessage, useTitle } from '../app/states'
import { useAction, useQuery } from '../app/useQuery'
import { AppleButton, Button, Card, Link, Notice, TextField } from '../ui'

const PROVIDER_NAME: Record<OAuthProvider, string> = { google: 'Google', discord: 'Discord', apple: 'Apple', twitch: 'Twitch' }

/** The statement shown wherever someone can create an account by continuing. */
export function AgeAndTerms() {
  const site = useSite()
  return (
    <p className="muted" style={{ fontSize: 14, margin: 0 }}>
      By continuing you confirm that you are at least {site.minimumAge} years old and that you accept the <Link to="/legal/terms">terms</Link> and
      the <Link to="/legal/privacy">privacy policy</Link>.
    </p>
  )
}

/** One page for signing in and for joining: the first sign-in creates the account. */
export function SignIn() {
  useTitle('Log in or create an account')
  const site = useSite()
  const { user } = useSession()
  const [params] = useSearchParams()
  const next = safeNext(params.get('next'))
  const [email, setEmail] = useState('')
  const [sentTo, setSentTo] = useState<string | null>(null)
  const [invalid, setInvalid] = useState<string | null>(null)
  const start = useAction(async (address: string) => {
    try {
      await api.emailStart({ email: address, next })
    } catch (e) {
      if (isApiError(e, 'invalid')) throw new Error('That does not look like an email address. Check it and try again.', { cause: e })
      if (isApiError(e, 'rate_limited')) throw new Error('Too many links have been requested from here. Wait a few minutes and try again.', { cause: e })
      throw e
    }
    setSentTo(address)
  })

  if (user) return <Navigate to={next} replace />

  const submit = (e: FormEvent) => {
    e.preventDefault()
    const address = email.trim()
    if (!/^\S+@\S+\.\S+$/.test(address)) return setInvalid('Enter your email address, like name@domain.com.')
    setInvalid(null)
    void start.run(address)
  }

  const methods = site.signInMethods
  // Twitch only signs in to accounts it was linked to, so it is offered apart from the others.
  const providers = methods.filter((m): m is 'google' | 'discord' | 'apple' => m === 'google' || m === 'discord' || m === 'apple')
  const twitch = methods.includes('twitch')

  return (
    <div className="narrow stack">
      <h1 className="page-title">Log in or create an account</h1>
      <Card padding={5}>
        {sentTo ? (
          <div className="stack" role="status">
            <h2 className="section-title">Check your email</h2>
            <p style={{ margin: 0 }}>
              We have sent an email to <strong>{sentTo}</strong>. Follow what it says to carry on. A sign-in link works once and expires after a
              short while; you can open it on this device or another one.
            </p>
            <ActionError error={start.error} />
            <div className="row">
              <Button label="Send it again" loading={start.pending} onClick={() => void start.run(sentTo)} />
              <Button label="Use a different address" variant="ghost" onClick={() => setSentTo(null)} />
            </div>
          </div>
        ) : (
          <div className="stack">
            <p className="muted" style={{ margin: 0 }}>
              There are no passwords here. New here? Signing in for the first time creates your account.
            </p>
            {methods.includes('email') ? (
              <form className="stack" onSubmit={submit} noValidate>
                <TextField label="Email" type="email" name="email" autoComplete="email" value={email} onChange={setEmail} error={invalid} required autoFocus />
                <ActionError error={start.error} />
                <Button label="Email me a sign-in link" variant="primary" type="submit" loading={start.pending} />
              </form>
            ) : null}
            {providers.length && methods.includes('email') ? <div className="divider-text">or</div> : null}
            {providers.map((p) =>
              // A plain navigation: the server redirects to the provider and back.
              p === 'apple' ? (
                <AppleButton key={p} href={oauthStartUrl(p, { next })} />
              ) : (
                <Button key={p} label={`Continue with ${PROVIDER_NAME[p]}`} href={oauthStartUrl(p, { next })} />
              ),
            )}
            {twitch ? (
              <div className="stack tight">
                <Button label="Log in with Twitch" href={oauthStartUrl('twitch', { next })} />
                <p className="muted" style={{ fontSize: 14, margin: 0 }}>For accounts that have linked Twitch in their account settings. Twitch cannot create a new account.</p>
              </div>
            ) : null}
            {methods.length === 0 ? <Notice tone="warning" title="Signing in is not available right now" /> : null}
            <AgeAndTerms />
          </div>
        )}
      </Card>
    </div>
  )
}

type LinkState = { status: 'working' } | { status: 'done'; result: LinkResult } | { status: 'failed'; error: unknown } | { status: 'missing' }

/**
 * Where emailed links land. The token is posted (a GET never uses it up, so mail scanners
 * that prefetch links do no harm), then the page acts on what the link was for.
 */
export function AuthLink() {
  useTitle('Email link')
  const [params] = useSearchParams()
  const token = params.get('token')
  const { setMe } = useSession()
  const navigate = useNavigate()
  const [state, setState] = useState<LinkState>(token ? { status: 'working' } : { status: 'missing' })
  // A token works once, so it must be posted once, even when effects run twice in development.
  const posted = useRef<string | null>(null)

  useEffect(() => {
    if (!token || posted.current === token) return
    posted.current = token
    api.emailFinish(token).then(
      (result) => {
        setMe(result.me)
        if (result.purpose === 'sign_in' || result.purpose === 'sign_up') navigate(safeNext(result.next), { replace: true })
        else setState({ status: 'done', result })
      },
      (error: unknown) => setState({ status: 'failed', error }),
    )
  }, [token, setMe, navigate])

  if (state.status === 'working') return <Loading label="Checking your link" />

  if (state.status === 'done') {
    const { purpose, pending, me } = state.result
    return (
      <div className="narrow stack" role="status">
        {purpose === 'confirm' ? (
          <>
            <h1 className="page-title">Confirmed</h1>
            <p>Thanks. Go back to where you were: it carries on by itself. You can close this page.</p>
          </>
        ) : pending ? (
          <>
            <h1 className="page-title">One more link to go</h1>
            <p>
              This address is confirmed. The change takes effect when the link sent to the {purpose === 'email_change_old' ? 'new' : 'current'} address
              has been opened too.
            </p>
          </>
        ) : (
          <>
            <h1 className="page-title">Email address changed</h1>
            <p>{me.user ? <>Your account now uses <strong>{me.user.email}</strong>.</> : 'Your account now uses the new address. Sign in with it from now on.'}</p>
          </>
        )}
        <div className="row">
          <Button label={me.user ? 'Account settings' : 'Log in'} href={me.user ? '/account' : '/login'} />
          <Button label="Browse music" variant="ghost" href="/browse" />
        </div>
      </div>
    )
  }

  // 422 `invalid`: the token is unknown, already used or expired.
  const expired = state.status === 'failed' && isApiError(state.error, 'invalid')
  return (
    <div className="narrow stack" role="alert">
      <h1 className="page-title">{state.status === 'missing' ? 'This link is incomplete' : expired ? 'This link did not work' : 'The link could not be checked'}</h1>
      <p>
        {state.status === 'missing'
          ? 'The address is missing its code. Open the link from the email again, or ask for a new one.'
          : expired
            ? // The server says why: used or expired, or opened in the wrong browser.
              `${errorMessage(state.error)} Links work once and expire after a short while.`
            : errorMessage(state.error)}
      </p>
      <div className="row">
        <Button label="Get a new sign-in link" variant="primary" href="/login" />
        {state.status === 'failed' && !expired ? <Button label="Try again" onClick={() => window.location.reload()} /> : null}
      </div>
      <p className="muted" style={{ fontSize: 14 }}>
        Were you confirming an action or an email change? Go back to where you started it and ask again: a fresh link is sent.
      </p>
    </div>
  )
}

// The codes the back end sends to `/auth/error?code=` (docs/api.md).
const AUTH_ERRORS: Record<string, string> = {
  invalid_state: 'The sign-in took too long, or was started in a different browser. Start again from the sign-in page.',
  provider_denied: 'The sign-in was cancelled before it finished. Nothing was changed.',
  provider_error: 'The sign-in service did not answer properly. Try again in a moment, or use an email link instead.',
  email_unverified: 'That account’s email address has not been verified with the sign-in service, so it cannot be used here. Verify it there, or use an email link instead.',
  conflict: 'That account is already linked to a different person here, or your account already has another one from the same service. Sign in with an email link, then check “Ways to sign in” in your account settings.',
  unauthenticated: 'You need to be signed in to link a sign-in service. Sign in first, then link it from your account settings.',
  not_linked: 'That Twitch account is not linked to an account here. Log in another way, then link Twitch from your account settings.',
  server_error: 'Something went wrong on our side. Try again in a moment.',
}

type SignupSent = { sentTo: string; code?: boolean }

/** Hands a finished sign-up to the app: the sign-in sheet closes when it sees its own scheme. */
function toApp(result: AppRedirect, setDone: (url: string) => void) {
  setDone(result.appRedirect)
  window.location.assign(result.appRedirect)
}

/**
 * Where a first sign-in with Google, Discord or Apple lands: nothing is created until the person
 * keeps the address the service gave, or picks another and opens the link sent to it. Inside the
 * app's sign-in sheet, another address is confirmed with an emailed code instead, and the new
 * account goes back to the app.
 */
export function Welcome() {
  useTitle('Create your account')
  const { setMe } = useSession()
  const navigate = useNavigate()
  const q = useQuery('pending-signup', (signal) => api.pendingSignup(signal))
  const [email, setEmail] = useState<string | null>(null)
  const [invalid, setInvalid] = useState<string | null>(null)
  const [sent, setSent] = useState<string | null>(null)
  const [code, setCode] = useState('')
  const [codeInvalid, setCodeInvalid] = useState<string | null>(null)
  const [appDone, setAppDone] = useState<string | null>(null)
  const finish = useAction(async (address: string) => {
    let result: LinkResult | AppRedirect | SignupSent
    try {
      result = await api.finishSignup(address)
    } catch (e) {
      if (isApiError(e, 'invalid')) throw new Error(errorMessage(e), { cause: e })
      if (isApiError(e, 'rate_limited')) throw new Error('Too many links have been requested from here. Wait a few minutes and try again.', { cause: e })
      throw e
    }
    if ('sentTo' in result) return setSent(result.sentTo)
    if ('appRedirect' in result) return toApp(result, setAppDone)
    setMe(result.me)
    navigate(safeNext(result.next), { replace: true })
  })
  const finishCode = useAction(async (address: string, typed: string) => {
    try {
      toApp(await api.finishSignupCode(address, typed), setAppDone)
    } catch (e) {
      if (isApiError(e, 'invalid')) throw new Error(errorMessage(e), { cause: e })
      throw e
    }
  })

  if (q.data === undefined) {
    if (!q.error) return <Loading label="Getting your details" />
    if (isApiError(q.error, 'not_found')) {
      return (
        <div className="narrow stack" role="alert">
          <h1 className="page-title">Start again</h1>
          <p>There is no sign-up in progress in this browser, or it took too long. Nothing was created.</p>
          <div className="row">
            <Button label="Back to sign-in" variant="primary" href="/login" />
          </div>
        </div>
      )
    }
    return <ErrorView error={q.error} retry={q.reload} />
  }

  const pending = q.data
  const service = PROVIDER_NAME[pending.provider]
  const inApp = pending.app === true

  if (appDone) {
    return (
      <div className="narrow stack" role="status">
        <h1 className="page-title">Your account is ready</h1>
        <p>Going back to the app. If it does not open by itself, use the button.</p>
        <div className="row">
          <Button label="Return to the app" variant="primary" href={appDone} />
        </div>
      </div>
    )
  }

  const address = email ?? pending.email
  const same = address.trim().toLowerCase() === pending.email.toLowerCase()
  const submit = (e: FormEvent) => {
    e.preventDefault()
    const a = address.trim()
    if (!/^\S+@\S+\.\S+$/.test(a)) return setInvalid('Enter your email address, like name@domain.com.')
    setInvalid(null)
    void finish.run(a)
  }

  return (
    <div className="narrow stack">
      <h1 className="page-title">Create your account</h1>
      <Card padding={5}>
        {sent && inApp ? (
          <form
            className="stack"
            noValidate
            onSubmit={(e) => {
              e.preventDefault()
              const typed = code.replace(/\s/g, '')
              if (!/^\d{6}$/.test(typed)) return setCodeInvalid('Enter the 6 digits from the email.')
              setCodeInvalid(null)
              void finishCode.run(sent, typed)
            }}
          >
            <h2 className="section-title">Check your email</h2>
            <p style={{ margin: 0 }} role="status">
              We have sent a 6-digit code to <strong>{sent}</strong>. Enter it here to finish creating your account. It works once and expires after
              10 minutes.
            </p>
            <TextField label="Code from the email" name="code" autoComplete="one-time-code" value={code} onChange={setCode} error={codeInvalid} required autoFocus />
            <ActionError error={finishCode.error ?? finish.error} />
            <div className="row">
              <Button label="Create my account" variant="primary" type="submit" loading={finishCode.pending} />
              <Button label="Send a new code" variant="ghost" loading={finish.pending} onClick={() => void finish.run(sent)} />
              <Button label="Use a different address" variant="ghost" onClick={() => setSent(null)} />
            </div>
          </form>
        ) : sent ? (
          <div className="stack" role="status">
            <h2 className="section-title">Check your email</h2>
            <p style={{ margin: 0 }}>
              We have sent a link to <strong>{sent}</strong>. Open it <strong>in this browser</strong> to finish creating your account. It works once and
              expires after a short while.
            </p>
            <ActionError error={finish.error} />
            <div className="row">
              <Button label="Send it again" loading={finish.pending} onClick={() => void finish.run(sent)} />
              <Button label="Use a different address" variant="ghost" onClick={() => setSent(null)} />
            </div>
          </div>
        ) : (
          <form className="stack" onSubmit={submit} noValidate>
            <p style={{ margin: 0 }}>
              You are signing up with {service}{pending.name ? <> as <strong>{pending.name}</strong></> : null}. Your account will use this email address for
              receipts, sign-in links and confirmations. Keep the one {service} gave us, or change it.
            </p>
            <TextField
              label="Email for your account"
              type="email"
              name="email"
              autoComplete="email"
              value={address}
              onChange={setEmail}
              error={invalid}
              description={same ? `Verified by ${service}.` : `We will email a ${inApp ? 'code' : 'link'} to this address to check it is yours.`}
              required
            />
            <ActionError error={finish.error} />
            <div className="row">
              <Button label={same ? 'Create my account' : inApp ? 'Email me a code to confirm' : 'Email me a link to confirm'} variant="primary" type="submit" loading={finish.pending} />
              {!same ? <Button label={`Use ${pending.email}`} variant="ghost" onClick={() => setEmail(null)} /> : null}
            </div>
            <AgeAndTerms />
          </form>
        )}
      </Card>
      <p className="muted" style={{ fontSize: 14 }}>
        {inApp ? (
          <>Already have an account with another address? Close this, log in with it in the app, then link {service} from your account settings on the website.</>
        ) : (
          <>
            Already have an account with another address? <Link to="/login">Log in with it</Link>, then link {service} from your account settings.
          </>
        )}
      </p>
    </div>
  )
}

/** Where the server sends people when signing in with Google, Discord, Apple or Twitch fails. */
export function AuthError() {
  useTitle('Sign-in problem')
  const [params] = useSearchParams()
  const code = params.get('code') ?? ''
  return (
    <div className="narrow stack" role="alert">
      <h1 className="page-title">We could not sign you in</h1>
      <p>{AUTH_ERRORS[code] ?? 'Something went wrong while signing in.'}</p>
      {code && !AUTH_ERRORS[code] ? <p className="muted">Code: {code}</p> : null}
      <div className="row">
        <Button label="Back to sign-in" variant="primary" href="/login" />
        <Button label="Browse music" variant="ghost" href="/browse" />
      </div>
    </div>
  )
}

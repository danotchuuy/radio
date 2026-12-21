import { useEffect, useState } from 'react'
import { useLocation, useSearchParams } from 'react-router'
import { api, isApiError } from '../api/client'
import { useSession } from '../app/session'
import { useMoney, useSite } from '../app/site'
import { ActionError, Page, Section } from '../app/states'
import { useAction } from '../app/useQuery'
import { formatDate } from '../lib/format'
import { Badge, Button, Card, Notice, Spinner, type Tone } from '../ui'
import { AgeAndTerms } from './Auth'

const STATUS: Record<string, { label: string; tone: Tone }> = {
  active: { label: 'Active', tone: 'success' },
  past_due: { label: 'Payment overdue', tone: 'warning' },
  incomplete: { label: 'Payment not finished', tone: 'warning' },
  canceled: { label: 'Ended', tone: 'neutral' },
}

type Return = 'none' | 'waiting' | 'active' | 'slow' | 'cancelled'

export function Membership() {
  const site = useSite()
  const money = useMoney()
  const location = useLocation()
  const [params, setParams] = useSearchParams()
  const { user, refresh } = useSession()
  const m = user?.membership ?? null
  const signedIn = !!user
  const checkoutParam = params.get('checkout')
  const [ret, setRet] = useState<Return>(checkoutParam === 'success' ? 'waiting' : checkoutParam === 'cancelled' ? 'cancelled' : 'none')

  // Back from the payment pages. After a successful checkout the membership becomes active
  // only when the payment provider's notification has arrived, which can take a few seconds:
  // poll GET /api/me until it has. Any other return just re-reads the membership once.
  useEffect(() => {
    if (!signedIn) return
    let stop = false
    let timer: ReturnType<typeof setTimeout> | undefined
    if (checkoutParam !== 'success') {
      void refresh().catch(() => undefined)
      return
    }
    let tries = 0
    const poll = async () => {
      if (stop) return
      tries++
      try {
        const u = await refresh()
        if (stop) return
        if (u?.membership?.active) {
          setRet('active')
          setParams({}, { replace: true })
          return
        }
      } catch {
        // Keep trying.
      }
      if (tries >= 30) return setRet('slow')
      timer = setTimeout(() => void poll(), 2000)
    }
    void poll()
    return () => {
      stop = true
      if (timer) clearTimeout(timer)
    }
    // Runs once per visit; `refresh` and `setParams` are stable enough for that.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [signedIn, checkoutParam])

  const checkout = useAction(async () => {
    try {
      const { url } = await api.checkout()
      window.location.assign(url)
    } catch (e) {
      // Already a member (for example joined in another tab): show the membership instead.
      if (isApiError(e, 'conflict')) {
        await refresh()
        return
      }
      throw e
    }
  })
  const portal = useAction(async () => {
    const { url } = await api.portal()
    window.location.assign(url)
  })
  const price = site.membershipPriceCents

  return (
    <Page title="Membership" intro="One monthly subscription. It is split among the artists you listen to, in proportion to your listening time.">
      {ret === 'waiting' ? (
        <div className="row" role="status" aria-live="polite">
          <Spinner label="Confirming your payment" size="sm" />
          <span>Thanks. Confirming your payment…</span>
        </div>
      ) : null}
      {ret === 'active' ? <Notice tone="success" title="You are a member" onDismiss={() => setRet('none')} action={<Button label="Browse music" size="sm" href="/browse" />}>Everything on the site is yours to play.</Notice> : null}
      {ret === 'slow' ? (
        <Notice tone="warning" title="Your payment is taking longer than usual to confirm">
          Nothing more is needed from you. This page updates when it arrives; reload it in a minute, and {site.supportEmail ? `write to ${site.supportEmail}` : 'get in touch'} if it still shows no membership.
        </Notice>
      ) : null}
      {ret === 'cancelled' ? <Notice tone="info" title="You left before paying" onDismiss={() => { setRet('none'); setParams({}, { replace: true }) }}>Nothing was charged. You can join whenever you like.</Notice> : null}

      {m ? (
        <Section title="Your membership">
          <Card>
            <div className="stack">
              <div className="row">
                <Badge tone={STATUS[m.status]?.tone ?? 'neutral'}>{STATUS[m.status]?.label ?? m.status}</Badge>
                {m.active && m.cancelAtPeriodEnd ? <Badge tone="warning">Ends soon</Badge> : null}
              </div>
              {m.status === 'past_due' ? (
                <Notice tone="warning" title="Your last payment did not go through">
                  {m.active ? 'You can keep listening for a short while. ' : 'Streaming has stopped. '}Update your card to put it right.
                </Notice>
              ) : null}
              {m.status === 'incomplete' && ret !== 'waiting' ? <Notice tone="warning" title="Your first payment has not finished">Finish paying to start streaming.</Notice> : null}
              <dl className="kv">
                {m.currentPeriodEnd ? (
                  <>
                    <dt>{m.cancelAtPeriodEnd || m.status === 'canceled' ? (m.active ? 'Access until' : 'Ended') : 'Next payment'}</dt>
                    <dd>{formatDate(m.currentPeriodEnd)}</dd>
                  </>
                ) : null}
                {price != null ? (
                  <>
                    <dt>Price</dt>
                    <dd>{money(price)} a month</dd>
                  </>
                ) : null}
              </dl>
              <ActionError error={portal.error ?? checkout.error} />
              <div className="row">
                {m.status === 'canceled' || m.status === 'incomplete' ? (
                  <Button label={m.status === 'canceled' ? 'Join again' : 'Finish joining'} variant="primary" loading={checkout.pending} disabled={ret === 'waiting'} onClick={() => void checkout.run()} />
                ) : (
                  <Button label={m.status === 'past_due' ? 'Update payment' : 'Manage membership'} variant={m.status === 'past_due' ? 'primary' : 'secondary'} loading={portal.pending} onClick={() => void portal.run()} />
                )}
                <Button label="Where my subscription went" href="/membership/subscription" />
              </div>
              <p className="muted" style={{ margin: 0, fontSize: 14 }}>Card changes, receipts and cancelling are handled on our payment provider’s pages.</p>
            </div>
          </Card>
        </Section>
      ) : (
        <Section title="Join">
          <Card>
            <div className="stack">
              <p style={{ margin: 0, fontSize: 18 }}>
                {price != null ? (
                  <>
                    <strong>{money(price)}</strong> a month. Stream everything on {site.name}.
                  </>
                ) : (
                  <>Memberships are not open yet. Check back soon.</>
                )}
              </p>
              <ul style={{ margin: 0, paddingLeft: 20 }}>
                <li>Your subscription goes only to the artists you play, by listening time.</li>
                <li>Each month you can see exactly where it went.</li>
                <li>Cancel any time.</li>
              </ul>
              <ActionError error={checkout.error} />
              <div className="row">
                {user ? (
                  <Button label="Join" variant="primary" loading={checkout.pending} disabled={price == null || ret === 'waiting'} onClick={() => void checkout.run()} />
                ) : (
                  <Button label="Log in or create an account to join" variant="primary" href={`/login?next=${encodeURIComponent(location.pathname)}`} />
                )}
                {/* The landing page is a separate document, so this is a full page load. */}
                <a href="/welcome">How the split works</a>
              </div>
              {!user ? <AgeAndTerms /> : null}
            </div>
          </Card>
        </Section>
      )}
    </Page>
  )
}

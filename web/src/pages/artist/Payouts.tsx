import { useEffect, useRef } from 'react'
import { useSearchParams } from 'react-router'
import { api } from '../../api/client'
import type { Payout } from '../../api/types'
import { useMoney } from '../../app/site'
import { ActionError, Page, QueryView, Section } from '../../app/states'
import { useAction, useQuery } from '../../app/useQuery'
import { formatDate, formatMonth } from '../../lib/format'
import { Badge, Button, Card, DataTable, EmptyState, Notice, type Tone } from '../../ui'
import { ArtistNav } from './common'

const PAYOUT: Record<Payout['status'], { label: string; tone: Tone }> = {
  pending: { label: 'On its way', tone: 'info' },
  paid: { label: 'Paid', tone: 'success' },
  failed: { label: 'Failed', tone: 'error' },
}

export function ArtistPayouts() {
  const money = useMoney()
  const [params, setParams] = useSearchParams()
  const back = params.get('connect')
  const connect = useQuery('connect', (signal) => api.connectStatus(signal))
  const payouts = useQuery('payouts', (signal) => api.payouts({ limit: 100 }, signal))
  const start = useAction(async () => {
    const { url } = await api.connectStart()
    window.location.assign(url)
  })

  // `connect=refresh`: the onboarding link expired before it was used, so get a new one and
  // go straight back. Once only, so a failure does not loop.
  const refreshed = useRef(false)
  const run = start.run
  useEffect(() => {
    if (back === 'refresh' && !refreshed.current) {
      refreshed.current = true
      void run()
    }
  }, [back, run])

  const c = connect.data
  return (
    <Page title="Payouts" intro="Payouts are sent once a month, for balances of at least the minimum. Smaller balances carry forward.">
      <ArtistNav />
      {back === 'refresh' && !start.error ? <p role="status" className="muted">That setup link had expired. Getting you a new one…</p> : null}
      {back === 'return' && c ? (
        c.payoutsEnabled ? (
          <Notice tone="success" title="Payouts are set up" onDismiss={() => setParams({}, { replace: true })} />
        ) : (
          <Notice tone="info" title="Thanks. Setup is not complete yet" onDismiss={() => setParams({}, { replace: true })}>
            {c.detailsSubmitted ? 'Your details are being checked, which can take a little while. Nothing more is needed for now.' : 'Some details are still missing. Continue setup to finish.'}
          </Notice>
        )
      ) : null}
      <Section title="Payout account">
        <QueryView query={connect}>
          {(s) => (
            <Card>
              <div className="stack">
                <div className="row">
                  <Badge tone={s.payoutsEnabled ? 'success' : s.connected ? 'warning' : 'neutral'}>
                    {s.payoutsEnabled ? 'Ready for payouts' : s.detailsSubmitted ? 'Being checked' : s.connected ? 'Setup not finished' : 'Not connected'}
                  </Badge>
                </div>
                <p style={{ margin: 0 }}>
                  {s.payoutsEnabled
                    ? 'Your payout account is verified. Bank details and tax forms are managed on our payment provider’s pages.'
                    : 'Identity and bank details are collected by our payment provider, not by this site. You can upload music before finishing; earnings are kept for you until setup is complete.'}
                </p>
                <ActionError error={start.error} />
                <div className="row">
                  <Button
                    label={s.payoutsEnabled ? 'Update payout details' : s.connected ? 'Continue setup' : 'Set up payouts'}
                    variant={s.payoutsEnabled ? 'secondary' : 'primary'}
                    loading={start.pending}
                    onClick={() => void start.run()}
                  />
                </div>
              </div>
            </Card>
          )}
        </QueryView>
      </Section>
      <Section title="Payout history">
        <QueryView query={payouts}>
          {(data) =>
            data.items.length ? (
              <DataTable<Payout>
                label="Payout history"
                rows={data.items}
                rowKey={(p) => p.id}
                columns={[
                  { key: 'month', header: 'For', cell: (p) => formatMonth(p.month) },
                  { key: 'amountCents', header: 'Amount', align: 'end', cell: (p) => <span className="num">{money(p.amountCents)}</span> },
                  { key: 'status', header: 'Status', cell: (p) => <Badge tone={PAYOUT[p.status]?.tone ?? 'neutral'}>{PAYOUT[p.status]?.label ?? p.status}</Badge> },
                  { key: 'paidAt', header: 'Paid on', cell: (p) => formatDate(p.paidAt) },
                ]}
              />
            ) : (
              <EmptyState compact title="No payouts yet" description="Your first payout is sent after the first month in which your balance reaches the minimum." />
            )
          }
        </QueryView>
      </Section>
    </Page>
  )
}

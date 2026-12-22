import { useSearchParams } from 'react-router'
import { api } from '../../api/client'
import type { ArtistDashboard } from '../../api/types'
import { useMoney } from '../../app/site'
import { Page, QueryView, Section } from '../../app/states'
import { useQuery } from '../../app/useQuery'
import { currentMonth, formatListening, formatMonth, shortMonth } from '../../lib/format'
import { Button, DataTable, EmptyState, Notice } from '../../ui'
import { ColumnChart, Stat } from '../../ui/charts'
import { MonthPicker } from '../FeeReport'
import { ArtistNav } from './common'

function ConnectBanner() {
  const q = useQuery('connect', (signal) => api.connectStatus(signal))
  const c = q.data
  if (!c || c.payoutsEnabled) return null
  return (
    <Notice
      tone="warning"
      title={c.connected ? 'Finish setting up payouts' : 'Connect a payout account to get paid'}
      action={<Button label={c.connected ? 'Continue setup' : 'Set up payouts'} size="sm" href="/artist/payouts" />}
    >
      Your earnings are kept for you in the meantime and paid once setup is complete.
    </Notice>
  )
}

function Body({ d }: { d: ArtistDashboard }) {
  const money = useMoney()
  type Row = ArtistDashboard['tracks'][number]
  const history = [...d.history].sort((a, b) => a.month.localeCompare(b.month))
  type H = ArtistDashboard['history'][number]
  return (
    <>
      {!d.closed ? <Notice tone="info" title="This month is still open">Earnings are an estimate until the month is closed, a few days after it ends.</Notice> : null}
      <div className="stats">
        <Stat label="Plays" value={d.plays.toLocaleString()} note="30 seconds or more" />
        <Stat label="Listeners" value={d.listeners.toLocaleString()} />
        <Stat label="Listening time" value={formatListening(d.seconds)} />
        <Stat label="Plays by Twitch subscribers" value={(d.subscriberPlays ?? 0).toLocaleString()} note="Not paid from memberships" />
        <Stat label="Plays by patrons" value={(d.patronPlays ?? 0).toLocaleString()} note="Not paid from memberships" />
        <Stat label="Plays by invited listeners" value={(d.invitedPlays ?? 0).toLocaleString()} note="Not paid from memberships" />
        <Stat label={d.closed ? 'Earned' : 'Earned so far'} value={money(d.earnedCents)} />
        <Stat label="Held for review" value={money(d.heldCents)} note={d.heldCents ? 'Released or returned after review' : undefined} />
        <Stat label="Balance" value={money(d.balanceCents)} note="Not yet paid out" />
      </div>
      <Section title="Tracks">
        {d.tracks.length ? (
          <DataTable<Row>
            label="Plays per track"
            rows={[...d.tracks].sort((a, b) => b.seconds - a.seconds)}
            rowKey={(r) => r.trackId}
            columns={[
              { key: 'title', header: 'Track' },
              { key: 'plays', header: 'Plays', align: 'end', cell: (r) => <span className="num">{r.plays.toLocaleString()}</span> },
              { key: 'seconds', header: 'Listening time', align: 'end', cell: (r) => formatListening(r.seconds) },
            ]}
          />
        ) : (
          <EmptyState compact title="No plays this month" description="Plays appear here once members listen for at least 30 seconds." />
        )}
      </Section>
      <Section title="Earnings by month">
        {history.length ? (
          <>
            <ColumnChart
              label="Earnings by month"
              data={history.map((h) => ({
                key: h.month,
                axisLabel: shortMonth(h.month),
                title: formatMonth(h.month),
                value: h.earnedCents,
                valueLabel: money(h.earnedCents),
                note: `${h.listeners.toLocaleString()} ${h.listeners === 1 ? 'listener' : 'listeners'}`,
              }))}
            />
            <DataTable<H>
              label="Earnings and listeners by month"
              rows={[...history].reverse()}
              rowKey={(h) => h.month}
              columns={[
                { key: 'month', header: 'Month', cell: (h) => formatMonth(h.month) },
                { key: 'listeners', header: 'Listeners', align: 'end', cell: (h) => <span className="num">{h.listeners.toLocaleString()}</span> },
                { key: 'earnedCents', header: 'Earned', align: 'end', cell: (h) => <span className="num">{money(h.earnedCents)}</span> },
              ]}
            />
          </>
        ) : (
          <p className="muted">No earlier months yet.</p>
        )}
      </Section>
    </>
  )
}

export function ArtistDashboardPage() {
  const [params, setParams] = useSearchParams()
  const latest = currentMonth()
  const raw = params.get('month')
  const month = raw && /^\d{4}-\d{2}$/.test(raw) ? raw : latest
  const q = useQuery(`dash:${month}`, (signal) => api.dashboard(month, signal))
  return (
    <Page title="Artist dashboard" wide actions={<MonthPicker month={month} latest={latest} onChange={(m) => setParams({ month: m })} />}>
      <ArtistNav />
      <ConnectBanner />
      <QueryView query={q}>{(d) => <Body d={d} />}</QueryView>
    </Page>
  )
}

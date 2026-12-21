import { Link as RouterLink, useSearchParams } from 'react-router'
import { api } from '../api/client'
import type { MemberMonth } from '../api/types'
import { useMoney } from '../app/site'
import { Page, QueryView, Section } from '../app/states'
import { useQuery } from '../app/useQuery'
import { addMonths, currentMonth, formatListening, formatMonth } from '../lib/format'
import { Button, DataTable, EmptyState, Notice } from '../ui'
import { BarList } from '../ui/charts'

export function MonthPicker({ month, onChange, latest }: { month: string; onChange: (m: string) => void; latest: string }) {
  return (
    <div className="row" role="group" aria-label="Month">
      <Button label="Previous month" size="sm" onClick={() => onChange(addMonths(month, -1))} />
      <strong aria-live="polite">{formatMonth(month)}</strong>
      <Button label="Next month" size="sm" disabled={month >= latest} onClick={() => onChange(addMonths(month, 1))} />
    </div>
  )
}

function Report({ data }: { data: MemberMonth }) {
  const money = useMoney()
  type Row = MemberMonth['artists'][number]
  const rows = [...data.artists].sort((a, b) => b.amountCents - a.amountCents)
  const totalSeconds = rows.reduce((a, r) => a + r.seconds, 0)
  if (data.feeCents === 0) {
    return <EmptyState compact title="No subscription was charged this month" description="There is nothing to split for this month." />
  }
  return (
    <>
      {!data.closed ? (
        <Notice tone="info" title="This month is still open">
          These figures are an estimate from your listening so far. They are settled when the month is closed, a few days after it ends.
        </Notice>
      ) : null}
      <Section title="Your subscription">
        <dl className="breakdown">
          <div><dt>Subscription</dt><dd>{money(data.feeCents)}</dd></div>
          <div><dt>Card processing</dt><dd>−{money(data.processingCents)}</dd></div>
          <div><dt>Site share</dt><dd>−{money(data.siteShareCents)}</dd></div>
          <div className="total"><dt>{data.closed ? 'Paid to artists' : 'Going to artists'}</dt><dd>{money(data.distributedCents)}</dd></div>
        </dl>
      </Section>
      <Section title="Artists you supported">
        {rows.length ? (
          <>
            <BarList
              label="Amount per artist"
              data={rows.map((r) => ({
                key: r.artist.id,
                title: r.artist.name,
                label: <RouterLink to={`/artists/${r.artist.slug}`}>{r.artist.name}</RouterLink>,
                value: r.amountCents,
                valueLabel: money(r.amountCents),
                note: formatListening(r.seconds),
              }))}
            />
            <DataTable<Row>
              label="Amounts per artist"
              rows={rows}
              rowKey={(r) => r.artist.id}
              columns={[
                { key: 'artist', header: 'Artist', cell: (r) => <RouterLink to={`/artists/${r.artist.slug}`}>{r.artist.name}</RouterLink> },
                { key: 'seconds', header: 'Listening', align: 'end', cell: (r) => formatListening(r.seconds) },
                { key: 'share', header: 'Share', align: 'end', cell: (r) => (totalSeconds ? `${Math.round((r.seconds / totalSeconds) * 100)}%` : '—') },
                { key: 'amountCents', header: 'Amount', align: 'end', cell: (r) => <span className="num">{money(r.amountCents)}</span> },
              ]}
            />
          </>
        ) : (
          <EmptyState
            compact
            title="No listening this month"
            description="When a member does not listen at all in a month, their share is split across all artists by that month’s site-wide listening."
            actions={<Button label="Browse music" href="/browse" />}
          />
        )}
      </Section>
    </>
  )
}

export function FeeReport() {
  const [params, setParams] = useSearchParams()
  const latest = currentMonth()
  const raw = params.get('month')
  // Default to last month: the most recent one that is likely to be closed.
  const month = raw && /^\d{4}-\d{2}$/.test(raw) ? raw : addMonths(latest, -1)
  const q = useQuery(`alloc:${month}`, (signal) => api.allocations(month, signal))
  return (
    <Page title="Where my subscription went" intro="Your subscription is split among the artists you listened to, by listening time." actions={<MonthPicker month={month} latest={latest} onChange={(m) => setParams({ month: m })} />}>
      <QueryView query={q}>{(data) => <Report data={data} />}</QueryView>
    </Page>
  )
}

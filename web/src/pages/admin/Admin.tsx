import { createContext, Suspense, useContext, useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { NavLink, Outlet, useLocation, useSearchParams } from 'react-router'
import { api, isApiError } from '../../api/client'
import type { AdminLimits, AdminMonth, AdminPayout, ArtistCard, AuditEntry, FraudFlag, LimitsOverride, List, MatchTrack, Payout, ReviewCounts, Takedown, TakedownStatus, UploadMatch } from '../../api/types'
import { useMoney } from '../../app/site'
import { ActionError, Loading, Page, QueryView } from '../../app/states'
import { useAction, useQuery, type Query } from '../../app/useQuery'
import { currentMonth, formatDateTime, formatMonth } from '../../lib/format'
import { formatBytes, minutesText } from '../../lib/limits'
import { stationsDataSummary } from '../../lib/stations'
import { Badge, Button, ConfirmDialog, DataTable, Dialog, EmptyState, Link, Notice, Select, Tabs, TextArea, TextField, useToast, type Tone } from '../../ui'
import { TrackStatusBadge } from '../artist/common'
import { Stat } from '../../ui/charts'
import { TAKEDOWN } from '../artist/Takedowns'

// What waits for a person, loaded once for every admin screen: the nav shows it as counts and the
// review overview as tiles. Reloaded on every move between admin screens and after each decision.
const CountsContext = createContext<Query<ReviewCounts> | null>(null)

/** The review counts, or null outside the admin screens. */
export const useReviewCounts = () => useContext(CountsContext)

/** Wraps every /admin screen (inside RequireAdmin). */
export function AdminLayout() {
  const counts = useQuery('adm-review', (signal) => api.reviewCounts(signal))
  const { pathname } = useLocation()
  const { reload } = counts
  const seen = useRef(pathname)
  useEffect(() => {
    if (seen.current === pathname) return
    seen.current = pathname
    reload()
  }, [pathname, reload])
  return (
    <CountsContext.Provider value={counts}>
      <Suspense fallback={<Loading />}>
        <Outlet />
      </Suspense>
    </CountsContext.Provider>
  )
}

const ADMIN_TABS: { to: string; label: string; count?: keyof ReviewCounts }[] = [
  { to: '/admin', label: 'Review' },
  { to: '/admin/takedowns', label: 'Takedowns', count: 'takedowns' },
  { to: '/admin/duplicates', label: 'Duplicates', count: 'heldUploads' },
  { to: '/admin/flags', label: 'Fraud flags', count: 'flags' },
  { to: '/admin/months', label: 'Months' },
  { to: '/admin/payouts', label: 'Payouts', count: 'payouts' },
  { to: '/admin/new-artists', label: 'New artists', count: 'newArtists' },
  { to: '/admin/limits', label: 'Upload limits' },
  { to: '/admin/audit', label: 'Audit log' },
  { to: '/admin/stations', label: 'Stations data' },
]

export function AdminPage({ title, intro, children, actions }: { title: string; intro?: string; children: ReactNode; actions?: ReactNode }) {
  const counts = useReviewCounts()?.data
  return (
    <Page title={title} intro={intro} actions={actions} wide>
      <nav className="subnav" aria-label="Admin">
        {ADMIN_TABS.map((t) => {
          const n = t.count && counts ? counts[t.count] : 0
          return (
            <NavLink key={t.to} to={t.to} end={t.to === '/admin'} className="nav-link">
              {t.label}
              {n > 0 ? (
                <>
                  <span className="nav-count" aria-hidden="true">{n.toLocaleString('en-US')}</span>
                  <span className="sr-only"> ({n.toLocaleString('en-US')} waiting)</span>
                </>
              ) : null}
            </NavLink>
          )
        })}
      </nav>
      {children}
    </Page>
  )
}

/** "Show more" for cursor-paged lists: appends the next page to the loaded data. */
function More<T>({ query, load }: { query: Query<List<T>>; load: (cursor: string) => Promise<List<T>> }) {
  const more = useAction(async (cursor: string) => {
    const page = await load(cursor)
    query.setData((d) => (d ? { items: [...d.items, ...page.items], next: page.next } : page))
  })
  const next = query.data?.next
  if (!next) return null
  return (
    <div className="stack tight">
      <ActionError error={more.error} />
      <div className="row">
        <Button label="Show more" loading={more.pending} onClick={() => void more.run(next)} />
      </div>
    </div>
  )
}

const Json = ({ value }: { value: object | null }) => (value && Object.keys(value).length ? <pre className="pre">{JSON.stringify(value, null, 1)}</pre> : <span className="muted">—</span>)

// Takedowns

type TakedownAction = 'remove' | 'reject' | 'restore'
const ACTION: Record<TakedownAction, { label: string; verb: string; help: string }> = {
  remove: { label: 'Remove track', verb: 'Remove', help: 'The track stops playing at once and the artist is told. Use for a valid notice.' },
  reject: { label: 'Reject notice', verb: 'Reject', help: 'The track stays up. Use when the notice is incomplete or plainly wrong.' },
  restore: { label: 'Restore track', verb: 'Restore', help: 'The track goes live again. Use after a counter-notice when the claimant has not gone to court in time.' },
}
const actionsFor = (s: TakedownStatus): TakedownAction[] => (s === 'received' ? ['remove', 'reject'] : s === 'removed' || s === 'counter_noticed' ? ['restore'] : [])

function TakedownActionDialog({ takedown, action, onClose, onDone }: { takedown: Takedown; action: TakedownAction; onClose: () => void; onDone: (t: Takedown) => void }) {
  const [note, setNote] = useState('')
  const [tried, setTried] = useState(false)
  const act = useAction(async () => {
    onDone(await api.takedownAction(takedown.id, { action, note: note.trim() }))
    onClose()
  })
  return (
    <Dialog open onClose={onClose} title={ACTION[action].label} subtitle={`“${takedown.track.title}” by ${takedown.track.artist.name}`}>
      <form
        className="stack"
        noValidate
        onSubmit={(e: FormEvent) => {
          e.preventDefault()
          setTried(true)
          if (note.trim()) void act.run()
        }}
      >
        <p className="muted" style={{ margin: 0 }}>{ACTION[action].help}</p>
        <TextArea label="Note" value={note} onChange={setNote} required description="Recorded in the audit log and shown to the artist." error={tried && !note.trim() ? 'Write a short note saying why.' : null} />
        <ActionError error={act.error} />
        <div className="row end">
          <Button label="Cancel" onClick={onClose} />
          <Button label={ACTION[action].verb} variant={action === 'remove' ? 'destructive' : 'primary'} type="submit" loading={act.pending} />
        </div>
      </form>
    </Dialog>
  )
}

type TakedownFilter = 'open' | TakedownStatus | 'all'

export function AdminTakedowns() {
  const [filter, setFilter] = useState<TakedownFilter>('received')
  const status = filter === 'all' || filter === 'open' ? undefined : filter
  const q = useQuery(`adm-takedowns:${filter}`, (signal) => api.adminTakedowns({ status, limit: 50 }, signal))
  const [acting, setActing] = useState<{ takedown: Takedown; action: TakedownAction } | null>(null)
  const counts = useReviewCounts()
  return (
    <AdminPage title="Takedown queue" intro="Copyright notices. Act on new notices promptly, and keep a note of every decision.">
      <Tabs<TakedownFilter>
        label="Filter by status"
        value={filter}
        onChange={setFilter}
        tabs={[
          { value: 'received', label: 'New' },
          { value: 'counter_noticed', label: 'Counter-noticed' },
          { value: 'removed', label: 'Removed' },
          { value: 'rejected', label: 'Rejected' },
          { value: 'restored', label: 'Restored' },
          { value: 'all', label: 'All' },
        ]}
      />
      <QueryView query={q}>
        {(data) =>
          data.items.length ? (
            <>
              <ul className="list-plain">
                {data.items.map((t) => (
                  <li key={t.id} className="item-card">
                    <div className="row between">
                      <span>
                        <strong>{t.track.title}</strong> <span className="muted">by</span> <Link to={`/artists/${t.track.artist.slug}`}>{t.track.artist.name}</Link>
                      </span>
                      <Badge tone={TAKEDOWN[t.status]?.tone ?? 'neutral'}>{TAKEDOWN[t.status]?.label ?? t.status}</Badge>
                    </div>
                    <dl className="kv">
                      <dt>Received</dt>
                      <dd>{formatDateTime(t.receivedAt)}</dd>
                      <dt>Claimant</dt>
                      <dd>{t.claimantName}</dd>
                      <dt>Notice</dt>
                      <dd><p className="pre">{t.noticeText}</p></dd>
                      {t.counterNotice ? (<><dt>Counter-notice</dt><dd><p className="pre">{t.counterNotice}</p></dd></>) : null}
                      {t.actionNote ? (<><dt>Note</dt><dd>{t.actionNote}</dd></>) : null}
                    </dl>
                    <div className="row">
                      {actionsFor(t.status).map((a) => (
                        <Button key={a} label={ACTION[a].label} variant={a === 'remove' ? 'destructive' : 'secondary'} onClick={() => setActing({ takedown: t, action: a })} />
                      ))}
                    </div>
                  </li>
                ))}
              </ul>
              <More query={q} load={(cursor) => api.adminTakedowns({ status, cursor, limit: 50 })} />
            </>
          ) : (
            <EmptyState compact title="Nothing here" description={filter === 'received' ? 'There are no new notices to review.' : 'No notices have this status.'} />
          )
        }
      </QueryView>
      {acting ? (
        <TakedownActionDialog
          takedown={acting.takedown}
          action={acting.action}
          onClose={() => setActing(null)}
          onDone={(t) => {
            q.setData((d) => (d ? { ...d, items: status && t.status !== status ? d.items.filter((x) => x.id !== t.id) : d.items.map((x) => (x.id === t.id ? t : x)) } : d))
            counts?.reload()
          }}
        />
      ) : null}
    </AdminPage>
  )
}

// Duplicates

const REASON: Record<UploadMatch['reason'], string> = {
  other_artist: 'Sounds like another artist’s track',
  taken_down: 'Sounds like a track that was taken down',
}

function MatchSide({ heading, track, date }: { heading: string; track: MatchTrack; date?: string }) {
  return (
    <section className="dup-side" aria-label={`${heading}: ${track.title}`}>
      <span className="dup-heading">{heading}</span>
      <div className="row between" style={{ alignItems: 'flex-start', flexWrap: 'nowrap' }}>
        <div style={{ minWidth: 0 }}>
          <strong className="dup-title">{track.title}</strong>
          <div className="muted" style={{ fontSize: 14 }}>
            by <Link to={`/artists/${track.artistSlug}`}>{track.artistName}</Link>
          </div>
        </div>
        <TrackStatusBadge status={track.status} />
      </div>
      {date ? <span className="muted" style={{ fontSize: 14 }}>{date}</span> : null}
      {track.previewUrl ? (
        <audio className="dup-audio" controls preload="none" src={track.previewUrl} aria-label={`Preview of “${track.title}” by ${track.artistName}`} />
      ) : (
        <span className="muted" style={{ fontSize: 14 }}>No preview is available.</span>
      )}
    </section>
  )
}

export function AdminDuplicates() {
  const toast = useToast()
  const q = useQuery('adm-duplicates', (signal) => api.duplicates(signal))
  const [rejecting, setRejecting] = useState<UploadMatch | null>(null)
  const [deciding, setDeciding] = useState<string | null>(null)
  const drop = (m: UploadMatch) => q.setData((d) => (d ? { items: d.items.filter((x) => x.track.id !== m.track.id) } : d))
  const resolve = useAction(async (m: UploadMatch, action: 'release' | 'reject') => {
    setDeciding(m.id)
    try {
      await api.resolveDuplicate(m.id, { action })
    } catch (e) {
      // Someone else decided it meanwhile: show the server's message and the list as it is now.
      if (isApiError(e, 'conflict') || isApiError(e, 'not_found')) q.reload()
      throw e
    } finally {
      setDeciding(null)
    }
    drop(m)
    toast(action === 'release' ? `“${m.track.title}” is live` : `“${m.track.title}” was rejected and ${m.track.artistName} got a strike`)
  })
  return (
    <AdminPage title="Duplicate uploads" intro="Uploads held because they sound like another artist’s track or a taken-down one. Listen to both, then release or reject.">
      <ActionError error={resolve.error} />
      <QueryView query={q}>
        {(data) =>
          data.items.length ? (
            <ul className="list-plain">
              {data.items.map((m) => (
                <li key={m.id} className="item-card">
                  <div className="row between">
                    <span className="muted">{REASON[m.reason] ?? m.reason}</span>
                    <span className="dup-score">
                      <strong className="num">{Math.round(m.score * 100)}%</strong> match
                    </span>
                  </div>
                  <div className="dup-pair">
                    <MatchSide heading="New upload" track={m.track} date={`Held ${formatDateTime(m.createdAt)}`} />
                    <MatchSide heading="Sounds like" track={m.matched} />
                  </div>
                  <div className="row end">
                    <Button label={`Reject “${m.track.title}”`} variant="destructive" disabled={deciding !== null} onClick={() => setRejecting(m)} />
                    <Button label={`Release “${m.track.title}”`} variant="primary" loading={deciding === m.id && !rejecting} disabled={deciding !== null && deciding !== m.id} onClick={() => void resolve.run(m, 'release')} />
                  </div>
                </li>
              ))}
            </ul>
          ) : (
            <EmptyState compact title="Nothing is held" description="Uploads that sound like another track wait here for review." />
          )
        }
      </QueryView>
      <ConfirmDialog
        open={!!rejecting}
        onClose={() => setRejecting(null)}
        title={rejecting ? `Reject “${rejecting.track.title}”?` : 'Reject this upload?'}
        description={`The upload is taken down and ${rejecting?.track.artistName ?? 'its artist'} gets a strike, as for an upheld copyright notice. Repeated strikes suspend the artist.`}
        confirmLabel="Reject and give a strike"
        destructive
        loading={resolve.pending}
        onConfirm={async () => {
          if (rejecting) await resolve.run(rejecting, 'reject')
          setRejecting(null)
        }}
      />
    </AdminPage>
  )
}

// Fraud flags

const FLAG: Record<FraudFlag['status'], { label: string; tone: Tone }> = {
  open: { label: 'Open', tone: 'warning' },
  cleared: { label: 'Cleared', tone: 'success' },
  confirmed: { label: 'Confirmed', tone: 'error' },
}

export function AdminFlags() {
  const toast = useToast()
  const [status, setStatus] = useState<FraudFlag['status']>('open')
  const q = useQuery(`adm-flags:${status}`, (signal) => api.flags({ status, limit: 50 }, signal))
  const [confirming, setConfirming] = useState<{ flag: FraudFlag; outcome: 'cleared' | 'confirmed' } | null>(null)
  const counts = useReviewCounts()
  const resolve = useAction(async (flag: FraudFlag, outcome: 'cleared' | 'confirmed') => {
    const next = await api.resolveFlag(flag.id, outcome)
    q.setData((d) => (d ? { ...d, items: d.items.filter((f) => f.id !== next.id) } : d))
    counts?.reload()
    toast(outcome === 'cleared' ? 'Flag cleared: held money is released' : 'Flag confirmed: held money is returned')
  })
  return (
    <AdminPage title="Fraud flags" intro="Listening that looks arranged. Flagged allocations are held out of the payout until reviewed.">
      <Tabs label="Filter by status" value={status} onChange={setStatus} tabs={[{ value: 'open', label: 'Open' }, { value: 'cleared', label: 'Cleared' }, { value: 'confirmed', label: 'Confirmed' }]} />
      <ActionError error={resolve.error} />
      <QueryView query={q}>
        {(data) => (
          <>
            <DataTable<FraudFlag>
              label="Fraud flags"
              rows={data.items}
              rowKey={(f) => f.id}
              empty={<EmptyState compact title="No flags" description={status === 'open' ? 'Nothing is waiting for review.' : 'No flags have this status.'} />}
              columns={[
                { key: 'month', header: 'Month', cell: (f) => formatMonth(f.month) },
                { key: 'reason', header: 'Reason' },
                { key: 'artist', header: 'Artist', cell: (f) => (f.artist ? <Link to={`/artists/${f.artist.slug}`}>{f.artist.name}</Link> : <span className="muted">—</span>) },
                { key: 'userId', header: 'Member', cell: (f) => (f.userId ? <code className="pre">{f.userId.slice(0, 8)}</code> : <span className="muted">—</span>) },
                { key: 'details', header: 'Details', cell: (f) => <Json value={f.details} /> },
                { key: 'status', header: 'Status', cell: (f) => <Badge tone={FLAG[f.status]?.tone ?? 'neutral'}>{FLAG[f.status]?.label ?? f.status}</Badge> },
                {
                  key: 'actions',
                  header: 'Actions',
                  cell: (f) =>
                    f.status === 'open' ? (
                      <span className="row">
                        <Button label="Clear" size="sm" onClick={() => setConfirming({ flag: f, outcome: 'cleared' })} />
                        <Button label="Confirm" size="sm" variant="destructive" onClick={() => setConfirming({ flag: f, outcome: 'confirmed' })} />
                      </span>
                    ) : (
                      <span className="muted">Resolved</span>
                    ),
                },
              ]}
            />
            <More query={q} load={(cursor) => api.flags({ status, cursor, limit: 50 })} />
          </>
        )}
      </QueryView>
      <ConfirmDialog
        open={!!confirming}
        onClose={() => setConfirming(null)}
        title={confirming?.outcome === 'confirmed' ? 'Confirm this flag?' : 'Clear this flag?'}
        description={
          confirming?.outcome === 'confirmed'
            ? 'The held amount is not paid to this artist. It goes back to the member’s other artists.'
            : 'The held amount is released to the artist in the next payout.'
        }
        confirmLabel={confirming?.outcome === 'confirmed' ? 'Confirm flag' : 'Clear flag'}
        destructive={confirming?.outcome === 'confirmed'}
        loading={resolve.pending}
        onConfirm={async () => {
          if (confirming) await resolve.run(confirming.flag, confirming.outcome)
          setConfirming(null)
        }}
      />
    </AdminPage>
  )
}

// Months

export function AdminMonths() {
  const toast = useToast()
  const q = useQuery('adm-months', (signal) => api.adminMonths({ limit: 36 }, signal))
  const [running, setRunning] = useState<string | null>(null)
  const [queued, setQueued] = useState<string[]>([])
  const run = useAction(async (month: string) => {
    await api.runMonth(month)
    setQueued((m) => [...m, month])
    toast(`Payout run queued for ${formatMonth(month)}`)
  })
  const reconcile = useAction(async () => {
    await api.reconcileBilling()
    toast('Reconcile queued')
  })
  const thisMonth = currentMonth()
  return (
    <AdminPage
      title="Months"
      intro="Each month is closed by the payout run. A closed month is never recomputed, so running it again is safe."
      actions={<Button label="Reconcile with payment provider" loading={reconcile.pending} onClick={() => void reconcile.run()} />}
    >
      <ActionError error={run.error ?? reconcile.error} />
      {reconcile.error ? null : (
        <p className="muted" style={{ margin: 0, fontSize: 14 }}>
          Reconcile re-reads memberships and charges from the payment provider. Use it after a failover, or when a membership looks out of date.
        </p>
      )}
      <QueryView query={q}>
        {(data) => (
          <>
            <DataTable<AdminMonth>
              label="Months"
              rows={data.items}
              rowKey={(m) => m.month}
              empty={<EmptyState compact title="No months yet" description="Months appear here once members have been charged." />}
              columns={[
                { key: 'month', header: 'Month', cell: (m) => formatMonth(m.month) },
                { key: 'closedAt', header: 'Status', cell: (m) => (m.closedAt ? <Badge tone="success">Closed {formatDateTime(m.closedAt)}</Badge> : <Badge tone={m.month >= thisMonth ? 'neutral' : 'warning'}>{m.month >= thisMonth ? 'In progress' : 'Open'}</Badge>) },
                { key: 'summary', header: 'Summary', cell: (m) => <Json value={m.summary} /> },
                {
                  key: 'run',
                  header: 'Payout run',
                  cell: (m) =>
                    m.month >= thisMonth ? (
                      <span className="muted">After the month ends</span>
                    ) : queued.includes(m.month) ? (
                      <span role="status">Queued</span>
                    ) : (
                      <Button label={m.closedAt ? `Run ${formatMonth(m.month)} again` : `Run ${formatMonth(m.month)}`} size="sm" onClick={() => setRunning(m.month)} />
                    ),
                },
              ]}
            />
            <More query={q} load={(cursor) => api.adminMonths({ cursor, limit: 36 })} />
          </>
        )}
      </QueryView>
      {queued.length ? <Notice tone="info" title="The run happens in the background" action={<Button label="Refresh" size="sm" onClick={q.reload} />}>Refresh in a minute to see the result.</Notice> : null}
      <ConfirmDialog
        open={!!running}
        onClose={() => setRunning(null)}
        title={running ? `Run payouts for ${formatMonth(running)}?` : 'Run payouts?'}
        description="This closes the month if it is open, writes the allocations and sends transfers to artists who are due one. Allocations of a closed month are not recomputed and each transfer is sent only once."
        confirmLabel="Run payouts"
        loading={run.pending}
        onConfirm={async () => {
          if (running) await run.run(running)
          setRunning(null)
        }}
      />
    </AdminPage>
  )
}

// Payouts

const PAYOUT: Record<Payout['status'], { label: string; tone: Tone }> = {
  pending: { label: 'Pending', tone: 'info' },
  paid: { label: 'Paid', tone: 'success' },
  failed: { label: 'Failed', tone: 'error' },
}

function ResolvePayout({ payout, onClose, onDone }: { payout: AdminPayout; onClose: () => void; onDone: (p: Payout) => void }) {
  const money = useMoney()
  const [outcome, setOutcome] = useState<'paid' | 'failed'>('paid')
  const [transferId, setTransferId] = useState(payout.stripeTransferId ?? '')
  const [tried, setTried] = useState(false)
  const missing = outcome === 'paid' && !transferId.trim()
  const resolve = useAction(async () => {
    onDone(await api.resolvePayout(payout.id, outcome === 'paid' ? { outcome, transferId: transferId.trim() } : { outcome }))
    onClose()
  })
  return (
    <Dialog open onClose={onClose} title="Settle this payout" subtitle={`${money(payout.amountCents)} to ${payout.artist.name} for ${formatMonth(payout.month)}`}>
      <form
        className="stack"
        noValidate
        onSubmit={(e: FormEvent) => {
          e.preventDefault()
          setTried(true)
          if (!missing) void resolve.run()
        }}
      >
        <p className="muted" style={{ margin: 0 }}>
          The transfer was started but its result never came back. Look it up at the payment provider first, then record what really happened.
          Marking it failed lets the next run send it again, so be sure the money did not move.
        </p>
        <Select label="What happened" value={outcome} onChange={setOutcome} options={[{ value: 'paid', label: 'The transfer went through' }, { value: 'failed', label: 'The transfer did not happen' }]} />
        {outcome === 'paid' ? <TextField label="Transfer ID" value={transferId} onChange={setTransferId} required description="The payment provider’s ID for the transfer." error={tried && missing ? 'Enter the transfer ID.' : null} /> : null}
        <ActionError error={resolve.error} />
        <div className="row end">
          <Button label="Cancel" onClick={onClose} />
          <Button label={outcome === 'paid' ? 'Mark as paid' : 'Mark as failed'} variant={outcome === 'paid' ? 'primary' : 'destructive'} type="submit" loading={resolve.pending} />
        </div>
      </form>
    </Dialog>
  )
}

type PayoutFilter = 'all' | Payout['status']

export function AdminPayouts() {
  const money = useMoney()
  const [filter, setFilter] = useState<PayoutFilter>('pending')
  const status = filter === 'all' ? undefined : filter
  const q = useQuery(`adm-payouts:${filter}`, (signal) => api.adminPayouts({ status, limit: 50 }, signal))
  const [settling, setSettling] = useState<AdminPayout | null>(null)
  const counts = useReviewCounts()
  const waiting = q.data?.items.filter((p) => p.needsReview).length ?? 0
  return (
    <AdminPage title="Payouts" intro="Transfers to artists, newest first. A transfer that has been pending for most of a day needs a person to settle it.">
      <Tabs<PayoutFilter> label="Filter by status" value={filter} onChange={setFilter} tabs={[{ value: 'pending', label: 'Pending' }, { value: 'failed', label: 'Failed' }, { value: 'paid', label: 'Paid' }, { value: 'all', label: 'All' }]} />
      {waiting ? <Notice tone="warning" title={`${waiting} ${waiting === 1 ? 'payout needs' : 'payouts need'} review`}>Their outcome is unknown. Check each one at the payment provider and settle it.</Notice> : null}
      <QueryView query={q}>
        {(data) => (
          <>
            <DataTable<AdminPayout>
              label="Payouts"
              rows={data.items}
              rowKey={(p) => p.id}
              empty={<EmptyState compact title="No payouts" description="No payouts have this status." />}
              columns={[
                { key: 'createdAt', header: 'Started', cell: (p) => formatDateTime(p.createdAt) },
                { key: 'month', header: 'For', cell: (p) => formatMonth(p.month) },
                { key: 'artist', header: 'Artist', cell: (p) => <Link to={`/artists/${p.artist.slug}`}>{p.artist.name}</Link> },
                { key: 'amountCents', header: 'Amount', align: 'end', cell: (p) => <span className="num">{money(p.amountCents)}</span> },
                {
                  key: 'status',
                  header: 'Status',
                  cell: (p) => (
                    <span className="row">
                      <Badge tone={PAYOUT[p.status]?.tone ?? 'neutral'}>{PAYOUT[p.status]?.label ?? p.status}</Badge>
                      {p.needsReview ? <Badge tone="warning">Needs review</Badge> : null}
                    </span>
                  ),
                },
                { key: 'detail', header: 'Detail', cell: (p) => (p.failureReason ? p.failureReason : p.stripeTransferId ? <code className="pre">{p.stripeTransferId}</code> : <span className="muted">—</span>) },
                { key: 'action', header: 'Action', cell: (p) => (p.needsReview ? <Button label={`Settle payout to ${p.artist.name}`} size="sm" onClick={() => setSettling(p)} /> : <span className="muted">—</span>) },
              ]}
            />
            <More query={q} load={(cursor) => api.adminPayouts({ status, cursor, limit: 50 })} />
          </>
        )}
      </QueryView>
      {settling ? (
        <ResolvePayout
          payout={settling}
          onClose={() => setSettling(null)}
          onDone={(p) => {
            q.setData((d) => {
              if (!d) return d
              const merged = d.items.map((x) => (x.id === p.id ? { ...x, ...p, needsReview: false } : x))
              return { ...d, items: status ? merged.filter((x) => x.status === status) : merged }
            })
            counts?.reload()
          }}
        />
      ) : null}
    </AdminPage>
  )
}

// Audit log

export function AdminAudit() {
  const q = useQuery('adm-audit', (signal) => api.audit({ limit: 50 }, signal))
  return (
    <AdminPage title="Audit log" intro="Who changed what, and when. Covers admin actions and payout runs.">
      <QueryView query={q}>
        {(data) => (
          <>
            <DataTable<AuditEntry>
              label="Audit log"
              rows={data.items}
              rowKey={(e) => e.id}
              empty={<EmptyState compact title="Nothing recorded yet" />}
              columns={[
                { key: 'createdAt', header: 'When', cell: (e) => formatDateTime(e.createdAt) },
                { key: 'actor', header: 'Who' },
                { key: 'action', header: 'Action', cell: (e) => <code className="pre">{e.action}</code> },
                { key: 'subject', header: 'Subject', cell: (e) => <span className="pre">{e.subjectType} {e.subjectId.slice(0, 13)}</span> },
                { key: 'details', header: 'Details', cell: (e) => <Json value={e.details} /> },
              ]}
            />
            <More query={q} load={(cursor) => api.audit({ cursor, limit: 50 })} />
          </>
        )}
      </QueryView>
    </AdminPage>
  )
}

// Upload limits

/** One editable limit: the field's text ('' keeps the site setting) and its allowed range. */
type LimitField = { key: 'maxFileMb' | 'maxMinutes' | 'tracksPerDay' | 'storageMb'; label: string; min: number; max: number; error: string }
const LIMIT_FIELDS: LimitField[] = [
  { key: 'maxFileMb', label: 'Largest file (MB)', min: 1, max: 2000, error: 'The file size limit must be between 1 and 2,000 MB.' },
  { key: 'maxMinutes', label: 'Longest track (minutes)', min: 1, max: 600, error: 'The length limit must be between 1 and 600 minutes.' },
  { key: 'tracksPerDay', label: 'New tracks per day', min: 0, max: 1000, error: 'Tracks per day must be between 0 and 1,000.' },
  { key: 'storageMb', label: 'Storage (MB)', min: 0, max: 10_000_000, error: 'Storage must be between 0 and 10,000,000 MB.' },
]
type LimitTexts = Record<LimitField['key'], string>

const textsOf = (o: LimitsOverride): LimitTexts => ({
  maxFileMb: o.maxFileMb?.toString() ?? '',
  maxMinutes: o.maxMinutes?.toString() ?? '',
  tracksPerDay: o.tracksPerDay?.toString() ?? '',
  storageMb: o.storageMb?.toString() ?? '',
})

/** The value in force for a field, for the hint under it. */
function effectiveText(f: LimitField, l: AdminLimits): string {
  const e = l.effective
  const set = l.override[f.key] !== null && l.override[f.key] !== undefined
  const source = set ? 'set for this artist' : f.key === 'storageMb' ? 'earned through plays' : 'site setting'
  const value =
    f.key === 'maxFileMb' ? formatBytes(e.maxFileBytes) : f.key === 'maxMinutes' ? minutesText(e.maxMinutes) : f.key === 'tracksPerDay' ? e.tracksPerDay.toLocaleString('en-US') : formatBytes(e.storageBytes)
  return `Now ${value} (${source}). Leave empty for the ${f.key === 'storageMb' ? 'allowance earned through plays' : 'site setting'}.`
}

function LimitsEditor({ slug }: { slug: string }) {
  const toast = useToast()
  const q = useQuery(`adm-limits:${slug}`, (signal) => api.adminArtistLimits(slug, signal))
  return (
    <QueryView query={q}>
      {(data) => (
        <LimitsForm
          key={JSON.stringify(data.override)}
          slug={slug}
          data={data}
          onSaved={(next, cleared) => {
            q.setData(next)
            toast(cleared ? `${next.artist} is back on the site settings` : `Limits saved for ${next.artist}`)
          }}
        />
      )}
    </QueryView>
  )
}

function LimitsForm({ slug, data, onSaved }: { slug: string; data: AdminLimits; onSaved: (l: AdminLimits, cleared: boolean) => void }) {
  const [texts, setTexts] = useState<LimitTexts>(() => textsOf(data.override))
  const [note, setNote] = useState(data.override.note ?? '')
  const [tried, setTried] = useState(false)
  const problems = Object.fromEntries(
    LIMIT_FIELDS.map((f) => {
      const t = texts[f.key].trim().replace(/,/g, '')
      if (t === '') return [f.key, null]
      const n = Number(t)
      return [f.key, /^\d+$/.test(t) && n >= f.min && n <= f.max ? null : f.error]
    }),
  ) as Record<LimitField['key'], string | null>
  const noteError = note.trim().length > 200 ? 'Keep the note to 200 characters.' : null
  const save = useAction(async (clear: boolean) => {
    const body: LimitsOverride = clear ? {} : { note: note.trim() }
    if (!clear) for (const f of LIMIT_FIELDS) {
      const t = texts[f.key].trim().replace(/,/g, '')
      body[f.key] = t === '' ? null : Number(t)
    }
    onSaved(await api.setAdminArtistLimits(slug, body), clear)
  })
  const e = data.effective
  return (
    <div className="stack">
      <dl className="kv" aria-label={`Limits in force for ${data.artist}`}>
        <dt>Artist</dt><dd>{data.artist} <span className="muted">· {slug}</span></dd>
        <dt>Storage used</dt><dd className="num">{formatBytes(data.usedBytes)} of {formatBytes(e.storageBytes)}{e.storageSet ? ' (set by hand)' : ' (earned)'}</dd>
        <dt>Largest file</dt><dd className="num">{formatBytes(e.maxFileBytes)}</dd>
        <dt>Longest track</dt><dd>{minutesText(e.maxMinutes)}</dd>
        <dt>New tracks per day</dt><dd className="num">{e.tracksPerDay.toLocaleString('en-US')}</dd>
      </dl>
      <form
        className="stack"
        noValidate
        onSubmit={(ev: FormEvent) => {
          ev.preventDefault()
          setTried(true)
          if (!noteError && LIMIT_FIELDS.every((f) => !problems[f.key])) void save.run(false)
        }}
      >
        <div className="limits-form">
          {LIMIT_FIELDS.map((f) => (
            <TextField key={f.key} label={f.label} value={texts[f.key]} onChange={(v) => setTexts((t) => ({ ...t, [f.key]: v }))} optional description={effectiveText(f, data)} error={tried ? problems[f.key] : null} />
          ))}
        </div>
        <TextField label="Note" value={note} onChange={setNote} optional description="Why these limits, for other admins. Saved in the audit log." error={tried ? noteError : null} />
        <ActionError error={save.error} />
        <div className="row end">
          <Button label="Use site settings" onClick={() => void save.run(true)} disabled={save.pending} />
          <Button label="Save limits" variant="primary" type="submit" loading={save.pending} />
        </div>
      </form>
    </div>
  )
}

export function AdminUploadLimits() {
  const [params, setParams] = useSearchParams()
  const slug = params.get('artist') ?? ''
  const [text, setText] = useState('')
  const [found, setFound] = useState<{ q: string; items: ArtistCard[] } | null>(null)
  const search = useAction(async () => {
    const q = text.trim()
    if (!q) return
    setFound({ q, items: (await api.artists({ q, limit: 20 })).items })
  })
  const open = (s: string) => setParams({ artist: s })
  // Artists without public music are not in the search: offer the text as an address name instead.
  const asSlug = found && found.items.length === 0 && /^[a-z0-9-]+$/.test(found.q) ? found.q : null
  return (
    <AdminPage title="Upload limits" intro="Each artist gets the site settings unless you set their limits here. Storage otherwise grows with their plays.">
      <form className="stack tight" style={{ maxWidth: 520 }} onSubmit={(ev: FormEvent) => { ev.preventDefault(); void search.run() }}>
        <div className="row" style={{ alignItems: 'flex-end', flexWrap: 'nowrap' }}>
          <div style={{ flex: 1, minWidth: 0 }}>
            <TextField label="Find an artist" value={text} onChange={setText} placeholder="Name or address name" />
          </div>
          <Button label="Search" type="submit" loading={search.pending} />
        </div>
        <ActionError error={search.error} />
        {found ? (
          found.items.length || asSlug ? (
            <ul className="picker" aria-label="Artists found">
              {found.items.map((a) => (
                <li key={a.id}>
                  <button type="button" className="picker-item" onClick={() => open(a.slug)} aria-label={`Edit limits for ${a.name}`}>
                    <span className="picker-name">{a.name}</span>
                    <span className="muted">{a.slug}</span>
                  </button>
                </li>
              ))}
              {asSlug ? (
                <li>
                  <button type="button" className="picker-item" onClick={() => open(asSlug)}>
                    <span className="picker-name">Open “{asSlug}”</span>
                    <span className="muted">by address name</span>
                  </button>
                </li>
              ) : null}
            </ul>
          ) : (
            <span className="muted">No artist matches “{found.q}”. Artists without public music are found by their exact address name.</span>
          )
        ) : null}
      </form>
      {slug ? <LimitsEditor key={slug} slug={slug} /> : <EmptyState compact title="Choose an artist" description="Search by name, or type the artist’s address name to open someone without public music." />}
    </AdminPage>
  )
}

// Stations data

export function AdminStations() {
  const q = useQuery('adm-stations', (signal) => api.adminStationsData(signal))
  return (
    <AdminPage title="Stations data" intro="How much listening there is to learn from, for matching stations to what listeners play.">
      <QueryView query={q}>
        {(d) => (
          <div className="stack">
            <p style={{ margin: 0, maxWidth: '44em' }}>{stationsDataSummary(d)}</p>
            <div className="stats">
              <Stat label="Members listening" value={d.members.toLocaleString()} note={`Last ${d.days} days`} />
              <Stat label="Plays" value={d.plays.toLocaleString()} />
              <Stat label="Skips" value={d.skips.toLocaleString()} />
              <Stat label="Thumbs up and down" value={d.ratings.toLocaleString()} />
              <Stat label="Tracks with enough listeners" value={d.tracksWithListeners.toLocaleString()} note={`At least ${d.minListeners} each`} />
            </div>
          </div>
        )}
      </QueryView>
    </AdminPage>
  )
}

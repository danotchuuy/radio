import { useState, type FormEvent } from 'react'
import { api } from '../../api/client'
import type { AccessCode, AccessGrant } from '../../api/types'
import { useSite } from '../../app/site'
import { ActionError, Page, QueryView, Section } from '../../app/states'
import { useAction, useQuery } from '../../app/useQuery'
import { dateInputFromNow, daysLabel, endDateProblem, endOfLocalDay, MAX_AHEAD_DAYS, MAX_EMAILS, parseEmails, shareMessage } from '../../lib/access'
import { formatDate } from '../../lib/format'
import { localTimeZone } from '../../lib/schedule'
import { Badge, Button, Checkbox, ConfirmDialog, Dialog, EmptyState, Notice, TextArea, TextField, useToast, type Tone } from '../../ui'
import { ArtistNav } from './common'

const STATE: Record<Exclude<AccessCode['state'], 'open'>, { label: string; tone: Tone }> = {
  used_up: { label: 'Used up', tone: 'neutral' },
  expired: { label: 'Expired', tone: 'neutral' },
  revoked: { label: 'Revoked', tone: 'warning' },
}

const DAY_PRESETS = [7, 30, 90, 365]

/** Copies text and says so in a toast. */
function useCopy() {
  const toast = useToast()
  return async (text: string, what: string) => {
    try {
      await navigator.clipboard.writeText(text)
      toast(`${what} copied`)
    } catch {
      toast('This browser would not copy. Select the text and copy it yourself.', { tone: 'error' })
    }
  }
}

/** A date input read in the artist's time zone; the access ends at the end of that day. */
function EndDateField({ id, label, value, onChange, error, description }: { id: string; label: string; value: string; onChange: (v: string) => void; error: string | null; description: string }) {
  const zone = localTimeZone()
  return (
    <div className="stack tight">
      <label htmlFor={id} className="field-label">
        {label}
      </label>
      <input
        id={id}
        className="datetime-input"
        type="date"
        value={value}
        min={dateInputFromNow(0, zone)}
        max={dateInputFromNow(MAX_AHEAD_DAYS, zone)}
        aria-describedby={error ? `${id}-help ${id}-error` : `${id}-help`}
        aria-invalid={error ? true : undefined}
        onChange={(e) => onChange(e.target.value)}
      />
      <span id={`${id}-help`} className="muted" style={{ fontSize: 14 }}>
        {description}
      </span>
      {error ? (
        <span id={`${id}-error`} className="field-error">
          {error}
        </span>
      ) : null}
    </div>
  )
}

/** A whole number in a range, or null. */
function wholeNumber(value: string, min: number, max: number): number | null {
  if (!/^\d+$/.test(value.trim())) return null
  const n = Number(value.trim())
  return n >= min && n <= max ? n : null
}

function NewCodeDialog({ onClose, onCreated }: { onClose: () => void; onCreated: (c: AccessCode) => void }) {
  const zone = localTimeZone()
  const [label, setLabel] = useState('')
  const [uses, setUses] = useState('50')
  const [days, setDays] = useState('30')
  const [until, setUntil] = useState(() => dateInputFromNow(30, zone))
  const [tried, setTried] = useState(false)
  const labelError = label.trim().length > 60 ? 'Keep the label to 60 characters.' : null
  const maxUses = wholeNumber(uses, 1, 1000)
  const accessDays = wholeNumber(days, 1, 365)
  const untilError = endDateProblem(until, zone)
  const create = useAction(async () => {
    const c = await api.createAccessCode({ label: label.trim() || undefined, maxUses: maxUses!, accessDays: accessDays!, expiresAt: endOfLocalDay(until, zone)! })
    onCreated(c)
  })
  const submit = (e: FormEvent) => {
    e.preventDefault()
    setTried(true)
    if (!labelError && maxUses && accessDays && !untilError) void create.run()
  }
  return (
    <Dialog open onClose={onClose} title="New code">
      <form className="stack" noValidate onSubmit={submit}>
        <TextField label="Label" optional value={label} onChange={setLabel} placeholder="YouTube members, March" description="Only you see it." error={tried ? labelError : null} />
        <TextField label="Number of uses" value={uses} onChange={setUses} description="How many people can redeem it, up to 1,000." error={tried && !maxUses ? 'Enter a number from 1 to 1,000.' : null} />
        <div className="stack tight">
          <TextField label="Access length in days" value={days} onChange={setDays} description="How long each person can listen after redeeming it." error={tried && !accessDays ? 'Enter a number of days from 1 to 365.' : null} />
          <div className="row" role="group" aria-label="Common lengths">
            {DAY_PRESETS.map((d) => (
              <Button key={d} size="sm" variant={String(d) === days.trim() ? 'primary' : 'secondary'} label={d === 365 ? '1 year' : daysLabel(d)} onClick={() => setDays(String(d))} />
            ))}
          </div>
        </div>
        <EndDateField id="code-until" label="Redeem by" value={until} onChange={setUntil} error={tried ? untilError : null} description="The code stops working after this day. At most a year ahead." />
        <ActionError error={create.error} />
        <div className="row end">
          <Button label="Cancel" onClick={onClose} />
          <Button label="Create code" variant="primary" type="submit" loading={create.pending} />
        </div>
      </form>
    </Dialog>
  )
}

function CreatedDialog({ code, onClose }: { code: AccessCode; onClose: () => void }) {
  const site = useSite()
  const copy = useCopy()
  const message = shareMessage(site.baseUrl || window.location.origin, code.code, code.accessDays)
  return (
    <Dialog open onClose={onClose} title="Your new code" subtitle="Share it where only your supporters can see it.">
      <div className="access-code-big" aria-label="New code">
        <code className="access-code">{code.code}</code>
        <Button label="Copy code" variant="primary" onClick={() => void copy(code.code, 'Code')} />
      </div>
      <div className="stack tight">
        <span className="field-label" id="share-label">
          Message to share
        </span>
        <p className="access-message" aria-labelledby="share-label">
          {message}
        </p>
        <div className="row">
          <Button label="Copy message" onClick={() => void copy(message, 'Message')} />
        </div>
      </div>
      <div className="row end">
        <Button label="Done" onClick={onClose} />
      </div>
    </Dialog>
  )
}

function CodeItem({ code, onRevoke }: { code: AccessCode; onRevoke: (c: AccessCode) => void }) {
  const copy = useCopy()
  const state = code.state === 'open' ? null : STATE[code.state]
  return (
    <li className="item-card access-item">
      <div className="row between">
        <div className="row">
          <code className="access-code">{code.code}</code>
          {state ? <Badge tone={state.tone}>{state.label}</Badge> : null}
        </div>
        <div className="row">
          {code.state === 'open' || code.state === 'used_up' ? <Button label="Copy" size="sm" onClick={() => void copy(code.code, 'Code')} /> : null}
          {code.state !== 'revoked' ? <Button label="Revoke" size="sm" variant="ghost" onClick={() => onRevoke(code)} /> : null}
        </div>
      </div>
      {code.label ? <strong>{code.label}</strong> : null}
      <p className="muted access-meta">
        <span>
          {code.uses.toLocaleString()} of {code.maxUses.toLocaleString()} used
        </span>
        <span>{code.state === 'revoked' ? `Revoked ${formatDate(code.revokedAt)}` : `Redeem by ${formatDate(code.expiresAt)}`}</span>
        <span>{daysLabel(code.accessDays)} of access</span>
      </p>
    </li>
  )
}

function Codes({ onRevoked }: { onRevoked: () => void }) {
  const toast = useToast()
  const q = useQuery('access-codes', (signal) => api.accessCodes(signal))
  const [creating, setCreating] = useState(false)
  const [created, setCreated] = useState<AccessCode | null>(null)
  const [revoking, setRevoking] = useState<AccessCode | null>(null)
  const revoke = useAction(async (c: AccessCode) => {
    const next = await api.revokeAccessCode(c.id)
    q.setData((d) => (d ? { items: d.items.map((x) => (x.id === next.id ? next : x)) } : d))
    toast(`Code ${c.code} revoked`)
    // The access the code gave has ended too.
    onRevoked()
  })
  return (
    <Section title="Codes" actions={<Button label="New code" variant="primary" size="sm" onClick={() => setCreating(true)} />}>
      <p className="muted" style={{ margin: 0 }}>
        Share a code in a members-only post. Each person who redeems it can listen for the length you choose.
      </p>
      <ActionError error={revoke.error} />
      <QueryView query={q}>
        {({ items }) =>
          items.length ? (
            <ul className="list-plain" aria-label="Codes">
              {items.map((c) => (
                <CodeItem key={c.id} code={c} onRevoke={setRevoking} />
              ))}
            </ul>
          ) : (
            <EmptyState compact title="No codes yet" description="Make a code to share with supporters on another site." />
          )
        }
      </QueryView>
      {creating ? (
        <NewCodeDialog
          onClose={() => setCreating(false)}
          onCreated={(c) => {
            setCreating(false)
            setCreated(c)
            q.setData((d) => ({ items: [c, ...(d?.items ?? [])] }))
          }}
        />
      ) : null}
      {created ? <CreatedDialog code={created} onClose={() => setCreated(null)} /> : null}
      <ConfirmDialog
        open={!!revoking}
        onClose={() => setRevoking(null)}
        title={revoking ? `Revoke ${revoking.code}?` : 'Revoke code'}
        description="The code stops working, and everyone who redeemed it loses access to your music."
        confirmLabel="Revoke code"
        destructive
        loading={revoke.pending}
        onConfirm={async () => {
          if (revoking) await revoke.run(revoking)
          setRevoking(null)
        }}
      />
    </Section>
  )
}

function GrantForm({ onGranted }: { onGranted: () => void }) {
  const zone = localTimeZone()
  const [text, setText] = useState('')
  const [note, setNote] = useState('')
  const [until, setUntil] = useState(() => dateInputFromNow(30, zone))
  const [tried, setTried] = useState(false)
  const [result, setResult] = useState<{ added: number; updated: number } | null>(null)
  const parsed = parseEmails(text)
  const emailsError = parsed.invalid.length
    ? `${parsed.invalid.slice(0, 3).map((s) => `“${s}”`).join(', ')} ${parsed.invalid.length === 1 ? 'is not an email address' : 'are not email addresses'}.`
    : !parsed.emails.length
      ? 'Enter at least one email address.'
      : parsed.emails.length > MAX_EMAILS
        ? `Enter at most ${MAX_EMAILS} addresses at a time.`
        : null
  const noteError = note.trim().length > 60 ? 'Keep the note to 60 characters.' : null
  const untilError = endDateProblem(until, zone)
  const grant = useAction(async () => {
    const r = await api.grantAccess({ emails: parsed.emails, note: note.trim() || undefined, expiresAt: endOfLocalDay(until, zone)! })
    setResult(r)
    setText('')
    setTried(false)
    onGranted()
  })
  const submit = (e: FormEvent) => {
    e.preventDefault()
    setTried(true)
    setResult(null)
    if (!emailsError && !noteError && !untilError) void grant.run()
  }
  return (
    <form className="form" noValidate onSubmit={submit}>
      <TextArea
        label="Email addresses"
        value={text}
        onChange={setText}
        rows={4}
        description={`Separate them with commas, spaces or new lines. Up to ${MAX_EMAILS} at a time.`}
        error={tried ? emailsError : null}
      />
      <TextField label="Note" optional value={note} onChange={setNote} placeholder="Kick subscribers" description="Only you see it." error={tried ? noteError : null} />
      <EndDateField id="grant-until" label="Until" value={until} onChange={setUntil} error={tried ? untilError : null} description="Access ends after this day. At most a year ahead." />
      <ActionError error={grant.error} />
      {result ? (
        <div role="status">
          <Notice tone="success" title={`Added ${result.added}, updated ${result.updated}.`} onDismiss={() => setResult(null)}>
            {result.updated ? 'Addresses that already had access now end on the new date.' : undefined}
          </Notice>
        </div>
      ) : null}
      <div className="row">
        <Button label="Give access" variant="primary" type="submit" loading={grant.pending} />
      </div>
    </form>
  )
}

function grantWho(g: AccessGrant): string {
  if (g.email) return g.email
  return `Code ${g.code ?? ''}${g.codeLabel ? ` (${g.codeLabel})` : ''}`
}

function GrantItem({ grant, onRevoke }: { grant: AccessGrant; onRevoke: (g: AccessGrant) => void }) {
  const ended = !!grant.revokedAt || Date.parse(grant.expiresAt) <= Date.now()
  return (
    <li className="access-grant">
      <div className="access-grant-who">
        <span className="access-grant-name">{grantWho(grant)}</span>
        <span className="muted access-meta">
          {grant.note ? <span>{grant.note}</span> : null}
          <span>{grant.revokedAt ? `Revoked ${formatDate(grant.revokedAt)}` : ended ? `Ended ${formatDate(grant.expiresAt)}` : `Until ${formatDate(grant.expiresAt)}`}</span>
        </span>
      </div>
      {ended ? <Badge>Ended</Badge> : <Button label="Revoke" size="sm" variant="ghost" onClick={() => onRevoke(grant)} />}
    </li>
  )
}

function People({ version }: { version: number }) {
  const toast = useToast()
  const [showEnded, setShowEnded] = useState(false)
  const q = useQuery(`access-grants:${showEnded ? 'all' : 'live'}:${version}`, (signal) => api.accessGrants(showEnded, signal))
  const [revoking, setRevoking] = useState<AccessGrant | null>(null)
  const revoke = useAction(async (g: AccessGrant) => {
    await api.revokeAccessGrant(g.id)
    toast('Access revoked')
    q.reload()
  })
  return (
    <Section title="People">
      <p className="muted" style={{ margin: 0 }}>
        Give access to email addresses. Whoever signs in with one of them can listen, now or later. We never say whether an address has an account.
      </p>
      <GrantForm onGranted={q.reload} />
      <div className="row between">
        <h3 className="section-subtitle">{showEnded ? 'All access you gave' : 'Who has access'}</h3>
        <Checkbox label="Show ended" checked={showEnded} onChange={setShowEnded} />
      </div>
      <ActionError error={revoke.error} />
      <QueryView query={q}>
        {({ items }) =>
          items.length ? (
            <ul className="list-plain access-grants" aria-label="Access you gave">
              {items.map((g) => (
                <GrantItem key={g.id} grant={g} onRevoke={setRevoking} />
              ))}
            </ul>
          ) : (
            <p className="muted" style={{ margin: 0 }}>
              {showEnded ? 'You have not given anyone access yet.' : 'No one has access from you right now.'}
            </p>
          )
        }
      </QueryView>
      <ConfirmDialog
        open={!!revoking}
        onClose={() => setRevoking(null)}
        title="Revoke access?"
        description={revoking ? `${grantWho(revoking)} can no longer play your music in full.` : ''}
        confirmLabel="Revoke"
        destructive
        loading={revoke.pending}
        onConfirm={async () => {
          if (revoking) await revoke.run(revoking)
          setRevoking(null)
        }}
      />
    </Section>
  )
}

export function ArtistAccess() {
  // Bumped when a code is revoked, so the list of people loads again without the access it gave.
  const [grantsVersion, setGrantsVersion] = useState(0)
  return (
    <Page
      title="Access"
      wide
      intro="Give supporters from places the site can’t check, like YouTube or Kick, access to your music. They hear it in full without a membership; their plays aren’t paid from memberships."
    >
      <ArtistNav />
      <Codes onRevoked={() => setGrantsVersion((v) => v + 1)} />
      <People version={grantsVersion} />
    </Page>
  )
}

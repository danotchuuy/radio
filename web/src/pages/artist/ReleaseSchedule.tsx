import { useState, type FormEvent } from 'react'
import { api } from '../../api/client'
import type { Release } from '../../api/types'
import { ActionError, Section } from '../../app/states'
import { useAction } from '../../app/useQuery'
import { defaultScheduleInput, formatSchedule, fromLocalInput, localTimeZone, MAX_AHEAD_MS, scheduleProblem, toLocalInput, zoneLabel } from '../../lib/schedule'
import { Button, ConfirmDialog, Notice, useToast } from '../../ui'

/** Out: listeners can hear it now (a live track and no time ahead). Such a release cannot be scheduled. */
export const isOut = (r: Release) => r.publishAt === null && r.tracks.some((t) => t.status === 'live')

/** The date and time field, read in the artist's time zone. */
function WhenField({ value, onChange, error, zone }: { value: string; onChange: (v: string) => void; error: string | null; zone: string }) {
  const now = Date.now()
  return (
    <div className="stack tight">
      <label htmlFor="publish-at" className="field-label">
        Date and time
      </label>
      <input
        id="publish-at"
        className="datetime-input"
        type="datetime-local"
        value={value}
        min={toLocalInput(new Date(now + 60_000).toISOString(), zone)}
        max={toLocalInput(new Date(now + MAX_AHEAD_MS).toISOString(), zone)}
        aria-describedby={error ? 'publish-at-zone publish-at-error' : 'publish-at-zone'}
        aria-invalid={error ? true : undefined}
        onChange={(e) => onChange(e.target.value)}
      />
      <span id="publish-at-zone" className="muted" style={{ fontSize: 14 }}>
        In your time zone, {zoneLabel(zone)}.
      </span>
      {error ? (
        <span id="publish-at-error" className="field-error">
          {error}
        </span>
      ) : null}
    </div>
  )
}

export function ReleaseSchedule({ release, onSaved }: { release: Release; onSaved: (r: Release) => void }) {
  const toast = useToast()
  const zone = localTimeZone()
  const scheduledAt = release.publishAt
  const [mode, setMode] = useState<'now' | 'schedule'>('now')
  const [editing, setEditing] = useState(false)
  const [value, setValue] = useState(() => (scheduledAt ? toLocalInput(scheduledAt, zone) : defaultScheduleInput(zone)))
  const [tried, setTried] = useState(false)
  const [confirming, setConfirming] = useState(false)
  const problem = scheduleProblem(value, zone)

  const save = useAction(async () => {
    const r = await api.updateRelease(release.id, { publishAt: fromLocalInput(value, zone)! })
    onSaved(r)
    setEditing(false)
    setTried(false)
    toast(`“${release.title}” is scheduled`)
  })
  const publish = useAction(async () => {
    setConfirming(false)
    const r = await api.updateRelease(release.id, { publishAt: null })
    onSaved(r)
    setMode('now')
    setEditing(false)
    toast(isOut(r) ? `“${release.title}” is out` : `“${release.title}” will go out when it has a live track`)
  })

  if (isOut(release)) {
    return (
      <Section title="Release time">
        <p style={{ margin: 0 }}>This release is out: listeners can find it and play it.</p>
        <p className="muted" style={{ margin: 0, fontSize: 14 }}>
          A release that is out can’t be scheduled, because that would take it away from people who already listen to it. To tease new music, schedule a new release before it has a live track.
        </p>
      </Section>
    )
  }

  const submit = (e: FormEvent) => {
    e.preventDefault()
    setTried(true)
    if (!problem) void save.run()
  }
  const hasLive = release.tracks.some((t) => t.status === 'live')
  const privacy = (
    <p className="muted" style={{ margin: 0, fontSize: 14 }}>
      Until then only you can see and play it. Your artist page shows it under “Coming soon”, with its artwork, title and date, but no music.
    </p>
  )
  const form = (
    <form className="stack" noValidate onSubmit={submit}>
      <WhenField value={value} onChange={setValue} error={tried ? problem : null} zone={zone} />
      <ActionError error={save.error} />
      <div className="row">
        <Button label={scheduledAt ? 'Save new time' : 'Schedule release'} variant="primary" type="submit" loading={save.pending} />
        {scheduledAt ? (
          <Button
            label="Cancel"
            onClick={() => {
              setEditing(false)
              setTried(false)
              save.clearError()
              setValue(toLocalInput(scheduledAt, zone))
            }}
          />
        ) : null}
      </div>
    </form>
  )

  if (scheduledAt) {
    return (
      <Section title="Release time">
        <div className="schedule-now" role="status">
          <strong>Goes out on {formatSchedule(scheduledAt, { timeZone: zone })}, your time.</strong>
        </div>
        {privacy}
        {!hasLive ? <Notice tone="warning" title="No live tracks yet">Upload a track before then. A release with no live tracks stays hidden, even after its time.</Notice> : null}
        {editing ? (
          form
        ) : (
          <div className="row">
            <Button
              label="Change"
              onClick={() => {
                setValue(toLocalInput(scheduledAt, zone))
                setEditing(true)
              }}
            />
            <Button label="Publish now" onClick={() => setConfirming(true)} loading={publish.pending} />
          </div>
        )}
        <ActionError error={publish.error} />
        <ConfirmDialog
          open={confirming}
          onClose={() => setConfirming(false)}
          title={`Publish “${release.title}” now?`}
          description={hasLive ? 'It goes out straight away: listeners can find it and play it. Once it is out, it can’t be scheduled again.' : 'It goes out as soon as it has a live track, instead of at the time you chose.'}
          confirmLabel="Publish now"
          onConfirm={() => void publish.run()}
        />
      </Section>
    )
  }

  return (
    <Section title="Release time">
      <fieldset className="choices">
        <legend className="sr-only">When this release goes out</legend>
        <label className="choice">
          <input type="radio" name="release-time" checked={mode === 'now'} onChange={() => setMode('now')} />
          <span>
            <strong>Out as soon as it has a live track</strong>
            <span className="muted">Listeners can find it once a track finishes processing.</span>
          </span>
        </label>
        <label className="choice">
          <input type="radio" name="release-time" checked={mode === 'schedule'} onChange={() => setMode('schedule')} />
          <span>
            <strong>Schedule</strong>
            <span className="muted">Choose when it goes out, up to a year ahead.</span>
          </span>
        </label>
      </fieldset>
      {mode === 'schedule' ? (
        <>
          {privacy}
          {form}
        </>
      ) : null}
    </Section>
  )
}

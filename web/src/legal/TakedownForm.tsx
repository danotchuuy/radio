import { useState, type FormEvent } from 'react'
import { useSearchParams } from 'react-router'
import { api } from '../api/client'
import { useSite } from '../app/site'
import { ActionError, errorMessage } from '../app/states'
import { useAction, useQuery } from '../app/useQuery'
import { Button, Checkbox, Notice, Select, TextArea, TextField } from '../ui'

/** Pulls a release id out of a pasted page address, or accepts a bare id. */
export function releaseIdFrom(input: string): string | null {
  const text = input.trim()
  const m = /\/releases\/([0-9a-z-]+)/i.exec(text) ?? /^([0-9a-f]{8}-[0-9a-f-]{27,})$/i.exec(text)
  return m?.[1] ?? null
}

/** The public copyright notice form (POST /api/takedowns). No account is needed. */
export function TakedownForm() {
  const site = useSite()
  const [params] = useSearchParams()
  const [address, setAddress] = useState(params.get('release') ?? '')
  const [releaseId, setReleaseId] = useState<string | null>(params.get('release'))
  const [trackId, setTrackId] = useState('')
  const [name, setName] = useState('')
  const [email, setEmail] = useState('')
  const [text, setText] = useState('')
  const [sworn, setSworn] = useState(false)
  const [tried, setTried] = useState(false)
  const [sent, setSent] = useState(false)

  const release = useQuery(`takedown-release:${releaseId ?? ''}`, async (signal) => (releaseId ? api.release(releaseId, signal) : null))
  const tracks = release.data?.tracks ?? []
  const chosen = tracks.find((t) => t.id === trackId)?.id ?? tracks[0]?.id ?? ''

  const send = useAction(async () => {
    await api.submitTakedown({ trackId: chosen, claimantName: name.trim(), claimantEmail: email.trim(), noticeText: text.trim(), swornStatement: true })
    setSent(true)
  })

  if (sent) {
    return (
      <div role="status">
        <Notice tone="success" title="Your notice has been received">
          We review notices promptly and write to {email.trim()} if we need anything more.
        </Notice>
      </div>
    )
  }

  const errors = {
    track: !chosen ? 'Find the release and choose the track first.' : null,
    name: !name.trim() ? 'Enter your full legal name.' : null,
    email: !/^\S+@\S+\.\S+$/.test(email.trim()) ? 'Enter an email address we can reach you at.' : null,
    text: text.trim().length < 30 ? 'Describe the work and why this use is not authorised.' : null,
    sworn: !sworn ? 'Tick this box to send the notice.' : null,
  }
  const submit = (e: FormEvent) => {
    e.preventDefault()
    setTried(true)
    if (Object.values(errors).every((x) => !x)) void send.run()
  }
  const show = <K extends keyof typeof errors>(k: K) => (tried ? errors[k] : null)

  return (
    <form className="form" onSubmit={submit} noValidate aria-label="Copyright notice">
      <div className="row" style={{ alignItems: 'flex-end' }}>
        <div style={{ flex: 1, minWidth: 200 }}>
          <TextField
            label="Address of the release page"
            value={address}
            onChange={setAddress}
            placeholder={`${site.baseUrl.replace(/\/$/, '')}/releases/…`}
            description="Open the release on this site and copy the address from your browser."
            error={address && !releaseIdFrom(address) && tried ? 'That does not look like a release page address.' : null}
          />
        </div>
        <Button label="Find tracks" onClick={() => setReleaseId(releaseIdFrom(address))} disabled={!address.trim()} />
      </div>
      {releaseId && release.loading ? <p className="muted" role="status">Looking up the release…</p> : null}
      {releaseId && release.error ? <div role="alert"><Notice tone="error" title="That release could not be found">{errorMessage(release.error)}</Notice></div> : null}
      {tracks.length ? (
        <Select label={`Track on “${release.data?.title ?? ''}”`} value={chosen} onChange={setTrackId} options={tracks.map((t) => ({ value: t.id, label: `${t.position}. ${t.title}` }))} />
      ) : releaseId && release.data ? (
        <p className="muted">That release has no tracks available.</p>
      ) : null}
      {show('track') ? <p role="alert" style={{ color: 'var(--color-text-error)', margin: 0 }}>{show('track')}</p> : null}
      <TextField label="Your full legal name" name="name" autoComplete="name" value={name} onChange={setName} required error={show('name')} />
      <TextField label="Your email address" type="email" name="email" autoComplete="email" value={email} onChange={setEmail} required error={show('email')} />
      <TextArea
        label="Your notice"
        value={text}
        onChange={setText}
        rows={8}
        required
        description="Identify the work you say is infringed, explain your right to act for it, and include a postal address and phone number."
        error={show('text')}
      />
      <Checkbox
        label="I believe in good faith that this use is not authorised by the copyright owner, its agent or the law. This notice is accurate and, under penalty of perjury, I am the owner or am authorised to act for the owner"
        checked={sworn}
        onChange={setSworn}
        required
        error={show('sworn')}
      />
      <p className="muted" style={{ margin: 0, fontSize: 14 }}>Your name and the text of your notice are passed to the artist.</p>
      <ActionError error={send.error} />
      <div className="row">
        <Button label="Send notice" variant="primary" type="submit" loading={send.pending} />
      </div>
    </form>
  )
}

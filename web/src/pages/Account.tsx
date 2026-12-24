import { useState, type FormEvent } from 'react'
import { useLocation } from 'react-router'
import { api, isApiError, oauthStartUrl } from '../api/client'
import type { Identity, LinkedProvider, OAuthProvider, Session } from '../api/types'
import { useMyAccess } from '../app/access'
import { useSession } from '../app/session'
import { useSite } from '../app/site'
import { ActionError, Page, QueryView, Section } from '../app/states'
import { useAction, useQuery } from '../app/useQuery'
import { formatDate, formatDateTime } from '../lib/format'
import { usePlayer } from '../player/PlayerContext'
import { AppleButton, Badge, Button, ConfirmDialog, DataTable, Link, Notice, TextField, useToast } from '../ui'

const METHOD_NAME: Record<LinkedProvider, string> = { email: 'Email link', google: 'Google', discord: 'Discord', apple: 'Apple', twitch: 'Twitch', patreon: 'Patreon' }

function DisplayName() {
  const { user, setMe } = useSession()
  const toast = useToast()
  const [name, setName] = useState(user?.displayName ?? '')
  const save = useAction(async () => {
    setMe(await api.updateMe({ displayName: name.trim() }))
    toast('Display name saved')
  })
  const empty = !name.trim()
  return (
    <Section title="Display name">
      <form
        className="form"
        onSubmit={(e: FormEvent) => {
          e.preventDefault()
          if (!empty) void save.run()
        }}
      >
        <TextField label="Display name" name="displayName" autoComplete="nickname" value={name} onChange={setName} description="Shown in the header. Artists do not see who listened." required />
        <ActionError error={save.error} />
        <div className="row">
          <Button label="Save" variant="primary" type="submit" loading={save.pending} disabled={empty || name.trim() === user?.displayName} />
        </div>
      </form>
    </Section>
  )
}

function ChangeEmail() {
  const { user, setMe } = useSession()
  const toast = useToast()
  const [email, setEmail] = useState('')
  const [sentTo, setSentTo] = useState<string | null>(null)
  const [invalid, setInvalid] = useState<string | null>(null)
  const change = useAction(async (address: string) => {
    // A "fresh" route: the API client runs the confirmation dialog and retries by itself.
    const result = await api.changeEmail(address)
    setEmail('')
    // A development instance changes the address at once instead of sending links.
    if (result?.me) {
      setMe(result.me)
      toast('Email address changed')
      return
    }
    setSentTo(address)
  })
  return (
    <Section title="Email address">
      <p className="muted" style={{ margin: 0 }}>
        Your account is <strong>{user?.email}</strong>. This is the address sign-in links go to.
      </p>
      {sentTo ? (
        <Notice tone="info" title="Two links sent" onDismiss={() => setSentTo(null)}>
          One went to {user?.email} and one to {sentTo}. The change takes effect when both have been opened. Until then nothing changes.
        </Notice>
      ) : null}
      <form
        className="form"
        noValidate
        onSubmit={(e: FormEvent) => {
          e.preventDefault()
          const address = email.trim()
          if (!/^\S+@\S+\.\S+$/.test(address)) return setInvalid('Enter the new email address.')
          if (address.toLowerCase() === user?.email.toLowerCase()) return setInvalid('That is already your address.')
          setInvalid(null)
          void change.run(address)
        }}
      >
        <TextField
          label="New email address"
          type="email"
          name="newEmail"
          autoComplete="email"
          value={email}
          onChange={setEmail}
          error={invalid}
          description="We send a link to both your current address and the new one, and both must be opened. You are asked to confirm by email first."
        />
        <ActionError error={change.error} />
        <div className="row">
          <Button label="Change email" type="submit" loading={change.pending} disabled={!email.trim()} />
        </div>
      </form>
    </Section>
  )
}

function SignInMethods() {
  const { user, refresh } = useSession()
  const site = useSite()
  const location = useLocation()
  const toast = useToast()
  const q = useQuery('identities', (signal) => api.identities(signal))
  const [removing, setRemoving] = useState<Identity | null>(null)
  const unlink = useAction(async (provider: LinkedProvider) => {
    await api.unlinkIdentity(provider)
    q.setData((d) => (d ? { items: d.items.filter((i) => i.provider !== provider) } : d))
    toast(`${METHOD_NAME[provider]} removed`)
    // Twitch and Patreon decide what the player may ask for, so the session is loaded again.
    if (provider === 'twitch' || provider === 'patreon') void refresh()
  })
  return (
    <Section title="Ways to sign in">
      <QueryView query={q}>
        {({ items }) => {
          const linked = new Set(items.map((i) => i.provider))
          const linkable: (OAuthProvider | 'patreon')[] = site.signInMethods.filter((m): m is OAuthProvider => m !== 'email' && !linked.has(m))
          // Patreon is linked for patron access only: it is never a way to sign in.
          if (site.patreon && !linked.has('patreon')) linkable.push('patreon')
          const signIn = items.filter((i) => i.provider !== 'patreon')
          const last = signIn.length <= 1
          return (
            <div className="stack">
              <ul className="list-plain">
                {items.map((i) => (
                  <li key={i.provider} className="row between">
                    <span>
                      <strong>{METHOD_NAME[i.provider]}</strong> <span className="muted">· linked {formatDate(i.linkedAt)}</span>
                      {i.provider === 'patreon' ? <span className="muted"> · for patron access, not for signing in</span> : null}
                    </span>
                    <Button label={`Remove ${METHOD_NAME[i.provider]}`} size="sm" disabled={last && i.provider !== 'patreon'} onClick={() => setRemoving(i)} />
                  </li>
                ))}
              </ul>
              {last ? (
                <p className="muted" style={{ margin: 0 }}>
                  {/* With Patreon listed too, "this" would be unclear: name the one way to sign in. */}
                  {signIn.length === 1 && linked.has('patreon') ? `${METHOD_NAME[signIn[0]!.provider]} is` : 'This is'} your only way to sign in, so it cannot be removed. Link another one first.
                </p>
              ) : null}
              {linked.has('twitch') && user?.twitch && !user.twitch.canCheckSubscriptions ? (
                <Notice
                  tone="info"
                  title="Let us check your Twitch subscriptions"
                  action={<Button label="Link Twitch again" size="sm" href={oauthStartUrl('twitch', { next: location.pathname, link: true })} />}
                >
                  Artists you subscribe to on Twitch can unlock their music for you. Link Twitch again and allow it to share your subscriptions.
                </Notice>
              ) : null}
              {linked.has('patreon') && user?.patreon && !user.patreon.canCheckMemberships ? (
                <Notice
                  tone="info"
                  title="Let us check your Patreon memberships"
                  action={<Button label="Link Patreon again" size="sm" href={oauthStartUrl('patreon', { next: location.pathname, link: true })} />}
                >
                  Artists you support on Patreon can unlock their music for you. Link Patreon again and allow it to share your memberships.
                </Notice>
              ) : null}
              <ActionError error={isApiError(unlink.error, 'conflict') ? new Error('That is your last way to sign in, so it cannot be removed.') : unlink.error} />
              {linkable.length ? (
                <div className="row">
                  {linkable.map((p) =>
                    p === 'apple' ? (
                      <AppleButton key={p} href={oauthStartUrl(p, { next: location.pathname, link: true })} />
                    ) : (
                      <Button key={p} label={`Link ${METHOD_NAME[p]}`} href={oauthStartUrl(p, { next: location.pathname, link: true })} />
                    ),
                  )}
                </div>
              ) : null}
              <ConfirmDialog
                open={!!removing}
                onClose={() => setRemoving(null)}
                title={removing ? `Remove ${METHOD_NAME[removing.provider]}?` : 'Remove'}
                description={
                  removing?.provider === 'patreon'
                    ? `Artists you support on Patreon will no longer unlock their music for you.${user?.artistId ? ' Patron access to your own music turns off.' : ''}`
                    : 'You will no longer be able to sign in this way. Your other ways to sign in keep working.'
                }
                confirmLabel="Remove"
                destructive
                loading={unlink.pending}
                onConfirm={async () => {
                  if (removing) await unlink.run(removing.provider)
                  setRemoving(null)
                }}
              />
            </div>
          )
        }}
      </QueryView>
    </Section>
  )
}

/** Artists who let the listener hear their music in full, by address or with a code. */
function ArtistAccess() {
  const { user } = useSession()
  const q = useMyAccess(user)
  return (
    <Section title="Access from artists" actions={<Button label="Redeem a code" size="sm" href="/redeem" />}>
      <QueryView query={q}>
        {({ items }) =>
          items.length ? (
            <ul className="list-plain" aria-label="Access from artists">
              {items.map((a) => (
                <li key={a.artist.id} className="row between">
                  <Link to={`/artists/${a.artist.slug}`}>{a.artist.name}</Link>
                  <span className="muted">Until {formatDate(a.expiresAt)}</span>
                </li>
              ))}
            </ul>
          ) : (
            <p className="muted" style={{ margin: 0 }}>
              No artist has given you access. An artist can share a code, or give access to your email address.
            </p>
          )
        }
      </QueryView>
    </Section>
  )
}

function Sessions() {
  const toast = useToast()
  const q = useQuery('sessions', (signal) => api.sessions(signal))
  const end = useAction(async (s: Session) => {
    await api.endLoginSession(s.id)
    q.setData((d) => (d ? { items: d.items.filter((x) => x.id !== s.id) } : d))
    toast('Session ended')
  })
  return (
    <Section title="Where you are signed in">
      <ActionError error={end.error} />
      <QueryView query={q}>
        {({ items }) => (
          <DataTable<Session>
            label="Active sessions"
            rows={items}
            rowKey={(s) => s.id}
            columns={[
              { key: 'device', header: 'Device', cell: (s) => <>{s.device || 'Unknown device'} {s.current ? <Badge tone="success">This device</Badge> : null}</> },
              { key: 'createdAt', header: 'Signed in', cell: (s) => formatDateTime(s.createdAt) },
              { key: 'lastUsedAt', header: 'Last used', cell: (s) => formatDateTime(s.lastUsedAt) },
              { key: 'end', header: 'Action', align: 'end', cell: (s) => (s.current ? <span className="muted">Use “Log out”</span> : <Button label="End session" size="sm" onClick={() => void end.run(s)} />) },
            ]}
          />
        )}
      </QueryView>
    </Section>
  )
}

function DeleteAccount() {
  const { user } = useSession()
  const player = usePlayer()
  const [open, setOpen] = useState(false)
  const remove = useAction(async () => {
    setOpen(false)
    // A "fresh" route: confirmed through an emailed link, handled by the API client.
    await api.deleteMe()
    player.stop()
    // A full page load: clearing the session in place would bounce this guarded page to sign-in.
    window.location.assign('/browse')
  })
  return (
    <Section title="Delete account">
      <p className="muted" style={{ margin: 0 }}>
        Deleting your account cancels your membership and removes your personal data. Payout records are kept without personal details, because
        artists have been paid from them. This cannot be undone.
        {user?.artistId ? ' Your artist page and music are withdrawn as well.' : ''}
      </p>
      <ActionError error={remove.error} />
      <div className="row">
        <Button label="Delete my account" variant="destructive" loading={remove.pending} onClick={() => setOpen(true)} />
      </div>
      <ConfirmDialog
        open={open}
        onClose={() => setOpen(false)}
        title="Delete your account?"
        description="Your membership is cancelled and your personal data is removed. We email you a link to confirm before anything is deleted."
        confirmLabel="Email me the confirmation"
        destructive
        onConfirm={() => void remove.run()}
      />
    </Section>
  )
}

export function Account() {
  return (
    <Page title="Account settings">
      <DisplayName />
      <ChangeEmail />
      <SignInMethods />
      <ArtistAccess />
      <Sessions />
      <DeleteAccount />
    </Page>
  )
}

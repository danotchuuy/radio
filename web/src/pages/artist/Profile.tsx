import { useState, type FormEvent } from 'react'
import { api, ApiError, isApiError } from '../../api/client'
import type { ArtistProfile } from '../../api/types'
import { CloseIcon, DownIcon, UpIcon } from '../../app/icons'
import { PlatformIcon } from '../../app/platformIcons'
import { useMoney } from '../../app/site'
import { ActionError, errorMessage, Page, QueryView, Section } from '../../app/states'
import { useAction, useQuery } from '../../app/useQuery'
import { ANY_PATRON, dollarsOf, parseDollars, pledgeTiers, tierAt, tierLabel } from '../../lib/patreon'
import { PLATFORM_NAMES, platformOf } from '../../lib/platforms'
import { Button, Checkbox, Dialog, Link, Notice, Progress, Select, TextArea, TextField, useToast } from '../../ui'
import { ArtistNav, contentTypeOf, IMAGE_ACCEPT, TWITCH_TIERS, tierOf, type TierValue, useUpload } from './common'
import { PictureEditor } from './PictureEditor'

function ImageUpload({ profile, onChanged }: { profile: ArtistProfile; onChanged: (imageUrl: string) => void }) {
  const up = useUpload(
    (file) => api.imageUpload({ contentType: contentTypeOf(file, 'image/jpeg'), sizeBytes: file.size }),
    async (link) => onChanged((await api.imageComplete(link.key)).imageUrl),
  )
  // The picture chosen, waiting to be cropped before it is uploaded.
  const [editing, setEditing] = useState<File | null>(null)
  const busy = up.state.phase === 'uploading' || up.state.phase === 'finishing'
  return (
    <Section title="Picture">
      <div className="row" style={{ alignItems: 'flex-start', gap: 16 }}>
        {profile.imageUrl ? <img src={profile.imageUrl} alt="Current artist picture" width={96} height={96} style={{ borderRadius: '50%', objectFit: 'cover' }} /> : <div className="art-fallback" style={{ width: 96, height: 96, borderRadius: '50%' }} aria-hidden="true" />}
        <div className="stack tight">
          <label htmlFor="artist-image">Choose a JPEG, PNG or WebP image. You can crop it and see how it will look before saving.</label>
          <input id="artist-image" className="file-input" type="file" accept={IMAGE_ACCEPT} disabled={busy} onChange={(e) => { const f = e.target.files?.[0]; if (f) setEditing(f); e.target.value = '' }} />
          {up.state.phase === 'uploading' ? <Progress label="Uploading picture" value={up.state.fraction} /> : null}
          {up.state.phase === 'done' ? <p className="muted" role="status" style={{ margin: 0 }}>Picture saved.</p> : null}
          {up.state.phase === 'error' ? <div role="alert"><Notice tone="error" title={up.state.message} /></div> : null}
        </div>
      </div>
      {editing ? (
        <Dialog open onClose={() => setEditing(null)} title="Crop your picture" width={620}>
          <PictureEditor
            file={editing}
            onCancel={() => setEditing(null)}
            onSave={(cropped) => {
              setEditing(null)
              void up.start(cropped)
            }}
          />
        </Dialog>
      ) : null}
    </Section>
  )
}

/** The most links a page may have, as the server allows. */
const MAX_LINKS = 10

/** A link being edited, with an id that stays with it when the rows are reordered. */
type LinkRow = { id: number; label: string; url: string }

let nextRowId = 1
const rowOf = (l: { label: string; url: string }): LinkRow => ({ id: nextRowId++, label: l.label, url: l.url })
const blank = (l: LinkRow) => !l.label.trim() && !l.url.trim()

/** What is wrong with a link, field by field, matching the server's rules. */
function linkProblems(l: LinkRow): { url?: string; label?: string } {
  if (blank(l)) return {}
  const url = l.url.trim()
  const label = l.label.trim()
  const out: { url?: string; label?: string } = {}
  if (!url) out.url = 'Enter the address, or remove this link.'
  else if (!/^https?:\/\//i.test(url)) out.url = 'Start the address with https:// or http://'
  else if (url.length > 500) out.url = 'Use an address of 500 characters or fewer.'
  if (label.length > 40) out.label = 'Use a label of 40 characters or fewer.'
  else if (!label && url && platformOf(url) === 'website') out.label = 'Add a label. Only links to known platforms can go without one.'
  return out
}

function TwitchChannelButton({ disabled, onAdd }: { disabled: boolean; onAdd: (url: string) => void }) {
  const add = useAction(async () => onAdd((await api.twitchChannel()).url))
  const err = add.error
  return (
    <>
      <Button label="Add my Twitch channel" size="sm" icon={<PlatformIcon platform="twitch" />} loading={add.pending} disabled={disabled} onClick={() => void add.run()} />
      {!err ? null : isApiError(err, 'conflict') ? (
        <div role="alert" style={{ flexBasis: '100%' }}>
          <Notice tone="warning" title="We can’t read your Twitch channel">
            Link Twitch again on your <Link to="/account">Account page</Link> to let us read it, then come back here.
          </Notice>
        </div>
      ) : (
        <div role="alert" style={{ flexBasis: '100%' }}>
          <Notice tone="error" title={err instanceof ApiError && err.status === 502 ? 'Twitch can’t be reached right now. Try again in a moment.' : errorMessage(err)} />
        </div>
      )}
    </>
  )
}

function LinksEditor({ profile, links, setLinks, tried }: { profile: ArtistProfile; links: LinkRow[]; setLinks: (f: (ls: LinkRow[]) => LinkRow[]) => void; tried: boolean }) {
  const [added, setAdded] = useState<string | null>(null)
  const setLink = (id: number, patch: Partial<LinkRow>) => setLinks((ls) => ls.map((l) => (l.id === id ? { ...l, ...patch } : l)))
  const move = (i: number, by: -1 | 1, control: 'up' | 'down') => {
    const id = links[i]!.id
    setLinks((ls) => {
      const next = [...ls]
      const [row] = next.splice(i, 1)
      next.splice(i + by, 0, row!)
      return next
    })
    // Keep focus on the moved row: on the same button, or the other one once it reaches an end.
    requestAnimationFrame(() => {
      const row = document.querySelector(`[data-link-row="${id}"]`)
      const btn = row?.querySelector<HTMLButtonElement>(`[data-control="${control}"]:not(:disabled)`) ?? row?.querySelector<HTMLButtonElement>('[data-control="up"]:not(:disabled), [data-control="down"]:not(:disabled)')
      btn?.focus()
    })
  }
  const hasTwitch = links.some((l) => platformOf(l.url) === 'twitch')
  const full = links.length >= MAX_LINKS
  return (
    <fieldset style={{ border: 0, padding: 0, margin: 0 }} className="stack tight">
      <legend style={{ padding: 0, fontWeight: 600 }}>Links</legend>
      <p className="muted" style={{ margin: 0 }}>
        Up to {MAX_LINKS}, shown on your page in this order. Links to Twitch, YouTube, Instagram, TikTok, Bandcamp, SoundCloud, Spotify and Bluesky get their icon and
        can go without a label.
      </p>
      {links.length ? (
        <ol className="link-rows">
          {links.map((l, i) => {
            const platform = platformOf(l.url)
            const known = platform !== 'website'
            const problems = tried ? linkProblems(l) : {}
            const n = i + 1
            return (
              <li key={l.id} className="link-row" data-link-row={l.id}>
                <div className="link-row-head">
                  <span className="link-platform" data-detected={platform}>
                    <PlatformIcon platform={platform} />
                    {PLATFORM_NAMES[platform]}
                  </span>
                  <span className="link-row-tools">
                    <button type="button" className="icon-button" data-control="up" aria-label={`Move link ${n} up`} disabled={i === 0} onClick={() => move(i, -1, 'up')}>
                      <UpIcon />
                    </button>
                    <button type="button" className="icon-button" data-control="down" aria-label={`Move link ${n} down`} disabled={i === links.length - 1} onClick={() => move(i, 1, 'down')}>
                      <DownIcon />
                    </button>
                    <button type="button" className="icon-button" data-control="remove" aria-label={`Remove link ${n}`} onClick={() => setLinks((ls) => ls.filter((x) => x.id !== l.id))}>
                      <CloseIcon />
                    </button>
                  </span>
                </div>
                <div className="link-row-fields">
                  <div style={{ flex: '2 1 240px' }}>
                    <TextField label={`Link ${n} address`} type="url" value={l.url} onChange={(v) => setLink(l.id, { url: v })} placeholder="https://" error={problems.url} />
                  </div>
                  <div style={{ flex: '1 1 160px' }}>
                    <TextField
                      label={`Link ${n} label`}
                      value={l.label}
                      onChange={(v) => setLink(l.id, { label: v })}
                      placeholder={known ? PLATFORM_NAMES[platform] : 'For example, Shop'}
                      optional={known}
                      required={!known && !!l.url.trim()}
                      error={problems.label}
                    />
                  </div>
                </div>
              </li>
            )
          })}
        </ol>
      ) : null}
      <div className="row">
        <Button label="Add a link" size="sm" disabled={full} onClick={() => { setAdded(null); setLinks((ls) => [...ls, rowOf({ label: '', url: '' })]) }} />
        {profile.twitchLinked && !hasTwitch ? (
          <TwitchChannelButton
            disabled={full}
            onAdd={(url) => {
              setLinks((ls) => [...ls.filter((x) => !blank(x)), rowOf({ label: '', url })].slice(0, MAX_LINKS))
              setAdded('Your Twitch channel is added. Save your profile to keep it.')
            }}
          />
        ) : null}
        {full ? <span className="muted">You have {MAX_LINKS} links, the most a page can have.</span> : null}
      </div>
      <p className="muted" role="status" style={{ margin: 0 }}>{added && hasTwitch ? added : null}</p>
    </fieldset>
  )
}

function ProfileForm({ profile, onSaved }: { profile: ArtistProfile; onSaved: (p: ArtistProfile) => void }) {
  const toast = useToast()
  const [name, setName] = useState(profile.name)
  const [bio, setBio] = useState(profile.bio)
  const [links, setLinks] = useState<LinkRow[]>(() => profile.links.map(rowOf))
  const [tried, setTried] = useState(false)
  // Counts saves, so the links editor starts fresh (without its "press Save" note) after each one.
  const [saves, setSaves] = useState(0)
  const save = useAction(async () => {
    const p = await api.updateArtist({ name: name.trim(), bio, links: links.filter((l) => !blank(l)).map((l) => ({ label: l.label.trim(), url: l.url.trim() })) })
    onSaved(p)
    setLinks(p.links.map(rowOf))
    setTried(false)
    setSaves((n) => n + 1)
    toast('Profile saved')
  })
  const bad = links.some((l) => Object.keys(linkProblems(l)).length > 0)
  const submit = (e: FormEvent) => {
    e.preventDefault()
    setTried(true)
    if (name.trim() && !bad) void save.run()
  }
  return (
    <Section title="Page details">
      <form className="form" onSubmit={submit} noValidate>
        <TextField label="Artist name" value={name} onChange={setName} required error={name.trim() ? null : 'Enter a name.'} />
        <TextArea label="About" value={bio} onChange={setBio} rows={6} optional description="Shown on your public page." />
        <LinksEditor key={saves} profile={profile} links={links} setLinks={setLinks} tried={tried} />
        {tried && bad ? <p role="alert" style={{ color: 'var(--color-text-error)', margin: 0 }}>Check the links marked above.</p> : null}
        <ActionError error={save.error} />
        <div className="row">
          <Button label="Save profile" variant="primary" type="submit" loading={save.pending} />
          <Link to={`/artists/${profile.slug}`}>View public page</Link>
        </div>
      </form>
    </Section>
  )
}

function TwitchAccess({ profile, onSaved }: { profile: ArtistProfile; onSaved: (p: ArtistProfile) => void }) {
  const toast = useToast()
  const [on, setOn] = useState(profile.twitchTier !== null)
  const [tier, setTier] = useState<TierValue>(String(profile.twitchTier ?? 1) as TierValue)
  const save = useAction(async () => {
    const p = await api.updateArtist({ twitchTier: on ? tierOf(tier) : null })
    onSaved(p)
    toast(p.twitchTier === null ? 'Twitch subscriber access is off' : 'Twitch subscriber access is on')
  })
  const changed = on ? profile.twitchTier !== tierOf(tier) : profile.twitchTier !== null
  return (
    <Section title="Twitch subscribers">
      <p className="muted" style={{ margin: 0 }}>
        People who subscribe to your Twitch channel can play your music in full without a membership. These plays are not paid from memberships: Twitch pays you
        for the subscription.
      </p>
      {!profile.twitchLinked ? (
        <Notice tone="info" title="Link your Twitch account first">
          Link Twitch on your <Link to="/account">Account page</Link>. The Twitch account linked there is the channel we check.
        </Notice>
      ) : (
        <form
          className="form"
          onSubmit={(e: FormEvent) => {
            e.preventDefault()
            void save.run()
          }}
        >
          <Checkbox label="Let my Twitch subscribers play my music" checked={on} onChange={setOn} />
          {on ? <Select<TierValue> label="Lowest Twitch tier" value={tier} onChange={setTier} options={TWITCH_TIERS} width={220} /> : null}
          {on ? <p className="muted" style={{ margin: 0 }}>Subscribers at this tier or higher can play. You can choose another tier for a release, or keep it for members only, on the release’s page.</p> : null}
          <ActionError error={isApiError(save.error, 'conflict') ? new Error('Link your Twitch account on the Account page first.') : save.error} />
          <div className="row">
            <Button label="Save Twitch settings" variant="primary" type="submit" loading={save.pending} disabled={!changed} />
          </div>
        </form>
      )}
    </Section>
  )
}

/** The patron rule as a Select value: any paying patron, a tier by id, or a typed minimum. */
type PatronChoice = 'any' | 'amount' | `tier:${string}`

function PatreonAccess({ profile, onSaved }: { profile: ArtistProfile; onSaved: (p: ArtistProfile) => void }) {
  const toast = useToast()
  const money = useMoney()
  const tiersQ = useQuery(`patreon-tiers:${profile.patreonLinked ? profile.id : ''}`, (signal) =>
    profile.patreonLinked ? api.patreonTiers(signal) : Promise.resolve({ items: [] }),
  )
  const tiers = pledgeTiers(tiersQ.data?.items ?? [])
  const saved = profile.patreonMinCents
  const [on, setOn] = useState(saved !== null)
  // Until the artist picks, the choice follows the saved rule: a tier at exactly that amount, else the amount itself.
  const [picked, setPicked] = useState<PatronChoice | null>(null)
  const [amount, setAmount] = useState(saved !== null && saved > ANY_PATRON ? dollarsOf(saved) : '')
  const [tried, setTried] = useState(false)
  const savedTier = saved !== null && saved > ANY_PATRON ? tierAt(tiers, saved) : undefined
  const choice: PatronChoice = picked ?? (saved === null || saved <= ANY_PATRON ? 'any' : savedTier ? `tier:${savedTier.id}` : 'amount')
  const chosenTier = choice.startsWith('tier:') ? tiers.find((t) => `tier:${t.id}` === choice) : undefined
  const typed = parseDollars(amount)
  const target = !on ? null : choice === 'any' ? ANY_PATRON : chosenTier ? chosenTier.amountCents : typed
  const invalid = on && target === null
  const changed = invalid || target !== saved
  const save = useAction(async () => {
    const p = await api.updateArtist({ patreonMinCents: target })
    onSaved(p)
    toast(p.patreonMinCents === null ? 'Patron access is off' : 'Patron access is on')
  })
  const options: { value: PatronChoice; label: string }[] = [
    { value: 'any', label: 'Any paying patron' },
    ...tiers.map((t) => ({ value: `tier:${t.id}` as PatronChoice, label: tierLabel(t, money) })),
    { value: 'amount', label: 'A minimum pledge' },
  ]
  const retry = <Button label="Try again" size="sm" loading={tiersQ.loading} onClick={tiersQ.reload} />
  const tiersProblem = !tiersQ.error ? null : isApiError(tiersQ.error, 'conflict') ? (
    <Notice tone="warning" title="No Patreon creator page found" action={retry}>
      The Patreon account linked to your account has no creator page we can read, so there are no tiers to choose from. Patron access needs a creator page: check
      that you linked the Patreon account that owns yours.
    </Notice>
  ) : (
    <Notice tone="warning" title={tiersQ.error instanceof ApiError && tiersQ.error.status === 502 ? 'Patreon cannot be reached right now' : 'Your Patreon tiers could not be loaded'} action={retry}>
      You can still let in any paying patron, or type a minimum pledge.
    </Notice>
  )
  return (
    <Section title="Patreon supporters">
      <p className="muted" style={{ margin: 0 }}>
        People who support you on Patreon can play your music in full without a membership. These plays are not paid from memberships: Patreon pays you for the
        pledge.
      </p>
      {!profile.patreonLinked ? (
        <Notice tone="info" title="Link your Patreon account first">
          Link Patreon on your <Link to="/account">Account page</Link>. The creator page of the Patreon account linked there is the one we check.
        </Notice>
      ) : (
        <form
          className="form"
          noValidate
          onSubmit={(e: FormEvent) => {
            e.preventDefault()
            setTried(true)
            if (!invalid) void save.run()
          }}
        >
          <Checkbox label="Let my patrons play my music" checked={on} onChange={setOn} />
          {on ? (
            <>
              {tiersProblem}
              <Select<PatronChoice> label="Which patrons" value={choice} onChange={setPicked} options={options} width={320} />
              {choice === 'amount' ? (
                <TextField
                  label="Minimum pledge in dollars"
                  name="patreonMin"
                  value={amount}
                  onChange={setAmount}
                  placeholder="5.00"
                  error={tried && invalid ? 'Enter an amount such as 5 or 4.50.' : null}
                  description="Patrons who pay at least this much a month can play."
                />
              ) : null}
              <p className="muted" style={{ margin: 0 }}>
                A tier is saved as its amount, so the rule keeps working if you rename or delete the tier on Patreon. You can choose another amount for a release, or
                keep it for members only, on the release’s page.
              </p>
            </>
          ) : null}
          <ActionError
            error={isApiError(save.error, 'conflict') ? new Error('Patron access needs a linked Patreon account with a creator page. Check the account linked on your Account page.') : save.error}
          />
          <div className="row">
            <Button label="Save Patreon settings" variant="primary" type="submit" loading={save.pending} disabled={!changed} />
          </div>
        </form>
      )}
    </Section>
  )
}

export function ArtistProfilePage() {
  const q = useQuery('artist-profile', (signal) => api.artistProfile(signal))
  return (
    <Page title="Artist profile">
      <ArtistNav />
      <QueryView query={q}>
        {(profile) => (
          <>
            {profile.payoutsPaused ? <Notice tone="warning" title="Your payouts are paused">Write to support to find out why and what to do next.</Notice> : null}
            <ProfileForm key={profile.id} profile={profile} onSaved={(p) => q.setData(p)} />
            <ImageUpload profile={profile} onChanged={(imageUrl) => q.setData({ ...profile, imageUrl })} />
            <TwitchAccess key={`twitch:${profile.id}`} profile={profile} onSaved={(p) => q.setData(p)} />
            <PatreonAccess key={`patreon:${profile.id}`} profile={profile} onSaved={(p) => q.setData(p)} />
          </>
        )}
      </QueryView>
    </Page>
  )
}

import { useState, type FormEvent } from 'react'
import { api, isApiError } from '../../api/client'
import type { ArtistLink, ArtistProfile } from '../../api/types'
import { ActionError, Page, QueryView, Section } from '../../app/states'
import { useAction, useQuery } from '../../app/useQuery'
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

function ProfileForm({ profile, onSaved }: { profile: ArtistProfile; onSaved: (p: ArtistProfile) => void }) {
  const toast = useToast()
  const [name, setName] = useState(profile.name)
  const [bio, setBio] = useState(profile.bio)
  const [links, setLinks] = useState<ArtistLink[]>(profile.links)
  const [linkError, setLinkError] = useState<string | null>(null)
  const save = useAction(async () => {
    onSaved(await api.updateArtist({ name: name.trim(), bio, links: links.filter((l) => l.label.trim() && l.url.trim()) }))
    toast('Profile saved')
  })
  const setLink = (i: number, patch: Partial<ArtistLink>) => setLinks((ls) => ls.map((l, j) => (j === i ? { ...l, ...patch } : l)))
  const submit = (e: FormEvent) => {
    e.preventDefault()
    const bad = links.find((l) => l.url.trim() && !/^https?:\/\//i.test(l.url.trim()))
    if (bad) return setLinkError('Links must start with https:// or http://')
    setLinkError(null)
    if (name.trim()) void save.run()
  }
  return (
    <Section title="Page details">
      <form className="form" onSubmit={submit} noValidate>
        <TextField label="Artist name" value={name} onChange={setName} required error={name.trim() ? null : 'Enter a name.'} />
        <TextArea label="About" value={bio} onChange={setBio} rows={6} optional description="Shown on your public page." />
        <fieldset style={{ border: 0, padding: 0, margin: 0 }} className="stack tight">
          <legend style={{ padding: 0, fontWeight: 600 }}>Links</legend>
          {links.map((l, i) => (
            <div key={i} className="row" style={{ alignItems: 'flex-end' }}>
              <div style={{ flex: '1 1 140px' }}>
                <TextField label={`Link ${i + 1} label`} value={l.label} onChange={(v) => setLink(i, { label: v })} placeholder="Website" />
              </div>
              <div style={{ flex: '2 1 220px' }}>
                <TextField label={`Link ${i + 1} address`} type="url" value={l.url} onChange={(v) => setLink(i, { url: v })} placeholder="https://" />
              </div>
              <Button label={`Remove link ${i + 1}`} size="sm" variant="ghost" onClick={() => setLinks((ls) => ls.filter((_, j) => j !== i))} />
            </div>
          ))}
          {linkError ? <p role="alert" style={{ color: 'var(--color-text-error)', margin: 0 }}>{linkError}</p> : null}
          <div className="row">
            <Button label="Add a link" size="sm" disabled={links.length >= 8} onClick={() => setLinks((ls) => [...ls, { label: '', url: '' }])} />
          </div>
        </fieldset>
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
          </>
        )}
      </QueryView>
    </Page>
  )
}

import { useState, type FormEvent } from 'react'
import { Navigate } from 'react-router'
import { api, isApiError } from '../../api/client'
import { useSession } from '../../app/session'
import { useSite } from '../../app/site'
import { ActionError, Page } from '../../app/states'
import { useAction } from '../../app/useQuery'
import { slugify } from '../../lib/format'
import { Button, Checkbox, Link, TextField } from '../../ui'

export function BecomeArtist() {
  const site = useSite()
  const { user, refresh } = useSession()
  const [name, setName] = useState('')
  const [slug, setSlug] = useState('')
  const [slugEdited, setSlugEdited] = useState(false)
  const [accept, setAccept] = useState(false)
  const [created, setCreated] = useState(false)
  const [errors, setErrors] = useState<{ name?: string; slug?: string; accept?: string }>({})
  const create = useAction(async () => {
    await api.createArtist({ name: name.trim(), slug, acceptTerms: true })
    // The refreshed session makes this page redirect (below), so say where to before it does.
    setCreated(true)
    await refresh()
  })

  // Someone who is already an artist goes to the dashboard; a brand-new one starts with their music.
  if (user?.artistId) return <Navigate to={created ? '/artist/releases' : '/artist'} replace />

  const submit = (e: FormEvent) => {
    e.preventDefault()
    const next: typeof errors = {}
    if (!name.trim()) next.name = 'Enter your artist or band name.'
    if (!/^[a-z0-9]+(-[a-z0-9]+)*$/.test(slug)) next.slug = 'Use lower-case letters, numbers and hyphens.'
    if (!accept) next.accept = 'You need to accept the upload terms to publish music.'
    setErrors(next)
    if (!Object.keys(next).length) void create.run()
  }
  const taken = isApiError(create.error, 'conflict')

  return (
    <Page title="Upload your music" intro={`Create an artist page on ${site.name}. Members’ subscriptions go to the artists they listen to, and you are paid monthly.`}>
      <form className="form" onSubmit={submit} noValidate>
        <TextField
          label="Artist name"
          value={name}
          onChange={(v) => {
            setName(v)
            if (!slugEdited) setSlug(slugify(v))
          }}
          error={errors.name}
          required
          autoFocus
        />
        <TextField
          label="Page address"
          value={slug}
          onChange={(v) => {
            setSlugEdited(true)
            setSlug(v.toLowerCase())
          }}
          description={`Your page will be at ${site.baseUrl.replace(/\/$/, '')}/artists/${slug || 'your-name'}`}
          error={errors.slug ?? (taken ? 'That address is taken. Try another.' : null)}
          required
        />
        <Checkbox
          label="I own or control the recordings and songs I upload, and I accept the upload terms"
          checked={accept}
          onChange={setAccept}
          error={errors.accept}
          required
        />
        <p className="muted" style={{ margin: 0 }}>
          Read the <Link to="/legal/upload-terms">upload terms</Link> and the <Link to="/legal/content">content rules</Link> first. You can upload
          straight away; payouts start once you have connected a payout account.
        </p>
        {taken ? null : <ActionError error={create.error} />}
        <div className="row">
          <Button label="Create artist page" variant="primary" type="submit" loading={create.pending} />
        </div>
      </form>
    </Page>
  )
}

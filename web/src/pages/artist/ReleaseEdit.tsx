import { useState, type FormEvent } from 'react'
import { useNavigate, useParams } from 'react-router'
import { api } from '../../api/client'
import type { PatreonTier, Release, ReleaseKind, TwitchTier } from '../../api/types'
import { useMoney } from '../../app/site'
import { ActionError, ErrorView, Loading, Page, Section } from '../../app/states'
import { useAction, useQuery } from '../../app/useQuery'
import { cleanUPC, isBlank, upcProblem } from '../../lib/identifiers'
import { ANY_PATRON, describePatreonMin, pledgeTiers, tierAt, tierLabel } from '../../lib/patreon'
import { formatScheduleShort } from '../../lib/schedule'
import { Button, ConfirmDialog, Dialog, EmptyState, Link, Notice, Progress, Select, TextField, useToast } from '../../ui'
import { ArtistNav, contentTypeOf, IMAGE_ACCEPT, useUpload } from './common'
import { GenrePicker } from './GenrePicker'
import { PictureEditor, type PreviewSpec } from './PictureEditor'
import { ReleaseFields, validDate } from './Releases'
import { ReleaseSchedule } from './ReleaseSchedule'
import { StorageMeter, UploadLimitsProvider } from './limits'
import { TrackManager } from './Tracks'

/** The release's Twitch subscriber access as a Select value: the artist's default, a tier, or members only. */
type ReleaseTier = 'default' | '0' | '1' | '2' | '3'
const releaseTierOf = (r: Release): ReleaseTier => (r.twitchTier === null || r.twitchTier === undefined ? 'default' : (String(r.twitchTier) as ReleaseTier))
const tierChoices = (artistTier: TwitchTier): { value: ReleaseTier; label: string }[] => [
  { value: 'default', label: `Artist default (Tier ${artistTier})` },
  { value: '1', label: 'Tier 1' },
  { value: '2', label: 'Tier 2' },
  { value: '3', label: 'Tier 3' },
  { value: '0', label: 'Members only' },
]

/** The release's patron access as a Select value: the artist's rule, members only (`0`), or an amount in cents. */
type ReleasePatron = 'default' | `${number}`
const releasePatronOf = (r: Release): ReleasePatron => (r.patreonMinCents === null || r.patreonMinCents === undefined ? 'default' : `${r.patreonMinCents}`)
function patronChoices(artistMin: number, tiers: PatreonTier[], current: ReleasePatron, money: (cents: number) => string): { value: ReleasePatron; label: string }[] {
  const choices: { value: ReleasePatron; label: string }[] = [
    { value: 'default', label: `Artist default (${describePatreonMin(artistMin, tiers, money)})` },
    { value: `${ANY_PATRON}`, label: 'Any paying patron' },
    ...pledgeTiers(tiers)
      .filter((t) => t.amountCents > ANY_PATRON)
      .map((t) => ({ value: `${t.amountCents}` as ReleasePatron, label: tierLabel(t, money) })),
  ]
  // An amount that matches no tier (renamed, deleted, or tiers not loaded) stays on offer as it is.
  const cents = Number(current)
  if (current !== 'default' && cents > ANY_PATRON && !tierAt(tiers, cents)) choices.push({ value: current, label: describePatreonMin(cents, tiers, money) })
  choices.push({ value: '0', label: 'Members only' })
  return choices
}

/**
 * `artistTier`: the artist's default Twitch tier; null when subscriber access is off, which hides the choice.
 * `patreon`: the artist's patron rule and Patreon tiers; `minCents` null when patron access is off, which hides the choice.
 */
function Details({
  release,
  artistTier,
  patreon,
  onSaved,
}: {
  release: Release
  artistTier: TwitchTier | null
  patreon: { minCents: number | null; tiers: PatreonTier[] }
  onSaved: (r: Release) => void
}) {
  const toast = useToast()
  const money = useMoney()
  const [title, setTitle] = useState(release.title)
  const [kind, setKind] = useState<ReleaseKind>(release.kind)
  const [date, setDate] = useState(release.releaseDate?.slice(0, 10) ?? '')
  const [tier, setTier] = useState<ReleaseTier>(releaseTierOf(release))
  const [patron, setPatron] = useState<ReleasePatron>(releasePatronOf(release))
  const [genres, setGenres] = useState<string[]>(release.genres ?? [])
  const [upc, setUpc] = useState(release.upc ?? '')
  const [tried, setTried] = useState(false)
  // Checked here the way the server does, check digit included.
  const upcCheck = isBlank(upc) ? null : cleanUPC(upc)
  const upcError = tried && upcCheck && !upcCheck.ok ? upcProblem(upcCheck.problem) : null
  const save = useAction(async () => {
    const twitchTier = artistTier === null ? undefined : tier === 'default' ? null : (Number(tier) as Release['twitchTier'])
    const patreonMinCents = patreon.minCents === null ? undefined : patron === 'default' ? null : Number(patron)
    const newUpc = upcCheck?.ok ? upcCheck.value : null
    const saved = await api.updateRelease(release.id, { title: title.trim(), kind, releaseDate: date || undefined, twitchTier, patreonMinCents, genres, ...(newUpc === (release.upc ?? null) ? {} : { upc: newUpc }) })
    setUpc(saved.upc ?? '')
    onSaved(saved)
    toast('Release saved')
  })
  return (
    <Section title="Details">
      <form
        className="form"
        noValidate
        onSubmit={(e: FormEvent) => {
          e.preventDefault()
          setTried(true)
          if (title.trim() && validDate(date) && !(upcCheck && !upcCheck.ok)) void save.run()
        }}
      >
        <ReleaseFields title={title} setTitle={setTitle} kind={kind} setKind={setKind} date={date} setDate={setDate} titleError={tried && !title.trim() ? 'Enter a title.' : null} dateError={tried && !validDate(date) ? 'Use the form YYYY-MM-DD.' : null} />
        <GenrePicker value={genres} onChange={setGenres} />
        <TextField label="UPC / EAN" value={upc} onChange={setUpc} optional placeholder="12 or 13 digits" description="The number under the release’s barcode, from your distributor." error={upcError} />
        {artistTier !== null ? (
          <div className="stack tight">
            <Select<ReleaseTier> label="Twitch subscribers" value={tier} onChange={setTier} options={tierChoices(artistTier)} width={260} />
            <p className="muted" style={{ margin: 0, fontSize: 14 }}>Which of your Twitch subscribers can play this release in full without a membership.</p>
          </div>
        ) : null}
        {patreon.minCents !== null ? (
          <div className="stack tight">
            <Select<ReleasePatron> label="Patreon supporters" value={patron} onChange={setPatron} options={patronChoices(patreon.minCents, patreon.tiers, patron, money)} width={320} />
            <p className="muted" style={{ margin: 0, fontSize: 14 }}>Which of your patrons can play this release in full without a membership.</p>
          </div>
        ) : null}
        <ActionError error={save.error} />
        <div className="row">
          <Button label="Save details" variant="primary" type="submit" loading={save.pending} />
        </div>
      </form>
    </Section>
  )
}

/** Release artwork is square everywhere: on the release page, in lists and in the player. */
const ARTWORK_PREVIEWS: PreviewSpec[] = [
  { size: 160, round: false, label: 'Release page' },
  { size: 80, round: false, label: 'Lists' },
  { size: 40, round: false, label: 'Player' },
]

function Artwork({ release, onChanged }: { release: Release; onChanged: (artworkUrl: string) => void }) {
  const up = useUpload(
    (file) => api.artworkUpload(release.id, { contentType: contentTypeOf(file, 'image/jpeg'), sizeBytes: file.size }),
    async (link) => onChanged((await api.artworkComplete(release.id, link.key)).artworkUrl),
  )
  const busy = up.state.phase === 'uploading' || up.state.phase === 'finishing'
  // The image chosen, waiting to be cropped before it is uploaded.
  const [editing, setEditing] = useState<File | null>(null)
  return (
    <Section title="Artwork">
      <div className="row" style={{ alignItems: 'flex-start', gap: 16 }}>
        {release.artworkUrl ? <img src={release.artworkUrl} alt="Current artwork" width={120} height={120} style={{ borderRadius: 8, objectFit: 'cover' }} /> : <div className="art-fallback" style={{ width: 120, height: 120, borderRadius: 8 }} aria-hidden="true" />}
        <div className="stack tight">
          <label htmlFor="artwork-file">Choose a JPEG, PNG or WebP image, at least 1400 pixels on its shorter side. You can crop it to a square and see how it will look before saving.</label>
          <input id="artwork-file" className="file-input" type="file" accept={IMAGE_ACCEPT} disabled={busy} onChange={(e) => { const f = e.target.files?.[0]; if (f) setEditing(f); e.target.value = '' }} />
          {up.state.phase === 'uploading' ? <Progress label="Uploading artwork" value={up.state.fraction} /> : null}
          {up.state.phase === 'done' ? <p className="muted" role="status" style={{ margin: 0 }}>Artwork saved.</p> : null}
          {up.state.phase === 'error' ? <div role="alert"><Notice tone="error" title={up.state.message} /></div> : null}
        </div>
      </div>
      {editing ? (
        <Dialog open onClose={() => setEditing(null)} title="Crop your artwork" width={640}>
          <PictureEditor
            file={editing}
            previews={ARTWORK_PREVIEWS}
            outputMax={3000}
            softBelow={1400}
            baseName="artwork"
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

function Danger({ release }: { release: Release }) {
  const navigate = useNavigate()
  const toast = useToast()
  const [open, setOpen] = useState(false)
  const remove = useAction(async () => {
    setOpen(false)
    // A "fresh" route: the API client asks for an emailed confirmation and retries.
    await api.deleteRelease(release.id)
    toast('Release withdrawn')
    navigate('/artist/releases')
  })
  const live = release.tracks.filter((t) => t.status === 'live').length
  return (
    <Section title="Delete release">
      <p className="muted" style={{ margin: 0 }}>
        Deleting withdraws the release{release.tracks.length ? ' and its tracks' : ''} from the site permanently. There is no undo.
      </p>
      <ActionError error={remove.error} />
      <div className="row">
        <Button label="Delete this release" variant="destructive" loading={remove.pending} onClick={() => setOpen(true)} />
      </div>
      <ConfirmDialog
        open={open}
        onClose={() => setOpen(false)}
        title={`Delete “${release.title}”?`}
        description={`This withdraws the release${live ? ` and its ${live} live ${live === 1 ? 'track' : 'tracks'}` : ''} from the site permanently. It cannot be brought back: you would have to upload everything again. Earnings already recorded are kept. We email you a link to confirm.`}
        confirmLabel="Delete release"
        destructive
        onConfirm={() => void remove.run()}
      />
    </Section>
  )
}

export function ReleaseEdit() {
  const { id = '' } = useParams()
  // There is no owner route for a single release, so it is found in the owner's list
  // (the public route would hide tracks that are not live).
  const q = useQuery('my-releases', (signal) => api.myReleases({ limit: 100 }, signal))
  // For the artist's default Twitch tier. Until it loads, or if it fails, the Twitch choice stays hidden.
  const profile = useQuery('artist-profile', (signal) => api.artistProfile(signal))
  // For naming tiers in the patron choice. If they cannot be loaded, the choice offers the default, any paying patron and members only.
  const patreonOn = profile.data?.patreonMinCents !== null && profile.data?.patreonMinCents !== undefined
  const tiers = useQuery(`patreon-tiers:${patreonOn ? profile.data!.id : ''}`, (signal) => (patreonOn ? api.patreonTiers(signal) : Promise.resolve({ items: [] })))
  if (q.data === undefined) return q.error ? <ErrorView error={q.error} retry={q.reload} /> : <Loading />
  const release = q.data.items.find((r) => r.id === id)
  if (!release) {
    return <EmptyState title="Release not found" description="It may have been deleted, or it belongs to another artist." actions={<Button label="Your music" href="/artist/releases" />} />
  }
  const replace = (next: Release) => q.setData((d) => (d ? { ...d, items: d.items.map((r) => (r.id === next.id ? next : r)) } : d))
  return (
    <UploadLimitsProvider>
      <Page title={release.title} intro={release.publishAt ? <span className="muted">Public from {formatScheduleShort(release.publishAt)}</span> : <Link to={`/releases/${release.id}`}>View public page</Link>}>
        <ArtistNav />
        <Section title="Tracks">
          <StorageMeter compact />
          <TrackManager
            tracks={release.tracks}
            releaseId={release.id}
            artwork={{ has: !!release.artworkUrl, onChanged: (artworkUrl) => q.setData((d) => (d ? { ...d, items: d.items.map((r) => (r.id === release.id ? { ...r, artworkUrl } : r)) } : d)) }}
            onTracks={(update) => q.setData((d) => (d ? { ...d, items: d.items.map((r) => (r.id === release.id ? { ...r, tracks: update(r.tracks) } : r)) } : d))}
          />
        </Section>
        <ReleaseSchedule key={`${release.id}:${release.publishAt ?? ''}`} release={release} onSaved={(r) => replace({ ...r, tracks: r.tracks ?? release.tracks })} />
        <Details
          key={release.id}
          release={release}
          artistTier={profile.data?.twitchTier ?? null}
          patreon={{ minCents: profile.data?.patreonMinCents ?? null, tiers: tiers.data?.items ?? [] }}
          onSaved={(r) => replace({ ...r, tracks: r.tracks ?? release.tracks })}
        />
        <Artwork release={release} onChanged={(artworkUrl) => replace({ ...release, artworkUrl })} />
        <Danger release={release} />
      </Page>
    </UploadLimitsProvider>
  )
}

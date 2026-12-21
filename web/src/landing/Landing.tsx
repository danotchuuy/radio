import { useEffect, useState, type CSSProperties, type PointerEvent, type ReactNode } from 'react'
import { api } from '../api/client'
import type { Site } from '../api/types'
import { applyBranding, normalizeSite } from '../app/site'
import { formatMoney } from '../lib/format'
import { breakdown, DEFAULT_RATES, splitByListening } from '../lib/split'

// The landing page is its own document and bundle. Links into the application are ordinary
// page loads. Like the application, it takes the site's name and branding from GET /api/site.

const FALLBACK_FEE_CENTS = 500
const EXAMPLE_HOURS = 8
const EXAMPLE_MEMBERS = 100

function track(e: PointerEvent<HTMLElement>) {
  const r = e.currentTarget.getBoundingClientRect()
  e.currentTarget.style.setProperty('--mx', `${e.clientX - r.left}px`)
  e.currentTarget.style.setProperty('--my', `${e.clientY - r.top}px`)
}

function GlowCard({ children, className = '' }: { children: ReactNode; className?: string }) {
  return (
    <div onPointerMove={track} className={`glow-card rounded-2xl border border-white/10 bg-white/[0.03] p-6 backdrop-blur-sm ${className}`}>
      {children}
    </div>
  )
}

function Equalizer() {
  return (
    <span className="inline-flex h-4 items-end gap-[3px]" aria-hidden="true">
      {[0, 1, 2, 3].map((i) => (
        <span key={i} className="w-[3px] origin-bottom animate-eq rounded-full bg-accent" style={{ height: '100%', animationDelay: `${i * 160}ms` }} />
      ))}
    </span>
  )
}

/** One member's subscription flowing only to the artists they played. */
function FlowDiagram({ shares, labels, money }: { shares: number[]; labels: string[]; money: (c: number) => string }) {
  const total = shares.reduce((a, b) => a + b, 0) || 1
  const ys = [40, 120]
  return (
    <svg viewBox="0 0 420 160" className="w-full" role="img" aria-label={`A member’s subscription flows to the artists they played: ${labels.map((l, i) => `${l} ${money(shares[i] ?? 0)}`).join(', ')}.`}>
      <rect x="6" y="56" width="104" height="48" rx="12" className="fill-white/5 stroke-white/20" />
      <text x="58" y="85" textAnchor="middle" className="fill-white text-[13px] font-medium">Your subscription</text>
      {shares.map((s, i) => (
        <g key={i}>
          <path d={`M110 80 C 190 80, 200 ${ys[i]}, 290 ${ys[i]}`} fill="none" className="stroke-white/10" strokeWidth={2 + (s / total) * 12} strokeLinecap="round" />
          <path d={`M110 80 C 190 80, 200 ${ys[i]}, 290 ${ys[i]}`} fill="none" stroke="var(--brand-accent, #3b6fd4)" strokeWidth={2} strokeDasharray="6 18" strokeLinecap="round" className="animate-beam" />
          <rect x="290" y={(ys[i] ?? 0) - 22} width="124" height="44" rx="12" className="fill-white/5 stroke-white/20" />
          <text x="352" y={(ys[i] ?? 0) - 3} textAnchor="middle" className="fill-white/70 text-[11px]">{labels[i]}</text>
          <text x="352" y={(ys[i] ?? 0) + 13} textAnchor="middle" className="fill-white text-[13px] font-semibold">{money(s)}</text>
        </g>
      ))}
    </svg>
  )
}

function Example({ site }: { site: Site }) {
  const fee = site.membershipPriceCents ?? FALLBACK_FEE_CENTS
  const money = (c: number) => formatMoney(c, site.currency)
  const b = breakdown(fee)
  const [hoursA, setHoursA] = useState(6)
  const hoursB = EXAMPLE_HOURS - hoursA
  const [a = 0, bShare = 0] = splitByListening(b.distributedCents, [hoursA * 3600, hoursB * 3600])
  const rows: [string, string][] = [
    ['Subscription', money(b.feeCents)],
    [`Card processing (about ${DEFAULT_RATES.processingPercent}% + ${money(DEFAULT_RATES.processingFixedCents)})`, `−${money(b.processingCents)}`],
    [`Site share (${DEFAULT_RATES.siteSharePercent}% of ${money(b.afterProcessingCents)})`, `−${money(b.siteShareCents)}`],
  ]
  const hrs = (h: number) => `${h} ${h === 1 ? 'hour' : 'hours'}`
  return (
    <div className="grid gap-6 lg:grid-cols-2">
      <GlowCard>
        <h3 className="text-lg font-semibold text-white">Where a {money(fee)} membership goes</h3>
        <table className="mt-4 w-full text-left text-sm">
          <caption className="sr-only">Worked example for one month’s subscription</caption>
          <tbody>
            {rows.map(([k, v]) => (
              <tr key={k} className="border-b border-white/10">
                <th scope="row" className="py-3 pr-4 font-normal text-white/70">{k}</th>
                <td className="py-3 text-right tabular-nums text-white">{v}</td>
              </tr>
            ))}
            <tr>
              <th scope="row" className="py-3 pr-4 font-semibold text-white">Distributed to artists</th>
              <td className="py-3 text-right text-xl font-semibold tabular-nums text-white">{money(b.distributedCents)}</td>
            </tr>
          </tbody>
        </table>
        <p className="mt-4 text-sm text-white/60">
          With {EXAMPLE_MEMBERS} members that is about {money(b.distributedCents * EXAMPLE_MEMBERS)} a month to artists and about{' '}
          {money(b.siteShareCents * EXAMPLE_MEMBERS)} to run the site. Processing costs are an estimate; the real figures are on every member’s
          monthly report.
        </p>
      </GlowCard>
      <GlowCard>
        <h3 className="text-lg font-semibold text-white">Try it: split {hrs(EXAMPLE_HOURS)} of listening</h3>
        <label htmlFor="split" className="mt-4 block text-sm text-white/70">
          Hours with artist A (the rest goes to artist B)
        </label>
        <input
          id="split"
          type="range"
          min={0}
          max={EXAMPLE_HOURS}
          step={1}
          value={hoursA}
          onChange={(e) => setHoursA(Number(e.target.value))}
          aria-valuetext={`${hrs(hoursA)} with artist A, ${hrs(hoursB)} with artist B`}
          className="landing-range mt-2 w-full"
          style={{ '--fill': `${(hoursA / EXAMPLE_HOURS) * 100}%` } as CSSProperties}
        />
        <div className="mt-4">
          <FlowDiagram shares={[a, bShare]} labels={[`Artist A · ${hrs(hoursA)}`, `Artist B · ${hrs(hoursB)}`]} money={money} />
        </div>
        <p className="mt-2 text-sm text-white/60" aria-live="polite">
          Artist A receives {money(a)} and artist B receives {money(bShare)}. Shares follow listening time, not play counts, so long tracks are not
          penalised.
        </p>
      </GlowCard>
    </div>
  )
}

const STEPS: { title: string; body: string }[] = [
  { title: 'Join', body: 'One monthly membership. Stream everything on the site, in your browser.' },
  { title: 'Listen', body: 'Play what you like. We count the time you spend with each artist.' },
  { title: 'Your subscription follows you', body: 'At the end of the month your subscription is divided among the artists you played, and nobody else.' },
]

function Page({ site }: { site: Site }) {
  const price = site.membershipPriceCents
  const year = new Date().getFullYear()
  const cta = 'inline-flex items-center justify-center rounded-full px-6 py-3 text-sm font-semibold transition focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-white'
  return (
    <div className="relative min-h-screen overflow-hidden bg-[#07080c] font-sans text-white antialiased">
      {/* Background: a slow aurora in the accent colour and a spotlight that sweeps in once. */}
      <div aria-hidden="true" className="pointer-events-none absolute inset-x-0 top-0 h-[900px] overflow-hidden">
        <div className="absolute -inset-[20%] animate-aurora opacity-50 blur-3xl" style={{ background: 'radial-gradient(40% 40% at 30% 30%, var(--brand-accent, #3b6fd4), transparent 70%), radial-gradient(35% 35% at 75% 20%, color-mix(in srgb, var(--brand-accent, #3b6fd4) 60%, #a855f7), transparent 70%)' }} />
        <div className="spotlight absolute left-1/2 top-0 h-[120%] w-[80%] animate-spotlight opacity-0" style={{ background: 'radial-gradient(ellipse at top, rgb(255 255 255 / 0.14), transparent 60%)' }} />
        <div className="absolute inset-0 bg-[linear-gradient(to_right,rgb(255_255_255/0.04)_1px,transparent_1px),linear-gradient(to_bottom,rgb(255_255_255/0.04)_1px,transparent_1px)] bg-[size:56px_56px] [mask-image:radial-gradient(ellipse_at_top,black,transparent_70%)]" />
      </div>

      <header className="relative z-10 mx-auto flex max-w-6xl items-center justify-between px-6 py-5">
        <a href="/welcome" className="flex items-center gap-3 text-lg font-bold tracking-tight">
          {site.logoUrl ? <img src={site.logoUrl} alt="" className="h-7 w-auto" onError={(e) => (e.currentTarget.hidden = true)} /> : null}
          <span>{site.name}</span>
        </a>
        <nav aria-label="Main" className="flex items-center gap-2 text-sm">
          <a href="/browse" className="rounded-full px-4 py-2 text-white/80 transition hover:bg-white/10 hover:text-white">Browse</a>
          <a href="/login" className="rounded-full px-4 py-2 text-white/80 transition hover:bg-white/10 hover:text-white">Log in</a>
        </nav>
      </header>

      <main className="relative z-10">
        <section className="mx-auto max-w-4xl px-6 pb-20 pt-16 text-center sm:pt-24">
          <p className="inline-flex animate-rise items-center gap-3 rounded-full border border-white/15 bg-white/5 px-4 py-1.5 text-sm text-white/80">
            <Equalizer /> Music from the artists who made it
          </p>
          <h1 className="mt-6 animate-rise bg-gradient-to-b from-white to-white/60 bg-clip-text text-4xl font-bold leading-tight tracking-tight text-transparent [animation-delay:80ms] sm:text-6xl">
            {site.tagline || 'Your membership pays the artists you play'}
          </h1>
          <p className="mx-auto mt-6 max-w-2xl animate-rise text-lg text-white/70 [animation-delay:160ms]">
            {site.name} is a membership music site. Each member’s subscription is divided among the artists that member listened to. Your money never
            goes into a pool for artists you did not play.
          </p>
          <div className="mt-10 flex animate-rise flex-wrap items-center justify-center gap-4 [animation-delay:240ms]">
            <a href="/membership" className={`${cta} bg-accent text-on-accent shadow-[0_0_40px_-8px_var(--brand-accent,#3b6fd4)] hover:brightness-110`}>
              {price != null ? `Join for ${formatMoney(price, site.currency)} a month` : 'Become a member'}
            </a>
            <a href="/browse" className={`${cta} border border-white/20 bg-white/5 hover:bg-white/10`}>Listen to previews</a>
          </div>
          <p className="mt-4 text-sm text-white/50">No account needed to browse and hear 30-second previews.</p>
        </section>

        <section aria-labelledby="how" className="reveal mx-auto max-w-6xl px-6 py-16">
          <h2 id="how" className="text-center text-3xl font-bold tracking-tight">How it works</h2>
          <ol className="mt-10 grid gap-6 md:grid-cols-3">
            {STEPS.map((s, i) => (
              <li key={s.title}>
                <GlowCard className="h-full">
                  <span className="grid h-9 w-9 place-items-center rounded-full bg-accent text-sm font-bold text-on-accent" aria-hidden="true">{i + 1}</span>
                  <h3 className="mt-4 text-lg font-semibold">{s.title}</h3>
                  <p className="mt-2 text-white/70">{s.body}</p>
                </GlowCard>
              </li>
            ))}
          </ol>
        </section>

        <section aria-labelledby="split-h" className="reveal mx-auto max-w-6xl px-6 py-16">
          <h2 id="split-h" className="text-center text-3xl font-bold tracking-tight">The split, in numbers</h2>
          <p className="mx-auto mt-3 max-w-2xl text-center text-white/70">
            What is left of your subscription after card processing and the site’s share is divided by the time you spent listening to each artist.
          </p>
          <div className="mt-10">
            <Example site={site} />
          </div>
        </section>

        <section aria-labelledby="why" className="reveal mx-auto max-w-6xl px-6 py-16">
          <h2 id="why" className="text-center text-3xl font-bold tracking-tight">Why not one big pool?</h2>
          <div className="mt-10 grid gap-6 md:grid-cols-2">
            <GlowCard>
              <h3 className="text-lg font-semibold text-white/60">A shared pool</h3>
              <p className="mt-2 text-white/70">
                Everyone’s subscriptions are added together and divided by total plays. One account looping tracks around the clock takes money from every
                artist, and your subscription mostly pays for music you never heard.
              </p>
            </GlowCard>
            <GlowCard className="border-accent/50">
              <h3 className="text-lg font-semibold">A split per member</h3>
              <p className="mt-2 text-white/70">
                An account can only move its own subscription. Listen to one artist all month and they receive your whole share. Every month you can see
                where your subscription went, artist by artist.
              </p>
            </GlowCard>
          </div>
        </section>

        <section aria-labelledby="artists" className="reveal mx-auto max-w-6xl px-6 py-16">
          <GlowCard className="p-8 sm:p-12">
            <div className="grid items-center gap-8 md:grid-cols-[1fr_auto]">
              <div>
                <h2 id="artists" className="text-3xl font-bold tracking-tight">Make music?</h2>
                <p className="mt-3 max-w-2xl text-white/70">
                  Upload your own recordings, with artwork and credits. Your listeners’ subscriptions come to you, paid monthly, and your dashboard shows
                  plays, listeners and earnings. You keep ownership of your music.
                </p>
              </div>
              <a href="/artist/start" className={`${cta} border border-white/20 bg-white/5 hover:bg-white/10`}>Upload your music</a>
            </div>
          </GlowCard>
        </section>

        <section className="reveal mx-auto max-w-3xl px-6 py-20 text-center">
          <h2 className="text-3xl font-bold tracking-tight sm:text-4xl">Pay the artists you actually play</h2>
          <div className="mt-8 flex flex-wrap justify-center gap-4">
            <a href="/membership" className={`${cta} bg-accent text-on-accent hover:brightness-110`}>Become a member</a>
            <a href="/browse" className={`${cta} border border-white/20 bg-white/5 hover:bg-white/10`}>Browse the music</a>
          </div>
        </section>
      </main>

      <footer className="relative z-10 border-t border-white/10 px-6 py-8 text-sm text-white/60">
        <div className="mx-auto flex max-w-6xl flex-wrap items-center justify-between gap-4">
          <p>© {year} {site.legalEntityName}</p>
          <nav aria-label="Legal and policies" className="flex flex-wrap gap-x-5 gap-y-2">
            <a className="hover:text-white" href="/legal/terms">Terms</a>
            <a className="hover:text-white" href="/legal/privacy">Privacy</a>
            <a className="hover:text-white" href="/legal/copyright">Copyright</a>
            <a className="hover:text-white" href="/legal/content">Content rules</a>
            {site.supportEmail ? <a className="hover:text-white" href={`mailto:${site.supportEmail}`}>Contact</a> : null}
          </nav>
        </div>
      </footer>
    </div>
  )
}

export function Landing() {
  const [site, setSite] = useState<Site | null>(null)
  const [failed, setFailed] = useState(false)
  const [attempt, setAttempt] = useState(0)
  useEffect(() => {
    const ctrl = new AbortController()
    api.site(ctrl.signal).then(normalizeSite).then(
      (s) => {
        applyBranding(s)
        setSite(s)
      },
      () => {
        if (!ctrl.signal.aborted) setFailed(true)
      },
    )
    return () => ctrl.abort()
  }, [attempt])

  if (site) return <Page site={site} />
  return (
    <div className="grid min-h-screen place-content-center gap-4 bg-[#07080c] p-6 text-center text-white/70" role={failed ? 'alert' : 'status'}>
      {failed ? (
        <>
          <p>The page could not be loaded.</p>
          <div className="flex justify-center gap-3">
            <button type="button" className="rounded-full border border-white/20 px-5 py-2 text-white hover:bg-white/10" onClick={() => { setFailed(false); setAttempt((a) => a + 1) }}>Try again</button>
            <a className="rounded-full border border-white/20 px-5 py-2 text-white hover:bg-white/10" href="/browse">Browse the music</a>
          </div>
        </>
      ) : (
        <p>Loading…</p>
      )}
    </div>
  )
}

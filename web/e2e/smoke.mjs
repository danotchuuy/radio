#!/usr/bin/env node
// Browser smoke test against the mock back end: `npm run e2e`.
// Starts `vite` with VITE_MOCK=1 on its own port, drives the main flows in headless Chromium,
// and stops the server again. Set CHROMIUM to a browser binary if Playwright's own is not installed.
import { spawn } from 'node:child_process'
import { existsSync, mkdirSync, readdirSync } from 'node:fs'
import { homedir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { chromium } from 'playwright-core'

const root = fileURLToPath(new URL('..', import.meta.url))
const out = join(root, 'e2e', 'out')
mkdirSync(out, { recursive: true })
const PORT = Number(process.env.E2E_PORT ?? 5179)
const BASE = `http://localhost:${PORT}`

function findBrowser() {
  if (process.env.CHROMIUM) return process.env.CHROMIUM
  const cache = join(homedir(), '.cache', 'ms-playwright')
  if (!existsSync(cache)) return undefined
  for (const dir of readdirSync(cache).filter((d) => d.startsWith('chromium_headless_shell-')).sort().reverse()) {
    for (const sub of readdirSync(join(cache, dir))) {
      const bin = join(cache, dir, sub, 'chrome-headless-shell')
      if (existsSync(bin)) return bin
    }
  }
  return undefined
}

const results = []
let failed = 0
async function step(name, fn) {
  const t = Date.now()
  try {
    await fn()
    results.push(`ok    ${name} (${Date.now() - t} ms)`)
  } catch (e) {
    failed++
    results.push(`FAIL  ${name}: ${String(e?.message ?? e).split('\n')[0]}`)
    console.error(`FAIL ${name}\n`, e)
  }
}
const assert = (cond, msg) => {
  if (!cond) throw new Error(msg)
}
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
const state = async () => (await fetch(`${BASE}/api/_mock/state`)).json()
const outbox = async () => (await fetch(`${BASE}/api/_mock/outbox.json`)).json()
async function until(fn, what, timeout = 20_000) {
  const end = Date.now() + timeout
  let last
  while (Date.now() < end) {
    last = await fn()
    if (last) return last
    await sleep(250)
  }
  throw new Error(`timed out waiting for ${what}`)
}

const server = spawn('npx', ['vite', '--port', String(PORT), '--strictPort'], { cwd: root, env: { ...process.env, VITE_MOCK: '1' }, stdio: ['ignore', 'pipe', 'pipe'], detached: true })
let serverLog = ''
server.stdout.on('data', (d) => (serverLog += d))
server.stderr.on('data', (d) => (serverLog += d))
const stopServer = () => {
  try {
    process.kill(-server.pid, 'SIGTERM')
  } catch {
    // Already gone.
  }
}
process.on('exit', stopServer)

let browser
try {
  await until(async () => (await fetch(`${BASE}/api/site`).catch(() => null))?.ok, 'the dev server', 40_000)
  const site = await (await fetch(`${BASE}/api/site`)).json()

  browser = await chromium.launch({ executablePath: findBrowser(), args: ['--autoplay-policy=no-user-gesture-required', '--mute-audio'] })
  const consoleErrors = []
  const newContext = async (opts = {}) => {
    const ctx = await browser.newContext({ baseURL: BASE, viewport: { width: 1280, height: 860 }, ...opts })
    ctx.on('page', (p) => {
      p.on('console', (m) => m.type() === 'error' && consoleErrors.push(`${new URL(p.url()).pathname}: ${m.text()}`))
      p.on('pageerror', (e) => consoleErrors.push(`${new URL(p.url()).pathname}: pageerror ${e.message}`))
    })
    return ctx
  }
  /** Signs in through the emailed-link flow, exactly as a person would. */
  async function signIn(page, email, next = '/browse') {
    await page.goto(`/login?next=${encodeURIComponent(next)}`)
    await page.getByLabel('Email').fill(email)
    await page.getByRole('button', { name: 'Email me a sign-in link' }).click()
    await page.getByRole('heading', { name: 'Check your email' }).waitFor()
    const mail = (await outbox()).find((m) => m.to === email && m.purpose === 'sign_in' && !m.used)
    assert(mail, 'no sign-in link in the mock mailbox')
    await page.goto(`/auth/link?token=${mail.token}`)
    await page.waitForURL((u) => u.pathname === next.split('?')[0])
  }

  // ---- Landing page (its own document) ----
  const visitorCtx = await newContext()
  const page = await visitorCtx.newPage()
  await step('landing: branding from /api/site, worked example from numbers', async () => {
    await page.goto('/landing.html')
    await page.getByRole('heading', { level: 1, name: site.tagline }).waitFor()
    assert((await page.title()) === site.name, `title is "${await page.title()}"`)
    const text = await page.locator('main').innerText()
    for (const amount of ['$5.00', '−$0.45', '−$0.68', '$3.87', '$2.90', '$0.97', '$387.00']) assert(text.includes(amount), `landing lacks ${amount}`)
    await page.getByLabel(/Hours with artist A/).fill('8')
    await page.getByText('Artist A receives $3.87 and artist B receives $0.00').waitFor()
    const accent = await page.evaluate(() => getComputedStyle(document.documentElement).getPropertyValue('--brand-accent'))
    assert(accent.trim().toLowerCase() === site.accentColor.toLowerCase(), `accent is "${accent}"`)
    await page.screenshot({ path: join(out, 'landing.png'), fullPage: true })
  })

  // ---- Visitor: browse, release, preview ----
  await step('visitor: browse, search, artist and release pages', async () => {
    await page.goto('/browse')
    await page.getByRole('heading', { name: 'Recent releases' }).waitFor()
    assert((await page.title()) === `Browse — ${site.name}`, `title is "${await page.title()}"`)
    await page.getByRole('link', { name: /Pluie Fine/ }).first().waitFor()
    await page.getByLabel('Search artists').fill('harb')
    await page.locator('.grid').getByRole('link', { name: 'Harbour Lights' }).first().click()
    await page.getByRole('heading', { level: 1, name: 'Harbour Lights' }).waitFor()
    await page.getByRole('link', { name: /Low Tide Radio/ }).click()
    await page.getByRole('heading', { level: 1, name: 'Low Tide Radio' }).waitFor()
    assert((await page.locator('.tracks .track').count()) === 4, 'expected only the 4 live tracks')
    await page.screenshot({ path: join(out, 'release.png') })
  })
  await step('visitor: play gives the preview clip and a prompt, with no play session', async () => {
    await page.getByRole('button', { name: 'Play preview of Slipway' }).click()
    await page.locator('.player .chip', { hasText: 'Preview' }).waitFor()
    await page.locator('.player-notice', { hasText: '30-second preview' }).waitFor()
    await until(() => page.evaluate(() => document.querySelector('.play-button')?.getAttribute('aria-label') === 'Pause'), 'preview to play')
    await until(async () => (await page.locator('.player .time').first().innerText()) !== '0:00', 'preview position to advance', 10_000)
    assert((await state()).grants === 0, 'a visitor must not get a play grant')
    // The player survives client-side navigation.
    await page.getByRole('link', { name: 'Browse', exact: true }).click()
    await page.getByRole('heading', { name: 'Recent releases' }).waitFor()
    assert(await page.locator('.player').isVisible(), 'player disappeared on navigation')
    await page.screenshot({ path: join(out, 'preview-player.png') })
  })
  await step('visitor: guarded pages redirect to sign-in; unknown pages say so', async () => {
    await page.goto('/account')
    await page.waitForURL(/\/login\?next=%2Faccount/)
    await page.getByRole('link', { name: 'Continue with Google' }).waitFor()
    await page.getByText(/at least 13 years old/).waitFor()
    await page.goto('/nothing-here')
    await page.getByRole('heading', { name: 'Page not found' }).waitFor()
    await page.goto('/auth/error?code=email_unverified')
    await page.getByText(/has not been verified/).waitFor()
    await page.goto('/auth/error?code=not_linked')
    await page.getByText(/not linked to an account here/).waitFor()
    await page.goto('/auth/link?token=nope')
    await page.getByRole('heading', { name: 'This link did not work' }).waitFor()
  })
  await step('legal: templates take names from /api/site and are marked as drafts; notice form posts', async () => {
    for (const doc of ['terms', 'upload-terms', 'privacy', 'copyright', 'content']) {
      await page.goto(`/legal/${doc}`)
      await page.getByText('Placeholder draft, not final').waitFor()
      const text = await page.locator('article').innerText()
      assert(text.includes(site.legalEntityName) || text.includes(site.name), `${doc} does not use the site settings`)
    }
    await page.goto('/legal/copyright?release=r1000000-0000-4000-8000-000000000003')
    await page.getByText(site.copyrightEmail).first().waitFor()
    await page.getByText(/Track on “Pluie Fine”/).first().waitFor()
    await page.getByLabel('Your full legal name').fill('Test Claimant')
    await page.getByLabel('Your email address').fill('claimant@mock.test')
    await page.getByLabel('Your notice').fill('This recording copies my 2019 song without permission. 1 Road, Town.')
    await page.getByRole('button', { name: 'Send notice' }).click()
    await page.getByText('Tick this box to send the notice.').first().waitFor()
    await page.getByRole('checkbox').check()
    await page.getByRole('button', { name: 'Send notice' }).click()
    await page.getByText('Your notice has been received').waitFor()
  })
  await visitorCtx.close()

  // ---- Member: full playback ----
  const memberCtx = await newContext()
  const mp = await memberCtx.newPage()
  await step('member: sign in by emailed link', async () => {
    await signIn(mp, 'member@mock.test', '/releases/r1000000-0000-4000-8000-000000000003')
    await mp.getByRole('heading', { level: 1, name: 'Pluie Fine' }).waitFor()
    await mp.getByRole('button', { name: 'Morgan Member' }).waitFor()
  })
  await step('member: encrypted HLS plays with the token on every request; heartbeats flow; token refresh works', async () => {
    const before = await state()
    const mediaRequests = []
    mp.on('request', (r) => r.url().includes('/mock-media/hls/') && mediaRequests.push({ url: r.url(), auth: r.headers()['authorization'] ?? null }))
    await mp.getByRole('button', { name: 'Play Pluie Fine', exact: true }).click()
    await until(async () => (await state()).heartbeats.length >= before.heartbeats.length + 2, 'two heartbeats', 25_000)
    assert((await mp.locator('.player .chip').count()) === 0, 'member playback must not be a preview')
    // Play past the first token's 20 s life: later segments must be fetched with a refreshed token.
    await until(async () => mediaRequests.some((r) => /seg[6-9]\.aac/.test(r.url)), 'late segments to be requested', 40_000)
    const s = await state()
    assert(s.mediaDenied === before.mediaDenied, `the edge refused ${s.mediaDenied - before.mediaDenied} media requests`)
    assert(mediaRequests.length >= 9, `only ${mediaRequests.length} media requests`)
    assert(mediaRequests.every((r) => r.auth?.startsWith('Bearer mock.')), 'a media request went out without the Authorization header')
    const kinds = ['index.m3u8', '/key', 'seg0.aac'].map((k) => mediaRequests.some((r) => r.url.endsWith(k)))
    assert(kinds.every(Boolean), `playlist/key/segment requested: ${kinds}`)
    const tokens = new Set(mediaRequests.map((r) => r.auth))
    assert(tokens.size >= 2, 'the refreshed token was never used for media requests')
    const beats = s.heartbeats.slice(before.heartbeats.length)
    assert(beats.at(-1).positionMs > beats[0].positionMs, 'heartbeat positions did not advance')
    const gaps = beats.slice(1).map((b, i) => b.at - beats[i].at)
    assert(gaps.every((g) => g > 3000 && g < 6500), `heartbeat gaps were ${gaps}`)
    await mp.screenshot({ path: join(out, 'member-player.png') })
  })
  await step('member: synced lyrics highlight the sung line and follow the music; choosing a line plays from it', async () => {
    await mp.getByRole('button', { name: 'Lyrics', exact: true }).click()
    const panel = mp.getByRole('region', { name: 'Lyrics of Pluie Fine' })
    await panel.locator('li[aria-current="true"]').waitFor()
    await panel.getByRole('button', { name: 'Rain on the window' }).click()
    const current = async () => (await panel.locator('li[aria-current="true"]').textContent())?.trim()
    await until(async () => (await current()) === 'Rain on the window', 'the first line to be current after choosing it')
    await panel.screenshot({ path: join(out, 'lyrics-player.png') })
    await until(async () => (await current()) === 'Counting the drops', 'the highlight to move on with the music', 10_000)
    assert((await panel.locator('li.is-past').count()) >= 1, 'sung lines are not marked as past')
    // [Verse 1] and [Chorus] show as labels, [softly] as a cue; choosing a label plays that section.
    assert((await panel.locator('li.lyrics-section').allTextContents()).join('|') === 'Verse 1|Chorus', 'section labels are missing')
    await panel.locator('.lyrics-cue', { hasText: 'softly' }).waitFor()
    await panel.getByRole('button', { name: 'Play from Chorus' }).click()
    await until(async () => (await current()) === 'softly Pluie fine', 'the chorus to play after choosing its label')
    await panel.getByRole('button', { name: 'Close lyrics' }).click()
    await panel.waitFor({ state: 'detached' })
  })
  await step('member: no heartbeats while paused; skip ends the session; unload ends it with keepalive', async () => {
    await mp.getByRole('button', { name: 'Pause', exact: true }).click()
    await sleep(500)
    const paused = (await state()).heartbeats.length
    await sleep(6000)
    assert((await state()).heartbeats.length === paused, 'heartbeats were sent while paused')
    await mp.keyboard.press('Shift+N')
    await mp.locator('.player-title', { hasText: 'Small Hours' }).waitFor()
    await until(async () => (await state()).ended.length >= 1, 'the first session to be ended')
    await until(async () => (await state()).plays.filter((p) => !p.ended).length === 1, 'exactly one open session')
    await mp.getByRole('button', { name: 'Queue', exact: true }).click()
    assert((await mp.locator('.queue-list li').count()) === 4, 'queue should list the release')
    const open = (await state()).plays.find((p) => !p.ended).id
    await mp.goto('/legal/terms')
    await until(async () => (await state()).ended.includes(open), 'the session to be ended on unload')
  })
  await step('member: where my subscription went, membership status, account settings', async () => {
    await mp.goto('/membership/subscription')
    await mp.getByRole('heading', { name: 'Artists you supported' }).waitFor()
    assert((await mp.locator('.bars .bar-row').count()) === 3, 'expected three artist bars')
    const text = await mp.locator('main').innerText()
    for (const a of ['$5.00', '−$0.45', '−$0.68', '$3.87', '$2.18', '$1.21', '$0.48']) assert(text.includes(a), `subscription page lacks ${a}`)
    await mp.screenshot({ path: join(out, 'subscription-report.png'), fullPage: true })
    await mp.getByRole('button', { name: 'Previous month' }).click()
    await mp.getByText('No listening this month').first().waitFor()
    await mp.goto('/membership')
    await mp.getByText('Active', { exact: true }).waitFor()
    await mp.goto('/account')
    await mp.getByText('This device').waitFor()
    await mp.getByRole('button', { name: 'Remove Google' }).click()
    await mp.getByRole('button', { name: 'Remove', exact: true }).click()
    await mp.getByText('This is your only way to sign in').waitFor()
    await mp.getByLabel('Display name').fill('Morgan M.')
    await mp.getByRole('button', { name: 'Save', exact: true }).click()
    await mp.getByRole('button', { name: 'Morgan M.' }).waitFor()
    await mp.screenshot({ path: join(out, 'account.png'), fullPage: true })
  })
  await memberCtx.close()

  // ---- New account: name prompt, join, fresh confirmation, delete ----
  const newCtx = await newContext()
  const np = await newCtx.newPage()
  await step('new account: first sign-in creates it and asks for a display name', async () => {
    await signIn(np, 'newcomer@mock.test', '/membership')
    await np.getByRole('heading', { name: 'What should we call you?' }).waitFor()
    await np.getByLabel('Display name').fill('New Comer')
    await np.getByRole('button', { name: 'Save', exact: true }).click()
    await np.getByRole('button', { name: 'New Comer' }).waitFor()
  })
  await step('join: checkout, return, wait for the membership to become active', async () => {
    await np.getByRole('button', { name: 'Join', exact: true }).last().click()
    await np.getByRole('link', { name: 'Cancel and go back' }).click()
    await np.getByText('You left before paying').waitFor()
    await np.getByRole('button', { name: 'Join', exact: true }).last().click()
    await np.getByRole('link', { name: 'Pay', exact: true }).click()
    await np.getByText('Confirming your payment').waitFor()
    await np.getByText('You are a member').waitFor({ timeout: 15_000 })
    await np.getByText('Active', { exact: true }).waitFor()
  })
  await step('sign-up with Google: confirm or change the address; another address is confirmed by email in this browser', async () => {
    const gc = await newContext()
    const gp = await gc.newPage()
    await gp.goto('/login?next=%2Flibrary')
    await gp.getByRole('link', { name: 'Continue with Google' }).click()
    await gp.waitForURL((u) => u.pathname === '/auth/welcome')
    await gp.getByRole('heading', { name: 'Create your account' }).waitFor()
    const field = gp.getByLabel('Email for your account')
    assert((await field.inputValue()) === 'google.person@mock.test', 'the address from Google is not offered')
    await gp.getByText('Verified by Google.').waitFor()
    await gp.getByText(/at least 13 years old/).waitFor()
    assert(!(await gp.getByRole('button', { name: 'Morgan M.' }).isVisible()), 'signed in before confirming')
    await gp.screenshot({ path: join(out, 'welcome.png'), fullPage: true })

    // An address that already has an account is refused.
    await field.fill('member@mock.test')
    await gp.getByRole('button', { name: 'Email me a link to confirm' }).click()
    await gp.getByText(/already has an account/).waitFor()

    await field.fill('chosen@mock.test')
    await gp.getByRole('button', { name: 'Email me a link to confirm' }).click()
    await gp.getByRole('heading', { name: 'Check your email' }).waitFor()
    const mail = await until(async () => (await outbox()).find((m) => m.to === 'chosen@mock.test' && m.purpose === 'sign_up' && !m.used), 'the sign-up email')

    // Opened in another browser, the link does nothing.
    const elsewhere = await newContext()
    const ep = await elsewhere.newPage()
    await ep.goto(`/auth/link?token=${mail.token}`)
    await ep.getByText(/in the browser where you started/).waitFor()
    await elsewhere.close()

    await gp.goto(`/auth/link?token=${mail.token}`)
    await gp.waitForURL((u) => u.pathname === '/library')
    await gp.goto('/account')
    await gp.getByText('chosen@mock.test').first().waitFor()
    await gp.getByRole('button', { name: 'Remove Google' }).waitFor()

    // Twitch: linked from the account, then it logs in to it; it never creates an account.
    await gp.getByRole('link', { name: 'Link Twitch' }).click()
    await gp.getByRole('button', { name: 'Remove Twitch' }).waitFor()
    await gc.close()

    const tc = await newContext()
    const tp = await tc.newPage()
    await tp.goto('/login?next=%2Faccount')
    await tp.getByText('Twitch cannot create a new account.').waitFor()
    assert((await tp.getByText(/Patreon/).count()) === 0, 'Patreon is offered as a way to sign in')
    await tp.getByRole('link', { name: 'Log in with Twitch' }).click()
    await tp.waitForURL((u) => u.pathname === '/account')
    await tp.getByText('chosen@mock.test').first().waitFor()
    await tc.close()
  })
  await step('sign-up with Discord keeping its address creates the account at once', async () => {
    const dc = await newContext()
    const dp = await dc.newPage()
    await dp.goto('/login?next=%2Faccount')
    await dp.getByRole('link', { name: 'Continue with Discord' }).click()
    await dp.getByRole('heading', { name: 'Create your account' }).waitFor()
    await dp.getByRole('button', { name: 'Create my account' }).click()
    await dp.waitForURL((u) => u.pathname === '/account')
    await dp.getByText('discord.person@mock.test').first().waitFor()
    // The sign-up is used up: coming back offers to start again.
    await dp.goto('/auth/welcome')
    await dp.getByRole('heading', { name: 'Start again' }).waitFor()
    await dc.close()
  })
  await step('log out from a guarded page goes to browse, not to the sign-in form', async () => {
    const lc = await newContext()
    const lp = await lc.newPage()
    await signIn(lp, 'member@mock.test', '/account')
    await lp.getByRole('button', { name: 'Morgan M.' }).click()
    await lp.getByRole('menuitem', { name: 'Log out' }).click()
    await lp.waitForURL((u) => u.pathname === '/browse')
    await lp.getByRole('link', { name: 'Log in', exact: true }).waitFor()
    await lc.close()
  })
  await step('become an artist: lands on the music page and stays there', async () => {
    await np.goto('/artist/releases')
    await np.waitForURL((u) => u.pathname === '/artist/start')
    await np.getByLabel(/Artist name/).fill('New Comer Band')
    await np.getByRole('checkbox').first().check()
    await np.locator('main form button[type=submit]').click()
    await np.getByRole('heading', { level: 1, name: 'Your music' }).waitFor()
    await np.waitForTimeout(500)
    assert(new URL(np.url()).pathname === '/artist/releases', `ended on ${np.url()}`)
    await np.getByText('No releases yet').first().waitFor()
  })
  await step('fresh confirmation: delete account waits for the emailed link, then goes through', async () => {
    await np.goto('/account')
    await np.getByRole('button', { name: 'Delete my account' }).click()
    await np.getByRole('button', { name: 'Email me the confirmation' }).click()
    await np.getByRole('heading', { name: 'Confirm it is you' }).waitFor()
    await np.screenshot({ path: join(out, 'confirm-dialog.png') })
    const mail = await until(async () => (await outbox()).find((m) => m.to === 'newcomer@mock.test' && m.purpose === 'confirm' && !m.used), 'the confirmation email')
    const other = await newCtx.newPage()
    await other.goto(`/auth/link?token=${mail.token}`)
    await other.getByRole('heading', { name: 'Confirmed' }).waitFor()
    await other.close()
    await np.waitForURL((u) => u.pathname === '/browse', { timeout: 15_000 })
    await np.getByRole('link', { name: 'Log in', exact: true }).waitFor()
    const me = await np.evaluate(() => fetch('/api/me').then((r) => r.json()))
    assert(me.user === null, 'still signed in after deleting the account')
  })
  await newCtx.close()

  // ---- Past-due member ----
  const pdCtx = await newContext()
  const pd = await pdCtx.newPage()
  await step('past due: notice shown; play falls back to the preview with a join prompt', async () => {
    await signIn(pd, 'pastdue@mock.test', '/releases/r1000000-0000-4000-8000-000000000004')
    await pd.getByText('Your last payment did not go through').first().waitFor()
    await pd.getByRole('button', { name: /Orage/ }).first().click()
    await pd.locator('.player-notice', { hasText: 'Join' }).waitFor()
  })
  await pdCtx.close()

  // ---- Artist ----
  const artistCtx = await newContext()
  const ap = await artistCtx.newPage()
  await step('artist: dashboard, payouts and connect return', async () => {
    await signIn(ap, 'artist@mock.test', '/artist')
    await ap.getByRole('heading', { name: 'Earnings by month' }).waitFor()
    assert((await ap.locator('.columns .column').count()) === 7, 'expected seven months in the chart')
    await ap.getByText('Connect a payout account to get paid').waitFor()
    await ap.getByText('Plays by Twitch subscribers').waitFor()
    await ap.getByText('Plays by patrons').waitFor()
    assert((await ap.getByText('Not paid from memberships').count()) === 2, 'expected the note on both subscriber and patron plays')
    await ap.screenshot({ path: join(out, 'artist-dashboard.png'), fullPage: true })
    await ap.goto('/artist/payouts')
    await ap.getByText('Not connected').waitFor()
    await ap.getByRole('button', { name: 'Set up payouts' }).click()
    await ap.getByRole('link', { name: 'Pretend the link expired' }).click()
    // connect=refresh asks for a new link and goes straight back to onboarding.
    await ap.getByRole('link', { name: 'Finish onboarding' }).click()
    await ap.getByText('Payouts are set up').waitFor()
    await ap.getByText('Ready for payouts').waitFor()
    assert((await ap.getByRole('row').count()) >= 5, 'payout history rows missing')
  })
  await step('artist: create a release, add a track, upload with progress, poll until live', async () => {
    await ap.goto('/artist/releases')
    await ap.getByRole('button', { name: 'New release' }).first().click()
    await ap.getByRole('dialog').getByLabel('Title').fill('Smoke Test EP')
    await ap.getByRole('dialog').getByLabel('Release date').fill('2026-12-01')
    await ap.getByRole('button', { name: 'Create release' }).click()
    await ap.getByRole('heading', { level: 1, name: 'Smoke Test EP' }).waitFor()
    await ap.getByRole('button', { name: 'Add a track' }).click()
    await ap.getByRole('dialog').getByLabel('Title').fill('First Light')
    await ap.getByRole('dialog').getByLabel('Credits').fill('Written by: Harbour Lights')
    await ap.getByRole('button', { name: 'Add track' }).click()
    await ap.getByText('Needs audio').waitFor()
    const bytes = (await state()).uploadsBytes
    await ap.getByLabel(/Choose the audio file/).setInputFiles({ name: 'first-light.wav', mimeType: 'audio/wav', buffer: Buffer.alloc(3_000_000, 1) })
    await ap.getByText('Converting', { exact: true }).waitFor({ timeout: 15_000 })
    assert((await state()).uploadsBytes === bytes + 3_000_000, 'the file did not reach storage in full')
    await ap.getByText('Live', { exact: true }).waitFor({ timeout: 20_000 })
    // Artwork goes through the crop editor first.
    await ap.getByLabel(/at least 1400 pixels on its shorter side/).setInputFiles(join(root, 'e2e', 'fixtures', 'wide.png'))
    await ap.getByRole('dialog', { name: 'Crop your artwork' }).getByRole('button', { name: 'Save picture' }).click()
    await ap.getByText('Artwork saved.').waitFor()
    await ap.screenshot({ path: join(out, 'artist-release.png'), fullPage: true })
  })
  await step('artist: add a track from its file; tags fill the form and the upload starts by itself', async () => {
    await ap.getByRole('button', { name: 'Add a track' }).click()
    const dialog = ap.getByRole('dialog')
    await dialog.getByLabel('Audio file').setInputFiles(join(root, 'e2e', 'fixtures', 'tagged.mp3'))
    await dialog.getByText(/Filled in from the file/).waitFor()
    assert((await dialog.getByLabel('Title').inputValue()) === 'Harbour Lights', 'the title was not read from the tags')
    assert((await dialog.getByLabel('Credits').inputValue()) === 'Written by: A. Writer', 'the credits were not read from the tags')
    // The file carries cover art. This release already has artwork, so keeping it is the default.
    await dialog.getByAltText('Cover art found in the file').waitFor()
    const coverUse = dialog.getByRole('combobox', { name: 'Use the cover from the file' })
    assert(/Keep the release artwork/.test((await coverUse.textContent()) ?? ''), 'replacing existing artwork must not be preselected')
    await coverUse.click()
    await ap.getByRole('option', { name: 'Replace the release artwork' }).click()
    const artBefore = await ap.getByAltText('Current artwork').getAttribute('src')
    await dialog.getByRole('button', { name: 'Add and upload' }).click()
    await ap.getByText('Artwork set from the file').first().waitFor()
    assert((await ap.getByAltText('Current artwork').getAttribute('src')) !== artBefore, 'the release artwork did not change')
    await ap.locator('strong', { hasText: /^Harbour Lights$/ }).waitFor()
    await ap.getByText('Converting', { exact: true }).waitFor({ timeout: 15_000 })
    await ap.getByText('Live', { exact: true }).nth(1).waitFor({ timeout: 20_000 })
    // The tagged track number (4) is free in this release, so it is used.
    const row = ap.locator('li.item-card', { has: ap.locator('strong', { hasText: /^Harbour Lights$/ }) })
    assert((await row.locator('.num').first().innerText()).trim() === '4', 'the tagged track number was not used')
  })

  await step('artist: a track added from its file outside a release takes the file’s cover as its own artwork', async () => {
    await ap.goto('/artist/releases')
    await ap.getByRole('button', { name: 'Add a track' }).click()
    const dialog = ap.getByRole('dialog')
    await dialog.getByLabel('Audio file').setInputFiles(join(root, 'e2e', 'fixtures', 'tagged.mp3'))
    await dialog.getByAltText('Cover art found in the file').waitFor()
    const useCover = dialog.getByLabel('Use this cover as the track’s artwork')
    assert(await useCover.isChecked(), 'the cover is not used by default for a track in no release')
    await dialog.getByLabel('Title').fill('Cover Song')
    await dialog.getByRole('button', { name: 'Add and upload' }).click()
    await ap.getByText('Artwork set from the file').first().waitFor()
    await ap.getByAltText('Artwork for Cover Song').waitFor()
  })

  await step('artist: a track in no release can be added to a release', async () => {
    await ap.goto('/artist/releases')
    await ap.getByRole('button', { name: 'Add a track' }).click()
    await ap.getByRole('dialog').getByLabel('Title').fill('Loose Song')
    await ap.getByRole('button', { name: 'Add track' }).click()
    await ap.getByText('Loose Song', { exact: true }).waitFor()
    await ap.getByRole('link', { name: /Smoke Test EP/ }).first().click()
    await ap.getByRole('heading', { level: 1, name: 'Smoke Test EP' }).waitFor()
    await ap.getByRole('button', { name: 'Add existing tracks' }).click()
    const picker = ap.getByRole('dialog')
    await picker.getByLabel('Loose Song').check()
    await picker.getByRole('button', { name: 'Add track' }).click()
    await ap.locator('li.item-card', { hasText: 'Loose Song' }).waitFor()
    await ap.getByRole('button', { name: 'Add existing tracks' }).click()
    // It is in the release now, so the picker no longer offers it.
    const again = ap.getByRole('dialog')
    await again.getByRole('button', { name: /^(Cancel|Close)$/ }).first().waitFor()
    assert((await again.getByLabel('Loose Song').count()) === 0, 'a track already in the release is still offered')
    await again.getByRole('button', { name: /^(Cancel|Close)$/ }).first().click()
    await ap.screenshot({ path: join(out, 'artist-release-tracks.png'), fullPage: true })
  })

  await step('artist: deleting a live track needs fresh confirmation and says it is permanent', async () => {
    await ap.getByRole('button', { name: 'Delete First Light' }).click()
    await ap.getByText(/withdraws the track from the site permanently/).locator('visible=true').waitFor()
    await ap.getByRole('button', { name: 'Delete track' }).click()
    await ap.getByRole('heading', { name: 'Confirm it is you' }).waitFor()
    const mail = await until(async () => (await outbox()).find((m) => m.to === 'artist@mock.test' && m.purpose === 'confirm' && !m.used), 'the confirmation email')
    // Opened in a different browser, which is not signed in.
    const elsewhere = await newContext()
    const ep = await elsewhere.newPage()
    await ep.goto(`/auth/link?token=${mail.token}`)
    await ep.getByRole('heading', { name: 'Confirmed' }).waitFor()
    await elsewhere.close()
    await ap.getByRole('button', { name: 'Delete First Light' }).waitFor({ state: 'detached', timeout: 15_000 })
  })
  await step('artist: profile edit, takedowns and counter-notice', async () => {
    await ap.goto('/artist/profile')
    await ap.getByLabel('About').fill('Updated by the smoke test.')
    await ap.getByRole('button', { name: 'Save profile' }).click()
    await ap.getByText('Profile saved').first().waitFor()
    await ap.goto('/artist/takedowns')
    await ap.getByRole('button', { name: /Send a counter-notice about Borrowed Chorus/ }).click()
    await ap.getByLabel('Your statement').fill('I wrote and recorded this chorus myself in 2024. Full name, address, phone.')
    await ap.getByRole('checkbox').check()
    await ap.getByRole('button', { name: 'Send counter-notice' }).click()
    await ap.getByText('Counter-notice sent').first().waitFor()
  })
  await step('artist: turns on Twitch subscriber access and picks the lowest tier', async () => {
    await ap.goto('/artist/profile')
    await ap.getByRole('heading', { name: 'Twitch subscribers' }).waitFor()
    await ap.getByText(/not paid from memberships: Twitch pays you/).waitFor()
    assert((await ap.getByRole('combobox', { name: 'Lowest Twitch tier' }).count()) === 0, 'the tier is offered while access is off')
    await ap.getByRole('checkbox', { name: 'Let my Twitch subscribers play my music' }).check()
    await ap.getByRole('combobox', { name: 'Lowest Twitch tier' }).click()
    await ap.getByRole('option', { name: 'Tier 2', exact: true }).click()
    await ap.getByRole('button', { name: 'Save Twitch settings' }).click()
    await ap.getByText('Twitch subscriber access is on').first().waitFor()
    const profile = await ap.evaluate(async () => (await fetch('/api/artist')).json())
    assert(profile.twitchTier === 2, `twitchTier is ${profile.twitchTier}`)
    await ap.screenshot({ path: join(out, 'artist-twitch.png'), fullPage: true })
  })
  await step('artist: a release asks for a higher Twitch tier than the default', async () => {
    const id = 'r1000000-0000-4000-8000-000000000001'
    await ap.goto(`/artist/releases/${id}`)
    const choice = ap.getByRole('combobox', { name: 'Twitch subscribers' })
    await choice.waitFor()
    assert(/Artist default \(Tier 2\)/.test((await choice.textContent()) ?? ''), 'the release does not start on the artist default')
    await choice.click()
    await ap.getByRole('option', { name: 'Tier 3', exact: true }).click()
    await ap.getByRole('button', { name: 'Save details' }).click()
    await ap.getByText('Release saved').first().waitFor()
    const mine = await ap.evaluate(async () => (await fetch('/api/artist/releases?limit=100')).json())
    assert(mine.items.find((r) => r.id === id)?.twitchTier === 3, 'the release override was not saved')
    await choice.scrollIntoViewIfNeeded()
    await ap.screenshot({ path: join(out, 'artist-release-twitch.png') })
  })
  await step('artist: turns on patron access from a Patreon tier', async () => {
    await ap.goto('/artist/profile')
    await ap.getByRole('heading', { name: 'Patreon supporters' }).waitFor()
    await ap.getByText(/not paid from memberships: Patreon pays you/).waitFor()
    const rule = ap.getByRole('combobox', { name: 'Which patrons' })
    assert((await rule.count()) === 0, 'the rule is offered while patron access is off')
    await ap.getByRole('checkbox', { name: 'Let my patrons play my music' }).check()
    assert(/Any paying patron/.test((await rule.textContent()) ?? ''), 'patron access does not start on any paying patron')
    await rule.click()
    for (const name of ['Any paying patron', 'Deckhand ($3.00) and above', 'Captain ($10.00) and above', 'A minimum pledge']) await ap.getByRole('option', { name, exact: true }).waitFor()
    await ap.getByRole('option', { name: 'Crew ($5.00) and above', exact: true }).click()
    await ap.getByText(/keeps working if you rename or delete the tier/).waitFor()
    await ap.getByRole('button', { name: 'Save Patreon settings' }).click()
    await ap.getByText('Patron access is on').first().waitFor()
    const profile = await ap.evaluate(async () => (await fetch('/api/artist')).json())
    assert(profile.patreonMinCents === 500, `patreonMinCents is ${profile.patreonMinCents}`)
    await ap.getByRole('heading', { name: 'Patreon supporters' }).scrollIntoViewIfNeeded()
    await ap.screenshot({ path: join(out, 'artist-patreon.png'), fullPage: true })
  })
  await step('artist: with Patreon unreachable, the saved amount shows as a minimum pledge and any paying patron is still offered', async () => {
    await ap.route('**/api/artist/patreon/tiers', (route) => route.fulfill({ status: 502, contentType: 'application/json', body: JSON.stringify({ error: { code: 'upstream', message: 'Patreon did not answer.' } }) }))
    await ap.goto('/artist/profile')
    await ap.getByText('Patreon cannot be reached right now').waitFor()
    const rule = ap.getByRole('combobox', { name: 'Which patrons' })
    assert(/A minimum pledge/.test((await rule.textContent()) ?? ''), 'a saved amount with no tiers is not shown as a minimum pledge')
    assert((await ap.getByLabel('Minimum pledge in dollars').inputValue()) === '5.00', 'the saved amount is not in the amount field')
    await ap.getByLabel('Minimum pledge in dollars').fill('4.5')
    await ap.getByRole('button', { name: 'Save Patreon settings' }).click()
    await ap.getByText('Patron access is on').first().waitFor()
    assert((await ap.evaluate(async () => (await fetch('/api/artist')).json())).patreonMinCents === 450, 'the typed amount was not saved')
    await ap.getByText('Patreon cannot be reached right now').scrollIntoViewIfNeeded()
    await ap.screenshot({ path: join(out, 'artist-patreon-unreachable.png') })
    await ap.unroute('**/api/artist/patreon/tiers')
    // Back to the Crew tier for the patron steps.
    await ap.goto('/artist/profile')
    await rule.click()
    await ap.getByRole('option', { name: 'Crew ($5.00) and above', exact: true }).click()
    await ap.getByRole('button', { name: 'Save Patreon settings' }).click()
    await ap.getByText('Patron access is on').first().waitFor()
    assert((await ap.evaluate(async () => (await fetch('/api/artist')).json())).patreonMinCents === 500, 'the tier was not saved again')
  })
  await step('artist: a release asks for a higher Patreon tier than the default', async () => {
    const id = 'r1000000-0000-4000-8000-000000000001'
    await ap.goto(`/artist/releases/${id}`)
    const choice = ap.getByRole('combobox', { name: 'Patreon supporters' })
    await choice.waitFor()
    await until(async () => /Artist default \(Crew \(\$5\.00\) and above\)/.test((await choice.textContent()) ?? ''), 'the release to start on the artist default')
    await choice.click()
    await ap.getByRole('option', { name: 'Members only', exact: true }).waitFor()
    await ap.getByRole('option', { name: 'Any paying patron', exact: true }).waitFor()
    await ap.getByRole('option', { name: 'Captain ($10.00) and above', exact: true }).click()
    await ap.getByRole('button', { name: 'Save details' }).click()
    await ap.getByText('Release saved').first().waitFor()
    const mine = await ap.evaluate(async () => (await fetch('/api/artist/releases?limit=100')).json())
    assert(mine.items.find((r) => r.id === id)?.patreonMinCents === 1000, 'the release override was not saved')
    await choice.scrollIntoViewIfNeeded()
    await ap.screenshot({ path: join(out, 'artist-release-patreon.png') })
  })
  await step('artist: crop the profile picture with previews before it uploads', async () => {
    await ap.goto('/artist/profile')
    const bytes = (await state()).uploadsBytes
    await ap.getByLabel(/Choose a JPEG, PNG or WebP image/).setInputFiles(join(root, 'e2e', 'fixtures', 'wide.png'))
    const dialog = ap.getByRole('dialog', { name: 'Crop your picture' })
    await dialog.getByText('Artist page').waitFor()
    for (const label of ['Artist page', 'Lists', 'Small']) assert(await dialog.getByText(label, { exact: true }).isVisible(), `no ${label} preview`)
    assert((await state()).uploadsBytes === bytes, 'the picture was uploaded before it was cropped')

    // Zoom in with the keyboard until the crop is too small, then the warning shows.
    const frame = dialog.getByRole('group', { name: /Picture crop/ })
    await frame.focus()
    for (let i = 0; i < 12; i++) await ap.keyboard.press('+')
    await dialog.getByText('This crop may look blurry').waitFor()
    // Drag moves the picture, and the previews follow the frame.
    const img = dialog.getByAltText('The picture being cropped')
    const before = await img.evaluate((el) => el.style.left)
    const box = await frame.boundingBox()
    await ap.mouse.move(box.x + box.width / 2, box.y + box.height / 2)
    await ap.mouse.down()
    await ap.mouse.move(box.x + box.width / 2 + 60, box.y + box.height / 2, { steps: 5 })
    await ap.mouse.up()
    assert((await img.evaluate((el) => el.style.left)) !== before, 'dragging did not move the picture')

    await dialog.screenshot({ path: join(out, 'picture-editor.png') })
    // Back to the whole height of the picture, then save.
    await dialog.getByRole('button', { name: 'Reset' }).click()
    assert(!(await dialog.getByText('This crop may look blurry').isVisible()), 'the warning stayed after reset')
    await dialog.getByRole('button', { name: 'Save picture' }).click()
    await ap.getByText('Picture saved.').waitFor()
    const up = (await state()).lastUpload
    assert(up && up.kind === 'image' && up.contentType === 'image/png', `unexpected upload ${JSON.stringify(up)}`)
    // A PNG's width and height are at bytes 16 to 23: the saved picture is the 400-pixel square.
    const head = Buffer.from(up.head, 'base64')
    assert(head.readUInt32BE(16) === 400 && head.readUInt32BE(20) === 400, `saved ${head.readUInt32BE(16)}x${head.readUInt32BE(20)}, want 400x400`)
    await ap.screenshot({ path: join(out, 'artist-picture.png'), fullPage: true })
  })

  await step('artist: crop release artwork to a square with square previews before it uploads', async () => {
    await ap.goto('/artist/releases')
    await ap.getByRole('link', { name: 'Smoke Test EP' }).first().click()
    await ap.getByRole('heading', { level: 1, name: 'Smoke Test EP' }).waitFor()
    const bytes = (await state()).uploadsBytes
    await ap.getByLabel(/at least 1400 pixels on its shorter side/).setInputFiles(join(root, 'e2e', 'fixtures', 'wide.png'))
    const dialog = ap.getByRole('dialog', { name: 'Crop your artwork' })
    await dialog.getByText('Release page').waitFor()
    for (const label of ['Release page', 'Lists', 'Player']) assert(await dialog.getByText(label, { exact: true }).isVisible(), `no ${label} preview`)
    assert((await dialog.locator('.picture-frame-guide').count()) === 0, 'artwork has no round previews, so no circle guide')
    // The fixture is 400 pixels tall, below the 1400 artwork asks for.
    await dialog.getByText('This crop may look blurry').waitFor()
    assert((await state()).uploadsBytes === bytes, 'the artwork was uploaded before it was cropped')
    await dialog.getByRole('button', { name: 'Save picture' }).click()
    await ap.getByText('Artwork saved.').waitFor()
    const up = (await state()).lastUpload
    assert(up && up.kind === 'artwork' && up.contentType === 'image/png', `unexpected upload ${JSON.stringify(up)}`)
    const head = Buffer.from(up.head, 'base64')
    assert(head.readUInt32BE(16) === 400 && head.readUInt32BE(20) === 400, `saved ${head.readUInt32BE(16)}x${head.readUInt32BE(20)}, want 400x400`)
  })
  await step('artist: a track gets its own artwork through the crop editor, then goes back to the release artwork', async () => {
    // Still on the Smoke Test EP page from the step before.
    await ap.getByLabel(/Add artwork for “Harbour Lights”/).setInputFiles(join(root, 'e2e', 'fixtures', 'wide.png'))
    const dialog = ap.getByRole('dialog', { name: 'Artwork for “Harbour Lights”' })
    for (const label of ['Track', 'Lists', 'Player']) await dialog.getByText(label, { exact: true }).waitFor()
    await dialog.getByRole('button', { name: 'Save picture' }).click()
    await ap.getByText('Artwork saved for “Harbour Lights”').first().waitFor()
    const own = ap.getByAltText('Artwork for Harbour Lights')
    await own.waitFor()
    await ap.locator('.item-card').filter({ hasText: 'Harbour Lights' }).first().screenshot({ path: join(out, 'track-artwork.png') })
    assert((await own.getAttribute('src')) !== (await ap.getByAltText('Current artwork').getAttribute('src')), 'the track shows the release artwork, not its own')
    const up = (await state()).lastUpload
    assert(up && up.kind === 'artwork' && up.size > 0, `unexpected upload ${JSON.stringify(up)}`)
    await ap.getByRole('button', { name: 'Use release artwork' }).click()
    await ap.getByAltText('Release artwork shown for Harbour Lights').waitFor()
    await ap.getByLabel(/Add artwork for “Harbour Lights”/).waitFor()
  })
  await step('artist: write lyrics, sync them by tapping along to the track, and save', async () => {
    await ap.getByRole('button', { name: 'Add lyrics for Harbour Lights' }).click()
    const dialog = ap.getByRole('dialog', { name: 'Lyrics for “Harbour Lights”' })
    await dialog.getByLabel('Lyrics', { exact: true }).fill('[Intro]\nFirst light on the water\n\nSecond line, sung later')
    await dialog.getByText('0 of 2 lines have a time.').waitFor()
    await dialog.getByRole('button', { name: 'Sync to the music', exact: true }).click()
    // The [Intro] label needs no time: it has no time box and Next line skips it.
    await dialog.locator('.lyrics-sync .lyrics-section-label', { hasText: 'Intro' }).waitFor()
    assert((await dialog.getByLabel('Time of line 1').count()) === 0, 'the section label has a time box')
    await dialog.getByRole('button', { name: 'Play the track' }).click()
    const next = dialog.getByRole('button', { name: 'Next line' })
    await until(async () => (await next.isEnabled()) && (await dialog.getByLabel('Position').textContent()) !== '0:00.00', 'the track to start playing', 15_000)
    await next.click()
    await sleep(1200)
    await next.click()
    await dialog.getByRole('button', { name: 'All lines synced' }).waitFor()
    await dialog.getByText('2 of 2 lines have a time.').waitFor()
    const [t1, t2] = await Promise.all([2, 4].map((n) => dialog.getByLabel(`Time of line ${n}`).inputValue()))
    assert(t1 && t2 && t1 < t2, `times were ${t1} and ${t2}`)
    await dialog.screenshot({ path: join(out, 'lyrics-sync.png') })
    // A time typed out of order is refused before it can be saved.
    await dialog.getByLabel('Time of line 4').fill('0:00.00')
    await dialog.getByLabel('Time of line 4').press('Enter')
    await dialog.getByText('Line 4 starts before the line above it').waitFor()
    assert(await dialog.getByRole('button', { name: 'Save lyrics' }).isDisabled(), 'out-of-order times could be saved')
    await dialog.getByLabel('Time of line 4').fill(t2)
    await dialog.getByLabel('Time of line 4').press('Enter')
    await dialog.getByRole('button', { name: 'Save lyrics' }).click()
    await ap.getByText('Synced lyrics saved for “Harbour Lights”').first().waitFor()
    await ap.getByRole('button', { name: 'Edit lyrics for Harbour Lights' }).waitFor()
    // The player now offers the lyrics of the playing track.
    await ap.getByRole('button', { name: 'Lyrics', exact: true }).click()
    await ap.getByRole('region', { name: 'Lyrics of Harbour Lights' }).getByRole('button', { name: 'Second line, sung later' }).waitFor()
    await ap.getByRole('button', { name: 'Pause', exact: true }).click()
  })
  await step('artist: automatic sync suggests times, marks the doubtful line, and the artist checks it before saving', async () => {
    await ap.getByRole('button', { name: 'Close lyrics' }).click()
    await ap.getByRole('button', { name: 'Edit lyrics for Harbour Lights' }).click()
    const dialog = ap.getByRole('dialog', { name: 'Lyrics for “Harbour Lights”' })
    await dialog.getByRole('button', { name: 'Sync to the music', exact: true }).click()
    await dialog.getByRole('button', { name: 'Sync automatically' }).click()
    await dialog.getByText('Listening to the track…').waitFor()
    await dialog.getByText('Suggested times are ready:').waitFor({ timeout: 15_000 })
    await dialog.getByRole('button', { name: 'Use the suggested times' }).click()
    await dialog.getByText('Suggested times are in use: 2 of 2 lines found.').waitFor()
    const check = dialog.getByRole('button', { name: /Second line, sung later.*time needs checking/ })
    await check.waitFor()
    await dialog.getByText('Check 1 line marked “Check”').waitFor()
    await dialog.screenshot({ path: join(out, 'lyrics-autosync.png') })
    const [t1, t3] = await Promise.all([2, 4].map((n) => dialog.getByLabel(`Time of line ${n}`).inputValue()))
    assert(t1 && t3 && t1 < t3, `suggested times were ${t1} and ${t3}`)
    // Setting the doubtful line's time clears its mark.
    await dialog.getByLabel('Time of line 4').fill('0:20.00')
    await dialog.getByLabel('Time of line 4').press('Enter')
    await check.waitFor({ state: 'detached' })
    assert((await dialog.getByText('Check 1 line marked “Check”').count()) === 0, 'the notice stayed after the line was checked')
    await dialog.getByRole('button', { name: 'Save lyrics' }).click()
    await ap.getByText('Synced lyrics saved for “Harbour Lights”').first().waitFor()
    // Reopening picks up the finished request, still matching the saved words.
    await ap.getByRole('button', { name: 'Edit lyrics for Harbour Lights' }).click()
    await dialog.getByRole('button', { name: 'Sync to the music', exact: true }).click()
    await dialog.getByText('Suggested times are ready:').waitFor()
    await dialog.getByRole('button', { name: 'Cancel' }).click()
  })
  await step('artist: remove lines while syncing; the others keep their times', async () => {
    await ap.getByRole('button', { name: 'Edit lyrics for Harbour Lights' }).click()
    const dialog = ap.getByRole('dialog', { name: 'Lyrics for “Harbour Lights”' })
    await dialog.getByRole('button', { name: 'Sync to the music', exact: true }).click()
    const firstTime = await dialog.getByLabel('Time of line 2').inputValue()
    assert(firstTime, 'the first sung line has no time to keep')
    // [Intro] is line 1; removing it moves the first sung line up with its time.
    await dialog.getByRole('button', { name: 'Remove line 1' }).click()
    await until(async () => (await dialog.getByLabel('Time of line 1').count()) === 1, 'the first sung line to move up')
    assert((await dialog.getByLabel('Time of line 1').inputValue()) === firstTime, 'the remaining line lost its time')
    assert((await dialog.locator('.lyrics-sync .lyrics-section').count()) === 0, 'the section label is still there')
    // Removing the last line also tidies away the gap left at the end.
    await dialog.getByRole('button', { name: 'Remove line 3' }).click()
    await dialog.getByText('1 of 1 lines have a time.').waitFor()
    assert((await dialog.locator('.lyrics-sync .lyrics-gap').count()) === 0, 'a gap was left at the end')
    await dialog.getByRole('button', { name: 'Cancel' }).click()
    await dialog.waitFor({ state: 'detached' })
  })
  await step('artist: with long lyrics in a short window, Save stays in view; choosing “Check” accepts the time', async () => {
    const size = ap.viewportSize()
    await ap.setViewportSize({ width: 1280, height: 640 })
    await ap.getByRole('button', { name: 'Edit lyrics for Harbour Lights' }).click()
    const dialog = ap.getByRole('dialog', { name: 'Lyrics for “Harbour Lights”' })
    const long = Array.from({ length: 30 }, (_, k) => `Line number ${k + 1} of a long song`).join('\n')
    await dialog.getByLabel('Lyrics', { exact: true }).fill(long)
    await dialog.getByRole('button', { name: 'Sync to the music', exact: true }).click()
    await dialog.getByRole('button', { name: /^Sync automatically/ }).click()
    await dialog.getByRole('button', { name: 'Use the suggested times' }).click({ timeout: 15_000 })
    await dialog.getByText('Check 1 line marked “Check”').waitFor()
    // The title and the whole footer are on screen; only the list of lines scrolls.
    // In the window and not clipped or covered: what is at its centre is the element itself.
    const inView = async (what, loc) => {
      const box = await loc.boundingBox()
      assert(box && box.y >= 0 && box.y + box.height <= 640, `${what} is outside the window: ${JSON.stringify(box)}`)
      const hit = await loc.evaluate((el) => {
        const r = el.getBoundingClientRect()
        const top = document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2)
        return !!top && (el === top || el.contains(top))
      })
      assert(hit, `${what} is clipped or covered`)
    }
    await inView('the title', dialog.getByText('Lyrics for “Harbour Lights”').first())
    for (const name of ['Save lyrics', 'Cancel']) await inView(name, dialog.getByRole('button', { name }))
    await ap.setViewportSize({ width: 1280, height: 800 })
    await dialog.screenshot({ path: join(out, 'lyrics-long-800.png') })
    await ap.setViewportSize({ width: 1280, height: 640 })
    await dialog.screenshot({ path: join(out, 'lyrics-long.png') })
    // Scrolled to the last line, the tap controls are still in view.
    await dialog.getByLabel('Time of line 30').scrollIntoViewIfNeeded()
    await inView('Play', dialog.getByRole('button', { name: 'Play', exact: true }))
    for (const name of ['Save lyrics', 'Cancel']) await inView(name, dialog.getByRole('button', { name }))
    await ap.screenshot({ path: join(out, 'lyrics-long-scrolled.png') })
    // Line 30 is the doubtful one in the mock; accepting keeps its time and clears the mark.
    const time = await dialog.getByLabel('Time of line 30').inputValue()
    await dialog.getByRole('button', { name: 'Accept the suggested time for line 30' }).click()
    await dialog.getByRole('button', { name: 'Accept the suggested time for line 30' }).waitFor({ state: 'detached' })
    assert((await dialog.getByLabel('Time of line 30').inputValue()) === time && time !== '', 'accepting changed the time')
    assert((await dialog.getByText('Check 1 line marked “Check”').count()) === 0, 'the notice stayed after accepting')
    await dialog.getByRole('button', { name: 'Cancel' }).click()
    await dialog.waitFor({ state: 'detached' })
    if (size) await ap.setViewportSize(size)
  })
  await artistCtx.close()

  // ---- Twitch subscribers without a membership ----
  const twCtx = await newContext()
  const tw = await twCtx.newPage()
  await step('Twitch subscriber: home lists the artists; their tier plays in full, a higher tier or members only plays the preview', async () => {
    await signIn(tw, 'twitch@mock.test', '/browse')
    const heading = tw.getByRole('heading', { name: 'Artists you subscribe to on Twitch' })
    await heading.waitFor()
    const section = tw.locator('section', { has: heading })
    await section.getByRole('link', { name: 'Inès Moreau' }).waitFor()
    await section.getByRole('link', { name: 'Harbour Lights' }).waitFor()
    await section.getByRole('button', { name: 'Check again' }).click()
    await section.getByText(/Checked /).waitFor()
    await tw.screenshot({ path: join(out, 'twitch-home.png'), fullPage: true })
    // Harbour Lights EP uses the artist's default, Tier 2: the listener's tier.
    const before = (await state()).grants
    await tw.goto('/releases/r1000000-0000-4000-8000-000000000002')
    await tw.getByRole('button', { name: 'Play Lamp Room', exact: true }).click()
    await until(async () => (await state()).grants === before + 1, 'a play grant for the Twitch subscriber')
    await until(() => tw.evaluate(() => document.querySelector('.play-button')?.getAttribute('aria-label') === 'Pause'), 'full playback to start')
    assert((await tw.locator('.player .chip').count()) === 0, 'Twitch subscriber playback must not be a preview')
    // Low Tide Radio now asks for Tier 3.
    await tw.goto('/releases/r1000000-0000-4000-8000-000000000001')
    await tw.getByRole('button', { name: 'Play Slipway', exact: true }).click()
    await tw.locator('.player .chip', { hasText: 'Preview' }).waitFor()
    await tw.locator('.player-notice', { hasText: 'Join' }).waitFor()
    // Orage is for members only.
    await tw.goto('/releases/r1000000-0000-4000-8000-000000000004')
    await tw.getByRole('button', { name: /Orage/ }).first().click()
    await tw.locator('.player .chip', { hasText: 'Preview' }).waitFor()
    assert((await state()).grants === before + 1, 'a release the subscription does not unlock got a play grant')
  })
  await twCtx.close()
  await step('Twitch linked before subscriber access: the account page offers to link it again, then home lists the artists', async () => {
    const oc = await newContext()
    const op = await oc.newPage()
    await signIn(op, 'oldtwitch@mock.test', '/account')
    await op.getByText('Let us check your Twitch subscriptions').waitFor()
    await op.screenshot({ path: join(out, 'account-twitch.png'), fullPage: true })
    await op.goto('/browse')
    await op.getByRole('heading', { name: 'Recent releases' }).waitFor()
    assert((await op.getByRole('heading', { name: 'Artists you subscribe to on Twitch' }).count()) === 0, 'home shows Twitch artists without the permission')
    await op.goto('/account')
    await op.getByRole('link', { name: 'Link Twitch again' }).click()
    await op.waitForURL((u) => u.pathname === '/account')
    await op.getByRole('button', { name: 'Remove Twitch' }).waitFor()
    assert((await op.getByText('Let us check your Twitch subscriptions').count()) === 0, 'the permission notice stays after linking again')
    await op.goto('/browse')
    await op.getByRole('heading', { name: 'Artists you subscribe to on Twitch' }).waitFor()
    await oc.close()
  })

  // ---- Patrons without a membership ----
  const paCtx = await newContext()
  const pa = await paCtx.newPage()
  await step('patron: home lists the artists; a high enough pledge plays in full, a higher amount or members only plays the preview', async () => {
    await signIn(pa, 'patron@mock.test', '/browse')
    const heading = pa.getByRole('heading', { name: 'Artists you support on Patreon' })
    await heading.waitFor()
    const section = pa.locator('section', { has: heading })
    await section.getByRole('link', { name: 'Inès Moreau' }).waitFor()
    await section.getByRole('link', { name: 'Harbour Lights' }).waitFor()
    await section.getByRole('button', { name: 'Check again' }).click()
    await section.getByText(/Checked /).waitFor()
    await pa.screenshot({ path: join(out, 'patreon-home.png'), fullPage: true })
    // Harbour Lights EP uses the artist's rule, the Crew tier ($5.00): the listener pledges $5.00.
    const before = (await state()).grants
    await pa.goto('/releases/r1000000-0000-4000-8000-000000000002')
    await pa.getByRole('button', { name: 'Play Lamp Room', exact: true }).click()
    await until(async () => (await state()).grants === before + 1, 'a play grant for the patron')
    await until(() => pa.evaluate(() => document.querySelector('.play-button')?.getAttribute('aria-label') === 'Pause'), 'full playback to start')
    assert((await pa.locator('.player .chip').count()) === 0, 'patron playback must not be a preview')
    // Low Tide Radio now asks for the Captain tier ($10.00).
    await pa.goto('/releases/r1000000-0000-4000-8000-000000000001')
    await pa.getByRole('button', { name: 'Play Slipway', exact: true }).click()
    await pa.locator('.player .chip', { hasText: 'Preview' }).waitFor()
    await pa.locator('.player-notice', { hasText: 'Join' }).waitFor()
    // Orage is for members only.
    await pa.goto('/releases/r1000000-0000-4000-8000-000000000004')
    await pa.getByRole('button', { name: /Orage/ }).first().click()
    await pa.locator('.player .chip', { hasText: 'Preview' }).waitFor()
    assert((await state()).grants === before + 1, 'a release the pledge does not unlock got a play grant')
  })
  await paCtx.close()
  await step('Patreon without permission: the account page offers to link it again; Patreon can always be removed', async () => {
    const oc = await newContext()
    const op = await oc.newPage()
    await signIn(op, 'oldpatron@mock.test', '/account')
    await op.getByText('Let us check your Patreon memberships').waitFor()
    await op.getByText('for patron access, not for signing in').waitFor()
    await op.screenshot({ path: join(out, 'account-patreon.png'), fullPage: true })
    await op.goto('/browse')
    await op.getByRole('heading', { name: 'Recent releases' }).waitFor()
    assert((await op.getByRole('heading', { name: 'Artists you support on Patreon' }).count()) === 0, 'home shows Patreon artists without the permission')
    await op.goto('/account')
    await op.getByRole('link', { name: 'Link Patreon again' }).click()
    await op.waitForURL((u) => u.pathname === '/account')
    await op.getByRole('button', { name: 'Remove Patreon' }).waitFor()
    assert((await op.getByText('Let us check your Patreon memberships').count()) === 0, 'the permission notice stays after linking again')
    await op.goto('/browse')
    await op.getByRole('heading', { name: 'Artists you support on Patreon' }).waitFor()
    // Email is the only way to sign in, so it cannot be removed; Patreon still can.
    await op.goto('/account')
    assert(await op.getByRole('button', { name: 'Remove Email link' }).isDisabled(), 'the only way to sign in can be removed')
    await op.getByText('Email link is your only way to sign in').waitFor()
    await op.getByRole('button', { name: 'Remove Patreon' }).click()
    await op.getByText('Artists you support on Patreon will no longer unlock their music for you.').waitFor()
    await op.getByRole('button', { name: 'Remove', exact: true }).click()
    await op.getByText('Patreon removed').first().waitFor()
    await op.getByRole('link', { name: 'Link Patreon' }).waitFor()
    await oc.close()
  })

  // ---- Admin ----
  const adminCtx = await newContext()
  const dp = await adminCtx.newPage()
  await step('admin: takedown queue, fraud flags, months, reconcile, audit log', async () => {
    await signIn(dp, 'admin@mock.test', '/admin/takedowns')
    await dp.getByRole('button', { name: 'Remove track' }).first().click()
    await dp.getByLabel('Note').fill('Valid notice.')
    await dp.getByRole('button', { name: 'Remove', exact: true }).click()
    await dp.getByRole('heading', { name: 'Remove track' }).waitFor({ state: 'detached' })
    await dp.getByText('Counter-noticed', { exact: true }).first().click()
    await dp.getByRole('button', { name: 'Restore track' }).waitFor()
    await dp.screenshot({ path: join(out, 'admin-takedowns.png'), fullPage: true })
    await dp.getByRole('link', { name: 'Fraud flags' }).click()
    await dp.getByRole('button', { name: 'Clear', exact: true }).first().click()
    await dp.getByRole('button', { name: 'Clear flag' }).click()
    await until(async () => (await dp.getByRole('button', { name: 'Clear', exact: true }).count()) === 1, 'the flag to leave the open list')
    await dp.getByRole('link', { name: 'Months' }).click()
    await dp.getByRole('button', { name: /^Run / }).first().click()
    await dp.getByRole('button', { name: 'Run payouts' }).click()
    await dp.getByText('Queued', { exact: true }).waitFor()
    await dp.getByRole('button', { name: 'Reconcile with payment provider' }).click()
    await dp.getByText('Reconcile queued').first().waitFor()
    await dp.getByRole('link', { name: 'Payouts' }).click()
    await dp.getByText('1 payout needs review').waitFor()
    await dp.getByRole('button', { name: 'Settle payout to Harbour Lights' }).click()
    await dp.getByRole('button', { name: 'Mark as paid' }).click()
    await dp.getByText('Enter the transfer ID.').first().waitFor()
    await dp.getByLabel('Transfer ID').fill('tr_mock_0002')
    await dp.getByRole('button', { name: 'Mark as paid' }).click()
    await dp.getByText('1 payout needs review').waitFor({ state: 'detached' })
    await dp.getByRole('link', { name: 'Audit log' }).click()
    await dp.getByText('takedown.remove').first().waitFor()
    await dp.goto('/artist')
    await dp.waitForURL(/\/artist\/start/)
  })
  await adminCtx.close()

  // ---- Dark mode and a phone-sized screen ----
  await step('dark mode and a narrow screen render', async () => {
    const dark = await newContext({ colorScheme: 'dark', viewport: { width: 390, height: 800 } })
    const d = await dark.newPage()
    await d.goto('/releases/r1000000-0000-4000-8000-000000000001')
    await d.getByRole('heading', { level: 1, name: 'Low Tide Radio' }).waitFor()
    await d.getByRole('button', { name: 'Play preview of Slipway' }).click()
    await d.locator('.player').waitFor()
    const bg = await d.evaluate(() => getComputedStyle(document.body).backgroundColor)
    const [r, g, b] = bg.match(/\d+/g).map(Number)
    assert(r + g + b < 200, `dark mode background is ${bg}`)
    const overflow = await d.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)
    assert(overflow <= 1, `page overflows sideways by ${overflow}px on a phone`)
    await d.screenshot({ path: join(out, 'dark-mobile.png'), fullPage: false })
    await dark.close()
  })

  await step('no console errors or uncaught exceptions', async () => {
    // Expected noise: the browser logs failed requests that the tests cause on purpose.
    // The 502 on the artist profile is the Patreon tiers call the unreachable-Patreon step answers on purpose.
    const real = consoleErrors.filter(
      (e) => !/Failed to load resource: the server responded with a status of (401|402|403|404|409|422)/.test(e) && !/^\/artist\/profile: Failed to load resource: the server responded with a status of 502/.test(e),
    )
    assert(real.length === 0, `${real.length} console errors:\n${real.slice(0, 10).join('\n')}`)
  })
  const s = await state()
  assert(s.csrfRejected === 0, `${s.csrfRejected} writes went out without X-Requested-With`)
} catch (e) {
  failed++
  console.error(e)
  console.error(serverLog.slice(-2000))
} finally {
  await browser?.close().catch(() => undefined)
  stopServer()
}

console.log('\n' + results.join('\n'))
console.log(failed ? `\n${failed} failed` : '\nall passed')
process.exit(failed ? 1 : 0)

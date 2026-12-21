import { describe, expect, it, vi } from 'vitest'
import { ApiError, buildUrl, createApi, isApiError, oauthStartUrl, safeNext } from './client'

type Call = { url: string; init: RequestInit }

function fake(...responses: (Response | Error)[]) {
  const calls: Call[] = []
  const fetch = vi.fn(async (url: string, init: RequestInit) => {
    calls.push({ url, init })
    const next = responses.shift()
    if (!next) throw new Error('no more fake responses')
    if (next instanceof Error) throw next
    return next
  })
  return { fetch, calls }
}
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
const headers = (c: Call) => c.init.headers as Record<string, string>

describe('api client', () => {
  it('reads without the write header and with same-origin credentials', async () => {
    const f = fake(json(200, { user: null }))
    const api = createApi({ fetch: f.fetch })
    await expect(api.me()).resolves.toEqual({ user: null })
    expect(f.calls[0]!.url).toBe('/api/me')
    expect(f.calls[0]!.init.method).toBe('GET')
    expect(f.calls[0]!.init.credentials).toBe('same-origin')
    expect(headers(f.calls[0]!)['X-Requested-With']).toBeUndefined()
    expect(f.calls[0]!.init.body).toBeUndefined()
  })

  it.each([
    ['POST', (api: ReturnType<typeof createApi>) => api.emailStart({ email: 'a@b.c', next: '/x' }), '/api/auth/email/start'],
    ['PATCH', (api: ReturnType<typeof createApi>) => api.updateMe({ displayName: 'N' }), '/api/me'],
    ['DELETE', (api: ReturnType<typeof createApi>) => api.deleteTrack('t 1'), '/api/artist/tracks/t%201'],
  ])('sends X-Requested-With: radio on %s', async (method, call, url) => {
    const f = fake(new Response(null, { status: 204 }))
    await call(createApi({ fetch: f.fetch }))
    expect(f.calls[0]!.url).toBe(url)
    expect(f.calls[0]!.init.method).toBe(method)
    expect(headers(f.calls[0]!)['X-Requested-With']).toBe('radio')
  })

  it('sends JSON bodies and returns nothing for 202 and 204', async () => {
    const f = fake(new Response(null, { status: 202 }))
    const api = createApi({ fetch: f.fetch })
    await expect(api.submitTakedown({ trackId: 't', claimantName: 'n', claimantEmail: 'e@x.y', noticeText: 'text', swornStatement: true })).resolves.toBeUndefined()
    expect(headers(f.calls[0]!)['Content-Type']).toBe('application/json')
    expect(JSON.parse(f.calls[0]!.init.body as string)).toMatchObject({ trackId: 't', swornStatement: true })
  })

  it('accepts a heartbeat answer with an empty body', async () => {
    const f = fake(new Response('', { status: 200 }), json(200, { token: 'new', expiresAt: 'later' }))
    const api = createApi({ fetch: f.fetch })
    await expect(api.heartbeat('s1', { positionMs: 1, segment: 0 })).resolves.toBeUndefined()
    await expect(api.heartbeat('s1', { positionMs: 2, segment: 1 })).resolves.toEqual({ token: 'new', expiresAt: 'later' })
    expect(f.calls[1]!.url).toBe('/api/play/sessions/s1/heartbeat')
  })

  it('builds query strings and leaves out empty values', async () => {
    expect(buildUrl('/api/artists', { q: 'a b', cursor: undefined, limit: 24, x: '' })).toBe('/api/artists?q=a+b&limit=24')
    const f = fake(json(200, { items: [], next: '' }))
    await createApi({ fetch: f.fetch }).allocations('2026-11')
    expect(f.calls[0]!.url).toBe('/api/me/allocations?month=2026-11')
  })

  it.each([
    [401, 'unauthenticated'],
    [402, 'membership_required'],
    [403, 'confirmation_required'],
    [404, 'not_found'],
    [409, 'conflict'],
    [422, 'invalid'],
    [429, 'rate_limited'],
    [503, 'billing_unconfigured'],
  ])('turns a %i error body into an ApiError with code %s', async (status, code) => {
    const f = fake(json(status, { error: { code, message: 'because' } }))
    const err = await createApi({ fetch: f.fetch }).portal().catch((e: unknown) => e)
    expect(err).toBeInstanceOf(ApiError)
    expect(err).toMatchObject({ status, code, message: 'because' })
    expect(isApiError(err, code)).toBe(true)
  })

  it('falls back to the status when the error body is not JSON', async () => {
    const f = fake(new Response('<html>bad gateway</html>', { status: 402 }))
    const err = await createApi({ fetch: f.fetch }).play('t').catch((e: unknown) => e)
    expect(err).toMatchObject({ status: 402, code: 'membership_required' })
  })

  it('reports a network failure as status 0', async () => {
    const f = fake(new TypeError('Failed to fetch'))
    const err = await createApi({ fetch: f.fetch }).site().catch((e: unknown) => e)
    expect(err).toMatchObject({ status: 0, code: 'network' })
  })

  it('ends a play session with keepalive when asked', async () => {
    const f = fake(new Response(null, { status: 204 }))
    await createApi({ fetch: f.fetch }).endSession('s1', { keepalive: true })
    expect(f.calls[0]!.url).toBe('/api/play/sessions/s1/end')
    expect(f.calls[0]!.init.keepalive).toBe(true)
    expect(headers(f.calls[0]!)['X-Requested-With']).toBe('radio')
  })

  describe('fresh confirmation', () => {
    const needsConfirm = () => json(403, { error: { code: 'confirmation_required', message: 'confirm first' } })

    it('runs the handler and retries the request once', async () => {
      const f = fake(needsConfirm(), new Response(null, { status: 204 }))
      const handler = vi.fn(async () => undefined)
      const api = createApi({ fetch: f.fetch, onConfirmationRequired: handler })
      await expect(api.deleteMe()).resolves.toBeUndefined()
      expect(handler).toHaveBeenCalledTimes(1)
      expect(f.calls.map((c) => `${c.init.method} ${c.url}`)).toEqual(['DELETE /api/me', 'DELETE /api/me'])
    })

    it('fails with the original error when the person cancels', async () => {
      const f = fake(needsConfirm())
      const api = createApi({ fetch: f.fetch })
      api.setConfirmationHandler(async () => {
        throw new Error('Cancelled')
      })
      await expect(api.changeEmail('n@x.y')).rejects.toMatchObject({ code: 'confirmation_required' })
      expect(f.calls).toHaveLength(1)
    })

    it('does not loop when the retry is refused again', async () => {
      const f = fake(needsConfirm(), needsConfirm())
      const handler = vi.fn(async () => undefined)
      const api = createApi({ fetch: f.fetch, onConfirmationRequired: handler })
      await expect(api.deleteRelease('r1')).rejects.toMatchObject({ code: 'confirmation_required' })
      expect(handler).toHaveBeenCalledTimes(1)
      expect(f.calls).toHaveLength(2)
    })

    it('leaves a plain 403 forbidden alone', async () => {
      const f = fake(json(403, { error: { code: 'forbidden', message: 'no' } }))
      const handler = vi.fn(async () => undefined)
      await expect(createApi({ fetch: f.fetch, onConfirmationRequired: handler }).audit()).rejects.toMatchObject({ code: 'forbidden' })
      expect(handler).not.toHaveBeenCalled()
    })
  })

  it('builds sign-in start addresses', () => {
    expect(oauthStartUrl('google', { next: '/membership' })).toBe('/api/auth/oauth/google/start?next=%2Fmembership')
    expect(oauthStartUrl('discord', { next: '/account', link: true })).toBe('/api/auth/oauth/discord/start?next=%2Faccount&link=1')
  })

  it('only accepts same-site paths as the place to go after sign-in', () => {
    expect(safeNext('/artist?month=2026-11')).toBe('/artist?month=2026-11')
    expect(safeNext(null)).toBe('/browse')
    expect(safeNext('https://evil.test/')).toBe('/browse')
    expect(safeNext('//evil.test/')).toBe('/browse')
    expect(safeNext('/\\evil.test')).toBe('/browse')
  })
})

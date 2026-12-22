import { describe, expect, it } from 'vitest'
import type { Site } from '../api/types'
import { applyBranding } from './site'

const site = { name: 'Site', accentColor: '#3b6fd4', iconUrl: '' } as Site

describe('applyBranding', () => {
  it('sets the theme colour to the accent, once', () => {
    const doc = document.implementation.createHTMLDocument('Loading…')
    applyBranding(site, doc)
    applyBranding({ ...site, accentColor: '#aa0000' }, doc)
    const metas = doc.querySelectorAll<HTMLMetaElement>('meta[name="theme-color"]')
    expect(metas).toHaveLength(1)
    expect(metas[0]!.content).toBe('#aa0000')
    expect(doc.title).toBe('Site')
  })

  it('leaves the theme colour alone when the accent is not a colour', () => {
    const doc = document.implementation.createHTMLDocument('Loading…')
    applyBranding({ ...site, accentColor: 'red; x' }, doc)
    expect(doc.querySelector('meta[name="theme-color"]')).toBeNull()
  })
})

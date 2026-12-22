import { describe, expect, it } from 'vitest'
import { barcodeKind, cleanISRC, cleanUPC, formatISRC, isBlank } from './identifiers'

// The same cases as internal/catalog/identifiers_test.go.
describe('cleanISRC', () => {
  it('accepts dashes, spaces and any case', () => {
    expect(cleanISRC('US-S1Z-99-00001')).toEqual({ ok: true, value: 'USS1Z9900001' })
    expect(cleanISRC('gbaye 06 00012')).toEqual({ ok: true, value: 'GBAYE0600012' })
    expect(cleanISRC('QZDA52412345')).toEqual({ ok: true, value: 'QZDA52412345' })
  })
  it('refuses the wrong shape', () => {
    for (const s of ['', 'US-S1Z-99-0001', 'U1-S1Z-99-00001', 'US-S1Z-9A-00001', 'USS1Z99000011']) {
      expect(cleanISRC(s), s).toEqual({ ok: false, problem: 'format' })
    }
  })
  it('refuses letters outside A to Z', () => {
    expect(cleanISRC('ÉS-S1Z-99-00001').ok).toBe(false)
  })
})

describe('formatISRC', () => {
  it('puts the dashes back', () => {
    expect(formatISRC('USS1Z9900001')).toBe('US-S1Z-99-00001')
  })
  it('leaves anything else alone', () => {
    expect(formatISRC('')).toBe('')
    expect(formatISRC('US-S1Z-99-00001')).toBe('US-S1Z-99-00001')
  })
})

describe('cleanUPC', () => {
  // 036000291452 is the usual UPC-A example; 4006381333931 an EAN-13.
  it('accepts a UPC-A or EAN-13 with a good check digit', () => {
    expect(cleanUPC('036000291452')).toEqual({ ok: true, value: '036000291452' })
    expect(cleanUPC('0 36000 29145 2')).toEqual({ ok: true, value: '036000291452' })
    expect(cleanUPC('4006381333931')).toEqual({ ok: true, value: '4006381333931' })
  })
  it('refuses a wrong check digit', () => {
    expect(cleanUPC('036000291453')).toEqual({ ok: false, problem: 'check_digit' })
    expect(cleanUPC('4006381333932')).toEqual({ ok: false, problem: 'check_digit' })
  })
  it('refuses the wrong length or a letter', () => {
    expect(cleanUPC('12345')).toEqual({ ok: false, problem: 'format' })
    expect(cleanUPC('03600029145X')).toEqual({ ok: false, problem: 'format' })
  })
})

describe('helpers', () => {
  it('treats separators alone as blank', () => {
    expect(isBlank(' - ')).toBe(true)
    expect(isBlank('0')).toBe(false)
  })
  it('names the barcode by its length', () => {
    expect(barcodeKind('036000291452')).toBe('UPC')
    expect(barcodeKind('4006381333931')).toBe('EAN')
  })
})

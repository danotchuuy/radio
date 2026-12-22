// Standard recording and product identifiers, checked the same way as internal/catalog/identifiers.go
// so the artist hears about a typo before the server does. Both are optional.

/** A cleaned identifier, or why it was refused: the wrong shape, or (for a UPC) a wrong check digit. */
export type Cleaned = { ok: true; value: string } | { ok: false; problem: 'format' | 'check_digit' }

/** Drops the dashes and white space people copy along with a code. */
const strip = (s: string) => s.replace(/[-\s]/g, '')

/**
 * An International Standard Recording Code with or without dashes or spaces (CC-XXX-YY-NNNNN), in
 * any case, as the 12 characters the server stores: a two-letter country code, three letters or
 * digits for the registrant, two digits for the year and five for the recording.
 */
export function cleanISRC(input: string): Cleaned {
  const s = strip(input)
  if (!/^[A-Za-z]{2}[A-Za-z0-9]{3}[0-9]{7}$/.test(s)) return { ok: false, problem: 'format' }
  return { ok: true, value: s.toUpperCase() }
}

/** A stored ISRC as people write it, CC-XXX-YY-NNNNN. Anything that is not 12 characters is left as it is. */
export function formatISRC(isrc: string): string {
  if (isrc.length !== 12) return isrc
  return `${isrc.slice(0, 2)}-${isrc.slice(2, 5)}-${isrc.slice(5, 7)}-${isrc.slice(7)}`
}

/**
 * A 12-digit UPC-A or 13-digit EAN-13 barcode number, with or without spaces or dashes, with its
 * check digit verified: weights 3 and 1 alternate from the right, the check digit weighing 1.
 */
export function cleanUPC(input: string): Cleaned {
  const s = strip(input)
  if (!/^(\d{12}|\d{13})$/.test(s)) return { ok: false, problem: 'format' }
  let sum = 0
  for (let i = 0; i < s.length; i++) sum += Number(s[i]) * ((s.length - 1 - i) % 2 === 1 ? 3 : 1)
  if (sum % 10 !== 0) return { ok: false, problem: 'check_digit' }
  return { ok: true, value: s }
}

/** Whether a field holds nothing but separators: the server clears the identifier then. */
export const isBlank = (input: string) => strip(input) === ''

/** "UPC" for a 12-digit number, "EAN" for a 13-digit one. */
export const barcodeKind = (upc: string) => (upc.length === 13 ? 'EAN' : 'UPC')

/** What to tell the artist about a refused ISRC. */
export const ISRC_PROBLEM = 'An ISRC looks like CC-XXX-YY-NNNNN: two letters for the country, three letters or digits, then seven digits.'

/** What to tell the artist about a refused UPC or EAN. */
export const upcProblem = (problem: 'format' | 'check_digit') =>
  problem === 'format' ? 'Enter the 12 or 13 digits under the release’s barcode.' : 'That number’s check digit is wrong. Look at the number under the barcode again.'

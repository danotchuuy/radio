// @vitest-environment node
import { mkdtempSync, mkdirSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import { FORBIDDEN, scan } from './check-brand.mjs'

const root = fileURLToPath(new URL('..', import.meta.url))

describe('brand check', () => {
  it('finds a working name in any file, in any letter case', () => {
    const dir = mkdtempSync(join(tmpdir(), 'brand-'))
    mkdirSync(join(dir, 'nested'))
    writeFileSync(join(dir, 'nested', 'a.js'), `const x = 1\nconst title = "${FORBIDDEN[0].toUpperCase()}"\n`)
    writeFileSync(join(dir, 'b.html'), `<a href="https://${FORBIDDEN[1]}/x">x</a>`)
    writeFileSync(join(dir, 'clean.txt'), 'nothing here')
    const hits = scan([dir])
    expect(hits).toHaveLength(2)
    expect(hits.find((h) => h.file.endsWith('a.js'))).toMatchObject({ name: FORBIDDEN[0], line: 2 })
  })

  it('passes on the real source tree', () => {
    expect(scan([join(root, 'src'), join(root, 'mock')])).toEqual([])
  })

  it('ignores directories that do not exist yet', () => {
    expect(scan([join(root, 'no-such-dir')])).toEqual([])
  })
})

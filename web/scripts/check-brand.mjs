#!/usr/bin/env node
// Fails when a working site name is found in the source or the build. The site name is
// configuration (GET /api/site), never a literal. See "Site name and branding" in the design.
import { readdirSync, readFileSync, statSync, existsSync } from 'node:fs'
import { join, relative } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'

// Built from pieces so that this file does not contain the names it looks for.
export const FORBIDDEN = [['Trib', 'utary'].join(''), ['example', 'fm'].join('.')]

export function* walk(dir) {
  for (const name of readdirSync(dir)) {
    const path = join(dir, name)
    if (statSync(path).isDirectory()) yield* walk(path)
    else yield path
  }
}

/** Returns one entry per forbidden name per file: { file, name, line }. */
export function scan(dirs, forbidden = FORBIDDEN) {
  const hits = []
  for (const dir of dirs) {
    if (!existsSync(dir)) continue
    for (const file of walk(dir)) {
      const text = readFileSync(file, 'latin1')
      const lower = text.toLowerCase()
      for (const name of forbidden) {
        const at = lower.indexOf(name.toLowerCase())
        if (at >= 0) hits.push({ file, name, line: text.slice(0, at).split('\n').length })
      }
    }
  }
  return hits
}

const root = fileURLToPath(new URL('..', import.meta.url))

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const dirs = ['src', 'dist', 'mock', 'index.html', 'landing.html']
    .map((d) => join(root, d))
    .filter((d) => existsSync(d))
  const files = dirs.filter((d) => !statSync(d).isDirectory())
  const hits = [
    ...scan(dirs.filter((d) => statSync(d).isDirectory())),
    ...files.flatMap((f) => {
      const lower = readFileSync(f, 'latin1').toLowerCase()
      return FORBIDDEN.filter((n) => lower.includes(n.toLowerCase())).map((name) => ({ file: f, name, line: 0 }))
    }),
  ]
  if (hits.length) {
    for (const h of hits) console.error(`brand check: "${h.name}" found in ${relative(root, h.file)}:${h.line}`)
    console.error('The site name must come from /api/site, never from a literal.')
    process.exit(1)
  }
  const built = existsSync(join(root, 'dist', 'index.html'))
  console.log(`brand check: ok (src${built ? ' and dist' : '; dist is not built yet'})`)
}

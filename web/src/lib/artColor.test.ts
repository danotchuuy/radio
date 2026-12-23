import { describe, expect, it } from 'vitest'
import { artStyle } from './artColor'

describe('artStyle', () => {
  it('passes a #rrggbb colour through as --art', () => {
    expect(artStyle('#3a6b8f')).toEqual({ '--art': '#3a6b8f' })
  })
  it('ignores anything else', () => {
    for (const v of [undefined, null, '', 'red', '#fff', '#3a6b8f; color: red', 'url(x)']) expect(artStyle(v)).toBeUndefined()
  })
})

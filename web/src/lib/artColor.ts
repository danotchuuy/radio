import type { CSSProperties } from 'react'

const HEX = /^#[0-9a-f]{6}$/i

/**
 * The style that hands a cover's colour to the theme as `--art` (see theme.css), or undefined
 * when there is none, so the theme's neutral fallbacks apply. Anything but `#rrggbb` is ignored,
 * since the value lands in a style attribute.
 */
export function artStyle(color: string | null | undefined): CSSProperties | undefined {
  return color && HEX.test(color) ? ({ '--art': color } as CSSProperties) : undefined
}

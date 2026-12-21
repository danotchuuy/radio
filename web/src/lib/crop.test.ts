import { describe, expect, it } from 'vitest'
import { clampCrop, initialCrop, MAX_ZOOM, outputSize, outputType, pan, placement, sourceSquare, zoomTo } from './crop'

const wide = { width: 1200, height: 800 }

describe('crop', () => {
  it('starts with the largest centred square', () => {
    expect(sourceSquare(wide, initialCrop(wide))).toEqual({ x: 200, y: 0, size: 800 })
  })

  it('keeps the square inside the image', () => {
    const c = clampCrop(wide, { cx: -500, cy: 9999, zoom: 1 })
    expect(sourceSquare(wide, c)).toEqual({ x: 0, y: 0, size: 800 })
    const far = sourceSquare(wide, { cx: 5000, cy: 400, zoom: 1 })
    expect(far.x + far.size).toBe(1200)
  })

  it('limits the zoom', () => {
    expect(clampCrop(wide, { cx: 600, cy: 400, zoom: 0.2 }).zoom).toBe(1)
    expect(clampCrop(wide, { cx: 600, cy: 400, zoom: 99 }).zoom).toBe(MAX_ZOOM)
  })

  it('pans opposite to the drag, scaled from frame pixels to source pixels', () => {
    // An 800-pixel square shown in a 400-pixel frame: one frame pixel is two source pixels.
    const c = pan(wide, initialCrop(wide), 50, 0, 400)
    expect(c.cx).toBe(500)
    expect(sourceSquare(wide, c).x).toBe(100)
  })

  it('zooms around the centre of the frame', () => {
    const c = zoomTo(wide, initialCrop(wide), 2)
    expect(sourceSquare(wide, c)).toEqual({ x: 400, y: 200, size: 400 })
  })

  it('places the image so a box shows exactly the crop', () => {
    const p = placement(wide, zoomTo(wide, initialCrop(wide), 2), 200)
    // 400 source pixels in a 200-pixel box: half scale.
    expect(p).toEqual({ width: 600, height: 400, left: -200, top: -100 })
  })

  it('never enlarges a small crop when saving, and caps a large one', () => {
    expect(outputSize({ width: 300, height: 300 }, initialCrop({ width: 300, height: 300 }))).toBe(300)
    expect(outputSize({ width: 4000, height: 3000 }, initialCrop({ width: 4000, height: 3000 }))).toBe(1000)
    expect(outputSize({ width: 4000, height: 3000 }, initialCrop({ width: 4000, height: 3000 }), 3000)).toBe(3000)
  })

  it('keeps PNG and turns other formats into JPEG', () => {
    expect(outputType('image/png')).toBe('image/png')
    expect(outputType('image/webp')).toBe('image/jpeg')
    expect(outputType('image/jpeg')).toBe('image/jpeg')
  })
})

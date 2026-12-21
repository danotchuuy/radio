/**
 * Square cropping for pictures: the maths behind the picture editor, kept free of the DOM so it
 * can be tested. A crop is a square of the source image, given by its centre and the zoom.
 * Zoom 1 shows the largest square that fits; zoom 2 shows half of that, and so on.
 */

export type Size = { width: number; height: number }
export type Crop = { cx: number; cy: number; zoom: number }
/** A square of the source image, in source pixels. */
export type SourceSquare = { x: number; y: number; size: number }

export const MIN_ZOOM = 1
export const MAX_ZOOM = 5
/** Longest side of the saved picture. Smaller crops are saved at their own size, not enlarged. */
export const OUTPUT_MAX = 1000
/** Below this many source pixels across, the saved picture will look soft on the artist page. */
export const SOFT_BELOW = 400

const clampNum = (v: number, lo: number, hi: number) => Math.min(hi, Math.max(lo, v))

/** The crop that shows the largest centred square. */
export function initialCrop(img: Size): Crop {
  return { cx: img.width / 2, cy: img.height / 2, zoom: 1 }
}

/** Side of the cropped square, in source pixels. */
export function squareSize(img: Size, zoom: number): number {
  return Math.min(img.width, img.height) / clampNum(zoom, MIN_ZOOM, MAX_ZOOM)
}

/** Keeps the zoom in range and the square inside the image, so the frame is never left empty. */
export function clampCrop(img: Size, c: Crop): Crop {
  const zoom = clampNum(c.zoom, MIN_ZOOM, MAX_ZOOM)
  const half = squareSize(img, zoom) / 2
  return { zoom, cx: clampNum(c.cx, half, img.width - half), cy: clampNum(c.cy, half, img.height - half) }
}

export function sourceSquare(img: Size, c: Crop): SourceSquare {
  const k = clampCrop(img, c)
  const size = squareSize(img, k.zoom)
  return { x: k.cx - size / 2, y: k.cy - size / 2, size }
}

/** Moves the crop by a drag of (dx, dy) pixels in a frame `frame` pixels wide. */
export function pan(img: Size, c: Crop, dx: number, dy: number, frame: number): Crop {
  const perPixel = squareSize(img, c.zoom) / frame
  // Dragging the picture right shows more of its left side.
  return clampCrop(img, { ...c, cx: c.cx - dx * perPixel, cy: c.cy - dy * perPixel })
}

/** Changes the zoom, keeping the centre of the frame where it is. */
export function zoomTo(img: Size, c: Crop, zoom: number): Crop {
  return clampCrop(img, { ...c, zoom })
}

/**
 * How to place the whole image inside a square box `box` pixels wide so the box shows exactly
 * the crop. The same placement serves the editing frame and every preview.
 */
export function placement(img: Size, c: Crop, box: number): { width: number; height: number; left: number; top: number } {
  const s = sourceSquare(img, c)
  const scale = box / s.size
  return { width: img.width * scale, height: img.height * scale, left: -s.x * scale, top: -s.y * scale }
}

/** Pixel size of the saved picture: the crop's own size, capped at `max`. */
export function outputSize(img: Size, c: Crop, max: number = OUTPUT_MAX): number {
  return Math.max(1, Math.round(Math.min(max, sourceSquare(img, c).size)))
}

/** Format to save in: PNG keeps transparency for PNG sources; everything else becomes JPEG. */
export function outputType(sourceType: string): 'image/png' | 'image/jpeg' {
  return sourceType === 'image/png' ? 'image/png' : 'image/jpeg'
}

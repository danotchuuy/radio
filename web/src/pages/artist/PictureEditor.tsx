import { useEffect, useRef, useState, type KeyboardEvent, type PointerEvent } from 'react'
import { clampCrop, initialCrop, MAX_ZOOM, MIN_ZOOM, outputSize, outputType, pan, placement, sourceSquare, SOFT_BELOW, zoomTo, type Crop, type Size } from '../../lib/crop'
import { Button, Notice } from '../../ui'

/** Width of the editing frame, in CSS pixels. */
const FRAME = 280
const MAX_BYTES = 10 * 1024 * 1024

/** Shows the crop in a square box, the way the picture will appear at that size. */
function Preview({ src, img, crop, size, round, label }: { src: string; img: Size; crop: Crop; size: number; round: boolean; label: string }) {
  const p = placement(img, crop, size)
  return (
    <figure className="stack tight" style={{ margin: 0, alignItems: 'center' }}>
      <div
        style={{ width: size, height: size, position: 'relative', overflow: 'hidden', borderRadius: round ? '50%' : 'var(--radius-container)', background: 'var(--color-background-muted)' }}
        aria-hidden="true"
      >
        <img src={src} alt="" draggable={false} style={{ position: 'absolute', maxWidth: 'none', width: p.width, height: p.height, left: p.left, top: p.top }} />
      </div>
      <figcaption className="muted" style={{ fontSize: 13 }}>{label}</figcaption>
    </figure>
  )
}

/** Draws the crop to a square picture file, ready to upload. */
async function render(image: HTMLImageElement, img: Size, crop: Crop, sourceType: string): Promise<File> {
  const s = sourceSquare(img, crop)
  const out = outputSize(img, crop)
  const type = outputType(sourceType)
  const canvas = document.createElement('canvas')
  canvas.width = out
  canvas.height = out
  const ctx = canvas.getContext('2d')
  if (!ctx) throw new Error('This browser cannot edit pictures.')
  if (type === 'image/jpeg') {
    // JPEG has no transparency: give see-through areas a white background instead of black.
    ctx.fillStyle = '#fff'
    ctx.fillRect(0, 0, out, out)
  }
  ctx.imageSmoothingQuality = 'high'
  ctx.drawImage(image, s.x, s.y, s.size, s.size, 0, 0, out, out)
  const blob = await new Promise<Blob | null>((resolve) => canvas.toBlob(resolve, type, 0.9))
  if (!blob) throw new Error('The picture could not be saved.')
  if (blob.size > MAX_BYTES) throw new Error('The cropped picture is larger than 10 MB. Choose a smaller crop or another picture.')
  return new File([blob], type === 'image/png' ? 'artist-picture.png' : 'artist-picture.jpg', { type })
}

/**
 * Crops a chosen picture to a square: drag to move it, zoom with the slider, the mouse wheel or
 * the keyboard, and see it as it will appear on the artist page and in lists before saving.
 */
export function PictureEditor({ file, onCancel, onSave }: { file: File; onCancel: () => void; onSave: (cropped: File) => void }) {
  const [src, setSrc] = useState<string | null>(null)
  const [img, setImg] = useState<Size | null>(null)
  const [crop, setCrop] = useState<Crop | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)
  const imageRef = useRef<HTMLImageElement | null>(null)
  const frameRef = useRef<HTMLDivElement | null>(null)
  const drag = useRef<{ id: number; x: number; y: number } | null>(null)

  // Open the file in the browser. Nothing is uploaded until the crop is saved.
  useEffect(() => {
    const url = URL.createObjectURL(file)
    const image = new Image()
    // Revoking the address while the picture is still loading makes the browser report a
    // failed load, so a cancelled load revokes it when it ends instead.
    let cancelled = false
    let settled = false
    image.onload = () => {
      settled = true
      if (cancelled) return URL.revokeObjectURL(url)
      const size = { width: image.naturalWidth, height: image.naturalHeight }
      imageRef.current = image
      setImg(size)
      setCrop(initialCrop(size))
      setSrc(url)
    }
    image.onerror = () => {
      settled = true
      if (cancelled) return URL.revokeObjectURL(url)
      setError('This file could not be opened as a picture. Choose a JPEG, PNG or WebP image.')
    }
    image.src = url
    return () => {
      cancelled = true
      if (settled) URL.revokeObjectURL(url)
    }
  }, [file])

  // Zoom with the mouse wheel. Registered directly so the page does not scroll at the same time.
  useEffect(() => {
    const el = frameRef.current
    if (!el || !img) return
    const onWheel = (e: WheelEvent) => {
      e.preventDefault()
      setCrop((c) => (c ? zoomTo(img, c, c.zoom * Math.exp(-e.deltaY * 0.002)) : c))
    }
    el.addEventListener('wheel', onWheel, { passive: false })
    return () => el.removeEventListener('wheel', onWheel)
  }, [img])

  if (error) {
    return (
      <div className="stack">
        <div role="alert"><Notice tone="error" title={error} /></div>
        <div className="row end"><Button label="Close" onClick={onCancel} /></div>
      </div>
    )
  }
  if (!src || !img || !crop) return <p className="muted" role="status">Opening the picture…</p>

  const p = placement(img, crop, FRAME)
  const across = Math.round(sourceSquare(img, crop).size)

  const onPointerDown = (e: PointerEvent<HTMLDivElement>) => {
    e.currentTarget.setPointerCapture(e.pointerId)
    drag.current = { id: e.pointerId, x: e.clientX, y: e.clientY }
  }
  const onPointerMove = (e: PointerEvent<HTMLDivElement>) => {
    const d = drag.current
    if (!d || d.id !== e.pointerId) return
    const dx = e.clientX - d.x
    const dy = e.clientY - d.y
    drag.current = { ...d, x: e.clientX, y: e.clientY }
    setCrop((c) => (c ? pan(img, c, dx, dy, FRAME) : c))
  }
  const endDrag = () => {
    drag.current = null
  }
  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    const step = e.shiftKey ? 40 : 10
    const moves: Record<string, [number, number]> = { ArrowLeft: [step, 0], ArrowRight: [-step, 0], ArrowUp: [0, step], ArrowDown: [0, -step] }
    const move = moves[e.key]
    if (move) {
      e.preventDefault()
      return setCrop(pan(img, crop, move[0], move[1], FRAME))
    }
    if (e.key === '+' || e.key === '=') {
      e.preventDefault()
      return setCrop(zoomTo(img, crop, crop.zoom + 0.1))
    }
    if (e.key === '-' || e.key === '_') {
      e.preventDefault()
      return setCrop(zoomTo(img, crop, crop.zoom - 0.1))
    }
  }
  const save = async () => {
    if (!imageRef.current) return
    setSaving(true)
    try {
      onSave(await render(imageRef.current, img, clampCrop(img, crop), file.type))
    } catch (e) {
      setError(e instanceof Error ? e.message : 'The picture could not be saved.')
      setSaving(false)
    }
  }

  return (
    <div className="stack">
      <div className="row" style={{ alignItems: 'flex-start', gap: 24 }}>
        <div className="stack tight" style={{ width: FRAME }}>
          <div
            ref={frameRef}
            className="picture-frame"
            role="group"
            tabIndex={0}
            aria-label="Picture crop. Drag or use the arrow keys to move the picture; plus and minus zoom."
            onPointerDown={onPointerDown}
            onPointerMove={onPointerMove}
            onPointerUp={endDrag}
            onPointerCancel={endDrag}
            onKeyDown={onKeyDown}
            style={{ width: FRAME, height: FRAME }}
          >
            <img src={src} alt="The picture being cropped" draggable={false} style={{ position: 'absolute', maxWidth: 'none', width: p.width, height: p.height, left: p.left, top: p.top }} />
            {/* Where lists cut the picture to a circle. */}
            <div className="picture-frame-guide" aria-hidden="true" />
          </div>
          <label htmlFor="picture-zoom" className="row between" style={{ fontSize: 14 }}>
            <span>Zoom</span>
            <span className="muted num">{Math.round(crop.zoom * 100)}%</span>
          </label>
          <input
            id="picture-zoom"
            type="range"
            min={MIN_ZOOM}
            max={MAX_ZOOM}
            step={0.01}
            value={crop.zoom}
            onChange={(e) => setCrop(zoomTo(img, crop, Number(e.target.value)))}
            style={{ width: '100%', accentColor: 'var(--color-accent)' }}
          />
          <div className="row between">
            <span className="muted" style={{ fontSize: 13 }}>Drag to move</span>
            <Button label="Reset" size="sm" variant="ghost" onClick={() => setCrop(initialCrop(img))} />
          </div>
        </div>
        <div className="stack" style={{ alignItems: 'center' }}>
          <span style={{ fontWeight: 600, fontSize: 14 }}>Preview</span>
          <Preview src={src} img={img} crop={crop} size={140} round={false} label="Artist page" />
          <div className="row" style={{ gap: 16 }}>
            <Preview src={src} img={img} crop={crop} size={72} round label="Lists" />
            <Preview src={src} img={img} crop={crop} size={40} round label="Small" />
          </div>
        </div>
      </div>
      {across < SOFT_BELOW ? (
        <Notice tone="warning" title="This crop may look blurry">
          It is only {across} pixels across. Zoom out, or choose a picture at least {SOFT_BELOW} pixels on its shorter side.
        </Notice>
      ) : null}
      <div className="row end">
        <Button label="Cancel" onClick={onCancel} />
        <Button label="Save picture" variant="primary" loading={saving} onClick={() => void save()} />
      </div>
    </div>
  )
}

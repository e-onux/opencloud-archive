import { describe, expect, it } from 'vitest'
import { imageUrl } from '../src/preview'

describe('imageUrl', () => {
  const svg = new TextEncoder().encode(
    '<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>'
  )

  it('never gives an SVG a same-origin blob: URL', () => {
    const url = imageUrl(svg, 'folder/drawing.SVG')
    expect(url.startsWith('data:image/svg+xml;base64,')).toBe(true)
    // The picture is intact: decoding gives back the exact bytes.
    const decoded = atob(url.slice(url.indexOf(',') + 1))
    expect(decoded).toBe(new TextDecoder().decode(svg))
  })

  it('keeps blob: URLs for raster images', () => {
    const url = imageUrl(new Uint8Array([0x89, 0x50, 0x4e, 0x47]), 'photo.png')
    expect(url.startsWith('blob:')).toBe(true)
    URL.revokeObjectURL(url)
  })
})

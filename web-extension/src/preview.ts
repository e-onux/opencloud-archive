// Preview-type decisions: how to show one entry WITHOUT extracting the rest.
// Pure functions, testable in Node.

export type PreviewKind = 'text' | 'image' | 'pdf' | 'none'

const IMAGES = new Set(['png', 'jpg', 'jpeg', 'gif', 'webp', 'bmp', 'svg', 'avif'])
const TEXTS = new Set([
  'txt', 'md', 'csv', 'tsv', 'json', 'yaml', 'yml', 'xml', 'html', 'htm', 'css',
  'js', 'mjs', 'ts', 'tsx', 'vue', 'py', 'sh', 'bash', 'zsh', 'sql', 'ini', 'cfg',
  'conf', 'toml', 'log', 'env', 'gitignore', 'properties', 'srt', 'vtt', 'tex',
  'go', 'rs', 'java', 'c', 'h', 'cpp', 'php', 'rb', 'pl', 'lua', 'r'
])

export function extensionOf(name: string): string {
  const base = (name || '').split('/').pop() || ''
  const dot = base.lastIndexOf('.')
  return dot > 0 ? base.slice(dot + 1).toLowerCase() : ''
}

export function mimeOf(name: string): string {
  const table: Record<string, string> = {
    png: 'image/png', jpg: 'image/jpeg', jpeg: 'image/jpeg', gif: 'image/gif',
    webp: 'image/webp', bmp: 'image/bmp', svg: 'image/svg+xml', avif: 'image/avif',
    pdf: 'application/pdf', json: 'application/json', csv: 'text/csv',
    txt: 'text/plain', md: 'text/markdown', html: 'text/html', xml: 'text/xml'
  }
  return table[extensionOf(name)] || 'application/octet-stream'
}

/**
 * A URL to show an image entry with, in an <img>.
 *
 * Everything gets a blob: URL except SVG. A blob: URL has the page's origin,
 * and an <img> does not run SVG scripts - but "Open image in new tab" opens
 * that blob as a DOCUMENT, where an SVG from someone else's archive could run
 * script as OpenCloud. A data: URL shows the same picture, and browsers refuse
 * to open it as a top-level document, so the script never gets an origin.
 */
export function imageUrl(bytes: Uint8Array, name: string): string {
  const type = mimeOf(name)
  if (type === 'image/svg+xml') {
    let binary = ''
    for (let i = 0; i < bytes.length; i += 0x8000) {
      binary += String.fromCharCode(...bytes.subarray(i, i + 0x8000))
    }
    return `data:image/svg+xml;base64,${btoa(binary)}`
  }
  return URL.createObjectURL(new Blob([bytes as BlobPart], { type }))
}

export function previewKind(name: string): PreviewKind {
  const ext = extensionOf(name)
  if (IMAGES.has(ext)) {
    return 'image'
  }
  if (ext === 'pdf') {
    return 'pdf'
  }
  if (TEXTS.has(ext)) {
    return 'text'
  }
  return 'none'
}

/**
 * Do these bytes look like text? A NUL in the first block means binary.
 *
 * The extension is not always enough (an extensionless README), so entries
 * that look unknown are judged by their bytes. The check is crude on purpose
 * and errs the harmless way: mistaking text for binary only costs a preview.
 */
export function looksLikeText(bytes: Uint8Array): boolean {
  const limit = Math.min(bytes.length, 4096)
  for (let i = 0; i < limit; i++) {
    if (bytes[i] === 0) {
      return false
    }
  }
  return true
}

const OFFICE = new Set([
  'docx', 'doc', 'odt', 'rtf', 'xlsx', 'xls', 'ods',
  'pptx', 'ppt', 'odp', 'odg', 'vsd', 'pub', 'epub'
])

/**
 * Can a converter render this as a page image? Separate from previewKind,
 * because the answer also depends on whether a converter is configured, which
 * is the caller's business.
 */
export function isOfficeDocument(name: string): boolean {
  return OFFICE.has(extensionOf(name))
}

/** Human-readable size. */
export function formatSize(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) {
    return '-'
  }
  if (bytes < 1024) {
    return `${bytes} B`
  }
  const units = ['kB', 'MB', 'GB', 'TB']
  let value = bytes / 1024
  let index = 0
  while (value >= 1024 && index < units.length - 1) {
    value /= 1024
    index++
  }
  return `${value < 10 ? value.toFixed(1) : Math.round(value)} ${units[index]}`
}

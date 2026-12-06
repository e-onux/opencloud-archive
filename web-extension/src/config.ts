// Extension settings.
//
// Resolution order on the server side (opencloud @v8.1.0
// services/web/pkg/apps/apps.go):
//   <app folder>/config.json  >  apps.yaml "archive.config"  >  manifest.json
// Every field also has an in-code fallback, so a missing or malformed setting
// leaves the extension working. The limits feed the zip-bomb gates in zip.ts.

export interface Settings {
  /** Archives larger than this are not opened in the browser (bytes). */
  maxArchiveBytes: number
  /** Upper bound for a single entry's uncompressed size (bytes). */
  maxEntryBytes: number
  /** Upper bound for one extraction's uncompressed total (bytes). */
  maxTotalBytes: number
  /** Uncompressed / compressed ratio above which an entry is a bomb. */
  maxRatio: number
  /** How many bytes of an entry to show in a preview. */
  previewBytes: number
  /**
   * Base path of the companion extraction service, or '' to stay
   * browser-only. The service adds rar, 7z, bz2, xz, zst and archives too
   * large for a tab; without it those files are simply not offered.
   */
  servicePath: string
}

export const DEFAULT_SETTINGS: Readonly<Settings> = Object.freeze({
  maxArchiveBytes: 100 * 1024 * 1024,
  maxEntryBytes: 100 * 1024 * 1024,
  maxTotalBytes: 500 * 1024 * 1024,
  maxRatio: 200,
  previewBytes: 256 * 1024,
  servicePath: ''
})

/**
 * One leading slash, then plain path segments. No "//", no scheme, no host,
 * and no ".." segment: a test caught `/x/../../y` slipping through, because
 * "." is a legal character in a segment but ".." is a traversal.
 */
const SERVICE_PATH = /^\/[A-Za-z0-9._~-]+(\/[A-Za-z0-9._~-]+)*\/?$/


function isSafeServicePath(path: string): boolean {
  if (!SERVICE_PATH.test(path)) {
    return false
  }
  return !path.split('/').includes('..')
}

function clamp(value: unknown, min: number, max: number, fallback: number): number {
  return typeof value === 'number' && Number.isFinite(value) && value >= min && value <= max
    ? Math.floor(value)
    : fallback
}

/** Validates settings; any malformed field falls back to its default. */
export function resolveSettings(raw: unknown): Settings {
  const given = (raw ?? {}) as Partial<Settings>
  const GB = 1024 * 1024 * 1024
  const path = typeof given.servicePath === 'string' ? given.servicePath.trim() : ''
  return {
    maxArchiveBytes: clamp(given.maxArchiveBytes, 1, 4 * GB, DEFAULT_SETTINGS.maxArchiveBytes),
    maxEntryBytes: clamp(given.maxEntryBytes, 1, 4 * GB, DEFAULT_SETTINGS.maxEntryBytes),
    maxTotalBytes: clamp(given.maxTotalBytes, 1, 16 * GB, DEFAULT_SETTINGS.maxTotalBytes),
    maxRatio: clamp(given.maxRatio, 2, 100_000, DEFAULT_SETTINGS.maxRatio),
    previewBytes: clamp(given.previewBytes, 1024, 8 * 1024 * 1024, DEFAULT_SETTINGS.previewBytes),
    // A same-origin path and nothing else. The user's access token is sent
    // here, so anything that could point at another origin is DROPPED rather
    // than repaired. In particular "//host" is a protocol-relative URL, not a
    // path: a test caught it passing an earlier, looser check.
    servicePath: isSafeServicePath(path) ? path.replace(/\/+$/, '') : ''
  }
}

/** Formats this extension reads in the browser, with no service and no deps. */
const BROWSER_FORMATS = /\.(zip|tar|tgz|tar\.gz|gz)$/i

/**
 * Formats only the companion service can read, because the browser has no
 * codec for them: rar (RAR5), 7z (LZMA2), bz2 (BWT), xz (LZMA), zst (Zstd).
 */
const SERVICE_FORMATS = /\.(rar|r\d{2}|7z|cab|iso|bz2|tbz2?|tar\.bz2|xz|txz|tar\.xz|zst|tzst|tar\.zst|lz4|lzma|arj|lzh)$/i

export function isBrowserArchive(name: string): boolean {
  return BROWSER_FORMATS.test(name || '')
}

export function isServiceArchive(name: string): boolean {
  return SERVICE_FORMATS.test(name || '')
}

/**
 * Is this file something the panel should offer at all?
 *
 * Deliberately depends on the configuration: with no service configured, a
 * .rar is not claimed, so the panel never appears promising something it
 * cannot deliver.
 */
export function isArchive(name: string, settings: Settings): boolean {
  if (isBrowserArchive(name)) {
    return true
  }
  return !!settings.servicePath && isServiceArchive(name)
}

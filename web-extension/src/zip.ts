// ZIP reader that runs IN THE BROWSER: nothing is sent to a server.
//
// Why hand-written: a ZIP library would grow the bundle and OpenCloud's shared
// dependency list has no equivalent, while the part we need is small - the
// central directory, one local header, and inflate, which the browser already
// provides through DecompressionStream('deflate-raw').
//
// The central directory is what makes "look inside without extracting"
// possible: it lists every entry with its name, sizes and CRC, and we read a
// single entry's bytes only when someone asks for it.
//
// Pure: no network, no DOM, no OpenCloud imports, so it is testable in Node.

export interface ArchiveEntry {
  /** Name exactly as the archive stores it. */
  name: string
  /** Sanitised RELATIVE path, or null when the entry must not be written. */
  safeName: string | null
  isDirectory: boolean
  /** Uncompressed size in bytes. */
  size: number
  compressedSize: number
  /** 0 = stored, 8 = deflate. */
  method: number
  crc: number
  /** Password-protected (general purpose flag bit 0). */
  encrypted: boolean
  /** Local timestamp; ZIP carries no time zone. */
  modified: string
  offset: number
}

export interface ArchiveSummary {
  entries: ArchiveEntry[]
  /** Warnings meant for the user: we do not stay silent about what we skipped. */
  warnings: string[]
  totalBytes: number
  fileCount: number
  directoryCount: number
}

const ENCRYPTED_FLAG = 0x0001
const UTF8_FLAG = 0x0800

function u16(view: DataView, at: number): number {
  return view.getUint16(at, true)
}
function u32(view: DataView, at: number): number {
  return view.getUint32(at, true)
}

const CRC_TABLE = (() => {
  const table = new Uint32Array(256)
  for (let i = 0; i < 256; i++) {
    let c = i
    for (let k = 0; k < 8; k++) {
      c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1
    }
    table[i] = c >>> 0
  }
  return table
})()

export function crc32(bytes: Uint8Array): number {
  let c = 0xffffffff
  for (let i = 0; i < bytes.length; i++) {
    c = CRC_TABLE[(c ^ bytes[i]) & 0xff] ^ (c >>> 8)
  }
  return (c ^ 0xffffffff) >>> 0
}

/**
 * Turn an archived name into a safe RELATIVE path, or null if it must not be
 * written.
 *
 * Rejects absolute paths, drive letters, any ".." segment and control
 * characters. An archive can legitimately contain `../../etc/passwd` ("zip
 * slip"); nothing is ever written under a name that did not pass here.
 */
export function safePath(name: string): string | null {
  if (!name) {
    return null
  }
  // Archives written on Windows use backslashes as separators.
  const candidate = name.replace(/\\/g, '/')
  // eslint-disable-next-line no-control-regex
  if (/[\x00-\x1f\x7f]/.test(candidate)) {
    return null
  }
  if (candidate.startsWith('/') || /^[A-Za-z]:/.test(candidate)) {
    return null
  }
  const parts: string[] = []
  for (const part of candidate.split('/')) {
    if (part === '' || part === '.') {
      continue
    }
    if (part === '..') {
      return null
    }
    if (part.length > 255) {
      return null
    }
    parts.push(part)
  }
  return parts.length ? parts.join('/') : null
}

/** DOS date/time pair as an ISO-like string (local time, no zone). */
export function dosDate(date: number, time: number): string {
  const year = 1980 + ((date >> 9) & 0x7f)
  const month = (date >> 5) & 0x0f
  const day = date & 0x1f
  const hour = (time >> 11) & 0x1f
  const minute = (time >> 5) & 0x3f
  const second = (time & 0x1f) * 2
  if (month < 1 || month > 12 || day < 1 || day > 31) {
    return ''
  }
  const two = (n: number) => String(n).padStart(2, '0')
  return `${year}-${two(month)}-${two(day)} ${two(hour)}:${two(minute)}:${two(second)}`
}

/** Reads the ZIP central directory. Decompresses nothing. */
export function readZip(bytes: Uint8Array): ArchiveSummary {
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength)
  if (bytes.length < 22) {
    throw new Error('File is too small to be a ZIP.')
  }
  // End of central directory signature 0x06054b50; the comment may be 64 kB.
  let eocd = -1
  const lowest = Math.max(0, bytes.length - 66_000)
  for (let at = bytes.length - 22; at >= lowest; at--) {
    if (u32(view, at) === 0x06054b50) {
      eocd = at
      break
    }
  }
  if (eocd < 0) {
    throw new Error('No ZIP end-of-directory record: not a ZIP, or damaged.')
  }

  const count = u16(view, eocd + 10)
  const directoryOffset = u32(view, eocd + 16)
  // ZIP64: a saturated counter or offset. This reader only understands the
  // 32-bit fields, so it stops instead of producing a wrong listing - showing
  // zero entries would be a wrong answer, not a missing one.
  if (count === 0xffff || directoryOffset === 0xffffffff) {
    throw new Error('ZIP64 archive: not supported here (over 4 GB or 65535 entries).')
  }

  const entries: ArchiveEntry[] = []
  const warnings: string[] = []
  let at = directoryOffset
  let encryptedCount = 0
  let unsafeCount = 0
  let totalBytes = 0
  for (let i = 0; i < count; i++) {
    if (at + 46 > bytes.length || u32(view, at) !== 0x02014b50) {
      warnings.push(`Central directory breaks at entry ${i}; the listing may be incomplete.`)
      break
    }
    const flags = u16(view, at + 8)
    const method = u16(view, at + 10)
    const time = u16(view, at + 12)
    const date = u16(view, at + 14)
    const crc = u32(view, at + 16)
    const compressedSize = u32(view, at + 20)
    const size = u32(view, at + 24)
    const nameLength = u16(view, at + 28)
    const extraLength = u16(view, at + 30)
    const commentLength = u16(view, at + 32)
    const externalAttributes = u32(view, at + 38)
    const localOffset = u32(view, at + 42)
    const nameBytes = bytes.subarray(at + 46, at + 46 + nameLength)
    // Flag bit 11 claims UTF-8. We decode as UTF-8 either way: a legacy name
    // may come out with replacement characters, which is visible to the user
    // and still safe, because safePath decides what may be written.
    void (flags & UTF8_FLAG)
    const name = new TextDecoder('utf-8').decode(nameBytes)
    const isDirectory = name.endsWith('/') || (externalAttributes & 0x10) !== 0
    const encrypted = (flags & ENCRYPTED_FLAG) !== 0
    if (encrypted) {
      encryptedCount++
    }
    const safeName = isDirectory ? null : safePath(name)
    if (!isDirectory && safeName === null) {
      unsafeCount++
    }
    if (!isDirectory) {
      totalBytes += size
    }
    entries.push({
      name, safeName, isDirectory, size, compressedSize, method, crc, encrypted,
      modified: dosDate(date, time), offset: localOffset
    })
    at += 46 + nameLength + extraLength + commentLength
  }

  if (encryptedCount > 0) {
    warnings.push(
      `${encryptedCount} entries are password protected: listed, but cannot be opened or extracted.`
    )
  }
  if (unsafeCount > 0) {
    warnings.push(
      `${unsafeCount} entries have unsafe names (absolute path or ".."); they will not be extracted.`
    )
  }

  return {
    entries,
    warnings,
    totalBytes,
    fileCount: entries.filter((e) => !e.isDirectory).length,
    directoryCount: entries.filter((e) => e.isDirectory).length
  }
}

export interface BombLimits {
  /** Upper bound for one entry's uncompressed size (bytes). */
  maxEntryBytes: number
  /** Upper bound for one extraction's uncompressed total (bytes). */
  maxTotalBytes: number
  /** Uncompressed / compressed ratio above which an entry is a bomb. */
  maxRatio: number
}

/** May this entry be extracted? Returns the REASON when it may not. */
export function entryGate(entry: ArchiveEntry, limits: BombLimits): string | null {
  if (entry.isDirectory) {
    return 'directory'
  }
  if (entry.encrypted) {
    return 'password protected'
  }
  if (entry.safeName === null) {
    return 'unsafe name'
  }
  if (entry.method !== 0 && entry.method !== 8) {
    return `unsupported compression (method ${entry.method})`
  }
  if (entry.size > limits.maxEntryBytes) {
    return `over the single-file limit (${entry.size} > ${limits.maxEntryBytes} bytes)`
  }
  // An empty file has no ratio to speak of.
  if (entry.compressedSize > 0 && entry.size / entry.compressedSize > limits.maxRatio) {
    return `compression ratio too high (${Math.round(entry.size / entry.compressedSize)}x)`
  }
  return null
}

/** Does the selection fit the total limit? */
export function totalGate(entries: ArchiveEntry[], limits: BombLimits): string | null {
  const total = entries.reduce((sum, e) => sum + (e.isDirectory ? 0 : e.size), 0)
  if (total > limits.maxTotalBytes) {
    return `over the total limit (${total} > ${limits.maxTotalBytes} bytes)`
  }
  return null
}

async function inflate(chunk: Uint8Array, method: number, name: string): Promise<Uint8Array> {
  if (method === 0) {
    return chunk
  }
  if (method !== 8) {
    throw new Error('unsupported ZIP compression: ' + method)
  }
  try {
    const stream = new Blob([chunk as BlobPart])
      .stream()
      .pipeThrough(new DecompressionStream('deflate-raw'))
    return new Uint8Array(await new Response(stream).arrayBuffer())
  } catch {
    // Measured: a flipped byte trips the inflater BEFORE the CRC check, and
    // the browser's raw message ("Failed to read response body") means nothing
    // to a user. This sentence does, and it names the file.
    throw new Error(`${name}: compressed data could not be inflated, the archive is damaged.`)
  }
}

/**
 * Returns one entry's UNCOMPRESSED bytes and VERIFIES the CRC-32.
 *
 * The check is deliberate: "extracted it" and "extracted it correctly" are
 * different claims, and quietly writing a damaged file to the cloud would be
 * the worst outcome.
 */
export async function entryBytes(bytes: Uint8Array, entry: ArchiveEntry): Promise<Uint8Array> {
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength)
  if (entry.offset + 30 > bytes.length || u32(view, entry.offset) !== 0x04034b50) {
    throw new Error(`${entry.name}: local header missing, the archive is damaged.`)
  }
  const nameLength = u16(view, entry.offset + 26)
  const extraLength = u16(view, entry.offset + 28)
  const start = entry.offset + 30 + nameLength + extraLength
  const end = start + entry.compressedSize
  if (end > bytes.length) {
    throw new Error(`${entry.name}: data runs past the end of the file, the archive is damaged.`)
  }
  const plain = await inflate(bytes.subarray(start, end), entry.method, entry.name)
  if (plain.length !== entry.size) {
    throw new Error(
      `${entry.name}: uncompressed size mismatch (${plain.length} instead of ${entry.size}).`
    )
  }
  if (crc32(plain) !== entry.crc) {
    throw new Error(`${entry.name}: CRC-32 mismatch, the contents are damaged.`)
  }
  return plain
}

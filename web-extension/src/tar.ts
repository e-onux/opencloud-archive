// TAR reader and gzip inflater: tar, tar.gz, tgz and single-file gz.
//
// Why these two need no library: TAR is a flat format (512-byte header, then
// data, padded to 512) and gzip is built into the browser
// (DecompressionStream('gzip')). rar, 7z, bz2, xz and zst are NOT like this -
// each needs its own codec, which is what the companion service is for.
//
// Two differences from ZIP that the UI must not hide:
//  1. TAR has no per-entry checksum, only a HEADER checksum. So we can say
//     "the header is consistent", never "the contents are verified".
//  2. Data is stored uncompressed (compression wraps the whole archive), so a
//     per-entry ratio gate is meaningless; instead the gzip inflater STOPS at
//     the configured total, which is what guards against a gz bomb.

import { ArchiveEntry, ArchiveSummary, safePath } from './zip'

const BLOCK = 512

function text(bytes: Uint8Array, start: number, length: number): string {
  let end = start
  const limit = Math.min(start + length, bytes.length)
  while (end < limit && bytes[end] !== 0) {
    end++
  }
  return new TextDecoder('utf-8').decode(bytes.subarray(start, end)).trim()
}

function octal(bytes: Uint8Array, start: number, length: number): number {
  const digits = text(bytes, start, length).replace(/[^0-7]/g, '')
  return digits ? parseInt(digits, 8) : 0
}

/**
 * Header checksum: the sum of the header bytes with the checksum field read as
 * spaces. It is the only integrity check TAR offers, and old writers disagree
 * on signedness, so both readings are accepted.
 */
function headerChecksumOk(bytes: Uint8Array, start: number): boolean {
  const expected = octal(bytes, start + 148, 8)
  let unsigned = 0
  let signed = 0
  for (let i = 0; i < BLOCK; i++) {
    const byte = i >= 148 && i < 156 ? 0x20 : bytes[start + i]
    unsigned += byte
    signed += byte > 127 ? byte - 256 : byte
  }
  return expected === unsigned || expected === signed
}

export function isGzip(bytes: Uint8Array): boolean {
  return bytes.length > 2 && bytes[0] === 0x1f && bytes[1] === 0x8b
}

export function isTar(bytes: Uint8Array): boolean {
  // The ustar magic sits at offset 257; ancient v7 tars have none, so the
  // checksum is the fallback test.
  if (bytes.length < BLOCK) {
    return false
  }
  return text(bytes, 257, 5) === 'ustar' || headerChecksumOk(bytes, 0)
}

/**
 * Inflates a gzip stream and STOPS at the limit.
 *
 * Without a limit a small .gz can expand to gigabytes in memory (a gz bomb);
 * here the chunks are counted as they arrive and the read is cancelled.
 */
export async function gunzip(bytes: Uint8Array, maxBytes: number): Promise<Uint8Array> {
  const stream = new Blob([bytes as BlobPart]).stream().pipeThrough(new DecompressionStream('gzip'))
  const reader = stream.getReader()
  const chunks: Uint8Array[] = []
  let total = 0
  try {
    for (;;) {
      const { done, value } = await reader.read()
      if (done) {
        break
      }
      total += value.byteLength
      if (total > maxBytes) {
        await reader.cancel()
        throw new Error(`Uncompressed size over the limit (${maxBytes} bytes): not opened.`)
      }
      chunks.push(value)
    }
  } catch (error) {
    if ((error as Error)?.message?.includes('over the limit')) {
      throw error
    }
    throw new Error('The gzip stream could not be inflated, the file is damaged.')
  }
  const out = new Uint8Array(total)
  let at = 0
  for (const chunk of chunks) {
    out.set(chunk, at)
    at += chunk.length
  }
  return out
}

/** Lists TAR entries. Copies no data: only offsets are kept. */
export function readTar(bytes: Uint8Array): ArchiveSummary {
  const entries: ArchiveEntry[] = []
  const warnings: string[] = []
  let at = 0
  let longName: string | null = null
  let unsafeCount = 0
  let skippedKinds = 0
  let totalBytes = 0

  while (at + BLOCK <= bytes.length) {
    // Two empty blocks mark the end of the archive.
    if (bytes[at] === 0) {
      break
    }
    if (!headerChecksumOk(bytes, at)) {
      warnings.push('TAR header checksum mismatch; the listing may be incomplete.')
      break
    }
    const shortName = longName ?? text(bytes, at, 100)
    const prefix = text(bytes, at + 345, 155)
    const fullName = longName ?? (prefix ? `${prefix}/${shortName}` : shortName)
    const size = octal(bytes, at + 124, 12)
    const mtime = octal(bytes, at + 136, 12)
    const kind = String.fromCharCode(bytes[at + 156] || 0x30)
    longName = null
    const dataStart = at + BLOCK
    const padded = Math.ceil(size / BLOCK) * BLOCK

    if (kind === 'L') {
      // GNU long name: keep it for the next header.
      longName = text(bytes, dataStart, size)
      at = dataStart + padded
      continue
    }
    if (kind === 'x' || kind === 'g') {
      // PAX header: this reader does not use PAX attributes, so skip it.
      at = dataStart + padded
      continue
    }

    const isDirectory = kind === '5' || fullName.endsWith('/')
    const isRegular = kind === '0' || kind === '\u0000' || kind === '7'
    if (!isDirectory && !isRegular) {
      // Links, devices, FIFOs: nothing to extract.
      skippedKinds++
      at = dataStart + padded
      continue
    }

    const safeName = isDirectory ? null : safePath(fullName)
    if (!isDirectory && safeName === null) {
      unsafeCount++
    }
    if (!isDirectory) {
      totalBytes += size
    }
    entries.push({
      name: fullName,
      safeName,
      isDirectory,
      size,
      // Data is stored uncompressed, so "compressed size" equals size and the
      // per-entry ratio gate reads 1 and never fires spuriously.
      compressedSize: size,
      method: 0,
      crc: 0,
      encrypted: false,
      modified: mtime ? new Date(mtime * 1000).toISOString().slice(0, 19).replace('T', ' ') : '',
      offset: dataStart
    })
    at = dataStart + padded
  }

  if (unsafeCount > 0) {
    warnings.push(
      `${unsafeCount} entries have unsafe names (absolute path or ".."); they will not be extracted.`
    )
  }
  if (skippedKinds > 0) {
    warnings.push(`${skippedKinds} entries are not files (links or devices); not listed.`)
  }
  warnings.push('TAR carries no per-entry checksum: the header was verified, the contents were not.')

  return {
    entries,
    warnings,
    totalBytes,
    fileCount: entries.filter((e) => !e.isDirectory).length,
    directoryCount: entries.filter((e) => e.isDirectory).length
  }
}

/** A TAR entry's bytes: already uncompressed, so this only slices. */
export function tarEntryBytes(bytes: Uint8Array, entry: ArchiveEntry): Uint8Array {
  const end = entry.offset + entry.size
  if (end > bytes.length) {
    throw new Error(`${entry.name}: data runs past the end of the archive, the file is damaged.`)
  }
  return bytes.subarray(entry.offset, end)
}

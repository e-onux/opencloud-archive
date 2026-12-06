// Format-agnostic archive face. The panel knows only this.
//
// Two ways an archive gets opened:
//   LOCAL   zip, tar, tar.gz / tgz, single-file gz - read in the browser with
//           no dependency and no upload; the file never leaves the page.
//   SERVICE rar, 7z, bz2, xz, zst, cab, iso and anything too large for a tab -
//           extracted by the companion service, which exists because the
//           browser has no codec for these.
//
// Both expose the same entries, the same read() and the same gates, so the UI
// does not branch on format - only on where the work happens.

import { ArchiveEntry, ArchiveSummary, entryBytes, readZip } from './zip'
import { gunzip, isGzip, isTar, readTar, tarEntryBytes } from './tar'
import { OpenResult, ServiceClient, toSummary } from './service'

export type ArchiveSource = 'browser' | 'service'

export interface OpenedArchive {
  /** Format name for the UI: ZIP, TAR.GZ, 7Z... */
  format: string
  source: ArchiveSource
  summary: ArchiveSummary
  /** Read one entry's bytes (service mode: a prefix, for previewing). */
  read: (entry: ArchiveEntry, maxBytes?: number) => Promise<Uint8Array>
  /** Does the format carry a per-entry checksum (ZIP does, TAR does not)? */
  verifiesContents: boolean
  /** Service mode only: the handle the service extracted under. */
  openId?: string
  /** Service mode only: whether that deployment scans for viruses. */
  scanning?: string
  close: () => Promise<void>
}

export function isZip(bytes: Uint8Array): boolean {
  return (
    bytes.length > 4 &&
    bytes[0] === 0x50 &&
    bytes[1] === 0x4b &&
    (bytes[2] === 0x03 || bytes[2] === 0x05 || bytes[2] === 0x07)
  )
}

/** `.tar.gz` -> `.tar`, `pack.tgz` -> `pack.tar`, `note.txt.gz` -> `note.txt`. */
export function nameInsideGzip(name: string): string {
  const base = (name || 'archive').split('/').pop() as string
  if (/\.tgz$/i.test(base)) {
    return base.replace(/\.tgz$/i, '.tar')
  }
  if (/\.gz$/i.test(base)) {
    return base.replace(/\.gz$/i, '')
  }
  return base
}

/**
 * Open an archive IN THE BROWSER. The format comes from the magic bytes, not
 * the extension, so a mislabelled file still reads correctly.
 */
export async function openInBrowser(
  name: string,
  bytes: Uint8Array,
  maxUncompressedBytes: number
): Promise<OpenedArchive> {
  const close = async (): Promise<void> => undefined

  if (isZip(bytes)) {
    return {
      format: 'ZIP',
      source: 'browser',
      summary: readZip(bytes),
      read: (entry) => entryBytes(bytes, entry),
      verifiesContents: true,
      close
    }
  }

  if (isGzip(bytes)) {
    const plain = await gunzip(bytes, maxUncompressedBytes)
    if (isTar(plain)) {
      return {
        format: 'TAR.GZ',
        source: 'browser',
        summary: readTar(plain),
        read: async (entry) => tarEntryBytes(plain, entry),
        verifiesContents: false,
        close
      }
    }
    // Single-file gzip: not really an archive. Shown as one entry so preview
    // and extraction take the same path as everything else.
    const innerName = nameInsideGzip(name)
    const entry: ArchiveEntry = {
      name: innerName,
      safeName: innerName,
      isDirectory: false,
      size: plain.length,
      compressedSize: bytes.length,
      method: 0,
      crc: 0,
      encrypted: false,
      modified: '',
      offset: 0
    }
    return {
      format: 'GZ',
      source: 'browser',
      summary: {
        entries: [entry],
        warnings: ['Single-file gzip: one file inside, no folder structure.'],
        totalBytes: plain.length,
        fileCount: 1,
        directoryCount: 0
      },
      read: async () => plain,
      verifiesContents: false,
      close
    }
  }

  if (isTar(bytes)) {
    return {
      format: 'TAR',
      source: 'browser',
      summary: readTar(bytes),
      read: async (entry) => tarEntryBytes(bytes, entry),
      verifiesContents: false,
      close
    }
  }

  throw new Error('Unrecognised archive: ZIP, TAR, TAR.GZ and GZ are read in the browser.')
}

/** Open an archive ON THE SERVICE, for formats the browser cannot read. */
export async function openOnService(
  client: ServiceClient,
  fileId: string,
  fileName: string,
  previewBytes: number
): Promise<OpenedArchive> {
  const result: OpenResult = await client.open(fileId, fileName)
  const notes = [
    `Extracted on the server with ${result.tool}; contents were not checksummed by this panel.`
  ]
  if (result.scanning && result.scanning !== 'off') {
    notes.push(`Virus scanning is on (${result.scanning}): entries are scanned before upload.`)
  }
  const skipped = result.entries.filter((e) => e.skipped).length
  if (skipped > 0) {
    notes.push(`${skipped} entries were skipped by the service (links or special files).`)
  }
  return {
    format: fileName.split('.').pop()?.toUpperCase() || 'ARCHIVE',
    source: 'service',
    summary: toSummary(result, notes),
    read: (entry, maxBytes) => client.entry(result.openId, entry.name, maxBytes ?? previewBytes),
    verifiesContents: false,
    openId: result.openId,
    scanning: result.scanning,
    close: () => client.close(result.openId)
  }
}

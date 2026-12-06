// Browser-side cloud access: fetch the archive, create folders, upload entries.
//
// MEASURED paths (OpenCloud 8.1.0):
//   GET  /remote.php/dav/spaces/<file id>              the file's contents
//   PUT  /remote.php/dav/spaces/<PARENT FOLDER id>/<name>   201, new file
// MKCOL uses the same shape to create a folder; an existing folder answers 405
// and that is NOT treated as an error, so extracting twice is idempotent.

import { Resource } from '@opencloud-eu/web-client'
import { ClientService } from '@opencloud-eu/web-pkg'
import { ArchiveEntry, BombLimits, entryGate } from './zip'

export interface WriteOutcome {
  name: string
  ok: boolean
  /** Why it was skipped or how it failed. */
  reason?: string
}

function joinUrl(server: string, path: string): string {
  return `${server.replace(/\/+$/, '')}/${path.replace(/^\/+/, '')}`
}

function davUrl(server: string, resourceId: string, relative = ''): string {
  const tail = relative
    .split('/')
    .filter(Boolean)
    .map((part) => encodeURIComponent(part))
    .join('/')
  const base = `remote.php/dav/spaces/${encodeURIComponent(resourceId)}`
  return joinUrl(server, tail ? `${base}/${tail}` : base)
}

/** Download the archive itself. */
export async function downloadArchive(
  clientService: ClientService,
  server: string,
  file: Resource
): Promise<Uint8Array> {
  const response = await clientService.httpAuthenticated.get(davUrl(server, file.id as string), {
    responseType: 'arraybuffer'
  })
  return new Uint8Array(response.data as ArrayBuffer)
}

/** Create a folder; an existing one (405) is fine. */
export async function createFolder(
  clientService: ClientService,
  server: string,
  parentId: string,
  relative: string
): Promise<void> {
  try {
    await clientService.httpAuthenticated.request({
      method: 'MKCOL',
      url: davUrl(server, parentId, relative)
    })
  } catch (error) {
    const status = (error as { response?: { status?: number } })?.response?.status
    if (status !== 405) {
      throw error
    }
  }
}

/** Upload one file, overwriting an existing one of the same name. */
export async function uploadFile(
  clientService: ClientService,
  server: string,
  parentId: string,
  relative: string,
  bytes: Uint8Array,
  contentType: string
): Promise<void> {
  await clientService.httpAuthenticated.put(
    davUrl(server, parentId, relative),
    new Blob([bytes as BlobPart], { type: contentType }),
    { headers: { 'Content-Type': contentType } }
  )
}

/** `archive.zip` -> `archive`; the caller adds a suffix if it collides. */
export function targetFolderName(archiveName: string): string {
  return (
    (archiveName || 'archive')
      .replace(/\.(zip|tar|tgz|tar\.gz|gz|rar|7z|bz2|tbz2?|tar\.bz2|xz|txz|tar\.xz|zst|tzst|tar\.zst|cab|iso)$/i, '')
      .trim() || 'archive'
  )
}

/**
 * Write the chosen entries into the cloud from the BROWSER.
 *
 * Order: all gates first (bomb, unsafe name, password, unsupported method),
 * then folders, then files. So instead of a half-written tree you get either
 * the entries that passed or nothing at all, and every entry reports its own
 * outcome.
 */
export async function writeEntries(
  clientService: ClientService,
  server: string,
  parentId: string,
  folder: string,
  entries: ArchiveEntry[],
  limits: BombLimits,
  read: (entry: ArchiveEntry) => Promise<Uint8Array>,
  contentType: (name: string) => string,
  progress?: (done: number, total: number, name: string) => void
): Promise<WriteOutcome[]> {
  const outcomes: WriteOutcome[] = []
  const writable: ArchiveEntry[] = []
  for (const entry of entries) {
    const reason = entryGate(entry, limits)
    if (reason === 'directory') {
      continue
    }
    if (reason) {
      outcomes.push({ name: entry.name, ok: false, reason })
      continue
    }
    writable.push(entry)
  }

  await createFolder(clientService, server, parentId, folder)
  // Create sub-folders shallowest first: a PUT fails without its parent.
  const folders = new Set<string>()
  for (const entry of writable) {
    const parts = (entry.safeName as string).split('/')
    parts.pop()
    let path = folder
    for (const part of parts) {
      path = `${path}/${part}`
      folders.add(path)
    }
  }
  for (const path of [...folders].sort((a, b) => a.split('/').length - b.split('/').length)) {
    await createFolder(clientService, server, parentId, path)
  }

  let done = 0
  for (const entry of writable) {
    progress?.(done, writable.length, entry.name)
    try {
      const bytes = await read(entry)
      await uploadFile(
        clientService,
        server,
        parentId,
        `${folder}/${entry.safeName}`,
        bytes,
        contentType(entry.name)
      )
      outcomes.push({ name: entry.name, ok: true })
    } catch (error) {
      outcomes.push({ name: entry.name, ok: false, reason: (error as Error)?.message || 'upload failed' })
    }
    done++
    progress?.(done, writable.length, entry.name)
  }
  return outcomes
}

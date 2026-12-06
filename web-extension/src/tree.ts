// Turns an archive's flat entry list into something you can walk like a
// folder: one level at a time, with breadcrumbs and a way back up.
//
// Why this is not trivial: an archive does not have to contain its folders.
// Many zips list only files, with the folders implied by their paths, and some
// list folders that hold nothing. Both have to show up, or a user following
// a path hits a dead end that exists in the file list.
//
// Pure: no DOM, no network, testable in Node.

import { ArchiveEntry } from './zip'

export interface TreeRow {
  /** Name shown in the list (no path). */
  name: string
  /** Full path inside the archive, without a trailing slash. */
  path: string
  isDirectory: boolean
  /** Files: their own size. Folders: the sum of everything beneath. */
  size: number
  /** How many files are beneath a folder; 0 for a file. */
  fileCount: number
  /** The underlying entry, for files. */
  entry?: ArchiveEntry
}

function normalise(path: string): string {
  return (path || '').replace(/^\/+|\/+$/g, '')
}

/** The directory a path sits in; '' for the archive root. */
export function parentOf(path: string): string {
  const clean = normalise(path)
  const cut = clean.lastIndexOf('/')
  return cut < 0 ? '' : clean.slice(0, cut)
}

/** Breadcrumb trail for a directory, starting at the archive root. */
export function breadcrumbs(directory: string, rootLabel: string): { label: string; path: string }[] {
  const trail = [{ label: rootLabel, path: '' }]
  const clean = normalise(directory)
  if (!clean) {
    return trail
  }
  let walked = ''
  for (const part of clean.split('/')) {
    walked = walked ? `${walked}/${part}` : part
    trail.push({ label: part, path: walked })
  }
  return trail
}

/**
 * One level of the archive: the folders and files directly inside `directory`.
 *
 * Folders are derived from every path, not only from folder entries, so an
 * archive that omits them still walks correctly. Folder sizes and counts cover
 * everything beneath, which is what makes the listing readable at a glance.
 */
export function listDirectory(entries: ArchiveEntry[], directory: string): TreeRow[] {
  const base = normalise(directory)
  const prefix = base ? `${base}/` : ''
  const folders = new Map<string, { size: number; fileCount: number }>()
  const files: TreeRow[] = []

  for (const entry of entries) {
    const path = normalise(entry.name)
    if (!path || (prefix && !path.startsWith(prefix))) {
      continue
    }
    const rest = path.slice(prefix.length)
    if (!rest) {
      continue
    }
    const cut = rest.indexOf('/')
    if (cut < 0) {
      // Directly inside this directory.
      if (entry.isDirectory) {
        if (!folders.has(rest)) {
          folders.set(rest, { size: 0, fileCount: 0 })
        }
      } else {
        files.push({
          name: rest,
          path,
          isDirectory: false,
          size: entry.size,
          fileCount: 0,
          entry
        })
      }
      continue
    }
    // Deeper: count it towards the folder it goes into.
    const child = rest.slice(0, cut)
    const current = folders.get(child) ?? { size: 0, fileCount: 0 }
    if (!entry.isDirectory) {
      current.size += entry.size
      current.fileCount += 1
    }
    folders.set(child, current)
  }

  const rows: TreeRow[] = [...folders.entries()]
    .map(([name, info]) => ({
      name,
      path: prefix ? `${prefix}${name}` : name,
      isDirectory: true,
      size: info.size,
      fileCount: info.fileCount
    }))
    .sort((a, b) => a.name.localeCompare(b.name))

  return rows.concat(files.sort((a, b) => a.name.localeCompare(b.name)))
}

/** Every file at or below a directory, for "extract this folder". */
export function filesUnder(entries: ArchiveEntry[], directory: string): ArchiveEntry[] {
  const base = normalise(directory)
  const prefix = base ? `${base}/` : ''
  return entries.filter(
    (entry) => !entry.isDirectory && normalise(entry.name).startsWith(prefix)
  )
}

/** Does this directory exist in the archive (as an entry or implied by a path)? */
export function directoryExists(entries: ArchiveEntry[], directory: string): boolean {
  const base = normalise(directory)
  if (!base) {
    return true
  }
  return entries.some((entry) => {
    const path = normalise(entry.name)
    return path === base || path.startsWith(`${base}/`)
  })
}

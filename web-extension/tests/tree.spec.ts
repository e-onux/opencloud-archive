// Walking an archive one level at a time.

import { describe, expect, it } from 'vitest'
import { ArchiveEntry } from '../src/zip'
import { breadcrumbs, directoryExists, filesUnder, listDirectory, parentOf } from '../src/tree'

function file(name: string, size = 10): ArchiveEntry {
  return {
    name, safeName: name, isDirectory: false, size, compressedSize: size, method: 0,
    crc: 0, encrypted: false, modified: '', offset: 0
  }
}
function folder(name: string): ArchiveEntry {
  return {
    name, safeName: null, isDirectory: true, size: 0, compressedSize: 0, method: 0,
    crc: 0, encrypted: false, modified: '', offset: 0
  }
}

// An archive that lists SOME folders and leaves others implied, which is what
// real zips look like.
const ENTRIES: ArchiveEntry[] = [
  file('readme.md', 100),
  folder('src/'),
  file('src/main.ts', 200),
  file('src/util/helper.ts', 50),
  file('src/util/deep/leaf.txt', 25),
  folder('empty/'),
  file('docs/guide.md', 300)
]

describe('listDirectory', () => {
  it('lists the root: folders first, then files', () => {
    const rows = listDirectory(ENTRIES, '')
    expect(rows.map((r) => r.name)).toEqual(['docs', 'empty', 'src', 'readme.md'])
    expect(rows.filter((r) => r.isDirectory).length).toBe(3)
  })

  it('derives a folder that the archive never listed', () => {
    // 'docs' has no folder entry, only docs/guide.md.
    const docs = listDirectory(ENTRIES, '').find((r) => r.name === 'docs')
    expect(docs?.isDirectory).toBe(true)
    expect(docs?.fileCount).toBe(1)
    expect(docs?.size).toBe(300)
  })

  it('keeps a folder that holds nothing', () => {
    const empty = listDirectory(ENTRIES, '').find((r) => r.name === 'empty')
    expect(empty?.isDirectory).toBe(true)
    expect(empty?.fileCount).toBe(0)
  })

  it('sums everything beneath a folder, not just its direct children', () => {
    const src = listDirectory(ENTRIES, '').find((r) => r.name === 'src')
    expect(src?.fileCount).toBe(3)
    expect(src?.size).toBe(275)
  })

  it('walks one level down', () => {
    const rows = listDirectory(ENTRIES, 'src')
    expect(rows.map((r) => r.name)).toEqual(['util', 'main.ts'])
    expect(rows.find((r) => r.name === 'util')?.fileCount).toBe(2)
    expect(rows.find((r) => r.name === 'main.ts')?.path).toBe('src/main.ts')
  })

  it('walks two levels down', () => {
    expect(listDirectory(ENTRIES, 'src/util').map((r) => r.name)).toEqual(['deep', 'helper.ts'])
    expect(listDirectory(ENTRIES, 'src/util/deep').map((r) => r.name)).toEqual(['leaf.txt'])
  })

  it('a directory with a trailing slash reads the same', () => {
    expect(listDirectory(ENTRIES, 'src/')).toEqual(listDirectory(ENTRIES, 'src'))
  })

  it('an unrelated prefix does not leak in (src vs srcfoo)', () => {
    const tricky = [...ENTRIES, file('srcfoo/other.txt', 7)]
    expect(listDirectory(tricky, 'src').map((r) => r.name)).toEqual(['util', 'main.ts'])
    expect(listDirectory(tricky, '').map((r) => r.name)).toContain('srcfoo')
  })
})

describe('breadcrumbs and parentOf', () => {
  it('builds the trail from the archive root', () => {
    expect(breadcrumbs('', 'pack.zip')).toEqual([{ label: 'pack.zip', path: '' }])
    expect(breadcrumbs('src/util/deep', 'pack.zip')).toEqual([
      { label: 'pack.zip', path: '' },
      { label: 'src', path: 'src' },
      { label: 'util', path: 'src/util' },
      { label: 'deep', path: 'src/util/deep' }
    ])
  })

  it('goes up one level', () => {
    expect(parentOf('src/util/deep')).toBe('src/util')
    expect(parentOf('src')).toBe('')
    expect(parentOf('')).toBe('')
  })
})

describe('filesUnder', () => {
  it('collects a whole subtree for extraction', () => {
    expect(filesUnder(ENTRIES, 'src').map((e) => e.name)).toEqual([
      'src/main.ts', 'src/util/helper.ts', 'src/util/deep/leaf.txt'
    ])
    expect(filesUnder(ENTRIES, '').length).toBe(5)
    expect(filesUnder(ENTRIES, 'empty')).toEqual([])
  })
})

describe('directoryExists', () => {
  it('knows real, implied and missing directories', () => {
    expect(directoryExists(ENTRIES, '')).toBe(true)
    expect(directoryExists(ENTRIES, 'docs')).toBe(true)
    expect(directoryExists(ENTRIES, 'src/util/deep')).toBe(true)
    expect(directoryExists(ENTRIES, 'nope')).toBe(false)
  })
})

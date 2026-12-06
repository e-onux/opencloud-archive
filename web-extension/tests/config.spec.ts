// Settings, preview decisions and the format routing.

import { describe, expect, it } from 'vitest'
import { formatSize, extensionOf, looksLikeText, mimeOf, previewKind } from '../src/preview'
import {
  DEFAULT_SETTINGS, isArchive, isBrowserArchive, isServiceArchive, resolveSettings
} from '../src/config'
import { targetFolderName } from '../src/cloud'
import { toSummary } from '../src/service'

describe('previewKind', () => {
  it('separates text, image, pdf and unknown', () => {
    expect(previewKind('a/b/notes.md')).toBe('text')
    expect(previewKind('data.CSV')).toBe('text')
    expect(previewKind('picture.PNG')).toBe('image')
    expect(previewKind('report.pdf')).toBe('pdf')
    expect(previewKind('setup.exe')).toBe('none')
    expect(previewKind('report.docx')).toBe('none')
  })

  it('extension and mime', () => {
    expect(extensionOf('a/b.tar.gz')).toBe('gz')
    expect(extensionOf('noextension')).toBe('')
    expect(mimeOf('x.png')).toBe('image/png')
    expect(mimeOf('x.bin')).toBe('application/octet-stream')
  })
})

describe('looksLikeText', () => {
  it('treats a NUL byte as binary', () => {
    expect(looksLikeText(new TextEncoder().encode('plain text'))).toBe(true)
    expect(looksLikeText(new Uint8Array([0x41, 0x00, 0x42]))).toBe(false)
  })
})

describe('formatSize', () => {
  it('bytes, kB and MB', () => {
    expect(formatSize(512)).toBe('512 B')
    expect(formatSize(2048)).toBe('2.0 kB')
    expect(formatSize(5 * 1024 * 1024)).toBe('5.0 MB')
    expect(formatSize(-1)).toBe('-')
  })
})

describe('resolveSettings', () => {
  it('falls back on missing or malformed values', () => {
    expect(resolveSettings(undefined)).toEqual(DEFAULT_SETTINGS)
    expect(resolveSettings({ maxArchiveBytes: -5, maxRatio: 'many' })).toEqual(DEFAULT_SETTINGS)
  })

  it('accepts valid values and keeps the rest at default', () => {
    const settings = resolveSettings({ maxArchiveBytes: 1024, maxRatio: 50, previewBytes: 2048 })
    expect(settings.maxArchiveBytes).toBe(1024)
    expect(settings.maxRatio).toBe(50)
    expect(settings.previewBytes).toBe(2048)
    expect(settings.maxTotalBytes).toBe(DEFAULT_SETTINGS.maxTotalBytes)
  })

  it('only accepts a service path that looks like a path', () => {
    expect(resolveSettings({ servicePath: '/archive-service' }).servicePath).toBe('/archive-service')
    expect(resolveSettings({ servicePath: '/archive-service/' }).servicePath).toBe('/archive-service')
    // Anything that could send the token somewhere else is dropped, not fixed.
    for (const hostile of [
      'https://elsewhere.example/x',
      '//elsewhere.example',
      '/x//elsewhere.example',
      '/x/../../y',
      'archive',
      ''
    ]) {
      expect(resolveSettings({ servicePath: hostile }).servicePath).toBe('')
    }
  })
})

describe('format routing', () => {
  it('knows what the browser can read on its own', () => {
    for (const name of ['a.zip', 'a.tar', 'a.tgz', 'a.tar.gz', 'a.gz']) {
      expect(isBrowserArchive(name)).toBe(true)
    }
    for (const name of ['a.rar', 'a.7z', 'a.tar.xz', 'a.zst']) {
      expect(isBrowserArchive(name)).toBe(false)
    }
  })

  it('knows what needs the service', () => {
    for (const name of ['a.rar', 'a.7z', 'a.tar.bz2', 'a.tar.xz', 'a.tar.zst', 'a.cab']) {
      expect(isServiceArchive(name)).toBe(true)
    }
  })

  it('does not claim a format this installation cannot open', () => {
    const withoutService = resolveSettings({})
    const withService = resolveSettings({ servicePath: '/archive-service' })
    expect(isArchive('pack.zip', withoutService)).toBe(true)
    // No service configured: a .rar is not offered, so the panel never
    // promises something it cannot deliver.
    expect(isArchive('pack.rar', withoutService)).toBe(false)
    expect(isArchive('pack.rar', withService)).toBe(true)
    expect(isArchive('notes.txt', withService)).toBe(false)
  })
})

describe('targetFolderName', () => {
  it('drops the archive suffix', () => {
    expect(targetFolderName('documents.zip')).toBe('documents')
    expect(targetFolderName('BACKUP.TAR.GZ')).toBe('BACKUP')
    expect(targetFolderName('pack.rar')).toBe('pack')
    expect(targetFolderName('')).toBe('archive')
  })
})

describe('toSummary', () => {
  it('maps the service listing into the panel shape and keeps gates working', () => {
    const summary = toSummary({
      openId: 'x', tool: '7z', totalBytes: 12, fileCount: 2, scanning: 'off',
      expiresInSeconds: 900,
      entries: [
        { name: 'dir/', size: 0, isDir: true },
        { name: 'dir/file.txt', size: 12, isDir: false },
        { name: '../escape.txt', size: 0, isDir: false }
      ]
    })
    expect(summary.fileCount).toBe(2)
    expect(summary.directoryCount).toBe(1)
    expect(summary.entries[1].safeName).toBe('dir/file.txt')
    // An unsafe name stays unsafe no matter who extracted it.
    expect(summary.entries[2].safeName).toBeNull()
  })
})

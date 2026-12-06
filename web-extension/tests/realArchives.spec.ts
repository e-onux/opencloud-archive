// CROSS-CHECK: can the readers open what REAL producers write?
//
// The fixtures in zip.spec.ts and the readers were written by the same hand,
// so they can share a mistake. Here the archives come from the system's own
// `zip`, `tar` and `gzip`, which closes that gap. When a tool is missing the
// test is SKIPPED, and the skip is printed so "skipped" is never read as
// "passed".

import { execFileSync } from 'node:child_process'
import { gzipSync } from 'node:zlib'
import { mkdirSync, mkdtempSync, readFileSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'
import { entryBytes, readZip } from '../src/zip'
import { gunzip, isGzip, isTar, readTar, tarEntryBytes } from '../src/tar'
import { isZip, nameInsideGzip, openInBrowser } from '../src/archive'

function hasTool(argv: string[]): boolean {
  try {
    execFileSync(argv[0], argv.slice(1), { stdio: 'ignore' })
    return true
  } catch {
    return false
  }
}

const HAS_ZIP = hasTool(['zip', '-v'])
const HAS_TAR = hasTool(['tar', '--version'])
if (!HAS_ZIP) {
  console.warn('realArchives.spec: `zip` not installed, those checks are SKIPPED')
}
if (!HAS_TAR) {
  console.warn('realArchives.spec: `tar` not installed, those checks are SKIPPED')
}

const LIMIT = 64 * 1024 * 1024
const TEXT = 'first line\nsecond line\nlong: ' + 'x'.repeat(300) + '\n'
const LONG = 'repeating content '.repeat(500)
const BINARY = Buffer.from(Array.from({ length: 256 }, (_, i) => i))

function buildTree(root: string): void {
  mkdirSync(join(root, 'deep/deeper'), { recursive: true })
  writeFileSync(join(root, 'note.txt'), TEXT, 'utf-8')
  writeFileSync(join(root, 'long.txt'), LONG, 'utf-8')
  writeFileSync(join(root, 'deep/data.csv'), 'a,b\n1,2\n', 'utf-8')
  writeFileSync(join(root, 'deep/deeper/bytes.bin'), BINARY)
}

describe('gunzip stops a gz bomb', () => {
  it('refuses to inflate past the limit', async () => {
    const packed = gzipSync(Buffer.alloc(4 * 1024 * 1024))
    // Small file, large expansion: that is the definition.
    expect(packed.length).toBeLessThan(64 * 1024)
    await expect(gunzip(new Uint8Array(packed), 1024 * 1024)).rejects.toThrow(/over the limit/)
  })

  it('inflates within the limit (POSITIVE control)', async () => {
    const packed = gzipSync(Buffer.from('small payload'))
    expect(new TextDecoder().decode(await gunzip(new Uint8Array(packed), 1024))).toBe('small payload')
  })

  it('reports a damaged stream in its own words', async () => {
    const packed = Buffer.from(gzipSync(Buffer.from('content')))
    packed[packed.length - 5] ^= 0xff
    await expect(gunzip(new Uint8Array(packed), LIMIT)).rejects.toThrow(/damaged|over the limit/)
  })
})

describe('nameInsideGzip', () => {
  it('strips the right suffix', () => {
    expect(nameInsideGzip('pack.tar.gz')).toBe('pack.tar')
    expect(nameInsideGzip('pack.tgz')).toBe('pack.tar')
    expect(nameInsideGzip('note.txt.gz')).toBe('note.txt')
    expect(nameInsideGzip('a/b/data.csv.gz')).toBe('data.csv')
  })
})

describe.skipIf(!HAS_ZIP)('archives written by the system `zip`', () => {
  const root = mkdtempSync(join(tmpdir(), 'oa-zip-'))
  buildTree(root)
  execFileSync('zip', ['-r', '-q', join(root, 'pack.zip'), 'note.txt', 'long.txt', 'deep'], { cwd: root })
  const data = new Uint8Array(readFileSync(join(root, 'pack.zip')))

  it('lists every entry', () => {
    const summary = readZip(data)
    const names = summary.entries.filter((e) => !e.isDirectory).map((e) => e.name)
    expect(names).toContain('note.txt')
    expect(names).toContain('long.txt')
    expect(names).toContain('deep/data.csv')
    expect(names).toContain('deep/deeper/bytes.bin')
    expect(summary.warnings).toEqual([])
    expect(summary.totalBytes).toBe(
      Buffer.byteLength(TEXT) + Buffer.byteLength(LONG) + Buffer.byteLength('a,b\n1,2\n') + 256
    )
  })

  it('reads each entry back byte for byte (CRC from the real writer)', async () => {
    const summary = readZip(data)
    const find = (name: string) => summary.entries.find((e) => e.name === name)!
    expect(new TextDecoder().decode(await entryBytes(data, find('note.txt')))).toBe(TEXT)
    expect(new TextDecoder().decode(await entryBytes(data, find('long.txt')))).toBe(LONG)
    expect(Buffer.from(await entryBytes(data, find('deep/deeper/bytes.bin')))).toEqual(BINARY)
  })

  it('really used deflate for the compressible file', () => {
    const entry = readZip(data).entries.find((e) => e.name === 'long.txt')!
    expect(entry.method).toBe(8)
    expect(entry.compressedSize).toBeLessThan(entry.size)
  })

  it('a single flipped byte trips a gate (NEGATIVE control)', async () => {
    const summary = readZip(data)
    const entry = summary.entries.find((e) => e.name === 'note.txt')!
    const damaged = new Uint8Array(data)
    const view = new DataView(damaged.buffer)
    const start = entry.offset + 30 + view.getUint16(entry.offset + 26, true) +
      view.getUint16(entry.offset + 28, true)
    damaged[start] ^= 0xff
    // Either the inflater or the CRC catches it; both are gates, and the
    // message must name the file either way.
    await expect(entryBytes(damaged, entry)).rejects.toThrow(/CRC|size mismatch|inflated/)
    await expect(entryBytes(damaged, entry)).rejects.toThrow(/note\.txt/)
  })
})

describe.skipIf(!HAS_TAR)('archives written by the system `tar`', () => {
  const root = mkdtempSync(join(tmpdir(), 'oa-tar-'))
  const inner = join(root, 'data')
  mkdirSync(inner, { recursive: true })
  buildTree(inner)
  const longName = 'very-long-file-name-' + 'x'.repeat(120) + '.txt'
  writeFileSync(join(inner, longName), 'long name\n', 'utf-8')
  execFileSync('tar', ['czf', 'pack.tar.gz', 'data'], { cwd: root })
  execFileSync('tar', ['cf', 'pack.tar', 'data'], { cwd: root })
  const tgz = new Uint8Array(readFileSync(join(root, 'pack.tar.gz')))
  const plainTar = new Uint8Array(readFileSync(join(root, 'pack.tar')))

  it('recognises gzip and tar from the magic bytes', () => {
    expect(isGzip(tgz)).toBe(true)
    expect(isTar(plainTar)).toBe(true)
    expect(isZip(plainTar)).toBe(false)
  })

  it('lists and reads a tar.gz, long names included', async () => {
    const opened = await openInBrowser('pack.tar.gz', tgz, LIMIT)
    expect(opened.format).toBe('TAR.GZ')
    expect(opened.verifiesContents).toBe(false)
    const names = opened.summary.entries.filter((e) => !e.isDirectory).map((e) => e.name)
    expect(names).toContain('data/note.txt')
    expect(names.some((n) => n.includes('very-long-file-name'))).toBe(true)
    const entry = opened.summary.entries.find((e) => e.name === 'data/note.txt')!
    expect(new TextDecoder().decode(await opened.read(entry))).toBe(TEXT)
  })

  it('gives the same listing for an uncompressed tar', async () => {
    const a = await openInBrowser('pack.tar', plainTar, LIMIT)
    const b = await openInBrowser('pack.tar.gz', tgz, LIMIT)
    expect(a.format).toBe('TAR')
    const names = (archive: typeof a) => archive.summary.entries.map((e) => e.name).sort()
    expect(names(a)).toEqual(names(b))
  })

  it('SAYS that tar carries no content checksum', async () => {
    const opened = await openInBrowser('pack.tar', plainTar, LIMIT)
    expect(opened.summary.warnings.join(' ')).toMatch(/contents were not/)
  })

  it('stops when the header checksum breaks (NEGATIVE control)', () => {
    const damaged = new Uint8Array(plainTar)
    damaged[0] ^= 0xff
    const summary = readTar(damaged)
    expect(summary.warnings.join(' ')).toMatch(/checksum mismatch/)
    expect(summary.entries.length).toBe(0)
  })

  it('refuses data that runs past the end', () => {
    const summary = readTar(plainTar)
    const entry = summary.entries.find((e) => !e.isDirectory)!
    expect(() => tarEntryBytes(plainTar.subarray(0, entry.offset + 1), entry)).toThrow(/past the end/)
  })
})

describe.skipIf(!HAS_TAR || !HAS_ZIP)('format comes from the magic bytes, not the name', () => {
  const root = mkdtempSync(join(tmpdir(), 'oa-magic-'))
  writeFileSync(join(root, 'a.txt'), 'content\n', 'utf-8')
  execFileSync('zip', ['-q', 'p.zip', 'a.txt'], { cwd: root })
  execFileSync('tar', ['czf', 'p.tar.gz', 'a.txt'], { cwd: root })
  const zipBytes = new Uint8Array(readFileSync(join(root, 'p.zip')))
  const tgzBytes = new Uint8Array(readFileSync(join(root, 'p.tar.gz')))

  it('a wrong extension does not change the format', async () => {
    expect((await openInBrowser('wrong-name.tar.gz', zipBytes, LIMIT)).format).toBe('ZIP')
    expect((await openInBrowser('wrong-name.zip', tgzBytes, LIMIT)).format).toBe('TAR.GZ')
  })

  it('refuses something that is not an archive', async () => {
    const junk = new TextEncoder().encode('not an archive at all, just a line of text')
    await expect(openInBrowser('x.zip', junk, LIMIT)).rejects.toThrow(/Unrecognised|end-of-directory/)
  })
})

describe.skipIf(!HAS_TAR)('single-file gzip', () => {
  const root = mkdtempSync(join(tmpdir(), 'oa-gz-'))
  const content = 'one file, no tar\n'
  writeFileSync(join(root, 'one.txt'), content, 'utf-8')
  execFileSync('gzip', ['-k', 'one.txt'], { cwd: root })
  const gz = new Uint8Array(readFileSync(join(root, 'one.txt.gz')))

  it('opens as a single entry', async () => {
    const opened = await openInBrowser('one.txt.gz', gz, LIMIT)
    expect(opened.format).toBe('GZ')
    expect(opened.summary.fileCount).toBe(1)
    expect(opened.summary.entries[0].name).toBe('one.txt')
    expect(new TextDecoder().decode(await opened.read(opened.summary.entries[0]))).toBe(content)
  })
})

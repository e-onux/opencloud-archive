// ZIP reader tests. Fixture archives are built BY HAND here: using a ZIP
// library would test the library instead of the reader.

import { describe, expect, it } from 'vitest'
import {
  crc32, dosDate, entryBytes, entryGate, readZip, safePath, totalGate, ArchiveEntry
} from '../src/zip'

interface Fixture {
  name: string
  data?: Uint8Array
  /** 0 = stored, 8 = deflate. */
  method?: number
  flags?: number
  /** To corrupt the CRC on purpose. */
  crcOverride?: number
  externalAttributes?: number
  /** Pre-compressed bytes, to fake a bomb. */
  compressed?: Uint8Array
  sizeOverride?: number
}

const bytes = (s: string) => new TextEncoder().encode(s)

async function deflate(input: Uint8Array): Promise<Uint8Array> {
  const stream = new Blob([input as BlobPart])
    .stream()
    .pipeThrough(new CompressionStream('deflate-raw'))
  return new Uint8Array(await new Response(stream).arrayBuffer())
}

async function buildZip(
  fixtures: Fixture[],
  eocdOverride?: Partial<{ count: number; offset: number }>
): Promise<Uint8Array> {
  const parts: Uint8Array[] = []
  const central: Uint8Array[] = []
  let offset = 0

  for (const fixture of fixtures) {
    const plain = fixture.data ?? new Uint8Array(0)
    const method = fixture.method ?? 0
    const payload = fixture.compressed ?? (method === 8 ? await deflate(plain) : plain)
    const name = bytes(fixture.name)
    const crc = fixture.crcOverride ?? crc32(plain)
    const size = fixture.sizeOverride ?? plain.length

    const local = new Uint8Array(30 + name.length)
    const lv = new DataView(local.buffer)
    lv.setUint32(0, 0x04034b50, true)
    lv.setUint16(4, 20, true)
    lv.setUint16(6, fixture.flags ?? 0, true)
    lv.setUint16(8, method, true)
    lv.setUint16(10, 0x6000, true)
    lv.setUint16(12, 0x5a21, true)
    lv.setUint32(14, crc, true)
    lv.setUint32(18, payload.length, true)
    lv.setUint32(22, size, true)
    lv.setUint16(26, name.length, true)
    local.set(name, 30)

    const entry = new Uint8Array(46 + name.length)
    const cv = new DataView(entry.buffer)
    cv.setUint32(0, 0x02014b50, true)
    cv.setUint16(4, 20, true)
    cv.setUint16(6, 20, true)
    cv.setUint16(8, fixture.flags ?? 0, true)
    cv.setUint16(10, method, true)
    cv.setUint16(12, 0x6000, true)
    cv.setUint16(14, 0x5a21, true)
    cv.setUint32(16, crc, true)
    cv.setUint32(20, payload.length, true)
    cv.setUint32(24, size, true)
    cv.setUint16(28, name.length, true)
    cv.setUint32(38, fixture.externalAttributes ?? 0, true)
    cv.setUint32(42, offset, true)
    entry.set(name, 46)

    parts.push(local, payload)
    central.push(entry)
    offset += local.length + payload.length
  }

  const centralSize = central.reduce((sum, part) => sum + part.length, 0)
  const eocd = new Uint8Array(22)
  const ev = new DataView(eocd.buffer)
  ev.setUint32(0, 0x06054b50, true)
  ev.setUint16(8, eocdOverride?.count ?? fixtures.length, true)
  ev.setUint16(10, eocdOverride?.count ?? fixtures.length, true)
  ev.setUint32(12, centralSize, true)
  ev.setUint32(16, eocdOverride?.offset ?? offset, true)

  const all = [...parts, ...central, eocd]
  const total = all.reduce((sum, part) => sum + part.length, 0)
  const out = new Uint8Array(total)
  let at = 0
  for (const part of all) {
    out.set(part, at)
    at += part.length
  }
  return out
}

const LIMITS = { maxEntryBytes: 1024 * 1024, maxTotalBytes: 4 * 1024 * 1024, maxRatio: 100 }

describe('safePath', () => {
  it('keeps a normal path', () => {
    expect(safePath('folder/sub/file.txt')).toBe('folder/sub/file.txt')
    expect(safePath('./a//b.txt')).toBe('a/b.txt')
  })

  it('REFUSES zip slip attempts', () => {
    for (const hostile of ['../etc/passwd', 'a/../../b', '/etc/passwd', 'C:/Windows/x.dll', '..', '']) {
      expect(safePath(hostile)).toBeNull()
    }
  })

  it('converts backslashes but still refuses traversal', () => {
    expect(safePath('folder\\file.txt')).toBe('folder/file.txt')
    expect(safePath('..\\..\\x')).toBeNull()
  })

  it('refuses control characters', () => {
    expect(safePath('a\u0000b')).toBeNull()
    expect(safePath('a\nb')).toBeNull()
  })
})

describe('dosDate', () => {
  it('reads the DOS pair', () => {
    expect(dosDate(0x5a21, 0x6000)).toBe('2025-01-01 12:00:00')
  })

  it('returns empty on an invalid date', () => {
    expect(dosDate(0, 0)).toBe('')
  })
})

describe('readZip', () => {
  it('lists entries, sizes and directories', async () => {
    const zip = await buildZip([
      { name: 'note.txt', data: bytes('hello') },
      { name: 'folder/', externalAttributes: 0x10 },
      { name: 'folder/inner.csv', data: bytes('a,b\n1,2\n'), method: 8 }
    ])
    const summary = readZip(zip)
    expect(summary.entries.map((e) => e.name)).toEqual(['note.txt', 'folder/', 'folder/inner.csv'])
    expect(summary.fileCount).toBe(2)
    expect(summary.directoryCount).toBe(1)
    expect(summary.totalBytes).toBe('hello'.length + 'a,b\n1,2\n'.length)
    expect(summary.entries[2].method).toBe(8)
    expect(summary.warnings).toEqual([])
  })

  it('refuses data that is not a ZIP', () => {
    expect(() => readZip(bytes('this is not a zip, just text'))).toThrow(/end-of-directory/)
    expect(() => readZip(new Uint8Array(4))).toThrow(/too small/)
  })

  it('STOPS on a ZIP64 marker instead of guessing', async () => {
    const zip = await buildZip([{ name: 'a.txt', data: bytes('x') }], { count: 0xffff })
    expect(() => readZip(zip)).toThrow(/ZIP64/)
  })

  it('flags an encrypted entry and warns', async () => {
    const zip = await buildZip([{ name: 'secret.txt', data: bytes('x'), flags: 0x0001 }])
    const summary = readZip(zip)
    expect(summary.entries[0].encrypted).toBe(true)
    expect(summary.warnings.join(' ')).toMatch(/password/)
  })

  it('marks an unsafe name as not extractable and warns', async () => {
    const zip = await buildZip([{ name: '../escape.txt', data: bytes('x') }])
    const summary = readZip(zip)
    expect(summary.entries[0].safeName).toBeNull()
    expect(summary.warnings.join(' ')).toMatch(/unsafe names/)
  })
})

describe('entryBytes', () => {
  it('reads stored and deflated entries', async () => {
    const long = 'compressible text '.repeat(20)
    const zip = await buildZip([
      { name: 'plain.txt', data: bytes('plain data') },
      { name: 'packed.txt', data: bytes(long), method: 8 }
    ])
    const summary = readZip(zip)
    expect(new TextDecoder().decode(await entryBytes(zip, summary.entries[0]))).toBe('plain data')
    expect(new TextDecoder().decode(await entryBytes(zip, summary.entries[1]))).toBe(long)
  })

  it('FAILS on a CRC mismatch, so a damaged file is never written', async () => {
    const zip = await buildZip([{ name: 'broken.txt', data: bytes('content'), crcOverride: 0x12345678 }])
    const summary = readZip(zip)
    await expect(entryBytes(zip, summary.entries[0])).rejects.toThrow(/CRC/)
  })

  it('FAILS on a size mismatch', async () => {
    const zip = await buildZip([{ name: 'wrong.txt', data: bytes('abc'), sizeOverride: 99 }])
    const summary = readZip(zip)
    await expect(entryBytes(zip, summary.entries[0])).rejects.toThrow(/size mismatch/)
  })
})

describe('gates', () => {
  it('blocks directories, passwords, unsafe names and unknown methods', async () => {
    const zip = await buildZip([
      { name: 'dir/', externalAttributes: 0x10 },
      { name: 'secret.txt', data: bytes('x'), flags: 0x0001 },
      { name: '../escape.txt', data: bytes('x') },
      { name: 'lzma.bin', data: bytes('x'), method: 14 }
    ])
    const summary = readZip(zip)
    expect(entryGate(summary.entries[0], LIMITS)).toBe('directory')
    expect(entryGate(summary.entries[1], LIMITS)).toMatch(/password/)
    expect(entryGate(summary.entries[2], LIMITS)).toMatch(/unsafe/)
    expect(entryGate(summary.entries[3], LIMITS)).toMatch(/method 14/)
  })

  it('lets a normal entry through (POSITIVE control)', async () => {
    const zip = await buildZip([{ name: 'fine.txt', data: bytes('x'), method: 8 }])
    const summary = readZip(zip)
    expect(entryGate(summary.entries[0], LIMITS)).toBeNull()
  })

  it('catches the single-file limit and the bomb ratio', () => {
    const base: ArchiveEntry = {
      name: 'big.bin', safeName: 'big.bin', isDirectory: false, size: 10 * 1024 * 1024,
      compressedSize: 1000, method: 8, crc: 0, encrypted: false, modified: '', offset: 0
    }
    expect(entryGate(base, LIMITS)).toMatch(/single-file limit/)
    expect(entryGate({ ...base, size: 500 * 1024, compressedSize: 100 }, LIMITS)).toMatch(/ratio/)
  })

  it('catches the total limit', () => {
    const entry = (size: number): ArchiveEntry => ({
      name: 'a', safeName: 'a', isDirectory: false, size, compressedSize: size, method: 0,
      crc: 0, encrypted: false, modified: '', offset: 0
    })
    expect(totalGate([entry(1024)], LIMITS)).toBeNull()
    expect(totalGate([entry(3 * 1024 * 1024), entry(2 * 1024 * 1024)], LIMITS)).toMatch(/total limit/)
  })
})

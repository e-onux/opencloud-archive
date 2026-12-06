// Client for the companion extraction service.
//
// The service exists for the formats a browser has no codec for (rar, 7z, bz2,
// xz, zst) and for archives too large for a tab. It is mounted on the SAME
// origin as OpenCloud, so this is a same-origin fetch with the user's own
// access token: no CORS, no second credential, and the service authorises
// every read and write by calling OpenCloud back with that token.

import { ArchiveEntry, ArchiveSummary, safePath } from './zip'

export interface ServiceEntry {
  name: string
  size: number
  isDir: boolean
  skipped?: string
}

export interface OpenResult {
  openId: string
  tool: string
  entries: ServiceEntry[]
  totalBytes: number
  fileCount: number
  scanning: string
  expiresInSeconds: number
}

export interface WriteResult {
  ok: boolean
  written: number
  targetFolder: string
  infected: number
  scanning: string
  results: { name: string; ok: boolean; reason?: string; flagged?: string }[]
}

export type RenderFormat = 'pdf' | 'png' | 'txt'

const RENDER_TYPES: Record<RenderFormat, string> = {
  pdf: 'application/pdf',
  png: 'image/png',
  txt: 'text/plain'
}

/**
 * The rendered bytes, typed by what WE asked for rather than by whatever
 * Content-Type came back. The result is shown in an iframe through a blob: URL
 * on OpenCloud's origin, so a reply that claimed to be HTML must not be able to
 * become a page there.
 */
async function renderedBlob(response: Response, format: RenderFormat): Promise<Blob> {
  return new Blob([await response.arrayBuffer()], { type: RENDER_TYPES[format] })
}

export class ServiceClient {
  constructor(
    private readonly basePath: string,
    private readonly token: () => string
  ) {}

  private headers(extra: Record<string, string> = {}): Record<string, string> {
    return { Authorization: `Bearer ${this.token()}`, ...extra }
  }

  private async json<T>(path: string, init: RequestInit): Promise<T> {
    const response = await fetch(`${this.basePath}${path}`, init)
    const text = await response.text()
    let body: unknown = null
    try {
      body = text ? JSON.parse(text) : null
    } catch {
      // The service always answers JSON; anything else means a proxy or a
      // crash spoke instead, and the status code is the only honest detail.
      throw new Error(`Service answered HTTP ${response.status} with a non-JSON body.`)
    }
    if (!response.ok) {
      const data = body as { error?: string; detail?: string }
      throw new Error(data?.error ? `${data.error}${data.detail ? `: ${data.detail}` : ''}` : `HTTP ${response.status}`)
    }
    return body as T
  }

  /** Is the service there, and what can this deployment do? */
  async health(): Promise<Record<string, unknown>> {
    return this.json(`/health`, { method: 'GET' })
  }

  /** Extract on the server and get the entry list. */
  async open(fileId: string, fileName: string): Promise<OpenResult> {
    return this.json(`/v1/open`, {
      method: 'POST',
      headers: this.headers({ 'Content-Type': 'application/json' }),
      body: JSON.stringify({ fileId, fileName })
    })
  }

  /** First bytes of one entry, for previewing. */
  async entry(openId: string, name: string, maxBytes: number): Promise<Uint8Array> {
    const query = `?name=${encodeURIComponent(name)}&max=${maxBytes}`
    const response = await fetch(`${this.basePath}/v1/open/${openId}/entry${query}`, {
      method: 'GET',
      headers: this.headers()
    })
    if (!response.ok) {
      throw new Error(`Entry could not be read (HTTP ${response.status}).`)
    }
    return new Uint8Array(await response.arrayBuffer())
  }

  /**
   * Render an office document that the SERVICE already holds, as PDF (or png
   * / txt). Nothing is written to the cloud: the bytes go to the
   * converter and come straight back.
   */
  async office(openId: string, name: string, format: RenderFormat = 'pdf'): Promise<Blob> {
    const query = `?name=${encodeURIComponent(name)}&format=${format}`
    const response = await fetch(`${this.basePath}/v1/open/${openId}/office${query}`, {
      method: 'GET',
      headers: this.headers()
    })
    if (!response.ok) {
      throw new Error(`Document could not be rendered (HTTP ${response.status}).`)
    }
    return renderedBlob(response, format)
  }

  /**
   * Render office bytes the BROWSER already holds. The browser half opens zip
   * and tar itself, so it has the document but no way to render it; this
   * avoids opening the same archive a second time on the server.
   */
  async convert(bytes: Uint8Array, name: string, format: RenderFormat = 'pdf'): Promise<Blob> {
    const query = `?name=${encodeURIComponent(name)}&format=${format}`
    const response = await fetch(`${this.basePath}/v1/convert${query}`, {
      method: 'POST',
      headers: this.headers({ 'Content-Type': 'application/octet-stream' }),
      body: bytes as BodyInit
    })
    if (!response.ok) {
      throw new Error(`Document could not be rendered (HTTP ${response.status}).`)
    }
    return renderedBlob(response, format)
  }

  /** Write the chosen entries into a target folder, as the user. */
  async write(
    openId: string,
    targetFolderId: string,
    targetFolderName: string,
    names?: string[]
  ): Promise<WriteResult> {
    return this.json(`/v1/write`, {
      method: 'POST',
      headers: this.headers({ 'Content-Type': 'application/json' }),
      body: JSON.stringify({ openId, targetFolderId, targetFolderName, names })
    })
  }

  /** Drop the extraction early; the service also expires it on its own. */
  async close(openId: string): Promise<void> {
    try {
      await fetch(`${this.basePath}/v1/open/${openId}`, {
        method: 'DELETE',
        headers: this.headers()
      })
    } catch {
      // Best effort: the server drops the directory on its TTL anyway.
    }
  }
}

/** Turn the service's entry list into the shape the panel already knows. */
export function toSummary(result: OpenResult, warnings: string[] = []): ArchiveSummary {
  const entries: ArchiveEntry[] = result.entries.map((item) => ({
    name: item.name,
    safeName: item.isDir ? null : safePath(item.name.replace(/\/+$/, '')),
    isDirectory: item.isDir,
    size: item.size,
    // The server already decompressed; there is no per-entry ratio to judge.
    compressedSize: item.size,
    method: 0,
    crc: 0,
    encrypted: false,
    modified: '',
    offset: 0
  }))
  return {
    entries,
    warnings,
    totalBytes: result.totalBytes,
    fileCount: entries.filter((e) => !e.isDirectory).length,
    directoryCount: entries.filter((e) => e.isDirectory).length
  }
}

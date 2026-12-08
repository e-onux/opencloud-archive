<script setup lang="ts">
// Sidebar panel: list an archive's contents without extracting them, preview
// one entry, extract the selected ones (or all) into a folder beside it.
//
// DESIGN NOTES
//  * Subject: looking inside a container. The question is always the same -
//    what is in here, and which of it do I want outside.
//  * Audience: people working in the OpenCloud files view.
//  * Tone: quiet and part of the interface; the panel should not compete with
//    the file list for attention.
//  * Medium: a narrow sidebar column, light and dark theme.
// The palette therefore comes from OpenCloud's own role variables
// (--color-role-*), with no new brand colour. Colour only ever carries status,
// and never carries it alone: a blocked entry also states its reason in words.

import { computed, onBeforeUnmount, ref, unref, watch } from 'vue'
import { useGettext } from 'vue3-gettext'
import { Resource } from '@opencloud-eu/web-client'
import {
  eventBus,
  ResourceIcon,
  useAuthStore,
  useClientService,
  useConfigStore
} from '@opencloud-eu/web-pkg'
import { ArchiveEntry, entryGate, totalGate } from './zip'
import { OpenedArchive, openInBrowser, openOnService } from './archive'
import { ServiceClient } from './service'
import { downloadArchive, targetFolderName, writeEntries, WriteOutcome } from './cloud'
import { extensionOf, formatSize, imageUrl, looksLikeText, mimeOf, previewKind } from './preview'
import { isBrowserArchive, Settings } from './config'

const props = defineProps<{ resource: Resource; settings: Settings }>()

/**
 * A resource-shaped object for the host's `ResourceIcon`, so an entry inside
 * the archive carries the same icon the same file carries in the file list.
 * It is not a real resource and never leaves this component.
 */
function iconResource(name: string, isFolder = false): Resource {
  const base = name.replace(/\/+$/, '').split('/').pop() || name
  return {
    id: name,
    name: base,
    path: name,
    extension: isFolder ? '' : extensionOf(base),
    type: isFolder ? 'folder' : 'file',
    isFolder,
    mimeType: isFolder ? 'httpd/unix-directory' : mimeOf(base)
  } as unknown as Resource
}

const { $gettext, $ngettext } = useGettext()
const clientService = useClientService()
const configStore = useConfigStore()
const authStore = useAuthStore()

const opened = ref<OpenedArchive | null>(null)
/** Kept only for browser-read archives, so the file is fetched once. */
const archiveBytes = ref<Uint8Array | null>(null)
const loading = ref(false)
const error = ref('')
const selected = ref<Set<string>>(new Set())
const expanded = ref('')
const preview = ref<{ kind: string; text?: string; url?: string; note?: string } | null>(null)
const writing = ref(false)
const progress = ref<{ done: number; total: number; name: string } | null>(null)
const outcomes = ref<WriteOutcome[] | null>(null)
let objectUrl: string | null = null

const limits = computed(() => ({
  maxEntryBytes: props.settings.maxEntryBytes,
  maxTotalBytes: props.settings.maxTotalBytes,
  maxRatio: props.settings.maxRatio
}))

const service = computed(() =>
  props.settings.servicePath
    ? new ServiceClient(props.settings.servicePath, () => unref(authStore.accessToken))
    : null
)

const archiveSize = computed(() => {
  const size = props.resource?.size
  return typeof size === 'string' ? parseInt(size, 10) || 0 : size || 0
})
const summary = computed(() => unref(opened)?.summary ?? null)
const files = computed(() => (unref(summary)?.entries ?? []).filter((e) => !e.isDirectory))
const chosen = computed(() => unref(files).filter((e) => unref(selected).has(e.name)))
const folder = computed(() => targetFolderName(props.resource?.name || ''))
const writable = computed(() => !!props.resource?.parentFolderId)
/**
 * Where this archive will be opened. A browser-readable format that is too
 * large for a tab still goes to the service, which is the whole reason the
 * service also helps with zip.
 */
const route = computed<'browser' | 'service' | 'unsupported'>(() => {
  const name = props.resource?.name || ''
  const small = unref(archiveSize) <= props.settings.maxArchiveBytes
  if (isBrowserArchive(name) && small) {
    return 'browser'
  }
  return unref(service) ? 'service' : 'unsupported'
})

function releaseUrl() {
  if (objectUrl) {
    URL.revokeObjectURL(objectUrl)
    objectUrl = null
  }
}

async function reset() {
  const previous = unref(opened)
  opened.value = null
  archiveBytes.value = null
  error.value = ''
  selected.value = new Set()
  expanded.value = ''
  preview.value = null
  outcomes.value = null
  progress.value = null
  releaseUrl()
  // Let the service drop its temp directory instead of waiting for the TTL.
  await previous?.close()
}

async function open() {
  if (unref(loading)) {
    return
  }
  loading.value = true
  error.value = ''
  try {
    if (unref(route) === 'service') {
      opened.value = await openOnService(
        unref(service) as ServiceClient,
        props.resource.id as string,
        props.resource.name || 'archive',
        props.settings.previewBytes
      )
    } else {
      const bytes = await downloadArchive(
        clientService,
        unref(configStore.serverUrl),
        props.resource
      )
      archiveBytes.value = bytes
      opened.value = await openInBrowser(
        props.resource.name || '',
        bytes,
        props.settings.maxTotalBytes
      )
    }
  } catch (e) {
    error.value = (e as Error)?.message || $gettext('The archive could not be opened.')
  } finally {
    loading.value = false
  }
}

async function show(entry: ArchiveEntry) {
  if (unref(expanded) === entry.name) {
    expanded.value = ''
    preview.value = null
    releaseUrl()
    return
  }
  expanded.value = entry.name
  preview.value = null
  releaseUrl()
  const blocked = entryGate(entry, unref(limits))
  if (blocked && blocked !== 'directory') {
    preview.value = { kind: 'blocked', note: blocked }
    return
  }
  try {
    const bytes = await (unref(opened) as OpenedArchive).read(entry, props.settings.previewBytes)
    let kind = previewKind(entry.name)
    if (kind === 'none' && looksLikeText(bytes)) {
      kind = 'text'
    }
    if (kind === 'text') {
      const slice = bytes.subarray(0, props.settings.previewBytes)
      preview.value = {
        kind: 'text',
        text: new TextDecoder('utf-8').decode(slice),
        note:
          entry.size > slice.length
            ? $gettext('Showing the first %{size}.', { size: formatSize(slice.length) })
            : undefined
      }
      return
    }
    if (kind === 'image') {
      objectUrl = imageUrl(bytes, entry.name)
      preview.value = { kind, url: objectUrl }
      return
    }
    if (kind === 'pdf') {
      objectUrl = URL.createObjectURL(new Blob([bytes as BlobPart], { type: 'application/pdf' }))
      preview.value = { kind, url: objectUrl }
      return
    }
    preview.value = { kind: 'none' }
  } catch (e) {
    preview.value = { kind: 'blocked', note: (e as Error)?.message || $gettext('Unreadable.') }
  }
}

function toggle(entry: ArchiveEntry) {
  const next = new Set(unref(selected))
  next.has(entry.name) ? next.delete(entry.name) : next.add(entry.name)
  selected.value = next
}

function selectAll(on: boolean) {
  selected.value = on ? new Set(unref(files).map((e) => e.name)) : new Set()
}

/** Ask the files view behind this panel to re-read the current folder. */
function reloadFileList() {
  eventBus.publish('app.files.list.load')
}

async function extract(entries: ArchiveEntry[]) {
  const current = unref(opened)
  if (!entries.length || unref(writing) || !current) {
    return
  }
  const blocked = totalGate(entries, unref(limits))
  if (blocked) {
    error.value = blocked
    return
  }
  writing.value = true
  error.value = ''
  outcomes.value = null
  try {
    if (current.source === 'service') {
      // The service already holds the extracted tree; it writes the files
      // itself, as the user, which also keeps big archives out of this tab.
      const result = await (unref(service) as ServiceClient).write(
        current.openId as string,
        props.resource.parentFolderId as string,
        unref(folder),
        entries.length === unref(files).length ? undefined : entries.map((e) => e.name)
      )
      outcomes.value = result.results.map((item) => ({
        name: item.name,
        ok: item.ok,
        reason: item.flagged ? `${item.reason ?? ''} ${item.flagged}`.trim() : item.reason
      }))
      if (result.infected > 0) {
        error.value = $ngettext(
          '%{n} entry was reported by the virus scanner.',
          '%{n} entries were reported by the virus scanner.',
          result.infected,
          { n: String(result.infected) }
        )
      }
      // The extraction is consumed server-side after a write.
      opened.value = null
      await open()
    } else {
      outcomes.value = await writeEntries(
        clientService,
        unref(configStore.serverUrl),
        props.resource.parentFolderId as string,
        unref(folder),
        entries,
        unref(limits),
        (entry) => current.read(entry),
        mimeOf,
        (done, total, name) => {
          progress.value = { done, total, name }
        }
      )
    }
  } catch (e) {
    error.value = (e as Error)?.message || $gettext('The extraction did not finish.')
  } finally {
    writing.value = false
    progress.value = null
    // MEASURED: without this the extracted files are on the server but not on
    // the screen. The panel writes through WebDAV, which the file list behind
    // it knows nothing about, so it kept showing the folder as it was and the
    // only way to see the result was to reload the page. The full-page view
    // does not have the problem because leaving it re-enters the folder.
    reloadFileList()
  }
}

const written = computed(() => (unref(outcomes) ?? []).filter((o) => o.ok).length)
const failed = computed(() => (unref(outcomes) ?? []).filter((o) => !o.ok))

watch(
  () => props.resource?.id,
  async () => {
    await reset()
    // Open small archives straight away; for a large one, downloading or
    // occupying the server is the user's call.
    if (unref(route) === 'browser' && unref(archiveSize) > 0 && unref(archiveSize) <= 8 * 1024 * 1024) {
      open()
    }
  },
  { immediate: true }
)

onBeforeUnmount(() => {
  releaseUrl()
  unref(opened)?.close()
})
</script>

<template>
  <div class="oa-panel">
    <p v-if="route === 'unsupported'" class="oa-status">
      {{
        $gettext(
          'This format needs the archive service, which is not configured in this installation.'
        )
      }}
    </p>

    <template v-else>
      <p v-if="loading" class="oa-status">
        {{
          route === 'service'
            ? $gettext('Extracting on the server…')
            : $gettext('Reading the archive…')
        }}
      </p>

      <oc-button
        v-else-if="!opened"
        appearance="filled"
        color-role="primary"
        size="small"
        @click="open"
      >
        <oc-icon name="folder-zip" fill-type="line" />
        <span>
          {{
            route === 'service'
              ? $gettext('Open on the server (%{size})', { size: formatSize(archiveSize) })
              : $gettext('Open contents (%{size})', { size: formatSize(archiveSize) })
          }}
        </span>
      </oc-button>

      <template v-if="opened && summary">
        <p class="oa-status">
          {{
            $gettext('%{format} · %{files}, %{dirs} · %{size} unpacked', {
              format: opened.format,
              files: $ngettext('%{n} file', '%{n} files', summary.fileCount, {
                n: String(summary.fileCount)
              }),
              dirs: $ngettext('%{n} folder', '%{n} folders', summary.directoryCount, {
                n: String(summary.directoryCount)
              }),
              size: formatSize(summary.totalBytes)
            })
          }}
          <template v-if="opened.source === 'service'">
            · {{ $gettext('opened on the server') }}
          </template>
        </p>
        <p v-for="note in summary.warnings" :key="note" class="oa-note">{{ note }}</p>

        <div class="oa-tools">
          <oc-button appearance="raw" size="small" @click="selectAll(selected.size !== files.length)">
            {{
              selected.size !== files.length
                ? $gettext('Select all')
                : $gettext('Clear selection')
            }}
          </oc-button>
          <span class="oa-aside">{{ $gettext('%{n} selected', { n: String(selected.size) }) }}</span>
        </div>

        <ul class="oa-list">
          <li v-for="entry in summary.entries" :key="entry.name" :class="{ 'oa-dir': entry.isDirectory }">
            <template v-if="entry.isDirectory">
              <span class="oa-name" :title="entry.name">
                <resource-icon :resource="iconResource(entry.name, true)" size-class="size-5" />
                <span class="oa-name-text">{{ entry.name }}</span>
              </span>
            </template>
            <template v-else>
              <oc-checkbox
                class="oa-check"
                :model-value="selected.has(entry.name)"
                :label="entry.name"
                label-hidden
                size="small"
                @update:model-value="toggle(entry)"
              />
              <button class="oa-name oa-clickable" :title="entry.name" @click="show(entry)">
                <resource-icon :resource="iconResource(entry.name)" size-class="size-5" />
                <span class="oa-name-text">{{ entry.name }}</span>
              </button>
              <span class="oa-aside">
                {{ formatSize(entry.size) }}
                <template v-if="entry.encrypted"> · {{ $gettext('password') }}</template>
              </span>
            </template>

            <div v-if="expanded === entry.name && preview" class="oa-preview">
              <pre v-if="preview.kind === 'text'" class="oa-text">{{ preview.text }}</pre>
              <img
                v-else-if="preview.kind === 'image'"
                :src="preview.url"
                :alt="entry.name"
                class="oa-image"
              />
              <a
                v-else-if="preview.kind === 'pdf'"
                :href="preview.url"
                target="_blank"
                rel="noopener"
                class="oa-small"
              >
                {{ $gettext('Open the PDF in a new tab') }}
              </a>
              <p v-else-if="preview.kind === 'blocked'" class="oa-note">
                {{ $gettext('Could not open: %{reason}', { reason: preview.note || '' }) }}
              </p>
              <p v-else class="oa-aside">
                {{ $gettext('No preview for this type; extract it to open it.') }}
              </p>
              <p v-if="preview.note && preview.kind === 'text'" class="oa-aside">
                {{ preview.note }}
              </p>
            </div>
          </li>
        </ul>

        <p v-if="!writable" class="oa-note">
          {{ $gettext('The parent folder of this file is unknown, so nothing can be extracted.') }}
        </p>
        <template v-else>
          <p class="oa-aside">
            {{
              $gettext('Target: %{folder}/ (beside the archive, existing files are overwritten)', {
                folder
              })
            }}
          </p>
          <div class="oa-tools">
            <oc-button
              appearance="filled"
              color-role="primary"
              size="small"
              :disabled="writing || !chosen.length"
              @click="extract(chosen)"
            >
              {{ $gettext('Extract selected (%{n})', { n: String(chosen.length) }) }}
            </oc-button>
            <oc-button appearance="outline" size="small" :disabled="writing" @click="extract(files)">
              {{ $gettext('Extract all') }}
            </oc-button>
          </div>
        </template>

        <p v-if="progress" class="oa-status">
          {{
            $gettext('Extracting %{done}/%{total}: %{name}', {
              done: String(progress.done),
              total: String(progress.total),
              name: progress.name
            })
          }}
        </p>
        <p v-else-if="writing" class="oa-status">{{ $gettext('Writing on the server…') }}</p>

        <template v-if="outcomes">
          <p class="oa-status">
            {{ $ngettext('%{n} file extracted.', '%{n} files extracted.', written, { n: String(written) }) }}
            <template v-if="failed.length">
              {{ $ngettext('%{n} was not:', '%{n} were not:', failed.length, { n: String(failed.length) }) }}
            </template>
          </p>
          <ul v-if="failed.length" class="oa-list oa-failed">
            <li v-for="item in failed" :key="item.name">
              <span class="oa-name" :title="item.name">{{ item.name }}</span>
              <span class="oa-aside">{{ item.reason }}</span>
            </li>
          </ul>
        </template>
      </template>

      <p v-if="error" class="oa-error">{{ error }}</p>
    </template>
  </div>
</template>

<style scoped>
.oa-panel {
  display: flex;
  flex-direction: column;
  gap: 0.5rem;
  font-size: var(--font-size-small, 0.875rem);
  color: var(--color-role-on-surface);
}
.oa-status {
  margin: 0;
  color: var(--color-role-on-surface-variant);
}
.oa-aside {
  color: var(--color-role-on-surface-variant);
  font-variant-numeric: tabular-nums;
}
.oa-note {
  margin: 0;
  color: var(--color-role-on-surface-variant);
  border-left: 2px solid var(--color-role-outline);
  padding-left: 0.5rem;
}
.oa-error {
  margin: 0;
  color: var(--color-role-error);
}
.oa-tools {
  display: flex;
  align-items: center;
  gap: 0.5rem;
  flex-wrap: wrap;
}
.oa-button,
.oa-small {
  background: var(--color-role-secondary-container);
  color: var(--color-role-on-secondary-container);
  border: 1px solid var(--color-role-outline-variant);
  border-radius: 0.25rem;
  padding: 0.25rem 0.5rem;
  cursor: pointer;
  font: inherit;
}
.oa-small {
  background: transparent;
  color: var(--color-role-on-surface-variant);
}
.oa-button:disabled {
  opacity: 0.5;
  cursor: default;
}
.oa-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
}
.oa-list li {
  display: grid;
  grid-template-columns: auto 1fr auto;
  align-items: baseline;
  gap: 0.35rem;
  padding: 0.2rem 0;
  border-top: 1px solid var(--color-role-outline-variant);
}
.oa-list li.oa-dir {
  grid-template-columns: 1fr;
  color: var(--color-role-on-surface-variant);
}
.oa-check {
  margin: 0;
}
.oa-name {
  display: inline-flex;
  align-items: center;
  gap: 0.35rem;
  min-width: 0;
  text-align: left;
}
.oa-name-text {
  overflow: hidden;
  text-overflow: ellipsis;
  overflow-wrap: anywhere;
}
.oa-clickable {
  background: none;
  border: none;
  padding: 0;
  color: inherit;
  font: inherit;
  cursor: pointer;
}
.oa-clickable:hover .oa-name-text {
  text-decoration: underline;
  text-decoration-color: var(--color-role-outline);
}
.oa-preview {
  grid-column: 1 / -1;
  background: var(--color-role-surface-container);
  border-radius: 0.25rem;
  padding: 0.4rem;
}
.oa-text {
  margin: 0;
  max-height: 16rem;
  overflow: auto;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  font-family: var(--font-family-mono, monospace);
  font-size: 0.8125rem;
}
.oa-image {
  max-width: 100%;
  height: auto;
  display: block;
}
.oa-failed .oa-aside {
  color: var(--color-role-error);
}
</style>

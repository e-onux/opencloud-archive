<script setup lang="ts">
// Full-page archive browser: walk an archive the way you walk a folder.
//
// WHY A PAGE AND NOT ONLY A SIDEBAR: people expect an archive to open the way
// it does in a file manager - go into a folder, come back out, look at a
// document, take out what they need. A narrow sidebar column can list an
// archive, but it cannot be browsed. The sidebar panel stays for a quick look;
// this is the view for actually working in one.
//
// DESIGN RATIONALE (the four questions, answered before anything was styled)
//  1. SUBJECT: a working surface, not a report. People come here to find one
//     file and get it out, usually in a hurry.
//  2. AUDIENCE: OpenCloud users, and the OpenCloud community this is offered
//     to. They already know the product's look and read it fluently; anything
//     foreign costs them a moment of "what is this".
//  3. TONE: continuity, with one deliberate exception. The page must feel like
//     the file list it was opened from, EXCEPT where it has to say "you are
//     inside an archive" - because mistaking an archive for a folder is the
//     one error that costs real work (editing a file that is not there yet).
//  4. MEDIUM: the OpenCloud web app, light and dark, wide screens and narrow.
//
// So: no palette of our own, no font of our own, no shapes of our own. The
// page is built from OpenCloud's own components (`oc-table`, `oc-breadcrumb`,
// `oc-button`, `oc-checkbox`, `oc-icon`, `ResourceIcon`), which carry the
// host's CSS, and the little layout left over uses the host's role variables
// (`--color-role-*`), which follow the user's theme. The one deviation is the
// archive strip under the bar, drawn in the secondary-container role so it
// reads as "a different surface", never as a different product.
//
// The `Oc*` components are NOT imported: OpenCloud registers them globally and
// importing them would bundle a second copy whose icon URL prefix is never set
// (see src/globals.d.ts).

import { computed, onBeforeUnmount, onMounted, ref, unref } from 'vue'
import { useGettext } from 'vue3-gettext'
import { Resource } from '@opencloud-eu/web-client'
import {
  eventBus,
  ResourceIcon,
  useAppDefaults,
  useAuthStore,
  useClientService,
  useConfigStore
} from '@opencloud-eu/web-pkg'
import type { BreadcrumbItem, FieldType } from '@opencloud-eu/design-system/helpers'
import { ArchiveEntry, entryGate, totalGate } from './zip'
import { OpenedArchive, openInBrowser, openOnService } from './archive'
import { ServiceClient } from './service'
import { downloadArchive, targetFolderName, writeEntries, WriteOutcome } from './cloud'
import { breadcrumbs, filesUnder, listDirectory, parentOf, TreeRow } from './tree'
import { extensionOf, formatSize, imageUrl, isOfficeDocument, looksLikeText, mimeOf, previewKind } from './preview'
import { isBrowserArchive } from './config'
import { useSettings } from './settings'

/** A row as the table sees it: a tree row that also carries an `id`. */
type Row = TreeRow & { id: string }

const { $gettext, $ngettext } = useGettext()
const clientService = useClientService()
const configStore = useConfigStore()
const authStore = useAuthStore()
const { currentFileContext, getFileInfo, closeApp } = useAppDefaults({ applicationId: 'archive' })

const settings = useSettings()
const resource = ref<Resource | null>(null)
const opened = ref<OpenedArchive | null>(null)
const loading = ref(true)
const error = ref('')
const directory = ref('')
const selected = ref<Set<string>>(new Set())
const active = ref<TreeRow | null>(null)
const preview = ref<{ kind: string; text?: string; url?: string; note?: string } | null>(null)
const previewLoading = ref(false)
const writing = ref(false)
const progress = ref<{ done: number; total: number; name: string } | null>(null)
const outcomes = ref<WriteOutcome[] | null>(null)
let objectUrl: string | null = null

const service = computed(() =>
  unref(settings).servicePath
    ? new ServiceClient(unref(settings).servicePath, () => unref(authStore.accessToken))
    : null
)
const limits = computed(() => ({
  maxEntryBytes: unref(settings).maxEntryBytes,
  maxTotalBytes: unref(settings).maxTotalBytes,
  maxRatio: unref(settings).maxRatio
}))

const entries = computed<ArchiveEntry[]>(() => unref(opened)?.summary.entries ?? [])
const rows = computed<Row[]>(() =>
  listDirectory(unref(entries), unref(directory)).map((row) => ({ ...row, id: row.path }))
)
const archiveName = computed(() => unref(resource)?.name || $gettext('Archive'))
const trail = computed(() => breadcrumbs(unref(directory), unref(archiveName)))
const allFiles = computed(() => unref(entries).filter((e) => !e.isDirectory))
const chosen = computed(() => unref(allFiles).filter((e) => unref(selected).has(e.name)))
const folderName = computed(() => targetFolderName(unref(resource)?.name || ''))
const canWrite = computed(() => !!unref(resource)?.parentFolderId)
const officeReady = computed(() => !!unref(service))

/**
 * The breadcrumb, in the host's own component. The first crumb carries the
 * archive icon, so the trail itself says where the user is even when the
 * strip below has scrolled out of sight.
 */
const crumbItems = computed<BreadcrumbItem[]>(() =>
  unref(trail).map((crumb, index) => ({
    id: `archive-crumb-${index}`,
    text: crumb.label,
    ...(index === 0 ? { icon: 'folder-zip', iconAccessibleLabel: $gettext('Archive') } : {}),
    onClick: () => goTo(crumb.path)
  }))
)

const fields = computed<FieldType[]>(() => [
  { name: 'select', title: '', type: 'slot', width: 'shrink', alignH: 'center' },
  { name: 'name', title: $gettext('Name'), type: 'slot', width: 'expand', wrap: 'truncate' },
  {
    name: 'size',
    title: $gettext('Size'),
    type: 'slot',
    width: 'shrink',
    alignH: 'right',
    wrap: 'nowrap'
  },
  {
    name: 'modified',
    title: $gettext('Modified'),
    type: 'slot',
    width: 'shrink',
    alignH: 'right',
    wrap: 'nowrap'
  }
])

/**
 * A resource-shaped object for the host's `ResourceIcon`, so an entry inside
 * the archive gets exactly the icon the same file would get in the file list.
 * It is not a real resource and never leaves this component.
 */
function iconResource(row: TreeRow): Resource {
  return {
    id: row.path,
    name: row.name,
    path: row.path,
    extension: row.isDirectory ? '' : extensionOf(row.name),
    type: row.isDirectory ? 'folder' : 'file',
    isFolder: row.isDirectory,
    mimeType: row.isDirectory ? 'httpd/unix-directory' : mimeOf(row.name)
  } as unknown as Resource
}

const summaryLine = computed(() => {
  const archive = unref(opened)
  if (!archive) {
    return ''
  }
  const fileCount = archive.summary.fileCount
  return $ngettext(
    '%{format} · %{files} file · %{size} unpacked',
    '%{format} · %{files} files · %{size} unpacked',
    fileCount,
    { format: archive.format, files: String(fileCount), size: formatSize(archive.summary.totalBytes) }
  )
})

function releaseUrl() {
  if (objectUrl) {
    URL.revokeObjectURL(objectUrl)
    objectUrl = null
  }
}

async function load() {
  loading.value = true
  error.value = ''
  try {
    const info = await getFileInfo(currentFileContext)
    resource.value = info
    const name = info.name || ''
    const size = typeof info.size === 'string' ? parseInt(info.size, 10) || 0 : info.size || 0
    const small = size <= unref(settings).maxArchiveBytes

    if (isBrowserArchive(name) && small) {
      const bytes = await downloadArchive(clientService, unref(configStore.serverUrl), info)
      opened.value = await openInBrowser(name, bytes, unref(settings).maxTotalBytes)
    } else if (unref(service)) {
      opened.value = await openOnService(
        unref(service) as ServiceClient,
        info.id as string,
        name,
        unref(settings).previewBytes
      )
    } else {
      throw new Error(
        $gettext('This format needs the archive service, which is not configured here.')
      )
    }
  } catch (e) {
    error.value = (e as Error)?.message || $gettext('The archive could not be opened.')
  } finally {
    loading.value = false
  }
}

function enter(row: TreeRow) {
  if (!row.isDirectory) {
    return
  }
  goTo(row.path)
}

function goTo(path: string) {
  directory.value = path
  active.value = null
  preview.value = null
  releaseUrl()
}

function up() {
  goTo(parentOf(unref(directory)))
}

/** A click anywhere on the row: into a folder, or preview a file. */
function openRow(row: Row) {
  if (row.isDirectory) {
    enter(row)
    return
  }
  void show(row)
}

async function show(row: TreeRow) {
  if (row.isDirectory || !row.entry) {
    return
  }
  active.value = row
  preview.value = null
  releaseUrl()
  const archive = unref(opened)
  if (!archive) {
    return
  }
  const blocked = entryGate(row.entry, unref(limits))
  if (blocked) {
    preview.value = { kind: 'blocked', note: blocked }
    return
  }
  previewLoading.value = true
  try {
    // Office documents are rendered by the converter, which needs the whole
    // file; everything else is previewed from a prefix.
    if (isOfficeDocument(row.name)) {
      if (!unref(officeReady)) {
        preview.value = {
          kind: 'none',
          note: $gettext('Document preview needs the archive service.')
        }
        return
      }
      const client = unref(service) as ServiceClient
      const rendered =
        archive.source === 'service'
          ? await client.office(archive.openId as string, row.path, 'pdf')
          : await client.convert(await archive.read(row.entry, row.entry.size), row.name, 'pdf')
      objectUrl = URL.createObjectURL(rendered)
      preview.value = { kind: 'pdf', url: objectUrl }
      return
    }

    const bytes = await archive.read(row.entry, unref(settings).previewBytes)
    let kind = previewKind(row.name)
    if (kind === 'none' && looksLikeText(bytes)) {
      kind = 'text'
    }
    if (kind === 'text') {
      const slice = bytes.subarray(0, unref(settings).previewBytes)
      preview.value = {
        kind: 'text',
        text: new TextDecoder('utf-8').decode(slice),
        note:
          row.size > slice.length
            ? $gettext('Showing the first %{size}.', { size: formatSize(slice.length) })
            : undefined
      }
      return
    }
    if (kind === 'image') {
      objectUrl = imageUrl(bytes, row.name)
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
  } finally {
    previewLoading.value = false
  }
}

function toggle(row: TreeRow) {
  const next = new Set(unref(selected))
  const names = row.isDirectory
    ? filesUnder(unref(entries), row.path).map((e) => e.name)
    : [row.path]
  const allSelected = names.every((n) => next.has(n))
  for (const name of names) {
    allSelected ? next.delete(name) : next.add(name)
  }
  selected.value = next
}

function isSelected(row: TreeRow): boolean {
  const names = row.isDirectory
    ? filesUnder(unref(entries), row.path).map((e) => e.name)
    : [row.path]
  return names.length > 0 && names.every((n) => unref(selected).has(n))
}

/** The header checkbox: everything in this folder, on or off. */
const allHere = computed(
  () => unref(rows).length > 0 && unref(rows).every((row) => isSelected(row))
)

function toggleAll() {
  const next = new Set(unref(selected))
  const names = filesUnder(unref(entries), unref(directory)).map((e) => e.name)
  const on = !unref(allHere)
  for (const name of names) {
    on ? next.add(name) : next.delete(name)
  }
  selected.value = next
}

async function extract(list: ArchiveEntry[]) {
  const archive = unref(opened)
  const info = unref(resource)
  if (!list.length || unref(writing) || !archive || !info) {
    return
  }
  const blocked = totalGate(list, unref(limits))
  if (blocked) {
    error.value = blocked
    return
  }
  writing.value = true
  error.value = ''
  outcomes.value = null
  try {
    if (archive.source === 'service') {
      const result = await (unref(service) as ServiceClient).write(
        archive.openId as string,
        info.parentFolderId as string,
        unref(folderName),
        list.length === unref(allFiles).length ? undefined : list.map((e) => e.name)
      )
      outcomes.value = result.results.map((item) => ({
        name: item.name,
        ok: item.ok,
        reason: item.flagged ? `${item.reason ?? ''} ${item.flagged}`.trim() : item.reason
      }))
      // A write consumes the server-side extraction, so re-open for more work.
      opened.value = null
      await load()
    } else {
      outcomes.value = await writeEntries(
        clientService,
        unref(configStore.serverUrl),
        info.parentFolderId as string,
        unref(folderName),
        list,
        unref(limits),
        (entry) => archive.read(entry),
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
    // So the folder behind this page already shows the extracted files when
    // the user closes it. See the same note in ArchivePanel.vue.
    eventBus.publish('app.files.list.load')
  }
}

const written = computed(() => (unref(outcomes) ?? []).filter((o) => o.ok).length)
const failed = computed(() => (unref(outcomes) ?? []).filter((o) => !o.ok))

onMounted(load)
onBeforeUnmount(() => {
  releaseUrl()
  unref(opened)?.close()
})
</script>

<template>
  <main class="archive-app">
    <!-- Same shape as the files app bar: breadcrumb left, actions right. -->
    <div id="archive-app-bar" class="archive-app-bar">
      <h1 class="archive-sr-only">{{ archiveName }}</h1>
      <div class="archive-bar-row">
        <div class="archive-bar-left">
          <oc-button
            v-if="directory"
            appearance="raw"
            :aria-label="$gettext('One level up')"
            @click="up"
          >
            <oc-icon name="arrow-left-s" fill-type="line" />
          </oc-button>
          <oc-breadcrumb
            id="archive-breadcrumb"
            :items="crumbItems"
            :aria-label="$gettext('Inside the archive')"
          />
        </div>
        <div class="archive-bar-right">
          <oc-button appearance="outline" @click="closeApp">
            <oc-icon name="close" fill-type="line" />
            <span>{{ $gettext('Close') }}</span>
          </oc-button>
        </div>
      </div>
    </div>

    <!--
      The one deliberate deviation from the file list. Everything above and
      below is OpenCloud; this strip exists so nobody mistakes an archive for
      a folder and expects their edits to land somewhere.
    -->
    <div class="archive-ribbon" role="note">
      <oc-icon name="folder-zip" fill-type="line" class="archive-ribbon-icon" />
      <p class="archive-ribbon-text">
        <strong>{{ $gettext('You are inside an archive.') }}</strong>
        {{
          $gettext(
            'Its contents are not in your cloud yet - extract what you need to put it there.'
          )
        }}
      </p>
      <span v-if="summaryLine" class="archive-ribbon-meta">{{ summaryLine }}</span>
    </div>

    <p v-if="loading" class="archive-status">{{ $gettext('Opening the archive…') }}</p>
    <p v-else-if="error" class="archive-error">{{ error }}</p>

    <div v-else-if="opened" class="archive-body">
      <section class="archive-list" :aria-label="$gettext('Archive contents')">
        <p v-for="note in opened.summary.warnings" :key="note" class="archive-note">{{ note }}</p>

        <oc-table
          class="archive-table"
          :data="rows"
          :fields="fields"
          :highlighted="active ? [active.path] : []"
          hover
          sticky
          @highlight="openRow($event[0] as Row)"
        >
          <template #select="{ item }">
            <span @click.stop>
              <oc-checkbox
                :model-value="isSelected(item as Row)"
                :label="(item as Row).name"
                label-hidden
                size="small"
                @update:model-value="toggle(item as Row)"
              />
            </span>
          </template>
          <template #name="{ item }">
            <span class="archive-name" :title="(item as Row).path">
              <resource-icon :resource="iconResource(item as Row)" size-class="size-6" />
              <span class="archive-name-text">{{ (item as Row).name }}</span>
              <span v-if="(item as Row).isDirectory" class="archive-aside">
                {{
                  $ngettext('%{n} file', '%{n} files', (item as Row).fileCount, {
                    n: String((item as Row).fileCount)
                  })
                }}
              </span>
            </span>
          </template>
          <template #size="{ item }">
            <span class="archive-aside">{{ formatSize((item as Row).size) }}</span>
          </template>
          <template #modified="{ item }">
            <span class="archive-aside">{{ (item as Row).entry?.modified || '' }}</span>
          </template>
        </oc-table>

        <div v-if="!rows.length" class="archive-empty">
          <oc-icon name="folder" fill-type="line" size="large" />
          <p>{{ $gettext('This folder is empty.') }}</p>
        </div>
      </section>

      <aside class="archive-preview" :aria-label="$gettext('Preview')">
        <template v-if="active">
          <h2 class="archive-preview-title" :title="active.path">{{ active.name }}</h2>
          <p class="archive-aside">{{ formatSize(active.size) }}</p>
          <p v-if="previewLoading" class="archive-status">{{ $gettext('Rendering…') }}</p>
          <template v-else-if="preview">
            <pre v-if="preview.kind === 'text'" class="archive-text">{{ preview.text }}</pre>
            <img
              v-else-if="preview.kind === 'image'"
              :src="preview.url"
              :alt="active.name"
              class="archive-image"
            />
            <iframe
              v-else-if="preview.kind === 'pdf'"
              :src="preview.url"
              :title="active.name"
              class="archive-frame"
            ></iframe>
            <p v-else-if="preview.kind === 'blocked'" class="archive-note">
              {{ $gettext('Could not open: %{reason}', { reason: preview.note || '' }) }}
            </p>
            <p v-else class="archive-aside">
              {{ preview.note || $gettext('No preview for this type; extract it to open it.') }}
            </p>
            <p v-if="preview.note && preview.kind === 'text'" class="archive-aside">
              {{ preview.note }}
            </p>
          </template>
        </template>
        <div v-else class="archive-empty">
          <oc-icon name="eye" fill-type="line" size="large" />
          <p>{{ $gettext('Pick a file to preview it. Folders open on click.') }}</p>
        </div>
      </aside>
    </div>

    <footer v-if="opened && !loading" class="archive-foot">
      <oc-checkbox
        :model-value="allHere"
        :label="$gettext('Select everything in this folder')"
        label-hidden
        size="small"
        :disabled="!rows.length"
        @update:model-value="toggleAll"
      />
      <span class="archive-aside">
        {{ $gettext('%{n} selected', { n: String(chosen.length) }) }}
      </span>
      <template v-if="canWrite">
        <oc-button
          appearance="filled"
          color-role="primary"
          :disabled="writing || !chosen.length"
          @click="extract(chosen)"
        >
          <oc-icon name="folder-upload" fill-type="line" />
          <span>{{ $gettext('Extract selected (%{n})', { n: String(chosen.length) }) }}</span>
        </oc-button>
        <oc-button
          appearance="outline"
          :disabled="writing || !directory"
          @click="extract(filesUnder(entries, directory))"
        >
          {{ $gettext('Extract this folder') }}
        </oc-button>
        <oc-button appearance="outline" :disabled="writing" @click="extract(allFiles)">
          {{ $gettext('Extract all') }}
        </oc-button>
        <span class="archive-aside">
          {{ $gettext('into %{folder}/ beside the archive', { folder: folderName }) }}
        </span>
      </template>
      <span v-else class="archive-note">
        {{ $gettext('The parent folder is unknown, so nothing can be extracted.') }}
      </span>
      <span v-if="progress" class="archive-status">
        {{
          $gettext('Extracting %{done}/%{total}: %{name}', {
            done: String(progress.done),
            total: String(progress.total),
            name: progress.name
          })
        }}
      </span>
      <span v-else-if="writing" class="archive-status">
        {{ $gettext('Writing on the server…') }}
      </span>
      <template v-if="outcomes">
        <span class="archive-status">
          {{ $ngettext('%{n} file extracted.', '%{n} files extracted.', written, { n: String(written) }) }}
        </span>
        <span v-if="failed.length" class="archive-error">
          {{
            $gettext('%{n} failed: %{first}', {
              n: String(failed.length),
              first: failed[0].reason || ''
            })
          }}
        </span>
      </template>
    </footer>
  </main>
</template>

<style scoped>
/*
 * Layout only. Every colour is a role variable the host defines, so the page
 * follows the user's theme (light, dark, high contrast) without knowing what
 * the theme is.
 */
.archive-app {
  display: flex;
  flex-direction: column;
  height: 100%;
  min-height: 0;
  background: var(--color-role-surface);
  color: var(--color-role-on-surface);
  border-top-left-radius: 0.75rem;
  border-top-right-radius: 0.75rem;
  overflow: hidden;
}
.archive-sr-only {
  position: absolute;
  width: 1px;
  height: 1px;
  overflow: hidden;
  clip: rect(0 0 0 0);
  white-space: nowrap;
}
.archive-app-bar {
  padding: 0.25rem 1rem;
  background: var(--color-role-surface);
}
.archive-bar-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 1rem;
  min-height: 3rem;
  flex-wrap: wrap;
}
.archive-bar-left,
.archive-bar-right {
  display: flex;
  align-items: center;
  gap: 0.5rem;
  min-width: 0;
}

/* The "you are inside an archive" strip. */
.archive-ribbon {
  display: flex;
  align-items: center;
  gap: 0.5rem;
  flex-wrap: wrap;
  margin: 0 1rem 0.5rem;
  padding: 0.4rem 0.75rem;
  border-radius: 0.5rem;
  background: var(--color-role-secondary-container);
  color: var(--color-role-on-secondary-container);
}
.archive-ribbon-icon {
  flex: none;
}
.archive-ribbon-text {
  margin: 0;
  flex: 1 1 18rem;
  min-width: 0;
}
.archive-ribbon-meta {
  font-variant-numeric: tabular-nums;
  opacity: 0.85;
  white-space: nowrap;
}

.archive-body {
  display: grid;
  grid-template-columns: minmax(20rem, 2fr) 3fr;
  gap: 1rem;
  flex: 1;
  min-height: 0;
  padding: 0 1rem;
}
.archive-list {
  overflow: auto;
  min-height: 0;
  background: var(--color-role-surface);
}
.archive-preview {
  overflow: auto;
  min-height: 0;
  padding: 0.75rem;
  border-radius: 0.5rem;
  background: var(--color-role-surface-container);
}
/*
 * MEASURED on the file list of the same installation: the row itself is
 * `auto` and only the resource name is `pointer` - OpenCloud gets that from
 * the anchor it wraps the name in. We have no anchor, so the name says it
 * itself. A pointer over the whole row would NOT match the product; without
 * one over the name the cursor sits on the text I-beam, which says "select
 * this text" over something that opens.
 */
.archive-name {
  cursor: pointer;
  display: inline-flex;
  align-items: center;
  gap: 0.5rem;
  min-width: 0;
}
.archive-name-text {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.archive-empty {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 0.5rem;
  padding: 2rem 1rem;
  text-align: center;
  color: var(--color-role-on-surface-variant);
}
.archive-empty p {
  margin: 0;
}
.archive-preview-title {
  margin: 0 0 0.25rem;
  font-size: 1rem;
  overflow-wrap: anywhere;
}
.archive-text {
  margin: 0;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  font-family: var(--font-family-mono, monospace);
  font-size: 0.8125rem;
}
.archive-image {
  max-width: 100%;
  height: auto;
}
.archive-frame {
  width: 100%;
  height: 70vh;
  border: none;
  border-radius: 0.35rem;
  background: var(--color-role-surface);
}
.archive-foot {
  display: flex;
  align-items: center;
  gap: 0.5rem;
  flex-wrap: wrap;
  padding: 0.5rem 1rem;
  border-top: 1px solid var(--color-role-outline-variant);
  background: var(--color-role-surface);
}
.archive-status {
  margin: 0;
  padding: 0 1rem;
  color: var(--color-role-on-surface-variant);
}
.archive-aside {
  color: var(--color-role-on-surface-variant);
  font-variant-numeric: tabular-nums;
}
.archive-note {
  margin: 0 0 0.35rem;
  color: var(--color-role-on-surface-variant);
  border-left: 2px solid var(--color-role-outline);
  padding-left: 0.5rem;
}
.archive-error {
  margin: 0;
  padding: 0 1rem;
  color: var(--color-role-error);
}
@media (max-width: 60rem) {
  .archive-body {
    grid-template-columns: 1fr;
  }
  .archive-frame {
    height: 50vh;
  }
}
</style>

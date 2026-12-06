// OpenCloud web application entry point: archive
//
// Registers three things:
//   1. a full-page view, opened by clicking an archive, where it can be walked
//      like a folder: into a directory, back out, preview a file, take out
//      what you want;
//   2. file-extension bindings, so an archive opens in that view the way a
//      document opens in an editor;
//   3. a sidebar panel for a quick look without leaving the file list.
//
// Why both: a sidebar column can list an archive but cannot be browsed, and
// browsing is what people mean when they say "open the zip".
//
// MEASURED (OpenCloud 8.1.0) - and measured the RIGHT way the second time.
// The extension point ids are:
//   global.files.sidebar                  the details sidebar panel
//   global.files.default-action-fallback  what a click does when no app claims
//                                         the file
//   global.files.context-actions          the right-click menu
//   global.files.batch-actions            multi-selection actions
//   global.files.resource-table-actions   inline actions in the file row
// GOTCHA: do not read these ids out of the `opencloud` binary with a loose
// regex. A first attempt grepped the binary and got `global.files.context` and
// `global.files.default`, which are PREFIXES truncated at the hyphen; both
// registrations were silently ignored and a click on a zip fell through to
// OpenCloud's own "no preview available" dialog. The authoritative place is the
// served web bundle: fetch /index.html, follow the .mjs chunks and grep those.
// The `app.files.sidebar` name from older documentation does not exist here.

import { computed } from 'vue'
import { useGettext } from 'vue3-gettext'
import { Resource, SpaceResource } from '@opencloud-eu/web-client'
import {
  ActionExtension,
  defineWebApplication,
  FileActionOptions,
  SidebarPanelExtension,
  useResourcesStore,
  useSideBar
} from '@opencloud-eu/web-pkg'
import ArchivePanel from './ArchivePanel.vue'
import ArchiveView from './ArchiveView.vue'
import { isArchive, resolveSettings } from './config'
import { setSettings } from './settings'

// = vite.config.ts name = folder name on the server = apps.yaml key
const APP_ID = 'archive'
const PANEL_NAME = 'archive'
const ROUTE_NAME = 'archive-browse'

/** Extensions the full-page view is bound to, given this installation. */
function boundExtensions(serviceConfigured: boolean): string[] {
  const browser = ['zip', 'tar', 'tgz', 'gz']
  const viaService = ['rar', '7z', 'bz2', 'xz', 'zst', 'cab', 'iso', 'tbz2', 'txz', 'tzst']
  return serviceConfigured ? browser.concat(viaService) : browser
}

export default defineWebApplication({
  setup({ applicationConfig }) {
    const { $gettext } = useGettext()
    const settings = resolveSettings(applicationConfig)
    // The router mounts the full-page view without the application config, so
    // the resolved settings are shared through a small module instead.
    setSettings(settings)
    const sideBar = useSideBar()
    const resourcesStore = useResourcesStore()

    const claimsResource = (resource?: Resource): boolean =>
      !!resource && !resource.isFolder && isArchive(resource.name || '', settings)

    const panel = computed<SidebarPanelExtension<SpaceResource, Resource, Resource>>(() => ({
      id: 'com.sidrelabs.archive.panel',
      type: 'sidebarPanel',
      extensionPointIds: ['global.files.sidebar'],
      panel: {
        name: PANEL_NAME,
        icon: 'folder-zip',
        title: () => $gettext('Archive'),
        component: ArchivePanel,
        componentAttrs: ({ items }) => ({ resource: items?.[0], settings }),
        isVisible: ({ items }) => items?.length === 1 && claimsResource(items[0])
      }
    }))

    /** Quick look in the sidebar, without leaving the file list. */
    const peekAction = computed<ActionExtension>(() => ({
      id: 'com.sidrelabs.archive.action.peek',
      type: 'action',
      extensionPointIds: ['global.files.context-actions', 'global.files.resource-table-actions'],
      action: {
        name: 'peek-archive',
        icon: 'side-bar-right',
        category: 'secondary',
        label: () => $gettext('Look inside (sidebar)'),
        isVisible: ({ resources }: FileActionOptions) =>
          resources?.length === 1 && claimsResource(resources[0]),
        handler: ({ resources }: FileActionOptions) => {
          const resource = resources?.[0]
          if (!resource) {
            return
          }
          // MEASURED: opening the sidebar alone was not enough. It binds to the
          // current SELECTION, and a click on the file name does not select it,
          // so the panel showed the folder and the Archive tab stayed hidden.
          resourcesStore.setSelection([resource.id])
          resourcesStore.setLastSelectedId(resource.id)
          sideBar.openSideBarPanel(PANEL_NAME)
        }
      }
    }))

    return {
      appInfo: {
        id: APP_ID,
        name: $gettext('Archive'),
        icon: 'folder-zip',
        // Binding the extensions here is what makes a click open the full-page
        // view, the same way a click on a .md opens the text editor.
        extensions: boundExtensions(!!settings.servicePath).map((extension) => ({
          extension,
          routeName: ROUTE_NAME,
          label: () => $gettext('Open archive'),
          icon: 'folder-zip',
          hasPriority: true
        }))
      },
      routes: [
        {
          name: ROUTE_NAME,
          path: '/:driveAliasAndItem(.*)?',
          component: ArchiveView,
          meta: {
            authContext: 'hybrid',
            patchCleanPath: true,
            title: $gettext('Archive')
          }
        }
      ],
      extensions: computed(() => [panel.value, peekAction.value])
    }
  }
})

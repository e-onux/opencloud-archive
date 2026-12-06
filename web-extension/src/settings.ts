// The resolved settings, shared between the app entry point and the views.
//
// The application config is only handed to `setup()`, while the full-page view
// is mounted later by the router and never sees it. Rather than guessing at a
// global config key from inside the view, the entry point puts the resolved
// settings here once and everything reads the same object.

import { ref } from 'vue'
import { DEFAULT_SETTINGS, Settings } from './config'

const current = ref<Settings>({ ...DEFAULT_SETTINGS })

export function setSettings(settings: Settings): void {
  current.value = settings
}

export function useSettings() {
  return current
}

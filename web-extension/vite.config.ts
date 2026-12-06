import { defineConfig } from '@opencloud-eu/extension-sdk'

// Source: opencloud-eu/web @v8.1.0 packages/extension-sdk (defineConfig).
// Output is a Module Federation remote: dist/manifest.json + dist/js/*.mjs.
// 'name' = appInfo.id = the folder name on the server = the apps.yaml key.
export default defineConfig({
  name: 'archive'
})

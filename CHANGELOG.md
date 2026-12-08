# Changelog

## Service 0.6.0 - 2026-12-08

Service 0.6.0, web extension unchanged (0.7.1). The service is now written in
Go instead of Python.

### Changed

- **The service is Go, like the OpenCloud server.** The point is that the
  people who would maintain it, OpenCloud contributors, can read and change it
  with the toolchain they already use. It uses the standard library only (no
  third-party modules), builds to one static binary in a two-stage image, and
  the runtime image no longer carries Python (152 MB instead of 191 MB).
- The HTTP API, every limit and gate, the environment variables and the
  defaults are unchanged; the browser extension needs no update.
- Tests are `go test`. Every check of the Python suite was ported, an
  end-to-end test against a stand-in OpenCloud was added, and the image ships
  the compiled test binary: `archive-service.test -test.v`.
- The image is built from `golang:1.27.4-trixie` and runs on
  `debian:forky-slim` as before. The build refuses unformatted code and runs
  `go vet`.

### Fixed

- **Writing a nested file on its own failed.** Only the file's immediate
  folder was created, and OpenCloud answers a MKCOL whose parent does not
  exist with 409 (measured), so `a/b/c.txt` selected without anything else
  from `a/` was not written. Every missing ancestor is now created first.
- A clamd reply to the NUL-delimited `zINSTREAM` command ends in a NUL byte;
  the verdict is now read with that byte stripped, and a test with a
  stand-in clamd covers both the clean and the infected reply.
- `/v1/convert` checks the size of a posted document itself instead of
  relying on the converter call to do it.
- A request that is cancelled while a tool runs now stops the tool.

## 0.7.1 - 2026-12-06

Web extension 0.7.1, service unchanged (0.5.0).

### Fixed

- Counts now use the singular form when the number is one: "1 file",
  "1 folder", "1 file extracted.", "1 entry was reported by the virus
  scanner.", "1 was not:". They used plural gettext strings before, so a
  folder with one file showed "1 files".

## 0.7.0 - 2026-12-06

Web extension 0.7.0, service 0.5.0. A security release: the findings of the
pre-publication review (see the README's Security review) and their fixes.

### Security

- **Decompression bombs were checked after the fact.** MEASURED: a 51 KB
  tar.gz or zip wrote 50 MiB to disk under a 1 MiB limit before the total was
  compared, so one small upload could fill the work volume and get the pod
  evicted. The service now enforces its limits while the tool runs: a per-file
  `RLIMIT_FSIZE` on the child, a watchdog that measures the tree every
  `WATCH_INTERVAL_S` and kills the tool on bytes, entries or budget, and no
  retry with the other tool once a limit stopped it.
- **A shared disk budget** (`WORK_BUDGET_BYTES`) covers every open tree and
  every open in flight; over it, opening answers 503 with `Retry-After`.
  `MAX_OPEN_PER_USER` and `MAX_INFLIGHT_PER_USER` bound one user.
- **Office render read the whole entry before checking its size**, so a large
  file inside an archive could exhaust memory. The size is now checked first.
- **HTML rendering removed.** Renders are PDF, PNG or text; the extension
  types the result by what it asked for, never by the reply's Content-Type.
- **SVG previews use a `data:` URL.** A `blob:` URL is same-origin, and "Open
  image in new tab" would have run an archived SVG's script as OpenCloud.
- **Every service reply carries** `X-Content-Type-Options: nosniff`, a CSP of
  `default-src 'none'; frame-ancestors 'none'; sandbox`,
  `Cross-Origin-Resource-Policy: same-origin`, `Referrer-Policy: no-referrer`
  and `Cache-Control: no-store`.
- **`/health` gives tool versions and limits only to signed-in callers.**
- **Decoders and HTTP layer updated.** The image moves from Debian stable to
  Debian testing, which carries 7-Zip 26.06 and libarchive 3.8.11; stable's
  7-Zip 25.01 and libarchive 3.7.4 have open memory-safety advisories there.
  aiohttp 3.12.15 -> 3.14.5 (published advisories below 3.14.4).
- **No service-account token in the pod.** The example deployment sets
  `automountServiceAccountToken: false`; the service never calls Kubernetes.

### Added

- `SECURITY.md` with private reporting through GitHub.

## 0.6.2 - 2026-12-06

### Fixed

- **Extracting from the sidebar left the file list showing the old folder.**
  The panel writes through WebDAV, which the files view behind it knows
  nothing about, so the extracted files were on the server but not on the
  screen until the page was reloaded. Both halves now publish
  `app.files.list.load` on the host's event bus when a write finishes. The
  full-page view never showed the fault, because leaving it re-enters the
  folder.
- **The cursor over a file name was the text I-beam.** MEASURED on the file
  list of the same installation: the row is `auto` and only the resource name
  is `pointer`, which OpenCloud gets from the anchor it wraps the name in.
  There is no anchor here, so the name carries the pointer itself - and the
  row does not, because a pointer over the whole row would not match the
  product.


## 0.6.1 - 2026-12-06

Web extension 0.6.1, service 0.4.1.

### Changed

- **The page is now built from OpenCloud's own components**, so it reads as
  part of the product rather than as a guest in it: `oc-table` with the file
  list's own header, rows and hover, `oc-breadcrumb` for the trail inside the
  archive, `oc-button`, `oc-checkbox`, `oc-icon`, and `ResourceIcon` for the
  file-type icons, which means a `.docx` inside the archive carries the same
  icon it carries in the file list. Nothing is imported from the design
  system: OpenCloud registers those components globally, and a bundled second
  copy would not have the host's icon URL prefix, so its icons would come out
  blank. Only layout is ours, and it is written against the host's
  `--color-role-*` variables, so the page follows the user's theme - verified
  in both dark and light.
- A **Modified** column, as the file list has one.

### Added

- **A strip that says you are inside an archive**, under the bar: the archive
  icon, "You are inside an archive. Its contents are not in your cloud yet -
  extract what you need to put it there", and the format, file count and
  unpacked size. The first breadcrumb crumb carries the archive icon too, so
  the trail still says it when the strip has scrolled away. This is the one
  deliberate departure from the file list's look, and it is drawn in the
  host's secondary-container role: a different surface, never a different
  product. Without it the page is a convincing folder, and mistaking an
  archive for a folder is the error that costs real work.
- The sidebar panel got the same treatment: host buttons, host checkboxes and
  the real file-type icons.

### Verified in a live installation

Against OpenCloud 8.1.0, in a browser at 1440x900 and in the narrow pane:
the page opens inside the normal OpenCloud shell, the breadcrumb walks in and
out of folders, rows highlight the way the file list highlights them, a README
inside the archive previews, and the strip stays legible in dark and light.

Three defects the live check caught, which the build did not: a breadcrumb
icon passed as an object rendered as an empty span (the string form works),
the list sat on its own surface instead of the sheet the bar is on, and the
Modified column was missing.


## 0.5.0 - 2026-12-06

Web extension 0.5.0, service 0.4.1.

### Added

- **A full-page archive browser.** A click on an archive now opens a page of
  its own, registered through `appInfo.extensions` and a route, the way a
  click on a `.md` opens the text editor. Inside it the archive behaves like a
  folder: go into a directory, come back out with "one level up", jump with the
  breadcrumb, tick what you want, preview whatever you click. Folders are
  derived from the entry paths, so archives that store no directory records
  still browse, and each folder shows how many files and how many bytes lie
  beneath it.
- **Office preview.** A `.docx`, `.xlsx`, `.pptx` or `.odt` inside the archive
  is rendered as a PDF by the Collabora the installation already runs, and
  shown in the preview pane. Nothing is written to the cloud. The service
  gained `GET /v1/open/{id}/office` for extractions it already holds and
  `POST /v1/convert` for bytes the browser opened itself, plus `COLLABORA_URL`,
  `CONVERT_TIMEOUT_S`, `CONVERT_MAX_BYTES` and `OFFICE_SUFFIXES`.
- Extraction from the page: the selected entries, the folder being viewed, or
  everything.

### Changed

- The sidebar panel is now the quick look rather than the main surface, and its
  context-menu entry says so: **Look inside (sidebar)**.

### Verified in a live installation

Against OpenCloud 8.1.0 with Collabora 26.04.5.2, in a browser:

- a 26 kB zip opened as a page, a folder inside it was entered, and a README
  there rendered in the preview pane;
- a test archive two folders deep was walked to its innermost folder, and the
  `.docx` there rendered as a two-page PDF
  (`POST /archive-service/v1/convert?...&format=pdf` answered 200);
- "Extract selected" wrote that document back into the cloud: the file landed
  at the same relative path inside the target folder, with md5 identical to the
  original, so the path inside the archive is preserved.

Before that, measured from inside the cluster: `docx -> pdf` returned HTTP 200
and 77631 bytes beginning `%PDF-`, a request without a token returned 401, and
an unsupported target format returned 400.


## 0.4.2 - 2026-12-06

### Fixed

- **The action opened the sidebar on the wrong resource.** Clicking an archive
  brought the sidebar up, but it showed the folder's details and the Archive
  tab stayed hidden, because the sidebar binds to the current SELECTION and a
  click on the file name does not select it. The handler now selects the
  resource (`setSelection` + `setLastSelectedId`) before opening the panel.

### Verified in a live installation

Listing and preview were exercised end to end in a browser against OpenCloud
8.1.0: a 26 kB zip opened as "ZIP, 27 files, 7 folders, 97 kB unpacked", the
entry list showed every path with its size, and a README inside it rendered in
the panel without extracting anything.

### Deployment note

The entrypoint path is registered when the OpenCloud pod STARTS. Replacing an
extension's files changes the hashed file name, so the registered path goes
stale and the whole extension fails to load with a 404. Restart the pod after
deploying new extension assets, and prefer a fresh hashed name over reusing an
old one, because browsers cache both the old bundle and the 404.

## 0.4.1 - 2026-12-06

### Fixed

- **The action in 0.4.0 was registered at ids that do not exist**, so a click
  on an archive still fell through to OpenCloud's own "no preview available"
  dialog. The ids had been read out of the `opencloud` binary with a regex that
  stopped at the hyphen, yielding the prefixes `global.files.default` and
  `global.files.context`. The real ids are
  `global.files.default-action-fallback`, `global.files.context-actions`,
  `global.files.batch-actions`, `global.files.resource-table-actions` and
  `global.files.sidebar`; they are listed in the served web bundle, which is
  the authoritative place to read them. The action is now registered at the
  fallback, the context menu and the row's inline actions.

## 0.4.0 - 2026-12-06

### Added

- **Clicking an archive now opens the panel.** 0.3.0 registered only the
  sidebar panel, which meant a click on a zip did nothing visible: OpenCloud
  has no viewer for an archive, and nobody opens the details sidebar for one.
  The extension now also registers an action on `global.files.default` (the
  default click) and `global.files.context` (an "Open archive" menu entry),
  both of which bring the sidebar up on the Archive tab.

## 0.3.0 - 2026-12-06

First release, extracted from the SidreLabs installation where it was built and
is running.

### Web extension

- Sidebar panel for OpenCloud 8.1.0 and later: list an archive's contents
  without extracting them, preview one entry, extract the selected entries (or
  all) into a folder beside the archive.
- Reads zip, tar, tar.gz / tgz and single-file gz in the browser with no
  dependency; the archive never leaves the page.
- Format is decided by the magic bytes, not the file name, so a mislabelled
  file still opens correctly.
- Gates with tests: path traversal, CRC-32 verification, uncompressed size
  mismatch, compression ratio, per-entry and total limits, gz bomb, ZIP64
  refusal, encrypted entries, symlinks.
- Routes rar, 7z, bz2, xz, zst, cab, iso and oversized archives to the
  companion service; with no service configured those files are not claimed at
  all, so the panel never promises what it cannot deliver.

### Service

- `POST /v1/open`, `POST /v1/write`, `GET /v1/open/{id}/entry`,
  `DELETE /v1/open/{id}`, `GET /health`.
- Holds no credentials: forwards the caller's OpenCloud token (Bearer or Basic
  app token) for every read and write, so OpenCloud remains the only authority.
  An extraction belongs to the user who created it.
- Decompression by `bsdtar` (libarchive) and `7z` (official 7-Zip), run as
  subprocesses, chosen per format with a fallback to the other.
- Optional virus scanning: `SCAN_MODE=clamd` or `SCAN_MODE=command`, scanning
  extracted files before upload, failing closed when the scanner cannot answer.
- `GET /health` reports measured capability: detected tools and versions,
  scanner state and probe result, active limits.
- Tool binaries are detected at startup (`7zz`, `7z`, `7za`), so another base
  image needs no code change.

### Fixed before release

- A 7-Zip switch that this version rejects (`-snld-`) made every 7z and rar
  archive fall back to bsdtar silently - which would have broken rar, the one
  format bsdtar in this image cannot read. A test now asserts that each tool
  opens its own format without a fallback.
- The service path setting accepted `//host`, a protocol-relative URL, which
  could have sent the user's token to another origin. Rejected now, with the
  hostile cases in the test suite.

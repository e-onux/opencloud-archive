# OpenCloud Archive

Look inside an archive in OpenCloud, preview one file, extract what you want.

Click an archive and it opens as a page you can walk the way you walk a folder:
into a directory, back out, a breadcrumb to jump, a preview of whatever you
click. Nothing is unpacked into the cloud until you ask for it. A sidebar panel
gives the same list without leaving the file list, and an optional companion
service handles the formats a browser has no codec for, archives too large for
a tab, and virus scanning, which runs on the extracted files **before** they
reach the cloud.

Office documents inside the archive are previewed too, rendered through the
Collabora the installation already runs.

The page is built from OpenCloud's own components, so it looks like the file
list it was opened from - with one deliberate exception: a strip that says you
are inside an archive, because mistaking one for a folder is the error that
costs real work.

Built by [SidreLabs](https://sidrelabs.com) and offered to the OpenCloud
community. Apache-2.0.

---

## Screenshots

### Browse an archive in dark mode

![Browse an archive in dark mode](docs/screenshots/dark-1-browse.png)

### Office document preview in dark mode

![Office document preview in dark mode](docs/screenshots/dark-2-office-preview.png)

### Image preview in dark mode

![Image preview in dark mode](docs/screenshots/dark-3-image-preview.png)

### Browse an archive in light mode

![Browse an archive in light mode](docs/screenshots/light-1-browse.png)

### Office document preview in light mode

![Office document preview in light mode](docs/screenshots/light-2-office-preview.png)

## Why this exists

Measured against OpenCloud 8.1.0 (rolling, 2026-10-05) on 5 December 2026:

| Question | Finding |
|---|---|
| Can OpenCloud download a folder as an archive? | **Yes**, the `archiver` service does that. |
| Can it open an archive? | **No.** No `extract` or `unzip` route exists in the shipped web assets. |
| Does 9.x add it? | **Partly.** The 9.1 docs say "Extract ZIP files directly in OpenCloud, if this feature is enabled" - ZIP only. |
| Can anything preview an archive's contents without extracting? | **No**, in no released version. |

So two of the three things people actually want - look inside, preview, extract -
have no answer in the product, and the third is ZIP-only and recent. This
project fills all three, on 8.1.0 and later.

## What it registers

| Extension point | What it adds |
|---|---|
| `appInfo.extensions` (file bindings) | A click on `.zip`, `.tar`, `.tgz`, `.gz` - and, with the service, `.rar`, `.7z`, `.bz2`, `.xz`, `.zst`, `.cab`, `.iso` - opens the full-page archive browser, the way a click on `.md` opens the editor. |
| `routes` | The `/archive/...` page itself: breadcrumb, folder navigation, selection, preview, extraction - drawn with `oc-table`, `oc-breadcrumb`, `oc-button`, `oc-checkbox` and `ResourceIcon`. |
| `global.files.sidebar` | The **Archive** panel in the details sidebar, for a look inside without leaving the file list. |
| `global.files.default-action-fallback` | What a click does when no app claims the file, which is always the case for an archive. |
| `global.files.context-actions` | A **Look inside (sidebar)** entry in the right-click menu. |
| `global.files.resource-table-actions` | The same action inline in the file row. |

Read those ids from the **served web bundle**, not from the `opencloud` binary:
grepping the binary returns hyphen-truncated prefixes (`global.files.default`),
and an extension registered at a non-existent id is ignored in silence.

A panel alone is not enough. A single column can list an archive but cannot be
browsed, and browsing is what people mean by "open the zip": go into a folder,
come back out, look at a document. So the page is the main surface and the
panel is the quick look; both are registered, so if a host build routes clicks
differently the context menu still gets the user there.

## How it is put together

OpenCloud web extensions run **in the browser**: they are Module Federation
remotes served from the web assets directory. There is no server-side plugin
loader, so anything needing a native codec has to be a separate service. That
shapes the split:

```
          browser                                     server
┌─────────────────────────────┐            ┌──────────────────────────────┐
│ web-extension/              │            │ service/                     │
│  zip, tar, tar.gz, gz       │            │  rar, 7z, bz2, xz, zst, cab  │
│  read with no dependency    │  ─ HTTP ─▶ │  large archives              │
│  nothing leaves the page    │            │  optional virus scan         │
└─────────────────────────────┘            └──────────────────────────────┘
```

The browser half is enough on its own: install it alone and you get zip, tar,
tar.gz and gz with no extra moving parts. Add the service when you want the
formats a browser has no codec for, archives too large for a tab, or scanning.

### Languages: the ones OpenCloud itself is written in

The project is meant to be read and changed by OpenCloud contributors, so each
half uses the stack of the part of OpenCloud it extends:

- **`web-extension/` is TypeScript and Vue 3**, built with
  `@opencloud-eu/extension-sdk`, like OpenCloud Web and the official
  `web-extensions` repository. It uses OpenCloud's own design-system
  components, so a change here looks and works like the rest of the UI.
- **`service/` is Go**, like the OpenCloud server. It uses the standard
  library only (no third-party modules; `go.mod` lists none), builds to one
  static binary with `go build`, and tests with `go test`. The decoders it
  drives (7-Zip, libarchive) are separate programs from the distribution, not
  linked in.

Until 0.6.0 the service was Python. It was rewritten in Go so that someone who
knows OpenCloud's server code can work on it without learning a second
backend stack; the HTTP API, the limits and the gates stayed the same, and
every test was ported before the Python version was removed.

## Authorisation: the service has no identity

The service holds **no credentials**. The browser sends the user's own
OpenCloud token; every read and write goes back to OpenCloud with that token,
so OpenCloud alone decides what the caller may touch. The service only adds
CPU. It cannot read a file the user could not read, cannot write where the user
could not write, and has nothing of its own to steal. An extraction belongs to
the user who created it, and another valid token cannot write from it.

## Install

### 1. The web extension

```bash
cd web-extension
npm install
npm run test:unit
npm run build
```

The folder name on the server must equal the app id, which is `archive`:

```bash
POD=$(kubectl -n <namespace> get pod -l app=opencloud -o name | head -1)
kubectl -n <namespace> exec "${POD#pod/}" -- mkdir -p /var/lib/opencloud/web/assets/apps/archive
kubectl -n <namespace> cp dist/. "${POD#pod/}":/var/lib/opencloud/web/assets/apps/archive/
```

Then add the app to `apps.yaml` (see `deploy/apps.yaml.example`) and restart
the OpenCloud pod.

**Restart after every asset deploy, not just the first.** Measured on 8.1.0:
`/config.json` pins the extension's entrypoint path at pod startup. A new build
has a new hashed file name, so without a restart the browser keeps asking for
the previous one and gets a 404 - the extension then fails to load entirely,
silently, with only a console error to show for it.

### 2. The service (optional)

```bash
cd service
docker build -t opencloud-archive-service:0.6.0 .
```

Without Docker, `go build -o archive-service .` gives the binary; it needs
`bsdtar` and 7-Zip (`7zz` or `7z`) on the `PATH` at run time.

`deploy/service.yaml` is a complete Kubernetes example: unprivileged,
read-only root filesystem, no service-account token, an `emptyDir` for the
work directory, resource limits, and a NetworkPolicy that allows egress to
OpenCloud and DNS only. It passes the Kubernetes Pod Security Standards
`restricted` profile (see [Security review](#security-review)).

The image is built on Debian testing on purpose: the decoders are the attack
surface, and the Dockerfile explains why their patch level decides the base.
Mount it on the same host as OpenCloud so the browser call is same-origin, then
point the extension at it with `servicePath`.

## Configuration

### Web extension (`apps.yaml` → `archive.config`)

| Key | Default | Meaning |
|---|---|---|
| `maxArchiveBytes` | 104857600 | Larger archives are not opened in the browser; with a service configured they go there instead. |
| `maxEntryBytes` | 104857600 | Upper bound for one entry. |
| `maxTotalBytes` | 524288000 | Upper bound for one extraction. |
| `maxRatio` | 200 | Uncompressed / compressed ratio above which an entry counts as a bomb. |
| `previewBytes` | 262144 | How much of an entry a preview shows. |
| `servicePath` | `""` | Same-origin path of the service, e.g. `/archive-service`. Empty means browser-only, and then `.rar` and `.7z` files are **not** claimed by the panel at all. |

### Service (environment)

| Variable | Default | Meaning |
|---|---|---|
| `OPENCLOUD_URL` | in-cluster service URL | Where to reach OpenCloud. |
| `BASE_PATH` | `""` | Path the service is mounted on, so no `stripPrefix` middleware is needed. |
| `MAX_ARCHIVE_BYTES` | 2 GiB | Download limit for the archive itself. |
| `MAX_TOTAL_BYTES` | 8 GiB | Extracted total limit. |
| `MAX_ENTRY_BYTES` | 2 GiB | Single entry limit. |
| `MAX_ENTRIES` | 20000 | Entry count limit. |
| `TOOL_TIMEOUT_S` | 600 | Wall clock for one extraction. |
| `OPEN_TTL_S` | 900 | How long an extraction waits to be written. |
| `WORK_BUDGET_BYTES` | 10 GiB | Disk the service may hold at once, across all users: open trees plus work in flight. Keep it below the volume behind `WORK_DIR`. Over budget, an open answers 503 with `Retry-After`. |
| `MAX_OPEN_PER_USER` | 2 | Open extractions one user may hold; opening another closes their oldest. |
| `MAX_INFLIGHT_PER_USER` | 1 | Opens one user may run in parallel; more answer 429. |
| `WATCH_INTERVAL_S` | 0.2 | How often a running extraction is measured against its limits. |
| `SCAN_MODE` | `off` | `off`, `clamd` or `command`. |
| `CLAMD_ADDR` | - | `host:port` for `SCAN_MODE=clamd`. |
| `SCAN_COMMAND` | - | Command template for `SCAN_MODE=command`, containing `{path}`. |
| `SCAN_ACTION` | `block` | `block` refuses an infected entry, `flag` uploads it and marks it. |
| `SCAN_MAX_BYTES` | 256 MiB | Entries larger than this are not scanned, and therefore not written. |
| `COLLABORA_URL` | - | Root of the installation's Collabora, e.g. `http://collabora:9980` (plus its service root, if one is set). Empty disables office preview; nothing else changes. |
| `CONVERT_TIMEOUT_S` | 120 | Wall clock for one document render. |
| `CONVERT_MAX_BYTES` | 64 MiB | Documents larger than this are not rendered. |

`GET /health` answers liveness to anyone. To a caller OpenCloud accepts it also
reports the detected tools and their versions, the scanner state, the converter
and the active limits - measured capability, not a hardcoded promise, so an
image that lost a codec or a scanner that is down shows up there instead of at
the first user. Anonymous callers do not get the versions: those would tell an
attacker which decoder exploit to try.

## Virus scanning

Off by default. One variable turns it on:

```yaml
- { name: SCAN_MODE,  value: clamd }
- { name: CLAMD_ADDR, value: "clamav:3310" }
```

or, for anything that follows the `clamscan` exit-code convention (0 clean,
1 infected):

```yaml
- { name: SCAN_MODE,     value: command }
- { name: SCAN_COMMAND,  value: "clamscan --no-summary {path}" }
```

Scanning happens on the extracted files **before** they are uploaded, which is
the point: an archive is exactly where unscanned content hides. If a configured
scanner cannot give a verdict, the write **fails closed** and nothing is
uploaded, because a scan that did not happen is not a pass.

## Looking like OpenCloud, and saying it is an archive

The page is drawn with the host's own components - `oc-table` (the file list's
header, rows and hover), `oc-breadcrumb`, `oc-button`, `oc-checkbox`,
`oc-icon`, and `ResourceIcon` for file-type icons - and the layout around them
uses the host's `--color-role-*` variables, so the page follows whatever theme
the user has, light or dark, without knowing what it is.

GOTCHA: do NOT import those components from `@opencloud-eu/design-system`.
OpenCloud installs the design system as a Vue plugin and registers every `Oc*`
component globally, so a template can use them with no import. An import
bundles a SECOND copy into the remote (the design system is not in the
extension SDK's shared list), and that copy has its own module state -
including the icon URL prefix, which only the host's copy ever sets, so every
icon renders as an empty span. `ResourceIcon` is different: it comes from
`@opencloud-eu/web-pkg`, which IS shared, so importing it gives the host's
instance.

The one deliberate departure from the file list is a strip under the bar:

> **You are inside an archive.** Its contents are not in your cloud yet -
> extract what you need to put it there.  ·  ZIP · 27 files · 97 kB unpacked

It is drawn in the host's secondary-container role, so it reads as a different
surface rather than a different product, and the first breadcrumb crumb
carries the archive icon so the trail keeps saying it after the strip scrolls
away. Without it the page is a convincing folder, and mistaking an archive for
a folder is the error that costs real work: an edit saved into a file that is
not in the cloud yet.

## Office preview

Point `COLLABORA_URL` at the Collabora the installation already runs and a
`.docx`, `.xlsx`, `.pptx` or `.odt` inside the archive renders in the preview
pane as a PDF. Two routes, for the two halves:

| Route | Used when |
|---|---|
| `GET /v1/open/{id}/office` | The service already holds the extraction (rar, 7z, large archives). |
| `POST /v1/convert` | The browser opened the archive itself and holds the bytes, so the same archive is not opened twice. |

The document goes to the converter and the rendered PDF comes straight back:
nothing is written to the cloud, and nothing is cached. Leave `COLLABORA_URL`
empty and the feature simply is not offered; every other preview still works.

Collabora's own prefix is part of the URL. With `net.service_root=/office` the
convert endpoint is `/office/cool/convert-to/pdf`, and a request without the
prefix is refused with a 400 whose body names the prefix it wanted.

## Gates

Archives are hostile input. Every gate below has a test, and the negative
controls matter as much as the positive ones.

| Gate | Behaviour |
|---|---|
| Path traversal | An entry named `../../etc/passwd` is listed with a reason and never written. Both halves check independently; the external tools keep their own sanitising on. |
| CRC-32 | ZIP entries are verified after inflating; a mismatch is never uploaded. |
| Size mismatch | An entry whose inflated size differs from the directory is refused. |
| Compression ratio | Above `maxRatio` an entry is treated as a bomb. |
| Totals | Per-entry, per-extraction and entry-count limits, on both sides. |
| Decompression bomb (service) | Limits hold **while** the tool runs: every file the tool writes is capped by `RLIMIT_FSIZE`, the tree is measured every `WATCH_INTERVAL_S`, and the tool is killed the moment bytes, entries or the service-wide disk budget are exceeded. A stopped bomb is not retried with the other tool. |
| Disk budget | All open trees and work in flight share `WORK_BUDGET_BYTES`, so parallel opens cannot fill the volume either. |
| gz bomb | The gzip inflater counts bytes and stops at the limit. |
| ZIP64 | The browser reader stops with a clear message instead of producing a wrong listing. |
| Passwords | Encrypted entries are listed, never opened or extracted. |
| Symlinks | Listed, never uploaded, never followed. |
| Tokens | The panel refuses a `servicePath` that is not a plain same-origin path, so the user's token cannot be aimed elsewhere. |
| Ownership | Every open, preview, render, write and close checks that the extraction belongs to the caller; another user's `openId` gets 403. |
| Active content | Previews never become pages on OpenCloud's origin: renders are typed by what was asked for (PDF), SVG is shown through a `data:` URL, and every service reply carries `nosniff` and a sandboxing CSP. No HTML rendering is offered. |

Two honest limits worth repeating: **TAR carries no per-entry checksum**, so the
panel says the header was verified and the contents were not; and the service
reports which tool opened an archive, because "it worked" via a fallback is not
the same as "the right tool read it".

## Security review

A basic security review was run on 6 December 2026 against web extension
0.7.0 and service 0.5.0, before this repository was published. It followed a
secure-development method: model the threats, reproduce each candidate with a
small harmless fixture, fix it, and prove the fix with a test that is refused
**and** a twin that is still allowed. This section says what was checked and
what was found. It is not a certification, and passing it does not make the
software free of vulnerabilities.

### What was checked

| Threat (CWE) | How it was checked | Result |
|---|---|---|
| Decompression bomb, CWE-409 / CWE-400 | 51 KB tar.gz and zip expanding to 50 MiB, against a 1 MiB limit, in the real image | **Found and fixed.** Before: 50 MiB reached disk before the limit was checked, which at real limits lets one upload fill the volume and get the pod evicted. After: held at the limit; entry-count bombs and the shared disk budget are stopped the same way. |
| Path traversal, CWE-22 | `../`, absolute and drive-letter names in tar and zip, through bsdtar and 7-Zip | Nothing written outside the extraction directory. |
| Link following, CWE-59 | Symlink then write-through, relative symlink out, hard links to absolute and `../` targets | Nothing outside the directory was created or changed; links in the tree are listed, never uploaded, never followed. |
| Another user's extraction, CWE-639 | Source trace of every handler; tests with a second user | Each handler checks ownership. |
| Memory exhaustion via preview, CWE-400 | Oversized document inside an archive sent to the renderer | **Found and fixed.** The file was read into memory before its size was checked; now refused first. |
| Active content on OpenCloud's origin, CWE-79 | Render formats, reply types, SVG preview path | **Hardened.** HTML rendering removed, render blobs typed by the request, SVG shown via `data:` URL, `nosniff` + CSP `sandbox` on every reply. |
| Information exposure, CWE-200 | Anonymous `GET /health` | **Hardened.** Tool versions and limits only for signed-in callers. |
| Vulnerable third-party components, CWE-1395 | OSV for every package in the image; Debian security tracker; `npm audit` on the lockfile | **Found and fixed.** The Debian stable image carried 7-Zip 25.01 and libarchive 3.7.4 with open memory-safety advisories, and the Python service's aiohttp 3.12.15 had published advisories. The image now uses 7-Zip 26.06 and libarchive 3.8.11; since 0.6.0 the service has no third-party modules at all (see the re-check below). |
| Excess privilege in the pod, CWE-250 | Live pod inspected; server-side dry run of the Pod Security `restricted` profile | **Found and fixed.** A service-account token was mounted though the service never calls Kubernetes; now off. The pod passes `restricted`. |

### Limits of this review

- **Where it ran.** Checks ran in the real service image and against one live
  installation (OpenCloud 8.1.0). A large-scale bomb was not run against the
  live service; the mechanism was proven in the image at small limits.
- **Build-time dependencies.** `npm audit` reports advisories in the build
  tooling that comes with `@opencloud-eu/extension-sdk` 8.1.0 (`axios`, `ws`,
  `adm-zip` via the Module Federation type plugin, `minimatch`/`glob`). None of
  them is in the built bundle (`npm audit --omit=dev` reports 0); they wait on
  an SDK update.
- **Decoders stay the main risk.** The service passes untrusted bytes to
  7-Zip and libarchive. They run as an unprivileged child process in a
  read-only container with no Kubernetes credentials, and every rebuild should
  re-check their advisories: signed in, `GET /health` reports the versions.
- **The Go toolchain is part of the attack surface.** The standard library
  is compiled into the binary, so a Go security release means a rebuild:
  bump `GO_IMAGE` in the Dockerfile and run `govulncheck ./...` again.
- Not covered: fuzzing of the decoders, a review of OpenCloud itself, and the
  browser's own PDF viewer.

### Re-check after the Go port (8 December 2026)

Service 0.6.0 replaces the Python service with a Go one. The review above was
for the Python service, so the parts that depend on the code were run again
against the new one:

| Check | Result |
|---|---|
| Every Python test ported to Go and run inside the real image (bsdtar 3.8.11, 7-Zip 26.06) | 24 tests (38 with subtests) pass, none skipped. Bombs held at the limit on disk; traversal, links, ownership, office size gate, HTML refusal, health exposure and headers as before. |
| Do the tests catch a regression? Three deliberate faults, one at a time | Each one fails the suite: without the per-file cap a 51 KB bomb wrote 50 MiB under a 1 MiB limit; without the ownership check another user could preview and write; allowing `..` let a traversing name through. |
| `govulncheck` 1.10.0 (Go 1.27.4, source mode) | No vulnerabilities found. `go list -m all` lists no module besides this one. |
| Pod Security `restricted`, server-side dry run, on the live pod | Passes; no service-account token is mounted, root filesystem read-only. |
| Live installation, through the public path with a short-lived app token | Anonymous `/health` minimal with the security headers; a bad token gets 401; a zip opened by 7-Zip on the server, previewed, rendered as PDF, HTML refused, one nested file written back and read back intact; the extraction is gone after the write. |

The port also fixed one bug the Python service had: writing a file whose
folders did not exist yet in the target created only its immediate parent, and
OpenCloud answers such a request with 409 (measured on the live installation),
so a nested file selected on its own was not written. Every missing ancestor is
now created first, and a test covers it.

To report a vulnerability, see [SECURITY.md](SECURITY.md).

## Tests

```bash
cd web-extension && npm run test:unit     # 61 checks
cd service && go vet ./... && go test ./...   # tests needing bsdtar/7-Zip skip here
cd service && docker build -t opencloud-archive-service:0.6.0 . \
  && docker run --rm --read-only --tmpfs /tmp:size=600m -w /tmp \
     opencloud-archive-service:0.6.0 archive-service.test -test.v
```

The Docker build also refuses unformatted code (`gofmt`) and runs `go vet`.
The image ships the compiled test binary, so the suite can run against the
exact decoders that are deployed.

Both suites cross-check against **real producers** - the system's `zip`, `tar`
and `gzip`, and bsdtar and 7-Zip inside the image - because fixtures we write
ourselves can share our own mistakes. Both report which checks were skipped
when a tool is missing (`go test -v` prints `SKIP`), so "skipped" is never read
as "passed".

## Formats

| Format | Browser | Service |
|---|---|---|
| zip | yes | yes |
| tar, tar.gz, tgz, gz | yes | yes |
| tar.bz2, tar.xz, tar.zst, bz2, xz, zst | no | yes |
| 7z | no | yes |
| rar, rar5 | no | yes (via 7-Zip) |
| cab, iso | no | yes |

Encrypted archives are not opened in either half; no password is ever asked for
or stored.

## Status

Running in production at SidreLabs since 6 December 2026; security review
passed for the checks above on the same day. The Go service (0.6.0) replaced
the Python one in production on 8 December 2026, after the re-check above.
The browser half was verified end to end in a live installation; the service was verified through
its public path with a real token, including the preview endpoint and every
authorisation gate.

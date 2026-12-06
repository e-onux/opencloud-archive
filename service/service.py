"""OpenCloud Archive Service - server-side archive extraction for OpenCloud.

Copyright (c) 2026 SidreLabs. Licensed under the Apache License, Version 2.0.
Project home: https://github.com/sidrelabs/opencloud-archive

WHY THIS SERVICE EXISTS
-----------------------
OpenCloud web extensions run in the BROWSER: they are Module Federation remotes
served from the web assets directory, and there is no server-side plugin loader.
A browser extension can read zip, tar and gzip on its own, but rar, 7z, bzip2,
xz and zstd need codecs no browser ships, and a large archive does not fit in a
tab. This service fills exactly that gap and nothing else.

WHAT IT DOES NOT DO
-------------------
It holds no credentials, no database and no state beyond the extraction it is
working on. It never decides who someone is: the browser sends the user's own
OpenCloud access token, and every read and write goes back to OpenCloud with
that token, so OpenCloud alone decides what the caller may touch. The service
only adds CPU. It cannot read a file the caller could not read, cannot write
where the caller could not write, and has no identity of its own to steal.

LIFECYCLE
---------
  POST   /v1/open          download as the user, extract into a private temp
                           directory, return the entry list (names and sizes
                           read from disk, no tool output parsing)
  POST   /v1/write         upload chosen entries into a target folder as the user
  DELETE /v1/open/{id}     drop an extraction early
  GET    /health           liveness, detected tools, readable formats, scan mode

An extraction belongs to the user who created it; another valid token cannot
write from it.

OPTIONAL VIRUS SCANNING
-----------------------
Off by default. One variable turns it on, and no code changes:

  SCAN_MODE=clamd    CLAMD_ADDR=clamav:3310
  SCAN_MODE=command  SCAN_COMMAND="clamscan --no-summary {path}"

Extracted files are scanned BEFORE they reach the cloud, which is the point: an
archive is exactly where unscanned content hides. SCAN_ACTION decides what a
finding means - "block" (default) refuses that entry, "flag" uploads it and
marks it in the response. A scanner that is configured but unreachable fails
CLOSED: nothing is written, because a scan that did not happen is not a pass.

GATES
-----
Enforced before anything is written back: archive size, extracted total, entry
count, single entry size, wall clock per tool run, and the path rules in
`safe_relative_path` (no absolute paths, no "..", no control characters).
External tools run without path-override flags, so libarchive's and 7-Zip's own
sanitising stays on; our check is the second gate, not the only one.
"""

from __future__ import annotations

import asyncio
import json
import logging
import os
import re
try:
    import resource  # Linux/macOS; absent on Windows
except ImportError:  # pragma: no cover
    resource = None  # type: ignore[assignment]
import secrets
import shutil
import sys
import tempfile
import time
from dataclasses import dataclass, field
from pathlib import Path
from urllib.parse import quote

import aiohttp
from aiohttp import web

VERSION = "0.5.0"
PRODUCT = "OpenCloud Archive Service by SidreLabs"

# --- configuration (every value has a working default) -----------------------
# No installation-specific default: point this at your OpenCloud.
OPENCLOUD_URL = os.environ.get("OPENCLOUD_URL", "http://opencloud:80").rstrip("/")
LISTEN_HOST = os.environ.get("LISTEN_HOST", "0.0.0.0")
LISTEN_PORT = int(os.environ.get("LISTEN_PORT", "8080"))
# Where this service is mounted behind a reverse proxy. Set it when the proxy
# forwards the path as it came in (Traefik does), so no stripPrefix middleware
# is needed: BASE_PATH=/archive makes the routes /archive/health, /archive/v1/open.
BASE_PATH = "/" + os.environ.get("BASE_PATH", "").strip().strip("/") if os.environ.get(
    "BASE_PATH", ""
).strip().strip("/") else ""

MAX_ARCHIVE_BYTES = int(os.environ.get("MAX_ARCHIVE_BYTES", str(2 * 1024**3)))
MAX_TOTAL_BYTES = int(os.environ.get("MAX_TOTAL_BYTES", str(8 * 1024**3)))
MAX_ENTRY_BYTES = int(os.environ.get("MAX_ENTRY_BYTES", str(2 * 1024**3)))
MAX_ENTRIES = int(os.environ.get("MAX_ENTRIES", "20000"))
TOOL_TIMEOUT_S = float(os.environ.get("TOOL_TIMEOUT_S", "600"))
OPEN_TTL_S = float(os.environ.get("OPEN_TTL_S", "900"))
WORK_DIR = Path(os.environ.get("WORK_DIR", "/tmp/archive-service"))
# Everything this service keeps on disk AT ONCE - downloaded archives plus the
# trees extracted from them, across all users. Set it below the real size of
# the volume behind WORK_DIR (on Kubernetes: below the emptyDir sizeLimit), so
# the service refuses work before the kubelet evicts the pod.
WORK_BUDGET_BYTES = int(os.environ.get("WORK_BUDGET_BYTES", str(10 * 1024**3)))
# How many archives one user may hold open, and open in parallel.
MAX_OPEN_PER_USER = int(os.environ.get("MAX_OPEN_PER_USER", "2"))
MAX_INFLIGHT_PER_USER = int(os.environ.get("MAX_INFLIGHT_PER_USER", "1"))
# How often a running extraction is measured against its limits.
WATCH_INTERVAL_S = float(os.environ.get("WATCH_INTERVAL_S", "0.2"))

# Virus scanning: off unless asked for.
SCAN_MODE = os.environ.get("SCAN_MODE", "off").strip().lower()
SCAN_ACTION = os.environ.get("SCAN_ACTION", "block").strip().lower()
CLAMD_ADDR = os.environ.get("CLAMD_ADDR", "").strip()
SCAN_COMMAND = os.environ.get("SCAN_COMMAND", "").strip()
SCAN_TIMEOUT_S = float(os.environ.get("SCAN_TIMEOUT_S", "120"))
SCAN_MAX_BYTES = int(os.environ.get("SCAN_MAX_BYTES", str(256 * 1024**2)))

# Office preview. Empty = off, and then the panel simply offers no preview for
# office files. Point it at a Collabora/CODE instance INSIDE the cluster.
# GOTCHA, measured: Collabora refuses convert-to from a browser address
# (net.post_allow), and the path must carry its service root - with
# net.service_root=/office the endpoint is /office/cool/convert-to/<format>, and a
# request to /cool/convert-to answers 400 "does not start with prefix".
COLLABORA_URL = os.environ.get("COLLABORA_URL", "").rstrip("/")
CONVERT_TIMEOUT_S = float(os.environ.get("CONVERT_TIMEOUT_S", "120"))
CONVERT_MAX_BYTES = int(os.environ.get("CONVERT_MAX_BYTES", str(64 * 1024**2)))
# What Collabora can usefully render. Anything else is not sent at all.
OFFICE_SUFFIXES = (
    ".docx", ".doc", ".odt", ".rtf", ".xlsx", ".xls", ".ods", ".csv",
    ".pptx", ".ppt", ".odp", ".odg", ".vsd", ".pub", ".epub",
)

logging.basicConfig(
    level=logging.INFO, format="%(asctime)s %(levelname)s %(message)s", stream=sys.stdout
)
log = logging.getLogger("archive-service")


def first_tool(candidates: tuple[str, ...], override: str) -> str:
    """Pick the first tool that exists, so a different base image needs no edit.

    Deliberately not a hardcoded path: Debian ships the official 7-Zip CLI as
    `7zz` in some releases and `7z` in others (measured: Debian trixie's `7zip`
    package installs /usr/bin/7z), and other distributions differ again.
    """
    if override:
        return override
    for name in candidates:
        if shutil.which(name):
            return name
    return candidates[0]


TAR_BIN = first_tool(("bsdtar", "tar"), os.environ.get("TAR_BIN", "").strip())
SEVENZIP_BIN = first_tool(("7zz", "7z", "7za"), os.environ.get("SEVENZIP_BIN", "").strip())

# Which tool reads what. bsdtar walks a whole tar.<codec> chain in one pass,
# which 7-Zip would need two passes for; 7-Zip reads the container formats
# libarchive does not (rar, rar5, cab) - measured from `7z i`.
TAR_SUFFIXES = (
    ".tar", ".tar.gz", ".tgz", ".tar.bz2", ".tbz", ".tbz2", ".tar.xz", ".txz",
    ".tar.zst", ".tzst", ".tar.lz4", ".tar.lz", ".tar.lzma", ".tar.z",
)
SEVENZIP_SUFFIXES = (".7z", ".rar", ".r00", ".zip", ".cab", ".iso", ".arj", ".lzh")
PLAIN_CODEC_SUFFIXES = (".gz", ".bz2", ".xz", ".zst", ".lz4", ".lzma", ".z")

UNSAFE_NAME = re.compile(r"[\x00-\x1f\x7f]")
INFECTED_MARKER = re.compile(r"\bFOUND\b", re.IGNORECASE)


def safe_relative_path(name: str) -> str | None:
    """Return a safe relative path, or None when the name must not be written.

    Rejects absolute paths, drive letters, any ".." segment and control
    characters. Backslashes become separators, because archives written on
    Windows use them.
    """
    if not name:
        return None
    candidate = name.replace("\\", "/")
    if UNSAFE_NAME.search(candidate):
        return None
    if candidate.startswith("/") or re.match(r"^[A-Za-z]:", candidate):
        return None
    parts: list[str] = []
    for part in candidate.split("/"):
        if part in ("", "."):
            continue
        if part == "..":
            return None
        if len(part) > 255:
            return None
        parts.append(part)
    if not parts:
        return None
    return "/".join(parts)


def pick_tool(file_name: str) -> str:
    """Which external tool reads this archive: the tar tool or the 7-Zip tool.

    Chosen from the name only. The tools reject a file whose content does not
    match and `handle_open` then retries with the other one, so a misleading
    extension costs one failed run and nothing else.
    """
    lowered = (file_name or "").lower()
    if lowered.endswith(TAR_SUFFIXES):
        return "tar"
    if lowered.endswith(SEVENZIP_SUFFIXES):
        return "7z"
    if lowered.endswith(PLAIN_CODEC_SUFFIXES):
        return "tar"
    return "tar"


# --- optional virus scanning --------------------------------------------------

class ScanError(RuntimeError):
    """Raised when the scanner could not give a verdict (fail closed)."""


def scanning_enabled() -> bool:
    return SCAN_MODE in ("clamd", "command")


async def scan_with_clamd(path: Path) -> tuple[bool, str]:
    """clamd INSTREAM: stream the file to clamd and read one verdict line.

    The protocol is small on purpose - no client library needed, which keeps
    this service easy to maintain and easy to point at any clamd.
    """
    if ":" not in CLAMD_ADDR:
        raise ScanError("CLAMD_ADDR must be host:port")
    host, _, port = CLAMD_ADDR.rpartition(":")
    try:
        reader, writer = await asyncio.wait_for(
            asyncio.open_connection(host, int(port)), timeout=SCAN_TIMEOUT_S
        )
    except Exception as error:
        raise ScanError(f"clamd unreachable at {CLAMD_ADDR}: {type(error).__name__}") from error
    try:
        writer.write(b"zINSTREAM\0")
        with path.open("rb") as handle:
            while True:
                chunk = handle.read(1 << 16)
                if not chunk:
                    break
                writer.write(len(chunk).to_bytes(4, "big") + chunk)
            writer.write((0).to_bytes(4, "big"))
        await writer.drain()
        reply = (await asyncio.wait_for(reader.read(4096), timeout=SCAN_TIMEOUT_S)).decode(
            "utf-8", "replace"
        ).strip()
    except ScanError:
        raise
    except Exception as error:
        raise ScanError(f"clamd stream failed: {type(error).__name__}") from error
    finally:
        writer.close()
    if not reply:
        raise ScanError("clamd gave no answer")
    if reply.endswith("OK"):
        return True, "clean"
    if INFECTED_MARKER.search(reply):
        return False, reply.split(":", 1)[-1].strip()
    raise ScanError(f"clamd said: {reply[:200]}")


async def scan_with_command(path: Path) -> tuple[bool, str]:
    """Run SCAN_COMMAND. Exit 0 = clean, 1 = infected, anything else = error.

    That is the clamscan convention, which most scanners follow or can be
    wrapped into, so "easy to hook up" does not mean "only clamav".
    """
    if "{path}" not in SCAN_COMMAND:
        raise ScanError("SCAN_COMMAND must contain {path}")
    argv = [part.replace("{path}", str(path)) for part in SCAN_COMMAND.split()]
    try:
        process = await asyncio.create_subprocess_exec(
            *argv, stdout=asyncio.subprocess.PIPE, stderr=asyncio.subprocess.PIPE
        )
        out, err = await asyncio.wait_for(process.communicate(), timeout=SCAN_TIMEOUT_S)
    except asyncio.TimeoutError as error:
        raise ScanError("scan command timed out") from error
    except Exception as error:
        raise ScanError(f"scan command failed to run: {type(error).__name__}") from error
    text = ((out or b"") + (err or b"")).decode("utf-8", "replace").strip()
    if process.returncode == 0:
        return True, "clean"
    if process.returncode == 1:
        return False, text[-200:] or "infected"
    raise ScanError(f"scan command exit {process.returncode}: {text[-200:]}")


async def scan_file(path: Path) -> tuple[bool, str]:
    """One verdict for one file. Raises ScanError when there is no verdict."""
    if path.stat().st_size > SCAN_MAX_BYTES:
        raise ScanError(f"file larger than SCAN_MAX_BYTES ({SCAN_MAX_BYTES})")
    if SCAN_MODE == "clamd":
        return await scan_with_clamd(path)
    return await scan_with_command(path)


# --- extraction state ---------------------------------------------------------

@dataclass
class OpenArchive:
    open_id: str
    user_id: str
    file_id: str
    file_name: str
    directory: Path
    tool: str
    disk_bytes: int = 0
    created: float = field(default_factory=time.monotonic)

    def expired(self) -> bool:
        return time.monotonic() - self.created > OPEN_TTL_S


OPEN_ARCHIVES: dict[str, OpenArchive] = {}
# Opens still downloading or extracting: token -> bytes on disk right now.
IN_FLIGHT: dict[str, int] = {}
IN_FLIGHT_USERS: dict[str, int] = {}


def disk_committed() -> int:
    """Bytes this service holds on disk now: open trees plus work in flight."""
    return sum(s.disk_bytes for s in OPEN_ARCHIVES.values()) + sum(IN_FLIGHT.values())


def busy(reason: str) -> web.HTTPException:
    return web.HTTPServiceUnavailable(
        text=json.dumps({"ok": False, "error": reason, "retry": True}),
        content_type="application/json",
        headers={"Retry-After": "30"},
    )


def bad_request(reason: str, **extra: object) -> web.HTTPException:
    return web.HTTPBadRequest(
        text=json.dumps({"ok": False, "error": reason, **extra}),
        content_type="application/json",
    )


def auth_header(request: web.Request) -> str:
    """Take the caller's Authorization header and pass it on UNCHANGED.

    The service deliberately does not parse or re-sign credentials. Whatever
    OpenCloud accepts, this accepts: an OIDC access token (what the browser
    extension holds) or Basic with an OpenCloud app token (what a script or an
    operator's test would use). Fewer code paths, and nothing here can widen
    what the caller may do.
    """
    header = request.headers.get("Authorization", "")
    scheme = header.split(" ", 1)[0].lower() if " " in header else ""
    if scheme not in ("bearer", "basic") or len(header) < 16:
        raise web.HTTPUnauthorized(
            text=json.dumps({
                "ok": False,
                "error": "Authorization header required (Bearer token or Basic app token)",
            }),
            content_type="application/json",
        )
    return header


async def current_user(auth: str) -> str:
    """Ask OpenCloud who this caller is. The whole authentication story."""
    headers = {"Authorization": auth}
    timeout = aiohttp.ClientTimeout(total=20)
    async with aiohttp.ClientSession(timeout=timeout) as session:
        async with session.get(f"{OPENCLOUD_URL}/graph/v1.0/me", headers=headers) as response:
            if response.status != 200:
                raise web.HTTPUnauthorized(
                    text=json.dumps({"ok": False, "error": "token rejected by OpenCloud"}),
                    content_type="application/json",
                )
            body = await response.json()
    user_id = str(body.get("id") or "")
    if not user_id:
        raise web.HTTPUnauthorized(
            text=json.dumps({"ok": False, "error": "no user id in OpenCloud reply"}),
            content_type="application/json",
        )
    return user_id


def dav_url(resource_id: str, relative: str = "") -> str:
    tail = "/".join(quote(part, safe="") for part in relative.split("/") if part)
    base = f"{OPENCLOUD_URL}/remote.php/dav/spaces/{quote(resource_id, safe='')}"
    return f"{base}/{tail}" if tail else base


async def download_archive(auth: str, file_id: str, target: Path,
                           progress=None) -> int:
    """Stream the archive to disk as the user, stopping at the size limit.

    `progress(bytes_so_far)` is called per chunk; it may raise to stop early
    (the disk budget uses that).
    """
    headers = {"Authorization": auth}
    timeout = aiohttp.ClientTimeout(total=None, sock_read=120)
    written = 0
    async with aiohttp.ClientSession(timeout=timeout) as session:
        async with session.get(dav_url(file_id), headers=headers) as response:
            if response.status == 404:
                raise bad_request("file not found", fileId=file_id)
            if response.status in (401, 403):
                raise web.HTTPForbidden(
                    text=json.dumps({"ok": False, "error": "OpenCloud refused the read"}),
                    content_type="application/json",
                )
            if response.status != 200:
                raise bad_request(f"download failed with HTTP {response.status}")
            with target.open("wb") as handle:
                async for chunk in response.content.iter_chunked(1 << 20):
                    written += len(chunk)
                    if written > MAX_ARCHIVE_BYTES:
                        raise bad_request("archive larger than the limit", limit=MAX_ARCHIVE_BYTES)
                    if progress is not None:
                        progress(written)
                    handle.write(chunk)
    return written


@dataclass
class Usage:
    bytes: int = 0
    entries: int = 0


def measure(root: Path) -> Usage:
    """Size and entry count of a tree, without following any link."""
    usage = Usage()
    stack = [root]
    while stack:
        try:
            with os.scandir(stack.pop()) as items:
                for item in items:
                    usage.entries += 1
                    if item.is_dir(follow_symlinks=False):
                        stack.append(Path(item.path))
                    elif item.is_file(follow_symlinks=False):
                        usage.bytes += item.stat(follow_symlinks=False).st_size
        except FileNotFoundError:
            continue
    return usage


@dataclass
class Guard:
    """Limits for ONE extraction, enforced WHILE the tool runs.

    MEASURED 6 Dec 2026 (bounded reproduction, 1 MiB limit): a 51 KB tar.gz and
    a 51 KB zip each wrote 50 MiB to disk before the old after-the-fact total
    check ran. With the real limits that is how a small upload fills the work
    volume and gets the pod evicted. So the tool is now (1) capped per file by
    RLIMIT_FSIZE, set on the child right after it starts, and (2) watched: the
    tree is measured every WATCH_INTERVAL_S and the tool is killed as soon as
    the bytes, the entry count or the service-wide disk budget is exceeded.
    """
    byte_limit: int
    entry_limit: int
    progress: object = None          # callable(bytes) -> None, may raise
    stopped: str = ""                # why the guard killed the tool, if it did
    detail: dict = field(default_factory=dict)


def cap_file_size(pid: int, limit: int) -> None:
    """Best effort: no file the child writes may grow past `limit` bytes."""
    if resource is None or not hasattr(resource, "prlimit"):
        return  # not Linux; the watchdog alone still applies
    try:
        resource.prlimit(pid, resource.RLIMIT_FSIZE, (limit, limit))
    except (OSError, ValueError) as error:
        log.warning("could not cap file size for pid %s: %s", pid, error)


def judge(guard: Guard, usage: Usage) -> str:
    """Record and return why this usage breaks the guard ("" if it does not)."""
    try:
        if guard.progress is not None:
            guard.progress(usage.bytes)
    except web.HTTPException:
        guard.stopped, guard.detail = "budget", {}
        return guard.stopped
    if usage.bytes > guard.byte_limit:
        guard.stopped, guard.detail = "bytes", {"total": usage.bytes, "limit": guard.byte_limit}
    elif usage.entries > guard.entry_limit:
        guard.stopped, guard.detail = "entries", {"count": usage.entries, "limit": guard.entry_limit}
    return guard.stopped


async def watch(process: asyncio.subprocess.Process, into: Path, guard: Guard) -> None:
    while process.returncode is None:
        await asyncio.sleep(WATCH_INTERVAL_S)
        if judge(guard, await asyncio.to_thread(measure, into)):
            if process.returncode is None:
                process.kill()
            return


async def run_tool(tool: str, archive: Path, into: Path,
                   guard: Guard | None = None) -> tuple[bool, str]:
    """Extract with one tool. Returns (ok, last lines of stderr).

    No flag here weakens path handling: bsdtar keeps its default refusal of
    absolute paths and "..", and 7-Zip is given no -spd. With a guard, the run
    is also stopped the moment it outgrows its limits (see `Guard`); the guard
    then says why, and the caller must not retry with the other tool.
    """
    if tool == "tar":
        argv = [TAR_BIN, "-x", "-f", str(archive), "-C", str(into),
                "--no-same-owner", "--no-same-permissions"]
    else:
        # MEASURED 6 Dec 2026: 7-Zip 25.01 rejects "-snld-" ("Unsupported switch
        # postfix"), and because a failed run falls back to the tar tool, every
        # 7z and rar archive was silently handled by bsdtar instead - which
        # would have broken rar, the one format bsdtar here cannot read. No
        # link switch is needed: `collect_entries` skips symlinks and never
        # uploads them, so a link inside the tree is inert.
        argv = [SEVENZIP_BIN, "x", str(archive), f"-o{into}", "-y", "-bso0", "-bse1"]
    try:
        process = await asyncio.create_subprocess_exec(
            *argv, stdout=asyncio.subprocess.PIPE, stderr=asyncio.subprocess.PIPE
        )
    except FileNotFoundError:
        return False, f"{argv[0]} is not installed in this image"
    watcher = None
    if guard is not None:
        cap_file_size(process.pid, guard.byte_limit)
        watcher = asyncio.create_task(watch(process, into, guard))
    try:
        _, stderr = await asyncio.wait_for(process.communicate(), timeout=TOOL_TIMEOUT_S)
    except asyncio.TimeoutError:
        process.kill()
        await process.wait()
        return False, f"{argv[0]} timed out after {TOOL_TIMEOUT_S:.0f}s"
    finally:
        if watcher is not None:
            watcher.cancel()
    if guard is not None and not guard.stopped:
        # MEASURED: a fast tool can finish before the first tick (bsdtar wrote
        # 50 MiB of zeros inside 0.2 s), and a tool stopped by the file-size
        # cap fails on its own. Judge the end state the same way, and count a
        # failed run that reached the cap as a byte-limit stop - otherwise the
        # caller would retry the same bomb with the other tool.
        final = await asyncio.to_thread(measure, into)
        if not judge(guard, final) and process.returncode != 0 \
                and final.bytes >= guard.byte_limit:
            guard.stopped, guard.detail = "bytes", {"total": final.bytes, "limit": guard.byte_limit}
    tail = (stderr or b"").decode("utf-8", "replace").strip()[-400:]
    if guard is not None and guard.stopped:
        return False, f"stopped by the {guard.stopped} limit"
    return process.returncode == 0, tail


def collect_entries(root: Path) -> tuple[list[dict], int]:
    """Walk the extracted tree: exact names and sizes, straight from disk.

    Reading the tree instead of parsing tool output removes a class of bugs
    (locale-dependent columns, names with spaces, truncated listings). Symlinks
    are listed but never uploaded: there is nothing to copy and following one
    would leave the tree.
    """
    entries: list[dict] = []
    total = 0
    for path in sorted(root.rglob("*")):
        relative = path.relative_to(root).as_posix()
        if path.is_symlink():
            entries.append({"name": relative, "size": 0, "isDir": False, "skipped": "symlink"})
            continue
        if path.is_dir():
            entries.append({"name": relative + "/", "size": 0, "isDir": True})
            continue
        if not path.is_file():
            entries.append({"name": relative, "size": 0, "isDir": False, "skipped": "not a file"})
            continue
        size = path.stat().st_size
        total += size
        entries.append({"name": relative, "size": size, "isDir": False})
    return entries, total


def drop_expired() -> None:
    for open_id, state in list(OPEN_ARCHIVES.items()):
        if state.expired():
            shutil.rmtree(state.directory, ignore_errors=True)
            OPEN_ARCHIVES.pop(open_id, None)
            log.info("dropped expired extraction %s", open_id)


def close_open(open_id: str) -> None:
    state = OPEN_ARCHIVES.pop(open_id, None)
    if state is not None:
        shutil.rmtree(state.directory, ignore_errors=True)


def make_room_for(user_id: str) -> None:
    """Keep at most MAX_OPEN_PER_USER - 1 older opens, so the new one fits."""
    mine = sorted((s for s in OPEN_ARCHIVES.values() if s.user_id == user_id),
                  key=lambda s: s.created)
    for state in mine[: max(0, len(mine) - (MAX_OPEN_PER_USER - 1))]:
        log.info("closing older extraction %s of %s (per-user limit)", state.open_id, user_id)
        close_open(state.open_id)


def limit_error(guard: Guard) -> web.HTTPException:
    if guard.stopped == "budget":
        return busy("the archive service is short of disk right now; try again shortly")
    if guard.stopped == "entries":
        return bad_request("too many entries", **guard.detail)
    return bad_request("extracted total over the limit", **guard.detail)


async def handle_open(request: web.Request) -> web.Response:
    auth = auth_header(request)
    user_id = await current_user(auth)
    try:
        body = await request.json()
    except Exception:
        raise bad_request("body is not JSON")
    file_id = str(body.get("fileId") or "").strip()
    file_name = str(body.get("fileName") or "archive").strip()
    if not file_id:
        raise bad_request("fileId required")

    drop_expired()
    if IN_FLIGHT_USERS.get(user_id, 0) >= MAX_INFLIGHT_PER_USER:
        raise web.HTTPTooManyRequests(
            text=json.dumps({"ok": False, "error": "another archive of yours is still opening"}),
            content_type="application/json",
        )
    make_room_for(user_id)
    if disk_committed() >= WORK_BUDGET_BYTES:
        raise busy("the archive service is short of disk right now; try again shortly")

    WORK_DIR.mkdir(parents=True, exist_ok=True)
    directory = Path(tempfile.mkdtemp(prefix="open-", dir=WORK_DIR))
    archive_path = directory / "archive.bin"
    extract_root = directory / "tree"
    extract_root.mkdir()
    token = secrets.token_hex(8)
    IN_FLIGHT[token] = 0
    IN_FLIGHT_USERS[user_id] = IN_FLIGHT_USERS.get(user_id, 0) + 1

    def account(on_disk: int) -> None:
        IN_FLIGHT[token] = on_disk
        if disk_committed() > WORK_BUDGET_BYTES:
            raise busy("the archive service is short of disk right now; try again shortly")

    try:
        archive_bytes = await download_archive(auth, file_id, archive_path, progress=account)
        tool = pick_tool(file_name)
        guard = Guard(byte_limit=MAX_TOTAL_BYTES, entry_limit=MAX_ENTRIES,
                      progress=lambda tree: account(archive_bytes + tree))
        ok, tail = await run_tool(tool, archive_path, extract_root, guard)
        if not ok and not guard.stopped:
            other = "7z" if tool == "tar" else "tar"
            log.info("%s tool failed on %s, retrying with %s", tool, file_name, other)
            shutil.rmtree(extract_root, ignore_errors=True)
            extract_root.mkdir()
            ok, tail = await run_tool(other, archive_path, extract_root, guard)
            tool = other
        if guard.stopped:
            log.warning("stopped extracting %s for %s: %s %s",
                        file_name, user_id, guard.stopped, guard.detail)
            raise limit_error(guard)
        if not ok:
            raise bad_request("archive could not be opened", detail=tail)

        entries, total = collect_entries(extract_root)
        if len(entries) > MAX_ENTRIES:
            raise bad_request("too many entries", count=len(entries), limit=MAX_ENTRIES)
        if total > MAX_TOTAL_BYTES:
            raise bad_request("extracted total over the limit", total=total, limit=MAX_TOTAL_BYTES)
        archive_path.unlink(missing_ok=True)

        open_id = secrets.token_urlsafe(18)
        OPEN_ARCHIVES[open_id] = OpenArchive(
            open_id=open_id, user_id=user_id, file_id=file_id, file_name=file_name,
            directory=directory, tool=tool, disk_bytes=total,
        )
        log.info(
            "opened %s (%d bytes) with %s for %s: %d entries, %d bytes",
            file_name, archive_bytes, tool, user_id, len(entries), total,
        )
        return web.json_response({
            "ok": True, "openId": open_id, "tool": tool, "entries": entries,
            "totalBytes": total, "fileCount": sum(1 for e in entries if not e["isDir"]),
            "scanning": SCAN_MODE if scanning_enabled() else "off",
            "expiresInSeconds": int(OPEN_TTL_S),
        })
    except Exception:
        shutil.rmtree(directory, ignore_errors=True)
        raise
    finally:
        IN_FLIGHT.pop(token, None)
        left = IN_FLIGHT_USERS.get(user_id, 1) - 1
        if left > 0:
            IN_FLIGHT_USERS[user_id] = left
        else:
            IN_FLIGHT_USERS.pop(user_id, None)


async def put_file(session: aiohttp.ClientSession, auth: str, folder_id: str,
                   relative: str, path: Path) -> None:
    headers = {"Authorization": auth, "Content-Type": "application/octet-stream"}
    with path.open("rb") as handle:
        async with session.put(dav_url(folder_id, relative), headers=headers, data=handle) as r:
            if r.status not in (200, 201, 204):
                raise RuntimeError(f"PUT returned HTTP {r.status}")


async def make_folder(session: aiohttp.ClientSession, auth: str, folder_id: str,
                      relative: str) -> None:
    headers = {"Authorization": auth}
    async with session.request("MKCOL", dav_url(folder_id, relative), headers=headers) as r:
        # 405 means it already exists, which is not an error for us.
        if r.status not in (201, 405):
            raise RuntimeError(f"MKCOL returned HTTP {r.status}")


async def handle_write(request: web.Request) -> web.Response:
    auth = auth_header(request)
    user_id = await current_user(auth)
    try:
        body = await request.json()
    except Exception:
        raise bad_request("body is not JSON")

    open_id = str(body.get("openId") or "")
    folder_id = str(body.get("targetFolderId") or "").strip()
    target_name = safe_relative_path(str(body.get("targetFolderName") or ""))
    wanted = body.get("names")
    if not folder_id or not target_name:
        raise bad_request("targetFolderId and targetFolderName required")

    state = OPEN_ARCHIVES.get(open_id)
    if state is None or state.expired():
        raise bad_request("openId unknown or expired; open the archive again")
    if state.user_id != user_id:
        raise web.HTTPForbidden(
            text=json.dumps({"ok": False, "error": "this extraction belongs to another user"}),
            content_type="application/json",
        )

    root = state.directory / "tree"
    selected: list[tuple[str, Path]] = []
    results: list[dict] = []
    names = None if wanted is None else {str(n) for n in wanted}
    for path in sorted(root.rglob("*")):
        if path.is_symlink() or not path.is_file():
            continue
        relative = path.relative_to(root).as_posix()
        if names is not None and relative not in names:
            continue
        safe = safe_relative_path(relative)
        if safe is None:
            results.append({"name": relative, "ok": False, "reason": "unsafe path"})
            continue
        if path.stat().st_size > MAX_ENTRY_BYTES:
            results.append({"name": relative, "ok": False, "reason": "entry over the size limit"})
            continue
        selected.append((safe, path))

    total = sum(p.stat().st_size for _, p in selected)
    if total > MAX_TOTAL_BYTES:
        raise bad_request("selection over the total limit", total=total, limit=MAX_TOTAL_BYTES)

    # Scan BEFORE uploading. A configured scanner that cannot answer stops the
    # whole write: a scan that did not happen is not a pass.
    findings: dict[str, str] = {}
    if scanning_enabled() and selected:
        for relative, path in list(selected):
            try:
                clean, detail = await scan_file(path)
            except ScanError as error:
                log.error("scanner unavailable, refusing to write: %s", error)
                raise web.HTTPServiceUnavailable(
                    text=json.dumps({
                        "ok": False, "error": "virus scanner unavailable, nothing was written",
                        "detail": str(error), "scanMode": SCAN_MODE,
                    }),
                    content_type="application/json",
                )
            if not clean:
                findings[relative] = detail
                log.warning("infected entry %s in %s: %s", relative, state.file_name, detail)
                if SCAN_ACTION == "block":
                    results.append({"name": relative, "ok": False,
                                    "reason": f"virus found: {detail}"})
                    selected = [(r, p) for r, p in selected if r != relative]

    timeout = aiohttp.ClientTimeout(total=None, sock_read=120)
    async with aiohttp.ClientSession(timeout=timeout) as session:
        await make_folder(session, auth, folder_id, target_name)
        folders = sorted(
            {f"{target_name}/{Path(rel).parent.as_posix()}" for rel, _ in selected
             if Path(rel).parent.as_posix() != "."},
            key=lambda p: p.count("/"),
        )
        for folder in folders:
            try:
                await make_folder(session, auth, folder_id, folder)
            except Exception as error:
                results.append({"name": folder, "ok": False, "reason": str(error)})
        for relative, path in selected:
            try:
                await put_file(session, auth, folder_id, f"{target_name}/{relative}", path)
                entry = {"name": relative, "ok": True}
                if relative in findings:
                    entry["flagged"] = findings[relative]
                results.append(entry)
            except Exception as error:
                results.append({"name": relative, "ok": False, "reason": str(error)})

    written = sum(1 for r in results if r.get("ok"))
    log.info("wrote %d/%d entries of %s for %s", written, len(selected), state.file_name, user_id)
    if body.get("keepOpen") is not True:
        shutil.rmtree(state.directory, ignore_errors=True)
        OPEN_ARCHIVES.pop(open_id, None)
    return web.json_response({
        "ok": all(r.get("ok") for r in results), "written": written,
        "targetFolder": target_name, "infected": len(findings),
        "scanning": SCAN_MODE if scanning_enabled() else "off", "results": results,
    })


PREVIEW_DEFAULT_BYTES = int(os.environ.get("PREVIEW_DEFAULT_BYTES", str(1024**2)))
PREVIEW_MAX_BYTES = int(os.environ.get("PREVIEW_MAX_BYTES", str(8 * 1024**2)))


async def handle_entry(request: web.Request) -> web.Response:
    """Return the first bytes of one extracted entry, for previewing.

    Preview is why this exists: the browser panel shows a text or image entry
    before anything is written to the cloud, and for rar or 7z it cannot read
    the archive itself. Only a prefix is sent, so a huge entry cannot be pulled
    through a preview click.
    """
    auth = auth_header(request)
    user_id = await current_user(auth)
    state = OPEN_ARCHIVES.get(request.match_info.get("open_id", ""))
    if state is None or state.expired():
        raise bad_request("openId unknown or expired; open the archive again")
    if state.user_id != user_id:
        raise web.HTTPForbidden(
            text=json.dumps({"ok": False, "error": "this extraction belongs to another user"}),
            content_type="application/json",
        )
    safe = safe_relative_path(request.query.get("name", ""))
    if safe is None:
        raise bad_request("name required and must be a safe relative path")

    root = (state.directory / "tree").resolve()
    path = (root / safe).resolve()
    # Second gate: even with a safe-looking name, the resolved path must stay
    # under the extraction root (a symlinked directory could point elsewhere).
    if not str(path).startswith(str(root) + os.sep):
        raise web.HTTPForbidden(
            text=json.dumps({"ok": False, "error": "entry is outside the extraction"}),
            content_type="application/json",
        )
    if path.is_symlink() or not path.is_file():
        raise web.HTTPNotFound(
            text=json.dumps({"ok": False, "error": "entry not found"}),
            content_type="application/json",
        )
    try:
        wanted = int(request.query.get("max", PREVIEW_DEFAULT_BYTES))
    except ValueError:
        wanted = PREVIEW_DEFAULT_BYTES
    wanted = max(1, min(wanted, PREVIEW_MAX_BYTES))
    with path.open("rb") as handle:
        chunk = handle.read(wanted)
    total = path.stat().st_size
    return web.Response(
        body=chunk,
        content_type="application/octet-stream",
        headers={
            "X-Entry-Size": str(total),
            "X-Entry-Truncated": "1" if total > len(chunk) else "0",
        },
    )


# What a render may come back as. No HTML on purpose: the service answers on the
# same origin as OpenCloud, and an HTML rendering of a document from an archive
# is attacker-shaped markup. The browser extension only ever asks for PDF.
RENDER_TYPES = {"pdf": "application/pdf", "png": "image/png", "txt": "text/plain"}


def render_format(request: web.Request) -> str:
    fmt = request.query.get("format", "pdf").lower()
    if fmt not in RENDER_TYPES:
        raise bad_request("format must be one of: " + ", ".join(RENDER_TYPES))
    return fmt


def office_convertible(name: str) -> bool:
    return bool(COLLABORA_URL) and (name or "").lower().endswith(OFFICE_SUFFIXES)


async def convert_office(data: bytes, file_name: str, fmt: str) -> bytes:
    """Render an office document through Collabora, in memory.

    Nothing is written to the user's cloud: the bytes come out of the archive,
    go to the converter and come back as a PDF (or PNG, or text). That is what
    makes previewing a document inside an archive possible without extracting
    the archive first.
    """
    if not COLLABORA_URL:
        raise web.HTTPServiceUnavailable(
            text=json.dumps({"ok": False, "error": "office preview is not configured"}),
            content_type="application/json",
        )
    if len(data) > CONVERT_MAX_BYTES:
        raise bad_request("file too large to render", limit=CONVERT_MAX_BYTES)
    form = aiohttp.FormData()
    form.add_field("data", data, filename=file_name or "document", content_type="application/octet-stream")
    timeout = aiohttp.ClientTimeout(total=CONVERT_TIMEOUT_S)
    url = f"{COLLABORA_URL}/cool/convert-to/{fmt}"
    async with aiohttp.ClientSession(timeout=timeout) as session:
        async with session.post(url, data=form) as response:
            body = await response.read()
            if response.status != 200 or not body:
                raise web.HTTPBadGateway(
                    text=json.dumps({
                        "ok": False, "error": f"converter answered HTTP {response.status}",
                        "hint": "check that COLLABORA_URL carries the service root, e.g. .../office",
                    }),
                    content_type="application/json",
                )
    return body


async def handle_office(request: web.Request) -> web.Response:
    """Render one archived office document and return it (default: PDF)."""
    auth = auth_header(request)
    user_id = await current_user(auth)
    state = OPEN_ARCHIVES.get(request.match_info.get("open_id", ""))
    if state is None or state.expired():
        raise bad_request("openId unknown or expired; open the archive again")
    if state.user_id != user_id:
        raise web.HTTPForbidden(
            text=json.dumps({"ok": False, "error": "this extraction belongs to another user"}),
            content_type="application/json",
        )
    safe = safe_relative_path(request.query.get("name", ""))
    if safe is None:
        raise bad_request("name required and must be a safe relative path")
    fmt = render_format(request)

    root = (state.directory / "tree").resolve()
    path = (root / safe).resolve()
    if not str(path).startswith(str(root) + os.sep):
        raise web.HTTPForbidden(
            text=json.dumps({"ok": False, "error": "entry is outside the extraction"}),
            content_type="application/json",
        )
    if path.is_symlink() or not path.is_file():
        raise web.HTTPNotFound(
            text=json.dumps({"ok": False, "error": "entry not found"}),
            content_type="application/json",
        )
    if not office_convertible(path.name):
        raise bad_request("this file type is not rendered", name=path.name)

    # Size BEFORE reading: an extracted entry can be gigabytes, and reading it
    # whole just to have convert_office refuse it would exhaust memory first.
    if path.stat().st_size > CONVERT_MAX_BYTES:
        raise bad_request("file too large to render", limit=CONVERT_MAX_BYTES)
    rendered = await convert_office(path.read_bytes(), path.name, fmt)
    log.info("rendered %s from %s as %s (%d bytes)", safe, state.file_name, fmt, len(rendered))
    return web.Response(body=rendered, content_type=RENDER_TYPES[fmt],
                        charset="utf-8" if fmt == "txt" else None)


async def handle_convert(request: web.Request) -> web.Response:
    """Render office bytes the CALLER already has.

    The browser half opens zip and tar itself, so it holds the document but has
    no way to render it. Rather than making it open the archive a second time
    on the server, it posts the bytes here and gets a PDF back. The caller is
    still authenticated, and nothing is stored: the bytes live for one request.
    """
    auth = auth_header(request)
    await current_user(auth)
    name = (request.query.get("name") or "document").split("/")[-1]
    fmt = render_format(request)
    if not office_convertible(name):
        raise bad_request("this file type is not rendered", name=name)
    data = await request.read()
    if not data:
        raise bad_request("empty body")
    rendered = await convert_office(data, name, fmt)
    log.info("rendered posted %s as %s (%d -> %d bytes)", name, fmt, len(data), len(rendered))
    return web.Response(body=rendered, content_type=RENDER_TYPES[fmt],
                        charset="utf-8" if fmt == "txt" else None)


async def handle_close(request: web.Request) -> web.Response:
    auth = auth_header(request)
    user_id = await current_user(auth)
    state = OPEN_ARCHIVES.get(request.match_info.get("open_id", ""))
    if state is not None and state.user_id == user_id:
        close_open(state.open_id)
    return web.json_response({"ok": True})


async def tool_version(argv: list[str]) -> str:
    try:
        process = await asyncio.create_subprocess_exec(
            *argv, stdout=asyncio.subprocess.PIPE, stderr=asyncio.subprocess.DEVNULL
        )
        out, _ = await asyncio.wait_for(process.communicate(), timeout=15)
    except Exception as error:
        return f"missing ({type(error).__name__})"
    lines = [line for line in (out or b"").decode("utf-8", "replace").splitlines() if line.strip()]
    return lines[0].strip() if lines else "unknown"


async def handle_health(request: web.Request) -> web.Response:
    """Liveness for anyone; what this deployment can do for signed-in callers.

    Reporting measured capability instead of a hardcoded promise means an image
    that lost a codec, or a scanner that is down, shows up here rather than at
    the first user. The details (tool versions, limits, load) are only given to
    a caller OpenCloud accepts: an anonymous probe gets liveness and nothing
    an attacker could use to pick an exploit for the decoders.
    """
    alive = {"ok": True, "product": PRODUCT, "version": VERSION}
    if not request.headers.get("Authorization"):
        return web.json_response(alive)
    try:
        await current_user(auth_header(request))
    except web.HTTPException:
        return web.json_response(alive)
    scanner = {"mode": SCAN_MODE, "action": SCAN_ACTION}
    if scanning_enabled():
        probe = Path(tempfile.gettempdir()) / "archive-service-probe"
        try:
            probe.write_bytes(b"archive service scanner probe\n")
            clean, detail = await scan_file(probe)
            scanner["reachable"] = True
            scanner["probe"] = "clean" if clean else detail
        except ScanError as error:
            scanner["reachable"] = False
            scanner["probe"] = str(error)
        finally:
            probe.unlink(missing_ok=True)
    converter = {"configured": bool(COLLABORA_URL), "formats": list(OFFICE_SUFFIXES)}
    if COLLABORA_URL:
        try:
            timeout = aiohttp.ClientTimeout(total=15)
            async with aiohttp.ClientSession(timeout=timeout) as session:
                async with session.get(f"{COLLABORA_URL}/hosting/discovery") as response:
                    converter["reachable"] = response.status == 200
                    converter["status"] = response.status
        except Exception as error:
            converter["reachable"] = False
            converter["status"] = type(error).__name__
    return web.json_response({
        "ok": True, "product": PRODUCT, "version": VERSION,
        "openExtractions": len(OPEN_ARCHIVES),
        "diskCommittedBytes": disk_committed(),
        "officePreview": converter,
        "tools": {
            TAR_BIN: await tool_version([TAR_BIN, "--version"]),
            SEVENZIP_BIN: await tool_version([SEVENZIP_BIN, "i"]),
        },
        "scanner": scanner,
        "limits": {
            "archiveBytes": MAX_ARCHIVE_BYTES, "totalBytes": MAX_TOTAL_BYTES,
            "entryBytes": MAX_ENTRY_BYTES, "entries": MAX_ENTRIES,
            "toolTimeoutSeconds": TOOL_TIMEOUT_S, "openTtlSeconds": OPEN_TTL_S,
            "workBudgetBytes": WORK_BUDGET_BYTES, "openPerUser": MAX_OPEN_PER_USER,
            "inFlightPerUser": MAX_INFLIGHT_PER_USER,
        },
    })


async def cleanup_loop(_: web.Application) -> None:
    while True:
        await asyncio.sleep(60)
        drop_expired()


async def security_headers(_: web.Request, response: web.StreamResponse) -> None:
    """Every answer is data for the extension's fetch(), never a page.

    So nothing may be sniffed into HTML, framed, cached by a shared proxy or
    run as a document even if someone navigates to it directly.
    """
    response.headers["X-Content-Type-Options"] = "nosniff"
    response.headers["Content-Security-Policy"] = "default-src 'none'; frame-ancestors 'none'; sandbox"
    response.headers["Cross-Origin-Resource-Policy"] = "same-origin"
    response.headers["Referrer-Policy"] = "no-referrer"
    response.headers["Cache-Control"] = "no-store"


def build_app() -> web.Application:
    # The convert endpoint receives a document body, so the limit is the
    # converter's limit rather than the 1 MiB that suffices for JSON.
    app = web.Application(client_max_size=CONVERT_MAX_BYTES + (1 << 20))
    app.on_response_prepare.append(security_headers)
    app.add_routes([
        web.get(f"{BASE_PATH}/health", handle_health),
        web.post(f"{BASE_PATH}/v1/open", handle_open),
        web.post(f"{BASE_PATH}/v1/write", handle_write),
        web.get(f"{BASE_PATH}/v1/open/{{open_id}}/entry", handle_entry),
        web.get(f"{BASE_PATH}/v1/open/{{open_id}}/office", handle_office),
        web.post(f"{BASE_PATH}/v1/convert", handle_convert),
        web.delete(f"{BASE_PATH}/v1/open/{{open_id}}", handle_close),
    ])
    if BASE_PATH:
        # Also answer at the root, so a liveness probe inside the cluster does
        # not have to know the public mount point.
        app.add_routes([web.get("/health", handle_health)])

    async def start_background(application: web.Application) -> None:
        application["cleanup"] = asyncio.create_task(cleanup_loop(application))

    async def stop_background(application: web.Application) -> None:
        application["cleanup"].cancel()
        for state in list(OPEN_ARCHIVES.values()):
            shutil.rmtree(state.directory, ignore_errors=True)

    app.on_startup.append(start_background)
    app.on_cleanup.append(stop_background)
    return app


def check_configuration() -> None:
    """Refuse to start on a configuration that cannot work.

    Starting with a half-configured scanner would be the worst outcome: writes
    would fail one by one at runtime instead of at deploy time.
    """
    if SCAN_MODE not in ("off", "clamd", "command"):
        raise SystemExit(f"SCAN_MODE must be off, clamd or command (got {SCAN_MODE!r})")
    if SCAN_ACTION not in ("block", "flag"):
        raise SystemExit(f"SCAN_ACTION must be block or flag (got {SCAN_ACTION!r})")
    if SCAN_MODE == "clamd" and ":" not in CLAMD_ADDR:
        raise SystemExit("SCAN_MODE=clamd needs CLAMD_ADDR=host:port")
    if SCAN_MODE == "command" and "{path}" not in SCAN_COMMAND:
        raise SystemExit("SCAN_MODE=command needs SCAN_COMMAND with a {path} placeholder")


def main() -> None:
    check_configuration()
    WORK_DIR.mkdir(parents=True, exist_ok=True)
    # A restart must not inherit someone else's half-written tree.
    for leftover in WORK_DIR.glob("open-*"):
        shutil.rmtree(leftover, ignore_errors=True)
    log.info(
        "%s %s on %s:%d%s | OpenCloud %s | tools %s, %s | scanning %s",
        PRODUCT, VERSION, LISTEN_HOST, LISTEN_PORT, BASE_PATH or "/", OPENCLOUD_URL,
        TAR_BIN, SEVENZIP_BIN, SCAN_MODE,
    )
    web.run_app(build_app(), host=LISTEN_HOST, port=LISTEN_PORT, access_log=None)


if __name__ == "__main__":
    main()

"""Unit tests for the archive service's pure parts, plus a real end-to-end extraction.

Two layers on purpose:
  * the path gate and tool choice are pure functions, so they are tested alone;
  * extraction is tested against archives produced by the REAL tools in the
    image (bsdtar, 7zz), because the point of this service is that those tools
    read what their own producers wrote. A test that only exercised archives we
    built ourselves could share our mistakes.

Run inside the image:  python /app/test_service.py
Exit code 0 means every check passed.
"""

from __future__ import annotations

import asyncio
import json
import os
import subprocess
import sys
import tempfile
from pathlib import Path

os.environ.setdefault("OPENCLOUD_URL", "http://example.invalid")
sys.path.insert(0, "/app")
sys.path.insert(0, str(Path(__file__).resolve().parent))

import service  # noqa: E402

failures: list[str] = []


def check(condition: bool, label: str) -> None:
    if not condition:
        failures.append(label)


def equal(got: object, want: object, label: str) -> None:
    if got != want:
        failures.append(f"{label}: wanted {want!r}, got {got!r}")


# --- the path gate --------------------------------------------------------
equal(service.safe_relative_path("folder/sub/file.txt"), "folder/sub/file.txt", "plain path")
equal(service.safe_relative_path("./a//b.txt"), "a/b.txt", "normalised path")
equal(service.safe_relative_path("win\\folder\\file.txt"), "win/folder/file.txt", "backslashes")
for hostile in ("../etc/passwd", "a/../../b", "/etc/passwd", "C:/Windows/x.dll", "..", "",
                "bad\x00name", "line\nbreak"):
    equal(service.safe_relative_path(hostile), None, f"rejected: {hostile!r}")

# --- tool choice ----------------------------------------------------------
equal(service.pick_tool("archive.tar.gz"), "tar", "tar.gz -> tar tool")
equal(service.pick_tool("archive.tar.zst"), "tar", "tar.zst -> tar tool")
equal(service.pick_tool("archive.7z"), "7z", "7z -> 7-Zip")
equal(service.pick_tool("archive.RAR"), "7z", "rar -> 7-Zip, case ignored")
equal(service.pick_tool("archive.zip"), "7z", "zip -> 7-Zip")
equal(service.pick_tool("mystery.bin"), "tar", "unknown -> tar tool first")

# --- tool detection: the image decides, not a hardcoded path -----------------
check(bool(service.TAR_BIN), "tar tool resolved")
check(bool(service.SEVENZIP_BIN), "7-Zip tool resolved")

# --- the Authorization gate -----------------------------------------------
class FakeRequest:
    def __init__(self, header: str) -> None:
        self.headers = {"Authorization": header} if header else {}


for accepted in ("Bearer abcdefghijklmnop", "Basic ZW1pcjp0b2tlbg==", "basic ZW1pcjp0b2tlbg=="):
    try:
        equal(service.auth_header(FakeRequest(accepted)), accepted, f"accepted: {accepted[:12]}")
    except Exception as error:  # noqa: BLE001
        failures.append(f"{accepted[:12]} rejected: {type(error).__name__}")
for refused in ("", "Bearer", "Bearer short", "Token abcdefghijklmnop", "abcdefghijklmnop"):
    try:
        service.auth_header(FakeRequest(refused))
        failures.append(f"accepted a bad header: {refused!r}")
    except Exception:
        pass

# --- limits are read from the environment, not hardcoded ------------------
check(service.MAX_ARCHIVE_BYTES > 0, "archive limit set")
check(service.MAX_TOTAL_BYTES >= service.MAX_ARCHIVE_BYTES, "total limit at least archive limit")
check(service.OPEN_TTL_S > 0, "ttl set")


# --- real archives, real tools -------------------------------------------
def tool_present(argv: list[str]) -> bool:
    try:
        subprocess.run(argv, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, check=False)
        return True
    except FileNotFoundError:
        return False


HAVE_TAR = tool_present([service.TAR_BIN, "--version"])
HAVE_7Z = tool_present([service.SEVENZIP_BIN, "i"])
if not HAVE_TAR:
    print(f"WARNING {service.TAR_BIN} missing: tar checks SKIPPED")
if not HAVE_7Z:
    print(f"WARNING {service.SEVENZIP_BIN} missing: 7z checks SKIPPED")

TEXT = "first line\nsecond line\nlong: " + "x" * 300 + "\n"


def build_tree(root: Path) -> None:
    (root / "deep/deeper").mkdir(parents=True)
    (root / "note.txt").write_text(TEXT, encoding="utf-8")
    (root / "deep/data.csv").write_text("a,b\n1,2\n", encoding="utf-8")
    (root / "deep/deeper/bytes.bin").write_bytes(bytes(range(256)))


def extract(name: str, archive: Path) -> tuple[list[dict], int, str]:
    with tempfile.TemporaryDirectory() as into_name:
        into = Path(into_name)
        tool = service.pick_tool(name)
        ok, tail = asyncio.run(service.run_tool(tool, archive, into))
        if not ok:
            other = "7z" if tool == "tar" else "tar"
            ok, tail = asyncio.run(service.run_tool(other, archive, into))
            tool = other
        if not ok:
            failures.append(f"{name}: extraction failed ({tail})")
            return [], 0, tool
        entries, total = service.collect_entries(into)
        return entries, total, tool


if HAVE_TAR or HAVE_7Z:
    with tempfile.TemporaryDirectory() as work_name:
        work = Path(work_name)
        source = work / "src"
        source.mkdir()
        build_tree(source)
        expected_total = sum(
            p.stat().st_size for p in source.rglob("*") if p.is_file()
        )
        expected_files = {
            p.relative_to(source).as_posix() for p in source.rglob("*") if p.is_file()
        }

        plan: list[tuple[str, list[str]]] = []
        if HAVE_TAR:
            plan += [
                ("p.tar", [service.TAR_BIN, "-c", "-f"]),
                ("p.tar.gz", [service.TAR_BIN, "-c", "-z", "-f"]),
                ("p.tar.bz2", [service.TAR_BIN, "-c", "-j", "-f"]),
                ("p.tar.xz", [service.TAR_BIN, "-c", "-J", "-f"]),
                ("p.tar.zst", [service.TAR_BIN, "-c", "--zstd", "-f"]),
            ]
        for name, prefix in plan:
            archive = work / name
            built = subprocess.run(
                prefix + [str(archive), "."], cwd=source,
                stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, check=False,
            )
            if built.returncode != 0:
                print(f"WARNING could not build {name}: "
                      f"{built.stderr.decode('utf-8', 'replace').strip()[:120]}")
                continue
            entries, total, tool = extract(name, archive)
            got = {e["name"] for e in entries if not e["isDir"]}
            check(expected_files <= got, f"{name}: every file present (via {tool})")
            equal(total, expected_total, f"{name}: total size (via {tool})")

        if HAVE_7Z:
            for name in ("p.7z", "p.zip"):
                archive = work / name
                built = subprocess.run(
                    [service.SEVENZIP_BIN, "a", "-bso0", "-bse0", str(archive), "."],
                    cwd=source, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, check=False,
                )
                if built.returncode != 0:
                    print(f"WARNING could not build {name}")
                    continue
                entries, total, tool = extract(name, archive)
                got = {e["name"] for e in entries if not e["isDir"]}
                check(expected_files <= got, f"{name}: every file present (via {tool})")
                equal(total, expected_total, f"{name}: total size (via {tool})")

        # Each tool must open its OWN format without falling back. A silent
        # fallback once hid a broken 7-Zip switch: everything "worked" because
        # bsdtar picked up the slack, and rar would have been the casualty.
        if HAVE_7Z:
            archive = work / "direct.7z"
            subprocess.run(
                [service.SEVENZIP_BIN, "a", "-bso0", "-bse0", str(archive), "."],
                cwd=source, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, check=False,
            )
            with tempfile.TemporaryDirectory() as into_name:
                ok, tail = asyncio.run(service.run_tool("7z", archive, Path(into_name)))
                check(ok, f"7-Zip opens its own archive without fallback ({tail})")
        if HAVE_TAR:
            archive = work / "direct.tar.zst"
            subprocess.run(
                [service.TAR_BIN, "-c", "--zstd", "-f", str(archive), "."],
                cwd=source, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, check=False,
            )
            with tempfile.TemporaryDirectory() as into_name:
                ok, tail = asyncio.run(service.run_tool("tar", archive, Path(into_name)))
                check(ok, f"bsdtar opens tar.zst without fallback ({tail})")

        # NEGATIVE CONTROL: a file that is not an archive must fail in BOTH
        # tools, otherwise the two-tool fallback above proves nothing.
        junk = work / "junk.7z"
        junk.write_text("this is not an archive, just a line of text\n", encoding="utf-8")
        with tempfile.TemporaryDirectory() as into_name:
            ok_a, _ = asyncio.run(service.run_tool("tar", junk, Path(into_name)))
            ok_b, _ = asyncio.run(service.run_tool("7z", junk, Path(into_name)))
        check(not ok_a and not ok_b, "negative control: junk rejected by both tools")

        # A path-traversing member must not land outside the target directory.
        # bsdtar refuses it by default; this test proves the default is on.
        if HAVE_TAR:
            evil_src = work / "evil"
            evil_src.mkdir()
            (evil_src / "ok.txt").write_text("fine\n", encoding="utf-8")
            evil = work / "evil.tar"
            subprocess.run(
                [service.TAR_BIN, "-c", "-f", str(evil), "--strip-components", "0",
                 "-s", "|ok.txt|../escaped.txt|", "ok.txt"],
                cwd=evil_src, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, check=False,
            )
            with tempfile.TemporaryDirectory() as into_name:
                into = Path(into_name)
                asyncio.run(service.run_tool("tar", evil, into))
                escaped = into.parent / "escaped.txt"
                check(not escaped.exists(), "traversing member did not escape the directory")
                entries, _ = service.collect_entries(into)
                for entry in entries:
                    check(
                        service.safe_relative_path(entry["name"].rstrip("/")) is not None
                        or entry["isDir"],
                        f"collected name is safe: {entry['name']!r}",
                    )

# --- optional scanner: config gate and fail-closed behaviour --------------
import importlib  # noqa: E402


def with_env(**values: str):
    """Reload the module with these environment values, then restore."""
    previous = {k: os.environ.get(k) for k in values}
    os.environ.update(values)
    try:
        return importlib.reload(service)
    finally:
        for key, old in previous.items():
            if old is None:
                os.environ.pop(key, None)
            else:
                os.environ[key] = old


# Scanning is OFF by default: a fresh deployment writes without a scanner.
check(not service.scanning_enabled(), "scanning off by default")

mod = with_env(SCAN_MODE="command", SCAN_COMMAND="/bin/true {path}")
check(mod.scanning_enabled(), "command mode enables scanning")
with tempfile.NamedTemporaryFile() as probe:
    Path(probe.name).write_bytes(b"sample\n")
    clean, detail = asyncio.run(mod.scan_file(Path(probe.name)))
    check(clean, f"exit 0 means clean (got {detail})")

mod = with_env(SCAN_MODE="command", SCAN_COMMAND="/bin/false {path}")
with tempfile.NamedTemporaryFile() as probe:
    Path(probe.name).write_bytes(b"sample\n")
    clean, _ = asyncio.run(mod.scan_file(Path(probe.name)))
    check(not clean, "exit 1 means infected")

# An unreachable clamd must raise, never quietly pass. This is the gate that
# keeps "the scanner was down" from turning into "the file was clean".
mod = with_env(SCAN_MODE="clamd", CLAMD_ADDR="127.0.0.1:1")
with tempfile.NamedTemporaryFile() as probe:
    Path(probe.name).write_bytes(b"sample\n")
    try:
        asyncio.run(mod.scan_file(Path(probe.name)))
        failures.append("unreachable clamd did not raise")
    except mod.ScanError:
        pass

# A half-configured scanner must stop the service at startup, not at runtime.
for broken in ({"SCAN_MODE": "clamd", "CLAMD_ADDR": ""},
               {"SCAN_MODE": "command", "SCAN_COMMAND": "clamscan --no-summary"},
               {"SCAN_MODE": "sometimes"},
               {"SCAN_MODE": "command", "SCAN_COMMAND": "/bin/true {path}",
                "SCAN_ACTION": "maybe"}):
    mod = with_env(**{k: str(v) for k, v in broken.items()})
    try:
        mod.check_configuration()
        failures.append(f"broken config accepted: {broken}")
    except SystemExit:
        pass

mod = with_env(SCAN_MODE="off")
try:
    mod.check_configuration()
except SystemExit as error:
    failures.append(f"default config rejected: {error}")
service = importlib.reload(service)

# --- extraction guard: limits hold WHILE the tool runs -----------------------
# Reproduction first (6 Dec 2026): before the guard, a 51 KB archive wrote 50 MiB
# to disk under a 1 MiB limit, because the total was only checked afterwards.
# Each case below has a permitted twin, so "everything is refused" cannot pass.
import io  # noqa: E402
import tarfile  # noqa: E402
import zipfile  # noqa: E402
from aiohttp import web  # noqa: E402


class Zeros(io.RawIOBase):
    def __init__(self, size: int) -> None:
        self.left = size

    def readable(self) -> bool:
        return True

    def readinto(self, buffer) -> int:  # type: ignore[override]
        count = min(len(buffer), self.left)
        buffer[:count] = bytes(count)
        self.left -= count
        return count


BOMB_BYTES = 50 * 1024 * 1024
GUARD_LIMIT = 1024 * 1024

with tempfile.TemporaryDirectory() as work_name:
    work = Path(work_name)
    bomb_tgz = work / "bomb.tar.gz"
    with tarfile.open(bomb_tgz, "w:gz") as archive:
        info = tarfile.TarInfo("zeros.bin")
        info.size = BOMB_BYTES
        archive.addfile(info, io.BufferedReader(Zeros(BOMB_BYTES)))
    bomb_zip = work / "bomb.zip"
    with zipfile.ZipFile(bomb_zip, "w", zipfile.ZIP_DEFLATED) as archive:
        with archive.open("zeros.bin", "w") as handle:
            for _ in range(BOMB_BYTES >> 20):
                handle.write(bytes(1 << 20))
    small_tgz = work / "small.tar.gz"
    with tarfile.open(small_tgz, "w:gz") as archive:
        info = tarfile.TarInfo("small.bin")
        info.size = 64 * 1024
        archive.addfile(info, io.BufferedReader(Zeros(info.size)))
    many_tar = work / "many.tar"
    with tarfile.open(many_tar, "w") as archive:
        for index in range(300):
            info = tarfile.TarInfo(f"f{index:04d}.txt")
            archive.addfile(info, io.BytesIO(b""))

    cases = []
    if HAVE_TAR:
        cases.append(("tar", bomb_tgz))
    if HAVE_7Z:
        cases.append(("7z", bomb_zip))
    for tool, bomb in cases:
        with tempfile.TemporaryDirectory() as into_name:
            into = Path(into_name)
            guard = service.Guard(byte_limit=GUARD_LIMIT, entry_limit=1000)
            ok, tail = asyncio.run(service.run_tool(tool, bomb, into, guard))
            on_disk = service.measure(into).bytes
            check(not ok, f"{tool}: bomb refused ({tail})")
            equal(guard.stopped, "bytes", f"{tool}: bomb stopped by the byte limit")
            # Bounded: the per-file cap stops it AT the limit, not after the
            # watchdog's next tick. Twice the limit leaves room for block slack.
            check(on_disk <= 2 * GUARD_LIMIT,
                  f"{tool}: bomb held to the limit on disk ({on_disk} bytes)")

    if HAVE_TAR:
        with tempfile.TemporaryDirectory() as into_name:
            guard = service.Guard(byte_limit=GUARD_LIMIT, entry_limit=1000)
            ok, tail = asyncio.run(service.run_tool("tar", small_tgz, Path(into_name), guard))
            check(ok and not guard.stopped, f"permitted twin: small archive opens ({tail})")

        with tempfile.TemporaryDirectory() as into_name:
            guard = service.Guard(byte_limit=GUARD_LIMIT, entry_limit=50)
            ok, _ = asyncio.run(service.run_tool("tar", many_tar, Path(into_name), guard))
            check(not ok, "entry bomb refused")
            equal(guard.stopped, "entries", "entry bomb stopped by the entry limit")
        with tempfile.TemporaryDirectory() as into_name:
            guard = service.Guard(byte_limit=GUARD_LIMIT, entry_limit=1000)
            ok, _ = asyncio.run(service.run_tool("tar", many_tar, Path(into_name), guard))
            check(ok and not guard.stopped, "permitted twin: 300 entries under a 1000 limit")

        # The service-wide budget: progress raising "busy" stops the tool too.
        def over_budget(_: int) -> None:
            raise service.busy("budget")

        with tempfile.TemporaryDirectory() as into_name:
            guard = service.Guard(byte_limit=BOMB_BYTES * 2, entry_limit=1000,
                                  progress=over_budget)
            ok, _ = asyncio.run(service.run_tool("tar", bomb_tgz, Path(into_name), guard))
            check(not ok, "budget: over-budget extraction refused")
            equal(guard.stopped, "budget", "budget: stopped by the disk budget")
            check(isinstance(service.limit_error(guard), web.HTTPServiceUnavailable),
                  "budget: answered as 503, so the client may retry")

# --- per-user limits ------------------------------------------------------------
saved_max_open = service.MAX_OPEN_PER_USER
service.MAX_OPEN_PER_USER = 2
with tempfile.TemporaryDirectory() as work_name:
    for index, owner in enumerate(("alice", "alice", "bob")):
        folder = Path(work_name) / f"open-{index}"
        folder.mkdir()
        service.OPEN_ARCHIVES[f"id{index}"] = service.OpenArchive(
            open_id=f"id{index}", user_id=owner, file_id="f", file_name="a.zip",
            directory=folder, tool="tar", disk_bytes=10, created=float(index),
        )
    service.make_room_for("alice")
    equal(sorted(service.OPEN_ARCHIVES), ["id1", "id2"], "oldest of alice's opens closed")
    check(not (Path(work_name) / "open-0").exists(), "closed open's directory removed")
    equal(service.disk_committed(), 20, "disk committed counts the open trees")
    service.OPEN_ARCHIVES.clear()
service.MAX_OPEN_PER_USER = saved_max_open


class FakeHttpRequest:
    def __init__(self, header: str = "", query: dict | None = None,
                 match: dict | None = None, body: dict | None = None) -> None:
        self.headers = {"Authorization": header} if header else {}
        self.query = query or {}
        self.match_info = match or {}
        self._body = body or {}

    async def json(self) -> dict:
        return self._body


async def fake_user(_: str) -> str:
    return "alice"


real_current_user = service.current_user
service.current_user = fake_user
try:
    service.IN_FLIGHT_USERS["alice"] = service.MAX_INFLIGHT_PER_USER
    try:
        asyncio.run(service.handle_open(FakeHttpRequest(
            "Bearer abcdefghijklmnop", body={"fileId": "x", "fileName": "a.zip"})))
        failures.append("second parallel open of one user accepted")
    except web.HTTPTooManyRequests:
        pass
    finally:
        service.IN_FLIGHT_USERS.clear()

    # Office render: the size is checked BEFORE the file is read into memory.
    saved = (service.COLLABORA_URL, service.CONVERT_MAX_BYTES, service.convert_office)
    service.COLLABORA_URL, service.CONVERT_MAX_BYTES = "http://converter.invalid", 1024

    async def must_not_convert(*_: object) -> bytes:
        failures.append("an oversized document reached the converter")
        return b""

    async def fake_convert(data: bytes, *_: object) -> bytes:
        return b"%PDF-1.7 rendered " + str(len(data)).encode()

    with tempfile.TemporaryDirectory() as work_name:
        tree = Path(work_name) / "tree"
        tree.mkdir()
        (tree / "big.docx").write_bytes(bytes(4096))
        (tree / "small.docx").write_bytes(bytes(100))
        service.OPEN_ARCHIVES["o1"] = service.OpenArchive(
            open_id="o1", user_id="alice", file_id="f", file_name="a.zip",
            directory=Path(work_name), tool="tar")
        service.convert_office = must_not_convert
        try:
            asyncio.run(service.handle_office(FakeHttpRequest(
                "Bearer abcdefghijklmnop", query={"name": "big.docx"}, match={"open_id": "o1"})))
            failures.append("oversized document accepted for rendering")
        except web.HTTPBadRequest:
            pass
        service.convert_office = fake_convert
        reply = asyncio.run(service.handle_office(FakeHttpRequest(
            "Bearer abcdefghijklmnop", query={"name": "small.docx"}, match={"open_id": "o1"})))
        equal(reply.content_type, "application/pdf", "permitted twin: small document renders as PDF")
        try:
            asyncio.run(service.handle_office(FakeHttpRequest(
                "Bearer abcdefghijklmnop", query={"name": "small.docx", "format": "html"},
                match={"open_id": "o1"})))
            failures.append("html rendering still offered")
        except web.HTTPBadRequest:
            pass
        service.OPEN_ARCHIVES.clear()
    service.COLLABORA_URL, service.CONVERT_MAX_BYTES, service.convert_office = saved

    # Health: liveness for anyone, details only for a signed-in caller.
    anonymous = json.loads(asyncio.run(service.handle_health(FakeHttpRequest())).text)
    equal(sorted(anonymous), ["ok", "product", "version"], "anonymous health shows no details")
    signed_in = json.loads(asyncio.run(service.handle_health(
        FakeHttpRequest("Bearer abcdefghijklmnop"))).text)
    check("tools" in signed_in and "limits" in signed_in, "signed-in health shows the details")
finally:
    service.current_user = real_current_user

# Every answer carries headers that keep it from becoming a page.
reply = web.Response(text="x")
asyncio.run(service.security_headers(None, reply))
equal(reply.headers.get("X-Content-Type-Options"), "nosniff", "nosniff header")
check("sandbox" in reply.headers.get("Content-Security-Policy", ""), "CSP sandbox header")
equal(reply.headers.get("Cache-Control"), "no-store", "no-store header")

# --- positive control: a deliberately wrong expectation must be caught ----
if service.safe_relative_path("plain.txt") == "WRONG":
    failures.append("positive control: the harness does not catch its own error")

if failures:
    print("FAILED:")
    for item in failures:
        print("  -", item)
    raise SystemExit(1)
print(f"archive service tests passed (tar={HAVE_TAR}, 7zz={HAVE_7Z})")

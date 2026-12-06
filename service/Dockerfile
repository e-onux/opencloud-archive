# OpenCloud Archive Service: server-side extraction for the archive extension.
#
# The decompressors are the ones a distribution already carries and patches:
#   libarchive-tools -> bsdtar: tar.{gz,bz2,xz,zst,lz,lzma}, zip, 7z, iso
#   7zip             -> 7z    : 7z, rar/rar5, zip, cab, iso (official 7-Zip CLI)
# Both run as a subprocess, never linked into the service, so a crash in a
# codec kills one child process and not the service.
#
# WHY DEBIAN TESTING (forky) AND NOT STABLE (trixie). This service feeds
# untrusted archives to those decoders, so their patch level IS the attack
# surface. Measured 6 Dec 2026 against the Debian security tracker: trixie
# ships 7-Zip 25.01 and libarchive 3.7.4 with open memory-safety CVEs (heap
# overflows in the 7-Zip LZX/CAB and XZ decoders, a double free in libarchive's
# RAR5 reader) that are marked "no DSA" there, while forky carries 7-Zip 26.06
# and libarchive 3.8.11 with all of them fixed. Re-check this choice whenever
# you rebuild: `GET /health` (signed in) reports the tool versions it runs.
ARG BASE_IMAGE=debian:forky-slim
FROM ${BASE_IMAGE}

RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        python3 \
        python3-venv \
        libarchive-tools \
        7zip \
        xz-utils \
        bzip2 \
        zstd \
        ca-certificates \
    && apt-get upgrade -y \
    && rm -rf /var/lib/apt/lists/*

# The HTTP layer, pinned. aiohttp below 3.14.4 has published advisories (OSV,
# checked 6 Dec 2026); bump this pin, never loosen it to a range.
RUN python3 -m venv /opt/venv \
    && /opt/venv/bin/pip install --no-cache-dir "aiohttp==3.14.5"
ENV PATH=/opt/venv/bin:$PATH

WORKDIR /app
COPY service.py /app/service.py
COPY test_service.py /app/test_service.py

# Unprivileged: the service only needs its own temp dir, which is an emptyDir.
USER 1000:1000
ENV PYTHONUNBUFFERED=1 \
    WORK_DIR=/tmp/archive-service
EXPOSE 8080
CMD ["python3", "/app/service.py"]

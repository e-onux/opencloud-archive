# OpenCloud Archive Service: server-side extraction for the archive extension.
#
# Two stages. The service is Go, like OpenCloud's own server, and compiles to
# one static binary from the standard library alone (no third-party modules,
# see go.mod). The runtime image then carries only that binary and the
# decompressors a distribution already carries and patches:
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

# The Go toolchain decides which standard library is compiled in, so its
# patch release matters as much as the decoders': bump it with each Go
# security release and re-run govulncheck (README, "Security review").
ARG GO_IMAGE=golang:1.27.4-trixie
ARG BASE_IMAGE=debian:forky-slim

FROM ${GO_IMAGE} AS build
WORKDIR /src
COPY go.mod ./
COPY *.go ./
ENV CGO_ENABLED=0
RUN test -z "$(gofmt -l .)" || { gofmt -l .; echo "gofmt: files above are not formatted"; exit 1; }
RUN go vet ./... \
    && go build -trimpath -ldflags="-s -w" -o /out/archive-service . \
    && go test -c -trimpath -o /out/archive-service.test .

FROM ${BASE_IMAGE}
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        libarchive-tools \
        7zip \
        xz-utils \
        bzip2 \
        zstd \
        ca-certificates \
    && apt-get upgrade -y \
    && rm -rf /var/lib/apt/lists/*

COPY --from=build /out/archive-service /usr/local/bin/archive-service
# The test binary ships too, so the suite runs against the real decoders of
# the image that is deployed: `archive-service.test -test.v`.
COPY --from=build /out/archive-service.test /usr/local/bin/archive-service.test

# Unprivileged: the service only needs its own temp dir, which is an emptyDir.
USER 1000:1000
ENV WORK_DIR=/tmp/archive-service
EXPOSE 8080
CMD ["/usr/local/bin/archive-service"]

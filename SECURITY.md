# Security policy

## Supported versions

Only the latest release of each half gets security fixes: the web extension
and the companion service are versioned separately (see the changelog).

## Reporting a vulnerability

Please report privately through GitHub's **Report a vulnerability** button
on this repository's Security tab. Do not open a public issue for it.

A useful report names the version, the archive format and the smallest input
that shows the problem. A harmless reproduction is enough: please do not send
real malware or data that is not yours.

We aim to answer within five working days and to agree on a disclosure date
with you before anything is published.

## Scope

In scope: the web extension, the archive service and the example deployment
in `deploy/`. The decoders the service runs (7-Zip, libarchive) and OpenCloud
itself belong to their own projects; if you find a problem there, report it
upstream as well, and tell us if this project's defaults make it reachable.

## What has been checked

The README's [Security review](README.md#security-review) lists the checks run
before publication, what they found, and their limits.

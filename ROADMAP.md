# Roadmap

What is not there yet, roughly in order. Issues and pull requests welcome.

## Next

- **Real registries.** `shale push` (including the split `--platform` / `--merge` push) is tested against an
  in-process registry. Confirm it against ghcr.io, Quay, Harbor, Artifactory and ECR.
- **Corporate CA and repos for dnf.** A `system.ca_certs` key for the build's own dnf calls, and a way to replace
  the base image's repos. Today a base image that already has them is the workaround.
- **SBOM and rpm record.** Record the installed rpm versions and attach an SBOM to each image.
- **`only_binary` / `no_binary`.** Control wheels versus sdists per package (for example for FIPS, where a wheel
  that bundles OpenSSL is unwanted).
- **Private Python indexes.** The simple API client (PEP 691 JSON with an HTML fallback) is tested with a fake index;
  confirm it against Artifactory, Nexus and devpi.

## Terminal UI

`shale ui` browses, edits (with a review of the diff before anything is written) and builds. Not there yet: Galaxy
search when adding (it takes an exact name today), editing a range in place, an engines view, and push.

## Known limits

- sdist build requirements are locked as one set per platform, so two sdists that need conflicting build tools fail
  to lock. pip builds with `--no-build-isolation` and does not check a backend's dynamic build requirements.
- On an arm64 Mac, the Rocky Linux 10 amd64 base cannot run under emulation (it needs x86-64-v3), so build amd64 on an
  amd64 machine or in CI.
- Images are pushed with Docker v2 schema 2 media types, which every registry accepts. Opt-in OCI media types may
  follow.
- A push saves every image it publishes under `.shale/` at once, so it needs free disk space for all of them.

## Speed

A full resolve is mostly Galaxy: about 42 requests for a 14-collection project, 20 to 50 seconds. Edits (`shale add`,
`shale remove`) reuse `shale.lock` and take well under a second for packages. Caching Galaxy answers across runs is
the next step.

## Later

- An MCP server, so an AI assistant can edit, check and build a project.
- Apple's `container` as an engine on macOS.

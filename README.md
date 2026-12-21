<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/logo/mark-dark.svg">
    <img src="docs/logo/mark.svg" alt="shale" width="120">
  </picture>
</p>
<h1 align="center">shale</h1>

<p align="center"><strong>Build Ansible execution environments from one file.</strong></p>

<p align="center">
  <a href="https://github.com/ssimpson89/shale/actions/workflows/ci.yml"><img src="https://github.com/ssimpson89/shale/actions/workflows/ci.yml/badge.svg" alt="ci"></a>
  <a href="https://github.com/ssimpson89/shale/releases"><img src="https://img.shields.io/github/v/release/ssimpson89/shale" alt="release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/ssimpson89/shale" alt="license"></a>
</p>

You write `shale.yml`. shale picks exact versions, records them in `shale.lock`, builds the image with Docker, Podman or
buildah, tests it the way a controller runs it, and publishes it to your registry.

## Install

shale is one static binary for Linux and macOS, on amd64 and arm64. Every
[release](https://github.com/ssimpson89/shale/releases) has Homebrew casks, an .rpm, a .deb and tarballs.

**Homebrew** (macOS and Linux):

```sh
brew install ssimpson89/tap/shale        # stable releases (betas until the first stable one)
brew install ssimpson89/tap/shale@beta   # every release
```

**Fedora, RHEL, Rocky Linux, AlmaLinux**: download the `.rpm` for your architecture from the release, then

```sh
sudo dnf install ./shale-*.x86_64.rpm    # or ./shale-*.aarch64.rpm
```

**Debian, Ubuntu**: download the `.deb`, then

```sh
sudo apt install ./shale_*_amd64.deb     # or ./shale_*_arm64.deb
```

**Tarball**, with the checksum checked:

```sh
VERSION=0.0.1-beta
OS=$(uname -s | tr '[:upper:]' '[:lower:]')
ARCH=$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')
curl -fsSLO "https://github.com/ssimpson89/shale/releases/download/v${VERSION}/shale_${VERSION}_${OS}_${ARCH}.tar.gz"
curl -fsSL "https://github.com/ssimpson89/shale/releases/download/v${VERSION}/checksums.txt" | shasum -a 256 -c --ignore-missing
tar -xzf "shale_${VERSION}_${OS}_${ARCH}.tar.gz" shale
sudo install shale /usr/local/bin/shale
shale version
```

**Go** 1.27 or newer:

```sh
go install github.com/ssimpson89/shale/cmd/shale@latest
```

You also need a container engine (Docker with buildx, Podman, or on Linux buildah) and `python3` on the host.

## Quick start

```sh
shale init                      # write a starter shale.yml
# set image: to your registry, e.g. ghcr.io/you/my-ee
shale add community.general     # add a collection; shale picks the version
shale build                     # build and test the image for this machine
shale push                      # publish it
```

A small `shale.yml`:

```yaml
schema: shale/v1
image: ghcr.io/you/my-ee
version: 0.1.0
platforms: [linux/amd64]  # use linux/arm64 on an arm64 runner

base:
  image: rockylinux/rockylinux:10
ansible_core: ">=2.20,<2.21"

collections:
  community.general: ">=13,<14"
  ansible.posix: ">=2,<3"
python:
  packages:
    boto3: ">=1.35"
system:
  runtime: [rsync]
```

[`examples/ascender`](examples/ascender/shale.yml) is a complete project with two variants.

## Why shale

- **One file, one lock.** `shale.yml` says what you want; `shale.lock` records every collection tarball, Python wheel and
  base image digest by hash. Commit both, and the same lock builds the same image on any machine.
- **Edits that keep your file.** `shale add` and `shale remove` change `shale.yml` in place, keeping comments and layout,
  and write nothing unless the new versions resolve.
- **Checked before it builds.** `shale check` validates `shale.yml` and the lock in milliseconds, with no network, and
  points at the line: `shale.yml:12: collections.community.general: ...`.
- **Tested like a controller runs it.** Every build runs ansible and ansible-runner through the image's
  entrypoint, as a random uid in group 0 with an empty `/runner`, checks every collection is installed, then runs
  your own `test:` commands.
- **Offline builds.** Python packages are downloaded and verified on the host, where your proxy, CA and credentials
  are; the build installs them with no network. Galaxy hubs, private Python indexes and registry mirrors are
  supported.
- **Variants.** One file builds several images (say, a current and a legacy ansible-core) with shared requirements.
  Each variant can override or [exclude individual dependencies](docs/usage.md#variant-exclusions). They are tagged `<image>:<version>` and `<image>:<version>-<variant>`.
- **Safe publishing.** `shale push` refuses to push without a version, refuses to move a version tag to a different
  image, and tags nothing unless every platform made it. CI with one runner per architecture is built in.
- **Coming from ansible-builder?** `shale init --from ansible-builder` converts your `execution-environment.yml`
  files.

## Commands

| Command | What it does |
|---|---|
| `shale init` | Write a starter `shale.yml` (`--from ansible-builder` to convert) |
| `shale add <name>` | Add a collection, or a package with `--python` / `--system` |
| `shale remove <name>` | Remove an entry |
| `shale update [name]` | Move versions to the newest `shale.yml` allows |
| `shale check` | Is `shale.yml` valid and `shale.lock` current? `--fix` re-resolves |
| `shale build [variant]` | Build and test the images |
| `shale push [variant]` | Publish the built images |
| `shale show [name]` | What each variant has, or why something is there |
| `shale mcp` | Serve checks and package information over stdio. Opt into edit previews with `--allow-preview` or builds with `--allow-build`. [MCP setup](docs/usage.md#mcp) |
| `shale ui` | Search Galaxy with `s`, edit ranges with `e`, review with `r` and build with `b` |

Every command takes `--help`.

## CI

```sh
shale build --locked     # CI=true implies --locked: a stale shale.lock fails the job
shale push
```

With a native runner per architecture, each runner runs `shale push --platform linux/<arch>` and one final job runs
`shale push --merge`, which checks that every platform is there before it tags anything. The
[usage guide](docs/usage.md#one-machine-per-architecture) has a complete GitHub Actions workflow.

## Documentation

- [Usage guide](docs/usage.md): every command, image names and labels, pushing, CI, proxies and mirrors.
- [shale.yml reference](docs/shale.yml.reference): every key and its default.

## Building from source

```sh
make build        # writes ./shale
make test vet
```

Releases are made with [GoReleaser](https://goreleaser.com) when a `v*` tag is pushed; see
[RELEASING.md](RELEASING.md). Contributions are welcome: see [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[MIT](LICENSE)

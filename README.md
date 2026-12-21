<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/logo/mark-dark.svg">
    <img src="docs/logo/mark.svg" alt="shale" width="120">
  </picture>
</p>
<h1 align="center">shale</h1>

<p align="center"><strong>Package everything your Ansible playbooks need in one container image.</strong></p>

<p align="center">
  <a href="https://github.com/ssimpson89/shale/actions/workflows/ci.yml"><img src="https://github.com/ssimpson89/shale/actions/workflows/ci.yml/badge.svg" alt="ci"></a>
  <a href="https://github.com/ssimpson89/shale/releases"><img src="https://img.shields.io/github/v/release/ssimpson89/shale" alt="release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/ssimpson89/shale" alt="license"></a>
</p>

An Ansible execution environment is a container image with Ansible and the tools
your playbooks use. Shale builds and tests that image for you.

List your collections, Python packages and system tools in `shale.yml`, or use
`shale init --quickstart` to get a working example. Run `shale build` to try it
locally. When you're ready to share it, `shale push` publishes the image to
your registry.

[Install Shale](#install) · [Build your first image](#quick-start) · [Use MCP](#use-shale-with-mcp) · [Browse the YAML reference](docs/shale.yml.reference)

## Install

Shale runs on Linux and macOS, on both amd64 and arm64. To build images,
you'll also need `python3` and a container engine. Choose Docker with Buildx,
Podman, or Buildah on Linux.

### Homebrew

```sh
brew install ssimpson89/tap/shale
```

For the latest beta, use `brew install ssimpson89/tap/shale@beta`.

<details>
<summary>Install from a Linux package, tarball or Go</summary>

Download the package for your architecture from the
[releases page](https://github.com/ssimpson89/shale/releases).

**Fedora, RHEL, Rocky Linux and AlmaLinux**

```sh
sudo dnf install ./shale-*.x86_64.rpm    # or ./shale-*.aarch64.rpm
```

**Debian and Ubuntu**

```sh
sudo apt install ./shale_*_amd64.deb     # or ./shale_*_arm64.deb
```

**Tarball**

Set `VERSION` to your release number without the leading `v`. These commands
download the archive, verify its checksum and install the binary.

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

**Go 1.27 or newer**

```sh
go install github.com/ssimpson89/shale/cmd/shale@latest
```

</details>

## Quick start

Open an empty directory and run these two commands.

```sh
shale init --quickstart
shale build
```

The first command writes `shale.yml` for your machine. The second resolves
dependencies, writes `shale.lock` and builds a Rocky Linux 10 image with
ansible-core 2.21. Shale then checks that Ansible Runner starts and runs an
Ansible ping against localhost inside the container. You don't need a registry account to try it.

The starter includes `ansible.posix` with `rsync` for synchronizing files and
`community.general` with `jmespath` for querying JSON. Prefer to choose your
own collections? Start with `shale init`. If you already have an
`execution-environment.yml`, use `shale init --from ansible-builder`.

### Make it yours

Run `shale ui` to browse collections and review changes in your terminal.
You can also edit `shale.yml` directly or use the CLI.

```sh
shale add ansible.utils
shale add --python requests
shale add --system sudo
shale build
```

Here's the quickstart configuration for an amd64 machine with an example
registry path. Use your own `image` name when you build for a registry.

```yaml
schema: shale/v1
image: ghcr.io/you/my-ee
version: 0.1.0
platforms: [linux/amd64]  # use linux/arm64 on an arm64 runner

base:
  image: rockylinux/rockylinux:10
  update: true
ansible_core: ">=2.21,<2.22"
collections:
  ansible.posix: ">=2,<3"
  community.general: ">=13,<14"
python:
  packages:
    jmespath: ">=1,<2"
system:
  runtime: [rsync]
```

Set `base.update` to apply system updates and list extra RPMs under
`system.runtime`. Shale handles the package manager commands.
[Learn how system updates work](docs/usage.md#system-packages-and-updates).

### Share your environment

Commit `shale.yml` and `shale.lock` together. The lock records exact collection
and Python package versions and image digests so your team and CI can reuse
them. RPM versions depend on the repositories available at build time.

Run `shale check` to validate both files offline. To publish, sign in to your
registry and set `image` and `version` in `shale.yml`. Build again after changing
either value so the local image has the tag that `shale push` expects.

```sh
shale build
shale push
```

## Use Shale with MCP

You can ask Claude Code or Codex to check your project and explain its
dependencies through the Model Context Protocol (MCP). Start in the directory
containing `shale.yml` with `shale` on your `PATH`. Your client starts and stops
the server for you.

### Just for this session

Pick one command. Neither saves a server to your account or project settings.

**Claude Code**

```sh
claude --mcp-config '{"mcpServers":{"shale":{"command":"shale","args":["mcp"]}}}'
```

**Codex CLI**

```sh
codex -c 'mcp_servers.shale={command="shale",args=["mcp"]}'
```

Type `/mcp` to check the connection. Try asking “Use Shale to check my lockfile
and list the collections in this project.”

By default, `shale_check` and `shale_show` only read your project. To preview
changes, use `["mcp","--allow-preview"]` for the arguments above. Previews use
the network and leave your files unchanged. Builds require a separate
`--allow-build` flag and can run project commands. Enable it only for projects
you trust. See [MCP tools and examples](docs/usage.md#mcp).

### Save the connection for later

For a private Claude Code connection limited to the current project, run
this once from the directory containing `shale.yml`.

```sh
claude mcp add --scope local --transport stdio shale -- shale mcp --dir "$PWD"
```

To load Shale across projects instead, choose the command for your client.
Start the client in the directory containing the `shale.yml` you want to use.

```sh
# Claude Code
claude mcp add --scope user --transport stdio shale -- shale mcp

# Codex CLI
codex mcp add shale -- shale mcp
```

Remove a saved connection with `claude mcp remove --scope local shale`
(use `--scope user` for the user-wide connection) or `codex mcp remove shale`.

## More ways to use Shale

- **Support multiple Ansible versions.** Share dependencies across [variants](docs/usage.md#variant-exclusions) and override them for older projects. The [Ascender example](examples/ascender/shale.yml) builds two images from one file.
- **Test your tools.** Shale checks Ansible, Runner, SSH, Git and your collections. Add `test.commands` for checks specific to your playbooks.
- **Use private repositories.** Configure [proxies and mirrors](docs/usage.md#behind-a-proxy-or-a-mirror), Galaxy servers and Python indexes. Shale verifies Python packages on the host and installs them offline inside the build.

## Commands

| Command | What it does |
|---|---|
| `shale init` | Create a minimal project. Add `--quickstart` for common collections. |
| `shale add <name>` | Add a collection, a Python package (`--python`) or an RPM (`--system`). |
| `shale remove <name>` | Remove a dependency. |
| `shale update [name]` | Update one dependency or all of them within the ranges in `shale.yml`. |
| `shale check` | Validate the project offline. Use `--fix` to refresh a missing or stale lock. |
| `shale build [variant]` | Build and test images locally. |
| `shale push [variant]` | Publish built images to your registry. |
| `shale show [name]` | List dependencies or see why a package is included. |
| `shale ui` | Search Galaxy with `s`, edit ranges with `e`, review with `r` and build with `b`. |
| `shale mcp` | Start the MCP server over stdio. Optional flags include `--allow-preview` and `--allow-build`. |

Add `--help` to any command for details.

## CI

Use the committed lock to check that CI builds what you reviewed. With
`CI=true`, Shale automatically enables `--locked` and stops if the lock is
missing or out of date.

```sh
shale build --locked
shale push                 # only in a job that should publish the image
```

Building for both amd64 and arm64? Each runner can push its own image by
digest. A final job verifies that all platforms are present before tagging
the release. See the [GitHub Actions example](docs/usage.md#one-machine-per-architecture).

## Documentation

- [Usage guide](docs/usage.md) covers commands, registries, CI and proxies.
- [YAML reference](docs/shale.yml.reference) lists every key and its default.

## Building from source

```sh
make build        # writes ./shale
make test vet
```

See [CONTRIBUTING.md](CONTRIBUTING.md) to get involved and
[RELEASING.md](RELEASING.md) for the release process.

## License

[MIT](LICENSE)

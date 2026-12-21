# shale usage

    shale init --quickstart             # write shale.yml with common collections
    shale build                         # build and test the image for this machine
    # To publish, set image and version in shale.yml, then rebuild with that tag.
    shale build
    shale push                          # publish every configured platform

shale builds Ansible execution environment images from one file, shale.yml. You
list a base image, an ansible-core range, collections and packages; shale picks
exact versions, records them in shale.lock, writes a Containerfile and builds it
with Docker, Podman or buildah. EL8, EL9 and EL10 bases on linux/amd64 and
linux/arm64. examples/ascender is a complete project with two variants.

## Build shale

    make build        # writes ./shale
    make test vet

## Commands

Run them in the project directory, or pass `--dir`.

    shale init                      write a minimal shale.yml
    shale init --quickstart         include common collections and system updates
    shale add community.general     add a collection (--python or --system for packages)
    shale remove boto3              remove an entry
    shale update [name...]          move versions to the newest shale.yml allows
    shale check                     is shale.yml valid and shale.lock up to date? (no network)
    shale check --fix               resolve versions again and rewrite shale.lock
    shale build [variant...]        build the images and test them
    shale push [variant...]         publish the built images to image:
    shale show [name]               what each variant has, or what asked for one thing
    shale ui                        browse, edit and build in a full-screen terminal UI
    shale mcp                       serve project tools over stdio
    shale version

shale.lock records the exact versions shale picked. Commit it next to shale.yml.
`shale check` only reads files; when shale.lock is missing or stale it says to
run `shale check --fix`, which resolves again (network, no engine). add,
remove, update and build also keep shale.lock current. When shale.lock changes
and shale.yml has a `version:`, shale warns you to bump it.

`shale init` writes a minimal Rocky Linux 10 project with ansible-core 2.20,
this machine's platform and no collections. `shale init --quickstart` selects
ansible-core 2.21 for Rocky's Python 3.12, enables system updates and includes
`ansible.posix`, `community.general`, `rsync` and `jmespath`. Both commands
write only `shale.yml` and work offline. Use `--force` to replace an existing file.

`shale init --from ansible-builder [dir]` converts
`execution-environment*.yml` files into a shale.yml, one variant per file:
the file with the newest ansible-core becomes `default`, and what every
file has in common goes in the top level. What it cannot convert is listed,
one warning per kind, on screen and at the end of the file.

`shale add name[@range]... [--variant v]` and `shale remove name... [--variant v]`
edit shale.yml in place, keeping comments and layout, resolve shale.lock for the
result, and write both files only when that works. Without `--variant`, add writes
to the shared section and remove deletes every declaration and exclusion of
that entry. See [variant exclusions](#variant-exclusions) for scoped removal. `add` takes
`namespace.name` as a collection; Python and system packages need
`--python` or `--system`. rpm names are checked at build time, not by
`add`. `remove` works out what a name is from shale.yml.

`shale update` moves everything; `shale update <name>` moves one collection,
Python package or ansible-core; `shale update base` refreshes only the base
image digests. Afterwards it lists newer releases that shale.yml's own ranges
keep out, such as `community.general 11.4.10 available; shale.yml pins
11.4.9`.

`shale build` with no argument builds every variant for this machine's
platform, when `platforms:` lists it, and then prints the command for each
platform it skipped, such as `shale build --platform linux/amd64`: build those
in CI on that architecture. A runner with no matching platform exits 1
before resolving dependencies. Name variants to build only those. `--platform`
builds that platform instead; one that is not this machine's is emulated,
which is slower, and shale says so before that build. shale prints the engine it
picked, refreshes a stale shale.lock first (with `--locked`, or when
`CI=true`, that is an error instead), builds, and tests each image:
ansible and ansible-runner start, every collection is installed, and the
commands under `test:` pass, and it runs as a controller runs it: through
the image's entrypoint, and as uid 1000690000 in group 0 with an empty
`/runner` mounted. `--no-test` skips the tests. The first failed
build stops `shale build`; every error names the variant and platform, and
with several variants shale ends with what was built, what failed, what did
not run and the command to retry. It exits 0 when everything it tried
worked. The Containerfile stays in `.shale/build/<variant>/<arch>/`; `.shale/`
has a `.gitignore` of `*`.

`shale ui` opens a full-screen terminal UI, one table at a time. `:` switches
view (collections, python, system, variants, problems, builds). Tab and
Shift+Tab cycle through those views. `/` filters,
`?` lists every key and `q` quits. The package tables have a column per
variant, and the note column shows pending changes and newer releases that
shale.yml keeps out. Faint rows are dependencies that shale.yml does not name.
`enter` shows what asked for an entry. `a` adds (type `name` or `name@range`;
tab and space pick the variants), `x` removes, `u` updates the selected entry
and `U` everything; pressing `x`, `u` or `U` again takes the change back.
These collect as pending changes and write nothing: `r` shows the shale.yml diff and what moves in
shale.lock, and `enter` there writes both, `esc` goes back and `d` discards.
`b` builds every variant for this machine and tests the images, as `shale
build` does; the builds view shows each step with its state and time and the
selected step's log, `l` opens the full log, `s` stops the build and `esc`
goes back while it runs. The UI does not push. It needs a terminal.

On the collections table, press `s` to search Galaxy. Tab selects a configured
server. Enter sends your keyword only to the displayed server. Use ↑/↓ to
choose a result from the first page (up to 50 hits) and Enter to fill in the
add form. The project’s normal server order and compatibility checks apply
when adding. For servers without keyword search, use `a` with an exact name.

Press `e` on a collection or Python package to edit its declared version
range. Tab cycles between shared and variant declarations. Clear the range
to accept any version. Enter stages just the displayed declaration for review.
Use `u` instead to update the lock within the existing range.

With pending edits, `b` opens review. Write or discard the edits, then
press `b` again to build. Ctrl+R reloads only when no edits are pending.
In CI the UI requires a current lock just like the CLI.

## MCP

For a single session or a saved connection, see the
[Claude Code and Codex instructions](../README.md#use-shale-with-mcp).

Run `shale mcp --dir /absolute/path/to/project` as a stdio server. For
clients that use an `mcpServers` configuration, add an entry like this.

```json
{
  "mcpServers": {
    "shale": {
      "command": "shale",
      "args": ["mcp", "--dir", "/absolute/path/to/project"]
    }
  }
}
```

- `shale_check` validates the project, referenced files and lock offline.
- `shale_show` lists variants and packages. Pass `variant` to narrow the
  result. When `lockCurrent` is false, versions are configured ranges.
- Append `--allow-preview` to expose `shale_preview`. The tool uses the network
  and local cache to resolve edits together. It returns a YAML diff,
  `lockChanged` and a lock summary. It leaves both project files untouched.
  Each preview refreshes package metadata and runs uv with `--no-build`.
  Only named Python requirements are accepted. A package without a compatible
  wheel may resolve to another allowed release or cause the preview to fail.
  Enabling `--allow-build` does not relax these restrictions.
- For trusted projects only, append `--allow-build` to the server arguments
  to enable `shale_build`. This runs project commands, downloads dependencies,
  builds local images and runs tests. It takes optional `variant` and
  `platform` arguments. A missing or stale lock fails the build.

Preview and build permissions are independent. For example, start
`shale mcp --allow-preview` and call `shale_preview` with these arguments
to omit a shared package from legacy and add a Python requirement.

```json
{
  "edits": [
    {"op": "remove", "name": "rsync", "kind": "system", "variant": "legacy"},
    {"op": "add", "name": "requests", "kind": "python", "range": ">=2.32"}
  ]
}
```

Use `add` with a range to change an existing requirement. The other
operation, `update`, takes just a name or `*` for everything.

Each call rereads the configured directory. No tool edits project files
or publishes images. Use `shale check --fix` locally to refresh the lock.

## Image names

    image: ghcr.io/example/ascender-ee
    version: 0.1.0

The variant called `default` is tagged `<image>:<version>`, every other
variant `<image>:<version>-<variant>`: here `ascender-ee:0.1.0` and
`ascender-ee:0.1.0-legacy`. You bump `version:` by hand; `shale build
--version <v>` overrides it, for example with a git tag in CI. Without
`version:` the tag is `dev` (`:dev`, `:dev-legacy`); without `image:` the
name is `localhost/shale/<project directory>`, and shale says so.

An image built for another platform with `--platform` gets `-<arch>`
added to its local tag (`:0.1.0-amd64` on an arm64 Mac), so it does not
replace the native one. `shale push` publishes without the `-<arch>`.

Every image carries the OCI labels `org.opencontainers.image.version`,
`.created` (the variant's `refresh_date` in shale.lock, so the same lock
gives the same labels), `.revision` (the git commit when the project is
in a git repository, with `-dirty` when its files have uncommitted
changes), `.base.name` and `.base.digest`, plus `shale.variant`,
`shale.ansible-core` and `shale.lock.sha256`. The other
`org.opencontainers.image.*` labels a base image carries (`title`,
`vendor`, `licenses` and so on) describe the base, so shale empties them,
unless shale.yml's `labels:` sets them.

## shale push

    shale push [variant...] [--version V] [--force] [--engine E]
    shale push --platform os/arch [variant...]     one machine per architecture,
    shale push --merge dir [variant...]            then one job joins them

`shale push` publishes what `shale build` made; it does not build. For each
variant (all when none is named) it pushes the image of every platform in
`platforms:` by digest, with no per-platform tags, then one manifest list
over them. Only when every variant's images and lists are in the registry
does it write the tags: `<version>` and `latest` for the variant called
`default`, `<version>-<variant>` and `latest-<variant>` for the others.
If anything fails before that, no tag moves. It prints one line per
digest and tag, for CI to record:

    pushed ghcr.io/you/my-ee@sha256:… (linux/amd64)
    pushed ghcr.io/you/my-ee@sha256:… (linux/arm64)
    pushed ghcr.io/you/my-ee@sha256:… (default index: linux/amd64, linux/arm64)
    tagged ghcr.io/you/my-ee:0.1.0, latest -> sha256:…

It pushes nothing, and says why, when:

- there is no version (`version:` or `--version`); `dev` is never pushed;
- `image:` is unset or a `localhost/` name with no port (a registry on
  this machine, `localhost:5000/my-ee`, is fine);
- shale.lock does not match shale.yml (`shale check --fix`, then build again);
- a platform of a variant is not built: it prints the `shale build` commands
  that build them;
- a local image was built from another shale.lock, variant or version
  (its `shale.lock.sha256`, `shale.variant` and version labels): rebuild it.

A version tag names one image. When the registry already has
`<version>` on a different image, `shale push` refuses unless `--force`:
rpms are not locked, so a rebuild is a different image even from the
same shale.lock. Bump `version:` instead. Pushing the same images again is
fine and changes nothing.

shale reads each image out of the engine (`docker save`, `podman save`,
`buildah push` to a docker-archive under `.shale/`, removed afterwards) and
pushes it itself, keeping the image config and layer contents as built
(docker with the containerd image store hands over compressed layers,
which are pushed as they are; an uncompressed archive is gzipped the same
way every time, so the digests do not change between runs). Logins
come from `docker login` or `podman login` (Docker's config.json; without
one, `REGISTRY_AUTH_FILE` or Podman's auth.json); shale never prints or
stores them. Plain http is used only for a registry on localhost or
127.0.0.1.

Plain `shale push` needs every platform in the local engine. On one machine,
build the others emulated, then push:

    shale build && shale build --platform linux/arm64 && shale push

### One machine per architecture

CI with a native runner per architecture pushes in two steps, the way
Docker's multi-platform guide, crane and buildah do it. Each runner builds
its platform and runs `shale push --platform <os/arch>`: it makes the same
checks as plain push, pushes that platform's images by digest only (no tag,
no index), and writes one file per variant to
`.shale/push/<variant>-<os>-<arch>.digest`, holding `<image>@sha256:…`:

    pushed ghcr.io/you/my-ee@sha256:… (linux/arm64)
    wrote .shale/push/default-linux-arm64.digest

Then one job runs `shale push --merge <dir or file>...` (repeatable) with
shale.yml, shale.lock and all the files. It needs no container engine. It reads
each image from the registry and refuses, tagging nothing, unless every
platform of every variant has exactly one image, each of them is that
platform, and its `shale.variant`, version and `shale.lock.sha256` labels match
this shale.yml and shale.lock (a runner that built from an older commit is
caught here). Then it writes the indexes and tags exactly as plain push
does, with the same overwrite rule; running it again changes nothing. The
indexes are the same ones plain push makes from the same images.
`--version` and `--force` work with both steps.

GitHub Actions (`ubuntu-24.04-arm` runners are free for public
repositories):

    jobs:
      build:
        strategy:
          matrix:
            include:
              - {runner: ubuntu-24.04, platform: linux/amd64}
              - {runner: ubuntu-24.04-arm, platform: linux/arm64}
        runs-on: ${{ matrix.runner }}
        permissions: {contents: read, packages: write}
        steps:
          - uses: actions/checkout@v7
          # ... a step that puts shale on PATH
          - uses: docker/login-action@v4
            with:
              registry: ghcr.io
              username: ${{ github.actor }}
              password: ${{ secrets.GITHUB_TOKEN }}
          - run: shale build && shale push --platform ${{ matrix.platform }}
          - uses: actions/upload-artifact@v7
            with:
              name: digests-${{ matrix.runner }}
              path: .shale/push/
              include-hidden-files: true   # .shale is a hidden directory
              if-no-files-found: error
      merge:
        needs: build
        runs-on: ubuntu-24.04
        permissions: {contents: read, packages: write}
        steps:
          - uses: actions/checkout@v7
          # ... a step that puts shale on PATH
          - uses: docker/login-action@v4
            with:
              registry: ghcr.io
              username: ${{ github.actor }}
              password: ${{ secrets.GITHUB_TOKEN }}
          - uses: actions/download-artifact@v8
            with:
              path: digests
              pattern: digests-*
              merge-multiple: true
          - run: shale push --merge digests

GitLab CI: give the build job `parallel: matrix:` over the platforms with
`tags: [saas-linux-small-arm64]` for arm64 and `artifacts: paths: [.shale/push/]`,
then a later-stage job runs `shale push --merge .shale/push` (it gets every artifact).
Run the merge in one job only: a registry cannot refuse two writers racing
on one tag.

## shale.yml

Top-level keys: `schema` (`shale/v1`), `image`, `version`, `platforms`,
`variants`, and the definition keys, which can also go under each variant:
`base`, `ansible_core`, `ansible_runner`, `python`, `collections`, `galaxy`,
`system`, `receptor`, `copy_from`, `files`, `user`, `env`, `labels`,
`options`, `steps` and `test`. A variant is the shared definition with its
own keys merged over it: variants add to or override the top level; lists
append, maps merge, values replace. docs/shale.yml.reference describes every
key with its default; examples/ascender/shale.yml is a real project.

Keep shared dependencies at the top level and put extras under each
variant. Files and image copies match by destination, steps by ID, and
Galaxy servers and runtime packages by name. Keys must be unique within a
list. A variant may replace a shared item. Changing a collection range
with `shale add` keeps the configured Galaxy source.

### System packages and updates

Set `base.update` to run the equivalent of `dnf update -y` before installing
packages. Put the RPMs you want in the final image under `system.runtime`.
For example, these sections update Rocky 10 and install rsync and sudo.

```yaml
base:
  image: rockylinux/rockylinux:10
  update: true
system:
  runtime: [rsync, sudo]
```

You can also run `shale add --system rsync sudo`. Shale selects `dnf` or
`microdnf` from the base image and cleans up package metadata. Use
`system.compile` for packages needed only when compiling Python wheels.
Reserve `steps.run` for other commands, such as `git lfs install --system`.

RPM versions are resolved at build time. A cached layer can skip the update.
Run `shale update` to refresh all dependencies, then `shale build`.
A new refresh date in the lock invalidates cached RPM layers.
`shale update base` only refreshes the base image digest.

### Variant exclusions

A variant can omit shared collections, Python packages and system packages.
This example keeps the newer collection out of the legacy environment.

```yaml
schema: shale/v1
base: {image: rockylinux/rockylinux:10}
ansible_core: ">=2.20,<2.21"
collections:
  community.proxmox: "2.0.0"
variants:
  default: {}
  legacy:
    base: {image: rockylinux/rockylinux:9}
    ansible_core: ">=2.16.14,<2.17"
    exclude:
      collections: [community.proxmox]
```

For an inherited entry, `shale remove community.proxmox --variant legacy`
creates the exclusion. `shale add community.proxmox --variant legacy`
restores inheritance if compatible. Removing a local override first reveals
the shared value. Use `exclude.python` for Python packages and
`exclude.system` for RPMs in both runtime and compile lists.

Exclusions apply to direct shared requirements. Built-ins remain, and a
dependency may still pull in the same name. The separate `python.exclude`
and `system.exclude` settings filter requirements declared by collections.

### Interpreter and version defaults

Use the base image's Python by default. To install another interpreter,
`python: {interpreter: {package: python3.11}}` selects the matching path,
headers and resolver version. An explicit path still wins.

Every image gets `git-core` and `openssh-clients`, which Ansible needs to
reach hosts and fetch from git, on top of `system.runtime`.

Without `platforms:` a file builds for `linux/amd64`, whatever machine shale
runs on, so shale.lock does not depend on the host. A variant name is part of
the image tag: lower-case letters, digits and `_ . -`.

Collection ranges are `==`, `!=`, `>=`, `>`, `<=`, `<` and versions,
joined by commas; ansible_core, ansible_runner and Python packages use PEP
440. A version with no operator means exactly that version, as in
ansible-galaxy and pip. In ansible_core, ansible_runner and collections it
must be a full version: `"2.20.12"` is that release, and `"2.20"` is
refused with a hint to write `">=2.20,<2.21"` for any 2.20.x. A range
nothing can satisfy, such as `>=14,<13`, is an error.

Every command validates shale.yml first and stops on a problem, printed as
`shale.yml:<line>: <path>: <message>`.

With no `galaxy.servers`, collections come from galaxy.ansible.com. A
list of servers is the whole list: to keep galaxy.ansible.com as a
fallback, add it last:

```yaml
galaxy:
  servers:
    - {name: hub, url: https://hub.example.com/api/galaxy/}
    - {name: galaxy, url: https://galaxy.ansible.com/api/}
```

A Galaxy server listed under `galaxy.servers` as `NAME` gets its token from
`ANSIBLE_GALAXY_SERVER_<NAME>_TOKEN` (upper case, anything but letters and
digits turned into `_`), the variable ansible-galaxy reads. shale downloads a
collection only from its server's host; a hub that hands out downloads
from a CDN lists that host under the server's `download_hosts`.

## Python packages

Python packages come from one index, `python.index` (default
`https://pypi.org/simple`; a variant may set its own). Any index that
serves the simple API works: PyPI, Artifactory, Nexus, devpi. If it needs a
login, put it in `SHALE_PYPI_TOKEN` as `user:token` (a bare token is sent as
user `__token__`); shale sends it only to that index's host, and never writes
it to a file or a log.

shale.lock records, for each platform, the file every package installs from
and its hash, plus the hash of the sdist. A package with no wheel for a
platform is built from its sdist, and shale.lock also pins what that build
needs (the sdist's `[build-system] requires`), as wheels. `shale build`
downloads every locked file on the host, where the proxy, CA and login
are, checks it against shale.lock, and keeps it in the cache by its SHA-256.
The build installs those files with the locked pip, `--no-index` and
`--require-hashes`, so it needs the network only for dnf and the FROM
images.

## Container engine

shale uses Docker (with buildx), Podman or, on Linux, buildah, and never starts
one. Pick one with `shale build --engine docker|podman|buildah` or `SHALE_ENGINE`;
otherwise shale tries them in that order, each probe giving up after 5 seconds,
and never picks a remote Podman connection by itself. When nothing is usable
the error says what each probe found.

buildah needs no daemon, so it suits a Linux host or CI container with no
Docker or Podman. As a non-root user it needs the user in `/etc/subuid` and
`/etc/subgid` and the `newuidmap`/`newgidmap` helpers.

## Behind a proxy or a mirror

shale honours `HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY`, and on Linux
`SSL_CERT_FILE` and `SSL_CERT_DIR` for a corporate CA. Registry logins come
from Docker's or Podman's auth file (`REGISTRY_AUTH_FILE` too).

`SHALE_REGISTRY_MIRRORS=docker.io=art.corp/dockerhub,quay.io=art.corp/quay`
pulls images through mirrors: digest lookups, base image reads and the
FROM lines all use the mirror, while shale.lock keeps the canonical refs and
digests, so one shale.lock works with or without it.

## uv

Python versions are picked with uv 0.13.15 on the host, downloaded once
into the cache (`shale` under the user cache directory) and checked against a
SHA-256 built into shale. In CI or an air-gapped network, set `SHALE_UV` to a uv
0.13.15 binary you provide. uv needs a host `python3`. shale keeps uv away
from your uv and pip settings, except the connection ones
(`UV_NATIVE_TLS`, `UV_SYSTEM_CERTS`, `UV_HTTP_TIMEOUT`, `UV_HTTP_RETRIES`).
uv is not in the build.

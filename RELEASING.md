# Releasing

Releases are built by GoReleaser in GitHub Actions
(`.github/workflows/release.yml`) when a tag starting with `v` is pushed.

```
git tag -s v0.1.0 -m "v0.1.0"
git push origin v0.1.0
```

Tags are signed (`-s`). A tag with a suffix, such as `v0.0.1-beta` or
`v0.2.0-rc.1`, is published as a pre-release.

The workflow runs the tests, builds Linux and macOS binaries for amd64 and
arm64, an .rpm and a .deb for each Linux build, and publishes them with
checksums and a changelog on the GitHub release. The version is stamped into
the binary, so `shale version` shows it.

Each release also updates the Homebrew casks in
[ssimpson89/homebrew-tap](https://github.com/ssimpson89/homebrew-tap).
`brew install ssimpson89/tap/shale@beta` gets every release.
`brew install ssimpson89/tap/shale` gets stable releases only, except that
until the first stable tag exists it gets the betas too. That needs a
repository secret, `HOMEBREW_TAP_TOKEN`: a fine-grained personal access token
with **Contents: read and write** on `homebrew-tap` only. Without it the
Homebrew step is skipped and the rest of the release goes ahead. The cask
takes the unsigned macOS binary out of quarantine after installing, so
Gatekeeper doesn't block it.

RPMs are signed when the `RPM_SIGNING_KEY` (an armored private key) and
`RPM_SIGNING_PASSPHRASE` secrets exist, and built unsigned otherwise.

To try a release locally without publishing:

```
make snapshot        # goreleaser release --snapshot --clean
```

## Repository images

`docs/logo/mark.svg` and `docs/logo/mark-dark.svg` are the README logo (light
and dark themes). `docs/logo/icon-512.png` is for the repository settings:
upload it under Settings → General → Social preview.

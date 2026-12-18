# Contributing to shale

Thanks for helping. shale aims to stay small: simple code, few commands, few options.
Before adding a flag or a key, check whether an existing one can do the job.

## Build and test

```sh
make build        # writes ./shale
make test vet
go test -race ./...
gofmt -l .        # must print nothing
```

You need Go (the version in `go.mod`). `shale build` also needs Docker, Podman or buildah, and `python3`.

## Pull requests

- One change per pull request, with a test that fails without it.
- Update `docs/usage.md` and `docs/shale.yml.reference` when behaviour or keys change.
- Commit messages say what changed in plain words, e.g. `shale push refuses a missing platform`.
- Never commit credentials, tokens or real registry logins, including in tests and examples.

## Reporting bugs

Open an issue with the `shale version` output, your engine and OS, the `shale.yml` (trimmed), and the full error.
For security problems, see [SECURITY.md](SECURITY.md) instead.

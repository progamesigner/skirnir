# Development

You need Go 1.27.5 or newer, and [uv](https://docs.astral.sh/uv/) for `uvx`, which runs the pre-commit hooks.

## Where things are

- `cmd/skirnir` parses the command line and starts the runner.
- `internal/runner` claims, renews and reports; it knows nothing about any harness. Beside `runner.go`, `workspaces.go` gives each key its directory, `files.go` moves a run's files in and out, `stream.go` sends its events and `steers.go` keeps track of its steers.
- `internal/harness` has one file per harness. Each has three duties: `Launch` builds the command and its environment, `Converse` hands the turn over once it runs (agy, which `Listens`, also reads what it prints), and `Line` folds each printed line into the outcome as it arrives, so a turn's output is never held whole in memory.
- `internal/huginn` speaks Huginn's attempts API.
- `internal/config` reads the YAML config.
- `internal/proc` starts and stops a harness with all it started, on each platform.

## Check a change

```sh
go test -race ./...
uvx pre-commit run --all-files
uvx pre-commit install
```

`uvx pre-commit install` runs the same hooks before each commit. `.pre-commit-config.yaml` pins yamlfmt and golangci-lint, the latter through `go run`, and also checks that `go mod tidy` would change nothing. `.golangci.yaml` says which linters run.

The tests run the runner against a fake Huginn and a fake harness, so they need neither. The fake harness is `internal/runner/testdata/fake`, built once under each harness's name. Its file name says which harness it plays, and the last word of the prompt picks what the turn does, such as `fail`, `hang` or `limit`. To test a new way for a turn to go, add a word there.

`checks.yaml` runs three jobs:

- a check of the workflow files, then every pre-commit hook in one step;
- the tests on Linux, macOS and Windows, with the race detector everywhere but Windows;
- a build and `go vet` for each of the six release targets.

## Try it by hand

`make build` writes `dist/skirnir`, stamped with the version in `VERSION`. To try it without touching a Skírnir that already runs on the machine, give it a config of its own with a `state_dir` in a temporary directory:

```sh
SKIRNIR_TOKEN=<a runner token> dist/skirnir -config /tmp/skirnir-trial/config.yaml serve
```

An executor's `command` can point at any program that prints what the harness would, which is how the tests use the fake.

## Releases

The root `VERSION` file is the product version used by `make build` and CI binary stamps. Update it before pushing a matching `vMAJOR.MINOR.PATCH` tag, or `vMAJOR.MINOR.PATCH-PRERELEASE` such as `v1.2.0-rc.1`.

`release.yaml` checks the tag format and exact version match, and requires successful `main` push checks for the same commit. It then builds the binaries, attests them and creates the release with them attached. A prerelease tag makes a GitHub prerelease, which never becomes the latest release. Nobody sees a release before its binaries are attached.

# Contributing to Pentymento

Thank you for helping. This page covers how to build and test Pentymento, how to write commit messages, and how to sign off your work.

## Licence and sign-off

Pentymento is licensed under the [Apache License 2.0](LICENSE). By contributing, you agree that your contribution is licensed under the same terms. There is no CLA.

Every commit must carry a Developer Certificate of Origin (DCO) sign-off, which states that you have the right to submit the work under the project's licence (see [developercertificate.org](https://developercertificate.org/)). Add it with `-s`:

```sh
git commit -s
```

This appends a line with the name and email from your Git configuration:

```text
Signed-off-by: Your Name <you@example.com>
```

CI rejects commits without a sign-off.

## Commit messages

Commit messages follow the Go project style.

- **Subject:** `<package path>: <lowercase summary>`.
  - The prefix is a real directory in the repository, such as `internal/repo` or `cmd/pentym`.
  - Use `all:` for changes that cut across the codebase and `docs:` for documentation-only changes.
  - The summary starts lowercase and has no trailing full stop.
  - The subject is at most 72 characters.
- **Blank line**, then a **body** that explains what changed and why, wrapped at about 72 characters.
- **References** such as `Fixes #42`, when there are any.
- **Sign-off** line, added by `git commit -s`. It must be in the last paragraph and match the commit author's email.

If you paste a prepared message, save it to a file and commit with `git commit -s -F <file>`, so the sign-off lands at the end rather than above your subject.

CI checks every non-merge commit a pull request adds. Run the same check locally before pushing:

```sh
make commits
```

By default it checks `origin/main..HEAD`; set `RANGE=<base>..<head>` to check another range.

Example:

```text
internal/repo: commit snapshot only after a clean finish

A snapshot was written as soon as the source stream ended, even when
the child process later exited with an error. Write the index files
and the snapshot object only after the stream and the child process
have both finished cleanly, so a partial stream never becomes a
snapshot.

Fixes #42

Signed-off-by: Your Name <you@example.com>
```

A documentation change:

```text
docs: explain the anchor snapshot in the retention guide

Signed-off-by: Your Name <you@example.com>
```

## Source files

Every Go source file, and every other file that supports comments, starts with the SPDX licence header and copyright line:

```go
// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi
```

Pentymento is pure Go: no cgo.

## CLI output and messages

Command output follows the CLI style in the Brand Guidelines (sections 10 and 11): results and `--json` on stdout, everything else on stderr; a status word or symbol with every colour; and every failure or warning ending with the next command on a `→` line. Use the helpers in `internal/cliout` and the message type in `internal/msg` rather than printing directly.

Errors and warnings people act on (connection, privilege, gaps, verify, keys, storage) get a message ID:

1. Add an entry to the registry in `internal/msg/registry.go`, with the next free number in the right block (see `docs/errors/README.md`) and a short kebab-case name.
2. Add its troubleshooting page at `docs/errors/<ID>.md` (cause, impact, fix).

IDs are permanent. Never remove, renumber or rename an entry; mark an unused one `Retired: true`. CI enforces this:

```sh
make messages
```

## Documentation

The docs follow the Brand Guidelines' section 12: tutorials, how-to guides, reference and explanation, written in the second person with copyable commands (no `$` prompt), and every feature page ends with a **Limitations** section. Use the terms in [docs/reference/glossary.md](docs/reference/glossary.md); `make lint` runs `docscheck`, which fails on a broken relative link or `#anchor` in any Markdown file, and on the glossary's unambiguous "don't call it" terms and the brand's banned words in the docs and the CLI's messages. When a phrase is right anyway, such as a quote, mark the line with `<!-- docscheck:allow -->` (Markdown, on the line before) or `// docscheck:allow` (Go, on the same line). External links are checked nightly.

When you add a command, document it in [docs/reference/commands.md](docs/reference/commands.md); a test fails otherwise. A default goes in [docs/reference/defaults.md](docs/reference/defaults.md).

Diagrams are Mermaid, kept in `docs/diagrams/` and shown as they are in a page; `docscheck` checks the two match.

The brand kit in `docs/brand/` has SVG masters and exports made from them, never edited by hand: change `docs/brand/tools/masters.py`, regenerate the masters as `docs/brand/README.md` says, then run `make brand`. `make lint` fails when an export no longer matches its master.

## Secrets

Secrets live in the config only as references and are resolved with `internal/secrets` at the moment of use. Hold resolved values in a `secrets.Secret`, which prints `[redacted]` everywhere, pass driver errors through `secrets.ScrubError` before showing or logging them, and never put a secret in a command-line argument. The secret-leak tests (`make leaktest`) feed known fake secrets through pentym and scan every output; when you add a command or an output path, add it to a `TestSecretLeak…` test with the helpers in `internal/devtools/leaktest`.

Exit codes are listed in `docs/reference/exit-codes.md` and defined in `internal/msg/exitcode.go`. They never change number or meaning; add a new code instead.

## Building and testing

You need Go (the version in `go.mod`) and `make`.

```sh
go build ./...
make test
make lint
```

| Target | Runs |
| --- | --- |
| `make test` | Unit tests, with the race detector where cgo is available |
| `make test-integration` | Unit tests plus database integration tests (needs Docker) |
| `make fuzz` | Every fuzz target, for `FUZZTIME` (default 10s) each |
| `make bench-micro` | Microbenchmarks: the chunker, chunk IDs, compression, encryption and packs |
| `make bench` | The macro benchmarks on the documented machine; see [bench/README.md](bench/README.md) |
| `make bench-report` | Regenerate the benchmark summaries and README's "By the numbers" from `bench/results` |
| `make lint` | `go vet`, `golangci-lint`, `staticcheck`, the licence-header check, the documentation check (links, anchors, glossary) and the brand exports |
| `make brand` | Export the brand kit's PNG and ICO files from its SVG masters |
| `make leaktest` | Secret-leak tests: known fake secrets must never appear in any output |
| `make commits` | Commit-message and DCO check over `RANGE` |
| `make messages` | Message-ID registry check against `BASE` |
| `make benchstat OLD=<file> NEW=<file>` | Compare two benchmark runs; time regressions over 10% are flagged |
| `make licenses` | Dependency licence check (`go-licenses`); a dependency under another licence needs the maintainer's approval and is listed by name in `LICENSE_EXCEPTIONS` in the `Makefile` |
| `make vulncheck` | Known vulnerabilities (`govulncheck`) |
| `make gosec` | Security static analysis (`gosec`) |

Tool versions are pinned in the `Makefile`, and CI runs the same targets.

Integration tests carry the `integration` build tag, so `make test` never needs Docker. They start Postgres and MongoDB containers through `testcontainers-go`. Choose the versions with environment variables; by default every supported version runs:

```sh
PENTYM_TEST_POSTGRES=17 PENTYM_TEST_MONGODB=8.0 make test-integration
```

The chaos and soak tests take many minutes to hours, so `make test-integration` skips them. `PENTYM_TEST_CHAOS` sets the rounds of faults, and `PENTYM_TEST_SOAK` how long to soak:

```sh
PENTYM_TEST_CHAOS=10 go test -tags integration -run '^TestChaos' -v -timeout 60m ./cmd/pentym/
PENTYM_TEST_SOAK=15m go test -tags integration -run '^TestSoak$' -v -timeout 60m ./cmd/pentym/
```

### Continuous integration

| Pipeline | Runs | When |
| --- | --- | --- |
| `pr` | Lint, unit tests with `-race` on Linux, macOS and Windows, short fuzzing, commits and DCO, secret leak, message IDs, licences, `govulncheck`, `gosec`, integration on Postgres 17 and MongoDB 8.0, benchmarks | Every pull request to `main` |
| `nightly` | Integration on every supported Postgres and MongoDB version, chaos tests, 10 minutes of fuzzing per target, a 3-hour soak test, the golden repositories, and external links in the docs | Daily at 02:00 UTC, or by hand |
| `release` | Release gates | Pushing a `v*` tag |
| `bench` | The macro benchmarks at small scale against a local MinIO; by hand, the full run on the self-hosted benchmark machine ([bench/README.md](bench/README.md)) | Daily at 03:00 UTC, or by hand |

### Windows

- Run the commands above from Git Bash.
- Database integration tests run through Docker Desktop with WSL2. Running `make test-integration` inside WSL is usually smoother.
- The race detector needs a C compiler. Without one, `make test` runs without `-race`; run `make test` inside WSL to include it.

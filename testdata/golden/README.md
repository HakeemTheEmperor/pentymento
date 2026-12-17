# Golden repositories

One repository per release, so every later pentym can prove it still reads them. Each directory holds:

| File | Contents |
| --- | --- |
| `repo.tar` | A whole repository on local storage, as a tar file because the files' modification times matter: they say when each log segment was stored |
| `expected.json` | What `list`, `events` and `check --full` said about it when it was made |

Every pull request opens each repository with each of its key slots, reads all of it, and compares the result with `expected.json` (`TestGoldenRepositories`). The nightly pipeline also restores it: `verify --level standard` for both databases (`TestGoldenVerify`, which `PENTYM_TEST_GOLDEN=1` turns on).

The data is made up, so the keys are public: `golden passphrase one` and `golden passphrase two` open the two full key slots, and `golden agent passphrase` the agent's.

| Release | Format | Holds |
| --- | --- | --- |
| `v1.0` | 1 | Postgres 17 (`demo-pg`) and MongoDB 8.0 (`demo-mg`): three snapshots each, one pinned; the log captured between and after them; a dropped table and a dropped collection |

## Adding one

Never change or regenerate a released repository: reading what that release wrote is the point. Add a directory when a release changes the repository format. On Linux or WSL, with Docker running:

```sh
PENTYM_WRITE_GOLDEN=../../testdata/golden/v1.1 PENTYM_TEST_POSTGRES=17 PENTYM_TEST_MONGODB=8.0 \
  go test -tags integration -run '^TestWriteGolden$' -count=1 -v ./cmd/pentym/
```

pentym runs inside a container for this, so the repository names the host `golden` and not your machine.

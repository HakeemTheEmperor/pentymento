# Releasing Pentymento

For maintainers: what a release publishes, the one-time setup it needs, and how to cut one. Pushing a tag such as `v1.0.0` starts the [release workflow](../.github/workflows/release.yml), which publishes only when every gate passes.

## What a release publishes

| What | Where |
| --- | --- |
| Binaries for Linux, macOS and Windows on amd64 and arm64 (`.tar.gz`, `.zip` on Windows) | The GitHub release |
| `checksums.txt`, signed with Sigstore (`checksums.txt.sigstore.json`), and build provenance for every archive | The GitHub release, and the repository's attestations |
| The release notes: the version's section of [CHANGELOG.md](../CHANGELOG.md) | The GitHub release |
| The container image for amd64 and arm64, signed and with provenance: tags `1.2.3`, `1.2`, `1` and `latest` | `ghcr.io/hakeemtheemperor/pentymento` |
| The Homebrew cask `pentym` | `HakeemTheEmperor/homebrew-tap` |
| The Scoop manifest `pentym` | `HakeemTheEmperor/scoop-bucket` |

`go install github.com/HakeemTheEmperor/pentymento/cmd/pentym@v1.2.3` works from the tag alone.

A pre-release tag such as `v1.0.0-rc.1` publishes the binaries and the image under its own tag only, marks the GitHub release as a pre-release, and skips the tap, the bucket and the `latest`, `1.0` and `1` image tags.

After publishing, the workflow installs the cask it generated on macOS with Homebrew, and the Scoop manifest on Windows, from the published archives, and runs `pentym --version`. A pre-release's cask and manifest are tested this way too, so a release candidate proves them before any user installs them.

## The gates

The release workflow runs, on the tagged commit:

- the [PR pipeline](../.github/workflows/pr.yml), without the three jobs that compare a pull request with its base (commit messages, message IDs, benchmarks);
- the [nightly pipeline](../.github/workflows/nightly.yml): the version matrix, chaos, fuzzing, the 3-hour soak and the golden repositories;
- the conformance suite against real AWS S3 and Cloudflare R2;
- the [install pipeline](../.github/workflows/install.yml): the agent as a service on Linux, macOS and Windows, and Kubernetes failover. Pull requests that touch the service code or `deploy/` run it too, and it can be run by hand;
- the container image build.

A run takes about three and a half hours, most of it the soak. The AWS S3 test costs a few US cents per run; R2's free tier covers its test. Nothing on AWS or R2 runs on a schedule.

## One-time setup

Done once per repository. The bucket names are kept in secrets, not in the repository.

### Homebrew tap and Scoop bucket

1. Create two public repositories on the owner's account, `homebrew-tap` and `scoop-bucket`, each with a README so they have a `main` branch.
2. Create a fine-grained personal access token (Settings → Developer settings → Personal access tokens → Fine-grained tokens):
   - Resource owner: the account that owns the two repositories. Note the expiration date and renew the token before it.
   - Repository access: only `homebrew-tap` and `scoop-bucket`.
   - Permissions: Repository → Contents: Read and write. Nothing else.

### AWS S3

1. Create a bucket in any region, with "Block all public access" on and versioning off.
2. Add a lifecycle rule on the whole bucket: expire current versions after 1 day, and delete incomplete multipart uploads after 1 day. The test deletes what it writes; the rule removes anything a failed run left.
3. Create an IAM user without console access, `pentym-release-ci`, with this inline policy (`BUCKET` is the bucket's name):

   ```json
   {
     "Version": "2012-10-17",
     "Statement": [
       {"Effect": "Allow",
        "Action": ["s3:ListBucket", "s3:ListBucketMultipartUploads",
                   "s3:GetLifecycleConfiguration", "s3:GetBucketObjectLockConfiguration"],
        "Resource": "arn:aws:s3:::BUCKET"},
       {"Effect": "Allow",
        "Action": ["s3:GetObject", "s3:PutObject", "s3:DeleteObject", "s3:AbortMultipartUpload"],
        "Resource": "arn:aws:s3:::BUCKET/*"}
     ]
   }
   ```

4. Create an access key for it (Security credentials → Create access key → "Application running outside AWS").

### Cloudflare R2

1. Create a bucket.
2. Add lifecycle rules (bucket Settings → Object lifecycle rules): delete objects after 1 day, and abort incomplete multipart uploads after 1 day.
3. Create an Account API token (R2 → Manage R2 API Tokens) with the permission Object Read & Write, limited to that bucket. Note the access key ID, the secret access key and the S3 endpoint, `https://<account id>.r2.cloudflarestorage.com`.

### Repository secrets

In the pentymento repository, Settings → Secrets and variables → Actions:

| Secret | Value |
| --- | --- |
| `TAP_GITHUB_TOKEN` | The fine-grained token |
| `PENTYM_TEST_S3_BUCKET` | The S3 bucket's name |
| `PENTYM_TEST_S3_REGION` | Its region, such as `us-east-1` |
| `PENTYM_TEST_S3_ACCESS_KEY_ID` | The IAM user's access key ID |
| `PENTYM_TEST_S3_SECRET_ACCESS_KEY` | Its secret access key |
| `PENTYM_TEST_R2_BUCKET` | The R2 bucket's name |
| `PENTYM_TEST_R2_ENDPOINT` | The R2 S3 endpoint |
| `PENTYM_TEST_R2_ACCESS_KEY_ID` | The R2 token's access key ID |
| `PENTYM_TEST_R2_SECRET_ACCESS_KEY` | Its secret access key |

Signing needs no secret: cosign signs with the release workflow's GitHub identity (Sigstore keyless), and the image is pushed with the workflow's own token.

## Cut a release

1. **Nightly is green** on the commit to release. For v1.0.0, the model-based and kill tests have been green nightly for two consecutive weeks (PRD 11.2).
2. **The changelog is ready.** [CHANGELOG.md](../CHANGELOG.md) has a section `## [1.2.3] - YYYY-MM-DD` with today's date, the changes moved out of `[Unreleased]`, and the links at the bottom updated. A pre-release such as `v1.2.3-rc.1` uses the `1.2.3` section, so it needs no section of its own. Check the notes as they will be published:

   ```sh
   go run ./internal/devtools/relnotes v1.2.3
   ```

3. **The build works.** `make release-check` checks the GoReleaser config and builds every archive into `dist/`, unsigned. To run every gate without publishing, start the release workflow by hand on the branch (Actions → release → Run workflow); it ends with a signed snapshot, kept as the run's `snapshot` artifact for 7 days.
4. **Tag and push**, from an up-to-date `main`:

   ```sh
   git tag -a v1.2.3 -m "v1.2.3"
   git push origin v1.2.3
   ```

5. **Check the result** when the workflow finishes:
   - the GitHub release has six archives, `checksums.txt` and its `.sigstore.json` bundle, and the changelog's notes;
   - the first time only: the package `pentymento` on ghcr.io is public (the package's settings, Change visibility), so the image pulls without logging in;
   - the signatures verify (below);
   - `brew install hakeemtheemperor/tap/pentym` and, with the bucket added, `scoop install pentym` install the new version.

A new major or minor version that changes the repository format also needs a new golden repository: see `testdata/golden/README.md`.

### If the publish job fails

Every gate has passed by then, so the cause is in publishing. Read the job's log. If GoReleaser had already created the GitHub release, delete that release (not the tag) before re-running the job, because GoReleaser will not overwrite its files. Image tags are overwritten on the re-run.

A tag already pushed is not moved: fix the problem on `main` and release the next patch version.

## Verify a release

Anyone can check that a download was built by this repository's release workflow. For `v1.2.3`:

```sh
cosign verify-blob \
  --bundle checksums.txt.sigstore.json \
  --certificate-identity "https://github.com/HakeemTheEmperor/pentymento/.github/workflows/release.yml@refs/tags/v1.2.3" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  checksums.txt
sha256sum --ignore-missing -c checksums.txt
```

Or with the GitHub CLI, for an archive or the image:

```sh
gh attestation verify pentym_1.2.3_linux_amd64.tar.gz --repo HakeemTheEmperor/pentymento
gh attestation verify oci://ghcr.io/hakeemtheemperor/pentymento:1.2.3 --repo HakeemTheEmperor/pentymento
```

The image's cosign signature:

```sh
cosign verify ghcr.io/hakeemtheemperor/pentymento:1.2.3 \
  --certificate-identity "https://github.com/HakeemTheEmperor/pentymento/.github/workflows/release.yml@refs/tags/v1.2.3" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

The binaries are not signed by Apple or Microsoft. On macOS, the Homebrew cask removes the download quarantine so `pentym` runs; a binary downloaded by hand needs `xattr -d com.apple.quarantine pentym`. On Windows, SmartScreen may warn about a downloaded `pentym.exe`.

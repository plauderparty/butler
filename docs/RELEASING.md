# Releasing

Releases are built from reviewed commits on `main`. The workflow publishes one
immutable container image, one Git tag, and one GitHub release per version,
then retains only the four newest releases.

## Version scheme

`VERSION` contains exactly one `YYYY.MM.N` version, for example `2026.12.1`:

- `YYYY.MM` is the release month in UTC.
- `N` starts at 1 in each month and increases by exactly one for each release
  in that month.

`make version-bump` writes the next current-month version. Commit it with the
code that should be released and open a PR. The workflow never commits a
version itself and does not choose a version from a manual input. The reviewed
`VERSION` change and the source it identifies stay connected.

A late release for a previous month keeps that month's build sequence. A new
month starts at 1 even if previous releases were skipped. A version cannot go
backwards, skip a build number, or reuse a version that already has a tag,
release, or image.

## Trigger

`.github/workflows/release.yml` runs:

- on a push to `main` that changes `VERSION`; or
- on manual `workflow_dispatch` from `main` to repair an interrupted release
  or publish the current unreleased `VERSION` commit.

The release workflow deliberately does not run tests. Run the local checks
below before merging a version bump. The separate CI workflow retains its
normal push and pull-request policy, but the release does not wait for it.

Automatic runs use the pushed commit. Manual runs reuse the commit recorded by
an existing version tag; otherwise they use the current `main` commit. A push
that sets `VERSION` to a version already tagged at another commit fails instead
of silently reusing it.

## Release state

A release is complete only when all three artifacts exist for the same source
commit:

1. Git tag `VERSION` points at the source commit.
2. The versioned GHCR image exists for `linux/amd64` and its OCI version and
   revision labels match.
3. A published GitHub release exists for that tag.

The workflow inspects these independently. It does not infer one from another.
With `VERSION`, source commit and image as inputs, `scripts/release.sh state`
classifies the state as `new`, `resume`, `complete`, or `conflict`.

Normal publication order is:

1. Create the version tag to record the source commit.
2. Build and push the `linux/amd64` image with the immutable version tag.
3. Push the image manifest with its immutable version tag.
4. Verify the versioned image's platform and OCI labels.
5. Create the GitHub release with notes and the image digest.
6. Move `latest` only if this is the newest published version.
7. Remove releases, tags and images outside the four-newest retention window.

Every artifact is checked before it is created, and rerunning a complete release
changes nothing. A conflict stops the run rather than overwriting an existing
version. In particular, the workflow never replaces an image behind a
published release, overwrites an exact image tag, force-updates a Git tag, or
publishes over a draft release.

Missing image or release after the tag was created is repairable. So is a
missing `latest` alias. A version tag or published release without its expected
source is not: bump to a new version or resolve the inconsistency manually.
The workflow does not delete the current release.

## Image

The runtime stage is `scratch`. It contains the statically linked Go binary,
CA certificates, license notices, embedded timezone data, and writable data and
temporary directories owned by UID/GID `10001:10001`. It has no shell, package
manager, libc, `wget`, or `curl`. The container health check uses
`/app/butler healthcheck`, which probes `/healthz` without loading
configuration or opening the database.

The build uses `CGO_ENABLED=0`, `-tags goolm`, stripped symbols, `-trimpath`,
and fixed source metadata. The workflow builds the native `linux/amd64`
image and attaches BuildKit SBOM and provenance attestations to its manifest.

Run the same contract checks locally with:

```bash
make build
bash scripts/test-image.sh "ghcr.io/plauderparty/butler:$(cat VERSION)"
```

The production image deliberately has no interactive shell; use logs, the
binary's own subcommands, and `/api/butler/health` instead. An ephemeral debug
container can inspect a mounted data directory with the same UID, never the
running container's filesystem.

## Release notes and `latest`

Notes list the non-merge commits since the most recently published release that
is an ancestor of the source commit. They include author, commit link, compare
link, image digest and platforms. Existing published notes are never rewritten.
The workflow does not rely on GitHub's generated notes because those can omit
commits.

`latest` is a mutable convenience tag. It moves only after the new release is
published, and only when the new version is at least the highest published
version. Rebuilding an older release never moves `latest` backwards. Deployments
that need stability should pin the exact version rather than use `latest`.

## Retention

After a successful publication, `scripts/release.sh prune` keeps the four
newest published releases and removes the older corresponding:

- GitHub releases,
- Git version tags,
- GHCR package versions carrying obsolete version tags.

The current release and `latest` are always protected. Obsolete image aliases
are removed with their package versions; unknown non-version Git tags are left
alone. Deletion order is release, tag, then image. A failed cleanup is retried
on the next manual run; partial cleanup cannot hide the current release.

Preview cleanup without deleting anything:

```bash
make prune-releases
```

Only the four newest release images remain available from GHCR. Users must
upgrade within that window before pinning a version disappears. Database
downgrades remain unsupported; restore a backup if needed.

## GitHub settings

No repository secrets beyond `GITHUB_TOKEN` are needed. The publishing job
requests only `contents: write` and `packages: write`; it never runs tests.
Actions are pinned to commit SHAs and updated through Dependabot.

The workflow creates packages owned by the repository. If anonymous pulls are
intended, set the GHCR package visibility to public after the first publish.
If the organization restricts package creation or public visibility, configure
that once in package settings. Tag immutability for release tags is recommended
as an additional guard; the workflow itself also refuses to overwrite them.

## Local checks

The release job does not run tests, so verify the version commit locally (and
let normal PR CI pass) before merging it:

```bash
make fmt-check vet test test-race
make build
bash scripts/test-image.sh "ghcr.io/plauderparty/butler:$(cat VERSION)"
make release-test    # pure version helpers
make release-check   # VERSION format, toolchain consistency, local tag state
make prune-releases  # dry-run retention plan (requires gh authentication)
```

The release workflow is authoritative for remote state because it compares
releases and image labels. To recover an interrupted release, run the workflow
manually from `main` after fixing the underlying failure.

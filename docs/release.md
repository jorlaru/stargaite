# Releases

A release is made by the workflow `.github/workflows/release.yml` from a tag `vX.Y.Z`, or `vX.Y.Z-rc.N` for a
candidate, which the owner of the repository pushes. It never runs on a pull request, a branch or a schedule, and no
step in it retries. Its assets:

| Asset | What it is |
|---|---|
| `stargaite-<os>-<arch>`, `stargaite-console-<os>-<arch>` | The proxy and the console for `linux` and `darwin`, `amd64` and `arm64` |
| `image.txt` | The image, `ghcr.io/<owner>/<repo>@sha256:<digest>`, for `linux/amd64` and `linux/arm64`; its tag is the release's, and there is no `latest` |
| `*.spdx.json` | An SPDX SBOM of each binary and of the image for each platform |
| `SHA256SUMS` | The SHA-256 of every asset above |
| `SHA256SUMS.sigstore.json` | The keyless cosign signature of `SHA256SUMS`, made with the workflow's GitHub OIDC identity |

The image is signed by its digest the same way. In a clone checked out at a release tag, `./setup.sh` downloads the
console and `image.txt` from that release, checks both against `SHA256SUMS`, and pulls the image by that digest;
see [Install](../README.md#install).

## Verify a release

`./setup.sh` checks the checksums only. It does not run cosign. To check the signatures too, use
[cosign](https://docs.sigstore.dev/cosign/system_config/installation/) 3. In the examples, `<owner>/<repo>` is the
repository the release came from, `<tag>` the release's tag and `<digest>` the `sha256:…` of its `image.txt`.

The checksums of the files you downloaded, in the directory that holds them and `SHA256SUMS`:

```sh
sha256sum -c --ignore-missing SHA256SUMS
```

The signature of `SHA256SUMS`, made by the release workflow of that repository at that tag:

```sh
cosign verify-blob SHA256SUMS --bundle SHA256SUMS.sigstore.json \
  --certificate-identity https://github.com/<owner>/<repo>/.github/workflows/release.yml@refs/tags/<tag> \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

The signature of the image, with the same identity:

```sh
cosign verify ghcr.io/<owner>/<repo>@<digest> \
  --certificate-identity https://github.com/<owner>/<repo>/.github/workflows/release.yml@refs/tags/<tag> \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

The exact identity names one tag. A script that checks any release of the repository can match the identity instead,
with `--certificate-identity-regexp` in place of `--certificate-identity`:

```sh
--certificate-identity-regexp '^https://github\.com/<owner>/<repo>/\.github/workflows/release\.yml@refs/tags/v'
```

Each of these exits `0` only when every check passes. A signature proves which workflow run made the file; that
`SHA256SUMS` lists `image.txt` ties the image's digest to the same run.

## Cut a release

For the owner of the repository. Once, before the first tag, in the repository's settings:

- **Environments**: create `release` and add yourself as a required reviewer. The release job runs in it, so it waits
  for your approval after the checks pass.
- **Rules**, a tag ruleset: only admins may create, update or delete tags matching `v*`. Anyone with write access
  can push a tag otherwise.
- **Releases**: turn on immutable releases, so the assets of a published release cannot be replaced.

Then, for each release:

1. A candidate first: `git tag -a v0.1.0-rc.1 -m v0.1.0-rc.1 && git push origin v0.1.0-rc.1`. The workflow runs the
   checks of `ci.yml` again on the tagged commit (`make ci-container`, `make image-test`, `make setup-test`), then
   waits for your approval in the environment `release`.
2. Approved, it builds the binaries with `make dist` and the image for both platforms, pushes the image to
   `ghcr.io/<owner>/<repo>` with the tag's name, writes the SBOMs and `SHA256SUMS`, signs the image and `SHA256SUMS`,
   verifies both signatures with the identity above, and publishes the release; a candidate is published as a
   prerelease and kept.
3. After the first release, in the package settings of `ghcr.io/<owner>/<repo>`: make it public, so that an anonymous
   `docker pull` works, and link it to the repository if it is not.
4. Check the candidate as [Verify a release](#verify-a-release) says, and install it in a fresh clone:
   `git clone -c advice.detachedHead=false --branch v0.1.0-rc.1 https://github.com/<owner>/<repo>.git`, then
   `./setup.sh`.
5. The final release on the same commit: `git tag -a v0.1.0 -m v0.1.0 && git push origin v0.1.0`. In a clone at that
   commit, `./setup.sh` takes the newest of the two tags, `v0.1.0`.

A step that fails stops the run: nothing is published, but an image pushed before the failure stays in the registry
under the tag's name. Rerunning the workflow pushes a new digest; whether to rerun is the owner's decision. A rerun of a
release already published stops before it builds or pushes anything, so the tag in the registry keeps naming the image
of `image.txt`.

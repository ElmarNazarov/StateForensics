# Releases, SBOMs and signatures

Releases are made by the project owner (SD-11). The pipeline is prepared; nothing in this
repository creates a tag, publishes a release or pushes an image on its own.

## What the release workflow does

`.github/workflows/release.yml` runs only when a tag matching `v*` is pushed. It:

1. refuses tags that are not semantic versions or that point at a commit not on `main`;
2. runs the Rust tests and builds `sf-engine` for linux/amd64 and linux/arm64, the Go CLI
   and services (linux amd64/arm64; CLI also for windows/amd64 and darwin/arm64) and the
   static web UI, all in the pinned toolchain images (ADR-0001);
3. packs `stateforensics-<version>-linux-<arch>.tar.gz` (binaries, LICENSE, NOTICE,
   README), the web bundle, the Windows and macOS CLI and a source archive;
4. generates SBOMs with syft (CycloneDX for the source tree and each Linux archive, SPDX for
   the source tree) and runs the licence policy (`just license-check`);
5. writes `SHA256SUMS` and signs every file with Sigstore cosign, keyless: the signing
   certificate is issued to the workflow's GitHub OIDC identity, so there is no long-lived
   signing key to protect. Each file gets a `<file>.sigstore.json` bundle;
6. verifies every signature, then creates a **draft** GitHub release with all files.

The owner reviews the draft and publishes it.

## Cutting a release (owner)

```sh
git switch main && git pull
git tag -s v1.0.0 -m "StateForensics 1.0.0"   # signed tag
git push origin v1.0.0                         # starts the release workflow
```

Then open the draft release, check the notes and artifacts, and publish.

## Verifying a download

```sh
sha256sum -c SHA256SUMS --ignore-missing
cosign verify-blob stateforensics-1.0.0-linux-amd64.tar.gz \
  --bundle stateforensics-1.0.0-linux-amd64.tar.gz.sigstore.json \
  --certificate-identity "https://github.com/ElmarNazarov/StateForensics/.github/workflows/release.yml@refs/tags/v1.0.0" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

A valid signature proves the file was produced by this repository's release workflow for
that tag. It does not prove that the code is free of defects.

## SBOM and licence policy on every change

* `just sbom` writes CycloneDX and SPDX SBOMs of the source tree to `build/sbom/`.
* `just license-check` inventories Rust (cargo metadata), Go (go-licenses), npm (lockfile)
  and Python dependencies and fails on any licence outside
  [`scripts/license/allowlist.toml`](../../scripts/license/allowlist.toml) that is not a
  reviewed exception. The inventory is written to `build/licenses/inventory.json`.
* The CI `supply-chain` job runs both and keeps the outputs as build artifacts; the
  `audit` job fails on known vulnerabilities.

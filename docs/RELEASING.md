# Releasing and verifying the image

Two images are published, both to `ghcr.io/sukhmanaulakh18/infrapilot`, by
[`.github/workflows/release.yml`](../.github/workflows/release.yml). Nothing is published from
branches; only a tag of the form `vX.Y.Z` triggers it.

| Image | Tag | Binary |
|---|---|---|
| API | `X.Y.Z` | `cmd/infrapilot` |
| Reconciler | `reconciler-X.Y.Z` | `cmd/infrapilot-reconciler` |

They share one package because the workflow's `GITHUB_TOKEN` may create the package named after the
repository but is denied a second one (the first attempt, `v0.2.0`, published only the API image for
that reason). Always deploy by digest, never by tag.

## What a release does

1. Refuses to continue unless the tagged commit is reachable from `main`.
   Then waits (up to 25 minutes) for the `ci` run on that exact commit and refuses unless it passed, because the release
   does not repeat the tests. Tag after CI is green, or the release job simply waits for it.
2. Builds both images from the `Dockerfile` (`CMD` selects the binary), each in its own job.
3. Runs the same Trivy gate as CI. HIGH or CRITICAL vulnerabilities that have a fix fail the
   release before anything is pushed.
4. Pushes `...:X.Y.Z` and `...:reconciler-X.Y.Z` (there is deliberately no `latest`).
5. Signs the image **by digest**, keylessly, with cosign. There is no signing key to leak or
   rotate: the signature is tied to this workflow's identity through GitHub's OIDC token.
6. Adds a SLSA build-provenance attestation (what was built, from which commit, by which workflow).
7. Verifies both the signature and the attestation before the job is allowed to succeed.

## Cutting a release

```bash
git switch main && git pull
git tag -a v0.2.0 -m "InfraPilot v0.2.0"
git push origin v0.2.0
```

Read both digests from each job's summary and put them in `deploy/k8s/deployment.yaml` and
`deploy/k8s/reconciler-deployment.yaml`, the same two digests in `deploy/compose/compose.yaml`, and the API digest in `deploy/render/render.yaml` (then copy that file to `render.yaml` at the repository root; a test fails if they differ) (`image: ghcr.io/sukhmanaulakh18/infrapilot@sha256:...`). A
test fails if a manifest references a tag instead of a digest. Release the code first and pin the
manifests afterwards: a manifest must never describe behaviour (a probe, a variable) that the image
it pins does not have yet.

## Verifying an image before you run it

Always verify the digest you are about to deploy, not a tag:

```bash
IMG=ghcr.io/sukhmanaulakh18/infrapilot@sha256:d6eb52c89ab04bbc37e40402213b91d307a48e34c2906f8bfa5401c6217caa63   # API, v0.3.45
# reconciler v0.3.45: ...@sha256:30821ccbbc9c7101cdc54f2492fe85b4f5dd9b65dffea5388921dc3186eb383c

cosign verify "$IMG" \
  --certificate-identity https://github.com/SukhmanAulakh18/infrapilot/.github/workflows/release.yml@refs/tags/v0.3.45 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com

gh attestation verify "oci://$IMG" --repo SukhmanAulakh18/infrapilot
```

A passing `cosign verify` means this exact digest was signed by this repository's release
workflow on that tag. It does not mean the code is free of bugs, only where the image came from.

## SBOM
Each image carries a CycloneDX SBOM as a cosign attestation, generated from the pushed image. Fetch and
check it with:
```bash
cosign verify-attestation "$IMG" --type cyclonedx \
  --certificate-identity https://github.com/SukhmanAulakh18/infrapilot/.github/workflows/release.yml@refs/tags/vX.Y.Z \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com | jq -r .payload | base64 -d | jq .predicate.components
```
Releases before v0.3.1 have no SBOM.

## Known limits

- The MCP server has no image (it is run per agent session, not deployed).
- `v0.1.0` and `v0.2.0` carry only the API image; `v0.2.1` has both but its reconciler has no health
  endpoint. Use `v0.2.2` or later; `v0.3.0` adds `LIMITS_FILE`; `v0.3.1` adds the SBOM, pinned bases and reconciler metrics; `v0.3.2` adds the web console and request journeys; `v0.3.3` stops the console's polling from writing audit entries; `v0.3.4` bounds the reads of requests and the audit log; `v0.3.5` is the same code built with updated actions. `v0.3.6` fixes the reconciler's policy re-check (it now uses the limits file's tiers), clips client text in audit entries, bounds the agent list and quota reads, and makes repair requests atomic. `v0.3.7` limits tenant IDs to lowercase letters and digits so tenants cannot overlap in Elasticsearch names, and reports Elasticsearch template ownership drift. `v0.3.8` refuses a second open request for the same resource, checks every approved resource only on every 20th reconciler pass (`FULL_SWEEP_EVERY`), and makes the audit self-check incremental. `v0.3.9` stops expired requests counting against quota and capacity, keeps the duplicate check inside the tenant, and records dead-lettered requests in the audit log. `v0.3.10` refuses negative sizes (which could free up capacity for other requests) and impossible Kafka replication settings in every environment, cleans agent-facing text before looking for injection phrases, and re-checks the approval window inside the approval lock. `v0.3.11` runs the MCP server on the real database with its token re-checked before every call, adds request history (REST, MCP tool and console panel), and logs every API request with an `X-Request-Id`. `v0.3.12` fixes the request-history index (the first one could not serve a prepared query), removes three unused packages, and gives the console a welcome page, a How it works tab and `scripts/demo.sh`; `v0.3.14` adds a readiness check, an Operations page, quota alert levels, a Grafana dashboard and a restyled console with a black theme.
- The base images (`golang:1.27-alpine`, `distroless/static`) are pinned by digest (a test enforces it).
  From v0.3.14 the release is one manifest list for `linux/amd64` and `linux/arm64`; both are scanned, then the list is signed and attested by digest.
- No SBOM is attached.
- The signature is recorded in the public Sigstore transparency log, which includes the repository
  and workflow identity. That is what makes it verifiable, and it is public.
- The Kubernetes manifest pins a digest by hand after each release. Nothing yet updates it.

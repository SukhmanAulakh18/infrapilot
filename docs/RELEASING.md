# Releasing and verifying the image

The API image is published to `ghcr.io/sukhmanaulakh18/infrapilot` by
[`.github/workflows/release.yml`](../.github/workflows/release.yml). Nothing is published from
branches; only a tag of the form `vX.Y.Z` triggers it.

## What a release does

1. Refuses to continue unless the tagged commit is reachable from `main`.
2. Builds the image from the `Dockerfile`.
3. Runs the same Trivy gate as CI. HIGH or CRITICAL vulnerabilities that have a fix fail the
   release before anything is pushed.
4. Pushes `ghcr.io/sukhmanaulakh18/infrapilot:X.Y.Z` (there is deliberately no `latest`).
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

Read the digest from the run's summary, put it in `deploy/k8s/deployment.yaml`
(`image: ghcr.io/sukhmanaulakh18/infrapilot@sha256:...`), and commit that. A test fails if the
manifest references a tag instead of a digest.

## Verifying an image before you run it

Always verify the digest you are about to deploy, not a tag:

```bash
IMG=ghcr.io/sukhmanaulakh18/infrapilot@sha256:c20b7b87441506704f88f7a3c99b47babdb657dc01cf49a53b455a58daf3db4e   # v0.1.0

cosign verify "$IMG" \
  --certificate-identity https://github.com/SukhmanAulakh18/infrapilot/.github/workflows/release.yml@refs/tags/v0.1.0 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com

gh attestation verify "oci://$IMG" --repo SukhmanAulakh18/infrapilot
```

A passing `cosign verify` means this exact digest was signed by this repository's release
workflow on that tag. It does not mean the code is free of bugs, only where the image came from.

## Known limits

- Only the API image is published. The reconciler binary has no image or manifest yet.
- The base images (`golang:1.27-alpine`, `distroless/static`) are referenced by tag, not digest, so
  two builds of the same commit can differ when a base image is updated.
- No SBOM is attached.
- The signature is recorded in the public Sigstore transparency log, which includes the repository
  and workflow identity. That is what makes it verifiable, and it is public.
- The Kubernetes manifest pins a digest by hand after each release. Nothing yet updates it.

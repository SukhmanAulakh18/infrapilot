# syntax=docker/dockerfile:1
# Build stage: pinned toolchain, static binary, no cgo.
# Base images are pinned by digest (a test enforces it); the tag is kept for humans and
# Dependabot, which proposes digest bumps as reviewable PRs.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build
# Which binary to build: infrapilot (API, default) or infrapilot-reconciler.
ARG CMD=infrapilot
# Cross-compiled on the build machine for the target, so no emulation is needed for arm64.
ARG TARGETOS=linux
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/app ./cmd/${CMD}

# Runtime stage: distroless static, no shell, no package manager, non-root.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
ARG CMD=infrapilot
ARG VERSION=dev
ARG REVISION=unknown
LABEL org.opencontainers.image.source="https://github.com/SukhmanAulakh18/infrapilot" \
      org.opencontainers.image.description="InfraPilot control plane (${CMD})" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.version="$VERSION" \
      org.opencontainers.image.revision="$REVISION"
COPY --from=build /out/app /app
USER 65532:65532
EXPOSE 8080 9090
ENTRYPOINT ["/app"]

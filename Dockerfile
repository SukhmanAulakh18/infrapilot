# syntax=docker/dockerfile:1
# Build stage: pinned toolchain, static binary, no cgo.
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/infrapilot ./cmd/infrapilot

# Runtime stage: distroless static, no shell, no package manager, non-root.
FROM gcr.io/distroless/static-debian12:nonroot
ARG VERSION=dev
ARG REVISION=unknown
LABEL org.opencontainers.image.source="https://github.com/SukhmanAulakh18/infrapilot" \
      org.opencontainers.image.description="InfraPilot control plane API" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.version="$VERSION" \
      org.opencontainers.image.revision="$REVISION"
COPY --from=build /out/infrapilot /infrapilot
USER 65532:65532
EXPOSE 8080 9090
ENTRYPOINT ["/infrapilot"]

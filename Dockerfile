# syntax=docker/dockerfile:1
# Build stage: pinned toolchain, static binary, no cgo.
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/platformhub ./cmd/platformhub

# Runtime stage: distroless static, no shell, no package manager, non-root.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/platformhub /platformhub
USER 65532:65532
EXPOSE 8080 9090
ENTRYPOINT ["/platformhub"]

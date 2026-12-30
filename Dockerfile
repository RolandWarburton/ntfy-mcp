# syntax=docker/dockerfile:1
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal ./internal
COPY cmd ./cmd
ARG TARGETOS TARGETARCH VERSION=dev
# Pure Go (no cgo), so the binary is fully static.
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags="-s -w -X main.version=$VERSION" -o /out/ntfy-mcp ./cmd/ntfy-mcp \
 && mkdir -p /out/data

# Distroless: no shell or package manager, runs as an unprivileged user.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/ntfy-mcp /usr/local/bin/
# Owned by the nonroot user so a fresh named volume mounted here is writable.
COPY --from=build --chown=65532:65532 /out/data /data
EXPOSE 8080
USER nonroot
CMD ["ntfy-mcp", "-addr", "0.0.0.0:8080", "-config", "/etc/ntfy-mcp/config.toml"]

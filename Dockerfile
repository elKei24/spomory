# syntax=docker/dockerfile:1
# Build on the host platform and cross-compile for the target: Go needs no
# emulation for that, so multi-arch builds stay fast.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH
# Shown on the settings page; the release workflow passes the release tag.
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X main.version=$VERSION" -o /out/spomory ./cmd/spomory

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/spomory /spomory
ENV DATA_DIR=/data LISTEN_ADDR=:8080
VOLUME /data
EXPOSE 8080
# The image has no shell or curl, so the binary probes its own /healthz.
# Docker only records the status (see `docker ps`); restarting an unhealthy
# container is up to an orchestrator or a tool such as autoheal.
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 CMD ["/spomory", "-healthcheck"]
USER nonroot
ENTRYPOINT ["/spomory"]

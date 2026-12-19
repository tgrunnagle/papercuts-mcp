# papercuts-mcp server image (docs/design/mvp.md § 10). Build it from the
# repository root, which is the build context:
#
#   docker build -f deploy/Dockerfile .
#
# Both base images are pinned by the digest of their multi-arch index. The
# build stage runs on the build platform and cross-compiles for the target one,
# so a multi-platform build (the release workflow's linux/amd64 and
# linux/arm64) needs no emulation. The build stage's Go version must equal
# the go directive in go.mod, patch release included: the image sets
# GOTOOLCHAIN=local, and `task vulncheck` scans go.mod's version.
# TestDockerfileGoVersionMatchesGoMod checks it.

FROM --platform=$BUILDPLATFORM golang:1.27.5@sha256:69a66737734b5ce5a8fd0d5f4a6f2cfa052d4c5771d9617947b0603680551deb AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
# VERSION is stamped into `papercuts-mcp version`; scripts/deploy.sh passes
# git describe.
ARG VERSION=dev
# Set by BuildKit for the platform being built.
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
	-o /out/papercuts-mcp ./cmd/papercuts-mcp

FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /out/papercuts-mcp /papercuts-mcp
# Listen on every container interface; compose publishes the port on
# loopback by default. PAPERCUTS_PUBLISH_HOST is deliberately not set here.
ENV PAPERCUTS_HTTP_ADDR=0.0.0.0:8080
EXPOSE 8080
USER nonroot:nonroot
# distroless has no shell and no curl, so the probe is the binary's own
# healthcheck subcommand, in exec form by absolute path. It dials 127.0.0.1
# for the 0.0.0.0 bind above and gives up after 3s, inside the 5s timeout.
# start-interval probes every second while the server starts, so a healthy
# server is marked within a few seconds.
HEALTHCHECK --interval=10s --timeout=5s --start-period=30s --start-interval=1s --retries=3 \
	CMD ["/papercuts-mcp", "healthcheck"]
ENTRYPOINT ["/papercuts-mcp"]
CMD ["serve"]

# papercuts-mcp server image (docs/design/mvp.md § 10). Build it from the
# repository root, which is the build context:
#
#   docker build -f deploy/Dockerfile .
#
# Both base images are pinned by the digest of their multi-arch index, so the
# build runs natively on amd64 and arm64. The build stage's Go version must be
# at least the go directive in go.mod, patch release included (the image sets
# GOTOOLCHAIN=local); TestDockerfileGoVersionCoversGoMod checks it.

FROM golang:1.27.4@sha256:6c84d962396dfb090cedb41e7ec9e9f979888641bb159a317a2bcb11c4f99bd5 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
# VERSION is stamped into `papercuts-mcp version`; scripts/deploy.sh passes
# git describe.
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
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

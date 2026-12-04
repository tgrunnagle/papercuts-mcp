# papercuts-mcp server image (docs/design/mvp.md § 10). Build it from the
# repository root, which is the build context:
#
#   docker build -f deploy/Dockerfile .
#
# Both base images are pinned by digest. The HEALTHCHECK arrives with the
# healthcheck subcommand (#26).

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
ENTRYPOINT ["/papercuts-mcp"]
CMD ["serve"]

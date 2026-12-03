FROM oven/bun:1.4.4@sha256:1d22548f177f4ff38e0c15baa3c2c46c6c2060ba2d1bc573bb4720b407548f1d AS builder

# Sub-path deployment prefix, e.g. --build-arg VITE_BASE_PATH=/new-api when the
# image is served under https://host/new-api/ behind a prefix-stripping proxy.
# Empty (the default) builds for the domain root. The value is frozen into the
# bundle here, so changing it requires rebuilding the image.
ARG VITE_BASE_PATH=""

WORKDIR /build/experiments/grafana-dashboard
COPY experiments/grafana-dashboard/package.json experiments/grafana-dashboard/bun.lock ./
RUN --mount=type=cache,target=/root/.bun/install/cache bun install --frozen-lockfile
COPY experiments/grafana-dashboard ./
RUN bun scripts/sync-upstream.mjs verify

WORKDIR /build/web
COPY web/package.json web/bun.lock ./
RUN --mount=type=cache,target=/root/.bun/install/cache bun install --frozen-lockfile
COPY ./web ./
COPY ./VERSION /build/VERSION
ARG WEB_BUILD_VERSION
RUN DISABLE_ESLINT_PLUGIN='true' VITE_REACT_APP_VERSION="${WEB_BUILD_VERSION:-$(cat /build/VERSION)}" VITE_BASE_PATH="${VITE_BASE_PATH}" bun run build

FROM scratch AS web-dist
COPY --from=builder /build/web/dist/ /

FROM golang:1.26.10-alpine@sha256:9ce231b28998b32e116927c61aa5c406183061d4f3f2d61b292c88e7f6bdf7ca AS builder2
ENV GO111MODULE=on CGO_ENABLED=0 GOWORK=off

# Module proxy, overridable for build networks that cannot reach proxy.golang.org,
# e.g. --build-arg GOPROXY=https://goproxy.cn,direct
ARG GOPROXY
ENV GOPROXY=${GOPROXY:-https://proxy.golang.org,direct}

ARG TARGETOS
ARG TARGETARCH
ENV GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64}
ENV GOEXPERIMENT=greenteagc

WORKDIR /build

ADD go.mod go.sum ./
# relaykit, tokenkit and pluginkit are local submodules referenced via replace;
# their go.mod files must be present for go mod download to resolve the main
# module graph.
ADD relaykit/go.mod ./relaykit/go.mod
ADD tokenkit/go.mod ./tokenkit/go.mod
ADD pluginkit/go.mod ./pluginkit/go.mod
RUN go mod download

COPY . .
COPY --from=builder /build/web/dist ./web/dist
ARG BUILD_VERSION
RUN --mount=type=cache,target=/root/.cache/go-build \
    go build -pgo="$(go list -m -f '{{.Dir}}' github.com/MoeForge/moejs)/default.pgo" -ldflags "-s -w -X 'github.com/QuantumNous/new-api/common.Version=${BUILD_VERSION:-$(cat VERSION)}'" -o new-api

FROM debian:bookworm-slim@sha256:f06537653ac770703bc45b4b113475bd402f451e85223f0f2837acbf89ab020a

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates tzdata libasan8 wget qpdf util-linux \
    && rm -rf /var/lib/apt/lists/* \
    && update-ca-certificates

COPY --from=builder2 /build/new-api /
COPY LICENSE NOTICE THIRD-PARTY-LICENSES.md /licenses/
EXPOSE 3000
WORKDIR /data
ENTRYPOINT ["/new-api"]

# syntax=docker/dockerfile:1

ARG GO_IMAGE=golang:1.27.4-alpine3.23
ARG ALPINE_IMAGE=alpine:3.23

# ---------------------------------------------------------------------------
# Build
# ---------------------------------------------------------------------------
FROM ${GO_IMAGE} AS build

WORKDIR /src

ENV CGO_ENABLED=0 \
    GOOS=linux \
    GOTOOLCHAIN=local

RUN apk add --no-cache ca-certificates git

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

# Copy only build inputs. Keeping this an allowlist prevents local databases,
# environment files or other workspace content from entering build caches.
COPY main.go ./
COPY internal ./internal
COPY plugins ./plugins
COPY migrations ./migrations
COPY scripts/build.sh ./scripts/build.sh
COPY LICENSE NOTICE ./

ARG VERSION=dev
ARG COMMIT=none
ARG BUILD_DATE=unknown

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    VERSION="${VERSION}" COMMIT="${COMMIT}" BUILD_DATE="${BUILD_DATE}" \
    sh scripts/build.sh /out/butler \
    && mkdir -p /runtime/pb_data /runtime/tmp /runtime/licenses \
    && chown 10001:10001 /runtime/pb_data /runtime/tmp \
    && cp LICENSE NOTICE /runtime/licenses/

# ---------------------------------------------------------------------------
# Development
# ---------------------------------------------------------------------------
# The source tree is mounted read-only at runtime. Build output and Go caches
# live in volumes, and the supervisor is the only development-only binary.
FROM ${GO_IMAGE} AS dev

RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 10001 butler \
    && adduser -S -D -H -u 10001 -G butler butler \
    && mkdir -p /app /devbuild /cache/go-build /cache/gomod /tmp \
    && chown -R butler:butler /devbuild /cache

ENV CGO_ENABLED=0 \
    GOTOOLCHAIN=local \
    HOME=/tmp \
    GOCACHE=/cache/go-build \
    GOMODCACHE=/cache/gomod

WORKDIR /src

COPY go.mod go.sum ./
COPY cmd/devserve ./cmd/devserve
RUN go build -trimpath -buildvcs=false -o /usr/local/bin/devserve ./cmd/devserve \
    && rm -rf /src/cmd

WORKDIR /app
USER 10001:10001

ENTRYPOINT ["/usr/local/bin/devserve"]

# ---------------------------------------------------------------------------
# Runtime
# ---------------------------------------------------------------------------
# The runtime consists of one static binary plus CA roots and license notices.
# Timezone data is embedded in the binary. There is deliberately no shell,
# package manager, libc or download utility for a compromised process to use.
FROM scratch AS runtime

ARG VERSION=dev
ARG COMMIT=none
ARG BUILD_DATE=unknown

LABEL org.opencontainers.image.title="butler" \
      org.opencontainers.image.description="Matrix butler bot with a PocketBase backend" \
      org.opencontainers.image.licenses="GPL-3.0-or-later" \
      org.opencontainers.image.source="https://github.com/plauderparty/butler" \
      org.opencontainers.image.url="https://github.com/plauderparty/butler" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${COMMIT}" \
      org.opencontainers.image.created="${BUILD_DATE}"

COPY --from=build /out/butler /app/butler
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build --chown=10001:10001 /runtime/pb_data /pb_data
COPY --from=build --chown=10001:10001 /runtime/tmp /tmp
COPY --from=build /runtime/licenses /licenses

WORKDIR /app
USER 10001:10001

ENV HOME=/tmp \
    TMPDIR=/tmp \
    PB_DATA_DIR=/pb_data \
    PB_HTTP_ADDR=0.0.0.0:8090 \
    TZ=UTC

EXPOSE 8090
VOLUME ["/pb_data"]

HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
  CMD ["/app/butler", "healthcheck"]

ENTRYPOINT ["/app/butler"]
CMD ["serve"]

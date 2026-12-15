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

RUN apk add --no-cache ca-certificates git tzdata

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .

ARG VERSION=dev
ARG COMMIT=none
ARG BUILD_DATE=unknown

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go build \
      -trimpath \
      -buildvcs=false \
      -tags goolm \
      -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.date=${BUILD_DATE}" \
      -o /out/butler .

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
FROM ${ALPINE_IMAGE} AS runtime

RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 10001 butler \
    && adduser -S -D -H -u 10001 -G butler butler \
    && mkdir -p /pb_data \
    && chown -R butler:butler /pb_data

WORKDIR /app
COPY --from=build /out/butler /app/butler

USER 10001:10001

ENV PB_DATA_DIR=/pb_data \
    PB_HTTP_ADDR=0.0.0.0:8090 \
    TZ=UTC

EXPOSE 8090
VOLUME ["/pb_data"]

HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
  CMD wget -qO- http://127.0.0.1:8090/healthz >/dev/null 2>&1 || exit 1

ENTRYPOINT ["/app/butler"]
CMD ["serve"]

LABEL org.opencontainers.image.title="butler" \
      org.opencontainers.image.description="Matrix butler bot with a PocketBase backend" \
      org.opencontainers.image.licenses="GPL-3.0-or-later" \
      org.opencontainers.image.source="https://github.com/plauderparty/butler"

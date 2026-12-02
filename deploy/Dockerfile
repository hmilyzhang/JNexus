# ---- Frontend build ----
FROM node:20-alpine AS fe
WORKDIR /fe
COPY frontend/package*.json ./
RUN npm install --no-audit --no-fund
COPY frontend/ ./
RUN npm run build

# ---- Backend build ----
# Note: the image version must be >= the go directive version in backend/go.mod
# APP_VERSION: optional version injected at build time (compose passes JNEXUS_VERSION through).
# If unset, the runtime fallback chain is: JNEXUS_VERSION env var > VERSION file (copied below) > 2.0
# Pinned patch release: bump the patch number with each Go security release so the
# binary is compiled with a patched standard library.
FROM golang:1.27.4-alpine AS be
ARG APP_VERSION
WORKDIR /be
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend/ ./
RUN CGO_ENABLED=0 go build -ldflags="-s -w -X jnexus/internal/buildinfo.Version=${APP_VERSION}" -o /jnexus-server ./cmd/server

# ---- Root filesystem pieces the runtime needs ----
# The binary is statically linked, so only data is taken from a distro: the OS
# trust bundle and the writable directories the server uses (the data and
# uploads volumes mount over two of them, TMPDIR is where large multipart
# uploads spill). No package manager, shell or libc reaches the runtime image.
FROM alpine:3.22 AS rootfs
RUN apk add --no-cache ca-certificates && mkdir -p /rootfs/app/data /rootfs/app/uploads /rootfs/app/tmp

# ---- Runtime image ----
# scratch: no OS packages at all, so base-image package CVEs (busybox, musl,
# openssl, zlib, ...) no longer apply to this image. There is no shell either:
# inspect a running container with docker logs / docker inspect / docker cp
# instead of docker exec.
FROM scratch
WORKDIR /app
COPY --from=rootfs /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=be /jnexus-server /app/jnexus-server
COPY --from=fe /fe/dist /app/frontend/dist
COPY backend/config.example.yaml /app/config.example.yaml
COPY VERSION /app/VERSION
# Writable locations, owned by the unprivileged runtime user. Each is copied
# to a destination that does not exist yet, so the ownership of the created
# directory is unambiguous; /app itself stays root-owned.
COPY --from=rootfs --chown=10001:10001 /rootfs/app/data /app/data
COPY --from=rootfs --chown=10001:10001 /rootfs/app/uploads /app/uploads
COPY --from=rootfs --chown=10001:10001 /rootfs/app/tmp /app/tmp
ENV GIN_MODE=release \
    TMPDIR=/app/tmp
EXPOSE 8080
USER 10001:10001
# -init belongs to the entrypoint so a custom command cannot drop it: it
# resolves and persists the runtime secrets (JNEXUS_AES_KEY among them) and the
# CA trust bundle before the server starts.
ENTRYPOINT ["/app/jnexus-server", "-init"]
CMD ["-config", "/app/config.yaml"]

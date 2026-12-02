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
# pinned patch: golang:1.27.4-alpine contains the CVE-2026-97054 (net/http
# MaxBytesReader panic) stdlib fix; bump the patch number with each Go release
FROM golang:1.27.4-alpine AS be
ARG APP_VERSION
WORKDIR /be
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend/ ./
RUN CGO_ENABLED=0 go build -ldflags="-s -w -X jnexus/internal/buildinfo.Version=${APP_VERSION}" -o /jnexus-server ./cmd/server

# ---- Runtime image ----
FROM alpine:3.22
# upgrade pulls the branch security fixes into every build (the alpine:3.22 tag
# content is pinned to whenever it was last rebuilt)
RUN apk add --no-cache ca-certificates tzdata && apk upgrade --no-cache && \
    adduser -D -u 10001 jnexus
WORKDIR /app
COPY --from=be /jnexus-server /app/jnexus-server
COPY --from=fe /fe/dist /app/frontend/dist
COPY backend/config.example.yaml /app/config.example.yaml
COPY VERSION /app/VERSION
COPY deploy/entrypoint.sh /app/entrypoint.sh
RUN chmod +x /app/entrypoint.sh && mkdir -p /app/data /app/uploads && chown jnexus /app/data /app/uploads
ENV GIN_MODE=release
EXPOSE 8080
USER jnexus
ENTRYPOINT ["/app/entrypoint.sh"]

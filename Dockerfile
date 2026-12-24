
# ==================================================
# Build version configuration
# ==================================================
ARG NODE_VERSION=22
ARG GO_VERSION=1.26
ARG SCRCPY_VERSION=2.7


# ==================================================
# Stage 1: Build frontend
# ==================================================
FROM node:${NODE_VERSION}-bookworm-slim AS web-builder

WORKDIR /build/web

COPY web/package.json web/package-lock.json ./

RUN npm ci

COPY web/ ./

RUN npm run build


# ==================================================
# Stage 2: Build backend
# ==================================================
FROM golang:${GO_VERSION}-bookworm AS server-builder

WORKDIR /build/server

COPY server/go.mod server/go.sum ./

RUN go mod download

COPY server/ ./

RUN go build \
    -trimpath \
    -ldflags="-s -w" \
    -o /output/droidcast \
    ./cmd/server


# ==================================================
# Stage 3: Download scrcpy server
# ==================================================
FROM debian:bookworm-slim AS scrcpy-downloader

ARG SCRCPY_VERSION

RUN apt-get update && \
    apt-get install -y --no-install-recommends \
        curl \
        ca-certificates && \
    rm -rf /var/lib/apt/lists/*

WORKDIR /opt/scrcpy

RUN set -eu; \
    BASE_URL="https://github.com/Genymobile/scrcpy/releases/download/v${SCRCPY_VERSION}"; \
    SERVER_FILE="scrcpy-server-v${SCRCPY_VERSION}"; \
    curl -fL --retry 3 \
        "${BASE_URL}/${SERVER_FILE}" \
        -o "${SERVER_FILE}"; \
    curl -fL --retry 3 \
        "${BASE_URL}/SHA256SUMS.txt" \
        -o SHA256SUMS.txt; \
    grep -F " ${SERVER_FILE}" SHA256SUMS.txt | sha256sum -c -; \
    rm SHA256SUMS.txt


# ==================================================
# Stage 4: Runtime
# ==================================================
FROM debian:bookworm-slim AS runtime

ARG SCRCPY_VERSION

ENV TZ=Asia/Shanghai \
    LISTEN_ADDR=0.0.0.0:8080 \
    DATABASE_PATH=/data/droidcast.db \
    ADB_PATH=/usr/bin/adb \
    SCRCPY_VERSION=${SCRCPY_VERSION} \
    SCRCPY_SERVER_PATH=/opt/scrcpy/scrcpy-server-v${SCRCPY_VERSION}

# Install runtime dependencies
RUN apt-get update && \
    apt-get install -y --no-install-recommends \
        adb \
        ca-certificates \
        tzdata && \
    rm -rf /var/lib/apt/lists/*

WORKDIR /app

# Copy backend executable
COPY --from=server-builder /output/droidcast /app/droidcast

# Copy frontend static resources
COPY --from=web-builder /build/web/dist /app/web/dist

# Copy scrcpy server
COPY --from=scrcpy-downloader /opt/scrcpy/ /opt/scrcpy/

# Create persistent directories
RUN mkdir -p /data /root/.android

EXPOSE 8080

ENTRYPOINT ["/app/droidcast"]

